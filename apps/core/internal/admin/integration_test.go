//go:build integration

package admin

import (
	"bytes"
	"encoding/base32"
	"encoding/json"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/rtlbd/bdrouter/apps/core/api/openapi"
	"github.com/rtlbd/bdrouter/apps/core/internal/approvals"
	"github.com/rtlbd/bdrouter/apps/core/internal/backoffice"
	"github.com/rtlbd/bdrouter/apps/core/internal/control"
	"github.com/rtlbd/bdrouter/apps/core/internal/idempotency"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/crypto"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/database"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/database/dbtest"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/valkey/valkeytest"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/webapi"
	"github.com/rtlbd/bdrouter/apps/core/internal/pricebook"
	"github.com/rtlbd/bdrouter/apps/core/internal/ratelimit"
	"github.com/rtlbd/bdrouter/apps/core/internal/securityevents"
	"github.com/rtlbd/bdrouter/apps/core/internal/staff"
	"github.com/rtlbd/bdrouter/apps/core/migrations/migrationstest"
)

// system is the whole Admin API on a database, as the process wires it.
type system struct {
	*testing.T
	api      *API
	handler  http.Handler
	operator *staff.Operator
	owner    *pgx.Conn
	orgID    uuid.UUID
}

func setup(t *testing.T) *system {
	t.Helper()
	s, _ := setupRoles(t)
	return s
}

// setupRoles is setup for a test that also needs the other roles of the database.
func setupRoles(t *testing.T) (*system, dbtest.Roles) {
	t.Helper()
	roles := migrationstest.New(t)
	pool, err := database.OpenPool(t.Context(), roles.Staff)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	log, registry := slog.New(slog.NewTextHandler(io.Discard, nil)), prometheus.NewRegistry()
	key := config.NewSecret("dev-only-session-key-" + ids.New().String()) // new, so that tests share no counter
	sessions := config.Sessions{Key: key, CSRFKey: config.NewSecret("dev-only-csrf-key"), Idle: time.Hour, Lifetime: time.Hour}
	passwords, events, kinds := crypto.NewPasswords(2), securityevents.NewRecorder(pool, log, registry), backoffice.Kinds()
	priceAlerts, settingAlerts := pricebook.NewAlerts(log, registry), control.NewAlerts(log, registry)
	maps.Copy(kinds, pricebook.Kinds(priceAlerts))
	maps.Copy(kinds, control.Kinds(settingAlerts))
	requests := approvals.New(pool, kinds)
	s := &system{T: t, operator: staff.NewOperator(pool, passwords), owner: migrationstest.Connect(t, roles.Owner), orgID: ids.New()}
	s.api, err = New(Deps{
		Pool: pool,
		Staff: staff.New(staff.Deps{
			Pool: pool, Sessions: sessions, TOTPKeys: config.Keys{Version: 1, Current: config.NewSecret("dev-only-totp-key-of-32-bytes-one")}, Passwords: passwords,
			Throttle: ratelimit.NewThrottle(valkeytest.Open(t), crypto.NewHasher(key, crypto.ForThrottles), "staff", log, registry), Events: events, Log: log,
		}, registry),
		Approvals: requests, Backoffice: backoffice.New(pool, requests), Prices: pricebook.New(pool, requests, priceAlerts),
		Control: control.New(pool, requests, settingAlerts), GatewayVersion: "v0.0.0", Idempotency: idempotency.New(pool, crypto.NewHasher(key, crypto.ForIdempotency)),
		Events: events, Sessions: sessions, Console: &url.URL{Scheme: "https", Host: "staff.example"}, Log: log,
	})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	for _, route := range s.api.Routes() {
		mux.Handle(route.Pattern, route.Handler)
	}
	s.handler = mux
	s.exec("INSERT INTO organizations (id, name, slug) VALUES ($1, 'o', 'o')", s.orgID)
	return s, roles
}

func (s *system) exec(sql string, args ...any) {
	s.Helper()
	if _, err := s.owner.Exec(s.Context(), sql, args...); err != nil {
		s.Fatal(err)
	}
}

