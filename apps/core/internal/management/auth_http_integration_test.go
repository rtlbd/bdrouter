//go:build integration

package management

import (
	"context"
	"encoding/base32"
	"encoding/binary"
	"encoding/json"
	"log/slog"
	"maps"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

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
	"github.com/rtlbd/bdrouter/apps/core/migrations/migrationstest"
)

const (
	authPassword = "dev-only-password-one"
	authWrong    = "dev-only-wrong-password"
)

// authEnv is the API with its database and a mailbox.
type authEnv struct {
	t     *testing.T
	api   *API
	mux   *http.ServeMux
	owner *pgxpool.Pool
	inbox chan notify.Message
}

// Send implements notify.Mailer.
func (e *authEnv) Send(_ context.Context, m notify.Message) error { e.inbox <- m; return nil }

func newAuthEnv(t *testing.T) *authEnv {
	t.Helper()
	t.Parallel()
	roles := migrationstest.New(t)
	open := func(address config.Database) *pgxpool.Pool {
		pool, err := database.OpenPool(t.Context(), address)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(pool.Close)
		return pool
	}
	e := &authEnv{t: t, owner: open(roles.Owner), inbox: make(chan notify.Message, 100)}
	pool, client, registry, log := open(roles.App), valkeytest.Open(t), prometheus.NewRegistry(), slog.New(slog.DiscardHandler)
	sessions := config.Sessions{
		Key: config.NewSecret("dev-only-customer-session-key-000000"), CSRFKey: config.NewSecret("dev-only-customer-csrf-key-000000000"),
		Idle: 14 * 24 * time.Hour, Lifetime: 30 * 24 * time.Hour,
	}
	console, _ := url.Parse("https://console.example")
	mail, invalidator := notify.NewQueue(e, log, registry), apikeys.NewInvalidator(client, log, registry)
	var err error
	e.api, err = New(Deps{
		Pool: pool,
		Identity: identity.New(identity.Deps{
			Pool: pool, Sessions: sessions, Console: console, Passwords: crypto.NewPasswords(2), Mail: mail, Log: log, Invalidator: invalidator,
			TOTPKeys: config.Keys{Version: 1, Current: config.NewSecret("dev-only-customer-totp-key-000000000")},
			Throttle: ratelimit.NewThrottle(client, crypto.NewHasher(sessions.Key, crypto.ForThrottles), "customer", log, registry),
			Events:   securityevents.NewRecorder(pool, log, registry),
		}),
		Keys:        apikeys.NewService(pool, config.Keys{Version: 1, Current: config.NewSecret("dev-only-pepper-00000000")}, invalidator, mail, 100),
		Idempotency: idempotency.New(pool, crypto.NewHasher(sessions.Key, crypto.ForIdempotency)),
		Sessions:    sessions, Console: console, Log: log,
	})
	if err != nil {
		t.Fatal(err)
	}
	e.mux = muxOf(e.api)
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = mail.Run(ctx) }()
	t.Cleanup(func() { stop(); <-done })
	return e
}

func (e *authEnv) token() string {
	e.t.Helper()
	select {
	case m := <-e.inbox:
		_, rest, _ := strings.Cut(m.Text, "#token=")
		token, _, _ := strings.Cut(rest, "\n")
		return token
	case <-time.After(10 * time.Second):
		e.t.Fatal("no email came")
		return ""
	}
}

