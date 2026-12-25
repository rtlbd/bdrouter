package staff

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/rtlbd/bdrouter/apps/core/internal/audit"
	"github.com/rtlbd/bdrouter/apps/core/internal/idempotency"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/crypto"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/problem"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/webapi"
	"github.com/rtlbd/bdrouter/apps/core/internal/ratelimit"
	"github.com/rtlbd/bdrouter/apps/core/internal/securityevents"
)

// issuer is what an authenticator app shows next to the address. It tells staff and customer
// accounts of one person apart.
const issuer = "BDRouter Staff"

var errNothingToConfirm = problem.Conflict.With("No second factor waits for its confirmation.")

var sixDigits = regexp.MustCompile(`^[0-9]{6}$`)

func checkFactorForm(c *problem.Check, f SecondFactor) {
	c.That(f.Code == "" || sixDigits.MatchString(f.Code), "code", "Must have 6 digits.")
	c.Text("recovery_code", f.RecoveryCode, 0, 64)
}

// proof is a second factor that was right a moment ago. It counts once use has succeeded.
type proof struct {
	userID  uuid.UUID
	method  string
	attempt int // in a row without a success

	sealed     []byte // the TOTP secret that the code belongs to
	step       int64
	confirming bool

	recoveryHash []byte
}

// errFactorUsed means that another request used the code first, or that the factor was replaced.
var errFactorUsed = errors.New("the second factor was used or replaced")

// checkFactor compares a code or a recovery code. The attempt is counted and committed before the
// comparison, so that requests at the same time cannot try more codes than allowed.
func (s *Service) checkFactor(ctx context.Context, c webapi.Client, userID uuid.UUID, in SecondFactor, confirming bool) (proof, error) {
	p := proof{userID: userID, method: "totp", confirming: confirming}
	var lastStep int64
	var confirmed bool
	err := s.Pool.QueryRow(ctx, "SELECT totp_secret_encrypted, coalesce(last_used_step, 0), totp_confirmed_at IS NOT NULL FROM staff_users WHERE id = $1",
		userID).Scan(&p.sealed, &lastStep, &confirmed)
	if err != nil {
		return proof{}, fmt.Errorf("read the second factor: %w", err)
	}
	if confirming && (confirmed || p.sealed == nil) {
		return proof{}, errNothingToConfirm
	}
	if !confirming && !confirmed { // an operator has removed it since the request began, and ended the session
		return proof{}, problem.Unauthenticated
	}
	var secret []byte
	if in.Code != "" {
		// A secret that does not open is a fault of the configuration and no attempt of the user.
		if secret, _, err = s.totp.Open(p.sealed, userID.String()); err != nil {
			return proof{}, fmt.Errorf("open the TOTP secret of staff user %s: %w", userID, err)
		}
	} else {
		p.method, p.recoveryHash = "recovery_code", s.codes.Hash(crypto.NormalRecoveryCode(in.RecoveryCode))
	}

	err = s.Pool.QueryRow(ctx, "UPDATE staff_users SET failed_codes = failed_codes + 1 WHERE id = $1 AND failed_codes < $2 RETURNING failed_codes",
		userID, MaxFailedCodes).Scan(&p.attempt)
	if errors.Is(err, pgx.ErrNoRows) { // locked, whatever the code is
		return proof{}, s.codeFailed(ctx, c, userID, p.method, MaxFailedCodes+1)
	}
	if err != nil {
		return proof{}, fmt.Errorf("count a second factor: %w", err)
	}

	var ok bool
	if p.recoveryHash == nil {
		p.step, ok = crypto.MatchTOTP(secret, in.Code, time.Now(), lastStep)
	} else if err := s.Pool.QueryRow(ctx, "SELECT EXISTS (SELECT FROM staff_recovery_codes WHERE staff_user_id = $1 AND code_hash = $2 AND used_at IS NULL)",
		userID, p.recoveryHash).Scan(&ok); err != nil {
		return proof{}, fmt.Errorf("look up a recovery code: %w", err)
	}
	if !ok {
		return proof{}, s.codeFailed(ctx, c, userID, p.method, p.attempt)
	}
	return p, nil
}

