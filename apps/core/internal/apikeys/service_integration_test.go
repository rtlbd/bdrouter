//go:build integration

package apikeys

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/rtlbd/bdrouter/apps/core/internal/audit"
	"github.com/rtlbd/bdrouter/apps/core/internal/catalog"
	"github.com/rtlbd/bdrouter/apps/core/internal/catalog/catalogtest"
	"github.com/rtlbd/bdrouter/apps/core/internal/idempotency"
	"github.com/rtlbd/bdrouter/apps/core/internal/notify"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/crypto"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/database"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/problem"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/valkey"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/valkey/valkeytest"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/webapi"
	"github.com/rtlbd/bdrouter/apps/core/internal/wallet"
	"github.com/rtlbd/bdrouter/apps/core/migrations/migrationstest"
)

var (
	peppers  = config.Keys{Version: 1, Current: pepper}
	cacheMAC = config.NewSecret("dev-only-cache-key-0123456789abcdef")
	nobody   = netip.Addr{}
)

type fixture struct {
	*testing.T
	pool    *pgxpool.Pool
	jobs    *pgxpool.Pool // role bdrouter_worker
	owner   *pgx.Conn
	client  valkey.Client
	service *Service
	orgID   uuid.UUID
	by      By
	log     *bytes.Buffer
	logger  *slog.Logger
}

// proof is a password that was right, or the error that Hold finds.
type proof struct{ err error }

func (p proof) Hold(context.Context, pgx.Tx) error { return p.err }

// meeting is a proof that waits until every request has given it, so that they go on at the same moment.
type meeting struct{ *sync.WaitGroup }

func (m meeting) Hold(context.Context, pgx.Tx) error { m.Done(); m.Wait(); return nil }

func setUp(t *testing.T) *fixture {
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
	pool := open(roles.App)
	f := &fixture{T: t, pool: pool, jobs: open(roles.Worker), owner: migrationstest.Connect(t, roles.Owner), client: valkeytest.Open(t), log: &bytes.Buffer{}}
	f.logger = slog.New(slog.NewTextHandler(f.log, nil))
	f.service = NewService(pool, peppers, NewInvalidator(f.client, f.logger, prometheus.NewRegistry()),
		notify.NewQueue(nil, f.logger, prometheus.NewRegistry()), 100)
	f.orgID, f.by = f.organization("a")
	f.exec("UPDATE wallets SET balance_micros = 1 WHERE org_id = $1", f.orgID)
	return f
}

func (f *fixture) organization(name string) (uuid.UUID, By) {
	f.Helper()
	orgID, userID, email := ids.New(), ids.New(), name+"@example.invalid"
	f.exec("INSERT INTO users (id, email, password_hash) VALUES ($1, $2, '!')", userID, email)
	f.exec("INSERT INTO organizations (id, name, slug) VALUES ($1, $2, $2)", orgID, name)
	if err := pgx.BeginFunc(f.Context(), f.pool, func(tx pgx.Tx) error { return wallet.Open(f.Context(), tx, orgID) }); err != nil {
		f.Fatal(err)
	}
	return orgID, By{UserID: userID, Email: email, Client: webapi.Client{IP: netip.MustParseAddr("192.0.2.9"), UserAgent: "test"}}
}

// model makes a model that was active and has a status now.
func (f *fixture) model(slug, status string) {
	f.Helper()
	m := catalogtest.Servable(f, f.owner, slug, catalog.Capabilities{})
	f.exec("UPDATE models SET status = $2 WHERE id = $1", m.ID, status)
}

func (f *fixture) exec(sql string, args ...any) {
	f.Helper()
	if _, err := f.owner.Exec(f.Context(), sql, args...); err != nil {
		f.Fatalf("%s: %v", sql, err)
	}
}

func value[T any](f *fixture, sql string, args ...any) (v T) {
	f.Helper()
	if err := f.owner.QueryRow(f.Context(), sql, args...).Scan(&v); err != nil {
		f.Fatalf("%s: %v", sql, err)
	}
	return v
}

func (f *fixture) gate(client valkey.Client, k config.Keys) *Gate {
	return NewGate(f.pool, client, k, cacheMAC, f.logger, prometheus.NewRegistry())
}

func (f *fixture) create(body string) Issued {
	f.Helper()
	issued, err := f.service.Create(f.Context(), f.by, proof{}, f.orgID, nil, change(f.T, body))
	if err != nil {
		f.Fatal(err)
	}
	return issued
}

func (f *fixture) lookups(g *Gate, result string) int { return f.count(g.lookups, result) }
func (f *fixture) alerts(g *Gate, event string) int   { return f.count(g.alerts, event) }

// count reads a counter with one label.
func (f *fixture) count(vec *prometheus.CounterVec, label string) int {
	f.Helper()
	registry := prometheus.NewRegistry()
	registry.MustRegister(vec)
	families, err := registry.Gather()
	if err != nil {
		f.Fatal(err)
	}
	for _, family := range families {
		for _, m := range family.GetMetric() {
			if m.GetLabel()[0].GetValue() == label {
				return int(m.GetCounter().GetValue())
			}
		}
	}
	return 0
}

func (f *fixture) cached(prefix string) string {
	f.Helper()
	text, err := f.client.Do(f.Context(), f.client.B().Get().Key(cacheKey(prefix)).Build()).ToString()
	if err != nil && !valkey.IsMissing(err) {
		f.Fatal(err)
	}
	return text
}

func (f *fixture) store(prefix, text string) {
	f.Helper()
	if err := f.client.Do(f.Context(), f.client.B().Set().Key(cacheKey(prefix)).Value(text).ExSeconds(60).Build()).Error(); err != nil {
		f.Fatal(err)
	}
}

