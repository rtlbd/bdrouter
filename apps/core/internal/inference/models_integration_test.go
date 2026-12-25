//go:build integration

package inference

import (
	"context"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rtlbd/bdrouter/apps/core/internal/aigateway"
	"github.com/rtlbd/bdrouter/apps/core/internal/apikeys"
	"github.com/rtlbd/bdrouter/apps/core/internal/catalog"
	"github.com/rtlbd/bdrouter/apps/core/internal/catalog/catalogtest"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/valkey/valkeytest"
)

// get reads a path with a key; an empty key sends none.
func (e *environment) get(key, path string) reply {
	e.t.Helper()
	r, err := http.NewRequestWithContext(e.t.Context(), http.MethodGet, e.server.URL+path, nil)
	if err != nil {
		e.t.Fatal(err)
	}
	if key != "" {
		r.Header.Set("Authorization", "Bearer "+key)
	}
	response, err := e.server.Client().Do(r)
	if err != nil {
		e.t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		e.t.Fatal(err)
	}
	return reply{response.StatusCode, response.Header, string(body), response.Header.Get("X-Request-Id")}
}

// keyFor makes another key of the organization. The list is an array of PostgreSQL, or nil for all models.
func (e *environment) keyFor(allowedModels any) string {
	e.t.Helper()
	key := apikeys.Generate()
	e.exec(`INSERT INTO api_keys (id, org_id, created_by, name, key_prefix, secret_hash, pepper_version, last4, scopes, allowed_models)
	        SELECT $1, org_id, created_by, 'n', $2, $3, 1, $4, '{inference,models.read}', $5::text::text[] FROM api_keys LIMIT 1`,
		ids.New(), key.Prefix(), key.Hash(config.NewSecret(strings.Repeat("dev-only-pepper-", 4))), key.Last4(), allowedModels)
	return key.Reveal()
}

func TestTheModelsNeedTheirScope(t *testing.T) {
	for name, test := range map[string]struct {
		setup string
		noKey bool
		want  int
		code  string
	}{
		"no key":                  {noKey: true, want: 401, code: "invalid_api_key"},
		"the scope":               {want: 200},
		"only to chat":            {setup: "UPDATE api_keys SET scopes = '{inference}'", want: 403, code: "permission_denied"},
		"only to list":            {setup: "UPDATE api_keys SET scopes = '{models.read}'", want: 200},
		"another address":         {setup: "UPDATE api_keys SET allowed_ips = '{192.0.2.0/24}'", want: 403, code: "permission_denied"},
		"a suspended customer":    {setup: "UPDATE organizations SET status = 'suspended'", want: 403, code: "account_suspended"},
		"a revoked key":           {setup: "UPDATE api_keys SET status = 'revoked', revoked_at = now()", want: 401, code: "invalid_api_key"},
		"a frozen wallet":         {setup: "UPDATE wallets SET status = 'frozen'", want: 200},
		"everything held":         {setup: "UPDATE wallets SET reserved_micros = balance_micros", want: 200},
		"in drain mode":           {setup: "UPDATE system_settings SET value = 'true' WHERE key = 'inference_drain'", want: 200},
		"without a price or rate": {setup: "ALTER TABLE fx_rates DISABLE TRIGGER USER; ALTER TABLE model_price_versions DISABLE TRIGGER USER; DELETE FROM fx_rates; DELETE FROM model_price_versions", want: 200},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnvironment(t)
			if test.setup != "" {
				e.exec(test.setup) // before the key is used, because the edge remembers it
			}
			key := e.key
			if test.noKey {
				key = ""
			}
			for _, path := range []string{"/v1/models", "/v1/models/mock-chat-1"} {
				r := e.get(key, path)
				if r.header.Get("Cache-Control") != "no-store" {
					t.Errorf("%s: %v", path, r.header)
				}
				if test.want != 200 {
					r.expect(t, test.want, test.code)
				} else if r.status != 200 || !strings.Contains(r.body, `"id":"mock-chat-1"`) {
					t.Errorf("%s: %d %s", path, r.status, r.body)
				}
			}
			e.untouched()
		})
	}
}

