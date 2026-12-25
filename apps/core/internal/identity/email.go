package identity

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/rtlbd/bdrouter/apps/core/internal/audit"
	"github.com/rtlbd/bdrouter/apps/core/internal/notify"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/crypto"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/problem"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/webapi"
	"github.com/rtlbd/bdrouter/apps/core/internal/ratelimit"
	"github.com/rtlbd/bdrouter/apps/core/internal/securityevents"
)

// purpose says what an email token is for.
type purpose string

const (
	verifyEmail   purpose = "verify_email"
	resetPassword purpose = "reset_password"
)

// lifetimes are working defaults (OD-14).
var lifetimes = map[purpose]time.Duration{verifyEmail: 24 * time.Hour, resetPassword: time.Hour}

// newEmailToken stores a token and ends the older ones of its purpose.
func (s *Service) newEmailToken(ctx context.Context, tx pgx.Tx, user uuid.UUID, p purpose) (string, error) {
	if err := endEmailTokens(ctx, tx, user, p); err != nil {
		return "", err
	}
	token := crypto.NewToken()
	_, err := exec(ctx, tx, "store an email token", `INSERT INTO email_tokens (id, user_id, purpose, token_hash, expires_at)
	                                                 VALUES ($1, $2, $3, $4, now() + $5::interval)`,
		ids.New(), user, string(p), s.emailTokens.Hash(token), lifetimes[p])
	return token, err
}

func endEmailTokens(ctx context.Context, tx pgx.Tx, user uuid.UUID, p purpose) error {
	_, err := exec(ctx, tx, "end the older email tokens",
		"UPDATE email_tokens SET used_at = now() WHERE user_id = $1 AND purpose = $2 AND used_at IS NULL", user, string(p))
	return err
}

// ownerOf returns the user of a token, or the zero account. Whether the token still works is decided by
// useEmailToken.
func (s *Service) ownerOf(ctx context.Context, token string, p purpose) (account, error) {
	var id uuid.UUID
	err := s.Pool.QueryRow(ctx, "SELECT user_id FROM email_tokens WHERE token_hash = $1 AND purpose = $2",
		s.emailTokens.Hash(token), string(p)).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return account{}, nil
	}
	if err != nil {
		return account{}, fmt.Errorf("find an email token: %w", err)
	}
	return readAccount(ctx, s.Pool, accountByID, id)
}

// useEmailToken uses up a token, or refuses one that is used or expired.
func (s *Service) useEmailToken(ctx context.Context, tx pgx.Tx, token string, p purpose) error {
	n, err := exec(ctx, tx, "use an email token", `UPDATE email_tokens SET used_at = now()
	                                                WHERE token_hash = $1 AND purpose = $2 AND used_at IS NULL AND expires_at > now()`,
		s.emailTokens.Hash(token), string(p))
	if err != nil {
		return err
	}
	if n == 0 {
		return problem.InvalidCredentials
	}
	return nil
}

