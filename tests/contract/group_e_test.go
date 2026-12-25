//go:build contract

package contract

import (
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rtlbd/bdrouter/tests/contract/harness"
	mockupstream "github.com/rtlbd/bdrouter/tests/mock-upstream"
)

const eSecondModel = "openai/mock-chat-2"

// eChat is a chat request that the mock records under id, with extra headers.
func eChat(id string, header map[string]string) harness.Request {
	return harness.Request{ID: harness.NewID(), Body: harness.ChatBody(mockupstream.Directive{ID: id}), Header: header}
}

// eKeys returns the sorted keys of an object, or nil.
func eKeys(v any) []string {
	m, _ := v.(object)
	return slices.Sorted(maps.Keys(m))
}

// eUpstream returns the only upstream request of id, and fails when there is not exactly one.
func eUpstream(t *testing.T, s *harness.Stack, id string) mockupstream.Record {
	t.Helper()
	records := s.Mock.Requests(t, id)
	if len(records) != 1 {
		t.Fatalf("%s: %d upstream requests", id, len(records))
	}
	return records[0]
}

// eBuiltIns declares built-in providers that serve one model each.
func eBuiltIns(models map[string]string) []harness.PatchOp {
	var patch []harness.PatchOp
	for name, model := range aInOrder(models) {
		patch = append(patch, harness.BuiltInProvider(name, model)...)
	}
	return patch
}

