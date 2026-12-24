package identity

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/rtlbd/bdrouter/apps/core/internal/audit"
	"github.com/rtlbd/bdrouter/apps/core/internal/idempotency"
	"github.com/rtlbd/bdrouter/apps/core/internal/notify"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/crypto"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/problem"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/webapi"
	"github.com/rtlbd/bdrouter/apps/core/internal/ratelimit"
	"github.com/rtlbd/bdrouter/apps/core/internal/securityevents"
)

const (
	// FailedCodesForNotice is after how many wrong codes in a row every session that waits for the
	// second factor ends, and the user gets an email: whoever tries them knows the password.
	FailedCodesForNotice = 10

	// recentFactor is how long after a code a session need not give another one for a change that
	// asks for the password again. Otherwise a user would wait for the next code right after the login.
	recentFactor = 10 * time.Minute

	issuer       = "BDRouter" // the name in the authenticator app
	totpResource = "totp_factor"
)

// SecondFactor is a code of the authenticator or a recovery code. Exactly one is set.
type SecondFactor struct {
	Code         string `json:"code"`
	RecoveryCode string `json:"recovery_code"`
}

// check looks at the form of what is set.
func (f SecondFactor) check(check *problem.Check) {
	if f.Code != "" {
		totpCode(check, f.Code)
	}
	if f.RecoveryCode != "" {
		recoveryCode(check, f.RecoveryCode)
	}
}

// goodCode is a code that was right and is not used up yet.
type goodCode struct {
	factor   uuid.UUID
	step     int64     // of a code of the authenticator, otherwise 0
	recovery uuid.UUID // the row of a recovery code, otherwise uuid.Nil
}

func (f SecondFactor) method() string {
	if f.RecoveryCode != "" {
		return "recovery_code"
	}
	return "totp"
}

// checkCode compares a code with the confirmed factor of a user. The try is counted before the
// comparison and by itself, so that tries at the same time cannot pass the limit together. Only
// goodCode.use sets the count back.
func (s *Service) checkCode(ctx context.Context, client webapi.Client, user User, presented SecondFactor) (*goodCode, error) {
	var good goodCode
	var sealed []byte
	var lastStep int64
	var tries int
	err := s.Pool.QueryRow(ctx, `
		UPDATE user_mfa_factors SET failed_codes = failed_codes + 1
		 WHERE user_id = $1 AND confirmed_at IS NOT NULL
		RETURNING id, secret_encrypted, coalesce(last_used_step, 0), failed_codes`, user.ID).Scan(&good.factor, &sealed, &lastStep, &tries)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, problem.Conflict.With("The second factor was removed. Sign in again.")
	}
	if err != nil {
		return nil, fmt.Errorf("count a code: %w", err)
	}

	var ok bool
	if presented.RecoveryCode != "" {
		hash := s.codes.Hash(crypto.NormalRecoveryCode(presented.RecoveryCode))
		err := s.Pool.QueryRow(ctx, "SELECT id FROM user_recovery_codes WHERE user_id = $1 AND code_hash = $2 AND used_at IS NULL",
			user.ID, hash).Scan(&good.recovery)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return nil, fmt.Errorf("find a recovery code: %w", err)
		}
		ok = err == nil
	} else {
		secret, _, err := s.totp.Open(sealed, user.ID.String())
		if err != nil {
			return nil, fmt.Errorf("the second factor of user %s: %w", user.ID, err)
		}
		good.step, ok = crypto.MatchTOTP(secret, presented.Code, time.Now(), lastStep)
	}
	if ok {
		return &good, nil
	}
	return nil, s.wrongCode(ctx, client, user, presented.method(), tries)
}