func (s *system) one(sql string, args ...any) string {
	s.Helper()
	var got string
	if err := s.owner.QueryRow(s.Context(), "SELECT coalesce(("+sql+")::text, 'null')", args...).Scan(&got); err != nil {
		s.Fatal(err)
	}
	return got
}

// browser keeps what a console keeps: the cookie and the CSRF token.
type browser struct {
	*system
	cookie, csrf string
	key          string // the Idempotency-Key of the next request
	secret       string // of the second factor
	login        staff.Credentials
}

type answered struct {
	status int
	code   string
	body   string
	retry  string // the header Retry-After
}

func (a answered) into(t *testing.T, value any) {
	t.Helper()
	if err := json.Unmarshal([]byte(a.body), value); err != nil || a.status >= 300 {
		t.Fatalf("%d %s: %v", a.status, a.body, err)
	}
}

func (b *browser) do(method, path string, body any) answered {
	b.Helper()
	var sent io.Reader
	if body != nil {
		text, err := json.Marshal(body)
		if err != nil {
			b.Fatal(err)
		}
		sent = bytes.NewReader(text)
	}
	r := httptest.NewRequestWithContext(b.Context(), method, "/admin/v1"+path, sent)
	r.Header.Set("Origin", "https://staff.example")
	if body != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	if b.cookie != "" {
		r.AddCookie(&http.Cookie{Name: SessionCookie, Value: b.cookie})
	}
	if b.csrf != "" {
		r.Header.Set(webapi.CSRFHeader, b.csrf)
	}
	if b.key != "" {
		r.Header.Set("Idempotency-Key", b.key)
		b.key = ""
	}
	w := httptest.NewRecorder()
	b.handler.ServeHTTP(w, r)
	for _, cookie := range w.Result().Cookies() {
		if cookie.Name != SessionCookie || !cookie.Secure || !cookie.HttpOnly || cookie.Path != "/" || cookie.Domain != "" || cookie.SameSite != http.SameSiteStrictMode {
			b.Errorf("cookie %+v", cookie)
		}
		b.cookie = cookie.Value
	}
	if token := w.Header().Get(webapi.CSRFHeader); token != "" {
		b.csrf = token
	}
	var refusal struct{ Code string }
	_ = json.Unmarshal(w.Body.Bytes(), &refusal)
	return answered{w.Code, refusal.Code, w.Body.String(), w.Header().Get("Retry-After")}
}

func (b *browser) want(got answered, status int, code string) {
	b.Helper()
	if got.status != status || got.code != code {
		b.Errorf("got %d %q %.200s, want %d %q", got.status, got.code, got.body, status, code)
	}
}

// person makes an account on the command line and sets it up in the browser.
func (s *system) person(role staff.Role) *browser {
	s.Helper()
	b := s.pending(role)
	var enrolled staff.Enrollment
	b.do("POST", "/auth/mfa/totp/enroll", nil).into(s.T, &enrolled)
	b.secret = enrolled.Secret
	b.want(b.do("POST", "/auth/mfa/totp/verify", map[string]string{"code": b.code()}), 200, "")
	return b
}

func (s *system) pending(role staff.Role) *browser {
	s.Helper()
	email := "dev-only-" + ids.New().String() + "@example.invalid"
	password, err := s.operator.Create(s.Context(), email, role)
	if err != nil {
		s.Fatal(err)
	}
	b := &browser{system: s, login: staff.Credentials{Email: email, Password: password}}
	b.want(b.do("POST", "/auth/login", b.login), 200, "")
	return b
}

// again is the same person in another browser, with the password only.
func (b *browser) again() *browser {
	b.Helper()
	other := &browser{system: b.system, login: b.login, secret: b.secret}
	other.want(other.do("POST", "/auth/login", b.login), 200, "")
	return other
}

func (b *browser) code() string {
	b.Helper()
	secret, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(b.secret)
	if err != nil {
		b.Fatal(err)
	}
	return crypto.TOTPCode(secret, time.Now())
}