// TestE_CT11_ControlHeaders sends every caller-controlled header of BF-55 and the
// body field fallbacks. Each does something, or is switched off by the template:
// Core must never forward them. A request as Core authors it triggers none.
func TestE_CT11_ControlHeaders(t *testing.T) {
	t.Parallel()
	r := harness.Record(t, "CT-11")
	builtIn := harness.BuiltInProvider("openai", "mock-chat-2")

	t.Run("template", func(t *testing.T) {
		t.Parallel()
		s := harness.New(t, harness.Options{Patch: builtIn})
		admin := s.Admin(t)
		key := s.Env("MOCK_UPSTREAM_API_KEY")

		// Sufficient: what Core sends reaches the upstream as this and nothing else.
		sent := s.Send(t, eChat("ct11-core", nil))
		up := eUpstream(t, s, "ct11-core")
		r.Equal("upstream_headers_of_a_core_request", object{"headers": []string{"Authorization", "Content-Length", "Content-Type", "Host", "User-Agent"},
			"authorization_is_the_stored_key": true, "user_agent": "fasthttp"},
			object{"headers": slices.Sorted(maps.Keys(up.Headers)), "authorization_is_the_stored_key": up.Headers.Get("Authorization") == "Bearer "+key,
				"user_agent": up.Headers.Get("User-Agent")})
		row := admin.Log(t, sent.ID, sent.SentAt)
		r.Equal("log_metadata_of_a_core_request", []string{"org", "request"}, eKeys(row.Get("metadata")))
		r.Equal("log_row_of_a_core_request_has_no_caller_data", object{"session_id": nil, "parent_request_id": nil, "user_agent": nil, "app": nil},
			object{"session_id": row.Get("session_id"), "parent_request_id": row.Get("parent_request_id"), "user_agent": row.Get("user_agent"), "app": row.Get("app")})

		// Necessary: ordinary client headers are harmless upstream, the controls are not.
		s.Send(t, eChat("ct11-plain", map[string]string{"X-Custom": "1", "Openai-Organization": "org-dev-only", "Cookie": "a=b",
			"X-Forwarded-For": "192.0.2.1", "Accept-Language": "bn"}))
		r.Equal("ordinary_headers_are_not_forwarded_upstream", slices.Sorted(maps.Keys(up.Headers)),
			slices.Sorted(maps.Keys(eUpstream(t, s, "ct11-plain").Headers)))
		s.Send(t, eChat("ct11-eh", map[string]string{"X-Bf-Eh-Openai-Organization": "org-dev-only", "X-Bf-Eh-Authorization": "Bearer dev-only-other",
			"X-Bf-Eh-User-Agent": "dev-only-agent"}))
		up = eUpstream(t, s, "ct11-eh")
		r.Equal("x_bf_eh_adds_an_upstream_header_but_not_the_credential", object{"openai-organization": "org-dev-only", "authorization_is_the_stored_key": true, "user-agent": "dev-only-agent"},
			object{"openai-organization": up.Headers.Get("Openai-Organization"), "authorization_is_the_stored_key": up.Headers.Get("Authorization") == "Bearer "+key,
				"user-agent": up.Headers.Get("User-Agent")})

		// The caller cannot bring a provider key while allow_direct_keys is false (BF-56).
		for name, header := range aInOrder(map[string]map[string]string{
			"authorization": {"Authorization": "Bearer dev-only-direct"},
			"x_api_key":     {"X-Api-Key": "dev-only-direct"},
		}) {
			header["X-Bf-Direct-Key"] = "true"
			got := s.Send(t, eChat("ct11-direct-"+name, header))
			r.Equal("direct_key_in_"+name+"_is_ignored", object{"status": 200, "stored_key": true}, object{"status": got.Status,
				"stored_key": eUpstream(t, s, "ct11-direct-"+name).Headers.Get("Authorization") == "Bearer "+key})
			header["X-Bf-Vk"] = ""
			got = s.Send(t, eChat("ct11-direct-alone-"+name, header))
			r.Equal("direct_key_in_"+name+"_does_not_authenticate", object{"status": 401, "upstream": 0},
				object{"status": got.Status, "upstream": len(s.Mock.Requests(t, "ct11-direct-alone-"+name))})
		}

		// A stored key can be selected by name or id.
		for name, header := range aInOrder(map[string]string{"x_bf_api_key": "X-Bf-Api-Key", "x_bf_api_key_id": "X-Bf-Api-Key-Id"}) {
			probe := func(value string) object {
				id := "ct11-" + name + "-" + value
				answer := s.Send(t, eChat(id, map[string]string{header: value})).Answer()
				answer["upstream"] = len(s.Mock.Requests(t, id))
				return answer
			}
			r.Equal(name+"_selects_the_stored_key", object{
				"mock-upstream-key": object{"status": 200, "upstream": 1},
				"unknown-key":       object{"status": 400, "type": "no_key_supports_model", "error_type": "caller_model_not_available", "upstream": 0},
			}, object{"mock-upstream-key": probe("mock-upstream-key"), "unknown-key": probe("unknown-key")})
		}

		// Attribution and correlation: all of it is written into the log row.
		id := harness.NewID()
		sent = s.Send(t, harness.Request{ID: id, Body: harness.ChatBody(mockupstream.Directive{ID: "ct11-log"}), Header: map[string]string{
			"X-Bf-Lh-Extra": "lh", "X-Bf-Dim-Purpose": "dim", "X-Bf-Session-Id": "session-1", "Baggage": "session-id=parent-1",
			"User-Agent": "dev-only-agent", "Traceparent": "00-0123456789abcdef0123456789abcdef-0123456789abcdef-01",
		}})
		row = admin.Log(t, id, sent.SentAt)
		r.Equal("caller_headers_written_to_the_log_row", object{"extra": "lh", "purpose": "dim", "session_id": "session-1", "parent_request_id": "parent-1", "user_agent": "dev-only-agent"},
			object{"extra": row.Get("metadata.extra"), "purpose": row.Get("metadata.purpose"), "session_id": row.Get("session_id"),
				"parent_request_id": row.Get("parent_request_id"), "user_agent": row.Get("user_agent")})
		// The tools whose session headers Bifrost knows send them without being asked.
		sessions, own := object{}, object{}
		for _, name := range []string{"X-Claude-Code-Session-Id", "X-Session-Id", "Session-Id", "Thread-Id"} {
			sent := s.Send(t, eChat("ct11-session", map[string]string{name: "tool-session"}))
			sessions[name], own[name] = admin.Log(t, sent.ID, sent.SentAt).Get("session_id"), "tool-session"
		}
		r.Equal("session_headers_of_coding_tools_are_written_to_the_log_row", own, sessions)
		r.Equal("caller_trace_id_becomes_the_trace_id", "0123456789abcdef0123456789abcdef", sent.Header.Get("X-Bifrost-Trace-Id"))
		r.Equal("x_request_id_becomes_the_log_id", object{"row": true, "echo": true}, object{"row": row.Get("id") == id, "echo": sent.Header.Get("X-Bifrost-Request-Id") == id})

		// Switched off by the template: raw bytes and content storage.
		sent = s.Send(t, eChat("ct11-raw", eRawHeaders))
		r.Equal("raw_and_storage_overrides_are_ignored", eRaw(false), eRawSeen(sent, admin.Log(t, sent.ID, sent.SentAt)))
		for range 2 {
			s.Send(t, eChat("ct11-cache", map[string]string{"X-Bf-Cache-Key": "dev-only", "X-Bf-Cache-Ttl": "60s", "X-Bf-Cache-Type": "direct"}))
		}
		r.Equal("cache_headers_have_no_effect_without_the_cache_plugin", 2, len(s.Mock.Requests(t, "ct11-cache")))
		r.Equal("x_bf_async_has_no_effect_on_v1", object{"status": 200, "object": "chat.completion"}, func() object {
			got := s.Send(t, eChat("ct11-async", map[string]string{"X-Bf-Async": "true"}))
			return object{"status": got.Status, "object": got.Get("object")}
		}())
		async := s.Send(t, harness.Request{Path: "/v1/async/chat/completions", Body: harness.ChatBody(mockupstream.Directive{ID: "ct11-async-route"})})
		r.Observe("async_inference_route", object{"status": async.Status, "job_status": async.Get("status")})

		// The body field fallbacks makes Bifrost call a second provider by itself.
		fallback := func(id string, fallbacks any) object {
			body := harness.ChatBody(mockupstream.Directive{ID: id, Status: 400, Steps: nil})
			if fallbacks != nil {
				body["fallbacks"] = fallbacks
			}
			got := s.Send(t, harness.Request{Body: body})
			models := []string{}
			for _, record := range s.Mock.Requests(t, id) {
				var sent struct{ Model string }
				if err := json.Unmarshal([]byte(record.Body), &sent); err != nil {
					t.Error(err)
				}
				models = append(models, sent.Model)
			}
			return object{"status": got.Status, "upstream_models": models}
		}
		r.Equal("fallbacks_calls_a_second_provider", object{"status": 400, "upstream_models": []string{"mock-chat-1", "mock-chat-2"}}, fallback("ct11-fallbacks", []string{eSecondModel}))
		r.Control("no_second_provider_without_fallbacks", len(fallback("ct11-no-fallbacks", nil)["upstream_models"].([]string)) == 1,
			"one upstream request", fallback("ct11-no-fallbacks-2", nil))

		// Not named in BF-55. Extra body fields are dropped unless a header lets them through.
		extra := func(id string, header map[string]string) []string {
			req := eChat(id, header)
			req.Body.(object)["unknown_field"] = "x"
			req.Body.(object)["extra_params"] = object{"nested_field": "y"}
			s.Send(t, req)
			var body object
			if err := json.Unmarshal([]byte(eUpstream(t, s, id).Body), &body); err != nil {
				t.Fatal(err)
			}
			return eKeys(body)
		}
		r.Equal("unknown_body_fields_are_dropped", []string{"max_completion_tokens", "messages", "model"}, extra("ct11-extra", nil))
		r.Observe("unlisted_header_x_bf_passthrough_extra_params_forwards_body_fields",
			extra("ct11-extra-on", map[string]string{"X-Bf-Passthrough-Extra-Params": "true"}))
	})

	t.Run("switches on", func(t *testing.T) {
		t.Parallel()
		// Shows that the refusals above come from the template and could be otherwise.
		s := harness.New(t, harness.Options{Patch: append(slices.Clone(builtIn),
			harness.Replace("/client/allow_direct_keys", true),
			harness.Replace("/client/allow_per_request_raw_override", true),
			harness.Replace("/client/allow_per_request_content_storage_override", true),
		)})
		header := map[string]string{"X-Bf-Direct-Key": "true", "Authorization": "Bearer dev-only-direct"}
		s.Send(t, eChat("ct11-direct", header))
		auth := eUpstream(t, s, "ct11-direct").Headers.Get("Authorization")
		r.Control("direct_key_is_used_when_allowed", auth == "Bearer dev-only-direct", "the caller's key reaches the upstream", auth)
		header["X-Bf-Vk"] = ""
		r.Observe("direct_key_without_virtual_key_when_allowed", s.Send(t, eChat("ct11-direct-alone", header)).Answer())
		sent := s.Send(t, eChat("ct11-raw", eRawHeaders))
		seen := eRawSeen(sent, s.Admin(t).Log(t, sent.ID, sent.SentAt))
		r.Control("raw_and_storage_overrides_work_when_allowed", fmt.Sprint(seen) == fmt.Sprint(eRaw(true)), "raw bytes in the response, content in the log", seen)
	})
}