// VerifyEmail confirms an address with the token of an email and the password of the registration.
// Both must match: the owner of an address who opens the link of a registration that somebody else
// began must not confirm the password of that person. A wrong password does not use up the token.
// It returns a token for the browser, as a login does.
func (s *Service) VerifyEmail(ctx context.Context, client webapi.Client, token, password string) (device string, _ error) {
	var check problem.Check
	emailToken(&check, token)
	currentPassword(&check, "password", password)
	if err := check.Err(); err != nil {
		return "", err
	}
	if err := s.admit(ctx, ratelimit.EmailToken, "", client); err != nil {
		return "", err
	}
	user, err := s.ownerOf(ctx, token, verifyEmail)
	if err != nil {
		return "", err
	}
	// Whoever has the link gets as many guesses as at the login. They have a count of their own, so that
	// strangers who only know the address cannot use it up.
	guesses := "link " + user.ID.String()
	if user.ID != uuid.Nil {
		if err := s.admit(ctx, ratelimit.Login, guesses, client); err != nil {
			return "", err
		}
	}
	refuse := func() error {
		s.refused(ctx, client, securityevents.LoginFailed, user.ID, map[string]any{"reason": "email_verification"})
		return problem.InvalidCredentials
	}
	matches, _, err := s.Passwords.Verify(ctx, user.passwordHash, password)
	if err != nil {
		return "", err
	}
	if !matches {
		return "", refuse()
	}
	err = pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := lockUser(ctx, tx, user.ID, user.passwordHash); err != nil {
			return err
		}
		if err := s.useEmailToken(ctx, tx, token, verifyEmail); err != nil {
			return err
		}
		if _, err := exec(ctx, tx, "verify an address", `UPDATE users SET email_verified_at = coalesce(email_verified_at, now()), updated_at = now()
		                                                  WHERE id = $1`, user.ID); err != nil {
			return err
		}
		return auditUser(ctx, tx, client, user.ID, audit.UserEmailVerified, nil)
	})
	if errors.Is(err, problem.InvalidCredentials) { // the token is used or expired, or the account changed
		return "", refuse()
	}
	if err != nil {
		return "", err
	}
	s.succeeded(ctx, ratelimit.Login, guesses)
	s.passed(ctx, ratelimit.Login, user.ID.String(), client)
	s.passed(ctx, ratelimit.EmailToken, user.ID.String(), client)
	return s.device(user.Email), nil
}

// ResendVerification sends a new token to an unverified user. The answer is always the same: the
// request itself only checks the form and the throttle, and a task of the mail queue does the rest.
func (s *Service) ResendVerification(ctx context.Context, client webapi.Client, email string) (Acknowledgement, error) {
	return s.requestEmail(ctx, client, email, verifyEmail, s.verificationMessage,
		"If the address waits for its confirmation, a new email is on its way.")
}

// ForgotPassword sends a reset token to an active user, in the same way.
func (s *Service) ForgotPassword(ctx context.Context, client webapi.Client, email string) (Acknowledgement, error) {
	return s.requestEmail(ctx, client, email, resetPassword, s.resetMessage,
		"If the address belongs to an account, an email is on its way.")
}

// requestEmail must not touch the database, or its time would tell whether the address is known.
func (s *Service) requestEmail(ctx context.Context, client webapi.Client, email string, p purpose,
	write func(to, token string) notify.Message, answer string) (Acknowledgement, error) {
	var check problem.Check
	email = emailAddress(&check, "email", email)
	if err := check.Err(); err != nil {
		return Acknowledgement{}, err
	}
	// Each purpose has a count of its own. A stranger who uses up the requests for a new password sends
	// the owner a link each time, but one for a confirmation sends nothing to a verified address.
	if err := s.admit(ctx, ratelimit.EmailRequest, string(p)+" "+strings.ToLower(email), client); err != nil {
		return Acknowledgement{}, err
	}
	queued := s.Mail.Offer(func(ctx context.Context) (message notify.Message, send bool, err error) {
		err = pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
			user, err := readAccount(ctx, tx, accountByEmail+" FOR UPDATE", email)
			if err != nil || user.ID == uuid.Nil || user.Status != active || (p == verifyEmail && user.EmailVerifiedAt != nil) {
				return err
			}
			token, err := s.newEmailToken(ctx, tx, user.ID, p)
			if err != nil {
				return err
			}
			// To the stored address: what was typed may only look equal to the database.
			message, send = write(user.Email, token), true
			return nil
		})
		return message, send && err == nil, err
	})
	if !queued { // says nothing about the address either
		return Acknowledgement{}, fmt.Errorf("the mail queue is full: %w", problem.Unavailable(time.Minute))
	}
	return Acknowledgement{Message: answer}, nil
}