func (e *authEnv) count(sql string) (n int) {
	e.t.Helper()
	if err := e.owner.QueryRow(e.t.Context(), sql).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

// browser keeps the cookie and the CSRF token as the console does. It has an address of its own.
type browser struct {
	e            *authEnv
	address      string
	cookie, csrf string
	device       string // of the browser, not of the session
	key          string // the Idempotency-Key of the next requests
}

func (e *authEnv) browser() *browser {
	var a [16]byte
	binary.BigEndian.PutUint64(a[:], rand.Uint64())
	a[0], a[1] = 0x20, 0x01
	return &browser{e: e, address: netip.AddrPortFrom(netip.AddrFrom16(a), 1).String()}
}

func (b *browser) send(method, path, body string) *httptest.ResponseRecorder {
	b.e.t.Helper()
	r := httptest.NewRequest(method, "/api/v1"+path, strings.NewReader(body))
	r.RemoteAddr = b.address
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	if b.cookie != "" {
		r.AddCookie(&http.Cookie{Name: SessionCookie, Value: b.cookie})
		r.Header.Set(webapi.CSRFHeader, b.csrf)
	}
	if b.device != "" {
		r.AddCookie(&http.Cookie{Name: DeviceCookie, Value: b.device})
	}
	if b.key != "" {
		r.Header.Set("Idempotency-Key", b.key)
	}
	w := httptest.NewRecorder()
	b.e.mux.ServeHTTP(w, r)
	for _, cookie := range w.Result().Cookies() {
		if cookie.Name != SessionCookie && cookie.Name != DeviceCookie || !cookie.HttpOnly || !cookie.Secure || cookie.Path != "/" || cookie.Domain != "" || cookie.SameSite != http.SameSiteLaxMode {
			b.e.t.Errorf("%s %s: cookie %+v", method, path, cookie)
		}
		if (cookie.MaxAge < 0) != (cookie.Value == "") {
			b.e.t.Errorf("%s %s: cookie %q with the age %d", method, path, cookie.Value, cookie.MaxAge)
		}
		if cookie.Value != "" && strings.Contains(w.Body.String(), cookie.Value) {
			b.e.t.Errorf("%s %s: the token is in the body", method, path)
		}
		if cookie.Name == DeviceCookie {
			b.device = cookie.Value
		} else {
			b.cookie = cookie.Value
		}
	}
	if csrf := w.Header().Get(webapi.CSRFHeader); csrf != "" {
		b.csrf = csrf
	}
	return w
}

// expect sends a request and returns the fields of its answer. code is that of a refusal, or "".
func (b *browser) expect(method, path, body string, status int, code string) map[string]any {
	b.e.t.Helper()
	w := b.send(method, path, body)
	var answer map[string]any
	if w.Body.Len() > 0 {
		if err := json.Unmarshal(w.Body.Bytes(), &answer); err != nil {
			b.e.t.Fatalf("%s %s: %s", method, path, w.Body)
		}
	}
	got, _ := answer["code"].(string)
	if w.Code != status || got != code {
		b.e.t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body)
	}
	return answer
}

func fields(pairs ...string) string {
	object := map[string]string{}
	for i := 0; i < len(pairs); i += 2 {
		object[pairs[i]] = pairs[i+1]
	}
	raw, _ := json.Marshal(object)
	return string(raw)
}

func names(object any) string {
	m, _ := object.(map[string]any)
	return strings.Join(slices.Sorted(maps.Keys(m)), " ")
}

// signUp registers an address, confirms it and signs in.
func (b *browser) signUp() (email string) {
	b.e.t.Helper()
	email = "dev-only-" + ids.New().String() + "@example.invalid"
	b.expect("POST", "/auth/register", fields("email", email, "password", authPassword, "display_name", "A"), 202, "")
	b.expect("POST", "/auth/verify-email", fields("token", b.e.token(), "password", authPassword), 204, "")
	b.expect("POST", "/auth/login", fields("email", email, "password", authPassword), 200, "")
	return email
}

// enroll sets up the second factor and returns the secret.
func (b *browser) enroll() []byte {
	b.e.t.Helper()
	answer := b.expect("POST", "/auth/mfa/totp/enroll", fields("current_password", authPassword), 200, "")
	secret, err := base32.StdEncoding.DecodeString(answer["secret"].(string))
	if err != nil {
		b.e.t.Fatal(err)
	}
	b.expect("POST", "/auth/mfa/totp/verify", fields("code", crypto.TOTPCode(secret, time.Now())), 204, "")
	return secret
}

func (e *authEnv) forgetSteps() {
	e.t.Helper()
	if _, err := e.owner.Exec(e.t.Context(), "UPDATE user_mfa_factors SET last_used_step = NULL"); err != nil {
		e.t.Fatal(err)
	}
}

