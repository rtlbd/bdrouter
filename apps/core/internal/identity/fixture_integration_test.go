//go:build integration

package identity

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/rtlbd/bdrouter/apps/core/internal/apikeys"
	"github.com/rtlbd/bdrouter/apps/core/internal/notify"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/crypto"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/problem"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/valkey/valkeytest"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/webapi"
	"github.com/rtlbd/bdrouter/apps/core/internal/ratelimit"
	"github.com/rtlbd/bdrouter/apps/core/internal/securityevents"
	"github.com/rtlbd/bdrouter/apps/core/migrations/migrationstest"
)

const (
	password    = "dev-only-password-one"
	newPassPhr  = "dev-only-password-two"
	wrongSecret = "dev-only-wrong-password"
)

// env is a service with its database, and a mailbox that receives what it sends.
type env struct {
	*Service
	t          *testing.T
	jobs       *pgxpool.Pool // role bdrouter_worker
	owner      *pgxpool.Pool // may do everything, also move the time of a row
	statements atomic.Int64  // of the service
	inbox      chan notify.Message
	logged     syncBuilder
	valkey     func(context.Context, string) error // SET of a key, for the cache test
}

type syncBuilder struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncBuilder) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuilder) String() string { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

// Send implements notify.Mailer.
func (e *env) Send(_ context.Context, m notify.Message) error { e.inbox <- m; return nil }

// TraceQueryStart and TraceQueryEnd implement pgx.QueryTracer.
func (e *env) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	e.statements.Add(1)
	return ctx
}
func (e *env) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func pool(t *testing.T, address config.Database, tracer pgx.QueryTracer) *pgxpool.Pool {
	t.Helper()
	c, err := pgxpool.ParseConfig(address.Reveal())
	if err != nil {
		t.Fatal(err)
	}
	c.ConnConfig.Tracer, c.MaxConns = tracer, 12
	p, err := pgxpool.NewWithConfig(t.Context(), c)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	return p
}

func newEnv(t *testing.T) *env {
	t.Helper()
	t.Parallel() // each has a database of its own, and addresses and users of its own in Valkey
	roles := migrationstest.New(t)
	e := &env{t: t, inbox: make(chan notify.Message, 100)}
	e.owner, e.jobs = pool(t, roles.Owner, nil), pool(t, roles.Worker, nil)
	log := slog.New(slog.NewTextHandler(&e.logged, nil))
	registry := prometheus.NewRegistry()
	client := valkeytest.Open(t)
	e.valkey = func(ctx context.Context, key string) error {
		return client.Do(ctx, client.B().Set().Key(key).Value("x").ExSeconds(60).Build()).Error()
	}
	app := pool(t, roles.App, e)
	queue := notify.NewQueue(e, log, registry)
	console, _ := url.Parse("https://console.example")
	sessions := config.Sessions{Key: config.NewSecret("dev-only-customer-session-key-000000"), Idle: 14 * 24 * time.Hour, Lifetime: 30 * 24 * time.Hour}
	e.Service = New(Deps{
		Pool: app, Sessions: sessions, Console: console, Passwords: crypto.NewPasswords(4), Mail: queue, Log: log,
		TOTPKeys:    config.Keys{Version: 1, Current: config.NewSecret("dev-only-customer-totp-key-000000000")},
		Throttle:    ratelimit.NewThrottle(client, crypto.NewHasher(sessions.Key, crypto.ForThrottles), "customer", log, registry),
		Events:      securityevents.NewRecorder(app, log, registry),
		Invalidator: apikeys.NewInvalidator(client, log, registry),
	})
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = queue.Run(ctx) }()
	t.Cleanup(func() { stop(); <-done })
	return e
}

// client returns the origin of a request, each time from another network, so that only the tests of the
// throttle meet its limits per address.
func client() webapi.Client {
	var address [16]byte
	binary.BigEndian.PutUint64(address[:], rand.Uint64())
	address[0], address[1] = 0x20, 0x01
	return webapi.Client{IP: netip.AddrFrom16(address), UserAgent: "test"}
}

