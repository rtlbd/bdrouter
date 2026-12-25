//go:build contract

package contract

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"iter"
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rtlbd/bdrouter/tests/contract/harness"
	mockupstream "github.com/rtlbd/bdrouter/tests/mock-upstream"
)

type object = map[string]any

const (
	pricingURL    = "/framework/pricing/pricing_url"
	parametersURL = "/framework/pricing/model_parameters_url"
)

// aBoot is the reproducible part of a start.
func aBoot(b harness.Boot) object { return object{"healthy": b.Healthy, "exit_code": b.ExitCode} }

// aChat is a chat request whose upstream call, if there is one, is recorded under id.
func aChat(id string) harness.Request {
	return harness.Request{Body: harness.ChatBody(mockupstream.Directive{ID: id})}
}

func aWithHeader(req harness.Request, header map[string]string) harness.Request {
	req.Header = header
	return req
}

// aInOrder iterates over a map in the order of its keys, so that the checks of
// every run are recorded in the same order.
func aInOrder[V any](m map[string]V) iter.Seq2[string, V] {
	return func(yield func(string, V) bool) {
		for _, key := range slices.Sorted(maps.Keys(m)) {
			if !yield(key, m[key]) {
				return
			}
		}
	}
}

// TestA_CT01_Boot: Bifrost boots from the committed template with PostgreSQL
// stores and the pinned datasheets, and what happens without a datasheet.
func TestA_CT01_Boot(t *testing.T) {
	t.Parallel()
	r := harness.Record(t, "CT-01")

	t.Run("template", func(t *testing.T) {
		t.Parallel()
		s := harness.Base(t)
		health := s.Send(t, harness.Request{Method: http.MethodGet, Path: "/health", Bare: true})
		r.Equal("healthy_with_the_template", object{"status": 200, "body": object{"status": "ok", "components": object{"db_pings": "ok"}}},
			object{"status": health.Status, "body": json.RawMessage(health.Body)})
		r.MeasureDuration("first_start_until_healthy", s.FirstBoot.Took)
		version := s.Send(t, harness.Request{Method: http.MethodGet, Path: "/api/version", Bare: true})
		r.Equal("reports_the_pinned_version", harness.PinnedVersion(), json.RawMessage(version.Body))

		// Both stores are in PostgreSQL: the declared key and the row of a request.
		sent := s.Send(t, aChat("ct01-store"))
		s.Admin(t).Log(t, sent.ID, sent.SentAt)
		r.Equal("both_stores_are_in_postgresql", [][]string{{"managed-default", "success"}}, s.QueryStrings(t,
			"SELECT vk.name, l.status FROM governance_virtual_keys vk, logs l WHERE l.id = $1", sent.ID))

		// The pinned copies are what Bifrost works with: same URLs, same models.
		config := s.Admin(t).Get(t, "/api/config")
		r.Equal("datasheet_urls_are_the_pinned_ones",
			[]any{"file:///app/datasheets/pricing.json", "file:///app/datasheets/model-parameters.json"},
			[]any{harness.Lookup(config, "framework_config.pricing_url"), harness.Lookup(config, "framework_config.model_parameters_url")})
		for name, table := range aInOrder(map[string]string{"pricing": "governance_model_pricing", "model-parameters": "governance_model_parameters"}) {
			var stored []string
			harness.Eventually(10*time.Second, func() bool {
				stored = nil
				for _, row := range s.QueryStrings(t, "SELECT DISTINCT model FROM "+table) {
					stored = append(stored, row[0])
				}
				return len(stored) > 0
			})
			slices.Sort(stored)
			r.Equal("pinned_"+name+"_datasheet_is_loaded", aDatasheetModels(t, name), stored)
		}

		// Without this, the pinned copies would prove nothing.
		reach := func(url string) bool {
			_, err := s.Bifrost.Exec("wget", "-q", "-T", "3", "-O", "/dev/null", url)
			return err == nil
		}
		network := object{"mock": reach("http://mock-upstream:8080/_mock/healthz"), "internet": reach("http://1.1.1.1/")}
		r.Control("bifrost_has_no_egress", network["mock"] == true && network["internet"] == false,
			"the mock is reachable, the internet is not", network)
	})

	t.Run("no pricing datasheet", func(t *testing.T) {
		t.Parallel()
		// Unpinned: Bifrost falls back to the vendor's host, which it cannot reach.
		s := harness.NewUnchecked(t, harness.Options{EmptyDatabase: true, Patch: []harness.PatchOp{harness.Remove(pricingURL)}})
		r.Equal("first_start_fails_without_the_pricing_datasheet", object{"healthy": false, "exit_code": 1}, aBoot(s.FirstBoot))
		r.MeasureDuration("first_start_until_exit_without_the_pricing_datasheet", s.FirstBoot.Took)
		logs := s.Bifrost.Logs(t)
		r.Control("unpinned_url_is_the_vendor_host", strings.Contains(logs, "getbifrost.ai"),
			"the failed start names the vendor's host", object{"named": strings.Contains(logs, "getbifrost.ai")})

		boot := s.ReconfigureUnchecked(t, harness.Options{})
		r.Equal("starts_on_the_same_database_once_the_datasheets_are_there", object{"healthy": true, "exit_code": 0}, aBoot(boot))
		unreachable := harness.Options{Patch: []harness.PatchOp{
			harness.Replace(pricingURL, "https://datasheets.invalid/pricing.json"),
			harness.Replace(parametersURL, "https://datasheets.invalid/model-parameters.json"),
		}}
		boot = s.ReconfigureUnchecked(t, unreachable)
		r.Observe("later_start_with_both_datasheets_unreachable", aBoot(boot))
		if boot.Healthy {
			r.Observe("chat_after_that_start", s.Send(t, aChat("ct01-later")).Answer())
		}
	})

	t.Run("no parameters datasheet", func(t *testing.T) {
		t.Parallel()
		s := harness.NewUnchecked(t, harness.Options{EmptyDatabase: true, Patch: []harness.PatchOp{
			harness.Replace(parametersURL, "https://datasheets.invalid/model-parameters.json"),
		}})
		r.Equal("first_start_fails_without_the_parameters_datasheet", object{"healthy": false, "exit_code": 1}, aBoot(s.FirstBoot))
	})
}