func TestAuthThroughTheAPI(t *testing.T) {
	e := newAuthEnv(t)
	b := e.browser()
	email := b.signUp()
	if b.cookie == "" || b.csrf == "" {
		t.Fatal("the login gave no session")
	}
	me := b.expect("GET", "/me", "", 200, "")
	if names(me) != "organizations user" || names(me["user"]) != "created_at display_name email email_verified_at id mfa_enabled status" ||
		names(me["organizations"].([]any)[0]) != "id name role slug type" {
		t.Errorf("me: %v", me)
	}

	// A change of the password gives another token and another CSRF token, and the old ones are over.
	old := *b
	b.expect("POST", "/auth/password/change", fields("current_password", authPassword, "new_password", "dev-only-password-two"), 204, "")
	if b.cookie == old.cookie || b.csrf == old.csrf {
		t.Error("the session kept its tokens")
	}
	old.expect("GET", "/me", "", 401, "unauthenticated")
	b.expect("POST", "/auth/password/change", fields("current_password", "dev-only-password-two", "new_password", authPassword), 204, "")

	secret := b.enroll()
	codes := b.expect("POST", "/auth/mfa/recovery-codes", fields("current_password", authPassword), 200, "")["recovery_codes"].([]any)
	if len(codes) != 10 {
		t.Errorf("%d recovery codes", len(codes))
	}

	// A pending session can complete the login or leave it, and nothing else.
	second := e.browser()
	answer := second.expect("POST", "/auth/login", fields("email", email, "password", authPassword), 200, "")
	if user, present := answer["user"]; answer["mfa_required"] != true || !present || user != nil {
		t.Errorf("login: %v", answer)
	}
	for _, endpoint := range e.api.endpoints() {
		if endpoint.need != webapi.Full {
			continue
		}
		method, path := request(endpoint)
		second.expect(method, strings.TrimPrefix(path, "/api/v1"), "{}", 403, "mfa_required")
	}
	second.expect("POST", "/auth/login/mfa", fields("code", "abcdef"), 422, "validation_failed")
	e.forgetSteps()
	pending := *second
	answer = second.expect("POST", "/auth/login/mfa", fields("code", crypto.TOTPCode(secret, time.Now())), 200, "")
	if names(answer) != "user" || second.cookie == pending.cookie {
		t.Errorf("second factor: %v", answer)
	}
	second.expect("POST", "/auth/login/mfa", fields("code", "123456"), 409, "conflict")

	sessions := second.expect("GET", "/auth/sessions", "", 200, "")["data"].([]any)
	if len(sessions) != 2 || names(sessions[0]) != "created_at current expires_at id ip last_seen_at user_agent" {
		t.Fatalf("sessions: %v", sessions)
	}
	first := sessions[1].(map[string]any)
	if first["current"] != false {
		t.Errorf("the older session: %v", first)
	}
	second.expect("DELETE", "/auth/sessions/"+first["id"].(string), "", 204, "")
	b.expect("GET", "/me", "", 401, "unauthenticated")

	// Ending the session of the request itself is a logout.
	second.expect("DELETE", "/auth/sessions/"+sessions[0].(map[string]any)["id"].(string), "", 204, "")
	if second.cookie != "" {
		t.Error("the cookie stayed")
	}
	third := e.browser()
	third.expect("POST", "/auth/login", fields("email", email, "password", authPassword), 200, "")
	third.expect("POST", "/auth/login/mfa", fields("recovery_code", codes[0].(string)), 200, "")
	third.expect("DELETE", "/auth/mfa/totp", fields("current_password", authPassword), 204, "")
	kept := *third
	third.expect("DELETE", "/auth/mfa/totp", fields("current_password", authPassword), 204, "") // without a factor nothing happens
	if third.cookie != kept.cookie {
		t.Error("the session changed without a reason")
	}
	third.expect("POST", "/auth/logout", "", 204, "")
	if third.cookie != "" {
		t.Error("the cookie stayed after the logout")
	}
	kept.expect("GET", "/me", "", 401, "unauthenticated")

	// A pending session can leave.
	third.expect("POST", "/auth/login", fields("email", email, "password", authPassword), 200, "")
	third.expect("POST", "/auth/logout", "", 204, "")

	// The reset.
	third.expect("POST", "/auth/password/forgot", fields("email", email), 202, "")
	third.expect("POST", "/auth/password/reset", fields("token", e.token(), "new_password", "dev-only-password-two"), 204, "")
	third.expect("POST", "/auth/login", fields("email", email, "password", "dev-only-password-two"), 200, "")
}