func newEmail() string { return "dev-only-" + ids.New().String() + "@example.invalid" }

func (e *env) exec(sql string, args ...any) int64 {
	e.t.Helper()
	tag, err := e.owner.Exec(e.t.Context(), sql, args...)
	if err != nil {
		e.t.Fatalf("%s: %v", sql, err)
	}
	return tag.RowsAffected()
}

func one[T any](e *env, sql string, args ...any) T {
	e.t.Helper()
	rows, _ := e.owner.Query(e.t.Context(), sql, args...)
	v, err := pgx.CollectExactlyOneRow(rows, pgx.RowTo[T])
	if err != nil {
		e.t.Fatalf("%s: %v", sql, err)
	}
	return v
}

func (e *env) verificationRequired(required bool) {
	e.exec("UPDATE system_settings SET value = to_jsonb($1::boolean) WHERE key = 'email_verification_required'", required)
}

var hashOnce = sync.OnceValue(func() string {
	hash, _ := crypto.NewPasswords(1).Hash(context.Background(), password)
	return hash
})

// user creates an account with the constant password, as a registration does.
func (e *env) user(verified bool) User {
	e.t.Helper()
	id := ids.New()
	err := pgx.BeginFunc(e.t.Context(), e.owner, func(tx pgx.Tx) error {
		if _, err := tx.Exec(e.t.Context(), `INSERT INTO users (id, email, password_hash, display_name, email_verified_at)
		                                     VALUES ($1, $2, $3, 'A', CASE WHEN $4 THEN now() END)`, id, newEmail(), hashOnce(), verified); err != nil {
			return err
		}
		return openOrganization(e.t.Context(), tx, ids.New(), id, "A")
	})
	if err != nil {
		e.t.Fatal(err)
	}
	return e.read(id)
}

func (e *env) read(id uuid.UUID) User {
	e.t.Helper()
	a, err := readAccount(e.t.Context(), e.owner, accountByID, id)
	if err != nil {
		e.t.Fatal(err)
	}
	return a.User
}

func (e *env) org(user uuid.UUID) uuid.UUID {
	e.t.Helper()
	return one[uuid.UUID](e, "SELECT org_id FROM organization_members WHERE user_id = $1", user)
}

func (e *env) key(user uuid.UUID, name string) apikeys.Key {
	e.t.Helper()
	key := apikeys.Generate()
	e.exec(`INSERT INTO api_keys (id, org_id, created_by, name, key_prefix, secret_hash, pepper_version, last4, scopes)
	        VALUES ($1, $2, $3, $4, $5, 'x', 1, $6, '{inference}')`, ids.New(), e.org(user), user, name, key.Prefix(), key.Last4())
	return key
}

// login signs in and returns the session as the router finds it.
func (e *env) login(u User) (token string, session Session) {
	e.t.Helper()
	token, _, err := e.Login(e.t.Context(), client(), Credentials{Email: u.Email, Password: password})
	if err != nil {
		e.t.Fatal(err)
	}
	return token, e.session(token)
}

func (e *env) session(token string) Session {
	e.t.Helper()
	session, _, err := e.FindSession(e.t.Context(), token)
	if err != nil {
		e.t.Fatalf("find the session: %v", err)
	}
	return session
}

// authenticator is the app on the phone of a user.
type authenticator struct {
	e      *env
	user   uuid.UUID
	secret []byte
}

// code returns a code that was not used yet. It moves the memory of the last one, not the clock.
func (a authenticator) code() string {
	a.e.t.Helper()
	a.e.exec("UPDATE user_mfa_factors SET last_used_step = NULL WHERE user_id = $1", a.user)
	return crypto.TOTPCode(a.secret, time.Now())
}

func (a authenticator) wrong() string {
	for n := 0; ; n++ {
		code := fmt.Sprintf("%06d", n)
		if _, ok := crypto.MatchTOTP(a.secret, code, time.Now(), 0); !ok {
			if _, ok := crypto.MatchTOTP(a.secret, code, time.Now().Add(30*time.Second), 0); !ok {
				return code
			}
		}
	}
}