var eRawHeaders = map[string]string{
	"X-Bf-Send-Back-Raw-Request": "true", "X-Bf-Send-Back-Raw-Response": "true",
	"X-Bf-Store-Raw-Request-Response": "true", "X-Bf-Disable-Content-Logging": "false",
}

func eRaw(present bool) object {
	return object{"response_raw_request": present, "response_raw_response": present, "log_raw_request": present, "log_content": present}
}

func eRawSeen(resp *harness.Response, row harness.LogRow) object {
	raw, _ := row.Get("raw_request").(string)
	return object{"response_raw_request": resp.Get("extra_fields.raw_request") != nil, "response_raw_response": resp.Get("extra_fields.raw_response") != nil,
		"log_raw_request": raw != "", "log_content": row.Get("input_history") != nil}
}

// TestE_CT14_Passthrough: with an empty allowed_routes no passthrough route of any
// configured provider forwards anything.
func TestE_CT14_Passthrough(t *testing.T) {
	t.Parallel()
	r := harness.Record(t, "CT-14")
	builtIns := map[string]string{"openai": "gpt-mock", "anthropic": "claude-mock", "gemini": "gemini-mock", "elevenlabs": "eleven-mock", "runware": "runware-mock"}
	// Any model, so that only the route policy can refuse.
	anyModel := func() []harness.PatchOp {
		patch := eBuiltIns(builtIns)
		for i := range len(builtIns) + 1 {
			patch = append(patch, harness.Replace(fmt.Sprintf("/governance/virtual_keys/0/provider_configs/%d/allowed_models", i), []string{"*"}))
		}
		return patch
	}
	const chat = "/v1/chat/completions"
	routes := map[string]harness.Request{
		"openai_chat":       {Path: "/openai_passthrough" + chat, Body: object{"model": "gpt-mock", "messages": []any{}}},
		"openai_files":      {Method: http.MethodGet, Path: "/openai_passthrough/v1/files"},
		"openai_unknown":    {Path: "/openai_passthrough/v1/anything", Body: object{}},
		"anthropic_message": {Path: "/anthropic_passthrough/v1/messages", Body: object{"model": "claude-mock", "messages": []any{}}},
		"anthropic_files":   {Method: http.MethodGet, Path: "/anthropic_passthrough/v1/files"},
		"gemini_generate":   {Path: "/genai_passthrough/v1beta/models/gemini-mock:generateContent", Body: object{"contents": []any{}}},
		"gemini_files":      {Method: http.MethodGet, Path: "/genai_passthrough/v1beta/files"},
		"elevenlabs_voices": {Method: http.MethodGet, Path: "/elevenlabs_passthrough/v1/voices"},
		"runware":           {Path: "/runware_passthrough/v1", Body: []any{}},
		"custom_provider":   {Path: "/openai_passthrough" + chat, Header: map[string]string{"X-Model-Provider": "mock-upstream"}, Body: object{"model": "mock-chat-1", "messages": []any{}}},
	}
	chatGPT := map[string]harness.Request{
		"codex_models":    {Method: http.MethodGet, Path: "/chatgpt_passthrough/backend-api/codex/models"},
		"codex_responses": {Path: "/chatgpt_passthrough/backend-api/codex/responses", Body: object{"model": "gpt-mock", "input": "Hello"}},
	}
	probe := func(t *testing.T, s *harness.Stack, req harness.Request) object {
		t.Helper()
		before := len(s.Mock.Requests(t, ""))
		got := s.Send(t, req)
		seen := got.Answer()
		if code := got.Get("error.code"); code != nil {
			seen["code"] = code
		}
		seen["upstream"] = len(s.Mock.Requests(t, "")) - before
		return seen
	}

	t.Run("built-in providers", func(t *testing.T) {
		t.Parallel()
		s := harness.New(t, harness.Options{Patch: anyModel()})
		for name, req := range aInOrder(routes) {
			seen := probe(t, s, req)
			r.Expect("refused_"+name, seen["status"] == 403 && seen["upstream"] == 0, "403 and no upstream request", seen)
		}
		// The ChatGPT routes use the provider openai with a fixed URL outside.
		attempts, refused := object{}, true
		for name, req := range chatGPT {
			got := s.Send(t, req)
			attempts[name] = object{"status": got.Status, "error.type": got.Get("error.type"), "names_the_vendor_host": strings.Contains(string(got.Body), "chatgpt.com"),
				"key": got.Get("extra_fields.routing_info.key")}
			refused = refused && got.Status == 403
		}
		r.Expect("refused_chatgpt", refused, "403 without an attempt to reach another host", attempts)

		// Native routes are not passthrough: the empty block does not close them.
		r.Observe("native_openai_files_route_with_passthrough_closed", probe(t, s, harness.Request{Method: http.MethodGet, Path: "/openai/v1/files"}))
		r.Observe("native_v1_files_route_with_passthrough_closed", probe(t, s, harness.Request{Method: http.MethodGet, Path: "/v1/files?provider=openai"}))
		r.Observe("native_anthropic_files_route_with_passthrough_closed", probe(t, s, harness.Request{Method: http.MethodGet, Path: "/anthropic/v1/files"}))
		r.Observe("native_openai_chat_route_with_passthrough_closed", probe(t, s, harness.Request{Path: "/openai" + chat, Body: object{"model": "openai/gpt-mock", "messages": []any{object{"role": "user", "content": "Hello"}}}}))

		// A route that lists objects is refused by the ownership rule of virtual keys
		// before the route policy is asked. Without that rule, the policy decides.
		unowned := harness.Add("/client/enforce_vk_object_ownership", false)
		s.Reconfigure(t, harness.Options{Patch: append(anyModel(), unowned)})
		for _, name := range []string{"openai_files", "anthropic_files", "gemini_files"} {
			seen := probe(t, s, routes[name])
			r.Expect("refused_by_the_route_policy_alone_"+name, seen["code"] == "passthrough_route_not_allowed" && seen["upstream"] == 0,
				"passthrough_route_not_allowed and no upstream request", seen)
		}

		// Without the block, a built-in provider forwards and a custom one does not.
		patch := append(anyModel(), unowned)
		for name := range aInOrder(builtIns) {
			patch = append(patch, harness.Remove("/providers/"+name+"/passthrough"))
		}
		s.Reconfigure(t, harness.Options{Patch: append(patch, harness.Remove("/providers/mock-upstream/passthrough"))})
		for name, req := range aInOrder(routes) {
			seen := probe(t, s, req)
			if name == "custom_provider" {
				r.Equal("custom_provider_without_a_block_forwards_nothing", object{"status": 403, "upstream": 0}, object{"status": seen["status"], "upstream": seen["upstream"]})
				continue
			}
			r.Control("forwarded_without_the_block_"+name, seen["upstream"] == 1, "one upstream request", seen)
		}
	})

	t.Run("template", func(t *testing.T) {
		t.Parallel()
		// The committed template declares only a custom provider.
		s := harness.Base(t)
		want, seen := object{}, object{}
		for _, requests := range []map[string]harness.Request{routes, chatGPT} {
			for name, req := range requests {
				want[name], seen[name] = 400, s.Send(t, req).Status
			}
		}
		want["custom_provider"] = 403
		r.Equal("template_refuses_every_passthrough_route", want, seen)
	})
}