// Strangers who send wrong passwords for an address do not keep its owner from the login, also after a
// logout. A browser that was never signed in to the account has to wait like they do.
func TestAuthKnowsTheBrowserOfTheOwner(t *testing.T) {
	e := newAuthEnv(t)
	owner, other := e.browser(), e.browser()
	email := owner.signUp()
	other.signUp()
	owner.expect("POST", "/auth/logout", "", 204, "")
	login := func(password string) string { return fields("email", email, "password", password) }
	for range 5 {
		e.browser().expect("POST", "/auth/login", login(authWrong), 401, "invalid_credentials")
	}
	for name, stranger := range map[string]*browser{"new": e.browser(), "of another account": other} {
		if w := stranger.send("POST", "/auth/login", login(authPassword)); w.Code != http.StatusTooManyRequests {
			t.Errorf("a browser %s: %d %s", name, w.Code, w.Body)
		}
	}
	owner.expect("POST", "/auth/login", login(authPassword), 200, "")
	// The mark opens nothing, and guesses with it have to wait too.
	thief := e.browser()
	thief.device = owner.device
	thief.expect("GET", "/me", "", 401, "unauthenticated")
	for range 5 {
		thief.expect("POST", "/auth/login", login(authWrong), 401, "invalid_credentials")
	}
	if w := thief.send("POST", "/auth/login", login(authPassword)); w.Code != http.StatusTooManyRequests {
		t.Errorf("after five guesses with the mark: %d", w.Code)
	}
}

// Whoever asks learns nothing from the bytes or the headers of an answer.
func TestAuthAnswersAreTheSameForKnownAndUnknownAddresses(t *testing.T) {
	e := newAuthEnv(t)
	known := e.browser().signUp()
	unverified := "dev-only-" + ids.New().String() + "@example.invalid"
	e.browser().expect("POST", "/auth/register", fields("email", unverified, "password", authPassword, "display_name", "A"), 202, "")
	for name, ask := range map[string]func(email string) *httptest.ResponseRecorder{
		"register": func(email string) *httptest.ResponseRecorder {
			return e.browser().send("POST", "/auth/register", fields("email", email, "password", "dev-only-password-two", "display_name", "B"))
		},
		"login": func(email string) *httptest.ResponseRecorder {
			return e.browser().send("POST", "/auth/login", fields("email", email, "password", authWrong))
		},
		"forgot": func(email string) *httptest.ResponseRecorder {
			return e.browser().send("POST", "/auth/password/forgot", fields("email", email))
		},
		"resend": func(email string) *httptest.ResponseRecorder {
			return e.browser().send("POST", "/auth/verify-email/resend", fields("email", email))
		},
	} {
		text := func(email string) string {
			w := ask(email)
			return strconv.Itoa(w.Code) + w.Body.String() + names(toObject(w.Header()))
		}
		unknown := text("dev-only-" + ids.New().String() + "@example.invalid")
		for which, email := range map[string]string{"known": known, "unverified": unverified} {
			if got := text(email); got != unknown {
				t.Errorf("%s, %s:\n%s\nunknown:\n%s", name, which, got, unknown)
			}
		}
	}
	// The right password of an unverified address tells no more than a wrong one. The registration above set it.
	right := e.browser().send("POST", "/auth/login", fields("email", unverified, "password", "dev-only-password-two"))
	wrong := e.browser().send("POST", "/auth/login", fields("email", unverified, "password", authWrong))
	if right.Code != http.StatusUnauthorized || right.Body.String() != wrong.Body.String() {
		t.Errorf("the right password: %s\na wrong one: %s", right.Body, wrong.Body)
	}
}

func toObject(h http.Header) map[string]any {
	object := map[string]any{}
	for name := range h {
		object[name] = nil
	}
	return object
}

