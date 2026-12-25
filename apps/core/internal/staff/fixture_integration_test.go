//go:build integration

package staff

import (
	"bytes"
	"context"
	"encoding/base32"
	"errors"
	"log/slog"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/crypto"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/database"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/problem"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/valkey/valkeytest"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/webapi"
	"github.com/rtlbd/bdrouter/apps/core/internal/ratelimit"
	"github.com/rtlbd/bdrouter/apps/core/internal/securityevents"
	"github.com/rtlbd/bdrouter/apps/core/migrations/migrationstest"
)

const password = "dev-only-first-password"

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

type fixture struct {
	*testing.T
	*Service
	operator *Operator
	registry *prometheus.Registry
	owner    *pgx.Conn     // moves the time and sees everything
	other    *pgxpool.Pool // role bdrouter_app
	jobs     *pgxpool.Pool // role bdrouter_worker
	logs     *syncBuffer
	client   webapi.Client
}

func setup(t *testing.T) *fixture {
	t.Helper()
	roles := migrationstest.New(t)
	open := func(db config.Database) *pgxpool.Pool {
		pool, err := database.OpenPool(t.Context(), db)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(pool.Close)
		return pool
	}
	pool := open(roles.Staff)
	f := &fixture{T: t, other: open(roles.App), jobs: open(roles.Worker), owner: migrationstest.Connect(t, roles.Owner), logs: &syncBuffer{},
		client: webapi.Client{IP: netip.MustParseAddr("192.0.2.7"), UserAgent: "test"}}
	log := slog.New(slog.NewTextHandler(f.logs, nil))
	registry := prometheus.NewRegistry()
	f.registry = registry
	// The key is new in every test, so that the tests share no counter in Valkey.
	key := config.NewSecret("dev-only-session-key-" + ids.New().String())
	passwords := crypto.NewPasswords(2)
	f.Service = New(Deps{
		Pool: pool, Sessions: config.Sessions{Key: key, Idle: 30 * time.Minute, Lifetime: 12 * time.Hour}, TOTPKeys: totpKeys(1, "one"),
		Passwords: passwords, Events: securityevents.NewRecorder(pool, log, registry), Log: log,
		Throttle: ratelimit.NewThrottle(valkeytest.Open(t), crypto.NewHasher(key, crypto.ForThrottles), "staff", log, registry),
	}, registry)
	f.operator = NewOperator(pool, passwords)
	return f
}

func totpKeys(version int, name string) config.Keys {
	return config.Keys{Version: version, Current: config.NewSecret("dev-only-totp-key-of-32-bytes-" + name)}
}

func (f *fixture) exec(sql string, args ...any) {
	f.Helper()
	if _, err := f.owner.Exec(f.Context(), sql, args...); err != nil {
		f.Fatal(err)
	}
}

// one returns a single value as text.
func (f *fixture) one(sql string, args ...any) string {
	f.Helper()
	var value *string
	if err := f.owner.QueryRow(f.Context(), "SELECT ("+sql+")::text", args...).Scan(&value); err != nil {
		f.Fatal(err)
	}
	if value == nil {
		return "null"
	}
	return *value
}

func (f *fixture) want(got, want any, what string) {
	f.Helper()
	if got != want {
		f.Errorf("%s: got %v, want %v", what, got, want)
	}
}

func (f *fixture) wantErr(err, want error, what string) {
	f.Helper()
	if !errors.Is(err, want) || want == nil && err != nil {
		f.Errorf("%s: got %v, want %v", what, err, want)
	}
}

func (f *fixture) must(err error) {
	f.Helper()
	if err != nil {
		f.Fatal(err)
	}
}

func (f *fixture) alertCount(event string) float64 {
	f.Helper()
	families, err := f.registry.Gather()
	f.must(err)
	for _, family := range families {
		for _, metric := range family.GetMetric() {
			if family.GetName() == "bdrouter_staff_alerts_total" && metric.GetLabel()[0].GetValue() == event {
				return metric.GetCounter().GetValue()
			}
		}
	}
	return 0
}

// audited returns the actions on a staff user, oldest first.
func (f *fixture) audited(id uuid.UUID) string {
	f.Helper()
	return f.one("SELECT string_agg(actor_type || ' ' || replace(action, 'staff_user.', ''), ', ' ORDER BY seq) FROM audit_logs WHERE target_id = $1", id.String())
}

// person is a staff user who knows the password and has a phone.
type person struct {
	id     uuid.UUID
	email  string
	secret []byte
}

var cheapHash = sync.OnceValues(func() (string, error) { return crypto.NewPasswords(1).Hash(context.Background(), password) })