// use accepts the factor in a transaction that holds the user, and starts the count of wrong codes
// again. The statements repeat the comparison: of two equal codes at once, one is refused.
func (p proof) use(ctx context.Context, tx pgx.Tx) error {
	if p.recoveryHash != nil {
		tag, err := tx.Exec(ctx, "UPDATE staff_recovery_codes SET used_at = now() WHERE staff_user_id = $1 AND code_hash = $2 AND used_at IS NULL",
			p.userID, p.recoveryHash)
		if err != nil {
			return fmt.Errorf("use a recovery code: %w", err)
		}
		if tag.RowsAffected() != 1 {
			return errFactorUsed
		}
		if _, err := tx.Exec(ctx, "UPDATE staff_users SET failed_codes = 0 WHERE id = $1", p.userID); err != nil {
			return fmt.Errorf("reset the wrong codes: %w", err)
		}
		return nil
	}
	tag, err := tx.Exec(ctx, `
		UPDATE staff_users SET failed_codes = 0, last_used_step = $2, totp_confirmed_at = coalesce(totp_confirmed_at, now())
		 WHERE id = $1 AND totp_secret_encrypted = $3 AND (totp_confirmed_at IS NULL) = $4
		   AND (last_used_step IS NULL OR last_used_step < $2)`, p.userID, p.step, p.sealed, p.confirming)
	if err != nil {
		return fmt.Errorf("use a one-time code: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return errFactorUsed
	}
	return nil
}

// codeFailed records a refused factor and returns the answer to it. attempt is its number in a row:
// whoever tries so many codes knows the password, so the sessions that wait for a factor end.
func (s *Service) codeFailed(ctx context.Context, c webapi.Client, userID uuid.UUID, method string, attempt int) error {
	ctx = context.WithoutCancel(ctx) // the caller may have gone; the consequences stay
	s.Events.Record(ctx, securityevents.Event{
		Kind: securityevents.MFAFailed, ActorType: securityevents.Staff, ActorID: &userID, IP: c.IP, Detail: map[string]any{"method": method},
	})
	switch attempt {
	case FailedCodesForAlert:
		s.alert("codes_failed", userID, "attempts", attempt)
	case MaxFailedCodes:
		s.alert("codes_locked", userID, "attempts", attempt)
	}
	if attempt >= FailedCodesForAlert {
		if _, err := s.Pool.Exec(ctx, "UPDATE staff_sessions SET revoked_at = now() WHERE staff_user_id = $1 AND mfa_verified_at IS NULL AND revoked_at IS NULL",
			userID); err != nil {
			return fmt.Errorf("end the staff sessions without a second factor: %w", err)
		}
	}
	return problem.InvalidCredentials
}

// EnrollTOTP begins the enrolment of a staff user without a confirmed factor. Enrolling again
// replaces the secret.
func (s *Service) EnrollTOTP(ctx context.Context, _ webapi.Client, session Session, claim *idempotency.Claim) (Enrollment, error) {
	id := session.User.ID
	secret := crypto.NewTOTPSecret()
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := session.Hold(ctx, tx); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `UPDATE staff_users SET totp_secret_encrypted = $2, last_used_step = NULL, updated_at = now()
		                           WHERE id = $1 AND totp_confirmed_at IS NULL`, id, s.totp.Seal(secret, id.String()))
		if err != nil {
			return fmt.Errorf("store a TOTP secret: %w", err)
		}
		if tag.RowsAffected() != 1 {
			return problem.Conflict.With("The second factor is set up already.")
		}
		return claim.Complete(ctx, tx, idempotency.Result{Status: 200, ResourceType: "staff_user", ResourceID: id})
	})
	if err != nil {
		return Enrollment{}, err
	}
	text, uri := crypto.TOTPText(secret, issuer, session.User.Email)
	return Enrollment{Secret: text, OtpauthURI: uri}, nil
}

// checkOwnPassword compares the password of the caller, and returns the hash that it matched.
func (s *Service) checkOwnPassword(ctx context.Context, c webapi.Client, session Session, password string) (hash string, _ error) {
	id := session.User.ID
	if err := s.Pool.QueryRow(ctx, "SELECT password_hash FROM staff_users WHERE id = $1", id).Scan(&hash); err != nil {
		return "", fmt.Errorf("read the staff user: %w", err)
	}
	matches, _, err := s.Passwords.Verify(ctx, hash, password)
	if err != nil {
		return "", fmt.Errorf("check a staff password: %w", err)
	}
	if !matches {
		return "", s.loginFailed(ctx, c, &id, "reauthentication")
	}
	return hash, nil
}

// holdPassword is session.Hold with the rule that a verified password counts only while it is
// still the password.
func (s Session) holdPassword(ctx context.Context, tx pgx.Tx, verified string) error {
	hash, err := s.hold(ctx, tx)
	if err == nil && hash != verified {
		return problem.InvalidCredentials
	}
	return err
}