// wrongCode does what follows a wrong code and returns the refusal.
func (s *Service) wrongCode(ctx context.Context, client webapi.Client, user User, method string, tries int) error {
	s.refused(ctx, client, securityevents.MFAFailed, user.ID, map[string]any{"method": method})
	if tries < FailedCodesForNotice {
		return problem.InvalidCredentials
	}
	// Whoever guesses may hang up at once. That must not save their session.
	ended, err := s.Pool.Exec(context.WithoutCancel(ctx), `UPDATE sessions SET revoked_at = now()
	                                                         WHERE user_id = $1 AND revoked_at IS NULL AND mfa_verified_at IS NULL`, user.ID)
	if err != nil {
		return fmt.Errorf("end the sessions that wait for the second factor: %w", err)
	}
	if ended.RowsAffected() > 0 {
		s.refused(ctx, client, securityevents.SessionRevoked, user.ID, map[string]any{"cause": "wrong_codes"})
	}
	if tries == FailedCodesForNotice {
		s.Mail.Add(notify.Ready(s.wrongCodesMessage(user.Email)))
	}
	return problem.InvalidCredentials
}

// codeTakenError is the answer to the second of two requests with the same code. It has a type of its
// own, because errors.Is takes every refusal with the same code for the same.
type codeTakenError struct{}

func (codeTakenError) Error() string { return "the code was used meanwhile" }
func (codeTakenError) Unwrap() error { return problem.InvalidCredentials }

// use uses up the code and ends the count of wrong ones.
func (c *goodCode) use(ctx context.Context, tx pgx.Tx) error {
	n, err := exec(ctx, tx, "use a code", `
		UPDATE user_mfa_factors SET failed_codes = 0, last_used_step = coalesce(nullif($2::bigint, 0), last_used_step)
		 WHERE id = $1 AND confirmed_at IS NOT NULL AND ($2 = 0 OR last_used_step IS NULL OR last_used_step < $2)`, c.factor, c.step)
	if err == nil && n == 1 && c.recovery != uuid.Nil {
		n, err = exec(ctx, tx, "use a recovery code", "UPDATE user_recovery_codes SET used_at = now() WHERE id = $1 AND used_at IS NULL", c.recovery)
	}
	if err != nil {
		return err
	}
	if n == 0 {
		return codeTakenError{}
	}
	return nil
}

// withCode runs a transaction that uses up a code, if there is one, and records the refusal of a code
// that somebody else used first.
func (s *Service) withCode(ctx context.Context, client webapi.Client, user uuid.UUID, code *goodCode, change func(pgx.Tx) error) error {
	err := pgx.BeginFunc(ctx, s.Pool, change)
	if taken := (codeTakenError{}); errors.As(err, &taken) {
		method := "totp"
		if code.recovery != uuid.Nil {
			method = "recovery_code"
		}
		s.refused(ctx, client, securityevents.MFAFailed, user, map[string]any{"method": method})
	}
	return err
}

// Reauthentication proves again who is asking, before the second factor is weakened or a key issued.
type Reauthentication struct {
	CurrentPassword string `json:"current_password"`
	Code            string `json:"code"`
	RecoveryCode    string `json:"recovery_code"` // empty for the operations on keys, which do not take one
}

// Proof is a password, and a code where one was needed, that were right a moment ago.
type Proof struct {
	user, session uuid.UUID
	passwordHash  string
	code          *goodCode // nil when none was needed
}

// Reauthenticate checks who is asking for a change that another package makes. The password is
// hashed here, outside a transaction. The proof counts only once Hold has succeeded.
func (s *Service) Reauthenticate(ctx context.Context, client webapi.Client, session Session, r Reauthentication) (*Proof, error) {
	if r.RecoveryCode != "" {
		return nil, problem.Invalid("recovery_code", "Is not accepted here.")
	}
	return s.reauthenticate(ctx, client, session, r)
}