// eFind returns, for each text, the tables and materialized views of Bifrost's
// database that hold it in any column.
func eFind(t *testing.T, s *harness.Stack, texts ...string) map[string][]string {
	t.Helper()
	const query = `SELECT text, relname FROM unnest($1::text[]) AS text, pg_class
		WHERE relnamespace = 'public'::regnamespace AND relkind IN ('r', 'm') AND
			(xpath('/row/n/text()', query_to_xml(format('SELECT count(*) AS n FROM %I t WHERE strpos(t::text, %L) > 0', relname, text), false, true, '')))[1]::text <> '0'
		ORDER BY 1, 2`
	found := map[string][]string{}
	for _, text := range texts {
		found[text] = []string{}
	}
	for _, row := range s.QueryStrings(t, query, texts) {
		found[row[0]] = append(found[row[0]], row[1])
	}
	return found
}

// TestE_CT22_Privacy: with content logging disabled the log row has the figures and
// the labels, and no text of the request or the answer is stored anywhere.
func TestE_CT22_Privacy(t *testing.T) {
	t.Parallel()
	r := harness.Record(t, "CT-22")
	const word = "zebrafish" // In every prompt, and nowhere else.

	// run sends one request of each kind and returns their finished log rows.
	run := func(t *testing.T, s *harness.Stack, prefix string) (rows map[string]harness.LogRow, answers map[string]string) {
		t.Helper()
		admin := s.Admin(t)
		rows, answers = map[string]harness.LogRow{}, map[string]string{}
		prompt := func(kind string, d mockupstream.Directive) object {
			d.ID = prefix + kind
			body := harness.ChatBody(d)
			body["messages"] = []any{object{"role": "system", "content": word + "-system"}, object{"role": "user", "content": word + "-" + kind + " " + d.String()}}
			return body
		}
		stream := func(body object) object { body["stream"] = true; return body }
		embedding := harness.EmbeddingBody(mockupstream.Directive{ID: prefix + "embedding"})
		embedding["input"] = word + "-embedding " + mockupstream.Directive{ID: prefix + "embedding"}.String()
		tool := prompt("tool", mockupstream.Directive{ToolCall: &mockupstream.ToolCall{Name: "find_" + word, Arguments: `{"q":"` + word + `-arguments"}`}})
		tool["tools"] = []any{object{"type": "function", "function": object{"name": "find_" + word, "description": word + "-description", "parameters": object{"type": "object"}}}}
		p, c, cached, reasoning := int64(1000), int64(80), int64(300), int64(50)
		usage := mockupstream.Usage{Prompt: &p, Completion: &c, Cached: &cached, Reasoning: &reasoning}
		requests := map[string]harness.Request{
			"chat":         {Body: prompt("chat", mockupstream.Directive{Usage: &usage})},
			"stream":       {Body: stream(prompt("stream", mockupstream.Directive{Usage: &usage}))},
			"embedding":    {Path: "/v1/embeddings", Body: embedding},
			"purpose":      {Purpose: "probe", Body: prompt("purpose", mockupstream.Directive{})},
			"error":        {Body: prompt("error", mockupstream.Directive{Status: 400})},
			"quoted_error": {Body: prompt("quoted_error", mockupstream.Directive{Status: 400, ErrorMessage: "Invalid value: '" + word + "-quoted'"})},
			"tool":         {Body: tool},
		}
		sent := map[string]*harness.Response{}
		for kind, req := range aInOrder(requests) {
			sent[kind] = s.Send(t, req)
		}
		chunks, delay := 4, 0
		cancelled := s.Open(t, harness.Request{Body: stream(prompt("cancel", mockupstream.Directive{Scenario: mockupstream.Hang, HangAfterChunks: &chunks, ChunkDelayMS: &delay}))})
		for range chunks {
			if _, err := cancelled.Next(); err != nil {
				t.Fatal(err)
			}
		}
		cancelled.Close()
		for kind, resp := range aInOrder(sent) {
			rows[kind] = admin.Log(t, resp.ID, resp.SentAt)
			if text, _ := resp.Get("choices.0.message.content").(string); text != "" {
				answers[kind] = text
			}
		}
		rows["cancel"] = admin.Log(t, cancelled.ID, cancelled.SentAt)
		return rows, answers
	}

	t.Run("content logging disabled", func(t *testing.T) {
		t.Parallel()
		s := harness.New(t, harness.Options{Patch: harness.BuiltInProvider("openai", "gpt-4o")})
		rows, answers := run(t, s, "ct22-")

		chat := rows["chat"]
		for _, kind := range []string{"chat", "stream"} {
			r.Equal(kind+"_row_has_tokens_and_status", object{"status": "success", "prompt_tokens": 1000, "completion_tokens": 80, "total_tokens": 1080, "cached_tokens": 300, "reasoning_tokens": 50}, object{
				"status": rows[kind].Get("status"), "prompt_tokens": rows[kind].Get("token_usage.prompt_tokens"), "completion_tokens": rows[kind].Get("token_usage.completion_tokens"),
				"total_tokens": rows[kind].Get("token_usage.total_tokens"), "cached_tokens": rows[kind].Get("token_usage.prompt_tokens_details.cached_tokens"),
				"reasoning_tokens": rows[kind].Get("token_usage.completion_tokens_details.reasoning_tokens")})
		}
		r.Equal("chat_row_has_the_labels", []string{"org", "request"}, eKeys(chat.Get("metadata")))
		r.Equal("platform_call_row_has_the_purpose", object{"purpose": "probe"}, rows["purpose"].Get("metadata"))
		r.Observe("cost_for_the_custom_provider", chat.Get("cost"))
		priced := eChat("ct22-priced", nil)
		priced.Body.(object)["model"] = "openai/gpt-4o"
		sent := s.Send(t, priced)
		row := s.Admin(t).Log(t, sent.ID, sent.SentAt)
		cost, _ := row.Get("cost").(float64)
		prompt, _ := sent.Get("usage.prompt_tokens").(float64)
		completion, _ := sent.Get("usage.completion_tokens").(float64)
		r.Expect("row_has_the_cost_of_a_catalogue_model", cost > 0 && math.Abs(cost-(prompt*2.5e-6+completion*1e-5)) < 1e-12, "tokens times the datasheet price", cost)

		for kind, row := range aInOrder(rows) {
			fields := []string{}
			for name, value := range aInOrder(row.Row) {
				if text, err := json.Marshal(value); err == nil && strings.Contains(string(text), word) {
					fields = append(fields, name)
				}
			}
			r.Equal("no_request_text_in_the_row_of_"+kind, object{"hidden": true, "fields": []string{}}, object{"hidden": row.Get("content_hidden"), "fields": fields})
		}
		// The rows are one view of the database; the text must not be anywhere else either.
		texts, labels := []string{}, map[string]string{}
		for _, part := range []string{"system", "chat", "stream", "embedding", "purpose", "error ", "cancel", "tool", "arguments", "description"} {
			texts, labels[word+"-"+part] = append(texts, word+"-"+part), "request_"+strings.TrimSpace(part)
		}
		for _, text := range answers { // The mock gives the same answer to all.
			texts, labels[text] = append(texts, text), "answer"
		}
		places, want := object{}, object{}
		for text, tables := range eFind(t, s, texts...) {
			places[labels[text]], want[labels[text]] = tables, []string{}
		}
		r.Equal("no_text_in_any_table", want, places)
		r.Equal("no_text_in_the_container_log", false, strings.Contains(s.Bifrost.Logs(t), word))

		// The two exceptions above, wherever they are.
		exceptions := eFind(t, s, word+"-quoted", "find_"+word)
		r.Observe("tables_with_text_quoted_by_the_provider", exceptions[word+"-quoted"])
		r.Observe("tables_with_the_name_of_a_called_function", exceptions["find_"+word])

		// Core never calls this route. It shows what the switch does not cover.
		body := harness.ChatBody(mockupstream.Directive{ID: "ct22-async"})
		body["messages"] = []any{object{"role": "user", "content": word + "-async"}}
		s.Send(t, harness.Request{Path: "/v1/async/chat/completions", Body: body})
		var stored []string
		harness.Eventually(10*time.Second, func() bool {
			stored = eFind(t, s, answers["purpose"])[answers["purpose"]]
			return len(stored) > 0
		})
		r.Observe("tables_with_the_answer_of_an_async_job", stored)

		cancel := rows["cancel"]
		estimation := cancel.Get("token_usage.estimation")
		r.Equal("cancel_estimate_appears", object{"status": "cancelled", "status_code": 499., "type": "request_cancelled", "estimated": true, "completion_tokens": true},
			object{"status": cancel.Get("status"), "status_code": cancel.Get("error_details.status_code"), "type": cancel.Get("error_details.error.type"),
				"estimated": estimation != nil, "completion_tokens": cancel.Get("token_usage.completion_tokens") != nil})
		r.Observe("cancel_estimate", estimation)
	})

	t.Run("content logging enabled", func(t *testing.T) {
		t.Parallel()
		s := harness.New(t, harness.Options{Patch: []harness.PatchOp{harness.Replace("/client/disable_content_logging", false)}})
		rows, answers := run(t, s, "ct22-on-")
		places := eFind(t, s, word+"-chat", answers["chat"])
		request, answer := places[word+"-chat"], places[answers["chat"]]
		r.Control("the_search_finds_logged_content", slices.Contains(request, "logs") && slices.Contains(answer, "logs"),
			"request and answer are in the table logs", object{"hidden": rows["chat"].Get("content_hidden"), "request": request, "answer": answer})
	})
}

