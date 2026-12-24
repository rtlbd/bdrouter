package staff

import (
	"context"
	"errors"
	"fmt"
	"net/mail"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/rtlbd/bdrouter/apps/core/internal/audit"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/problem"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/webapi"
	"github.com/rtlbd/bdrouter/apps/core/internal/ratelimit"
	"github.com/rtlbd/bdrouter/apps/core/internal/securityevents"
)

const (
	shortestPassword = 12
	longestPassword  = 128
)

// checkEmail returns the address without surrounding spaces. The column compares without case.
func checkEmail(c *problem.Check, email string) string {
	email = strings.TrimSpace(email)
	parsed, err := mail.ParseAddress(email)
	c.That(err == nil && parsed.Address == email && len(email) <= 254, "email", "Must be an email address.")
	return email
}

// checkPassword checks a password that is compared, not one that is set.
func checkPassword(c *problem.Check, field, password string) {
	c.That(password != "" && utf8.RuneCountInString(password) <= longestPassword, field, "Must have from 1 to 128 characters.")
}

// throttle counts an attempt, and refuses it when the caller has to wait.
func (s *Service) throttle(ctx context.Context, a ratelimit.Attempt, subject string, c webapi.Client) error {
	wait, err := s.Throttle.Take(ctx, a, subject, c.IP)
	if err != nil {
		return fmt.Errorf("throttle: %w", err)
	}
	if wait > 0 {
		return problem.Throttled(wait)
	}
	return nil
}

// forget resets the throttle after a success and gives the attempt back to the address. The success
// stands when that fails.
func (s *Service) forget(ctx context.Context, a ratelimit.Attempt, subject string, c webapi.Client) {
	ctx = context.WithoutCancel(ctx)
	s.Throttle.Succeeded(ctx, a, subject)
	s.Throttle.Passed(ctx, a, subject, c.IP)
}

// alert reports what a second person must look at.
func (s *Service) alert(event string, userID uuid.UUID, more ...any) {
	s.alerts.WithLabelValues(event).Inc()
	s.Log.Error("staff alert", append([]any{"event", event, "staff_user_id", userID.String()}, more...)...)
}

// loginFailed records a refused password and returns the one answer to it. id is nil when nobody
// has the address; the address itself is never stored.
func (s *Service) loginFailed(ctx context.Context, c webapi.Client, id *uuid.UUID, reason string) error {
	s.Events.Record(ctx, securityevents.Event{
		Kind: securityevents.LoginFailed, ActorType: securityevents.Staff, ActorID: id, IP: c.IP, Detail: map[string]any{"reason": reason},
	})
	return problem.InvalidCredentials
}

// Login checks a password and starts a session that awaits the second factor. Every refusal is the
// same answer after the same work.
func (s *Service) Login(ctx context.Context, c webapi.Client, in Credentials) (token string, _ LoginResult, _ error) {
	var check problem.Check
	email := checkEmail(&check, in.Email)
	checkPassword(&check, "password", in.Password)
	if err := check.Err(); err != nil {
		return "", LoginResult{}, err
	}
	subject := strings.ToLower(email)
	if err := s.throttle(ctx, ratelimit.Login, subject, c); err != nil {
		return "", LoginResult{}, err
	}

	var found struct {
		id           *uuid.UUID // nil for an unknown address
		hash, status string
	}
	err := s.Pool.QueryRow(ctx, "SELECT id, password_hash, status FROM staff_users WHERE email = $1", email).
		Scan(&found.id, &found.hash, &found.status)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "", LoginResult{}, fmt.Errorf("find a staff user: %w", err)
	}
	matches, outdated, err := s.Passwords.Verify(ctx, found.hash, in.Password)
	if err != nil {
		return "", LoginResult{}, fmt.Errorf("check a staff password: %w", err)
	}
	switch {
	case found.id == nil:
		return "", LoginResult{}, s.loginFailed(ctx, c, nil, "unknown_address")
	case !matches:
		return "", LoginResult{}, s.loginFailed(ctx, c, found.id, "wrong_password")
	case found.status != "active":
		return "", LoginResult{}, s.loginFailed(ctx, c, found.id, "disabled")
	}
	hash := found.hash
	if outdated {
		if hash, err = s.Passwords.Hash(ctx, in.Password); err != nil {
			return "", LoginResult{}, fmt.Errorf("renew a staff password hash: %w", err)
		}
	}

	result := LoginResult{MFARequired: true}
	err = pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		// A verified password counts only while it is still the password.
		var now, status string
		err := tx.QueryRow(ctx, "SELECT password_hash, status, totp_confirmed_at IS NOT NULL FROM staff_users WHERE id = $1 FOR UPDATE",
			found.id).Scan(&now, &status, &result.TOTPConfirmed)
		if err != nil {
			return fmt.Errorf("lock the staff user: %w", err)
		}
		if now != found.hash || status != "active" {
			return problem.InvalidCredentials
		}
		if _, err := tx.Exec(ctx, "UPDATE staff_users SET last_login_at = now(), password_hash = $3 WHERE id = $1 AND password_hash = $2",
			found.id, found.hash, hash); err != nil {
			return fmt.Errorf("note the staff login: %w", err)
		}
		token, err = s.start(ctx, tx, c, *found.id, ids.New())
		return err
	})
	if errors.Is(err, problem.InvalidCredentials) {
		return "", LoginResult{}, s.loginFailed(ctx, c, found.id, "changed_meanwhile")
	}
	if err != nil {
		return "", LoginResult{}, err
	}
	s.forget(ctx, ratelimit.Login, subject, c)
	return token, result, nil
}

