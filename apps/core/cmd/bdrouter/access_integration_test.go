//go:build integration

package main

import (
	"bufio"
	"bytes"
	"encoding/base32"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/rtlbd/bdrouter/apps/core/api/openapi"
	"github.com/rtlbd/bdrouter/apps/core/internal/devseed"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/crypto"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/valkey/valkeytest"
	"github.com/rtlbd/bdrouter/apps/core/migrations/migrationstest"
)

// These tests run "bdrouter edge", "api" and "admin" apart from each other, as from staging on, on
// one database and one Valkey. Customers and staff come in through the front door.

const accessPassword = "dev-only-password-one"

type platform struct {
	*testing.T
	env      map[string]string // of all processes, without the address of the internal listener
	owner    *pgx.Conn
	letters  chan string
	started  []func() (int, string)
	internal map[string]string // the internal listener of each process
}

func newPlatform(t *testing.T) *platform {
	t.Helper()
	recorded := recordedAnswers(t)["chat"]
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { recorded.write(w) }))
	t.Cleanup(gateway.Close)
	roles := migrationstest.New(t)
	p := &platform{T: t, env: serveEnv(t, roles.App.Reveal(), roles.Worker.Reveal(), roles.Staff.Reveal()), owner: migrationstest.Connect(t, roles.Owner),
		letters: make(chan string, 20), internal: map[string]string{}}
	p.env["GATEWAY_BASE_URL"], p.env["VALKEY_URL"], p.env["MAIL_SMTP_ADDR"] = gateway.URL, valkeytest.URL(t).Reveal(), p.mailbox()
	for _, name := range []string{"CUSTOMER_SESSION_KEY", "STAFF_SESSION_KEY"} { // new, so that tests share no counter
		p.env[name] += ids.New().String()
	}
	p.start("edge", nil)
	p.start("api", nil)
	return p
}

// start runs another process with the settings of the platform and the given changes.
func (p *platform) start(process string, changes map[string]string) (env map[string]string) {
	p.Helper()
	env = envOf(process, p.env)
	env["INTERNAL_LISTEN_ADDR"] = freeAddress(p.T)
	maps.Copy(env, changes)
	p.internal[process] = env["INTERNAL_LISTEN_ADDR"]
	p.started = append(p.started, start(p.T, env, process))
	return env
}

func freeAddress(t *testing.T) string {
	t.Helper()
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = free.Close() }()
	return free.Addr().String()
}

// mailbox takes emails as the mail catcher does and puts their texts into letters.
func (p *platform) mailbox() (address string) {
	p.Helper()
	server, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		p.Fatal(err)
	}
	p.Cleanup(func() { _ = server.Close() })
	go func() {
		for {
			conn, err := server.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = conn.Close() }()
				say := func(line string) { _, _ = io.WriteString(conn, line+"\r\n") }
				say("220 test")
				var letter strings.Builder
				inside := false
				for lines := bufio.NewScanner(conn); lines.Scan(); {
					line := lines.Text()
					switch {
					case inside && line == ".":
						inside = false
						say("250 kept")
						// Quoted-printable breaks long lines and writes = as =3D.
						p.letters <- strings.NewReplacer("=\n", "", "=3D", "=").Replace(letter.String())
						letter.Reset()
					case inside:
						letter.WriteString(line + "\n")
					case line == "DATA":
						inside = true
						say("354 go on")
					case line == "QUIT":
						say("221 bye")
						return
					default:
						say("250 ok")
					}
				}
			}()
		}
	}()
	return server.Addr().String()
}

// token returns the token of the next email that has one.
func (p *platform) token() string {
	p.Helper()
	for timeout := time.After(10 * time.Second); ; {
		select {
		case letter := <-p.letters:
			if m := regexp.MustCompile(`#token=(\S+)`).FindStringSubmatch(letter); m != nil {
				return m[1]
			}
		case <-timeout:
			p.Fatal("no email with a token came")
		}
	}
}

// visitor keeps what a browser keeps: the cookie and the CSRF token.
type visitor struct {
	*platform
	base, origin, cookie, csrf string
}