// eLeaves collects the leaves of a JSON value by path. The elements of an array
// share a path, and an empty object or array is a leaf.
func eLeaves(v any, prefix string, into map[string][]any) {
	switch v := v.(type) {
	case object:
		for key, value := range v {
			eLeaves(value, strings.TrimPrefix(prefix+"."+key, "."), into)
		}
		if len(v) > 0 {
			return
		}
	case []any:
		for _, value := range v {
			eLeaves(value, prefix+"[]", into)
		}
		if len(v) > 0 {
			return
		}
	}
	into[prefix] = append(into[prefix], v)
}

// eCustomerFields are the fields that a customer may see according to
// docs/API_SPECIFICATION.md. Everything else has to be dropped by Core.
var eCustomerFields = []string{
	"id", "object", "created", "model",
	"choices[].index", "choices[].finish_reason",
	"choices[].message.role", "choices[].message.content", "choices[].message.refusal",
	"choices[].message.tool_calls[].id", "choices[].message.tool_calls[].type",
	"choices[].message.tool_calls[].function.name", "choices[].message.tool_calls[].function.arguments",
	"choices[].delta.role", "choices[].delta.content", "choices[].delta.refusal",
	"data[].object", "data[].index", "data[].embedding[]",
	"usage.prompt_tokens", "usage.completion_tokens", "usage.total_tokens",
	"usage.prompt_tokens_details.cached_tokens", "usage.completion_tokens_details.reasoning_tokens",
}