func aDatasheetModels(t *testing.T, name string) []string {
	t.Helper()
	data, err := os.ReadFile("../../deploy/bifrost/datasheets/" + name + ".json")
	if err != nil {
		t.Fatal(err)
	}
	var models map[string]json.RawMessage
	if err := json.Unmarshal(data, &models); err != nil {
		t.Fatal(err)
	}
	return slices.Sorted(maps.Keys(models))
}

// TestA_CT02_Authentication: no inference without a virtual key, no management
// API without the admin credential.
func TestA_CT02_Authentication(t *testing.T) {
	t.Parallel()
	r := harness.Record(t, "CT-02")

	t.Run("template", func(t *testing.T) {
		t.Parallel()
		s := harness.Base(t)
		anonymous := map[string]string{"x-bf-vk": ""}
		required := object{"status": 401, "type": "virtual_key_required", "error_type": "policy_access_denied"}
		directive := mockupstream.Directive{ID: "ct02-refused"}
		for name, req := range aInOrder(map[string]harness.Request{
			"chat":       {Body: harness.ChatBody(directive)},
			"stream":     {Body: harness.StreamBody(directive)},
			"embeddings": {Path: "/v1/embeddings", Body: harness.EmbeddingBody(directive)},
		}) {
			r.Equal("no_credential_"+name, required, s.Send(t, aWithHeader(req, anonymous)).Answer())
		}

		// Credentials that must not open inference.
		basic := "Basic " + base64.StdEncoding.EncodeToString([]byte(s.Env("BIFROST_ADMIN_USERNAME")+":"+s.Env("BIFROST_ADMIN_PASSWORD")))
		for name, header := range aInOrder(map[string]map[string]string{
			"unknown_virtual_key": {"x-bf-vk": "sk-bf-dev-only-unknown"},
			// The form in which Bifrost takes a direct key, if it is allowed to (CT-11).
			"direct_provider_key":    {"x-bf-vk": "", "x-bf-direct-key": "true", "Authorization": "Bearer " + s.Env("MOCK_UPSTREAM_API_KEY")},
			"provider_key_as_bearer": {"x-bf-vk": "", "Authorization": "Bearer " + s.Env("MOCK_UPSTREAM_API_KEY")},
			"admin_credential":       {"x-bf-vk": "", "Authorization": basic},
			"setup_token":            {"x-bf-vk": "", "x-bifrost-setup-token": s.Env("BIFROST_SETUP_TOKEN")},
			"id_of_the_key":          {"x-bf-vk": "managed-default"},
		}) {
			answer := s.Send(t, aWithHeader(aChat("ct02-refused"), header)).Answer()
			r.Expect("inference_refuses_"+name, answer["status"] == http.StatusUnauthorized, "status 401", answer)
		}
		r.Equal("no_refused_request_reaches_the_provider", 0, len(s.Mock.Requests(t, "ct02-refused")))
		accepted := object{"status": s.Send(t, aChat("ct02-accepted")).Status, "upstream_requests": len(s.Mock.Requests(t, "ct02-accepted"))}
		r.Control("the_same_request_with_the_virtual_key", accepted["status"] == 200 && accepted["upstream_requests"] == 1,
			"status 200 and one upstream request", accepted)

		// The management API. The routes include those Core's worker uses.
		routes := []string{
			"GET /api/logs", "GET /api/logs/dropped", "GET /api/logs/some-id", "DELETE /api/logs",
			"GET /api/config", "PUT /api/config", "GET /api/providers", "POST /api/providers",
			"GET /api/providers/mock-upstream/keys", "GET /api/governance/virtual-keys", "POST /api/governance/virtual-keys",
			"PUT /api/governance/virtual-keys/managed-default", "POST /api/governance/virtual-keys/managed-default/rotate",
			"GET /api/governance/routing-rules", "GET /api/plugins", "GET /metrics",
		}
		for name, header := range aInOrder(map[string]map[string]string{
			"no_credential":             {},
			"the_virtual_key":           {"x-bf-vk": s.VirtualKey()},
			"the_virtual_key_as_bearer": {"Authorization": "Bearer " + s.VirtualKey()},
			"a_wrong_password":          {"Authorization": "Basic " + base64.StdEncoding.EncodeToString([]byte(s.Env("BIFROST_ADMIN_USERNAME")+":dev-only-wrong"))},
			"an_unknown_session":        {"Cookie": "token=dev-only-unknown"},
			"the_setup_token":           {"x-bifrost-setup-token": s.Env("BIFROST_SETUP_TOKEN")},
		}) {
			opened := object{}
			for _, route := range routes {
				method, path, _ := strings.Cut(route, " ")
				resp := s.Send(t, harness.Request{Method: method, Path: path, Bare: true, Header: header})
				if resp.Status != http.StatusUnauthorized {
					opened[route] = resp.Status
				}
			}
			r.Expect("management_api_refuses_"+name, len(opened) == 0, "status 401 on every route", object{"routes": len(routes), "not_401": opened})
		}
		session, resp := s.Login(t, s.Env("BIFROST_ADMIN_USERNAME"), "dev-only-wrong")
		r.Expect("login_refuses_a_wrong_password", session == nil && resp.Status == http.StatusUnauthorized, "status 401", resp.Answer())
		admitted := object{}
		for _, route := range routes {
			if path, isGet := strings.CutPrefix(route, "GET "); isGet && path != "/metrics" && !strings.Contains(path, "some-id") {
				admitted[path] = s.Admin(t).Do(t, http.MethodGet, path, nil).Status
			}
		}
		r.Control("the_same_routes_with_the_admin_session", !slices.ContainsFunc(slices.Collect(maps.Values(admitted)),
			func(status any) bool { return status != http.StatusOK }), "status 200 on every GET route", admitted)
		// The template switches the telemetry plugin off, and this route with it.
		r.Equal("there_is_no_metrics_route_even_for_the_admin", http.StatusNotFound, s.Admin(t).Do(t, http.MethodGet, "/metrics", nil).Status)

		// What the listener answers to anyone who can reach it.
		public := object{}
		for _, path := range []string{"/", "/health", "/api/version", "/api/session/is-auth-enabled", "/v1/models"} {
			public[path] = s.Send(t, harness.Request{Method: http.MethodGet, Path: path, Bare: true}).Status
		}
		r.Observe("routes_open_to_anyone", public)
		models := object{}
		for name, key := range map[string]string{"no key": "", "unknown key": "sk-bf-dev-only-unknown", "managed-default": s.VirtualKey()} {
			resp := s.Send(t, harness.Request{Method: http.MethodGet, Path: "/v1/models", Header: map[string]string{"x-bf-vk": key}})
			models[name] = object{"status": resp.Status, "data": resp.Get("data")}
		}
		r.Observe("model_list_by_credential", models)
	})

	t.Run("control", func(t *testing.T) {
		t.Parallel()
		s := harness.New(t, harness.Options{Patch: []harness.PatchOp{harness.Replace("/client/enforce_auth_on_inference", false)}})
		answer := s.Send(t, aWithHeader(aChat("ct02-control"), map[string]string{"x-bf-vk": ""})).Answer()
		r.Control("without_enforcement_the_request_is_served", answer["status"] == http.StatusOK, "status 200", answer)
	})
}