// factor gives a user a confirmed second factor. Sessions keep their state.
func (e *env) factor(user uuid.UUID) authenticator {
	e.t.Helper()
	secret := crypto.NewTOTPSecret()
	e.exec("INSERT INTO user_mfa_factors (id, user_id, type, secret_encrypted, confirmed_at) VALUES ($1, $2, 'totp', $3, now())",
		ids.New(), user, e.totp.Seal(secret, user.String()))
	return authenticator{e, user, secret}
}

// recoveryCodes stores new codes.
func (e *env) recoveryCodes(user uuid.UUID) []string {
	e.t.Helper()
	codes := crypto.NewRecoveryCodes()
	for _, code := range codes {
		e.exec("INSERT INTO user_recovery_codes (id, user_id, code_hash) VALUES ($1, $2, $3)", ids.New(), user, e.codes.Hash(crypto.NormalRecoveryCode(code)))
	}
	return codes
}

// passed marks a session as one that gave a code so long ago.
func (e *env) passed(session *Session, ago time.Duration) {
	e.t.Helper()
	at := time.Now().Add(-ago)
	e.exec("UPDATE sessions SET mfa_verified_at = $2 WHERE id = $1", session.ID, at)
	session.MFAVerifiedAt = &at
}

func (e *env) mail(to string) notify.Message {
	e.t.Helper()
	select {
	case m := <-e.inbox:
		if m.To != to {
			e.t.Fatalf("an email to %s, want %s", m.To, to)
		}
		return m
	case <-time.After(10 * time.Second):
		e.t.Fatal("no email came")
		return notify.Message{}
	}
}

func (e *env) noMail() {
	e.t.Helper()
	select {
	case m := <-e.inbox:
		e.t.Errorf("an email came: %+v", m)
	case <-time.After(200 * time.Millisecond):
	}
}

func tokenIn(t *testing.T, m notify.Message) string {
	t.Helper()
	_, rest, found := strings.Cut(m.Text, "#token=")
	token, _, _ := strings.Cut(rest, "\n")
	if !found || len(token) != 43 {
		t.Fatalf("no token in %q", m.Text)
	}
	return token
}

// events returns the security events of a user, oldest first, and forgets them for the next call.
func (e *env) events(user uuid.UUID) string {
	e.t.Helper()
	rows, _ := e.owner.Query(e.t.Context(), "SELECT concat_ws(' ', kind, detail) FROM security_events WHERE actor_id = $1 ORDER BY id", user)
	events, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		e.t.Fatal(err)
	}
	e.exec("DELETE FROM security_events WHERE actor_id = $1", user)
	return strings.Join(events, "\n")
}

// audited returns the actions in the audit log about a user, oldest first.
func (e *env) audited(target uuid.UUID) string {
	e.t.Helper()
	rows, _ := e.owner.Query(e.t.Context(), "SELECT concat_ws(' ', action, before, after) FROM audit_logs WHERE target_id = $1 ORDER BY seq", target.String())
	actions, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		e.t.Fatal(err)
	}
	return strings.Join(actions, "\n")
}

// guess makes wrong attempts until the next one has to wait for longer than a second, and returns how many
// were compared. The first wait is one second, which a slow machine outlasts before the test has looked.
func guess(t *testing.T, wrong error, try func() error) (compared int) {
	t.Helper()
	for compared < 9 {
		err := try()
		refusal := (*problem.Error)(nil)
		switch {
		case errors.Is(err, wrong):
			compared++
		case !errors.Is(err, problem.Throttled(0)) || !errors.As(err, &refusal) || compared < 5:
			t.Fatalf("after %d wrong attempts: %v", compared, err)
		case refusal.RetryAfter > 1500*time.Millisecond:
			return compared
		default:
			time.Sleep(20 * time.Millisecond)
		}
	}
	t.Fatalf("%d wrong attempts without a longer wait", compared)
	return compared
}