// Acceptance criterion: every cell of the matrix, with sessions that went through the login.
func TestEveryRoleOnEveryEndpointWithRealSessions(t *testing.T) {
	s := setup(t)
	matrix, err := openapi.Permissions()
	if err != nil {
		t.Fatal(err)
	}
	path := func(pattern string) (method, _ string) {
		method, p, _ := strings.Cut(pattern, " /admin/v1")
		return method, strings.NewReplacer("{org_id}", uuid.Nil.String(), "{wallet_id}", uuid.Nil.String(), "{id}", uuid.Nil.String(), "{key}", "none").Replace(p)
	}
	waiting, stranger := s.pending(staff.Owner), &browser{system: s}
	known := s.person(staff.Owner).again()
	for _, role := range []staff.Role{staff.Owner, staff.Finance, staff.Support, staff.Catalog, staff.Readonly} {
		b := s.person(role)
		for _, e := range s.api.endpoints() {
			if e.need != webapi.Full {
				continue
			}
			method, p := path(e.pattern)
			var body any
			if method != "GET" && method != "DELETE" {
				body = map[string]any{}
			}
			denied := s.one("SELECT count(*) FROM security_events WHERE kind = 'permission_denied'")
			got := b.do(method, p, body)
			allowed := e.permission == staff.Self || slices.Contains(matrix[string(e.permission)], string(role))
			if allowed == (got.code == "forbidden") || got.status >= 500 || got.status == 401 || got.code == "csrf_failed" {
				t.Errorf("%s as %s: %d %s, allowed %v", e.pattern, role, got.status, got.code, allowed)
			}
			if recorded := s.one("SELECT count(*) FROM security_events WHERE kind = 'permission_denied'") != denied; recorded == allowed {
				t.Errorf("%s as %s: recorded %v", e.pattern, role, recorded)
			}
			if role == staff.Owner {
				// The password alone opens nothing.
				waiting.want(waiting.do(method, p, body), 403, "mfa_required")
				known.want(known.do(method, p, body), 403, "mfa_required")
				stranger.want(stranger.do(method, p, body), 401, "unauthenticated")
			}
		}
	}

	// Nor does it replace the factor that the person has.
	known.want(known.do("POST", "/auth/mfa/totp/enroll", nil), 409, "conflict")
	known.want(known.do("POST", "/auth/mfa", map[string]string{"code": "12345a"}), 422, "validation_failed")
	known.want(known.do("GET", "/orgs", nil), 403, "mfa_required")
	s.exec("UPDATE staff_users SET last_used_step = NULL")
	known.want(known.do("POST", "/auth/mfa", map[string]string{"code": known.code()}), 200, "")
	known.want(known.do("GET", "/orgs", nil), 200, "")
}

func TestRequestsOfAnotherSiteAreRefused(t *testing.T) {
	s := setup(t)
	b := s.person(staff.Owner)
	csrf := b.csrf
	b.csrf = ""
	b.want(b.do("POST", "/staff", staff.NewUser{Email: "a@example.invalid", Role: staff.Support}), 403, "csrf_failed")
	b.csrf = s.person(staff.Owner).csrf
	b.want(b.do("POST", "/staff", staff.NewUser{Email: "a@example.invalid", Role: staff.Support}), 403, "csrf_failed")
	b.csrf = csrf
	b.want(b.do("POST", "/staff", staff.NewUser{Email: "a@example.invalid", Role: staff.Support}), 201, "")
}

