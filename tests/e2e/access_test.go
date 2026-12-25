//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base32"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	mockupstream "github.com/rtlbd/bdrouter/tests/mock-upstream"
)

const customerPassword = "dev-only-customer-password"

// cacheAge is how long Core may believe what it has read about a key, with a second for the request.
const cacheAge = 31 * time.Second

// visitor uses one of the two APIs as a browser does: it keeps the cookie and the CSRF token.
type visitor struct {
	base, origin string
	cookie, csrf string
}

type answer struct {
	status int
	text   string
	body   object
}

func (a answer) field(name string) string { text, _ := a.body[name].(string); return text }

func (v *visitor) ask(method, path string, body object) (answer, error) {
	data, err := json.Marshal(body)
	if err != nil {
		return answer{}, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	r, err := http.NewRequestWithContext(ctx, method, v.base+path, bytes.NewReader(data))
	if err != nil {
		return answer{}, err
	}
	if body == nil {
		r.Body, r.ContentLength = http.NoBody, 0
	}
	r.Header.Set("Origin", v.origin)
	if v.cookie != "" {
		r.Header.Set("Cookie", v.cookie)
		r.Header.Set("X-CSRF-Token", v.csrf)
	}
	response, err := http.DefaultClient.Do(r)
	if err != nil {
		return answer{}, err
	}
	defer func() { _ = response.Body.Close() }()
	text, err := io.ReadAll(response.Body)
	if err != nil {
		return answer{}, err
	}
	for _, cookie := range response.Cookies() {
		if strings.HasSuffix(cookie.Name, "_session") { // the other one only marks the browser
			v.cookie = cookie.Name + "=" + cookie.Value
		}
	}
	if csrf := response.Header.Get("X-CSRF-Token"); csrf != "" {
		v.csrf = csrf
	}
	a := answer{status: response.StatusCode, text: string(text)}
	if len(text) > 0 {
		err = json.Unmarshal(text, &a.body)
	}
	return a, err
}

// want returns the answer when it has the status and the code.
func (v *visitor) want(method, path string, body object, status int, code string) (answer, error) {
	a, err := v.ask(method, path, body)
	if err == nil && (a.status != status || a.field("code") != code) {
		err = fmt.Errorf("%s %s: got %d %s, want %d %s", method, path, a.status, a.text, status, code)
	}
	return a, err
}

func (v *visitor) must(t *testing.T, method, path string, body object, status int, code string) answer {
	t.Helper()
	a, err := v.want(method, path, body, status, code)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// customer is somebody who signed up. All requests of the other tests are theirs.
type customer struct {
	visitor
	orgID string
}

func (c *customer) keys() string { return "/orgs/" + c.orgID + "/api-keys" }

func (c *customer) newKey(name string) (id, key string, _ error) {
	a, err := c.want("POST", c.keys(), object{"name": name, "current_password": customerPassword}, http.StatusCreated, "")
	return a.field("id"), a.field("key"), err
}

// signUp is what a customer does until the first request: nothing here uses the seeded organization
// or touches the database.
func (s *stack) signUp() error {
	suffix := make([]byte, 6)
	if _, err := rand.Read(suffix); err != nil {
		return err
	}
	c := &customer{visitor: visitor{base: s.management, origin: "http://localhost:5173"}}
	email := "dev-only-" + hex.EncodeToString(suffix) + "@example.invalid"
	credentials := object{"email": email, "password": customerPassword}
	if _, err := c.want("POST", "/auth/register", object{"email": email, "password": customerPassword, "display_name": "E2E"}, http.StatusAccepted, ""); err != nil {
		return err
	}
	token, err := s.emailToken(email)
	if err != nil {
		return err
	}
	if _, err := c.want("POST", "/auth/login", credentials, http.StatusUnauthorized, "invalid_credentials"); err != nil {
		return fmt.Errorf("before the verification: %w", err)
	}
	if _, err := c.want("POST", "/auth/verify-email", object{"token": token, "password": customerPassword}, http.StatusNoContent, ""); err != nil {
		return err
	}
	if _, err := c.want("POST", "/auth/login", credentials, http.StatusOK, ""); err != nil {
		return err
	}
	orgs, err := c.want("GET", "/orgs", nil, http.StatusOK, "")
	if err != nil {
		return err
	}
	list, _ := orgs.body["data"].([]any)
	if len(list) != 1 {
		return fmt.Errorf("a new customer has %d organizations", len(list))
	}
	c.orgID, _ = list[0].(object)["id"].(string)
	if _, s.apiKey, err = c.newKey("first"); err != nil {
		return err
	}
	s.customer = c
	return nil
}

// emailToken reads the link in the mail catcher.
func (s *stack) emailToken(address string) (string, error) {
	var list struct {
		Messages []struct {
			ID string
			To []struct{ Address string }
		}
	}
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		if err := readJSON(s.mail+"/api/v1/messages", &list); err != nil {
			return "", err
		}
		for _, m := range list.Messages {
			if len(m.To) != 1 || m.To[0].Address != address {
				continue
			}
			var message struct{ Text string }
			if err := readJSON(s.mail+"/api/v1/message/"+m.ID, &message); err != nil {
				return "", err
			}
			if link := regexp.MustCompile(`http://localhost:5173/\S+#token=(\S+)`).FindStringSubmatch(message.Text); link != nil {
				return link[1], nil
			}
			return "", errors.New("the email has no link with a token")
		}
	}
	return "", errors.New("no email reached the mail catcher")
}

func readJSON(url string, into any) error {
	response, err := http.Get(url)
	if err != nil {
		return err
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: %s", url, response.Status)
	}
	return json.NewDecoder(response.Body).Decode(into)
}

// credit gives the customer the development credit: before the payments of Phase 5 there is no
// other way to a balance.
func (s *stack) credit() error {
	_, err := s.compose("run", "--rm", "seed", "-dev", "-credit-org", s.customer.orgID)
	return err
}

// totpCode is RFC 6238 with the parameters of docs/SECURITY.md: SHA-1, six digits, 30 seconds.
func totpCode(t *testing.T, secret string) string {
	t.Helper()
	key, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(strings.TrimRight(secret, "="))
	if err != nil {
		t.Fatal(err)
	}
	mac := hmac.New(sha1.New, key)
	_ = binary.Write(mac, binary.BigEndian, time.Now().Unix()/30)
	sum := mac.Sum(nil)
	return fmt.Sprintf("%06d", binary.BigEndian.Uint32(sum[sum[19]&15:])&0x7fffffff%1_000_000)
}

// newStaff makes an account with the operator command, logs in and sets up the second factor.
func newStaff(t *testing.T, name, role string) *visitor {
	t.Helper()
	email := "dev-only-" + name + "@example.invalid"
	password, err := env.compose("--profile", "staff", "run", "--rm", "staff", "create", "-email", email, "-role", role)
	if err != nil {
		t.Fatal(err)
	}
	v := &visitor{base: env.admin, origin: "http://localhost:5174"}
	v.must(t, "GET", "/orgs", nil, http.StatusUnauthorized, "unauthenticated")
	v.must(t, "POST", "/auth/login", object{"email": email, "password": password}, http.StatusOK, "")
	v.must(t, "GET", "/orgs", nil, http.StatusForbidden, "mfa_required") // the password alone opens nothing
	enrolled := v.must(t, "POST", "/auth/mfa/totp/enroll", nil, http.StatusOK, "")
	v.must(t, "GET", "/orgs", nil, http.StatusForbidden, "mfa_required")
	v.must(t, "POST", "/auth/mfa/totp/verify", object{"code": totpCode(t, enrolled.field("secret"))}, http.StatusOK, "")
	return v
}

// chatWith sends the smallest request with a key.
func chatWith(t *testing.T, key string) reply {
	t.Helper()
	r, err := sendWith(key, chat(mockupstream.Directive{}, object{"max_tokens": 16}))
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// refused checks the answer of the very next request, and that it left nothing.
func refused(t *testing.T, what, key string, status int, code string) {
	t.Helper()
	r := chatWith(t, key)
	if r.status != status || r.errorCode() != code {
		t.Errorf("%s: got %d %s, want %d %s", what, r.status, r.body, status, code)
	}
	noTrace(t, r.id())
}

// becomes waits until a request is answered in this way, for as long as the cache may live.
func becomes(t *testing.T, what, key string, status int, code string) time.Duration {
	t.Helper()
	began := time.Now()
	waitFor(t, what, cacheAge, func() bool {
		r := chatWith(t, key)
		return r.status == status && r.errorCode() == code
	})
	return time.Since(began)
}

// Exit criterion 8 of Phase 3: from the sign-up to a billed request, without the seeded key. The
// sign-up itself happened when the stack was started.
func TestSignUp(t *testing.T) {
	c := env.customer
	equal(t, "the account", one[string](t, env.db, `SELECT concat_ws(' ', u.status, u.email_verified_at IS NOT NULL, m.role, o.type, o.status)
		FROM organizations o JOIN organization_members m ON m.org_id = o.id JOIN users u ON u.id = m.user_id WHERE o.id = $1`, c.orgID),
		"active t owner personal active")
	equal(t, "wallet", theWallet(t), wallet{Balance: 500_000_000})
	equal(t, "keys of the customer", one[string](t, env.db, "SELECT string_agg(name || ' ' || status, ', ') FROM api_keys WHERE org_id = $1", c.orgID), "first active")
	equal(t, "keys of anybody else that were used", one[int64](t, env.db, "SELECT count(*) FROM inference_requests WHERE org_id <> $1", c.orgID), 0)

	before := theWallet(t)
	r := post(t, chat(mockupstream.Directive{ID: "signed-up", Usage: usage(1000, 500)}, nil), http.StatusOK)
	settled(t, r, before, 1000, 500)
	equal(t, "the organization of the request", one[string](t, env.db, "SELECT org_id::text FROM inference_requests WHERE id = $1", r.id()), c.orgID)
	reconciled(t)
	nothingOpen(t)
	observe(t, object{"charge_micros": before.Balance - theWallet(t).Balance})
}

// One staff login with the second factor, and a suspension that reaches the Inference API.
func TestStaffSuspendsAnOrganization(t *testing.T) {
	owner := theStaff(t)
	path := "/orgs/" + env.customer.orgID
	defer act(t, "UPDATE organizations SET status = 'active' WHERE id = $1", env.customer.orgID) // for the other tests
	equal(t, "name of the organization", owner.must(t, "GET", path, nil, http.StatusOK, "").field("id"), env.customer.orgID)

	before := theWallet(t)
	equal(t, "status before", chatWith(t, env.apiKey).status, http.StatusOK)
	owner.must(t, "PUT", path+"/status", object{"status": "suspended", "reason": "e2e"}, http.StatusOK, "")
	stopped := becomes(t, "the suspension", env.apiKey, http.StatusForbidden, "account_suspended")
	refused(t, "a suspended organization", env.apiKey, http.StatusForbidden, "account_suspended")
	if reserved := theWallet(t).Reserved; reserved != 0 {
		t.Errorf("reserved %d", reserved)
	}
	owner.must(t, "PUT", path+"/status", object{"status": "active", "reason": "e2e"}, http.StatusOK, "")
	resumed := becomes(t, "the end of the suspension", env.apiKey, http.StatusOK, "")

	spent := one[int64](t, env.db, "SELECT coalesce(sum(charge_micros), 0)::bigint FROM usage_records u JOIN inference_requests r ON r.id = u.request_id WHERE r.org_id = $1", env.customer.orgID)
	equal(t, "wallet", theWallet(t), wallet{Balance: 500_000_000 - spent})
	if theWallet(t).Balance >= before.Balance {
		t.Error("the requests before and after were free")
	}
	equal(t, "audit rows", one[string](t, env.db, `SELECT string_agg(action || ' ' || actor_type, ', ' ORDER BY seq) FROM audit_logs
		WHERE target_type = 'organization' AND org_id = $1 AND actor_type = 'staff' AND action LIKE '%status%'`, env.customer.orgID),
		"organization.status_changed staff, organization.status_changed staff")
	reconciled(t)
	observe(t, object{"stopped_after_seconds": stopped.Seconds(), "resumed_after_seconds": resumed.Seconds()})
}

// theStaff returns the first staff user, the owner, and makes one for the first test that asks. The tests of
// this file are over before catalog_test.go makes a second one.
func theStaff(t *testing.T) *visitor {
	t.Helper()
	if env.staff == nil {
		env.staff = newStaff(t, "owner", "owner")
	}
	return env.staff
}

// setLimits changes the limits of the customer. There is one active staff user, who may approve
// their own request, and the audit log says so.
func setLimits(t *testing.T, limits object) {
	t.Helper()
	staff := theStaff(t)
	limits["reason"] = "e2e"
	approval := staff.must(t, "PUT", "/orgs/"+env.customer.orgID+"/limits", limits, http.StatusAccepted, "")
	decided := staff.must(t, "POST", "/approvals/"+approval.field("id")+"/approve", object{}, http.StatusOK, "")
	if alone, _ := decided.body["single_operator"].(bool); !alone || decided.field("status") != "approved" {
		t.Errorf("decided %s", decided.text)
	}
}

func noLimits() object {
	return object{"rpm_limit": nil, "tpm_limit": nil, "max_concurrent_requests": nil}
}

// together sends the same slow request several times at once and counts the answers by their code.
func together(t *testing.T, key string, times int, body object) map[string]int {
	t.Helper()
	var all sync.WaitGroup
	replies, errs := make([]reply, times), make([]error, times)
	for i := range times {
		all.Go(func() { replies[i], errs[i] = sendWith(key, body) })
	}
	all.Wait()
	counts := map[string]int{}
	for i, r := range replies {
		if errs[i] != nil {
			t.Fatal(errs[i])
		}
		counts[strings.TrimSpace(fmt.Sprint(r.status, " ", r.errorCode()))]++
		if r.status != http.StatusOK {
			noTrace(t, r.id())
		}
	}
	return counts
}

func slow(id string) object {
	delay := 3000
	return chat(mockupstream.Directive{ID: id, FirstByteDelayMS: &delay}, object{"max_tokens": 16})
}

func TestLimitsOfAnOrganization(t *testing.T) {
	setLimits(t, object{"rpm_limit": 5000, "tpm_limit": nil, "max_concurrent_requests": 4})
	_, key, err := env.customer.newKey("limits") // a new key, so that the cache knows no older limits
	if err != nil {
		t.Fatal(err)
	}
	equal(t, "requests of a minute", chatWith(t, key).header.Get("X-Ratelimit-Limit-Requests"), "5000")
	counts := together(t, key, 10, slow("limits"))
	equal(t, "answers", fmt.Sprint(counts), fmt.Sprint(map[string]int{"200": 4, "429 concurrency_limit_exceeded": 6}))
	equal(t, "after them", chatWith(t, key).status, http.StatusOK) // the slots came back
	setLimits(t, noLimits())
	reconciled(t)
	observe(t, counts)
}

// Exit criterion 4 of Phase 3: Valkey is a hint. Without it everything that PostgreSQL refuses is
// refused, at once, the limits are lower and not higher, and the books balance.
func TestWithoutValkey(t *testing.T) {
	c := env.customer
	valkey := env.container("valkey")
	t.Cleanup(func() { heal(t) })
	setLimits(t, object{"rpm_limit": nil, "tpm_limit": nil, "max_concurrent_requests": 4})
	defer setLimits(t, noLimits())
	newKey := func(name string) (id, key string) {
		t.Helper()
		id, key, err := c.newKey(name)
		if err != nil {
			t.Fatal(err)
		}
		equal(t, name, chatWith(t, key).status, http.StatusOK)
		equal(t, name+" from the cache", chatWith(t, key).status, http.StatusOK)
		return id, key
	}
	revoke := func(id string) {
		t.Helper()
		c.must(t, "DELETE", c.keys()+"/"+id, nil, http.StatusNoContent, "")
	}
	stoppedID, revokedKey := newKey("revoked while Valkey is stopped")
	silentID, silentKey := newKey("revoked while Valkey is silent")
	_, key := newKey("that stays")

	// The status of the organization and of the wallet change without a word to any cache.
	change := func(t *testing.T, table, status string) {
		t.Helper()
		act(t, "UPDATE "+table+" SET status = $1 WHERE "+map[string]string{"organizations": "id", "wallets": "org_id"}[table]+" = $2", status, c.orgID)
	}
	seen := object{}

	docker(t, "stop", valkey)
	revoke(stoppedID)
	refused(t, "a revoked key", revokedKey, http.StatusUnauthorized, "invalid_api_key")
	change(t, "organizations", "suspended")
	refused(t, "a suspended organization", key, http.StatusForbidden, "account_suspended")
	change(t, "organizations", "active")
	change(t, "wallets", "frozen")
	refused(t, "a frozen wallet", key, http.StatusForbidden, "wallet_inactive")
	change(t, "wallets", "active")
	refused(t, "a key that never existed", "bdr_dev_made_up", http.StatusUnauthorized, "invalid_api_key")
	equal(t, "a good key", chatWith(t, key).status, http.StatusOK)

	// Each process counts by itself, and up to half of the limit only.
	limited := together(t, key, 10, slow("without-valkey-limits"))
	if admitted := limited["200"]; admitted < 1 || admitted > 2 || limited["429 concurrency_limit_exceeded"] != 10-admitted {
		t.Errorf("a limit of 4 without Valkey: %v", limited)
	}
	seen["limited"] = limited

	// More requests at once than the wallet covers: PostgreSQL alone decides about the money.
	setLimits(t, noLimits())
	delay := 6000
	expensive := chat(mockupstream.Directive{ID: "without-valkey-money", FirstByteDelayMS: &delay}, object{"max_tokens": 16384})
	before := theWallet(t)
	crowd := together(t, key, 40, expensive)
	if crowd["200"] < 2 || crowd["402 insufficient_balance"] < 2 || crowd["200"]+crowd["402 insufficient_balance"] != 40 {
		t.Errorf("40 requests at once: %v", crowd)
	}
	equal(t, "wallet", theWallet(t), wallet{Balance: before.Balance - int64(crowd["200"])*expectedCharge(20, 10)})
	seen["crowd"] = crowd

	// Nobody is locked out of the console.
	again := &customer{visitor: visitor{base: c.base, origin: c.origin}}
	again.must(t, "POST", "/auth/login", object{"email": "dev-only-nobody@example.invalid", "password": "dev-only-wrong"}, http.StatusUnauthorized, "invalid_credentials")
	c.must(t, "GET", "/me", nil, http.StatusOK, "")
	reconciled(t)

	// Valkey comes back with what it had stored, and with that the entry of the revoked key.
	start(t, "valkey")
	becomes(t, "the end of the revoked key", revokedKey, http.StatusUnauthorized, "invalid_api_key")
	equal(t, "a good key afterwards", chatWith(t, key).status, http.StatusOK)

	// A Valkey that takes connections and never answers.
	docker(t, "pause", valkey)
	paused := true
	defer func() {
		if paused {
			docker(t, "unpause", valkey)
		}
	}()
	revoke(silentID)
	refused(t, "a revoked key, with a silent Valkey", silentKey, http.StatusUnauthorized, "invalid_api_key")
	equal(t, "a good key, with a silent Valkey", chatWith(t, key).status, http.StatusOK)
	docker(t, "unpause", valkey)
	paused = false
	seen["revoked_key_seconds"] = becomes(t, "the end of the key", silentKey, http.StatusUnauthorized, "invalid_api_key").Seconds()
	for range 10 {
		refused(t, "the key afterwards", silentKey, http.StatusUnauthorized, "invalid_api_key")
	}

	reconciled(t)
	nothingOpen(t)
	observe(t, seen)
}
