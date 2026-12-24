package identity

import (
	"context"
	"encoding/base64"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/rtlbd/bdrouter/apps/core/internal/audit"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/crypto"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/problem"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/settings"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/webapi"
	"github.com/rtlbd/bdrouter/apps/core/internal/ratelimit"
	"github.com/rtlbd/bdrouter/apps/core/internal/securityevents"
)

// Credentials are the body of POST /auth/login.
type Credentials struct {
	Email    string `json:"email"`
	Password string `json:"password"`
	Device   string `json:"-"` // from the cookie, or empty; see Service.device
}

// LoginResult is the answer to a password. User is nil while the second factor is missing.
type LoginResult struct {
	MFARequired bool  `json:"mfa_required"`
	User        *User `json:"user"`

	Device string `json:"-"` // for the cookie
}

// ErrLogin is the one answer to every login that fails. An unverified address gets it too, after
// the right password: a register and a login would tell otherwise whether the address was free.
var ErrLogin = problem.InvalidCredentials.With(
	"Check the address and the password. If you have just signed up, open the link in the email first.")

// Login checks a password and starts a session. The token goes into the cookie and nowhere else.
func (s *Service) Login(ctx context.Context, client webapi.Client, c Credentials) (token string, _ LoginResult, _ error) {
	var check problem.Check
	email := emailAddress(&check, "email", c.Email)
	currentPassword(&check, "password", c.Password)
	if err := check.Err(); err != nil {
		return "", LoginResult{}, err
	}
	subject := s.loginSubject(email, c.Device)
	if err := s.admit(ctx, ratelimit.Login, subject, client); err != nil {
		return "", LoginResult{}, err
	}

	// Both are read for everybody, and the password is always computed: the time says nothing.
	policy, err := settings.ReadPolicy(ctx, s.Pool)
	if err != nil {
		return "", LoginResult{}, err
	}
	user, err := readAccount(ctx, s.Pool, accountByEmail, email)
	if err != nil {
		return "", LoginResult{}, err
	}
	matches, outdated, err := s.Passwords.Verify(ctx, user.passwordHash, c.Password)
	if err != nil {
		return "", LoginResult{}, err
	}
	if reason := refusal(user, matches, policy); reason != "" {
		s.refused(ctx, client, securityevents.LoginFailed, user.ID, map[string]any{"reason": reason})
		return "", LoginResult{}, ErrLogin
	}

	newHash := user.passwordHash
	if outdated {
		if newHash, err = s.Passwords.Hash(ctx, c.Password); err != nil {
			return "", LoginResult{}, err
		}
	}
	err = pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := lockUser(ctx, tx, user.ID, user.passwordHash); err != nil {
			return err
		}
		if _, err := exec(ctx, tx, "note a login", "UPDATE users SET last_login_at = now(), password_hash = $2 WHERE id = $1",
			user.ID, newHash); err != nil {
			return err
		}
		// Again under the lock, because a second factor may have been confirmed meanwhile.
		if user, err = readAccount(ctx, tx, accountByID, user.ID); err != nil {
			return err
		}
		token, err = s.startSession(ctx, tx, client, user.ID)
		return err
	})
	if errors.Is(err, problem.InvalidCredentials) {
		s.refused(ctx, client, securityevents.LoginFailed, user.ID, map[string]any{"reason": "changed_meanwhile"})
		return "", LoginResult{}, ErrLogin
	}
	if err != nil {
		return "", LoginResult{}, err
	}
	s.succeeded(ctx, ratelimit.Login, subject)
	s.passed(ctx, ratelimit.Login, user.ID.String(), client)
	result := LoginResult{MFARequired: user.MFAEnabled, Device: s.device(email)}
	if !user.MFAEnabled {
		result.User = &user.User
	}
	return token, result, nil
}

// DeviceLifetime is how long a browser is known after a login: a working default.
const DeviceLifetime = 90 * 24 * time.Hour

// device returns the token of a browser whose user knew the password of the account. It is no credential. All
// it does is give the attempts of that browser a count of their own: a stranger who sends a wrong
// password whenever the wait is over would otherwise take every turn, and the owner would never get in.
func (s *Service) device(email string) string {
	id := crypto.NewToken()
	return id + "." + s.devices.Text(id+" "+strings.ToLower(email))
}

// loginSubject returns whose count an attempt belongs to. A token that is not one of the address changes
// nothing, so nobody learns from it whether the address is known.
func (s *Service) loginSubject(email, device string) string {
	subject := strings.ToLower(email)
	id, mac, _ := strings.Cut(device, ".")
	if hash, err := base64.RawURLEncoding.DecodeString(mac); err == nil && s.devices.Matches(id+" "+subject, hash) {
		return subject + " " + id
	}
	return subject
}

// refusal says for the security event why a login fails, or "".
func refusal(user account, matches bool, policy settings.Policy) string {
	switch {
	case user.ID == uuid.Nil:
		return "unknown_address"
	case !matches:
		return "wrong_password"
	case user.Status != active:
		return "not_active"
	case policy.EmailVerificationRequired && user.EmailVerifiedAt == nil:
		return "not_verified"
	}
	return ""
}

// CompleteLogin checks the second factor of a pending session and gives it a new token.
func (s *Service) CompleteLogin(ctx context.Context, client webapi.Client, session Session, factor SecondFactor) (token string, _ User, _ error) {
	var check problem.Check
	if check.That((factor.Code == "") != (factor.RecoveryCode == ""), "code", "Send either code or recovery_code.") {
		factor.check(&check)
	}
	if err := check.Err(); err != nil {
		return "", User{}, err
	}
	if err := s.admit(ctx, ratelimit.SecondFactor, session.User.ID.String(), client); err != nil {
		return "", User{}, err
	}
	code, err := s.checkCode(ctx, client, session.User, factor)
	if err != nil {
		return "", User{}, err
	}
	err = s.withCode(ctx, client, session.User.ID, code, func(tx pgx.Tx) error {
		if err := code.use(ctx, tx); err != nil {
			return err
		}
		if token, err = s.renew(ctx, tx, session, passedFactor); err != nil {
			return err
		}
		if code.recovery == uuid.Nil {
			return nil
		}
		return auditUser(ctx, tx, client, session.User.ID, audit.UserRecoveryCodeUsed, nil)
	})
	if err != nil {
		return "", User{}, err
	}
	s.succeeded(ctx, ratelimit.SecondFactor, session.User.ID.String())
	s.passed(ctx, ratelimit.SecondFactor, session.User.ID.String(), client)
	return token, session.User, nil
}