// TestA_CT03_VirtualKey: the static key authenticates and allows exactly what
// the configuration lists.
func TestA_CT03_VirtualKey(t *testing.T) {
	t.Parallel()
	r := harness.Record(t, "CT-03")

	// The template plus a second provider that managed-default does not list, and
	// three keys that each leave one list empty.
	second := harness.Add("/providers/mock-second", object{
		"keys": []any{object{"id": "mock-second-key", "name": "mock-second-key", "value": "env.MOCK_UPSTREAM_API_KEY",
			"models": []string{"mock-chat-1"}, "weight": 1}},
		"network_config":         object{"base_url": "http://mock-upstream:8080", "allow_private_network": true},
		"passthrough":            object{"allowed_routes": []any{}},
		"custom_provider_config": object{"base_provider_type": "openai", "allowed_requests": object{"chat_completion": true}},
	})
	key := func(name string, providers ...any) harness.PatchOp {
		return harness.Add("/governance/virtual_keys/-", object{
			"id": name, "name": name, "value": "env.VK_" + name, "is_active": true, "provider_configs": providers,
		})
	}
	mock := func(models, keys []string) object {
		return object{"provider": "mock-upstream", "allowed_models": models, "key_ids": keys}
	}
	options := harness.Options{
		Patch: []harness.PatchOp{
			second,
			key("no-providers"),
			key("no-models", mock([]string{}, []string{"mock-upstream-key"})),
			key("no-keys", mock([]string{"mock-chat-1"}, []string{})),
			// The virtual key allows a model that the key of the provider does not have.
			key("other-model", mock([]string{"mock-chat-2"}, []string{"mock-upstream-key"})),
		},
		Env: map[string]string{},
	}
	values := map[string]string{}
	for _, name := range []string{"no-providers", "no-models", "no-keys", "other-model"} {
		values[name] = "sk-bf-dev-only-" + name
		options.Env["VK_"+name] = values[name]
	}
	s := harness.New(t, options)

	authenticated := s.Send(t, aChat("ct03-chat"))
	r.Equal("environment_value_authenticates_chat", object{"status": 200}, authenticated.Answer())
	r.Equal("environment_value_authenticates_embeddings", object{"status": 200}, s.Send(t, harness.Request{
		Path: "/v1/embeddings", Body: harness.EmbeddingBody(mockupstream.Directive{ID: "ct03-embed"}),
	}).Answer())

	send := func(id, model, virtualKey string) object {
		req := aWithHeader(aChat(id), map[string]string{"x-bf-vk": virtualKey})
		req.Body.(object)["model"] = model
		return s.Send(t, req).Answer()
	}
	refused := func(name string, answer object) {
		status := answer["status"].(int)
		// A 401 would only say that the key itself was not loaded.
		r.Expect(name, status >= 400 && status < 500 && status != http.StatusUnauthorized, "a valid key, refused with a 4xx status other than 401", answer)
	}
	refused("model_not_on_the_key_is_refused", send("ct03-refused", "mock-upstream/mock-chat-2", s.VirtualKey()))
	refused("provider_not_on_the_key_is_refused", send("ct03-refused", "mock-second/mock-chat-1", s.VirtualKey()))
	refused("provider_not_configured_is_refused", send("ct03-refused", "openai/mock-chat-1", s.VirtualKey()))
	refused("no_provider_configuration_allows_nothing", send("ct03-refused", harness.ChatModel, values["no-providers"]))
	refused("empty_model_list_allows_nothing", send("ct03-refused", harness.ChatModel, values["no-models"]))
	refused("empty_key_list_allows_nothing", send("ct03-no-keys", harness.ChatModel, values["no-keys"]))
	r.Equal("no_refused_request_reaches_the_provider", []int{0, 0},
		[]int{len(s.Mock.Requests(t, "ct03-refused")), len(s.Mock.Requests(t, "ct03-no-keys"))})

	// The four ways to refuse a route, as the adapter tells them apart. The last one has no name, and an
	// unreadable body gets the same answer (CT-06).
	refusal := func(model, virtualKey string) object {
		req := aWithHeader(aChat("ct03-route"), map[string]string{"x-bf-vk": virtualKey})
		req.Body.(object)["model"] = model
		resp := s.Send(t, req)
		provider := resp.Get("extra_fields.routing_info.provider")
		return object{"status": resp.Status, "error_type": resp.Get("extra_fields.error_type"), "names_a_provider": provider != nil && provider != ""}
	}
	r.Equal("each_refusal_of_a_route_is_recognisable", object{
		"model not on the key":            object{"status": 403, "error_type": "policy_model_blocked", "names_a_provider": false},
		"provider not on the key":         object{"status": 403, "error_type": "policy_provider_blocked", "names_a_provider": false},
		"no key of the provider has it":   object{"status": 400, "error_type": "caller_model_not_available", "names_a_provider": false},
		"provider that is not configured": object{"status": 400, "error_type": nil, "names_a_provider": false},
	}, object{
		"model not on the key":            refusal("mock-upstream/mock-chat-2", s.VirtualKey()),
		"provider not on the key":         refusal("mock-second/mock-chat-1", s.VirtualKey()),
		"no key of the provider has it":   refusal("mock-upstream/mock-chat-2", values["other-model"]),
		"provider that is not configured": refusal("not-declared/mock-chat-1", s.VirtualKey()),
	})
	r.Equal("no_refusal_of_a_route_reaches_the_provider", 0, len(s.Mock.Requests(t, "ct03-route")))

	// The id and the name are what Core's evidence and the drift check refer to.
	identity := func() [][]string {
		return s.QueryStrings(t, "SELECT id, name FROM governance_virtual_keys WHERE name = 'managed-default'")
	}
	wanted := [][]string{{"managed-default", "managed-default"}}
	r.Equal("id_and_name_are_the_declared_ones", wanted, identity())
	row := s.Admin(t).Log(t, authenticated.ID, authenticated.SentAt)
	r.Equal("log_row_names_the_key", object{"id": "managed-default", "name": "managed-default"},
		object{"id": row.Get("virtual_key_id"), "name": row.Get("virtual_key_name")})
	s.Bifrost.Restart(t)
	r.Equal("id_and_name_survive_a_restart", wanted, identity())

	// Under "version": 1 an empty list allows everything, so the refusals above
	// come from the lists and depend on "version": 2.
	options.Patch = append(slices.Clone(options.Patch), harness.Replace("/version", 1))
	s.Reconfigure(t, options)
	r.Equal("id_and_name_survive_another_configuration", wanted, identity())
	control := send("ct03-control", harness.ChatModel, values["no-models"])
	r.Control("version_1_opens_the_empty_model_list", control["status"] == http.StatusOK, "status 200", control)
}