func TestAuthRepeatedRequests(t *testing.T) {
	e := newAuthEnv(t)
	b := e.browser()
	b.key = "dev-only-register"
	body := fields("email", "dev-only-"+ids.New().String()+"@example.invalid", "password", authPassword, "display_name", "A")
	first := b.send("POST", "/auth/register", body)
	again := b.send("POST", "/auth/register", body)
	var one, two any
	if json.Unmarshal(first.Body.Bytes(), &one) != nil || json.Unmarshal(again.Body.Bytes(), &two) != nil ||
		first.Code != 202 || again.Code != 202 || names(one) != "message" || names(two) != "message" || one.(map[string]any)["message"] != two.(map[string]any)["message"] {
		t.Errorf("%d %s and %d %s", first.Code, first.Body, again.Code, again.Body)
	}
	b.expect("POST", "/auth/register", strings.Replace(body, `"A"`, `"B"`, 1), 409, "idempotency_key_reused")
	if n := e.count("SELECT count(*) FROM email_tokens"); n != 1 {
		t.Errorf("%d tokens after one registration", n)
	}
	b.expect("POST", "/auth/verify-email", fields("token", e.token(), "password", authPassword), 204, "")
	var email map[string]string
	_ = json.Unmarshal([]byte(body), &email)
	b.key = ""
	b.expect("POST", "/auth/login", fields("email", email["email"], "password", authPassword), 200, "")

	// A refusal gives the key back, and a repetition gets the resource and not the secret.
	b.key = "dev-only-enroll"
	b.expect("POST", "/auth/mfa/totp/enroll", fields("current_password", authWrong), 401, "invalid_credentials")
	enrolled := b.expect("POST", "/auth/mfa/totp/enroll", fields("current_password", authPassword), 200, "")
	replay := b.expect("POST", "/auth/mfa/totp/enroll", fields("current_password", authPassword), 409, "idempotency_replay")
	var factor string
	if err := e.owner.QueryRow(t.Context(), "SELECT id::text FROM user_mfa_factors").Scan(&factor); err != nil {
		t.Fatal(err)
	}
	if replay["resource_type"] != "totp_factor" || replay["resource_id"] != factor {
		t.Errorf("replay: %v", replay)
	}
	secret, _ := base32.StdEncoding.DecodeString(enrolled["secret"].(string))
	b.key = ""
	b.expect("POST", "/auth/mfa/totp/verify", fields("code", crypto.TOTPCode(secret, time.Now())), 204, "")
	b.key = "dev-only-codes"
	b.expect("POST", "/auth/mfa/recovery-codes", fields("current_password", authPassword), 200, "")
	replay = b.expect("POST", "/auth/mfa/recovery-codes", fields("current_password", authPassword), 409, "idempotency_replay")
	if replay["resource_type"] != "totp_factor" || replay["resource_id"] != factor || e.count("SELECT count(*) FROM user_recovery_codes") != 10 {
		t.Errorf("replay: %v", replay)
	}
	if n := e.count("SELECT count(*) FROM idempotency_keys WHERE response_body IS NOT NULL AND scope NOT LIKE 'anonymous%'"); n != 0 {
		t.Errorf("%d answers with a secret are stored", n)
	}
}

// A flood of registrations stores nothing, not even keys.
func TestAuthThrottledRegistrationsStoreNoRows(t *testing.T) {
	e := newAuthEnv(t)
	email := "dev-only-" + ids.New().String() + "@example.invalid"
	send := func(i int) *httptest.ResponseRecorder {
		b := e.browser()
		b.key = "dev-only-" + strconv.Itoa(i)
		return b.send("POST", "/auth/register", fields("email", email, "password", authPassword, "display_name", "A"))
	}
	refused := 0
	for i := range 8 {
		w := send(i)
		if w.Code == http.StatusTooManyRequests {
			refused++
			if seconds, err := strconv.Atoi(w.Header().Get("Retry-After")); err != nil || seconds < 1 {
				t.Errorf("Retry-After: %q", w.Header().Get("Retry-After"))
			}
		}
	}
	if n := e.count("SELECT count(*) FROM idempotency_keys"); refused == 0 || n != 8-refused {
		t.Errorf("%d refused, %d keys stored", refused, n)
	}
}

