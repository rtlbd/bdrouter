// Package identity holds the accounts of customers: registration, login, sessions, the second
// factor, and the personal organization of each user (docs/SECURITY.md, section 4.1;
// docs/API_SPECIFICATION.md, sections 4.4 and 4.5).
//
// Every method that takes a session or a user id works on the data of that user alone.
package identity

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/mail"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/rtlbd/bdrouter/apps/core/internal/apikeys"
	"github.com/rtlbd/bdrouter/apps/core/internal/audit"
	"github.com/rtlbd/bdrouter/apps/core/internal/notify"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/crypto"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/problem"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/webapi"
	"github.com/rtlbd/bdrouter/apps/core/internal/ratelimit"
	"github.com/rtlbd/bdrouter/apps/core/internal/securityevents"
)

// Deps are what the service works with.
type Deps struct {
	Pool      *pgxpool.Pool
	Sessions  config.Sessions
	TOTPKeys  config.Keys
	Console   *url.URL // the links in emails lead there, with the token in the fragment
	Passwords *crypto.Passwords
	Throttle  *ratelimit.Throttle
	Events    *securityevents.Recorder
	Mail      *notify.Queue
	Log       *slog.Logger

	// Invalidator ends the cache entries of keys that are revoked with an account that nobody had
	// verified. Without it they live on until apikeys.MaxCacheAge.
	Invalidator *apikeys.Invalidator
}

// Service works on customer accounts.
type Service struct {
	Deps
	tokens, emailTokens, codes, devices crypto.Hasher
	totp                                *crypto.Sealer
}

// New returns the service of a process that serves the Management API.
func New(d Deps) *Service {
	return &Service{
		Deps:        d,
		tokens:      crypto.NewHasher(d.Sessions.Key, crypto.ForSessions),
		emailTokens: crypto.NewHasher(d.Sessions.Key, crypto.ForEmailTokens),
		codes:       crypto.NewHasher(d.Sessions.Key, crypto.ForRecoveryCodes),
		devices:     crypto.NewHasher(d.Sessions.Key, crypto.ForDevices),
		totp:        crypto.NewSealer(d.TOTPKeys, crypto.ForTOTPSecrets),
	}
}

// Session is the login of a request.
type Session struct {
	ID            uuid.UUID
	User          User
	MFAVerifiedAt *time.Time // nil without a second factor, and before it was completed

	tokenHash []byte // as it was found; a new token replaces this one only
}

// User is a user as the Management API shows it.
type User struct {
	ID              uuid.UUID  `json:"id"`
	Email           string     `json:"email"`
	EmailVerifiedAt *time.Time `json:"email_verified_at"`
	DisplayName     *string    `json:"display_name"`
	Status          string     `json:"status"`
	MFAEnabled      bool       `json:"mfa_enabled"`
	CreatedAt       time.Time  `json:"created_at"`
}

// SessionView is a session as its user sees it.
type SessionView struct {
	ID         uuid.UUID `json:"id"`
	IP         *string   `json:"ip"`
	UserAgent  *string   `json:"user_agent"`
	CreatedAt  time.Time `json:"created_at"`
	LastSeenAt time.Time `json:"last_seen_at"`
	ExpiresAt  time.Time `json:"expires_at"`
	Current    bool      `json:"current"`
}

// account is a user with what a login compares.
type account struct {
	User
	passwordHash string
}

const (
	hasFactor   = `EXISTS (SELECT FROM user_mfa_factors f WHERE f.user_id = u.id AND f.confirmed_at IS NOT NULL)`
	userColumns = `u.id, u.email::text, u.email_verified_at, u.display_name, u.status, u.created_at, ` + hasFactor
)

func (u *User) fields() []any {
	return []any{&u.ID, &u.Email, &u.EmailVerifiedAt, &u.DisplayName, &u.Status, &u.CreatedAt, &u.MFAEnabled}
}

// querier is a pool or a transaction.
type querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

const (
	accountByEmail = "SELECT " + userColumns + ", u.password_hash FROM users u WHERE u.email = $1"
	accountByID    = "SELECT " + userColumns + ", u.password_hash FROM users u WHERE u.id = $1"
)

// readAccount returns the zero account when there is none.
func readAccount(ctx context.Context, db querier, query string, arg any) (account, error) {
	var a account
	err := db.QueryRow(ctx, query, arg).Scan(append(a.fields(), &a.passwordHash)...)
	if errors.Is(err, pgx.ErrNoRows) {
		return account{}, nil
	}
	if err != nil {
		return account{}, fmt.Errorf("read a user: %w", err)
	}
	return a, nil
}