func (s *Service) reauthenticate(ctx context.Context, client webapi.Client, session Session, r Reauthentication) (*Proof, error) {
	presented := SecondFactor{Code: r.Code, RecoveryCode: r.RecoveryCode}
	var check problem.Check
	currentPassword(&check, "current_password", r.CurrentPassword)
	check.That(r.Code == "" || r.RecoveryCode == "", "code", "Send either code or recovery_code.")
	presented.check(&check)
	if err := check.Err(); err != nil {
		return nil, err
	}
	user, err := readAccount(ctx, s.Pool, accountByID, session.User.ID)
	if err != nil {
		return nil, err
	}
	needsCode := user.MFAEnabled && (session.MFAVerifiedAt == nil || time.Since(*session.MFAVerifiedAt) > recentFactor)
	if needsCode && presented == (SecondFactor{}) {
		return nil, problem.Invalid("code", "Is required, because this session gave its last code more than 10 minutes ago.")
	}
	proof, err := s.checkPassword(ctx, client, session, user, r.CurrentPassword)
	if err != nil {
		return nil, err
	}
	if needsCode { // one that is not needed is not used up
		if proof.code, err = s.checkCode(ctx, client, user.User, presented); err != nil {
			return nil, err
		}
	}
	s.succeeded(ctx, ratelimit.SecondFactor, user.ID.String())
	s.passed(ctx, ratelimit.SecondFactor, user.ID.String(), client)
	return proof, nil
}

// checkPassword compares the password of somebody who has a session already. It counts as a second
// factor, so a stolen session cannot be used to guess the password.
func (s *Service) checkPassword(ctx context.Context, client webapi.Client, session Session, user account, password string) (*Proof, error) {
	if err := s.admit(ctx, ratelimit.SecondFactor, session.User.ID.String(), client); err != nil {
		return nil, err
	}
	matches, _, err := s.Passwords.Verify(ctx, user.passwordHash, password)
	if err != nil {
		return nil, err
	}
	if !matches {
		s.refused(ctx, client, securityevents.MFAFailed, session.User.ID, map[string]any{"method": "password"})
		return nil, problem.InvalidCredentials
	}
	return &Proof{user: user.ID, session: session.ID, passwordHash: user.passwordHash}, nil
}

// Hold is the first statement of the transaction that makes the change. It locks the user and refuses
// with problem.InvalidCredentials when the password or the status has changed since the check, or
// when the code was used meanwhile, and with problem.Unauthenticated when the session was revoked. It
// uses up the code and renews mfa_verified_at of the session.
func (p *Proof) Hold(ctx context.Context, tx pgx.Tx) error {
	if err := lockUser(ctx, tx, p.user, p.passwordHash); err != nil {
		return err
	}
	if p.code != nil {
		if err := p.code.use(ctx, tx); err != nil {
			return err
		}
	}
	n, err := exec(ctx, tx, "renew the second factor of a session", `
		UPDATE sessions SET mfa_verified_at = CASE WHEN $3::boolean THEN now() ELSE mfa_verified_at END
		 WHERE id = $1 AND user_id = $2 AND revoked_at IS NULL`, p.session, p.user, p.code != nil)
	if err != nil {
		return err
	}
	if n == 0 {
		return problem.Unauthenticated
	}
	return nil
}

// Enrollment is a TOTP secret, which is shown once.
type Enrollment struct {
	Secret     string `json:"secret"`
	OtpauthURI string `json:"otpauth_uri"`
}

var errFactorExists = problem.Conflict.With("A second factor is set up. Remove it first.")