// aOtherKey is a second value for the managed-default virtual key.
const aOtherKey = "sk-bf-dev-only-managed-default-2"

// TestA_CT21_Authority: config.json decides what the gateway does after a start,
// a broken key is detectable, and a changed key value is a rotation.
func TestA_CT21_Authority(t *testing.T) {
	t.Parallel()
	r := harness.Record(t, "CT-21")
	key := func(value string) harness.Options {
		return harness.Options{Env: map[string]string{"BIFROST_VK_MANAGED_DEFAULT": value}}
	}
	status := func(t *testing.T, s *harness.Stack, virtualKey string) int {
		t.Helper()
		return s.Send(t, aWithHeader(aChat("ct21"), map[string]string{"x-bf-vk": virtualKey})).Status
	}

	t.Run("authority", func(t *testing.T) {
		t.Parallel()
		// One stack for the whole sequence. The first start declares more than the template does.
		extra := harness.Options{
			Patch: append(harness.BuiltInProvider("openai", "extra-model"),
				harness.Add("/governance/virtual_keys/-", object{
					"id": "extra", "name": "extra", "value": "env.VK_EXTRA", "is_active": true,
					"provider_configs": []any{object{"provider": "mock-upstream", "allowed_models": []string{"mock-chat-1"}, "key_ids": []string{"mock-upstream-key"}}},
				}),
				harness.Add("/providers/mock-upstream/keys/-", object{
					"id": "extra-key", "name": "extra-key", "value": "env.MOCK_UPSTREAM_API_KEY", "models": []string{"mock-chat-1"}, "weight": 1,
				}),
				harness.Add("/governance/virtual_keys/0/provider_configs/0/key_ids/-", "extra-key"),
			),
			Env: map[string]string{"VK_EXTRA": "sk-bf-dev-only-extra"},
		}
		s := harness.New(t, extra)
		present := func() object {
			names := func(query string) []string {
				out := []string{}
				for _, row := range s.QueryStrings(t, query) {
					out = append(out, row[0])
				}
				return out
			}
			return object{
				"virtual_keys":  names("SELECT name FROM governance_virtual_keys ORDER BY 1"),
				"providers":     names("SELECT name FROM config_providers ORDER BY 1"),
				"provider_keys": names("SELECT name FROM config_keys ORDER BY 1"),
				"extra_key":     status(t, s, "sk-bf-dev-only-extra"),
			}
		}
		r.Control("the_extra_entries_were_effective", present()["extra_key"] == http.StatusOK, "status 200 with the extra key", present())
		declared := object{
			"virtual_keys": []string{"managed-default"}, "providers": []string{"mock-upstream"},
			"provider_keys": []string{"mock-upstream-key"}, "extra_key": 401,
		}
		s.Reconfigure(t, harness.Options{})
		r.Equal("entries_removed_from_the_file_are_pruned", declared, present())

		// Edit everything that matters through the management API.
		const otherPassword = "dev-only-Other-Password-1"
		virtualKeyState := func() object {
			body := s.Admin(t).Get(t, "/api/governance/virtual-keys/managed-default")
			return object{
				"is_active":      harness.Lookup(body, "virtual_key.is_active"),
				"allowed_models": harness.Lookup(body, "virtual_key.provider_configs.0.allowed_models"),
				"allow_all_keys": harness.Lookup(body, "virtual_key.provider_configs.0.allow_all_keys"),
			}
		}
		clientFields := map[string]any{
			"enforce_auth_on_inference": false, "allow_direct_keys": true, "disable_content_logging": false, "log_retention_days": 7,
		}
		clientState := func() object {
			body := s.Admin(t).Get(t, "/api/config")
			out := object{}
			for name := range clientFields {
				out[name] = harness.Lookup(body, "client_config."+name)
			}
			return out
		}
		providerState := func() object {
			body := s.Admin(t).Get(t, "/api/providers/mock-upstream")
			return object{
				"base_url":    harness.Lookup(body, "network_config.base_url"),
				"max_retries": harness.Lookup(body, "network_config.max_retries"),
				"passthrough": harness.Lookup(body, "passthrough.allowed_routes"),
			}
		}
		state := func() map[string]object {
			return map[string]object{"virtual_key": virtualKeyState(), "client_settings": clientState(), "provider": providerState()}
		}
		before := state()
		admin := s.Admin(t)
		edit := func(method, path string, body any) {
			t.Helper()
			if resp := admin.Do(t, method, path, body); resp.Status != http.StatusOK {
				t.Fatalf("%s %s: status %d: %s", method, path, resp.Status, resp.Body)
			}
		}
		everything := []any{object{"provider": "mock-upstream", "allowed_models": []string{"*"}, "key_ids": []string{"*"}}}
		edit("PUT", "/api/governance/virtual-keys/managed-default", object{"is_active": false, "provider_configs": everything})
		edit("POST", "/api/governance/virtual-keys", object{"name": "added", "provider_configs": everything})
		edit("POST", "/api/providers", object{
			"provider": "added-upstream", "custom_provider_config": object{"base_provider_type": "openai"},
			"network_config": object{"base_url": "http://mock-upstream:8080", "allow_private_network": true},
		})
		edit("POST", "/api/providers/mock-upstream/keys", object{
			"id": "added-key", "name": "added-key", "value": "dev-only-added", "models": []string{"*"}, "weight": 1,
		})
		provider := admin.Get(t, "/api/providers/mock-upstream").(object)
		provider["network_config"].(object)["base_url"] = "http://mock-upstream:8081"
		provider["network_config"].(object)["max_retries"] = 5
		provider["passthrough"] = object{"allowed_routes": []any{object{"path": "/**"}}}
		edit("PUT", "/api/providers/mock-upstream", provider)
		client := admin.Get(t, "/api/config").(object)["client_config"].(object)
		maps.Copy(client, clientFields)
		edit("PUT", "/api/config", object{"client_config": client, "auth_config": object{
			"admin_username": s.Env("BIFROST_ADMIN_USERNAME"), "admin_password": otherPassword, "is_enabled": true,
		}})
		// The password change ended the session.
		if admin, _ = s.Login(t, s.Env("BIFROST_ADMIN_USERNAME"), otherPassword); admin == nil {
			t.Fatal("the changed admin password does not work")
		}
		edited := object{
			"virtual_key_is_active":     harness.Lookup(admin.Get(t, "/api/governance/virtual-keys/managed-default"), "virtual_key.is_active"),
			"enforce_auth_on_inference": harness.Lookup(admin.Get(t, "/api/config"), "client_config.enforce_auth_on_inference"),
			"provider_base_url":         harness.Lookup(admin.Get(t, "/api/providers/mock-upstream"), "network_config.base_url"),
			"provider_routes":           harness.Lookup(admin.Get(t, "/api/providers/mock-upstream"), "passthrough.allowed_routes.0.path"),
			"added_virtual_keys":        len(s.QueryStrings(t, "SELECT 1 FROM governance_virtual_keys WHERE name = 'added'")),
			"added_providers":           len(s.QueryStrings(t, "SELECT 1 FROM config_providers WHERE name = 'added-upstream'")),
			"added_provider_keys":       len(s.QueryStrings(t, "SELECT 1 FROM config_keys WHERE name = 'added-key'")),
		}
		wanted, _ := json.Marshal(object{"virtual_key_is_active": false, "enforce_auth_on_inference": false,
			"provider_base_url": "http://mock-upstream:8081", "provider_routes": "/**", "added_virtual_keys": 1, "added_providers": 1, "added_provider_keys": 1})
		got, _ := json.Marshal(edited)
		r.Control("the_edits_were_effective", string(wanted) == string(got), string(wanted), edited)

		s.Bifrost.Restart(t)
		session, _ := s.Login(t, s.Env("BIFROST_ADMIN_USERNAME"), s.Env("BIFROST_ADMIN_PASSWORD"))
		stale, _ := s.Login(t, s.Env("BIFROST_ADMIN_USERNAME"), otherPassword)
		r.Equal("edited_admin_password_is_reverted", object{"declared": true, "edited": false}, object{"declared": session != nil, "edited": stale != nil})
		if session == nil {
			t.Fatal("no admin session after the restart")
		}
		after := state()
		for section, was := range aInOrder(before) {
			r.Equal("edited_"+section+"_is_reverted", was, after[section])
		}
		r.Equal("added_entries_are_pruned", declared, present())
		r.Equal("the_declared_key_works_after_the_restart", http.StatusOK, status(t, s, s.VirtualKey()))

		// A section that is empty in the template: a routing rule that sends every
		// chat to another model.
		upstreamModel := func(id string) any {
			s.Send(t, aChat(id))
			requests := s.Mock.Requests(t, id)
			if len(requests) != 1 {
				return "no upstream request"
			}
			var body object
			if err := json.Unmarshal([]byte(requests[0].Body), &body); err != nil {
				t.Fatal(err)
			}
			return body["model"]
		}
		rules := func() int { return len(s.QueryStrings(t, "SELECT id FROM routing_rules")) }
		admin = session
		edit("POST", "/api/governance/routing-rules", object{
			"name": "added", "enabled": true, "scope": "global", "cel_expression": "true",
			"targets": []any{object{"provider": "mock-upstream", "model": "mock-embed-1", "weight": 1}},
		})
		live := object{"rules": rules(), "upstream_model": upstreamModel("ct21-rule-live")}
		r.Control("the_added_routing_rule_was_effective", live["upstream_model"] == "mock-embed-1", "chats go to mock-embed-1", live)
		s.Bifrost.Restart(t)
		r.Equal("added_routing_rule_is_pruned", object{"rules": 0, "upstream_model": "mock-chat-1"},
			object{"rules": rules(), "upstream_model": upstreamModel("ct21-rule-restart")})

		// The key value rotated through the API. The declared value must win at the
		// next start, also when the cooldown of that rotation is over.
		s.Reconfigure(t, harness.Options{Patch: []harness.PatchOp{harness.Replace("/client/vk_rotation_cooldown", "2s")}})
		resp := s.Admin(t).Do(t, "POST", "/api/governance/virtual-keys/managed-default/rotate", nil)
		rotated, _ := resp.Get("virtual_key.value").(string)
		if rotated == "" {
			t.Fatalf("rotate the virtual key: status %d", resp.Status)
		}
		if !harness.Eventually(10*time.Second, func() bool { return status(t, s, s.VirtualKey()) == http.StatusUnauthorized }) {
			t.Fatal("the rotation did not end the declared value")
		}
		s.Reconfigure(t, harness.Options{})
		r.Equal("key_value_rotated_through_the_api_is_reverted", object{"declared": 200, "rotated": 401},
			object{"declared": status(t, s, s.VirtualKey()), "rotated": status(t, s, rotated)})
		s.Reconfigure(t, key(aOtherKey))
		r.Observe("a_new_declared_value_after_that", object{"declared": status(t, s, aOtherKey), "rotated": status(t, s, rotated)})
	})

	t.Run("sections", func(t *testing.T) {
		t.Parallel()
		aSections(t, r)
	})

	t.Run("broken key", func(t *testing.T) {
		t.Parallel()
		unresolved := harness.Options{EmptyDatabase: true, UnsetEnv: []string{"BIFROST_VK_MANAGED_DEFAULT"}}
		declared := harness.Base(t).VirtualKey()
		s := harness.NewUnchecked(t, unresolved)
		r.Observe("unresolved_reference_on_an_empty_database", aBoot(s.FirstBoot))

		// A value without the prefix, on the database of the failed start.
		const noPrefix = "dev-only-value-without-prefix"
		boot := s.ReconfigureUnchecked(t, key(noPrefix))
		observed := aBoot(boot)
		if boot.Healthy {
			observed["status_with_the_configured_value"] = status(t, s, noPrefix)
			stored := s.QueryStrings(t, "SELECT count(*) FROM governance_virtual_keys WHERE name = 'managed-default'")
			observed["keys_named_managed_default"] = stored[0][0]
		}
		r.Observe("value_without_prefix", observed)
		r.Expect("a_canary_detects_a_value_without_prefix", !boot.Healthy || observed["status_with_the_configured_value"] == 401,
			"no healthy start, or status 401 for the configured value", observed)

		// Then a good start, and the value or the reference breaks later.
		s.Reconfigure(t, harness.Options{})
		r.Equal("a_corrected_value_works", http.StatusOK, status(t, s, declared))
		boot = s.ReconfigureUnchecked(t, key(noPrefix))
		observed = aBoot(boot)
		if boot.Healthy {
			observed["status_with_the_configured_value"] = status(t, s, noPrefix)
			observed["status_with_the_previous_value"] = status(t, s, declared)
		}
		r.Expect("a_canary_detects_a_value_without_prefix_on_an_existing_database",
			!boot.Healthy || observed["status_with_the_configured_value"] == 401,
			"no healthy start, or status 401 for the configured value", observed)
		// The same change with a short cooldown shows how long that value works. Bifrost
		// replaces it, but keeps the reference as the previous value until the cooldown ends.
		s.Reconfigure(t, harness.Options{EmptyDatabase: true})
		short := key(noPrefix)
		short.Patch = append(short.Patch, harness.Replace("/client/vk_rotation_cooldown", "8s"))
		s.Reconfigure(t, short)
		early := status(t, s, noPrefix)
		ended := harness.Eventually(30*time.Second, func() bool { return status(t, s, noPrefix) == http.StatusUnauthorized })
		r.Observe("a_value_without_prefix_works_until_the_cooldown_of_8s_ends", object{"after_the_start": early, "refused_later": ended})
		boot = s.ReconfigureUnchecked(t, harness.Options{})
		observed = aBoot(boot)
		if boot.Healthy {
			observed["status_with_the_declared_value"] = status(t, s, declared)
		}
		r.Observe("correcting_that_value_on_an_existing_database", observed)
		boot = s.ReconfigureUnchecked(t, unresolved)
		observed = aBoot(boot)
		if boot.Healthy {
			observed["status_with_the_previous_value"] = status(t, s, declared)
		}
		r.Observe("unresolved_reference_on_an_existing_database", observed)
		r.Expect("a_canary_detects_an_unresolved_reference", !boot.Healthy || observed["status_with_the_previous_value"] == 401,
			"no healthy start, or status 401 for the value", observed)
	})

	t.Run("rotation", func(t *testing.T) {
		t.Parallel()
		s := harness.New(t, harness.Options{})
		first := s.VirtualKey()
		both := func() object { return object{"old": status(t, s, first), "new": status(t, s, aOtherKey)} }
		r.Control("the_second_value_is_unknown_at_first", both()["new"] == http.StatusUnauthorized, "status 401", both())

		// The documented rotation: the variable gets another value. The template
		// sets a cooldown of one hour.
		s.Reconfigure(t, key(aOtherKey))
		r.Equal("both_values_work_during_the_cooldown", object{"old": 200, "new": 200}, both())
		s.Reconfigure(t, key(first))
		r.Equal("rolling_the_value_back_works", object{"old": 200, "new": 401}, both())

		// Another way: the file refers to another variable and the old one stays set.
		next := harness.Options{
			Patch: []harness.PatchOp{
				harness.Replace("/governance/virtual_keys/0/value", "env.VK_NEXT"),
				harness.Replace("/client/vk_rotation_cooldown", "8s"),
			},
			Env: map[string]string{"VK_NEXT": aOtherKey},
		}
		s.Reconfigure(t, next)
		started := time.Now()
		r.Observe("change_to_a_second_variable_during_the_cooldown", both())
		if harness.Eventually(20*time.Second, func() bool { return status(t, s, first) == http.StatusUnauthorized }) {
			r.MeasureDuration("old_value_refused_after_a_start_with_a_cooldown_of_8s", time.Since(started))
		}
		r.Observe("change_to_a_second_variable_after_the_cooldown", both())
		boot := aBoot(s.ReconfigureUnchecked(t, harness.Options{}))
		r.Observe("back_to_the_first_variable_with_the_second_unset", boot)
		s.Reconfigure(t, harness.Options{Env: next.Env})
		r.Observe("back_to_the_first_variable_with_the_second_still_set", both())
	})
}

