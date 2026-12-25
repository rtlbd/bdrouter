//go:build integration

package management

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/rtlbd/bdrouter/apps/core/internal/apikeys"
	"github.com/rtlbd/bdrouter/apps/core/internal/idempotency"
	"github.com/rtlbd/bdrouter/apps/core/internal/identity"
	"github.com/rtlbd/bdrouter/apps/core/internal/notify"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/crypto"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/database"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/valkey/valkeytest"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/webapi"
	"github.com/rtlbd/bdrouter/apps/core/internal/ratelimit"
	"github.com/rtlbd/bdrouter/apps/core/internal/securityevents"
	"github.com/rtlbd/bdrouter/apps/core/internal/wallet"
	"github.com/rtlbd/bdrouter/apps/core/migrations/migrationstest"
)

const keysPassword = "dev-only-password-one"

// keysEnv serves the API with everything behind it, and keeps the emails that it sends.
type keysEnv struct {
	*testing.T
	mux   *http.ServeMux
	pool  *pgxpool.Pool
	owner *pgx.Conn
	hash  string // of keysPassword
	log   keysText
	mail  keysText
}

type keysText struct {
	mu   sync.Mutex
	text strings.Builder
}

func (t *keysText) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.text.Write(p)
}
func (t *keysText) String() string { t.mu.Lock(); defer t.mu.Unlock(); return t.text.String() }

// Send implements notify.Mailer.
func (t *keysText) Send(_ context.Context, m notify.Message) error {
	_, err := fmt.Fprintf(t, "To: %s\nSubject: %s\n%s\n", m.To, m.Subject, m.Text)
	return err
}