// Exit criterion 8 of Phase 4: a key sees what it can use, and nothing else. One model stands for each way
// of not being offered.
func TestTheListIsWhatChatServes(t *testing.T) {
	e := newEnvironment(t)
	e.onChat(func(_ context.Context, r aigateway.ChatRequest) (aigateway.ChatResponse, error) {
		a := answer(10, 5)
		a.Served = aigateway.ServedRoute{Provider: r.Route.Provider, Model: r.Route.Model}
		return a, nil
	})
	const ofRoute = "(SELECT provider_model_id FROM model_routes WHERE model_id = $1)"
	hidden := map[string]string{
		"draft":                   "UPDATE models SET status = 'draft' WHERE id = $1",
		"deprecated":              "UPDATE models SET status = 'deprecated' WHERE id = $1",
		"disabled":                "UPDATE models SET status = 'disabled' WHERE id = $1",
		"private":                 "UPDATE models SET visibility = 'private' WHERE id = $1",
		"route-disabled":          "UPDATE model_routes SET status = 'disabled' WHERE model_id = $1",
		"provider-model-disabled": "UPDATE provider_models SET status = 'disabled' WHERE id = " + ofRoute,
		"cap-withdrawn":           "SELECT withdraw_output_cap(" + ofRoute + ", 'output_above_cap')",
		"usage-withdrawn":         "UPDATE provider_models SET usage_reliability = 'unverified' WHERE id = " + ofRoute,
		"does-more":               `UPDATE provider_models SET capabilities = '{"tools": true}' WHERE id = ` + ofRoute,
		"provider-disabled":       "UPDATE providers SET status = 'disabled' WHERE id = (SELECT provider_id FROM provider_models WHERE id = " + ofRoute + ")",
	}
	everything := []string{"mock-chat-1", "vendor/good", "none"}
	good := catalogtest.Servable(t, e.owner, "vendor/good", catalog.Capabilities{})
	catalogtest.Priced(t, e.owner, good, "1", "2")
	for slug, change := range hidden {
		m := catalogtest.Servable(t, e.owner, slug, catalog.Capabilities{})
		catalogtest.Priced(t, e.owner, m, "1", "2")
		e.exec(change, m.ID)
		everything = append(everything, slug)
	}

	item := func(slug, provider string) string {
		return `{"id":"` + slug + `","object":"model","created":` +
			e.text("SELECT floor(extract(epoch FROM created_at))::text FROM models WHERE slug = $1", slug) + `,"owned_by":"` + provider + `"}`
	}
	items := map[string]string{"mock-chat-1": item("mock-chat-1", "mock-upstream"), "vendor/good": item("vendor/good", good.Provider())}
	for name, test := range map[string]struct {
		allowed any
		want    []string
	}{
		"all models":      {nil, []string{"mock-chat-1", "vendor/good"}},
		"none":            {"{}", nil},
		"one":             {"{vendor/good}", []string{"vendor/good"}},
		"unknown":         {"{no-such-model}", nil},
		"not offered now": {"{draft,private,provider-disabled,deprecated}", nil},
	} {
		key, shown := e.keyFor(test.allowed), []string{}
		for _, slug := range test.want {
			shown = append(shown, items[slug])
		}
		if r, want := e.get(key, "/v1/models"), `{"object":"list","data":[`+strings.Join(shown, ",")+"]}\n"; r.status != 200 || r.body != want {
			t.Errorf("%s: %d %s\nwant %s", name, r.status, r.body, want)
		}
		for _, slug := range everything {
			listed := slices.Contains(test.want, slug)
			one := e.get(key, "/v1/models/"+slug)
			if listed && (one.status != 200 || one.body != items[slug]+"\n") {
				t.Errorf("%s: %s: %d %s", name, slug, one.status, one.body)
			}
			if !listed {
				one.expect(t, 404, "model_not_found")
			}
			chat := e.postAs("Bearer "+key, `{"model":"`+slug+`","messages":[{"role":"user","content":"x"}]}`)
			// A deprecated model still serves whoever knows it.
			if served := listed || slug == "deprecated" && test.allowed != "{}" && (test.allowed == nil || strings.Contains(test.allowed.(string), slug)); (chat.status == 200) != served {
				t.Errorf("%s: %s: listed %t, chat %d %s", name, slug, listed, chat.status, chat.body)
			}
		}
	}

	// A slash of a slug can be written in two ways. Nothing else names the model.
	if r := e.get(e.key, "/v1/models/vendor%2Fgood"); r.body != items["vendor/good"]+"\n" {
		t.Errorf("got %d %s", r.status, r.body)
	}
	unknown := e.get(e.key, "/v1/models/none")
	for _, path := range []string{"/v1/models/", "/v1/models/vendor/good/", "/v1/models/vendor", "/v1/models/Vendor/good", "/v1/models/draft", "/v1/models/a%00"} {
		r := e.get(e.key, path)
		r.expect(t, 404, "model_not_found")
		if got, want := strings.ReplaceAll(r.body, r.id, ""), strings.ReplaceAll(unknown.body, unknown.id, ""); got != want {
			t.Errorf("%s: the answer differs from that for an unknown model: %s", path, got)
		}
	}
}