// Every answer of the gate, from PostgreSQL and from the cache.
func TestCheck(t *testing.T) {
	f := setUp(t)
	f.model("dev", "active")
	issued := f.create(`{"name": "n", "scopes": ["inference"], "allowed_models": ["dev"], "rpm_limit": 7, "tpm_limit": 8}`)
	f.exec("INSERT INTO org_limits (org_id, rpm_limit, tpm_limit, max_concurrent_requests) VALUES ($1, 70, 80, 9)", f.orgID)
	var walletID = value[uuid.UUID](f, "SELECT id FROM wallets WHERE org_id = $1", f.orgID)
	g := f.gate(f.client, peppers)
	address := netip.MustParseAddr("192.0.2.1")
	want := Access{KeyPrefix: issued.KeyPrefix, WalletID: walletID, Currency: "BDT", AllowedModels: []string{"dev"}}
	want.KeyID, want.OrgID = issued.ID, f.orgID
	want.Key.Requests, want.Key.Tokens = ptr[int64](7), ptr[int64](8)
	want.Org.Requests, want.Org.Tokens, want.Org.Concurrent = ptr[int64](70), ptr[int64](80), ptr[int64](9)
	for _, source := range []string{"miss", "hit"} {
		before := f.lookups(g, source)
		if got, err := g.Check(t.Context(), issued.Key, ScopeInference, address); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s: got %+v, %v\nwant %+v", source, got, err, want)
		}
		if f.lookups(g, source) != before+1 {
			t.Errorf("no %s was counted", source)
		}
	}

	key := func(set string) string { return "UPDATE api_keys SET " + set }
	for name, c := range map[string]struct {
		change, undo string
		want         error
	}{
		"revoked":           {key("status = 'revoked', revoked_at = now()"), key("status = 'active', revoked_at = NULL"), ErrInvalid},
		"marked as expired": {key("status = 'expired'"), key("status = 'active'"), ErrInvalid},
		"expired":           {key("expires_at = now()"), key("expires_at = NULL"), ErrInvalid},
		"pepper version":    {key("pepper_version = 2"), key("pepper_version = 1"), ErrInvalid},
		"scope":             {key("scopes = '{models.read}'"), key("scopes = '{inference}'"), ErrNotPermitted},
		"address":           {key("allowed_ips = '{198.51.100.0/24}'"), key("allowed_ips = NULL"), ErrNotPermitted},
		"empty list":        {key("allowed_ips = '{}'"), key("allowed_ips = NULL"), ErrNotPermitted},
		"suspended":         {"UPDATE organizations SET status = 'suspended'", "UPDATE organizations SET status = 'active'", ErrSuspended},
		"closed":            {"UPDATE organizations SET status = 'closed'", "UPDATE organizations SET status = 'active'", ErrSuspended},
		"frozen":            {"UPDATE wallets SET status = 'frozen'", "UPDATE wallets SET status = 'active'", ErrWalletInactive},
		"everything held":   {"UPDATE wallets SET reserved_micros = 1", "UPDATE wallets SET reserved_micros = 0", ErrNoBalance},
		"negative balance":  {"UPDATE wallets SET balance_micros = -1", "UPDATE wallets SET balance_micros = 1", ErrNoBalance},
	} {
		f.exec(c.change)
		f.service.invalidator.Forget(t.Context(), issued.KeyPrefix)
		for range 2 {
			if got, err := g.Check(t.Context(), issued.Key, ScopeInference, address); !errors.Is(err, c.want) || !reflect.DeepEqual(got, Access{}) {
				t.Errorf("%s: got %+v, %v", name, got, err)
			}
		}
		f.exec(c.undo)
	}
	f.service.invalidator.Forget(t.Context(), issued.KeyPrefix)
	if _, err := g.Check(t.Context(), issued.Key, ScopeInference, address); err != nil {
		t.Errorf("after every change was undone: %v", err)
	}
	if strings.Contains(f.log.String(), issued.Key[secretStart:secretEnd]) || strings.Contains(f.cached(issued.KeyPrefix), issued.Key[secretStart:secretEnd]) {
		t.Error("the secret is in the log or in the cache")
	}
}

// Nothing about the cause of a 401 reaches the caller, and a stranger fills no cache.
func TestRefusedKeysLookTheSame(t *testing.T) {
	f := setUp(t)
	issued, unknown := f.create(`{"name": "n"}`), Generate()
	guess := Generate().Reveal()
	guess = guess[:len(scheme)] + issued.KeyPrefix + guess[prefixEnd:secretEnd]
	guess += checksum(guess)
	g := f.gate(f.client, peppers)
	try := func(name, presented string) {
		t.Helper()
		if got, err := g.Check(t.Context(), presented, ScopeInference, nobody); err != ErrInvalid || !reflect.DeepEqual(got, Access{}) { //nolint:errorlint // the very same error is the point
			t.Errorf("%s: %+v, %v", name, got, err)
		}
	}
	try("empty", "")
	try("malformed", issued.Key+"x")
	if n := f.lookups(g, "miss"); n != 0 {
		t.Errorf("%d lookups for strings that are no keys", n)
	}
	try("unknown prefix", unknown.Reveal())
	try("wrong secret", guess)
	if f.cached(unknown.Prefix()) != "" || f.cached(issued.KeyPrefix) != "" {
		t.Error("a refused key was cached")
	}
	if _, err := g.Check(t.Context(), issued.Key, ScopeInference, nobody); err != nil {
		t.Fatal(err)
	}
	try("wrong secret, cached entry", guess)
	if f.lookups(g, "hit") != 1 {
		t.Error("the entry was not used")
	}
}