// eForCustomers also accepts the empty form of an object or array that holds an allowed field.
func eForCustomers(path string) bool {
	return slices.ContainsFunc(eCustomerFields, func(allowed string) bool {
		return path == allowed || strings.HasPrefix(allowed, path+".") || strings.HasPrefix(allowed, path+"[")
	})
}

// eSurface returns the leaves of an answer; those of a stream are taken together.
func eSurface(t *testing.T, resp *harness.Response) map[string][]any {
	t.Helper()
	documents := []string{string(resp.Body)}
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		documents = nil
		for line := range strings.Lines(string(resp.Body)) {
			if data, ok := strings.CutPrefix(strings.TrimSpace(line), "data: "); ok && data != "[DONE]" {
				documents = append(documents, data)
			}
		}
	}
	leaves := map[string][]any{}
	for _, document := range documents {
		var v any
		if err := json.Unmarshal([]byte(document), &v); err != nil {
			t.Fatalf("%q: %v", document, err)
		}
		eLeaves(v, "", leaves)
	}
	return leaves
}

// The headers of v2.9.2 on /v1.
var (
	eServerHeaders = []string{"Content-Security-Policy", "Content-Type", "Date", "Permissions-Policy", "Referrer-Policy", "Server",
		"X-Content-Type-Options", "X-Frame-Options", "X-Request-Id"}
	eGatewayHeaders = []string{"X-Bifrost-Original-Model", "X-Bifrost-Provider", "X-Bifrost-Request-Id", "X-Bifrost-Request-Type",
		"X-Bifrost-Resolved-Model", "X-Bifrost-Trace-Id"}
	eRoutingHeaders = []string{"X-Bifrost-Routing-Info-Key", "X-Bifrost-Routing-Info-Model", "X-Bifrost-Routing-Info-Provider",
		"X-Bifrost-Routing-Info-Requested-Model", "X-Bifrost-Routing-Info-Requested-Provider"}
	eLatencyHeader = []string{"X-Bifrost-Upstream-Latency-Ms"}
	eUnaryHeaders  = []string{"Content-Length"}
	eStreamHeaders = []string{"Cache-Control", "Connection"}
	// Those of the scripted provider answer that come through.
	eProviderHeaders = []string{"Cf-Ray", "Openai-Organization", "Openai-Processing-Ms", "X-Custom", "X-Ratelimit-Remaining-Tokens"}
)

// The fields of v2.9.2 on /v1 that are not for customers.
var (
	eExtraFields = []string{"extra_fields.latency", "extra_fields.original_model_requested", "extra_fields.provider",
		"extra_fields.request_type", "extra_fields.resolved_model_used"}
	eRoutingFields = []string{"extra_fields.routing_info.key", "extra_fields.routing_info.model", "extra_fields.routing_info.provider",
		"extra_fields.routing_info.requested_model", "extra_fields.routing_info.requested_provider"}
	eSuccessFields = []string{"extra_fields.chunk_index", "extra_fields.upstream_latency"}
	eHeaderFields  = []string{"extra_fields.provider_response_headers.Cf-Ray", "extra_fields.provider_response_headers.Openai-Organization",
		"extra_fields.provider_response_headers.Openai-Processing-Ms", "extra_fields.provider_response_headers.X-Bifrost-Forged",
		"extra_fields.provider_response_headers.X-Bifrost-Provider", "extra_fields.provider_response_headers.X-Custom",
		"extra_fields.provider_response_headers.X-Ratelimit-Remaining-Tokens", "extra_fields.provider_response_headers.X-Request-Id"}
	// Of a chat answer. Without provider data they are null, "" and 0.
	eCostField     = []string{"usage.cost.total_cost"}
	eChatFields    = []string{"choices[].logprobs", "system_fingerprint"}
	eCacheField    = []string{"usage.prompt_tokens_details.cache_write_tokens"}
	eErrorFields   = []string{"error.message", "error.type", "is_bifrost_error", "status_code"}
	eCodeField     = []string{"error.code"}
	eRefusalFields = []string{"error.message", "extra_fields.error_type", "extra_fields.original_model_requested", "extra_fields.provider",
		"extra_fields.request_type", "extra_fields.resolved_model_used", "extra_fields.routing_info", "is_bifrost_error", "status_code", "type"}
)

