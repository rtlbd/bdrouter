package identity

import (
	"context"
	"crypto/rand"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/rtlbd/bdrouter/apps/core/internal/audit"
	"github.com/rtlbd/bdrouter/apps/core/internal/idempotency"
	"github.com/rtlbd/bdrouter/apps/core/internal/notify"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/problem"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/settings"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/webapi"
	"github.com/rtlbd/bdrouter/apps/core/internal/ratelimit"
	"github.com/rtlbd/bdrouter/apps/core/internal/wallet"
)

// Registration is the body of POST /auth/register.
type Registration struct {
	Email       string `json:"email"`
	Password    string `json:"password"`
	DisplayName string `json:"display_name"`
}

// Acknowledgement is an answer that does not tell whether an account exists.
type Acknowledgement struct {
	Message string `json:"message"`
}

// RegistrationTakes is the shortest time of a registration that was accepted. The work for a known
// address differs from that for a new one, and the time of the answer must not tell.
const RegistrationTakes = 500 * time.Millisecond

// AdmitRegistration counts an attempt to register, before anything is stored about it. A text that is no
// address is refused at once.
func (s *Service) AdmitRegistration(ctx context.Context, client webapi.Client, email string) error {
	var check problem.Check
	email = emailAddress(&check, "email", email)
	if err := check.Err(); err != nil {
		return err
	}
	return s.admit(ctx, ratelimit.Registration, strings.ToLower(email), client)
}

// Register creates the user, the personal organization with its owner and its wallet, and an email
// token. A user of the address who never verified it and never logged in gets the new password and the
// new name, and older links end: whoever registered an address of somebody else must not have chosen the
// password of the later account. For every other known address it changes nothing and sends a notice there
// instead. That includes an account that was used while no verification was required: whoever registers
// its address may be a stranger, and only a reset proves the opposite. The answer is the same in all
// cases and takes at least RegistrationTakes.
func (s *Service) Register(ctx context.Context, client webapi.Client, claim *idempotency.Claim, r Registration) (Acknowledgement, error) {
	began := time.Now()
	var check problem.Check
	r.Email = emailAddress(&check, "email", r.Email)
	newPassword(&check, "password", r.Password)
	r.DisplayName = strings.TrimSpace(r.DisplayName)
	check.Text("display_name", r.DisplayName, 1, 100)
	if err := check.Err(); err != nil {
		return Acknowledgement{}, err
	}
	hash, err := s.Passwords.Hash(ctx, r.Password)
	if err != nil {
		return Acknowledgement{}, err
	}

	answer := Acknowledgement{Message: "If the address can be registered, an email is on its way. Open the link in it to continue."}
	var message notify.Message
	err = pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		policy, err := settings.ReadPolicy(ctx, tx)
		if err != nil {
			return err
		}
		id, org := ids.New(), ids.New()
		// Waits for another registration of the address that is under way.
		n, err := exec(ctx, tx, "create a user", `INSERT INTO users (id, email, password_hash, display_name)
		                                          VALUES ($1, $2, $3, $4) ON CONFLICT (email) DO NOTHING`, id, r.Email, hash, r.DisplayName)
		if err != nil {
			return err
		}
		var after map[string]any
		if n == 1 {
			if err := openOrganization(ctx, tx, org, id, r.DisplayName); err != nil {
				return err
			}
		} else {
			known, err := readAccount(ctx, tx, accountByEmail+" FOR UPDATE", r.Email)
			if err != nil {
				return err
			}
			used, err := loggedIn(ctx, tx, known.ID)
			if err != nil {
				return err
			}
			if known.EmailVerifiedAt != nil || known.Status != active || !policy.EmailVerificationRequired || used {
				message = s.knownAddressMessage(known.Email)
				if err := claim.Complete(ctx, tx, idempotency.Result{Status: 202, Body: answer}); err != nil {
					return err
				}
				return rehearseAudit(ctx, tx, client, known.ID)
			}
			id, r.Email = known.ID, known.Email
			if _, err := exec(ctx, tx, "register a user again", `UPDATE users SET password_hash = $2, display_name = $3, updated_at = now()
			                                                      WHERE id = $1`, id, hash, r.DisplayName); err != nil {
				return err
			}
			after = map[string]any{"repeated": true}
		}
		token, err := s.newEmailToken(ctx, tx, id, verifyEmail)
		if err != nil {
			return err
		}
		message = s.verificationMessage(r.Email, token)
		if err := claim.Complete(ctx, tx, idempotency.Result{Status: 202, Body: answer}); err != nil {
			return err
		}
		return auditUser(ctx, tx, client, id, audit.UserRegistered, after)
	})
	if err != nil {
		return Acknowledgement{}, err
	}
	s.Mail.Offer(notify.Ready(message))

	select {
	case <-time.After(time.Until(began.Add(RegistrationTakes))):
		return answer, nil
	case <-ctx.Done():
		return Acknowledgement{}, ctx.Err()
	}
}