// Acceptance criterion: a change of the limits takes two people, and both are in the audit log.
func TestTwoPeopleChangeTheLimits(t *testing.T) {
	s := setup(t)
	maker, checker, finance := s.person(staff.Support), s.person(staff.Owner), s.person(staff.Finance)
	limits := "/orgs/" + s.orgID.String() + "/limits"
	body := map[string]any{"rpm_limit": 600, "tpm_limit": nil, "max_concurrent_requests": 40, "reason": "growth"}

	maker.want(maker.do("PUT", limits, map[string]any{"rpm_limit": 600, "reason": "growth"}), 422, "validation_failed")
	var first, again approvals.Approval
	maker.key = "one"
	maker.do("PUT", limits, body).into(t, &first)
	maker.key = "one"
	maker.do("PUT", limits, body).into(t, &again)
	if first.ID != again.ID || first.Status != "pending" {
		t.Errorf("got %+v, then %+v", first, again)
	}
	path := "/approvals/" + first.ID.String()
	maker.want(maker.do("POST", path+"/approve", nil), 403, "self_approval_not_allowed")
	finance.want(finance.do("POST", path+"/approve", nil), 403, "forbidden")
	checker.want(checker.do("POST", path+"/cancel", nil), 403, "forbidden")
	checker.want(checker.do("POST", path+"/reject", map[string]any{}), 422, "validation_failed")
	checker.want(checker.do("POST", path+"/approve", map[string]string{"note": "fine"}), 200, "")
	checker.want(checker.do("POST", path+"/approve", nil), 409, "approval_not_pending")
	var now backoffice.Limits
	finance.do("GET", limits, nil).into(t, &now)
	if now.RPMLimit == nil || *now.RPMLimit != 600 || now.TPMLimit != nil {
		t.Errorf("got %+v", now)
	}
	if got := s.one(`SELECT string_agg(action || ' ' || u.role, ', ' ORDER BY seq) FROM audit_logs JOIN staff_users u ON u.id = actor_id WHERE target_id = $1`, first.ID.String()); got != "approval_request.created support, approval_request.approved owner" {
		t.Errorf("audit: %s", got)
	}
}

// A kind that is not offered is refused behind the router, and recorded like a refusal there.
func TestADeniedKindIsRecorded(t *testing.T) {
	s := setup(t)
	b := s.person(staff.Owner)
	id := ids.New()
	s.exec(`INSERT INTO approval_requests (id, kind, subject_type, payload, amount_micros, currency, reason, requested_by)
	        SELECT $1, 'manual_topup', 'wallet', '{}', 1, 'BDT', 'x', id FROM staff_users LIMIT 1`, id)
	path := "/approvals/" + id.String()
	b.want(b.do("POST", path+"/reject", map[string]string{"reason": "x"}), 403, "forbidden")
	b.want(b.do("POST", path+"/cancel", nil), 403, "forbidden")
	b.want(b.do("POST", path+"/approve", nil), 403, "forbidden")
	want := `POST /admin/v1/approvals/{id}/reject manual_topup owner, POST /admin/v1/approvals/{id}/cancel manual_topup owner, POST /admin/v1/approvals/{id}/approve manual_topup owner`
	if got := s.one(`SELECT string_agg(concat_ws(' ', detail->>'operation', detail->>'permission', detail->>'role'), ', ' ORDER BY id) FROM security_events WHERE kind = 'permission_denied'`); got != want {
		t.Errorf("events: %s", got)
	}
}

// Acceptance criterion: a repetition of a request with a secret in its answer returns no secret.
func TestARepetitionShowsNoSecret(t *testing.T) {
	s := setup(t)
	b := s.pending(staff.Owner)
	b.key = "enroll"
	var enrolled staff.Enrollment
	b.do("POST", "/auth/mfa/totp/enroll", nil).into(t, &enrolled)
	b.key = "enroll"
	b.want(b.do("POST", "/auth/mfa/totp/enroll", nil), 409, "idempotency_replay")
	b.secret = enrolled.Secret
	b.want(b.do("POST", "/auth/mfa/totp/verify", map[string]string{"code": b.code()}), 200, "")

	body := staff.NewUser{Email: "new@example.invalid", Role: staff.Support}
	b.key = "k"
	var created staff.Created
	b.do("POST", "/staff", body).into(t, &created)
	b.key = "k"
	second := b.do("POST", "/staff", body)
	b.want(second, 409, "idempotency_replay")
	if created.InitialPassword == "" || strings.Contains(second.body, created.InitialPassword) || !strings.Contains(second.body, created.ID.String()) {
		t.Errorf("the repetition: %s", second.body)
	}
	if stored := s.one("SELECT string_agg(row_to_json(k)::text, ' ') FROM idempotency_keys k"); strings.Contains(stored, created.InitialPassword) || strings.Contains(stored, enrolled.Secret) {
		t.Error("a secret is stored with the key")
	}
	if got := s.one("SELECT count(*) FROM staff_users"); got != "2" {
		t.Errorf("%s staff users", got)
	}
}