// TestE_CT23_ResponseSurface enumerates what Bifrost adds to an answer, against the
// fields a customer may see. A header or field that is new in another version fails
// the test. Core's encoder itself is tested in apps/core.
func TestE_CT23_ResponseSurface(t *testing.T) {
	t.Parallel()
	r := harness.Record(t, "CT-23")
	marked := map[string]string{
		"X-Request-Id": "marker-id", "Openai-Organization": "marker-org", "Openai-Processing-Ms": "marker-ms", "X-Ratelimit-Remaining-Tokens": "marker-limit",
		"Cf-Ray": "marker-ray", "X-Custom": "marker-custom", "Set-Cookie": "a=marker", "Server": "marker-server", "X-Bifrost-Provider": "marker-forged", "X-Bifrost-Forged": "marker-forged",
	}
	cost := 0.5
	ms := 20 // Bifrost leaves a latency of 0 ms out.
	failing := mockupstream.Directive{ID: "ct23-error", Status: 429, Headers: marked, FirstByteDelayMS: &ms}
	broken := mockupstream.Directive{ID: "ct23-midstream", Scenario: mockupstream.MidstreamError, Headers: marked, FirstByteDelayMS: &ms, ChunkDelayMS: &ms}
	good := func(id string) mockupstream.Directive {
		return mockupstream.Directive{ID: id, Headers: marked, UsageCost: &cost, FirstByteDelayMS: &ms, ChunkDelayMS: &ms}
	}
	refused := harness.ChatBody(mockupstream.Directive{ID: "ct23-refused"})
	refused["model"] = "mock-upstream/other"
	called := good("ct23-tool-call")
	called.ToolCall = &mockupstream.ToolCall{Name: "lookup", Arguments: "{}"}
	kinds := map[string]struct {
		request         harness.Request
		headers, fields []string
	}{
		"chat": {harness.Request{Body: harness.ChatBody(good("ct23-chat"))},
			slices.Concat(eServerHeaders, eGatewayHeaders, eRoutingHeaders, eLatencyHeader, eUnaryHeaders, eProviderHeaders),
			slices.Concat(eExtraFields, eRoutingFields, eSuccessFields, eHeaderFields, eChatFields, eCacheField, eCostField)},
		"tool_call": {harness.Request{Body: harness.ChatBody(called)},
			slices.Concat(eServerHeaders, eGatewayHeaders, eRoutingHeaders, eLatencyHeader, eUnaryHeaders, eProviderHeaders),
			// OpenAI has this index in streams only.
			append(slices.Concat(eExtraFields, eRoutingFields, eSuccessFields, eHeaderFields, eChatFields, eCacheField, eCostField),
				"choices[].message.tool_calls[].index")},
		"stream": {harness.Request{Body: harness.StreamBody(good("ct23-stream"))},
			slices.Concat(eServerHeaders, eGatewayHeaders, eRoutingHeaders, eLatencyHeader, eStreamHeaders, eProviderHeaders),
			slices.Concat(eExtraFields, eRoutingFields, eSuccessFields, eChatFields, eCacheField, eCostField)},
		"embedding": {harness.Request{Path: "/v1/embeddings", Body: harness.EmbeddingBody(good("ct23-embedding"))},
			slices.Concat(eServerHeaders, eGatewayHeaders, eRoutingHeaders, eLatencyHeader, eUnaryHeaders, eProviderHeaders),
			slices.Concat(eExtraFields, eRoutingFields, eSuccessFields, eHeaderFields, eCostField)},
		"upstream_error": {harness.Request{Body: harness.ChatBody(failing)},
			slices.Concat(eServerHeaders, eGatewayHeaders, eRoutingHeaders, eUnaryHeaders, eProviderHeaders),
			slices.Concat(eExtraFields, eRoutingFields, eErrorFields, eCodeField)},
		"midstream_error": {harness.Request{Body: harness.StreamBody(broken)},
			slices.Concat(eServerHeaders, eGatewayHeaders, eRoutingHeaders, eLatencyHeader, eStreamHeaders, eProviderHeaders),
			slices.Concat(eExtraFields, eRoutingFields, eSuccessFields[:1], eChatFields, eErrorFields)},
		"refusal": {harness.Request{Body: refused},
			slices.Concat(eServerHeaders, eGatewayHeaders, eUnaryHeaders),
			eRefusalFields},
	}
	sort := func(list []string) []string { return slices.Sorted(slices.Values(list)) }

	s := harness.New(t, harness.Options{})
	for name, kind := range aInOrder(kinds) {
		resp := s.Send(t, kind.request)
		r.Equal("headers_of_"+name, sort(kind.headers), slices.Sorted(maps.Keys(resp.Header)))
		surface := eSurface(t, resp)
		fields, kept := []string{}, []any{}
		for path, values := range aInOrder(surface) {
			switch {
			case !eForCustomers(path):
				fields = append(fields, path)
			case path != "id" && path != "model": // Core writes its own values here.
				kept = append(kept, values...)
			}
		}
		r.Equal("fields_to_drop_of_"+name, sort(kind.fields), fields)

		// What is left says nothing about the gateway, the provider or the cost.
		tells := func(text string) []string {
			found := []string{}
			for _, mark := range []string{"marker", "mock-upstream", "mock-chat", "mock-embed", "0.5"} {
				if strings.Contains(text, mark) {
					found = append(found, mark)
				}
			}
			return found
		}
		text, err := json.Marshal(kept)
		if err != nil {
			t.Fatal(err)
		}
		r.Equal("fields_that_stay_of_"+name+"_tell_nothing", []string{}, tells(string(text)))
		if name == "chat" {
			r.Control("the_markers_are_in_the_answer", len(tells(string(resp.Body))) >= 4, "found before the fields are dropped", tells(string(resp.Body)))
			r.Equal("upstream_cost_is_passed_through", object{"total_cost": 0.5}, resp.Get("usage.cost"))
			r.Observe("x_request_id_header_is_the_one_of_the_provider", object{"x-request-id": resp.Header.Get("X-Request-Id"),
				"x-bifrost-request-id_is_the_one_sent": resp.Header.Get("X-Bifrost-Request-Id") == resp.ID})
			row := s.Admin(t).Log(t, resp.ID, resp.SentAt)
			r.Equal("logged_cost_ignores_the_upstream_cost", nil, row.Get("cost"))
		}
	}

	// Another configuration has another surface, and the enumeration sees it.
	s.Reconfigure(t, harness.Options{Patch: []harness.PatchOp{
		harness.Replace("/client/extra_fields_placement", "headers"),
		harness.Replace("/providers/mock-upstream/ignore_provider_cost", false),
	}})
	resp := s.Send(t, kinds["chat"].request)
	fields := []string{}
	for path := range aInOrder(eSurface(t, resp)) {
		if !eForCustomers(path) {
			fields = append(fields, path)
		}
	}
	var headers []string
	for _, name := range slices.Sorted(maps.Keys(resp.Header)) {
		if !slices.Contains(kinds["chat"].headers, name) {
			headers = append(headers, name)
		}
	}
	r.Control("another_placement_changes_the_surface", !slices.Contains(fields, "extra_fields.provider") && len(headers) > 0,
		"no extra_fields in the body, more headers", object{"fields_to_drop": fields, "more_headers": headers})
	row := s.Admin(t).Log(t, resp.ID, resp.SentAt)
	r.Control("upstream_cost_is_logged_unless_ignored", row.Get("cost") == 0.5, "the cost of the upstream", row.Get("cost"))
}