const active = "active"

// lockUser is the first statement of every transaction that relies on a password that was checked
// before it. A password that was reset in between, or an account that was suspended, makes the check
// worthless.
func lockUser(ctx context.Context, tx pgx.Tx, id uuid.UUID, verifiedHash string) error {
	var hash, status string
	err := tx.QueryRow(ctx, "SELECT password_hash, status FROM users WHERE id = $1 FOR UPDATE", id).Scan(&hash, &status)
	if errors.Is(err, pgx.ErrNoRows) {
		return problem.InvalidCredentials
	}
	if err != nil {
		return fmt.Errorf("lock a user: %w", err)
	}
	if hash != verifiedHash || status != active {
		return problem.InvalidCredentials
	}
	return nil
}

// admit counts an attempt and refuses it when it comes too early.
func (s *Service) admit(ctx context.Context, attempt ratelimit.Attempt, subject string, client webapi.Client) error {
	wait, err := s.Throttle.Take(ctx, attempt, subject, client.IP)
	if err != nil {
		return fmt.Errorf("throttle %s: %w", attempt, err)
	}
	if wait > 0 {
		return problem.Throttled(wait)
	}
	return nil
}

// succeeded resets a throttle. The change is made already, so a failure must not look like one of it.
func (s *Service) succeeded(ctx context.Context, attempt ratelimit.Attempt, subject string) {
	s.Throttle.Succeeded(context.WithoutCancel(ctx), attempt, subject)
}

// passed gives an attempt that was right back to the address: see ratelimit.Throttle.Passed.
func (s *Service) passed(ctx context.Context, attempt ratelimit.Attempt, account string, client webapi.Client) {
	s.Throttle.Passed(context.WithoutCancel(ctx), attempt, account, client.IP)
}

// refused records a login or a second factor that failed.
func (s *Service) refused(ctx context.Context, client webapi.Client, kind securityevents.Kind, user uuid.UUID, detail map[string]any) {
	e := securityevents.Event{Kind: kind, ActorType: securityevents.User, IP: client.IP, Detail: detail}
	if user != uuid.Nil {
		e.ActorID = &user
	}
	s.Events.Record(ctx, e)
}

func auditUser(ctx context.Context, tx pgx.Tx, client webapi.Client, user uuid.UUID, action audit.Action, after map[string]any) error {
	return audit.Write(ctx, tx, audit.Entry{
		Actor: audit.User(user), Action: action, TargetType: "user", TargetID: user.String(), Client: client, After: after,
	})
}

func exec(ctx context.Context, tx pgx.Tx, what, sql string, args ...any) (int64, error) {
	tag, err := tx.Exec(ctx, sql, args...)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", what, err)
	}
	return tag.RowsAffected(), nil
}

// The checks of the fields that several requests have.

func emailAddress(check *problem.Check, field, typed string) string {
	address := strings.TrimSpace(typed)
	if check.Text(field, address, 1, 254) {
		// The parser also takes a name before the address, comments and quotes.
		parsed, err := mail.ParseAddress(address)
		check.That(err == nil && parsed.Address == address && !strings.ContainsFunc(address, looksASCII), field, "Must be an email address.")
	}
	return address
}

// looksASCII reports a letter that is no ASCII and whose small form is: the database takes it for that
// one. Whoever registered such an address first would occupy the one of somebody else, and every email
// for it would go to the stored spelling.
func looksASCII(r rune) bool { return r > unicode.MaxASCII && unicode.ToLower(r) <= unicode.MaxASCII }

// length counts characters and lets every one of them pass: a password is hashed as it was received.
func length(check *problem.Check, field, value string, shortest, longest int) {
	n := utf8.RuneCountInString(value)
	check.That(n >= shortest && n <= longest, field, fmt.Sprintf("Must have from %d to %d characters.", shortest, longest))
}

func newPassword(check *problem.Check, field, value string)     { length(check, field, value, 12, 128) }
func currentPassword(check *problem.Check, field, value string) { length(check, field, value, 1, 128) }
func emailToken(check *problem.Check, value string)             { length(check, "token", value, 1, 256) }

func totpCode(check *problem.Check, value string) {
	check.That(len(value) == 6 && strings.Trim(value, "0123456789") == "", "code", "Must have six digits.")
}

func recoveryCode(check *problem.Check, value string) { check.Text("recovery_code", value, 1, 64) }