// aEmptySections are the sections that are in the template only to say that they
// are empty, and the row in the database that aAddToEverySection leaves in each. The
// section of the plugins has one entry, which switches a built-in one off.
var aEmptySections = map[string]string{
	"/governance/routing_rules":     "SELECT 1 FROM routing_rules WHERE name = 'added'",
	"/governance/pricing_overrides": "SELECT 1 FROM governance_pricing_overrides WHERE name = 'added'",
	"/governance/model_configs":     "SELECT 1 FROM governance_model_configs WHERE model_name = 'mock-chat-1'",
	"/governance/providers":         "SELECT 1 FROM governance_model_configs WHERE model_name = '*'",
	"/governance/teams":             "SELECT 1 FROM governance_teams WHERE name = 'added'",
	"/governance/customers":         "SELECT 1 FROM governance_customers WHERE name = 'added'",
	"/governance/budgets":           "SELECT 1 FROM governance_budgets",
	"/governance/rate_limits":       "SELECT 1 FROM governance_rate_limits",
	"/plugins":                      "SELECT 1 FROM config_plugins WHERE name = 'otel'",
	"/mcp/client_configs":           "SELECT 1 FROM config_mcp_clients WHERE name = 'added'",
	"/mcp/virtual_mcps":             "SELECT 1 FROM enterprise_mcp_tool_groups WHERE name = 'added2'",
	"/model_routers":                "SELECT 1 FROM model_routers WHERE name = 'added'",
	"/agents":                       "SELECT 1 FROM config_agent_registrations WHERE name = 'added'",
	"/relays":                       "SELECT 1 FROM config_relays WHERE name = 'added'",
	"/webhooks":                     "SELECT 1 FROM config_webhook_endpoints WHERE name = 'added'",
	"/datasheet_overrides":          "SELECT 1 FROM governance_datasheet_overrides WHERE provider = 'mock-upstream'",
	"/proxy_config":                 "SELECT 1 FROM governance_config WHERE key = 'proxy_config' AND value LIKE '%\"enabled\":true%'",
}