func (p *platform) customer() *visitor {
	return &visitor{platform: p, base: "http://" + p.env["MANAGEMENT_LISTEN_ADDR"] + "/api/v1", origin: p.env["CONSOLE_BASE_URL"]}
}

func (p *platform) staff() *visitor {
	return &visitor{platform: p, base: "http://" + p.env["ADMIN_LISTEN_ADDR"] + "/admin/v1", origin: p.env["ADMIN_BASE_URL"]}
}

type answered struct {
	status int
	text   string
	fields map[string]any
}

func (a answered) field(name string) string { text, _ := a.fields[name].(string); return text }

func (v *visitor) ask(method, path, key, body string) answered {
	v.Helper()
	r, err := http.NewRequestWithContext(v.Context(), method, v.base+path, strings.NewReader(body))
	if err != nil {
		v.Fatal(err)
	}
	r.Header.Set("Origin", v.origin)
	if v.cookie != "" {
		r.Header.Set("Cookie", v.cookie)
		r.Header.Set("X-CSRF-Token", v.csrf)
	}
	if key != "" {
		r.Header.Set("Idempotency-Key", key)
	}
	response, err := http.DefaultClient.Do(r)
	if err != nil {
		v.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	text, err := io.ReadAll(response.Body)
	if err != nil {
		v.Fatal(err)
	}
	for _, cookie := range response.Cookies() {
		if strings.HasSuffix(cookie.Name, "_session") { // the other one only marks the browser
			v.cookie = cookie.Name + "=" + cookie.Value
		}
	}
	if csrf := response.Header.Get("X-CSRF-Token"); csrf != "" {
		v.csrf = csrf
	}
	a := answered{status: response.StatusCode, text: string(text)}
	if len(text) > 0 && json.Unmarshal(text, &a.fields) != nil {
		v.Fatalf("%s %s: %d %s", method, path, a.status, text)
	}
	return a
}

func (v *visitor) want(method, path, body string, status int) answered {
	v.Helper()
	a := v.ask(method, path, "", body)
	if a.status != status {
		v.Fatalf("%s %s: %d %s, want %d", method, path, a.status, a.text, status)
	}
	return a
}

func text(pairs ...string) string {
	object := map[string]string{}
	for i := 0; i < len(pairs); i += 2 {
		object[pairs[i]] = pairs[i+1]
	}
	raw, _ := json.Marshal(object)
	return string(raw)
}

// signUp makes an account and signs in. It returns the address and the organization.
func (v *visitor) signUp(verify bool) (email string, orgID uuid.UUID) {
	v.Helper()
	email = "dev-only-" + ids.New().String() + "@example.invalid"
	v.want("POST", "/auth/register", text("email", email, "password", accessPassword, "display_name", "A"), 202)
	if token := v.token(); verify {
		v.want("POST", "/auth/verify-email", text("token", token, "password", accessPassword), 204)
	}
	v.want("POST", "/auth/login", text("email", email, "password", accessPassword), 200)
	return email, uuid.MustParse(v.want("GET", "/orgs", "", 200).fields["data"].([]any)[0].(map[string]any)["id"].(string))
}

// credit gives the organization the development credit, as `devseed -credit-org` does.
func (p *platform) credit(orgID uuid.UUID) {
	p.Helper()
	if err := devseed.Credit(p.Context(), p.owner, orgID); err != nil {
		p.Fatal(err)
	}
}

// chat sends a request to the Inference API and returns its status and the code of its error.
func (p *platform) chat(key string) (status int, code string) {
	p.Helper()
	c := core{t: p.T, env: p.env, key: key}
	status, _, body := c.chat()
	var answer struct{ Error struct{ Code string } }
	if err := json.Unmarshal([]byte(body), &answer); err != nil {
		p.Fatal(err)
	}
	return status, answer.Error.Code
}

func (p *platform) used(name, key string, status int, code string) {
	p.Helper()
	if gotStatus, gotCode := p.chat(key); gotStatus != status || gotCode != code {
		p.Errorf("%s: got %d %s, want %d %s", name, gotStatus, gotCode, status, code)
	}
}

// hits counts the lookups that the authentication cache has answered.
func (p *platform) hits() (n int) {
	p.Helper()
	_, metrics := get(p.T, p.internal["edge"], "/metrics")
	if m := regexp.MustCompile(`bdrouter_apikeys_cache_total\{result="hit"\} (\d+)`).FindStringSubmatch(metrics); m != nil {
		_, _ = fmt.Sscan(m[1], &n)
	}
	return n
}

// cached sends two requests, so that the second one was answered by the cache.
func (p *platform) cached(name, key string) {
	p.Helper()
	before := p.hits()
	p.used(name, key, 200, "")
	p.used(name, key, 200, "")
	if p.hits() == before {
		p.Errorf("%s: the cache was not used, so the test shows nothing", name)
	}
}

// Exit criterion 3 of Phase 3, first part. Where the cache is invalidated, a key stops at once.
func TestARevokedKeyStopsAtOnce(t *testing.T) {
	p := newPlatform(t)
	c := p.customer()
	_, orgID := c.signUp(true)
	p.credit(orgID)
	keys := "/orgs/" + orgID.String() + "/api-keys"
	create := func(v *visitor, keys string) answered {
		return v.want("POST", keys, text("name", "n", "current_password", accessPassword), 201)
	}

	revoked := create(c, keys)
	p.cached("the new key", revoked.field("key"))
	c.want("DELETE", keys+"/"+revoked.field("id"), "", 204)
	p.used("the revoked key", revoked.field("key"), 401, "invalid_api_key")

	rotated := create(c, keys)
	p.cached("the key before its rotation", rotated.field("key"))
	successor := c.want("POST", keys+"/"+rotated.field("id")+"/rotate", text("current_password", accessPassword), 201)
	p.used("the rotated key", rotated.field("key"), 401, "invalid_api_key")
	p.used("its successor", successor.field("key"), 200, "")

	narrowed := create(c, keys)
	p.cached("the key before the change", narrowed.field("key"))
	c.want("PATCH", keys+"/"+narrowed.field("id"), `{"allowed_ips": ["192.0.2.0/24"]}`, 200)
	p.used("the key for other addresses", narrowed.field("key"), 403, "permission_denied")

	// Whoever resets the password of an address that nobody had verified takes the account over,
	// and the keys of the one before end with it.
	if _, err := p.owner.Exec(t.Context(), "UPDATE system_settings SET value = 'false' WHERE key = 'email_verification_required'"); err != nil {
		t.Fatal(err)
	}
	squatter := p.customer()
	email, squatted := squatter.signUp(false)
	p.credit(squatted)
	key := create(squatter, "/orgs/"+squatted.String()+"/api-keys")
	p.cached("the key of the squatter", key.field("key"))
	c.want("POST", "/auth/password/forgot", text("email", email), 202)
	p.customer().want("POST", "/auth/password/reset", text("token", p.token(), "new_password", "dev-only-password-two"), 204)
	p.used("the key of the squatter after the reset", key.field("key"), 401, "invalid_api_key")
	if a := squatter.ask("GET", "/me", "", ""); a.status != 401 {
		t.Errorf("the session of the squatter: %d", a.status)
	}
}

// The worst case: nobody tells the cache. The entry ends by its own age, 30 seconds, and with it
// the key. A request that begins after that must be refused, however slow the machine is.
func TestARevokedKeyStopsWithinTheLifetimeOfTheCache(t *testing.T) {
	t.Parallel()
	p := newPlatform(t)
	c := p.customer()
	_, orgID := c.signUp(true)
	p.credit(orgID)
	keys := "/orgs/" + orgID.String() + "/api-keys"
	key := c.want("POST", keys, text("name", "n", "current_password", accessPassword), 201)

	// Another process of the Management API, which cannot reach Valkey.
	alone := p.start("api", map[string]string{"VALKEY_URL": "valkey://127.0.0.1:1", "MANAGEMENT_LISTEN_ADDR": freeAddress(t)})
	c.base = "http://" + alone["MANAGEMENT_LISTEN_ADDR"] + "/api/v1"

	p.cached("the new key", key.field("key"))
	cached := time.Now()
	c.want("DELETE", keys+"/"+key.field("id"), "", 204)
	if _, metrics := get(t, alone["INTERNAL_LISTEN_ADDR"], "/metrics"); !strings.Contains(metrics, `bdrouter_apikeys_invalidation_alerts_total{event="not_invalidated"} 1`) {
		t.Error("the lost invalidation raised no alert")
	}
	p.used("the revoked key, while its entry lives", key.field("key"), 200, "")
	for {
		age := time.Since(cached)
		status, code := p.chat(key.field("key"))
		if status == 401 && code == "invalid_api_key" {
			t.Logf("the key stopped after %s", age.Round(100*time.Millisecond))
			break
		}
		if status != 200 || age > 30*time.Second {
			t.Fatalf("after %s: %d %s", age, status, code)
		}
		time.Sleep(200 * time.Millisecond)
	}
	p.used("the revoked key afterwards", key.field("key"), 401, "invalid_api_key")
}

// Exit criterion 3, second part: a repetition of a request whose answer had a secret never gets it
// again, and no answer is stored. The operations of both surfaces come from the contracts, and a new
// one fails here until it has a request below.
func TestARepetitionNeverShowsASecret(t *testing.T) {
	p := newPlatform(t)
	p.start("admin", nil)
	c, s := p.customer(), p.staff()
	_, orgID := c.signUp(true)
	keys := "/orgs/" + orgID.String() + "/api-keys"
	again := text("current_password", accessPassword)

	code, password, stderr := command(t.Context(), map[string]string{"BDROUTER_ENVIRONMENT": "development", "STAFF_DATABASE_URL": p.env["STAFF_DATABASE_URL"]},
		"staff", "create", "-email", "dev-only-owner@example.invalid", "-role", "owner")
	if password = strings.TrimSpace(password); code != exitOK {
		t.Fatal(stderr)
	}
	s.want("POST", "/auth/login", text("email", "dev-only-owner@example.invalid", "password", password), 200)
	confirm := func(v *visitor) func(answered) {
		return func(enrolled answered) {
			secret, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(strings.TrimRight(enrolled.field("secret"), "="))
			if err != nil {
				t.Fatal(err)
			}
			if a := v.ask("POST", "/auth/mfa/totp/verify", "", text("code", crypto.TOTPCode(secret, time.Now()))); a.status >= 300 {
				t.Fatalf("confirm the factor: %d %s", a.status, a.text)
			}
		}
	}

	keyID := ""
	steps := []struct {
		operation string // surface and operationId
		by        *visitor
		path      func() string
		body      string
		secrets   []string // the fields of the answer
		resource  string
		then      func(answered)
	}{
		{"management createApiKey", c, func() string { return keys }, text("name", "n", "current_password", accessPassword), []string{"key"}, "api_key",
			func(a answered) { keyID = a.field("id") }},
		{"management rotateApiKey", c, func() string { return keys + "/" + keyID + "/rotate" }, again, []string{"key"}, "api_key", nil},
		{"management enrollTotp", c, func() string { return "/auth/mfa/totp/enroll" }, again, []string{"secret", "otpauth_uri"}, "totp_factor", confirm(c)},
		{"management createRecoveryCodes", c, func() string { return "/auth/mfa/recovery-codes" }, again, []string{"recovery_codes"}, "totp_factor", nil},
		{"admin enrollTotp", s, func() string { return "/auth/mfa/totp/enroll" }, "", []string{"secret", "otpauth_uri"}, "staff_user", confirm(s)},
		{"admin createRecoveryCodes", s, func() string { return "/auth/mfa/recovery-codes" }, text("current_password", password), []string{"recovery_codes"}, "staff_user", nil},
		{"admin createStaff", s, func() string { return "/staff" }, text("email", "dev-only-second@example.invalid", "role", "support"), []string{"initial_password"}, "staff_user", nil},
	}
	var documented, tested []string
	for _, surface := range []string{"management", "admin"} {
		operations, err := openapi.Operations(surface)
		if err != nil {
			t.Fatal(err)
		}
		for _, o := range operations {
			if o.SecretBearing {
				documented = append(documented, surface+" "+o.ID)
			}
		}
	}

	shown := []string{accessPassword, password}
	for _, step := range steps {
		tested = append(tested, step.operation)
		key, path := "dev-only-"+ids.New().String(), step.path()
		first := step.by.ask("POST", path, key, step.body)
		var secrets []string
		for _, name := range step.secrets {
			switch value := first.fields[name].(type) {
			case string:
				secrets = append(secrets, value)
			case []any:
				for _, v := range value {
					secrets = append(secrets, v.(string))
				}
			}
		}
		if first.status >= 300 || len(secrets) < len(step.secrets) || slices.ContainsFunc(secrets, func(s string) bool { return len(s) < 8 }) {
			t.Fatalf("%s: %d with %d secrets", step.operation, first.status, len(secrets))
		}
		shown = append(shown, secrets...)

		for range 2 {
			second := step.by.ask("POST", path, key, step.body)
			_, err := uuid.Parse(second.field("resource_id"))
			if second.status != 409 || second.field("code") != "idempotency_replay" || second.field("resource_type") != step.resource || err != nil {
				t.Errorf("%s again: %d %s", step.operation, second.status, second.text)
			}
			for _, secret := range secrets {
				if strings.Contains(second.text, secret) {
					t.Errorf("%s shows a secret again", step.operation)
				}
			}
		}
		if step.body != "" {
			other := strings.Replace(step.body, "{", "{ ", 1)
			if a := step.by.ask("POST", path, key, other); a.status != 409 || a.field("code") != "idempotency_key_reused" {
				t.Errorf("%s with another body: %d %s", step.operation, a.status, a.text)
			}
		}
		var stored string
		if err := p.owner.QueryRow(t.Context(), `SELECT concat_ws(' ', state, resource_type, resource_id IS NOT NULL, response_body IS NULL)
			FROM idempotency_keys WHERE key = $1`, key).Scan(&stored); err != nil || stored != "completed "+step.resource+" t t" {
			t.Errorf("%s left %q, %v", step.operation, stored, err)
		}
		if step.then != nil {
			step.then(first)
		}
	}
	slices.Sort(documented)
	slices.Sort(tested)
	if !slices.Equal(documented, tested) {
		t.Errorf("the contracts have the secret-bearing operations %q, tested are %q", documented, tested)
	}

	// None of it is anywhere in the database or in the logs.
	everything := p.wholeDatabase()
	for _, stop := range p.started {
		_, log := stop()
		everything += log
	}
	for _, secret := range shown {
		plain := strings.ReplaceAll(secret, "-", "") // as a recovery code is typed
		if strings.Contains(everything, secret) || strings.Contains(everything, plain) || strings.Contains(everything, hex.EncodeToString([]byte(secret))) {
			t.Errorf("a secret of %d characters was stored or logged", len(secret))
		}
	}
	if !strings.Contains(everything, keyID) || !strings.Contains(everything, `"surface":"admin"`) {
		t.Error("the search did not see the data or the logs")
	}
}

// wholeDatabase returns every row of every table as text.
func (p *platform) wholeDatabase() string {
	p.Helper()
	rows, _ := p.owner.Query(p.Context(), "SELECT format('%I', tablename) FROM pg_tables WHERE schemaname = 'public'")
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(tables) < 20 {
		p.Fatalf("%d tables, %v", len(tables), err)
	}
	var all bytes.Buffer
	for _, table := range tables {
		var text string
		if err := p.owner.QueryRow(p.Context(), "SELECT coalesce(string_agg(t::text, E'\\n'), '') FROM "+table+" t").Scan(&text); err != nil {
			p.Fatal(err)
		}
		all.WriteString(text + "\n")
	}
	return all.String()
}