func TestTheCacheReplacesTheDatabase(t *testing.T) {
	f := setUp(t)
	issued, short := f.create(`{"name": "n"}`), f.create(`{"name": "short", "expires_at": "`+time.Now().Add(4*time.Second).Format(time.RFC3339Nano)+`"}`)
	g := f.gate(f.client, peppers)

	// The age counts from the time before the read: hold up the read for a second.
	tx, err := f.owner.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), "LOCK TABLE api_keys"); err != nil {
		t.Fatal(err)
	}
	checked := make(chan error, 1)
	go func() {
		_, err := g.Check(t.Context(), issued.Key, ScopeInference, nobody)
		checked <- err
	}()
	time.Sleep(time.Second)
	if err := errors.Join(tx.Commit(t.Context()), <-checked); err != nil {
		t.Fatal(err)
	}
	if _, err := g.Check(t.Context(), short.Key, ScopeInference, nobody); err != nil {
		t.Fatal(err)
	}
	left, err := f.client.Do(t.Context(), f.client.B().Pttl().Key(cacheKey(issued.KeyPrefix)).Build()).AsInt64()
	if err != nil || left <= 0 || left > (MaxCacheAge-900*time.Millisecond).Milliseconds() {
		t.Errorf("the entry lives for %d ms more, %v", left, err)
	}

	f.pool.Close()
	if _, err := g.Check(t.Context(), issued.Key, ScopeInference, nobody); err != nil {
		t.Errorf("a cached key needs PostgreSQL: %v", err)
	}
	// The clock ends a key, not the entry that was made before.
	time.Sleep(time.Until(*short.ExpiresAt) + 10*time.Millisecond)
	if _, err := g.Check(t.Context(), short.Key, ScopeInference, nobody); !errors.Is(err, ErrInvalid) {
		t.Errorf("a cached key after its expiry: %v", err)
	}
	f.service.invalidator.Forget(t.Context(), issued.KeyPrefix)
	if _, err := g.Check(t.Context(), issued.Key, ScopeInference, nobody); err == nil || errors.Is(err, ErrInvalid) {
		t.Errorf("a failing database must not look like an invalid key: %v", err)
	}
}

// What somebody who can write to Valkey tries.
func TestAForgedCacheEntryIsReadAgain(t *testing.T) {
	f := setUp(t)
	mine, victim := f.create(`{"name": "mine"}`), f.create(`{"name": "victim"}`)
	g := f.gate(f.client, peppers)
	for _, k := range []Issued{mine, victim} {
		if _, err := g.Check(t.Context(), k.Key, ScopeInference, nobody); err != nil {
			t.Fatal(err)
		}
	}
	entries := map[string]string{
		"the entry of another key": f.cached(mine.KeyPrefix), // my secret would open the key of the victim
		"another hash":             strings.Replace(f.cached(victim.KeyPrefix), "secret_hash", "secret_hush", 1),
		"no entry":                 "x",
	}
	guess := scheme + victim.KeyPrefix + mine.Key[prefixEnd:secretEnd] // the victim's prefix with my secret
	guess += checksum(guess)
	for name, text := range entries {
		f.store(victim.KeyPrefix, text)
		before := f.alerts(g, "cache_forged")
		if _, err := g.Check(t.Context(), guess, ScopeInference, nobody); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s let a stranger in: %v", name, err)
		}
		if f.alerts(g, "cache_forged") != before+1 {
			t.Errorf("%s: no alert", name)
		}
		if a, err := g.Check(t.Context(), victim.Key, ScopeInference, nobody); err != nil || a.KeyID != victim.ID {
			t.Errorf("%s shut the owner out: %v", name, err)
		}
	}
	if !strings.Contains(f.log.String(), `msg="apikeys alert" event=cache_forged`) {
		t.Error("the alert is not in the log")
	}

	// An entry that was copied before a revocation works for 30 seconds in all, however often it is written.
	row, err := g.fromDatabase(t.Context(), victim.KeyPrefix)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.service.Revoke(t.Context(), f.by, f.orgID, victim.ID); err != nil {
		t.Fatal(err)
	}
	for age, want := range map[time.Duration]error{MaxCacheAge - 5*time.Second: nil, MaxCacheAge + time.Millisecond: ErrInvalid} {
		text, err := g.sealEntry(victim.KeyPrefix, row, time.Now().Add(-age))
		if err != nil {
			t.Fatal(err)
		}
		f.store(victim.KeyPrefix, text)
		if _, err := g.Check(t.Context(), victim.Key, ScopeInference, nobody); !errors.Is(err, want) {
			t.Errorf("a copied entry of age %s: %v, want %v", age, err, want)
		}
	}
}

// A customer who pays, or whose organization is active again, does not wait for the end of an entry.
func TestARefusalOfTheAccountEndsSoon(t *testing.T) {
	f := setUp(t)
	issued := f.create(`{"name": "n"}`)
	g := f.gate(f.client, peppers)
	for name, c := range map[string]struct {
		refused, active string
		want            error
	}{
		"nothing available": {"UPDATE wallets SET balance_micros = 0", "UPDATE wallets SET balance_micros = 1", ErrNoBalance},
		"frozen wallet":     {"UPDATE wallets SET status = 'frozen'", "UPDATE wallets SET status = 'active'", ErrWalletInactive},
		"suspended":         {"UPDATE organizations SET status = 'suspended'", "UPDATE organizations SET status = 'active'", ErrSuspended},
	} {
		f.service.invalidator.Forget(t.Context(), issued.KeyPrefix)
		f.exec(c.refused)
		misses := f.lookups(g, "miss")
		for range 20 { // a customer who tries again and again costs one read
			if _, err := g.Check(t.Context(), issued.Key, ScopeInference, nobody); !errors.Is(err, c.want) {
				t.Fatalf("%s: %v", name, err)
			}
		}
		if n := f.lookups(g, "miss") - misses; n != 1 {
			t.Errorf("%s: %d reads of the database", name, n)
		}
		f.exec(c.active)
		time.Sleep(maxRefusalAge + 100*time.Millisecond)
		if _, err := g.Check(t.Context(), issued.Key, ScopeInference, nobody); err != nil {
			t.Errorf("%s, and it is over: %v", name, err)
		}
	}
}