// aAddToEverySection adds one entry to each of aEmptySections through the
// management API, except to the agents: the API demands a reachable agent.
func aAddToEverySection(t *testing.T, s *harness.Stack) {
	t.Helper()
	admin := s.Admin(t)
	add := func(method, path string, body any) {
		t.Helper()
		if resp := admin.Do(t, method, path, body); resp.Status >= 300 {
			t.Fatalf("%s %s: status %d: %s", method, path, resp.Status, resp.Body)
		}
	}
	const upstream = "http://mock-upstream:8080"
	budgets := []any{object{"max_limit": 5, "reset_duration": "1d"}}
	limited := func(body object) object {
		body["budgets"], body["rate_limit"] = budgets, object{"request_max_limit": 1000, "request_reset_duration": "1d"}
		return body
	}
	add("POST", "/api/governance/routing-rules", object{
		"name": "added", "enabled": true, "scope": "global", "cel_expression": "true",
		"targets": []any{object{"provider": "mock-upstream", "model": "mock-embed-1", "weight": 1}},
	})
	add("POST", "/api/governance/pricing-overrides", object{
		"name": "added", "scope_kind": "global", "match_type": "exact", "pattern": "mock-chat-1",
		"request_types": []string{"chat_completion"}, "patch": object{"input_cost_per_token": 1},
	})
	add("POST", "/api/governance/model-configs", limited(object{"model_name": "mock-chat-1", "provider": "mock-upstream"}))
	add("PUT", "/api/governance/providers/mock-upstream", limited(object{}))
	add("POST", "/api/governance/teams", limited(object{"name": "added"}))
	add("POST", "/api/governance/customers", limited(object{"name": "added"}))
	add("PUT", "/api/governance/virtual-keys/managed-default", limited(object{}))
	add("POST", "/api/plugins", object{"name": "otel", "enabled": true, "config": object{
		"service_name": "added", "collector_url": upstream, "trace_type": "genai_extension", "protocol": "http",
	}})
	add("POST", "/api/mcp/client", object{
		"name": "added", "connection_type": "http", "connection_string": upstream + "/mcp", "auth_type": "none", "tools_to_execute": []string{"*"},
	})
	add("POST", "/api/mcp/virtual-mcps", object{"name": "added2", "endpoint_slug": "added2", "tools": []any{}})
	router := admin.Get(t, "/api/routing/model-routers/defaults").(object)["config"].(object)
	router["name"], router["targets"] = "added", []any{object{"tier": "SIMPLE", "provider": "mock-upstream", "model": "mock-embed-1"}}
	add("POST", "/api/routing/model-routers", router)
	add("POST", "/api/relays", object{"name": "added", "base_url": upstream, "auth": object{"type": "none"}, "skip_route_check": true})
	add("POST", "/api/webhooks", object{"name": "added", "url": upstream + "/hook", "events": []string{"async_job.completed"}, "allow_private_network": true})
	add("PUT", "/api/models/datasheet/overrides", object{
		"provider": "mock-upstream", "model": "mock-chat-1", "mode": "chat", "is_custom": true,
		"pricing_patch": object{"input_cost_per_token": 1, "output_cost_per_token": 1},
	})
	// Port 9 has no listener, so that provider traffic visibly takes the proxy.
	add("PUT", "/api/proxy-config", object{"enabled": true, "type": "http", "url": "http://mock-upstream:9", "enable_for_inference": true})
}