func TestTheSessionOfTheBrowserEnds(t *testing.T) {
	s := setup(t)
	b := s.person(staff.Readonly)
	var me staff.Me
	b.do("GET", "/me", nil).into(t, &me)
	if me.Role != staff.Readonly || !slices.Contains(me.Permissions, staff.ViewAuditLog) || slices.Contains(me.Permissions, staff.ManageStaff) {
		t.Errorf("got %+v", me)
	}
	old := b.cookie
	b.want(b.do("POST", "/auth/logout", nil), 204, "")
	if b.cookie != "" {
		t.Error("the cookie is still there")
	}
	b.cookie = old
	b.want(b.do("GET", "/me", nil), 401, "unauthenticated")
}

// An outage of the database is an error without a cause in the answer.
func TestAnOutageOfTheDatabaseIsNoRefusal(t *testing.T) {
	s := setup(t)
	b := s.person(staff.Owner)
	s.api.Pool.Close()
	got := b.do("GET", "/me", nil)
	if got.status != 500 && got.status != 503 || strings.Contains(got.body, "pool") {
		t.Errorf("got %d %s", got.status, got.body)
	}
}

// Whoever may manage staff cannot become the single operator by disabling everybody else.
func TestDisablingTheOthersMakesNoSingleOperator(t *testing.T) {
	s := setup(t)
	alone, other := s.person(staff.Owner), s.person(staff.Support)
	limits := "/orgs/" + s.orgID.String() + "/limits"
	var request approvals.Approval
	alone.do("PUT", limits, map[string]any{"rpm_limit": 600, "tpm_limit": nil, "max_concurrent_requests": nil, "reason": "growth"}).into(t, &request)
	approve := "/approvals/" + request.ID.String() + "/approve"
	alone.want(alone.do("POST", approve, nil), 403, "self_approval_not_allowed")

	account := "/staff/" + s.one("SELECT id FROM staff_users WHERE email = $1", other.login.Email)
	alone.want(alone.do("PATCH", account, map[string]string{"status": "disabled"}), 200, "")
	alone.want(alone.do("POST", approve, nil), 403, "self_approval_not_allowed")

	// Once the account is gone for as long as a new one waits, there really is one operator.
	s.exec("UPDATE staff_users SET access_changed_at = now() - interval '7 days' WHERE status = 'disabled'")
	alone.want(alone.do("POST", approve, nil), 200, "")
}

// A parameter that is not UTF-8 is a mistake of the caller. PostgreSQL would refuse it.
func TestAParameterThatIsNoText(t *testing.T) {
	s := setup(t)
	b := s.person(staff.Owner)
	for _, path := range []string{"/orgs?q=%ff", "/users?email=%ff", "/requests?error_code=%c3%28", "/audit-logs?action=%ff"} {
		b.want(b.do("GET", path, nil), 422, "validation_failed")
	}
}

// A search that takes too long, here because it waits for a lock, gives its connection back.
func TestASlowReadEnds(t *testing.T) {
	s := setup(t)
	b := s.person(staff.Owner)
	defer func(d time.Duration) { readTimeout = d }(readTimeout)
	readTimeout = 200 * time.Millisecond
	tx, err := s.owner.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), "LOCK TABLE organizations"); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/orgs", "/orgs/" + s.orgID.String()} {
		b.want(b.do("GET", path, nil), 503, "service_unavailable")
	}
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	b.want(b.do("GET", "/orgs", nil), 200, "")
}