func TestWithoutValkey(t *testing.T) {
	f := setUp(t)
	issued := f.create(`{"name": "n"}`)
	away := valkeytest.Away(t)
	g := f.gate(away, peppers)
	start := time.Now()
	for range 20 {
		if _, err := g.Check(t.Context(), issued.Key, ScopeInference, nobody); err != nil {
			t.Fatal(err)
		}
	}
	// One failure in each pause, and not one for each request.
	if n, most := f.alerts(g, "cache_unavailable"), 1+int(time.Since(start)/cachePause); n < 1 || n > most {
		t.Errorf("%d alerts, at most %d expected", n, most)
	}
	if n := f.lookups(g, "unavailable"); n != 20 {
		t.Errorf("%d of 20 lookups were counted", n)
	}

	// A lost invalidation is an alert, not a failure of the revocation.
	i := NewInvalidator(away, f.logger, prometheus.NewRegistry())
	if err := NewService(f.pool, peppers, i, nil, 100).Revoke(t.Context(), f.by, f.orgID, issued.ID); err != nil {
		t.Errorf("revoke: %v", err)
	}
	if n := f.count(i.alerts, "not_invalidated"); n != 1 {
		t.Errorf("%d alerts", n)
	}
	if _, err := g.Check(t.Context(), issued.Key, ScopeInference, nobody); !errors.Is(err, ErrInvalid) {
		t.Errorf("a revoked key: %v", err)
	}

	// Valkey is asked again after the pause.
	g.client = f.client
	g.pause.Store(0)
	if _, _ = g.Check(t.Context(), issued.Key, ScopeInference, nobody); f.lookups(g, "miss") != 1 {
		t.Error("Valkey was not asked again")
	}
	// A caller who goes away says nothing about Valkey.
	gone, cancel := context.WithCancel(t.Context())
	cancel()
	before := f.alerts(g, "cache_unavailable")
	if _, err := g.Check(gone, issued.Key, ScopeInference, nobody); err == nil || errors.Is(err, ErrInvalid) || f.alerts(g, "cache_unavailable") != before || g.paused() {
		t.Errorf("a caller who has gone: %v", err)
	}
}

func TestPepperRotation(t *testing.T) {
	f := setUp(t)
	used, unused, revoked := f.create(`{"name": "used"}`), f.create(`{"name": "unused"}`), f.create(`{"name": "revoked"}`)
	if err := f.service.Revoke(t.Context(), f.by, f.orgID, revoked.ID); err != nil {
		t.Fatal(err)
	}
	before := f.gate(f.client, peppers)
	if _, err := before.Check(t.Context(), used.Key, ScopeInference, nobody); err != nil { // and is now cached with the old hash
		t.Fatal(err)
	}
	rotating := config.Keys{Version: 2, Current: config.NewSecret("dev-only-new-pepper"), Previous: pepper}
	g := f.gate(f.client, rotating)
	version := func(k Issued) int {
		return value[int](f, "SELECT pepper_version FROM api_keys WHERE id = $1", k.ID)
	}

	// Somebody is changing the key: the request does not wait, and the next one renews the hash.
	tx, err := f.owner.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), "SELECT FROM api_keys WHERE id = $1 FOR UPDATE", used.ID); err != nil {
		t.Fatal(err)
	}
	quick, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if _, err := g.Check(quick, used.Key, ScopeInference, nobody); err != nil {
		t.Errorf("while the key is locked: %v", err)
	}
	if err := tx.Rollback(t.Context()); err != nil || version(used) != 1 {
		t.Fatalf("version %d, %v", version(used), err)
	}

	var wait sync.WaitGroup
	for range 10 {
		wait.Go(func() {
			if _, err := g.Check(t.Context(), used.Key, ScopeInference, nobody); err != nil {
				t.Errorf("during the rotation: %v", err)
			}
		})
	}
	wait.Wait()
	if _, err := g.Check(t.Context(), revoked.Key, ScopeInference, nobody); !errors.Is(err, ErrInvalid) {
		t.Errorf("a revoked key: %v", err)
	}
	if version(used) != 2 || version(unused) != 1 || version(revoked) != 1 {
		t.Errorf("versions: used %d, unused %d, revoked %d", version(used), version(unused), version(revoked))
	}

	after := f.gate(f.client, config.Keys{Version: 2, Current: rotating.Current})
	for i := range 2 { // from the row, and from the cache
		if _, err := after.Check(t.Context(), used.Key, ScopeInference, nobody); err != nil {
			t.Errorf("after the rotation, %d: %v", i, err)
		}
	}
	if _, err := after.Check(t.Context(), unused.Key, ScopeInference, nobody); !errors.Is(err, ErrInvalid) {
		t.Errorf("a key that was not used during the rotation: %v", err)
	}
	// A new key has the new pepper at once.
	issued, err := NewService(f.pool, rotating, f.service.invalidator, f.service.mail, 100).Create(t.Context(), f.by, proof{}, f.orgID, nil, change(t, `{"name": "new"}`))
	if err != nil || version(issued) != 2 {
		t.Errorf("a new key has version %d, %v", version(issued), err)
	}
	if _, err := after.Check(t.Context(), issued.Key, ScopeInference, nobody); err != nil {
		t.Errorf("a new key: %v", err)
	}
}

func (f *fixture) begin(key string) *idempotency.Claim {
	f.Helper()
	store := idempotency.New(f.pool, crypto.NewHasher(config.NewSecret("dev-only-idempotency"), crypto.ForIdempotency))
	claim, _, err := store.Begin(f.Context(), idempotency.Scope{Principal: "user:x", OrgID: f.orgID, Operation: "POST /keys"}, key, nil)
	if err != nil {
		f.Fatal(err)
	}
	return claim
}

// repeat asks for the outcome of a key a second time.
func (f *fixture) repeat(key string) (resource uuid.UUID) {
	f.Helper()
	store := idempotency.New(f.pool, crypto.NewHasher(config.NewSecret("dev-only-idempotency"), crypto.ForIdempotency))
	_, _, err := store.Begin(f.Context(), idempotency.Scope{Principal: "user:x", OrgID: f.orgID, Operation: "POST /keys"}, key, nil)
	var refusal *problem.Error
	if !errors.As(err, &refusal) || refusal.Code != "idempotency_replay" || refusal.Details.ResourceType != "api_key" {
		f.Fatalf("a repetition: %v", err)
	}
	return *refusal.Details.ResourceID
}