func TestTheListCountsAsARequestWithoutASlot(t *testing.T) {
	e := newEnvironment(t)
	e.orgLimits(3, 1_000_000, 1)
	started, end := make(chan struct{}), make(chan struct{})
	e.onChat(func(context.Context, aigateway.ChatRequest) (aigateway.ChatResponse, error) {
		close(started)
		<-end
		return answer(10, 5), nil
	})
	done := make(chan reply)
	go func() { done <- e.post(validBody) }()
	<-started
	for _, want := range []string{"3 1", "3 0"} {
		if r := e.get(e.key, "/v1/models"); r.status != 200 || r.limits("Requests") != want || r.header.Get("X-Ratelimit-Limit-Tokens") != "" {
			t.Errorf("beside a chat: %d %v", r.status, r.header)
		}
	}
	if n := e.slots(); n != 1 {
		t.Errorf("%d slots are taken", n)
	}
	r := e.get(e.key, "/v1/models/no-such-model")
	r.expect(t, 429, "rate_limit_exceeded")
	if r.limits("Requests") != "3 0" {
		t.Errorf("got %v", r.header)
	}
	close(end)
	if r := <-done; r.status != 200 {
		t.Errorf("the chat: %d %s", r.status, r.body)
	}
}

func TestTheListWithoutItsStores(t *testing.T) {
	e := newLimitedEnvironment(t, valkeytest.Away(t), unlimited)
	if r := e.get(e.key, "/v1/models"); r.status != 200 || r.limits("Requests") != "500000 499999" {
		t.Errorf("without Valkey: %d %s, %q", r.status, r.body, r.limits("Requests"))
	}
	broken := newEnvironment(t)
	broken.exec("REVOKE SELECT ON gateway_profiles FROM bdrouter_app")
	began := time.Now()
	broken.get(broken.key, "/v1/models").expect(t, 503, "service_unavailable")
	broken.get(broken.key, "/v1/models/mock-chat-1").expect(t, 503, "service_unavailable")
	if took := time.Since(began); took > 5*time.Second {
		t.Errorf("it took %s", took)
	}
	if !strings.Contains(broken.log.String(), "the models are not listed") {
		t.Error("nobody was told")
	}
}

// Whoever guesses keys is stopped here as for chat.
func TestTheListRefusesAnAddressThatGuesses(t *testing.T) {
	limits := unlimited
	limits.IPFailuresPerMinute = 2
	e := newLimitedEnvironment(t, valkeytest.Open(t), limits)
	for range 2 {
		e.get(apikeys.Generate().Reveal(), "/v1/models").expect(t, 401, "invalid_api_key")
	}
	e.get(apikeys.Generate().Reveal(), "/v1/models/mock-chat-1").expect(t, 429, "rate_limit_exceeded")
}