// Acceptance criterion: the same attempt is the first that must wait, whether or not the address has
// an account, and the refusals look the same.
func TestAuthIsThrottledForKnownAndUnknownAddresses(t *testing.T) {
	e := newAuthEnv(t)
	known := e.browser().signUp()
	unknown := func() string { return "dev-only-" + ids.New().String() + "@example.invalid" }
	registration := e.browser().signUp() // its sign-up was one of the free attempts
	otherwise := unknown()               // and so is this one, of an account that waits
	e.browser().expect("POST", "/auth/register", fields("email", otherwise, "password", authPassword, "display_name", "A"), 202, "")
	for name, c := range map[string]struct {
		known, unknown string
		free           int // that are left
		ask            func(b *browser, email string) *httptest.ResponseRecorder
	}{
		"login": {known, unknown(), 5, func(b *browser, email string) *httptest.ResponseRecorder {
			return b.send("POST", "/auth/login", fields("email", email, "password", authWrong))
		}},
		"registration": {registration, otherwise, 2, func(b *browser, email string) *httptest.ResponseRecorder {
			return b.send("POST", "/auth/register", fields("email", email, "password", authPassword, "display_name", "A"))
		}},
		"forgot": {known, unknown(), 3, func(b *browser, email string) *httptest.ResponseRecorder {
			return b.send("POST", "/auth/password/forgot", fields("email", email))
		}},
	} {
		transcript := func(email string) (all string, refused int) {
			for i := range c.free + 2 {
				w := c.ask(e.browser(), email) // from another address each time
				all += strconv.Itoa(w.Code) + w.Body.String() + names(toObject(w.Header())) + "\n"
				if w.Code == http.StatusTooManyRequests && refused == 0 {
					refused = i + 1
					if seconds, err := strconv.Atoi(w.Header().Get("Retry-After")); err != nil || seconds < 1 {
						t.Errorf("%s: Retry-After %q", name, w.Header().Get("Retry-After"))
					}
				}
			}
			return all, refused
		}
		one, first := transcript(c.known)
		two, second := transcript(c.unknown)
		if one != two || first != c.free+1 || second != c.free+1 {
			t.Errorf("%s: refused at %d and %d, want %d\nknown:\n%sunknown:\n%s", name, first, second, c.free+1, one, two)
		}
	}
	// A guess of a token has no address, so it counts for the one who asks.
	for path, body := range map[string]string{
		"/auth/password/reset": fields("token", "dev-only-guess", "new_password", authPassword), "/auth/verify-email": fields("token", "dev-only-guess", "password", authPassword),
	} {
		b, refused := e.browser(), 0
		for i := range 22 {
			if w := b.send("POST", path, body); w.Code == http.StatusTooManyRequests && refused == 0 {
				refused = i + 1
			}
		}
		if refused != 21 {
			t.Errorf("%s: refused at %d, want 21", path, refused)
		}
	}
}

func TestAuthResendTakesTheAddressOfTheSession(t *testing.T) {
	e := newAuthEnv(t)
	if _, err := e.owner.Exec(t.Context(), "UPDATE system_settings SET value = 'false' WHERE key = 'email_verification_required'"); err != nil {
		t.Fatal(err)
	}
	b := e.browser()
	email := "dev-only-" + ids.New().String() + "@example.invalid"
	b.expect("POST", "/auth/register", fields("email", email, "password", authPassword, "display_name", "A"), 202, "")
	e.token()
	b.expect("POST", "/auth/verify-email/resend", "", 422, "validation_failed")
	b.expect("POST", "/auth/login", fields("email", email, "password", authPassword), 200, "")
	b.expect("POST", "/auth/verify-email/resend", "", 202, "")
	b.expect("POST", "/auth/verify-email", fields("token", e.token(), "password", authPassword), 204, "")
	b.csrf = "dev-only-wrong"
	b.expect("POST", "/auth/verify-email/resend", "", 403, "csrf_failed")
}