// EnrollTOTP begins an enrolment after the password was given again. It replaces an unconfirmed
// factor and refuses to replace a confirmed one.
func (s *Service) EnrollTOTP(ctx context.Context, client webapi.Client, session Session, claim *idempotency.Claim, password string) (Enrollment, error) {
	var check problem.Check
	currentPassword(&check, "current_password", password)
	if err := check.Err(); err != nil {
		return Enrollment{}, err
	}
	user, err := readAccount(ctx, s.Pool, accountByID, session.User.ID)
	if err != nil {
		return Enrollment{}, err
	}
	if user.MFAEnabled {
		return Enrollment{}, errFactorExists
	}
	proof, err := s.checkPassword(ctx, client, session, user, password)
	if err != nil {
		return Enrollment{}, err
	}
	s.succeeded(ctx, ratelimit.SecondFactor, user.ID.String())
	s.passed(ctx, ratelimit.SecondFactor, user.ID.String(), client)

	secret, id := crypto.NewTOTPSecret(), ids.New()
	err = pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := proof.Hold(ctx, tx); err != nil {
			return err
		}
		if _, err := exec(ctx, tx, "replace a factor", "DELETE FROM user_mfa_factors WHERE user_id = $1 AND confirmed_at IS NULL", user.ID); err != nil {
			return err
		}
		n, err := exec(ctx, tx, "store a factor", `INSERT INTO user_mfa_factors (id, user_id, type, secret_encrypted)
		                                           VALUES ($1, $2, 'totp', $3) ON CONFLICT (user_id, type) DO NOTHING`,
			id, user.ID, s.totp.Seal(secret, user.ID.String()))
		if err != nil {
			return err
		}
		if n == 0 { // confirmed since the look above
			return errFactorExists
		}
		return claim.Complete(ctx, tx, idempotency.Result{Status: 200, ResourceType: totpResource, ResourceID: id})
	})
	if err != nil {
		return Enrollment{}, err
	}
	var e Enrollment
	e.Secret, e.OtpauthURI = crypto.TOTPText(secret, issuer, user.Email)
	return e, nil
}

// VerifyTOTP confirms the factor. The session has then passed it and gets a new token; every other
// one becomes pending.
func (s *Service) VerifyTOTP(ctx context.Context, client webapi.Client, session Session, code string) (token string, _ error) {
	var check problem.Check
	totpCode(&check, code)
	if err := check.Err(); err != nil {
		return "", err
	}
	user := session.User.ID
	if err := s.admit(ctx, ratelimit.SecondFactor, user.String(), client); err != nil {
		return "", err
	}
	nothingWaits := problem.Conflict.With("There is no second factor that waits for its confirmation.")
	var id uuid.UUID
	var sealed []byte
	err := s.Pool.QueryRow(ctx, "SELECT id, secret_encrypted FROM user_mfa_factors WHERE user_id = $1 AND confirmed_at IS NULL", user).
		Scan(&id, &sealed)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nothingWaits
	}
	if err != nil {
		return "", fmt.Errorf("find the factor to confirm: %w", err)
	}
	secret, _, err := s.totp.Open(sealed, user.String())
	if err != nil {
		return "", fmt.Errorf("the second factor of user %s: %w", user, err)
	}
	step, ok := crypto.MatchTOTP(secret, code, time.Now(), 0)
	if !ok {
		s.refused(ctx, client, securityevents.MFAFailed, user, map[string]any{"method": "totp"})
		return "", problem.InvalidCredentials
	}
	err = pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		// The lock makes a login wait that would not know the factor yet.
		if _, err := exec(ctx, tx, "lock a user", "SELECT FROM users WHERE id = $1 FOR UPDATE", user); err != nil {
			return err
		}
		n, err := exec(ctx, tx, "confirm a factor", `UPDATE user_mfa_factors SET confirmed_at = now(), last_used_step = $2, failed_codes = 0
		                                              WHERE id = $1 AND confirmed_at IS NULL`, id, step)
		if err != nil {
			return err
		}
		if n == 0 {
			return nothingWaits
		}
		if token, err = s.renew(ctx, tx, session, passedFactor); err != nil {
			return err
		}
		if _, err := exec(ctx, tx, "ask the other sessions for the factor",
			"UPDATE sessions SET mfa_verified_at = NULL WHERE user_id = $1 AND id <> $2 AND revoked_at IS NULL", user, session.ID); err != nil {
			return err
		}
		return auditUser(ctx, tx, client, user, audit.UserTOTPEnrolled, nil)
	})
	if err != nil {
		return "", err
	}
	s.succeeded(ctx, ratelimit.SecondFactor, user.String())
	s.passed(ctx, ratelimit.SecondFactor, user.String(), client)
	return token, nil
}