// ResetPassword sets a password with a token and revokes every session. The second factor stays. An
// address that was not verified is verified by it, and then a second factor is removed and API keys are
// revoked too: nobody knows who made them. The email that follows names the active keys by name and prefix.
// It returns a token for the browser, as a login does.
func (s *Service) ResetPassword(ctx context.Context, client webapi.Client, token, password string) (device string, _ error) {
	var check problem.Check
	emailToken(&check, token)
	newPassword(&check, "new_password", password)
	if err := check.Err(); err != nil {
		return "", err
	}
	if err := s.admit(ctx, ratelimit.EmailToken, "", client); err != nil {
		return "", err
	}
	user, err := s.ownerOf(ctx, token, resetPassword)
	if err != nil {
		return "", err
	}
	if user.ID == uuid.Nil { // the token has 256 bits, so the time may tell that it is unknown
		return "", problem.InvalidCredentials
	}
	hash, err := s.Passwords.Hash(ctx, password)
	if err != nil {
		return "", err
	}

	var keys []keyName
	var revoked []string
	err = pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		var status string
		var verified bool
		if err := tx.QueryRow(ctx, "SELECT status, email_verified_at IS NOT NULL FROM users WHERE id = $1 FOR UPDATE", user.ID).
			Scan(&status, &verified); err != nil {
			return fmt.Errorf("lock a user: %w", err)
		}
		if status != active {
			return problem.InvalidCredentials
		}
		if err := s.useEmailToken(ctx, tx, token, resetPassword); err != nil {
			return err
		}
		if err := endEmailTokens(ctx, tx, user.ID, resetPassword); err != nil {
			return err
		}
		if _, err := exec(ctx, tx, "reset a password", `UPDATE users SET password_hash = $2, updated_at = now(),
		                                                       email_verified_at = coalesce(email_verified_at, now())
		                                                 WHERE id = $1`, user.ID, hash); err != nil {
			return err
		}
		var after map[string]any
		if verified {
			if err := revokeSessions(ctx, tx, user.ID, uuid.Nil); err != nil {
				return err
			}
		} else {
			if revoked, err = disown(ctx, tx, user.ID); err != nil {
				return err
			}
			after = map[string]any{"email_verified": true, "mfa_enabled": false, "revoked_api_keys": append([]string{}, revoked...)}
		}
		if keys, err = activeKeys(ctx, tx, user.ID); err != nil {
			return err
		}
		return auditUser(ctx, tx, client, user.ID, audit.UserPasswordReset, after)
	})
	if err != nil {
		return "", err
	}
	s.forgetKeys(ctx, revoked)
	s.succeeded(ctx, ratelimit.Login, strings.ToLower(user.Email))
	s.passed(ctx, ratelimit.EmailToken, user.ID.String(), client)
	s.passwordRight(ctx, user)
	s.Mail.Add(notify.Ready(s.passwordWasResetMessage(user.Email, keys)))
	return s.device(user.Email), nil
}

// keyName is what tells its owner which key is meant.
type keyName struct{ Name, Prefix string }