// CreateRecoveryCodes replaces the recovery codes. They are shown once. It needs the password, and
// a code too when the second factor is older than CodeStaysFresh.
func (s *Service) CreateRecoveryCodes(ctx context.Context, c webapi.Client, session Session, claim *idempotency.Claim, in Reauthentication) ([]string, error) {
	factor := SecondFactor{Code: in.Code, RecoveryCode: in.RecoveryCode}
	fresh := session.MFAVerifiedAt != nil && time.Since(*session.MFAVerifiedAt) < CodeStaysFresh
	var check problem.Check
	checkPassword(&check, "current_password", in.CurrentPassword)
	check.That(in.Code == "" || in.RecoveryCode == "", "code", "Send either code or recovery_code.")
	check.That(fresh || factor != SecondFactor{}, "code", "Is required, because the last one was some time ago.")
	checkFactorForm(&check, factor)
	if err := check.Err(); err != nil {
		return nil, err
	}
	id := session.User.ID
	if err := s.throttle(ctx, ratelimit.SecondFactor, id.String(), c); err != nil {
		return nil, err
	}
	verified, err := s.checkOwnPassword(ctx, c, session, in.CurrentPassword)
	if err != nil {
		return nil, err
	}
	var used *proof
	if factor != (SecondFactor{}) {
		p, err := s.checkFactor(ctx, c, id, factor, false)
		if err != nil {
			return nil, err
		}
		used = &p
	}

	codes := crypto.NewRecoveryCodes()
	err = pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := session.holdPassword(ctx, tx, verified); err != nil {
			return err
		}
		if used != nil {
			if err := used.use(ctx, tx); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, "DELETE FROM staff_recovery_codes WHERE staff_user_id = $1", id); err != nil {
			return fmt.Errorf("remove the old recovery codes: %w", err)
		}
		for _, code := range codes {
			if _, err := tx.Exec(ctx, "INSERT INTO staff_recovery_codes (id, staff_user_id, code_hash) VALUES ($1, $2, $3)",
				ids.New(), id, s.codes.Hash(crypto.NormalRecoveryCode(code))); err != nil {
				return fmt.Errorf("store a recovery code: %w", err)
			}
		}
		if err := claim.Complete(ctx, tx, idempotency.Result{Status: 200, ResourceType: "staff_user", ResourceID: id}); err != nil {
			return err
		}
		if used != nil && used.recoveryHash != nil {
			if err := s.write(ctx, tx, c, id, audit.StaffRecoveryCodeUsed, nil, nil); err != nil {
				return err
			}
		}
		return s.write(ctx, tx, c, id, audit.StaffRecoveryCodesCreated, nil, nil)
	})
	if errors.Is(err, errFactorUsed) {
		return nil, s.codeFailed(ctx, c, id, used.method, used.attempt)
	}
	if err != nil {
		return nil, err
	}
	s.forget(ctx, ratelimit.SecondFactor, id.String(), c)
	return codes, nil
}

// ChangePassword sets a password, gives the session a new token and revokes every other one.
func (s *Service) ChangePassword(ctx context.Context, c webapi.Client, session Session, current, next string) (token string, _ error) {
	var check problem.Check
	checkPassword(&check, "current_password", current)
	check.Text("new_password", next, shortestPassword, longestPassword)
	if err := check.Err(); err != nil {
		return "", err
	}
	id := session.User.ID
	if err := s.throttle(ctx, ratelimit.SecondFactor, id.String(), c); err != nil {
		return "", err
	}
	verified, err := s.checkOwnPassword(ctx, c, session, current)
	if err != nil {
		return "", err
	}
	hash, err := s.Passwords.Hash(ctx, next)
	if err != nil {
		return "", fmt.Errorf("hash a staff password: %w", err)
	}
	err = pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := session.holdPassword(ctx, tx, verified); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "UPDATE staff_users SET password_hash = $2, updated_at = now() WHERE id = $1", id, hash); err != nil {
			return fmt.Errorf("set a staff password: %w", err)
		}
		if token, err = s.rotate(ctx, tx, session, false); err != nil {
			return err
		}
		if err := revokeSessions(ctx, tx, id, session.ID); err != nil {
			return err
		}
		return s.write(ctx, tx, c, id, audit.StaffPasswordChanged, nil, nil)
	})
	if err != nil {
		return "", err
	}
	s.forget(ctx, ratelimit.SecondFactor, id.String(), c)
	return token, nil
}