// CompleteLogin checks the second factor of a pending session and gives it a new token.
func (s *Service) CompleteLogin(ctx context.Context, c webapi.Client, session Session, in SecondFactor) (token string, user User, _ error) {
	var check problem.Check
	check.That((in.Code == "") != (in.RecoveryCode == ""), "code", "Send either code or recovery_code.")
	checkFactorForm(&check, in)
	if err := check.Err(); err != nil {
		return "", User{}, err
	}
	if !session.User.TOTPConfirmed {
		return "", User{}, problem.Conflict.With("Set up the second factor first.")
	}
	return s.passFactor(ctx, c, session, in, false)
}

// VerifyTOTP confirms the factor and completes the login: the session gets a new token. Wrong
// codes count like those of CompleteLogin.
func (s *Service) VerifyTOTP(ctx context.Context, c webapi.Client, session Session, code string) (token string, _ User, _ error) {
	var check problem.Check
	if check.That(code != "", "code", "Is required."); code != "" {
		checkFactorForm(&check, SecondFactor{Code: code})
	}
	if err := check.Err(); err != nil {
		return "", User{}, err
	}
	if session.User.TOTPConfirmed {
		return "", User{}, errNothingToConfirm
	}
	return s.passFactor(ctx, c, session, SecondFactor{Code: code}, true)
}

// passFactor completes the login of a pending session.
func (s *Service) passFactor(ctx context.Context, c webapi.Client, session Session, in SecondFactor, confirming bool) (token string, user User, _ error) {
	subject := session.User.ID.String()
	if err := s.throttle(ctx, ratelimit.SecondFactor, subject, c); err != nil {
		return "", User{}, err
	}
	proof, err := s.checkFactor(ctx, c, session.User.ID, in, confirming)
	if err != nil {
		return "", User{}, err
	}
	err = pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := session.Hold(ctx, tx); err != nil {
			return err
		}
		if err := proof.use(ctx, tx); err != nil {
			return err
		}
		if confirming {
			// Nobody has passed a factor that did not count before.
			if _, err := tx.Exec(ctx, "UPDATE staff_sessions SET mfa_verified_at = NULL WHERE staff_user_id = $1 AND id <> $2 AND mfa_verified_at IS NOT NULL",
				session.User.ID, session.ID); err != nil {
				return fmt.Errorf("reset the other staff sessions: %w", err)
			}
		}
		if token, err = s.rotate(ctx, tx, session, true); err != nil {
			return err
		}
		if err := scanUser(tx.QueryRow(ctx, "SELECT "+userColumns+" FROM staff_users u WHERE u.id = $1", session.User.ID), &user); err != nil {
			return fmt.Errorf("read the staff user: %w", err)
		}
		if err := securityevents.Write(ctx, tx, securityevents.Event{
			Kind: securityevents.StaffLogin, ActorType: securityevents.Staff, ActorID: &user.ID, IP: c.IP,
		}); err != nil {
			return err
		}
		switch {
		case confirming:
			return s.write(ctx, tx, c, user.ID, audit.StaffTOTPEnrolled, nil, nil)
		case proof.recoveryHash != nil:
			return s.write(ctx, tx, c, user.ID, audit.StaffRecoveryCodeUsed, nil, nil)
		}
		return nil
	})
	if errors.Is(err, errFactorUsed) {
		return "", User{}, s.codeFailed(ctx, c, session.User.ID, proof.method, proof.attempt)
	}
	if err != nil {
		return "", User{}, err
	}
	s.forget(ctx, ratelimit.SecondFactor, subject, c)
	return token, user, nil
}