// aSections is the part of CT-21 about sections of which BDRouter uses nothing. The
// file decides about a section only when it has it, so the template declares each
// one as empty.
func aSections(t *testing.T, r *harness.Recorder) {
	sections := slices.Sorted(maps.Keys(aEmptySections))
	var absent []harness.PatchOp
	for _, path := range sections {
		if !strings.HasPrefix(path, "/mcp/") {
			absent = append(absent, harness.Remove(path))
		}
	}
	absent = append(absent, harness.Remove("/mcp"))
	agent := harness.Replace("/agents", []any{object{"name": "added", "agent_card_url": "http://mock-upstream:8080/card"}})

	s := harness.New(t, harness.Options{Patch: []harness.PatchOp{agent}})
	var queries []string
	for _, path := range sections {
		queries = append(queries, fmt.Sprintf("SELECT '%s' WHERE EXISTS (%s)", path, aEmptySections[path]))
	}
	added := func() []string {
		found := []string{}
		for _, row := range s.QueryStrings(t, strings.Join(queries, " UNION ALL ")+" ORDER BY 1") {
			found = append(found, row[0])
		}
		return found
	}
	chat := func() int { return s.Send(t, aChat("ct21-sections")).Status }
	aAddToEverySection(t, s)
	live := object{"sections": added(), "chat": chat()}
	r.Control("an_addition_to_every_section_was_effective", len(added()) == len(sections) && live["chat"] != http.StatusOK,
		"an entry in every section, and no chat because of the added proxy", live)
	s.Reconfigure(t, harness.Options{Patch: absent})
	left := object{"sections": added(), "chat": chat()}
	r.Control("without_the_sections_every_addition_survives", len(added()) == len(sections) && left["chat"] != http.StatusOK,
		"the same entries after a start with a file that has none of the sections", left)
	none := object{"sections": []string{}, "chat": http.StatusOK}
	s.Reconfigure(t, harness.Options{})
	r.Equal("additions_are_pruned_once_the_file_has_the_sections", none, object{"sections": added(), "chat": chat()})
	aAddToEverySection(t, s)
	s.Bifrost.Restart(t)
	r.Equal("additions_are_pruned_by_a_plain_restart", none, object{"sections": added(), "chat": chat()})

	// The telemetry plugin is on unless an entry says otherwise, and it can end the process (CT-13).
	metrics := func() int { return s.Admin(t).Do(t, http.MethodGet, "/metrics", nil).Status }
	if resp := s.Admin(t).Do(t, http.MethodPut, "/api/plugins/telemetry", object{"enabled": true, "config": object{}}); resp.Status != http.StatusOK {
		t.Fatalf("switch the telemetry plugin on: status %d: %s", resp.Status, resp.Body)
	}
	r.Control("the_telemetry_plugin_can_be_switched_on_through_the_api", metrics() == http.StatusOK, "/metrics answers 200", metrics())
	s.Bifrost.Restart(t)
	r.Equal("the_telemetry_plugin_is_off_again_after_a_restart", http.StatusNotFound, metrics())

	admin := s.Admin(t)
	flags := object{}
	for _, flag := range []string{"warp", "phrase-suggestions"} {
		flags[flag] = admin.Do(t, http.MethodPut, "/api/feature-flags/"+flag, object{"enabled": true}).Status
	}
	r.Equal("feature_flags_in_the_file_cannot_be_changed", object{"warp": http.StatusConflict, "phrase-suggestions": http.StatusConflict}, flags)

	// Core reads these three over HTTP in its drift check. Nothing of them is in the template.
	stored := func() object {
		admin := s.Admin(t)
		folders, _ := harness.Lookup(admin.Get(t, "/api/prompt-repo/folders"), "folders").([]any)
		return object{
			"skills": harness.Lookup(admin.Get(t, "/api/skills?limit=1"), "total"), "prompt_folders": len(folders),
			"hidden_request_types": harness.Lookup(admin.Get(t, "/api/config"), "client_config.hidden_request_types"),
		}
	}
	r.Equal("the_template_has_no_skill_no_prompt_folder_and_hides_no_request", object{"skills": 0, "prompt_folders": 0, "hidden_request_types": nil}, stored())
	r.Expect("the_list_of_prompt_folders_is_never_null", harness.Lookup(admin.Get(t, "/api/prompt-repo/folders"), "folders") != nil, "an empty list", nil)

	// What the file has no authority over, or only in part.
	for path, body := range map[string]object{
		"/api/skills":              {"name": "added", "description": "added", "version": "1.0.0", "skill_md_body": "added"},
		"/api/prompt-repo/folders": {"name": "added"},
	} {
		if resp := admin.Do(t, http.MethodPost, path, body); resp.Status >= 300 {
			t.Fatalf("POST %s: status %d: %s", path, resp.Status, resp.Body)
		}
	}
	hidden := harness.Lookup(admin.Get(t, "/api/config"), "client_config").(map[string]any)
	hidden["hidden_request_types"] = []string{"chat_completion"}
	if resp := admin.Do(t, http.MethodPut, "/api/config", object{"client_config": hidden}); resp.Status != http.StatusOK {
		t.Fatalf("hide a request type: status %d: %s", resp.Status, resp.Body)
	}
	r.Equal("each_addition_is_seen_over_http", object{"skills": 1, "prompt_folders": 1, "hidden_request_types": []string{"chat_completion"}}, stored())
	hidden["hidden_request_types"] = []string{}
	if resp := admin.Do(t, http.MethodPut, "/api/config", object{"client_config": hidden}); resp.Status != http.StatusOK {
		t.Fatalf("hide no request type: status %d: %s", resp.Status, resp.Body)
	}
	sources := func() object {
		config := s.Admin(t).Get(t, "/api/config")
		return object{
			"pricing_url":          harness.Lookup(config, "framework_config.pricing_url"),
			"model_parameters_url": harness.Lookup(config, "framework_config.model_parameters_url"),
		}
	}
	declared := sources()
	// Empty URLs select the public datasheets of the vendor. No other source is
	// needed here, and this network has no way out.
	if resp := admin.Do(t, http.MethodPut, "/api/config", object{
		"client_config":    harness.Lookup(admin.Get(t, "/api/config"), "client_config"),
		"framework_config": object{"pricing_url": "", "model_parameters_url": ""},
	}); resp.Status != http.StatusOK {
		t.Fatalf("change the datasheet sources: status %d: %s", resp.Status, resp.Body)
	}
	edited := sources()
	r.Control("the_edit_of_the_datasheet_sources_was_effective", edited["pricing_url"] != declared["pricing_url"] && edited["model_parameters_url"] != declared["model_parameters_url"],
		"other URLs than the declared ones", edited)
	r.MeasureDuration("start_with_datasheet_sources_out_of_reach", s.Bifrost.Restart(t).Took)
	r.Equal("edited_datasheet_sources_are_reverted", declared, sources())
	r.Observe("entries_that_no_section_can_prune", object{
		"skills":         len(s.QueryStrings(t, "SELECT 1 FROM skills WHERE name = 'added'")),
		"prompt_folders": len(s.QueryStrings(t, "SELECT 1 FROM folders WHERE name = 'added'")),
	})
	// The way back: the file wins when its own values change.
	s.Reconfigure(t, harness.Options{Patch: []harness.PatchOp{harness.Add("/framework/pricing/live_models_sync_interval", 7200)}})
	changed := sources()
	s.Reconfigure(t, harness.Options{})
	r.Observe("datasheet_sources_are_the_declared_ones_after_a_change_of_the_section",
		object{"changed_section": maps.Equal(changed, declared), "template_again": maps.Equal(sources(), declared)})
}