// person inserts an active staff user. With a factor, the secret is stored and confirmed.
func (f *fixture) person(role Role, withFactor bool) *person {
	f.Helper()
	hash, err := cheapHash()
	f.must(err)
	p := &person{id: ids.New()}
	p.email = "dev-only-" + p.id.String() + "@example.invalid"
	f.exec("INSERT INTO staff_users (id, email, password_hash, role) VALUES ($1, $2, $3, $4)", p.id, p.email, hash, role)
	if withFactor {
		p.secret = crypto.NewTOTPSecret()
		f.exec("UPDATE staff_users SET totp_secret_encrypted = $2, totp_confirmed_at = now() WHERE id = $1", p.id, f.totp.Seal(p.secret, p.id.String()))
	}
	return p
}

// code returns a code that the server has not accepted yet: the window has three steps, and the
// server forgets the last one when the owner asks for it.
func (f *fixture) code(p *person) string {
	f.Helper()
	f.exec("UPDATE staff_users SET last_used_step = NULL WHERE id = $1", p.id)
	return crypto.TOTPCode(p.secret, time.Now())
}

func wrongCode(p *person) string {
	taken := map[string]bool{}
	for i := -3; i <= 3; i++ {
		taken[crypto.TOTPCode(p.secret, time.Now().Add(time.Duration(i)*30*time.Second))] = true
	}
	for _, code := range []string{"000000", "111111", "222222", "333333", "444444", "555555", "666666", "777777"} {
		if !taken[code] {
			return code
		}
	}
	panic("no wrong code")
}

// pending logs in with the password.
func (f *fixture) pending(p *person) (token string, _ Session) {
	f.Helper()
	token, result, err := f.Login(f.Context(), f.client, Credentials{Email: p.email, Password: password})
	f.must(err)
	f.want(result, LoginResult{MFARequired: true, TOTPConfirmed: p.secret != nil}, "answer to the password")
	return token, f.find(token, false)
}

// login goes through both steps.
func (f *fixture) login(p *person) (token string, _ Session) {
	f.Helper()
	_, session := f.pending(p)
	token, _, err := f.CompleteLogin(f.Context(), f.client, session, SecondFactor{Code: f.code(p)})
	f.must(err)
	return token, f.find(token, true)
}

func (f *fixture) find(token string, complete bool) Session {
	f.Helper()
	session, isComplete, err := f.FindSession(f.Context(), token)
	f.must(err)
	f.want(isComplete, complete, "complete")
	return session
}

// free lets a test try more often than the throttle allows.
func (f *fixture) free(p *person) {
	f.Helper()
	f.Throttle.Succeeded(f.Context(), ratelimit.SecondFactor, p.id.String())
	f.Throttle.Succeeded(f.Context(), ratelimit.Login, p.email)
}

// whileLocked holds the row of a staff user, starts run, waits until run waits for the row, makes
// the change, commits, and returns what run returned.
func (f *fixture) whileLocked(id uuid.UUID, run func() error, change string, args ...any) error {
	f.Helper()
	tx, err := f.owner.Begin(f.Context())
	f.must(err)
	defer func() { _ = tx.Rollback(context.WithoutCancel(f.Context())) }()
	_, err = tx.Exec(f.Context(), "SELECT FROM staff_users WHERE id = $1 FOR UPDATE", id)
	f.must(err)
	done := make(chan error, 1)
	go func() { done <- run() }()
	f.waitForLocks(1)
	_, err = tx.Exec(f.Context(), change, args...)
	f.must(err)
	f.must(tx.Commit(f.Context()))
	return <-done
}

// waitForLocks waits until so many statements of the service wait for a lock.
func (f *fixture) waitForLocks(n int) {
	f.Helper()
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		var waiting int
		f.must(f.Pool.QueryRow(f.Context(), `
			SELECT count(*) FROM pg_locks l JOIN pg_stat_activity a USING (pid) WHERE a.datname = current_database() AND NOT l.granted`).Scan(&waiting))
		if waiting >= n {
			return
		}
		if time.Now().After(deadline) {
			f.Fatalf("%d statements wait for a lock, want %d", waiting, n)
		}
	}
}

func secretOf(e Enrollment) []byte {
	secret, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(e.Secret)
	if err != nil {
		panic(err)
	}
	return secret
}

// mustNotLeak looks for secrets in the log of the process and in every table that keeps text for long.
func (f *fixture) mustNotLeak(secrets ...string) {
	f.Helper()
	kept := f.logs.String() + f.one(`SELECT coalesce(string_agg(row_to_json(a)::text, ' '), '') FROM audit_logs a`) +
		f.one(`SELECT coalesce(string_agg(row_to_json(e)::text, ' '), '') FROM security_events e`)
	for _, secret := range secrets {
		if strings.Contains(kept, secret) {
			f.Errorf("%q was stored or logged", secret)
		}
	}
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