// TestE_CT28_SecretsAtRest: with the encryption key set, no secret is readable in
// Bifrost's database, whether it came from the environment, the file or the API.
func TestE_CT28_SecretsAtRest(t *testing.T) {
	t.Parallel()
	r := harness.Record(t, "CT-28")
	const literalVK, literalKey, addedKey = "sk-bf-dev-only-literal", "dev-only-literal-provider-key", "dev-only-added-provider-key"
	literals := []harness.PatchOp{
		harness.Replace("/governance/virtual_keys/0/value", literalVK),
		harness.Replace("/providers/mock-upstream/keys/0/value", literalKey),
	}
	columns := func(t *testing.T, s *harness.Stack, secrets map[string]string) object {
		t.Helper()
		out := object{}
		for name, query := range map[string]string{
			"virtual_key":  "SELECT value, encryption_status FROM governance_virtual_keys WHERE id = 'managed-default'",
			"provider_key": "SELECT value, encryption_status FROM config_keys WHERE key_id = 'mock-upstream-key'",
		} {
			rows := s.QueryStrings(t, query)
			if len(rows) != 1 {
				t.Fatalf("%s: %d rows", name, len(rows))
			}
			form := "neither"
			switch value := rows[0][0]; {
			case value == secrets[name]:
				form = "plaintext"
			case strings.HasPrefix(value, "env."):
				form = "reference"
			case value != "" && !strings.Contains(value, secrets[name]):
				form = "ciphertext"
			}
			out[name] = object{"value": form, "status": rows[0][1]}
		}
		return out
	}
	// places names the tables that hold a secret in plaintext.
	places := func(t *testing.T, s *harness.Stack, secrets map[string]string) (found, none object) {
		t.Helper()
		found, none = object{}, object{}
		tables := eFind(t, s, slices.Collect(maps.Values(secrets))...)
		for name, secret := range secrets {
			found[name], none[name] = tables[secret], []string{}
		}
		return found, none
	}
	session := func(t *testing.T, s *harness.Stack) string {
		t.Helper()
		_, resp := s.Login(t, s.Env("BIFROST_ADMIN_USERNAME"), s.Env("BIFROST_ADMIN_PASSWORD"))
		token := (&http.Response{Header: resp.Header}).Cookies()[0].Value
		if token == "" {
			t.Fatal("no session token")
		}
		return token
	}

	t.Run("encryption key set", func(t *testing.T) {
		t.Parallel()
		s := harness.New(t, harness.Options{})
		s.Send(t, eChat("ct28-template", nil))
		secrets := map[string]string{"session_token": session(t, s)}
		for _, name := range []string{"BIFROST_VK_MANAGED_DEFAULT", "MOCK_UPSTREAM_API_KEY", "BIFROST_ADMIN_PASSWORD", "BIFROST_SETUP_TOKEN", "BIFROST_DB_PASSWORD", "BIFROST_ENCRYPTION_KEY"} {
			secrets[name] = s.Env(name)
		}
		found, none := places(t, s, secrets)
		r.Equal("no_secret_of_the_template_in_plaintext", none, found)
		r.Equal("columns_with_env_references", object{
			"virtual_key": object{"value": "reference", "status": "encrypted"}, "provider_key": object{"value": "reference", "status": "encrypted"},
		}, columns(t, s, map[string]string{"virtual_key": s.VirtualKey(), "provider_key": s.Env("MOCK_UPSTREAM_API_KEY")}))
		hash := s.QueryStrings(t, "SELECT (value_hash = encode(sha256($1::text::bytea), 'hex'))::text FROM governance_virtual_keys WHERE id = 'managed-default'", s.VirtualKey())
		r.Observe("virtual_key_hash_is_an_unsalted_sha256", hash[0][0] == "true")

		// Values that Bifrost has to store itself.
		s.Reconfigure(t, harness.Options{Patch: literals})
		admin := s.Admin(t)
		added := admin.Do(t, http.MethodPost, "/api/providers/mock-upstream/keys", object{"name": "added", "value": addedKey, "models": []string{"mock-chat-1"}, "weight": 1})
		r.Observe("provider_key_added_through_the_api", added.Status)
		rotated := admin.Do(t, http.MethodPost, "/api/governance/virtual-keys/managed-default/rotate", object{})
		value, _ := rotated.Get("virtual_key.value").(string)
		if !strings.HasPrefix(value, "sk-bf-") {
			t.Fatalf("rotation: status %d", rotated.Status)
		}
		found, none = places(t, s, map[string]string{"virtual_key": literalVK, "provider_key": literalKey, "added_provider_key": addedKey, "rotated_virtual_key": value, "session_token": session(t, s)})
		r.Equal("no_stored_secret_in_plaintext", none, found)
		r.Equal("columns_with_stored_values", object{
			"virtual_key": object{"value": "ciphertext", "status": "encrypted"}, "provider_key": object{"value": "ciphertext", "status": "encrypted"},
		}, columns(t, s, map[string]string{"virtual_key": value, "provider_key": literalKey}))
		r.Equal("the_encrypted_values_work", 200, s.Send(t, eChat("ct28-literal", map[string]string{"X-Bf-Vk": value})).Status)
		r.Equal("the_encrypted_provider_key_reaches_the_upstream", true, slices.Contains([]string{"Bearer " + literalKey, "Bearer " + addedKey},
			eUpstream(t, s, "ct28-literal").Headers.Get("Authorization")))

		boot := s.ReconfigureUnchecked(t, harness.Options{Patch: literals, Env: map[string]string{"BIFROST_ENCRYPTION_KEY": "dev-only-other-encryption-key"}})
		r.Observe("start_with_another_encryption_key_on_the_same_database", aBoot(boot))
	})

	t.Run("no encryption key", func(t *testing.T) {
		t.Parallel()
		s := harness.New(t, harness.Options{EmptyDatabase: true, Patch: literals, UnsetEnv: []string{"BIFROST_ENCRYPTION_KEY"}})
		found, _ := places(t, s, map[string]string{"virtual_key": literalVK, "provider_key": literalKey, "session_token": session(t, s)})
		r.Control("without_the_key_the_search_finds_the_secrets", len(found["virtual_key"].([]string)) > 0 && len(found["provider_key"].([]string)) > 0,
			"both values are in the database", object{"tables": found, "columns": columns(t, s, map[string]string{"virtual_key": literalVK, "provider_key": literalKey})})
	})
}