type auditRow struct {
	Action, TargetID, Before, After, IP string
}

func (f *fixture) audit() []auditRow {
	f.Helper()
	rows, err := f.owner.Query(f.Context(), `SELECT action, target_id, coalesce(before::text, ''), coalesce(after::text, ''), host(ip) FROM audit_logs
	                                          WHERE actor_type = 'user' AND org_id IS NOT NULL AND actor_id IS NOT NULL AND target_type = 'api_key' ORDER BY seq`)
	if err != nil {
		f.Fatal(err)
	}
	all, err := pgx.CollectRows(rows, pgx.RowToStructByPos[auditRow])
	if err != nil {
		f.Fatal(err)
	}
	return all
}

func TestTheLifeOfAKey(t *testing.T) {
	f := setUp(t)
	f.model("dev", "active")
	expires := time.Now().Add(time.Hour).UTC().Truncate(time.Microsecond)
	settings := fmt.Sprintf(`"scopes": ["inference"], "allowed_models": ["dev"], "allowed_ips": ["2001:DB8::/32", "192.0.2.0/24"],
		"rpm_limit": 1, "tpm_limit": 2, "expires_at": %q`, expires.Format(time.RFC3339Nano))
	created, err := f.service.Create(t.Context(), f.by, proof{}, f.orgID, f.begin("create"), change(t, `{"name": "n", `+settings+`}`))
	if err != nil {
		t.Fatal(err)
	}
	want := View{ID: created.ID, Name: "n", CreatedBy: f.by.UserID, CreatedAt: created.CreatedAt, KeyPrefix: created.Key[len(scheme):prefixEnd],
		Last4: created.Key[keyLength-4:], Status: "active", Scopes: []string{"inference"}, AllowedModels: []string{"dev"},
		AllowedIPs: []string{"2001:db8::/32", "192.0.2.0/24"}, RPMLimit: ptr[int64](1), TPMLimit: ptr[int64](2), ExpiresAt: &expires}
	if !reflect.DeepEqual(created.View, want) || time.Since(created.CreatedAt).Abs() > time.Minute || created.CreatedAt.Location() != time.UTC {
		t.Errorf("got %+v\nwant %+v", created.View, want)
	}
	if got, err := f.service.Get(t.Context(), f.orgID, created.ID); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("read %+v, %v", got, err)
	}
	if id := f.repeat("create"); id != created.ID {
		t.Errorf("the repetition names %s", id)
	}

	g, from := f.gate(f.client, peppers), netip.MustParseAddr("192.0.2.1")
	check := func(k Issued, want error) {
		t.Helper()
		if _, err := g.Check(t.Context(), k.Key, ScopeInference, from); !errors.Is(err, want) {
			t.Errorf("%s: %v, want %v", k.Name, err, want)
		}
	}
	check(created, nil)

	// An edit counts at once.
	updated, err := f.service.Update(t.Context(), f.by, nil, f.orgID, created.ID, change(t, `{"name": "m", "allowed_ips": ["2001:db8::/32"]}`))
	if err != nil || updated.Name != "m" || !reflect.DeepEqual(updated.AllowedIPs, []string{"2001:db8::/32"}) || !updated.ExpiresAt.Equal(expires) {
		t.Fatalf("got %+v, %v", updated, err)
	}
	check(created, ErrNotPermitted)
	if _, err := f.service.Update(t.Context(), f.by, proof{}, f.orgID, created.ID, change(t, `{"allowed_ips": null}`)); err != nil {
		t.Fatal(err)
	}
	check(created, nil)

	rotated, err := f.service.Rotate(t.Context(), f.by, proof{}, f.orgID, created.ID, f.begin("rotate"))
	if err != nil {
		t.Fatal(err)
	}
	want = updated
	want.AllowedIPs = nil
	want.ID, want.KeyPrefix, want.Last4, want.CreatedAt = rotated.ID, rotated.KeyPrefix, rotated.Last4, rotated.CreatedAt
	if !reflect.DeepEqual(rotated.View, want) || rotated.ID == created.ID || rotated.KeyPrefix == created.KeyPrefix || rotated.Key == created.Key {
		t.Errorf("the successor is %+v\nwant %+v", rotated.View, want)
	}
	if id := f.repeat("rotate"); id != rotated.ID {
		t.Errorf("the repetition names %s", id)
	}
	check(created, ErrInvalid)
	check(rotated, nil)
	if old, err := f.service.Get(t.Context(), f.orgID, created.ID); err != nil || old.Status != "revoked" || old.RevokedAt == nil {
		t.Errorf("the old key is %+v, %v", old, err)
	}
	for range 2 {
		if err := f.service.Revoke(t.Context(), f.by, f.orgID, rotated.ID); err != nil {
			t.Error(err)
		}
	}
	check(rotated, ErrInvalid)

	quoted := `"` + expires.Format(time.RFC3339Nano) + `"`
	id, successor := created.ID.String(), rotated.ID.String()
	wantRows := []auditRow{
		{"api_key.created", id, "", `{"name": "n", "scopes": ["inference"], "rpm_limit": 1, "tpm_limit": 2, "expires_at": ` + quoted + `, "key_prefix": "` + created.KeyPrefix +
			`", "allowed_ips": ["2001:db8::/32", "192.0.2.0/24"], "allowed_models": ["dev"]}`, "192.0.2.9"},
		{"api_key.updated", id, `{"name": "n", "allowed_ips": ["2001:db8::/32", "192.0.2.0/24"]}`, `{"name": "m", "allowed_ips": ["2001:db8::/32"]}`, "192.0.2.9"},
		{"api_key.updated", id, `{"allowed_ips": ["2001:db8::/32"]}`, `{"allowed_ips": null}`, "192.0.2.9"},
		{"api_key.rotated", id, "", `{"key_prefix": "` + rotated.KeyPrefix + `", "successor_id": "` + successor + `"}`, "192.0.2.9"},
		{"api_key.revoked", successor, `{"status": "active"}`, `{"status": "revoked"}`, "192.0.2.9"},
	}
	if got := f.audit(); !reflect.DeepEqual(got, wantRows) {
		t.Errorf("the audit log has\n%+v\nwant\n%+v", got, wantRows)
	}

	// No table holds a key, as text or as bytes, nor the log.
	rows, err := f.owner.Query(t.Context(), "SELECT quote_ident(tablename) FROM pg_tables WHERE schemaname = 'public'")
	if err != nil {
		t.Fatal(err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(tables) < 20 {
		t.Fatalf("%d tables, %v", len(tables), err)
	}
	everything := f.log.String()
	for _, table := range tables {
		everything += value[string](f, "SELECT coalesce(string_agg(t::text, ' '), '') FROM "+table+" t")
	}
	if !strings.Contains(everything, created.KeyPrefix) {
		t.Error("the search does not see the keys")
	}
	for _, k := range []Issued{created, rotated} {
		secret := k.Key[secretStart:secretEnd]
		if strings.Contains(everything, secret) || strings.Contains(everything, hex.EncodeToString([]byte(secret))) {
			t.Error("a secret was stored")
		}
	}
}

// A key of another organization does not exist, whatever is asked.
func TestAKeyOfAnotherOrganizationDoesNotExist(t *testing.T) {
	f := setUp(t)
	key := f.create(`{"name": "n"}`)
	otherOrg, other := f.organization("b")
	before := value[string](f, "SELECT string_agg(k::text, '') FROM api_keys k")
	for name, do := range map[string]func() error{
		"get": func() error { _, err := f.service.Get(t.Context(), otherOrg, key.ID); return err },
		"update": func() error {
			_, err := f.service.Update(t.Context(), other, proof{}, otherOrg, key.ID, change(t, `{"name": "x"}`))
			return err
		},
		"revoke": func() error { return f.service.Revoke(t.Context(), other, otherOrg, key.ID) },
		"rotate": func() error {
			_, err := f.service.Rotate(t.Context(), other, proof{}, otherOrg, key.ID, nil)
			return err
		},
		"a key that nobody has": func() error { _, err := f.service.Get(t.Context(), f.orgID, ids.New()); return err },
	} {
		if err := do(); !errors.Is(err, problem.NotFound) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if list, err := f.service.List(t.Context(), otherOrg, "", webapi.Page{Limit: 50, Before: uuid.Max}); err != nil || list.Data == nil || len(list.Data) != 0 {
		t.Errorf("the list has %+v, %v", list, err)
	}
	if after := value[string](f, "SELECT string_agg(k::text, '') FROM api_keys k"); after != before || len(f.audit()) != 1 {
		t.Error("a refused change was written")
	}
}

// The email after a reset, the audit row of a reset and the cache have an entry for each active key, so
// their number has a limit. Two requests at once do not pass it together.
func TestAnOrganizationHasALimitedNumberOfActiveKeys(t *testing.T) {
	f := setUp(t)
	f.service.mostActive = 3
	first := f.create(`{"name": "1"}`)
	expiring := f.create(`{"name": "2"}`)
	var issued atomic.Int64
	var all, begun sync.WaitGroup
	begun.Add(4)
	for range 4 {
		all.Go(func() {
			_, err := f.service.Create(t.Context(), f.by, meeting{&begun}, f.orgID, nil, change(t, `{"name": "at once"}`))
			if err == nil {
				issued.Add(1)
			} else if !errors.Is(err, problem.Conflict) {
				t.Error(err)
			}
		})
	}
	all.Wait()
	if issued.Load() != 1 {
		t.Errorf("%d keys more", issued.Load())
	}
	// Rotation keeps the number, and works at the limit.
	successor, err := f.service.Rotate(t.Context(), f.by, proof{}, f.orgID, first.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	full := func(when string) {
		t.Helper()
		if _, err := f.service.Create(t.Context(), f.by, proof{}, f.orgID, nil, change(t, `{"name": "one more"}`)); !errors.Is(err, problem.Conflict) {
			t.Errorf("%s: %v", when, err)
		}
	}
	full("after a rotation")
	if err := f.service.Revoke(t.Context(), f.by, f.orgID, successor.ID); err != nil {
		t.Fatal(err)
	}
	f.create(`{"name": "in place of a revoked one"}`)
	full("full again")
	f.exec("UPDATE api_keys SET expires_at = now() WHERE id = $1", expiring.ID) // the job has not marked it yet
	f.create(`{"name": "in place of an expired one"}`)
	full("at the end")

	otherOrg, other := f.organization("b")
	if _, err := f.service.Create(t.Context(), other, proof{}, otherOrg, nil, change(t, `{"name": "n"}`)); err != nil {
		t.Errorf("another organization: %v", err)
	}
}

// Nothing is left of a change whose password, claim or audit row fails.
func TestAKeyIsIssuedCompletelyOrNotAtAll(t *testing.T) {
	f := setUp(t)
	key := f.create(`{"name": "n"}`)
	state := func() string {
		return value[string](f, "SELECT (SELECT string_agg(k::text, '') FROM api_keys k) || (SELECT string_agg(a::text, '') FROM audit_logs a)")
	}
	before := state()
	attempts := func(p Proof, claim func() *idempotency.Claim) map[string]error {
		_, create := f.service.Create(t.Context(), f.by, p, f.orgID, claim(), change(t, `{"name": "x"}`))
		_, rotate := f.service.Rotate(t.Context(), f.by, p, f.orgID, key.ID, claim())
		return map[string]error{"create": create, "rotate": rotate}
	}
	none := func() *idempotency.Claim { return nil }
	expect := func(why string, results map[string]error, want error) {
		t.Helper()
		for name, err := range results {
			if err == nil || want != nil && !errors.Is(err, want) {
				t.Errorf("%s, %s: %v", why, name, err)
			}
		}
		if state() != before {
			t.Errorf("%s: something was written", why)
		}
	}
	expect("the password was changed meanwhile", attempts(proof{problem.InvalidCredentials}, none), problem.InvalidCredentials)
	expect("no proof", attempts(nil, none), nil)
	_, err := f.service.Update(t.Context(), f.by, proof{problem.InvalidCredentials}, f.orgID, key.ID, change(t, `{"name": "x"}`))
	expect("the password was changed meanwhile", map[string]error{"update": err}, problem.InvalidCredentials)

	n := 0
	expect("the claim was taken over", attempts(proof{}, func() *idempotency.Claim {
		n++
		claim := f.begin(fmt.Sprint(n))
		f.exec("UPDATE idempotency_keys SET locked_until = locked_until + interval '1 second'")
		return claim
	}), problem.IdempotencyInProgress)

	// Another writer of the audit log is stuck.
	tx, err := f.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := audit.Write(t.Context(), tx, audit.Entry{Actor: audit.User(f.by.UserID), Action: audit.KeyCreated, TargetType: "api_key"}); err != nil {
		t.Fatal(err)
	}
	results := map[string]error{"revoke": f.service.Revoke(t.Context(), f.by, f.orgID, key.ID)}
	_, results["create"] = f.service.Create(t.Context(), f.by, proof{}, f.orgID, nil, change(t, `{"name": "x"}`))
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	expect("no audit row", results, problem.Unavailable(0))
}

func TestUpdate(t *testing.T) {
	f := setUp(t)
	key := f.create(`{"name": "n", "rpm_limit": 100}`)
	update := func(p Proof, body string) error {
		_, err := f.service.Update(t.Context(), f.by, p, f.orgID, key.ID, change(t, body))
		return err
	}
	if err := update(nil, `{"rpm_limit": 101}`); !errors.Is(err, problem.Reauthenticate) {
		t.Errorf("more without a password: %v", err)
	}
	if err := update(nil, `{"rpm_limit": 100, "name": "n"}`); err != nil || len(f.audit()) != 1 {
		t.Errorf("no change: %v, %d audit rows", err, len(f.audit()))
	}
	if err := update(proof{}, `{"rpm_limit": 101}`); err != nil {
		t.Errorf("more with a password: %v", err)
	}
	if err := update(nil, `{"rpm_limit": 0}`); err == nil || !strings.Contains(err.Error(), "validation_failed") {
		t.Errorf("a wrong value: %v", err)
	}

	// Two edits at once: 50 is less than the 100 that the second one could see before the first one
	// commits, and more than the 10 that it finds.
	if err := update(nil, `{"rpm_limit": 100}`); err != nil {
		t.Fatal(err)
	}
	tx, err := f.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), "UPDATE api_keys SET rpm_limit = 10 WHERE id = $1", key.ID); err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() { result <- update(nil, `{"rpm_limit": 50}`) }()
	select {
	case err := <-result:
		t.Fatalf("the second edit did not wait: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := <-result; !errors.Is(err, problem.Reauthenticate) {
		t.Errorf("the second edit was compared with an old row: %v", err)
	}

	for name, set := range map[string]string{
		"expired": "expires_at = now()", "marked": "status = 'expired', expires_at = now()", "revoked": "status = 'revoked', revoked_at = now()",
	} {
		f.exec("UPDATE api_keys SET " + set)
		if err := update(proof{}, `{"expires_at": null}`); !errors.Is(err, problem.Conflict) {
			t.Errorf("%s: %v", name, err)
		}
		if _, err := f.service.Rotate(t.Context(), f.by, proof{}, f.orgID, key.ID, nil); !errors.Is(err, problem.Conflict) {
			t.Errorf("rotate, %s: %v", name, err)
		}
	}
}

// A key that reads the models needs no money. All the rest holds for it too.
func TestTheWalletMattersForInferenceOnly(t *testing.T) {
	f := setUp(t)
	issued := f.create(`{"name": "n", "scopes": ["inference", "models.read"]}`)
	other := f.create(`{"name": "n", "scopes": ["inference"]}`)
	g := f.gate(f.client, peppers)
	nobody := netip.MustParseAddr("192.0.2.1")
	want := Access{KeyPrefix: issued.KeyPrefix, WalletID: value[uuid.UUID](f, "SELECT id FROM wallets WHERE org_id = $1", f.orgID), Currency: "BDT"}
	want.KeyID, want.OrgID = issued.ID, f.orgID
	for _, c := range []struct {
		name, change string
		want         error // for inference; the models are read
	}{
		{"no balance", "UPDATE wallets SET balance_micros = 0, reserved_micros = 0", ErrNoBalance},
		{"frozen", "UPDATE wallets SET status = 'frozen'", ErrWalletInactive},
		{"no wallet", `WITH o AS (INSERT INTO organizations (id, name, slug) VALUES (gen_random_uuid(), 'o', 'o') RETURNING id)
			UPDATE wallets SET org_id = o.id FROM o`, ErrWalletInactive},
	} {
		f.exec(c.change)
		if c.name == "no wallet" {
			want.WalletID, want.Currency = uuid.Nil, ""
		}
		f.service.invalidator.Forget(t.Context(), issued.KeyPrefix)
		for _, source := range []string{"the database", "the cache"} {
			if got, err := g.Check(t.Context(), issued.Key, ScopeModelsRead, nobody); err != nil || !reflect.DeepEqual(got, want) {
				t.Errorf("%s, from %s: %+v, %v", c.name, source, got, err)
			}
		}
		if got, err := g.Check(t.Context(), issued.Key, ScopeInference, nobody); !errors.Is(err, c.want) || !reflect.DeepEqual(got, Access{}) {
			t.Errorf("%s: inference: %+v, %v", c.name, got, err)
		}
	}
	if _, err := g.Check(t.Context(), other.Key, ScopeModelsRead, nobody); !errors.Is(err, ErrNotPermitted) {
		t.Errorf("without the scope: %v", err)
	}
	f.exec("UPDATE organizations SET status = 'suspended'")
	f.service.invalidator.Forget(t.Context(), issued.KeyPrefix)
	if _, err := g.Check(t.Context(), issued.Key, ScopeModelsRead, nobody); !errors.Is(err, ErrSuspended) {
		t.Errorf("suspended: %v", err)
	}
}

func TestAllowedModelsExist(t *testing.T) {
	f := setUp(t)
	for slug, status := range map[string]string{"on": "active", "old": "deprecated", "off": "disabled", "new": "draft"} {
		f.model(slug, status)
	}
	f.model("private", "active")
	f.exec("UPDATE models SET visibility = 'private' WHERE slug = 'private'")
	key := f.create(`{"name": "n", "allowed_models": ["on", "old"]}`)
	answers := map[string]bool{}
	refused := func(err error) bool {
		var refusal *problem.Error
		if !errors.As(err, &refusal) || refusal.Status != 422 || refusal.Details.Errors[0].Field != "allowed_models" {
			return false
		}
		answers[fmt.Sprintf("%+v", refusal.Details)] = true
		return true
	}
	for _, slug := range []string{"off", "new", "private", "none"} {
		body := `{"name": "n", "allowed_models": ["on", "` + slug + `"]}`
		if _, err := f.service.Create(t.Context(), f.by, proof{}, f.orgID, nil, change(t, body)); !refused(err) {
			t.Errorf("create with %s: %v", slug, err)
		}
		if _, err := f.service.Update(t.Context(), f.by, proof{}, f.orgID, key.ID, change(t, body)); !refused(err) {
			t.Errorf("update with %s: %v", slug, err)
		}
	}
	if len(answers) != 1 {
		t.Errorf("the answers tell the slugs apart: %v", answers)
	}
	f.exec("UPDATE models SET status = 'disabled'")
	if _, err := f.service.Update(t.Context(), f.by, nil, f.orgID, key.ID, change(t, `{"allowed_models": ["old"]}`)); err != nil {
		t.Errorf("a list that keeps a withdrawn model: %v", err)
	}
	if _, err := f.service.Rotate(t.Context(), f.by, proof{}, f.orgID, key.ID, nil); err != nil {
		t.Errorf("rotate with a withdrawn model: %v", err)
	}
}

// Of many rotations and revocations at once each key gets one successor at most.
func TestAKeyIsReplacedOnce(t *testing.T) {
	f := setUp(t)
	key := f.create(`{"name": "n"}`)
	var wait sync.WaitGroup
	results := make(chan error, 10)
	for i := range cap(results) {
		wait.Go(func() {
			if i%5 == 4 {
				if err := f.service.Revoke(t.Context(), f.by, f.orgID, key.ID); err != nil {
					t.Error(err)
				}
				results <- problem.Conflict
				return
			}
			_, err := f.service.Rotate(t.Context(), f.by, proof{}, f.orgID, key.ID, nil)
			results <- err
		})
	}
	wait.Wait()
	close(results)
	made := 0
	for err := range results {
		if err == nil {
			made++
		} else if !errors.Is(err, problem.Conflict) {
			t.Error(err)
		}
	}
	if n := value[int](f, "SELECT count(*) FROM api_keys WHERE status = 'active'"); made > 1 || n != made || len(f.audit()) != 2 {
		t.Errorf("%d successors, %d active keys, %d audit rows", made, n, len(f.audit()))
	}
}

func TestListAndExpiry(t *testing.T) {
	f := setUp(t)
	var keys []Issued
	for _, name := range []string{"active", "revoked", "expired", "marked", "newest"} {
		keys = append(keys, f.create(`{"name": "`+name+`"}`))
	}
	if err := f.service.Revoke(t.Context(), f.by, f.orgID, keys[1].ID); err != nil {
		t.Fatal(err)
	}
	f.exec("UPDATE api_keys SET expires_at = now() WHERE name IN ('expired', 'marked', 'revoked')")
	f.exec("UPDATE api_keys SET expires_at = now() + interval '1 hour' WHERE name = 'newest'")
	f.exec("UPDATE api_keys SET status = 'expired' WHERE name = 'marked'")
	names := func(status string, limit int, before uuid.UUID) (names []string, next *string) {
		list, err := f.service.List(t.Context(), f.orgID, status, webapi.Page{Limit: limit, Before: before})
		if err != nil {
			t.Fatal(err)
		}
		for _, v := range list.Data {
			names = append(names, v.Name)
			if want := map[string]string{"revoked": "revoked", "expired": "expired", "marked": "expired"}[v.Name]; want != "" && v.Status != want {
				t.Errorf("%s is %s", v.Name, v.Status)
			}
		}
		return names, list.NextCursor
	}
	for _, c := range []struct {
		status string
		limit  int
		before uuid.UUID
		want   string
		more   bool
	}{
		{"", 50, uuid.Max, "newest marked expired revoked active", false},
		{"", 2, uuid.Max, "newest marked", true},
		{"", 2, keys[3].ID, "expired revoked", true},
		{"", 2, keys[1].ID, "active", false},
		{"active", 50, uuid.Max, "newest active", false},
		{"active", 1, uuid.Max, "newest", true},
		{"expired", 50, uuid.Max, "marked expired", false},
		{"revoked", 50, uuid.Max, "revoked", false},
	} {
		if got, next := names(c.status, c.limit, c.before); strings.Join(got, " ") != c.want || (next != nil) != c.more {
			t.Errorf("status %q, limit %d: %v, another page %t", c.status, c.limit, got, next != nil)
		}
	}

	f.exec("UPDATE api_keys SET expires_at = now() WHERE name = 'newest'")
	for _, want := range []int64{1, 1, 0} {
		if n, err := ExpireDue(t.Context(), f.jobs, 1); n != want || err != nil {
			t.Errorf("%d keys expired, %v, want %d", n, err, want)
		}
	}
	if got := value[string](f, "SELECT string_agg(status, ' ' ORDER BY id) FROM api_keys"); got != "active revoked expired expired expired" {
		t.Errorf("the rows say %s", got)
	}
}