// activeKeys returns the keys that still work in the organizations of the user.
func activeKeys(ctx context.Context, tx pgx.Tx, user uuid.UUID) ([]keyName, error) {
	rows, err := tx.Query(ctx, `
		SELECT name, key_prefix FROM api_keys
		 WHERE org_id IN (SELECT org_id FROM organization_members WHERE user_id = $1)
		   AND status = 'active' AND (expires_at IS NULL OR expires_at > now())
		 ORDER BY id`, user)
	if err != nil {
		return nil, fmt.Errorf("list the active keys: %w", err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowToStructByPos[keyName])
	if err != nil {
		return nil, fmt.Errorf("list the active keys: %w", err)
	}
	return keys, nil
}

// passwordRight resets the throttle of the second factor for a user who has none. The others have wrong
// codes in the same count, and a password, or a mailbox, must not be enough to try codes without end.
func (s *Service) passwordRight(ctx context.Context, user account) {
	if !user.MFAEnabled {
		s.succeeded(ctx, ratelimit.SecondFactor, user.ID.String())
	}
}

// ChangePassword sets a password, gives the session a new token and revokes every other one. A link that
// would replace the new password ends.
func (s *Service) ChangePassword(ctx context.Context, client webapi.Client, session Session, current, next string) (token string, _ error) {
	var check problem.Check
	currentPassword(&check, "current_password", current)
	newPassword(&check, "new_password", next)
	if err := check.Err(); err != nil {
		return "", err
	}
	user, err := readAccount(ctx, s.Pool, accountByID, session.User.ID)
	if err != nil {
		return "", err
	}
	proof, err := s.checkPassword(ctx, client, session, user, current)
	if err != nil {
		return "", err
	}
	s.passwordRight(ctx, user)
	s.passed(ctx, ratelimit.SecondFactor, user.ID.String(), client)
	hash, err := s.Passwords.Hash(ctx, next)
	if err != nil {
		return "", err
	}
	err = pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := proof.Hold(ctx, tx); err != nil {
			return err
		}
		if _, err := exec(ctx, tx, "change a password", "UPDATE users SET password_hash = $2, updated_at = now() WHERE id = $1", user.ID, hash); err != nil {
			return err
		}
		if err := endEmailTokens(ctx, tx, user.ID, resetPassword); err != nil {
			return err
		}
		if token, err = s.renew(ctx, tx, session, keepFactor); err != nil {
			return err
		}
		if err := revokeSessions(ctx, tx, user.ID, session.ID); err != nil {
			return err
		}
		return auditUser(ctx, tx, client, user.ID, audit.UserPasswordChanged, nil)
	})
	if err != nil {
		return "", err
	}
	return token, nil
}

// The messages. A link has its token in the fragment, which a browser does not send to a server.

func (s *Service) link(path, token string) string {
	return s.Console.String() + "/" + path + "#token=" + token
}

func (s *Service) verificationMessage(to, token string) notify.Message {
	return notify.Message{To: to, Subject: "Confirm your email address", Text: "Hello,\n\n" +
		"somebody signed up at BDRouter with this address. If it was you, confirm the address with this link and the\n" +
		"password that you chose:\n\n" + s.link("verify-email", token) + "\n\n" +
		"The link works once, for 24 hours. If it was not you, ignore this email.\n"}
}

func (s *Service) knownAddressMessage(to string) notify.Message {
	return notify.Message{To: to, Subject: "You have an account already", Text: "Hello,\n\n" +
		"somebody tried to sign up at BDRouter with this address, which has an account already. If it was you, sign in\n" +
		"at " + s.Console.String() + " or ask there for a new password. Nothing was changed.\n\n" +
		"If it was not you, ignore this email.\n"}
}

func (s *Service) resetMessage(to, token string) notify.Message {
	return notify.Message{To: to, Subject: "Set a new password", Text: "Hello,\n\n" +
		"somebody asked for a new password for your account at BDRouter. If it was you, set it with this link:\n\n" +
		s.link("reset-password", token) + "\n\n" +
		"The link works once, for one hour. If it was not you, ignore this email. Your password stays as it is.\n"}
}

func (s *Service) passwordWasResetMessage(to string, keys []keyName) notify.Message {
	var text strings.Builder
	text.WriteString("Hello,\n\nthe password of your account at BDRouter was set anew, and every session has ended.\n\n")
	if len(keys) == 0 {
		text.WriteString("The account has no active API key.\n")
	} else {
		text.WriteString("These API keys still work. Revoke each one that you do not know:\n\n")
		for _, key := range keys {
			fmt.Fprintf(&text, "- %s (%s)\n", key.Name, key.Prefix)
		}
	}
	text.WriteString("\nIf it was not you, ask for a new password at " + s.Console.String() + " at once and secure your mailbox.\n")
	return notify.Message{To: to, Subject: "Your password was changed", Text: text.String()}
}

func (s *Service) wrongCodesMessage(to string) notify.Message {
	return notify.Message{To: to, Subject: "Somebody may know your password", Text: "Hello,\n\n" +
		fmt.Sprintf("somebody entered %d wrong codes in a row for your account at BDRouter. The password was right.\n", FailedCodesForNotice) +
		"If it was not you, change your password at " + s.Console.String() + " now.\n"}
}