// rehearseAudit writes the audit row of a registration and takes it back. The other registrations wait for
// the end of the log, and are refused when it stays busy, so this one has to do the same.
func rehearseAudit(ctx context.Context, tx pgx.Tx, client webapi.Client, user uuid.UUID) error {
	rehearsal, err := tx.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin a rehearsal: %w", err)
	}
	if err := auditUser(ctx, rehearsal, client, user, audit.UserRegistered, nil); err != nil {
		return err // which rolls everything back
	}
	if err := rehearsal.Rollback(ctx); err != nil {
		return fmt.Errorf("take a rehearsal back: %w", err)
	}
	return nil
}

// loggedIn reports whether an account was ever used. Nothing can belong to one that was not: no session,
// no second factor and no API key.
func loggedIn(ctx context.Context, tx pgx.Tx, user uuid.UUID) (used bool, _ error) {
	if err := tx.QueryRow(ctx, "SELECT last_login_at IS NOT NULL FROM users WHERE id = $1", user).Scan(&used); err != nil {
		return false, fmt.Errorf("find the last login: %w", err)
	}
	return used, nil
}

// openOrganization creates the personal organization of a new user, with its wallet.
func openOrganization(ctx context.Context, tx pgx.Tx, org, owner uuid.UUID, name string) error {
	slug := "p-" + strings.ToLower(rand.Text()[:16]) // 80 random bits, and nothing about the user
	if _, err := exec(ctx, tx, "create an organization", "INSERT INTO organizations (id, name, slug) VALUES ($1, $2, $3)", org, name, slug); err != nil {
		return err
	}
	if _, err := exec(ctx, tx, "add the owner", "INSERT INTO organization_members (org_id, user_id, role) VALUES ($1, $2, 'owner')", org, owner); err != nil {
		return err
	}
	return wallet.Open(ctx, tx, org)
}

// disown removes what could let the person who set up an account keep using it after somebody else
// has proved to own its address with a reset: the second factor, the sessions and the API keys. It returns the
// prefixes of the keys.
func disown(ctx context.Context, tx pgx.Tx, user uuid.UUID) ([]string, error) {
	if _, err := removeFactor(ctx, tx, user); err != nil {
		return nil, err
	}
	if err := revokeSessions(ctx, tx, user, uuid.Nil); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `
		UPDATE api_keys SET status = 'revoked', revoked_at = now()
		 WHERE status = 'active' AND org_id IN (SELECT org_id FROM organization_members WHERE user_id = $1)
		RETURNING key_prefix`, user)
	if err != nil {
		return nil, fmt.Errorf("revoke the keys of an unverified user: %w", err)
	}
	prefixes, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("revoke the keys of an unverified user: %w", err)
	}
	return prefixes, nil
}

// forgetKeys removes revoked keys from the authentication cache, after the commit.
func (s *Service) forgetKeys(ctx context.Context, prefixes []string) {
	for _, prefix := range prefixes {
		if s.Invalidator == nil {
			s.Log.Warn("a revoked key stays in the cache until its entry ends", "key_prefix", prefix)
			continue
		}
		s.Invalidator.Forget(ctx, prefix)
	}
}