func newKeysEnv(t *testing.T) *keysEnv {
	t.Helper()
	roles := migrationstest.New(t)
	e := &keysEnv{T: t, owner: migrationstest.Connect(t, roles.Owner)}
	var err error
	if e.pool, err = database.OpenPool(t.Context(), roles.App); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.pool.Close)
	passwords := crypto.NewPasswords(4)
	if e.hash, err = passwords.Hash(t.Context(), keysPassword); err != nil {
		t.Fatal(err)
	}
	client, registry, log := valkeytest.Open(t), prometheus.NewRegistry(), slog.New(slog.NewTextHandler(&e.log, nil))
	console, _ := url.Parse("https://console.example")
	sessions := config.Sessions{Key: config.NewSecret("dev-only-customer-session-key-000000"),
		CSRFKey: config.NewSecret("dev-only-customer-csrf-key-000000000"), Idle: time.Hour, Lifetime: time.Hour}
	queue := notify.NewQueue(&e.mail, log, registry)
	invalidator := apikeys.NewInvalidator(client, log, registry)
	api, err := New(Deps{
		Pool: e.pool,
		Identity: identity.New(identity.Deps{
			Pool: e.pool, Sessions: sessions, Console: console, Passwords: passwords, Mail: queue, Log: log, Invalidator: invalidator,
			TOTPKeys: config.Keys{Version: 1, Current: config.NewSecret("dev-only-customer-totp-key-000000000")},
			Throttle: ratelimit.NewThrottle(client, crypto.NewHasher(sessions.Key, crypto.ForThrottles), "customer", log, registry),
			Events:   securityevents.NewRecorder(e.pool, log, registry),
		}),
		Keys:        apikeys.NewService(e.pool, config.Keys{Version: 1, Current: config.NewSecret("dev-only-pepper-0000")}, invalidator, queue, 100),
		Idempotency: idempotency.New(e.pool, crypto.NewHasher(sessions.Key, crypto.ForIdempotency)),
		Sessions:    sessions, Console: console, Log: log,
	})
	if err != nil {
		t.Fatal(err)
	}
	e.mux = muxOf(api)
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- queue.Run(ctx) }()
	t.Cleanup(func() {
		stop()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	return e
}

// keysUser is a customer who has logged in.
type keysUser struct {
	*keysEnv
	id, orgID    uuid.UUID
	email        string
	cookie       *http.Cookie
	csrf, remote string
}

func (e *keysEnv) user() keysUser {
	e.Helper()
	u := keysUser{keysEnv: e, id: ids.New(), orgID: ids.New()}
	u.email = "dev-only-" + u.id.String() + "@example.invalid"
	u.remote = fmt.Sprintf("[2001:db8:%x:%x::1]:1", u.id[14:15], u.id[15:]) // the throttle counts by network
	err := pgx.BeginFunc(e.Context(), e.pool, func(tx pgx.Tx) error {
		batch := &pgx.Batch{}
		batch.Queue("INSERT INTO users (id, email, password_hash) VALUES ($1, $2, $3)", u.id, u.email, e.hash)
		batch.Queue("UPDATE users SET email_verified_at = now() WHERE id = $1", u.id)
		batch.Queue("INSERT INTO organizations (id, name, slug) VALUES ($1, 'o', $2)", u.orgID, "p-"+u.orgID.String())
		batch.Queue("INSERT INTO organization_members (org_id, user_id, role) VALUES ($1, $2, 'owner')", u.orgID, u.id)
		if err := tx.SendBatch(e.Context(), batch).Close(); err != nil {
			return err
		}
		return wallet.Open(e.Context(), tx, u.orgID)
	})
	if err != nil {
		e.Fatal(err)
	}
	w := u.send("POST", "/api/v1/auth/login", "", fmt.Sprintf(`{"email": %q, "password": %q}`, u.email, keysPassword))
	if w.Code != http.StatusOK || len(w.Result().Cookies()) != 2 {
		e.Fatalf("login: %d %s", w.Code, w.Body)
	}
	u.cookie, u.csrf = w.Result().Cookies()[1], w.Header().Get(webapi.CSRFHeader)
	return u
}

func (u keysUser) send(method, path, key, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequestWithContext(u.Context(), method, path, strings.NewReader(body))
	r.RemoteAddr = u.remote
	r.Header.Set(webapi.CSRFHeader, u.csrf)
	if u.cookie != nil {
		r.AddCookie(u.cookie)
	}
	if key != "" {
		r.Header.Set("Idempotency-Key", key)
	}
	w := httptest.NewRecorder()
	u.mux.ServeHTTP(w, r)
	return w
}

func (u keysUser) path(parts ...string) string {
	return "/api/v1/orgs/" + u.orgID.String() + "/api-keys" + strings.Join(parts, "")
}

// expect sends a request and returns the answer, which must have the status and the code of a problem.
func (u keysUser) expect(method, path, key, body string, status int, code string) map[string]any {
	u.Helper()
	w := u.send(method, path, key, body)
	var answer map[string]any
	if w.Body.Len() > 0 {
		if err := json.Unmarshal(w.Body.Bytes(), &answer); err != nil {
			u.Fatal(err)
		}
	}
	if got, _ := answer["code"].(string); w.Code != status || got != code {
		u.Fatalf("%s %s with %s: %d %s, want %d %s", method, path, body, w.Code, w.Body, status, code)
	}
	if store := w.Header().Get("Cache-Control"); !strings.Contains(store, "no-store") {
		u.Errorf("%s %s may be cached: %q", method, path, store)
	}
	return answer
}

func (e *keysEnv) count(sql string, args ...any) (n int) {
	e.Helper()
	if err := e.owner.QueryRow(e.Context(), sql, args...).Scan(&n); err != nil {
		e.Fatal(err)
	}
	return n
}

// withPassword adds the password to the fields of a body.
func withPassword(fields string) string {
	if fields != "" {
		fields += ", "
	}
	return `{` + fields + `"current_password": "` + keysPassword + `"}`
}

// The key is shown once: a repetition with the same Idempotency-Key names the resource alone.
func TestAnAPIKeyIsShownOnce(t *testing.T) {
	e := newKeysEnv(t)
	u := e.user()

	// A refused request leaves the Idempotency-Key free for the corrected one.
	u.expect("POST", u.path(), "create", `{"name": "n"}`, 422, "validation_failed")
	u.expect("POST", u.path(), "create", `{"name": "n", "current_password": "dev-only-wrong-password"}`, 401, "invalid_credentials")
	u.expect("POST", u.path(), "create", withPassword(`"scopes": []`), 422, "validation_failed")
	if n := e.count("SELECT (SELECT count(*) FROM api_keys) + (SELECT count(*) FROM idempotency_keys)"); n != 0 {
		t.Fatalf("%d rows after refused requests", n)
	}

	created := u.expect("POST", u.path(), "create", withPassword(`"name": "n"`), 201, "")
	id, secret := created["id"].(string), created["key"].(string)
	if _, err := apikeys.Parse(secret); err != nil {
		t.Error("the answer has no key")
	}
	replayed := u.expect("POST", u.path(), "create", withPassword(`"name": "n"`), 409, "idempotency_replay")
	if replayed["resource_type"] != "api_key" || replayed["resource_id"] != id {
		t.Errorf("got %v", replayed)
	}
	u.expect("POST", u.path(), "create", withPassword(`"name": "m"`), 409, "idempotency_key_reused")

	rotated := u.expect("POST", u.path("/", id, "/rotate"), "rotate", withPassword(""), 201, "")
	replayed = u.expect("POST", u.path("/", id, "/rotate"), "rotate", withPassword(""), 409, "idempotency_replay")
	if replayed["resource_id"] != rotated["id"] || rotated["id"] == id || rotated["key"] == secret {
		t.Errorf("got %v", replayed)
	}
	u.expect("POST", u.path("/", id, "/rotate"), "", withPassword(""), 409, "conflict")
	if n := e.count("SELECT count(*) FROM api_keys"); n != 2 {
		t.Errorf("%d keys", n)
	}

	// Two emails, to the user, with the public parts.
	deadline := time.Now().Add(5 * time.Second)
	for strings.Count(e.mail.String(), "To: ") < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	mail := e.mail.String()
	if strings.Count(mail, "To: "+u.email+"\n") != 2 || !strings.Contains(mail, created["key_prefix"].(string)) || !strings.Contains(mail, rotated["key_prefix"].(string)) {
		t.Errorf("the emails are\n%s", mail)
	}

	list := u.expect("GET", u.path("?status=active"), "", "", 200, "")
	one := u.expect("GET", u.path("/", rotated["id"].(string)), "", "", 200, "")
	if data := list["data"].([]any); len(data) != 1 || data[0].(map[string]any)["id"] != rotated["id"] || one["status"] != "active" {
		t.Errorf("got %v and %v", list, one)
	}
	var fields []string
	for name := range one {
		fields = append(fields, name)
	}
	slices.Sort(fields)
	if want := "allowed_ips allowed_models created_at created_by expires_at id key_prefix last4 last_used_at name revoked_at rpm_limit scopes status tpm_limit"; strings.Join(fields, " ") != want {
		t.Errorf("a key has the fields %v", fields)
	}
	u.expect("GET", u.path("?status=lost"), "", "", 422, "validation_failed")

	// Neither secret is in another answer, the database, the emails or the log, and neither is the password.
	var stored string
	if err := e.owner.QueryRow(t.Context(), `SELECT (SELECT string_agg(i::text, ' ') FROM idempotency_keys i) || (SELECT string_agg(a::text, ' ') FROM audit_logs a) ||
	                                                (SELECT string_agg(k::text, ' ') FROM api_keys k)`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	everything := fmt.Sprint(stored, mail, e.log.String(), list, one, replayed)
	for _, text := range []string{secret, rotated["key"].(string), keysPassword} {
		if strings.Contains(everything, text) || strings.Contains(everything, fmt.Sprintf("%x", text)) {
			t.Error("a secret was stored or shown again")
		}
	}
}

func TestTheEditOfAKeyAsksForThePasswordOnlyWhenItGivesMore(t *testing.T) {
	e := newKeysEnv(t)
	u := e.user()
	id := u.expect("POST", u.path(), "", withPassword(`"name": "n", "rpm_limit": 10`), 201, "")["id"].(string)
	path := u.path("/", id)
	u.expect("PATCH", path, "", `{"name": "m", "rpm_limit": 9}`, 200, "")
	u.expect("PATCH", path, "", `{"rpm_limit": null}`, 403, "reauthentication_required")
	u.expect("PATCH", path, "", `{"rpm_limit": null, "current_password": "dev-only-wrong-password"}`, 401, "invalid_credentials")
	if v := u.expect("GET", path, "", "", 200, ""); v["rpm_limit"] != 9.0 || v["name"] != "m" {
		t.Errorf("got %v", v)
	}
	if v := u.expect("PATCH", path, "", withPassword(`"rpm_limit": null`), 200, ""); v["rpm_limit"] != nil {
		t.Errorf("got %v", v)
	}
	u.expect("PATCH", path, "", `{"organization": "x"}`, 422, "validation_failed")
	for range 2 {
		if w := u.send("DELETE", path, "", ""); w.Code != http.StatusNoContent {
			t.Errorf("revoke: %d %s", w.Code, w.Body)
		}
	}
	u.expect("PATCH", path, "", `{"name": "x"}`, 409, "conflict")
}

// The router checks the organization of the path; the key in it must belong to that one too.
func TestAKeyOfAnotherOrganizationIsNotFound(t *testing.T) {
	e := newKeysEnv(t)
	victim, thief := e.user(), e.user()
	id := victim.expect("POST", victim.path(), "", withPassword(`"name": "n"`), 201, "")["id"].(string)
	state := func() int {
		return e.count("SELECT count(*) FROM api_keys k WHERE k.name = 'n' AND k.status = 'active' AND NOT EXISTS (SELECT FROM api_keys o WHERE o.id <> k.id)")
	}
	for _, path := range []string{victim.path("/", id), thief.path("/", id)} {
		thief.expect("GET", path, "", "", 404, "not_found")
		thief.expect("PATCH", path, "", withPassword(`"name": "x"`), 404, "not_found")
		thief.expect("DELETE", path, "", "", 404, "not_found")
		thief.expect("POST", path+"/rotate", "", withPassword(""), 404, "not_found")
	}
	thief.expect("GET", victim.path(), "", "", 404, "not_found")
	thief.expect("POST", victim.path(), "", withPassword(`"name": "x"`), 404, "not_found")
	if data := thief.expect("GET", thief.path(), "", "", 200, "")["data"].([]any); len(data) != 0 || state() != 1 {
		t.Errorf("the thief sees %v, or changed the key", data)
	}
}

// The same request many times at once, as a client that is impatient sends it.
func TestRepeatedCreationsMakeOneKey(t *testing.T) {
	u := newKeysEnv(t).user()
	var wait sync.WaitGroup
	codes := make(chan int, 4)
	for range cap(codes) {
		wait.Go(func() {
			w := u.send("POST", u.path(), "k", withPassword(`"name": "n"`))
			if w.Code != http.StatusCreated && !strings.Contains(w.Body.String(), "idempotency_replay") && !strings.Contains(w.Body.String(), "idempotency_in_progress") {
				t.Errorf("%d %s", w.Code, w.Body)
			}
			codes <- w.Code
		})
	}
	wait.Wait()
	close(codes)
	created := 0
	for code := range codes {
		if code == http.StatusCreated {
			created++
		}
	}
	if n := u.count("SELECT count(*) FROM api_keys"); created != 1 || n != 1 {
		t.Errorf("%d answers with a key, %d keys", created, n)
	}
}

// A password that is reset between its check and the transaction gives no key.
func TestAResetPasswordIssuesNoKey(t *testing.T) {
	u := newKeysEnv(t).user()
	tx, err := u.owner.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	// The check reads the old hash, and the transaction of the creation waits for this one.
	if _, err := tx.Exec(t.Context(), "UPDATE users SET password_hash = '!' WHERE id = $1", u.id); err != nil {
		t.Fatal(err)
	}
	answer := make(chan *httptest.ResponseRecorder, 1)
	go func() { answer <- u.send("POST", u.path(), "", withPassword(`"name": "n"`)) }()
	select {
	case w := <-answer:
		t.Fatalf("the creation did not wait: %d %s", w.Code, w.Body)
	case <-time.After(time.Second):
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if w := <-answer; w.Code != http.StatusUnauthorized || u.count("SELECT count(*) FROM api_keys") != 0 {
		t.Errorf("%d %s", w.Code, w.Body)
	}
}

// Each change waits for the end of the one audit log. One customer in a loop must not make everybody else
// wait for it, the staff included.
func TestOneCustomerCannotFillTheAuditLog(t *testing.T) {
	e := newKeysEnv(t)
	u, other := e.user(), e.user()
	key := u.expect("POST", u.path(), "", withPassword(`"name": "n"`), 201, "")["id"].(string)
	entries := func() int { return e.count("SELECT count(*) FROM audit_logs") }
	change := func(u keysUser, i int) *httptest.ResponseRecorder {
		return u.send("PATCH", "/api/v1/orgs/"+u.orgID.String(), "", fmt.Sprintf(`{"name": "n%d"}`, i))
	}
	before := entries()
	var last *httptest.ResponseRecorder
	for i := range 200 {
		last = change(u, i)
	}
	if n := entries() - before; n < 30 || n > 120 { // the minute can turn in between
		t.Errorf("%d entries in the audit log", n)
	}
	if last.Code != http.StatusTooManyRequests || last.Header().Get("Retry-After") == "" || !strings.Contains(last.Body.String(), `"rate_limited"`) {
		t.Errorf("the last change: %d %s", last.Code, last.Body)
	}
	if w := change(other, 0); w.Code != http.StatusOK {
		t.Errorf("another customer: %d %s", w.Code, w.Body)
	}
	// Whoever uses a stolen session like this cannot keep the owner from revoking it, or a key.
	u.expect("DELETE", u.path("/", key), "", "", 204, "")
	u.expect("GET", "/api/v1/auth/sessions", "", "", 200, "")
}