// RemoveTOTP removes the factor and its recovery codes, and gives the session a new token. Without a
// factor it changes nothing, and the token is empty. Sessions that had not passed the factor end:
// without it they would count as complete, also those that had been over for long.
func (s *Service) RemoveTOTP(ctx context.Context, client webapi.Client, session Session, r Reauthentication) (token string, _ error) {
	user, err := readAccount(ctx, s.Pool, accountByID, session.User.ID)
	if err != nil {
		return "", err
	}
	if !user.MFAEnabled {
		return "", nil
	}
	proof, err := s.reauthenticate(ctx, client, session, r)
	if err != nil {
		return "", err
	}
	err = s.withCode(ctx, client, user.ID, proof.code, func(tx pgx.Tx) error {
		if err := proof.Hold(ctx, tx); err != nil {
			return err
		}
		removed, err := removeFactor(ctx, tx, user.ID)
		if err != nil || !removed {
			token = ""
			return err
		}
		if _, err := exec(ctx, tx, "end the sessions that wait for the factor", `
			UPDATE sessions SET revoked_at = now()
			 WHERE user_id = $1 AND id <> $2 AND revoked_at IS NULL AND mfa_verified_at IS NULL`, user.ID, session.ID); err != nil {
			return err
		}
		if token, err = s.renew(ctx, tx, session, noFactor); err != nil {
			return err
		}
		return auditUser(ctx, tx, client, user.ID, audit.UserTOTPRemoved, nil)
	})
	if err != nil {
		return "", err
	}
	return token, nil
}

// removeFactor reports whether there was a confirmed factor.
func removeFactor(ctx context.Context, tx pgx.Tx, user uuid.UUID) (bool, error) {
	var confirmed bool
	err := tx.QueryRow(ctx, "DELETE FROM user_mfa_factors WHERE user_id = $1 RETURNING confirmed_at IS NOT NULL", user).Scan(&confirmed)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return false, fmt.Errorf("remove a factor: %w", err)
	}
	_, err = exec(ctx, tx, "remove the recovery codes", "DELETE FROM user_recovery_codes WHERE user_id = $1", user)
	return confirmed, err
}

// CreateRecoveryCodes replaces the recovery codes. They are shown once.
func (s *Service) CreateRecoveryCodes(ctx context.Context, client webapi.Client, session Session, claim *idempotency.Claim, r Reauthentication) ([]string, error) {
	noFactor := problem.Conflict.With("There is no confirmed second factor.")
	user, err := readAccount(ctx, s.Pool, accountByID, session.User.ID)
	if err != nil {
		return nil, err
	}
	if !user.MFAEnabled {
		return nil, noFactor
	}
	proof, err := s.reauthenticate(ctx, client, session, r)
	if err != nil {
		return nil, err
	}
	codes := crypto.NewRecoveryCodes()
	err = s.withCode(ctx, client, user.ID, proof.code, func(tx pgx.Tx) error {
		if err := proof.Hold(ctx, tx); err != nil {
			return err
		}
		var factor uuid.UUID
		err := tx.QueryRow(ctx, "SELECT id FROM user_mfa_factors WHERE user_id = $1 AND confirmed_at IS NOT NULL FOR UPDATE", user.ID).Scan(&factor)
		if errors.Is(err, pgx.ErrNoRows) {
			return noFactor
		}
		if err != nil {
			return fmt.Errorf("find the factor of the recovery codes: %w", err)
		}
		if _, err := exec(ctx, tx, "remove the recovery codes", "DELETE FROM user_recovery_codes WHERE user_id = $1", user.ID); err != nil {
			return err
		}
		for _, code := range codes {
			if _, err := exec(ctx, tx, "store a recovery code", "INSERT INTO user_recovery_codes (id, user_id, code_hash) VALUES ($1, $2, $3)",
				ids.New(), user.ID, s.codes.Hash(crypto.NormalRecoveryCode(code))); err != nil {
				return err
			}
		}
		if err := claim.Complete(ctx, tx, idempotency.Result{Status: 200, ResourceType: totpResource, ResourceID: factor}); err != nil {
			return err
		}
		return auditUser(ctx, tx, client, user.ID, audit.UserRecoveryCodesCreated, nil)
	})
	if err != nil {
		return nil, err
	}
	return codes, nil
}
