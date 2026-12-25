//go:build contract

package contract

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rtlbd/bdrouter/tests/contract/harness"
	mockupstream "github.com/rtlbd/bdrouter/tests/mock-upstream"
)

const (
	cNetwork = "/providers/mock-upstream/network_config/"
	cKeys    = "/providers/mock-upstream/keys"
)

// cUpstreamStatuses are the statuses a provider answers with in these tests.
var cUpstreamStatuses = []int{400, 401, 402, 403, 404, 409, 413, 422, 429, 500, 502, 503, 504, 529}

func cStatus(status int) mockupstream.Directive {
	return mockupstream.Directive{Scenario: mockupstream.Error, Status: status}
}

// cChat is a chat request, streamed or not, that is recorded upstream under id.
func cChat(id string, stream bool, d mockupstream.Directive) harness.Request {
	d.ID = id
	body := harness.ChatBody(d)
	if stream {
		body["stream"] = true
	}
	return harness.Request{Body: body}
}

func cModel(req harness.Request, model string) harness.Request {
	req.Body.(object)["model"] = model
	return req
}

// cResult is what the caller gets, reduced to what an adapter would look at.
type cResult struct {
	*harness.Response
	Chunks   int  // Stream events with output text.
	Comments int  // Heartbeats.
	Done     bool // The stream ended with [DONE].
	Clean    bool // The response ended in an orderly way.
	Usage    any  // Of a success, from the body or from the last event that has it.
	Failure  *cFailure
}

// cFailure holds the fields of an error, from the body of an answer or from an
// event of a stream. A field that is absent is null.
type cFailure struct {
	StatusCode any `json:"status_code"`
	Type       any `json:"type"`
	NestedType any `json:"error.type"`
	Code       any `json:"error.code"`
	IsBifrost  any `json:"is_bifrost_error"`
	ErrorType  any `json:"extra_fields.error_type"`

	message, detail, billedUsage any
}

func cFailureOf(data []byte) *cFailure {
	var v object
	if json.Unmarshal(data, &v) != nil || v["error"] == nil {
		return nil
	}
	get := func(path string) any { return harness.Lookup(v, path) }
	return &cFailure{
		StatusCode: get("status_code"), Type: get("type"), NestedType: get("error.type"), Code: get("error.code"),
		IsBifrost: get("is_bifrost_error"), ErrorType: get("extra_fields.error_type"),
		message: get("error.message"), detail: get("error.error"), billedUsage: get("extra_fields.billed_usage"),
	}
}

// cSend sends a request and waits for the whole answer, for as long as Core would.
func cSend(t *testing.T, s *harness.Stack, req harness.Request) cResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), cCoreMaxDuration)
	defer cancel()
	resp, err := s.TrySend(ctx, req)
	if resp == nil {
		t.Fatalf("request to Bifrost: %v", err)
	}
	result := cResult{Response: resp, Clean: err == nil}
	if !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		result.Usage, result.Failure = resp.Get("usage"), cFailureOf(resp.Body)
		return result
	}
	for line := range strings.Lines(string(resp.Body)) {
		data, isData := strings.CutPrefix(strings.TrimSpace(line), "data: ")
		var event object
		switch {
		case strings.HasPrefix(line, ":"):
			result.Comments++
		case !isData:
		case data == "[DONE]":
			result.Done = true
		case json.Unmarshal([]byte(data), &event) != nil:
			t.Fatalf("an event that is not JSON: %s", line)
		default:
			if failure := cFailureOf([]byte(data)); failure != nil {
				result.Failure = failure
			}
			if text, _ := harness.Lookup(event, "choices.0.delta.content").(string); text != "" {
				result.Chunks++
			}
			if event["usage"] != nil {
				result.Usage = event["usage"]
			}
		}
	}
	return result
}

// failure returns the error, or one without any field when there is none.
func (r cResult) failure() *cFailure {
	if r.Failure == nil {
		return &cFailure{}
	}
	return r.Failure
}

// ending says how a stream went.
func (r cResult) ending() object {
	return object{"http_status": r.Status, "chunks": r.Chunks, "done": r.Done, "clean_end": r.Clean, "error": r.Failure}
}

// cDomain is a reading of the fault domain that needs no error_type. It is the
// proposal for Core's adapter that goes with the disposition of CT-06.
func cDomain(httpStatus int, f *cFailure) string {
	if f == nil {
		return "none"
	}
	if errorType, ok := f.ErrorType.(string); ok {
		domain, _, _ := strings.Cut(errorType, "_")
		return strings.Replace(domain, "bifrost", "gateway", 1)
	}
	status := httpStatus
	if code, ok := f.StatusCode.(float64); ok {
		status = int(code) // In a stream, the HTTP status is 200.
	}
	switch {
	case f.IsBifrost == true:
		return "gateway"
	case slices.Contains([]int{400, 404, 409, 413, 422}, status):
		return "caller"
	default:
		return "provider"
	}
}

// cAll runs one request per name, all at the same time.
func cAll(t *testing.T, names []string, run func(string) cResult) map[string]cResult {
	t.Helper()
	var wg sync.WaitGroup
	var mu sync.Mutex
	results := map[string]cResult{}
	for _, name := range names {
		wg.Go(func() {
			result := run(name)
			mu.Lock()
			defer mu.Unlock()
			results[name] = result
		})
	}
	wg.Wait()
	if len(results) != len(names) {
		t.FailNow() // One of them has failed the test.
	}
	return results
}

// TestC_CT06_Errors: what an error looks like, and whether its fault domain can be
// read from it.
func TestC_CT06_Errors(t *testing.T) {
	t.Parallel()
	r := harness.Record(t, "CT-06")

	virtualKey := func(name string, change object) harness.PatchOp {
		key := object{
			"id": name, "name": name, "value": "env.VK_" + name, "is_active": true,
			"provider_configs": []any{object{"provider": "mock-upstream", "allowed_models": []string{"mock-chat-1"}, "key_ids": []string{"mock-upstream-key"}}},
		}
		maps.Copy(key, change)
		return harness.Add("/governance/virtual_keys/-", key)
	}
	options := harness.Options{Env: map[string]string{}, Patch: []harness.PatchOp{
		harness.Replace(cNetwork+"retry_backoff_initial", 50),
		virtualKey("inactive", object{"is_active": false}),
		virtualKey("no-providers", object{"provider_configs": []any{}}),
		virtualKey("over-budget", nil),
		virtualKey("over-requests", object{"rate_limit_id": "requests"}),
		virtualKey("over-tokens", object{"rate_limit_id": "tokens"}),
		harness.Add("/governance/budgets", []any{object{"id": "budget", "max_limit": 0.01, "reset_duration": "1d", "virtual_key_id": "over-budget"}}),
		harness.Add("/governance/rate_limits", []any{
			object{"id": "requests", "request_max_limit": 1, "request_reset_duration": "1d"},
			object{"id": "tokens", "token_max_limit": 1, "token_reset_duration": "1d"},
		}),
		// The model needs a price, or the budget is never spent.
		harness.Add("/governance/pricing_overrides", []any{object{
			"id": "price", "name": "price", "scope_kind": "provider", "provider_id": "mock-upstream", "match_type": "exact", "pattern": "mock-chat-1",
			"request_types": []string{"chat_completion", "chat_completion_stream"}, "pricing_patch": `{"input_cost_per_token":1,"output_cost_per_token":1}`,
		}}),
	}}
	for _, name := range []string{"inactive", "no-providers", "over-budget", "over-requests", "over-tokens"} {
		options.Env["VK_"+name] = "sk-bf-dev-only-" + name
	}
	s := harness.New(t, options)

	// Every limit admits one request and is counted a moment after it.
	for _, name := range []string{"over-budget", "over-requests", "over-tokens"} {
		spend := cChat("ct06-spend", false, mockupstream.Directive{})
		spend.Header = map[string]string{"x-bf-vk": options.Env["VK_"+name]}
		if !harness.Eventually(20*time.Second, func() bool { return cSend(t, s, spend).Failure != nil }) {
			t.Fatalf("the limit of %s is never reached", name)
		}
	}

	// Every failure and the domain that is responsible for it.
	type scenario struct {
		domain  string
		request func(id string, stream bool) harness.Request
	}
	scenarios := map[string]scenario{}
	for _, status := range cUpstreamStatuses {
		domain := "provider"
		if slices.Contains([]int{400, 404, 409, 413, 422}, status) {
			domain = "caller"
		}
		scenarios[fmt.Sprintf("upstream_%d", status)] = scenario{domain, func(id string, stream bool) harness.Request {
			return cChat(id, stream, cStatus(status))
		}}
	}
	refusals := map[string]object{
		"unknown_key":            {"status": 401, "error_type": "policy_access_denied"},
		"inactive_key":           {"status": 403, "error_type": "policy_access_denied"},
		"provider_not_allowed":   {"status": 403, "error_type": "policy_provider_blocked"},
		"model_not_allowed":      {"status": 403, "error_type": "policy_model_blocked"},
		"budget_exceeded":        {"status": 402, "error_type": "policy_budget_exceeded"},
		"request_limit_exceeded": {"status": 429, "error_type": "policy_rate_limited"},
		"token_limit_exceeded":   {"status": 429, "error_type": "policy_rate_limited"},
	}
	for name, key := range map[string]string{
		"unknown_key": "unknown", "inactive_key": "inactive", "provider_not_allowed": "no-providers", "model_not_allowed": "",
		"budget_exceeded": "over-budget", "request_limit_exceeded": "over-requests", "token_limit_exceeded": "over-tokens",
	} {
		scenarios[name] = scenario{"policy", func(id string, stream bool) harness.Request {
			req := cChat(id, stream, mockupstream.Directive{})
			if key == "" {
				return cModel(req, "mock-upstream/mock-chat-2")
			}
			req.Header = map[string]string{"x-bf-vk": "sk-bf-dev-only-" + key}
			return req
		}}
	}
	names := slices.Sorted(maps.Keys(scenarios))
	collect := func(stream bool) map[string]cResult {
		return cAll(t, names, func(name string) cResult {
			return cSend(t, s, scenarios[name].request(fmt.Sprintf("ct06-%s-%t", name, stream), stream))
		})
	}
	unary, streamed := collect(false), collect(true)

	envelope := func(results map[string]cResult) object {
		all := object{}
		for name, result := range results {
			all[name] = object{"http_status": result.Status, "error": result.Failure}
		}
		return all
	}
	r.Observe("envelope_by_failure", envelope(unary))
	r.Equal("a_stream_that_fails_before_output_gets_the_same_answer", envelope(unary), envelope(streamed))

	// Statuses. The platform's key is the only one, so CT-12 covers 401, 402 and 403.
	want, got := object{}, object{}
	for _, status := range cUpstreamStatuses {
		if !slices.Contains([]int{401, 402, 403}, status) {
			name := fmt.Sprintf("upstream_%d", status)
			want[name], got[name] = status, unary[name].Status
		}
	}
	r.Equal("the_status_of_the_provider_is_kept", want, got)

	// The error type is where the design reads the fault domain.
	want, got = object{}, object{}
	for _, status := range cUpstreamStatuses {
		name := fmt.Sprintf("upstream_%d", status)
		got[name] = unary[name].failure().ErrorType
		errorType, _ := got[name].(string)
		if want[name] = scenarios[name].domain + "_*"; strings.HasPrefix(errorType, scenarios[name].domain+"_") {
			want[name] = errorType
		}
	}
	r.Equal("errors_of_the_provider_carry_an_error_type", want, got)
	got = object{}
	upstream := 0
	for name := range refusals {
		got[name] = object{"status": unary[name].Status, "error_type": unary[name].failure().ErrorType}
		upstream += len(s.Mock.Requests(t, "ct06-"+name+"-false")) + len(s.Mock.Requests(t, "ct06-"+name+"-true"))
	}
	r.Equal("governance_refusals_carry_their_error_type", refusals, got)
	r.Equal("no_governance_refusal_reaches_the_provider", 0, upstream)
	r.Control("the_error_type_is_read_from_the_right_place", unary["inactive_key"].failure().ErrorType != nil,
		"a governance refusal has an error type at that path", unary["inactive_key"].failure().ErrorType)

	// In the middle of a stream.
	midstream := cAll(t, []string{"event", "drop"}, func(mode string) cResult {
		return cSend(t, s, cChat("ct06-midstream-"+mode, true, mockupstream.Directive{
			Scenario: mockupstream.MidstreamError, ErrorMode: mockupstream.ErrorMode(mode),
		}))
	})
	for mode, result := range midstream {
		observed := result.ending()
		r.Expect("mid_stream_error_ends_without_done_"+mode,
			result.Status == 200 && result.Chunks == 3 && result.Failure != nil && !result.Done && result.Clean,
			"three chunks, then one error event, no [DONE], an orderly end", observed)
		scenarios["mid_stream_"+mode], unary["mid_stream_"+mode] = scenario{domain: "provider"}, result
	}
	r.Equal("mid_stream_error_carries_no_billed_usage", []any{nil, nil},
		[]any{midstream["event"].failure().billedUsage, midstream["drop"].failure().billedUsage})
	complete := cSend(t, s, cChat("ct06-complete", true, mockupstream.Directive{}))
	r.Control("a_complete_stream_ends_with_done", complete.Done && complete.Failure == nil, "[DONE] and no error", complete.ending())
	first := cSend(t, s, cChat("ct06-first-event", true, mockupstream.Directive{Scenario: mockupstream.MidstreamError, Chunks: new(0)}))
	r.Expect("an_error_as_the_first_event_is_an_http_error", first.Status == 502 && first.Failure != nil && first.Chunks == 0,
		"status 502 and a JSON body instead of a stream", first.ending())

	// What else the adapter meets.
	limited := cSend(t, s, cChat("ct06-retry-after", false, mockupstream.Directive{
		Scenario: mockupstream.RateLimit, Headers: map[string]string{"Retry-After": "7"},
	}))
	r.Observe("retry_after_of_the_provider", object{
		"Retry-After": limited.Header.Get("Retry-After"), "extra_fields.retry_after_ms": limited.Get("extra_fields.retry_after_ms"),
	})
	r.Observe("text_of_the_provider_is_relayed", unary["upstream_400"].failure().message)
	malformed := object{}
	for name, body := range map[string]any{
		"not_json":    []byte("{"),
		"no_messages": object{"model": harness.ChatModel},
		"no_model":    object{"messages": []any{object{"role": "user", "content": "Hello"}}},
	} {
		result := cSend(t, s, harness.Request{Body: body})
		malformed[name] = object{"http_status": result.Status, "error": result.Failure}
		scenarios[name], unary[name] = scenario{domain: "caller"}, result
	}
	r.Observe("requests_that_bifrost_refuses_itself", malformed)
	s.Mock.Stop(t)
	unreachable := cSend(t, s, cChat("ct06-unreachable", false, mockupstream.Directive{}))
	scenarios["provider_unreachable"], unary["provider_unreachable"] = scenario{domain: "provider"}, unreachable
	r.Expect("an_unreachable_provider_is_a_502", unreachable.Status == 502 && unreachable.failure().NestedType == "provider_connection_failed",
		"status 502, error.type provider_connection_failed", unreachable.ending())

	want, got = object{}, object{}
	for name, scenario := range scenarios {
		want[name], got[name] = scenario.domain, cDomain(unary[name].Status, unary[name].Failure)
	}
	r.Equal("the_fault_domain_can_be_derived_without_the_error_type_of_the_provider", want, got)
}

// cShortTimeouts gives Bifrost timers that a test can wait for. They differ, so
// that the duration tells which one fired.
const (
	cShortRequest = 2 * time.Second
	cShortIdle    = 3 * time.Second
)

func cShortTimeouts() []harness.PatchOp {
	return []harness.PatchOp{
		harness.Replace(cNetwork+"default_request_timeout_in_seconds", int(cShortRequest.Seconds())),
		harness.Replace(cNetwork+"stream_idle_timeout_in_seconds", int(cShortIdle.Seconds())),
	}
}

// cTimeout is what identifies a timeout: the design expects 504 request_timed_out.
func cTimeout(f *cFailure) object {
	if f == nil {
		return object{"error": nil}
	}
	return object{"status_code": f.StatusCode, "error.type": f.NestedType}
}

var cGatewayTimeout = object{"status_code": 504, "error.type": "request_timed_out"}

// cLogUsage is what the log row says about a failed request.
func cLogUsage(t *testing.T, s *harness.Stack, result cResult) object {
	t.Helper()
	row := s.Admin(t).Log(t, result.ID, result.SentAt)
	return object{"status": row.Get("status"), "token_usage": row.Get("token_usage"), "cost": row.Get("cost")}
}

// TestC_CT09_Timeouts: what the caller gets, and what is recorded, when Bifrost
// ends a request on its request timeout or on its stream idle timeout.
func TestC_CT09_Timeouts(t *testing.T) {
	t.Parallel()
	r := harness.Record(t, "CT-09")
	s := harness.New(t, harness.Options{Patch: cShortTimeouts()})

	hang := func(chunks int) mockupstream.Directive {
		return mockupstream.Directive{Scenario: mockupstream.Hang, HangAfterChunks: &chunks}
	}
	provider, finished := hang(2), hang(2)
	provider.ChunkUsage, finished.HangAfterFinish = true, true
	embedding := harness.Request{Path: "/v1/embeddings", Body: harness.EmbeddingBody(mockupstream.Directive{ID: "ct09-embedding", Scenario: mockupstream.Hang})}
	slow := mockupstream.Directive{Scenario: mockupstream.Slow, FirstByteDelayMS: new(1000), Chunks: new(2), ChunkDelayMS: new(4000)}
	late := mockupstream.Directive{FirstByteDelayMS: new(3000)}
	requests := map[string]harness.Request{
		"unary":                 cChat("ct09-unary", false, mockupstream.Directive{Scenario: mockupstream.Hang}),
		"embedding":             embedding,
		"stream_no_headers":     cChat("ct09-no-headers", true, mockupstream.Directive{Scenario: mockupstream.Hang}),
		"stream_no_chunk":       cChat("ct09-no-chunk", true, hang(0)),
		"stream_idle":           cChat("ct09-idle", true, hang(2)),
		"stream_idle_reported":  cChat("ct09-idle-reported", true, provider),
		"stream_idle_finished":  cChat("ct09-idle-finished", true, finished),
		"control_slow_stream":   cChat("ct09-slow-stream", true, slow),
		"control_late_response": cChat("ct09-late", false, late),
	}
	results := cAll(t, slices.Collect(maps.Keys(requests)), func(name string) cResult { return cSend(t, s, requests[name]) })
	for name, result := range results {
		r.MeasureDuration("answer_"+name, result.Took)
	}

	// Non-streaming.
	for _, name := range []string{"unary", "embedding"} {
		result := results[name]
		r.Equal(name+"_timeout_is_a_504", cGatewayTimeout, cTimeout(result.Failure))
		r.Equal(name+"_timeout_reports_no_usage", nil, result.failure().billedUsage)
		r.Equal(name+"_timeout_records_no_usage", object{"status": "error", "token_usage": nil, "cost": nil}, cLogUsage(t, s, result))
	}

	// A stream whose upstream sends no response headers within the request timeout.
	// It is the only deadline: nothing bounds the whole stream (CT-26).
	deadline := results["stream_no_headers"]
	r.Equal("stream_deadline_is_a_504", cGatewayTimeout, cTimeout(deadline.Failure))
	r.Expect("stream_deadline_carries_billed_usage", deadline.failure().billedUsage != nil, "extra_fields.billed_usage",
		object{"http_status": deadline.Status, "billed_usage": deadline.failure().billedUsage, "log": cLogUsage(t, s, deadline)})

	// A stream that goes silent.
	silent := results["stream_no_chunk"]
	r.Equal("stream_silent_before_the_first_chunk_is_a_504", object{"http_status": 504, "status_code": 504, "error.type": "request_timed_out"},
		object{"http_status": silent.Status, "status_code": silent.failure().StatusCode, "error.type": silent.failure().NestedType})
	r.Observe("usage_of_a_stream_silent_before_the_first_chunk", object{"billed_usage": silent.failure().billedUsage, "log": cLogUsage(t, s, silent)})
	idle := results["stream_idle"]
	r.Equal("stream_idle_timeout_is_a_504", cGatewayTimeout, cTimeout(idle.Failure))
	r.Observe("stream_idle_timeout_as_seen_by_the_caller", object{
		"ending": idle.ending(), "error.message": idle.failure().message, "error.error": idle.failure().detail,
	})
	r.Equal("stream_idle_timeout_ends_without_done", object{"chunks": 2, "done": false, "clean_end": true},
		object{"chunks": idle.Chunks, "done": idle.Done, "clean_end": idle.Clean})

	// Usage. The mock had reported none, so Bifrost can only estimate, and must say so.
	estimate, _ := idle.failure().billedUsage.(object)
	r.Expect("stream_idle_timeout_carries_billed_usage_marked_as_an_estimate",
		harness.Lookup(estimate, "prompt_tokens") != nil && harness.Lookup(estimate, "completion_tokens") != nil &&
			harness.Lookup(estimate, "estimation.prompt") == true && harness.Lookup(estimate, "estimation.completion") == true,
		"tokens, and estimation.prompt and estimation.completion true", estimate)
	reported := results["stream_idle_reported"]
	r.Equal("usage_that_the_provider_had_reported_is_billed_unmarked",
		object{"prompt_tokens": 20, "completion_tokens": 2, "total_tokens": 22}, reported.failure().billedUsage)
	r.Equal("the_log_row_repeats_the_billed_usage", []any{estimate, reported.failure().billedUsage},
		[]any{cLogUsage(t, s, idle)["token_usage"], cLogUsage(t, s, reported)["token_usage"]})

	// What the adapter has to tell a timeout by.
	fields, domains := object{}, object{}
	for _, name := range []string{"unary", "embedding", "stream_no_headers", "stream_no_chunk", "stream_idle"} {
		fields[name], domains[name] = results[name].Failure, cDomain(results[name].Status, results[name].Failure)
	}
	r.Observe("error_fields_of_every_timeout", fields)
	r.Expect("no_timeout_looks_like_a_fault_of_the_caller_or_a_refusal", !slices.ContainsFunc(slices.Collect(maps.Values(domains)),
		func(domain any) bool { return domain != "gateway" && domain != "provider" }), "gateway or provider, by the rule that CT-06 proposes", domains)

	// Silence after the finish reason counts as a success, without usage.
	end := results["stream_idle_finished"]
	r.Observe("stream_silent_after_the_finish_reason", object{"ending": end.ending(), "usage": end.Usage, "log": cLogUsage(t, s, end)})

	// The same two requests succeed when the timers allow for their pauses.
	r.Observe("slow_requests_under_short_timers", object{
		"stream": results["control_slow_stream"].ending(), "unary": results["control_late_response"].Answer(),
	})
	template := harness.Base(t)
	patient := cAll(t, []string{"control_slow_stream", "control_late_response"}, func(name string) cResult { return cSend(t, template, requests[name]) })
	stream, unary := patient["control_slow_stream"], patient["control_late_response"]
	r.Control("the_same_slow_requests_succeed_with_the_timers_of_the_template",
		stream.Done && stream.Failure == nil && unary.Status == 200 &&
			results["control_slow_stream"].Failure != nil && results["control_late_response"].Status == 504,
		"served with 60 s and 120 s, ended with 3 s and 2 s", object{"stream": stream.ending(), "unary": unary.Answer()})
}

// cTrail is the part of the attempts in a log row that does not depend on which
// key was drawn first.
func cTrail(row harness.LogRow) []object {
	var trail []object
	attempts, _ := row.Get("attempt_trail").([]any)
	for _, attempt := range attempts {
		trail = append(trail, object{
			"status_code": harness.Lookup(attempt, "status_code"), "failure_class": harness.Lookup(attempt, "failure_class"),
			"triggered_rotation": harness.Lookup(attempt, "triggered_rotation"),
		})
	}
	return trail
}

// TestC_CT12_Retries: how often a request goes upstream, with which key, and what
// the caller and the log row show of it.
func TestC_CT12_Retries(t *testing.T) {
	t.Parallel()
	r := harness.Record(t, "CT-12")
	drop := mockupstream.Directive{Scenario: mockupstream.MidstreamError, ErrorMode: mockupstream.ErrorDrop}
	attempts := func(s *harness.Stack, id string) int { return len(s.Mock.Requests(t, id)) }
	keysUsed := func(s *harness.Stack, id string) []string {
		var keys []string
		for _, req := range s.Mock.Requests(t, id) {
			keys = append(keys, strings.TrimPrefix(req.Headers.Get("Authorization"), "Bearer "))
		}
		return keys
	}
	usageOf := func(prompt, completion int64) *mockupstream.Usage {
		return &mockupstream.Usage{Prompt: &prompt, Completion: &completion}
	}
	thenServed := func(first ...mockupstream.Directive) mockupstream.Directive {
		return mockupstream.Directive{Scenario: mockupstream.Normal, Usage: usageOf(33, 7), Steps: first}
	}
	wantUsage := object{"prompt_tokens": 33, "completion_tokens": 7, "total_tokens": 40}
	totals := func(usage any) object {
		return object{"prompt_tokens": harness.Lookup(usage, "prompt_tokens"), "completion_tokens": harness.Lookup(usage, "completion_tokens"),
			"total_tokens": harness.Lookup(usage, "total_tokens")}
	}

	t.Run("template", func(t *testing.T) {
		t.Parallel()
		s := harness.Base(t)

		// How often a failure is sent upstream with max_retries 1 and one key.
		want, got := object{"dropped_connection": 2}, object{}
		for _, status := range cUpstreamStatuses {
			if want[fmt.Sprint(status)] = 1; status == 429 || status >= 500 {
				want[fmt.Sprint(status)] = 2
			}
		}
		failures := cAll(t, slices.Collect(maps.Keys(want)), func(name string) cResult {
			directive := drop
			if name != "dropped_connection" {
				var status int
				_, _ = fmt.Sscan(name, &status)
				directive = cStatus(status)
			}
			return cSend(t, s, cChat("ct12-count-"+name, false, directive))
		})
		for name := range want {
			got[name] = attempts(s, "ct12-count-"+name)
		}
		r.Equal("transient_failures_are_retried_once", want, got)
		exhausted := object{}
		for _, status := range []string{"401", "402", "403"} {
			exhausted[status] = object{"http_status": failures[status].Status, "error": failures[status].Failure}
		}
		r.Observe("exhausted_platform_key_with_the_template", exhausted)
		r.Equal("an_exhausted_platform_key_gives_the_upstream_status_with_the_template", object{"401": 401, "402": 402, "403": 403},
			object{"401": failures["401"].Status, "402": failures["402"].Status, "403": failures["403"].Status})
		recognised := true
		for _, status := range []string{"401", "402", "403"} {
			recognised = recognised && failures[status].failure().ErrorType == "provider_credentials_exhausted"
		}
		r.Expect("exhausted_platform_key_is_recognisable_with_the_template", recognised, "error_type provider_credentials_exhausted", exhausted)

		// A retry that succeeds: one answer, one usage, and the trace in the log.
		retried := cSend(t, s, cChat("ct12-retried", false, thenServed(cStatus(500))))
		plain := cSend(t, s, cChat("ct12-plain", false, thenServed()))
		row := s.Admin(t).Log(t, retried.ID, retried.SentAt)
		r.Equal("a_successful_retry_reports_the_usage_of_the_serving_attempt",
			object{"status": 200, "upstream_requests": 2, "usage": wantUsage, "log_usage": wantUsage},
			object{"status": retried.Status, "upstream_requests": attempts(s, "ct12-retried"), "usage": totals(retried.Usage), "log_usage": totals(row.Get("token_usage"))})
		r.Equal("the_log_row_counts_the_retry", object{"status": "success", "number_of_retries": 1, "attempt_trail": []object{
			{"status_code": 500, "failure_class": "transient", "triggered_rotation": false},
			{"status_code": nil, "failure_class": nil, "triggered_rotation": false},
		}}, object{"status": row.Get("status"), "number_of_retries": row.Get("number_of_retries"), "attempt_trail": cTrail(row)})
		fields := func(result cResult) object {
			extra, _ := result.Get("extra_fields").(object)
			return object{"headers": slices.Sorted(maps.Keys(result.Header)), "extra_fields": slices.Sorted(maps.Keys(extra))}
		}
		r.Expect("the_caller_is_not_told_about_the_retry", fmt.Sprint(fields(retried)) == fmt.Sprint(fields(plain)),
			"the same headers and extra_fields as without a retry", object{"same_fields": fmt.Sprint(fields(retried)) == fmt.Sprint(fields(plain))})
		if sent := s.Mock.Requests(t, "ct12-retried"); len(sent) == 2 {
			r.MeasureDuration("backoff_before_the_retry", sent[1].ReceivedAt.Sub(sent[0].ReceivedAt))
			r.Equal("the_retry_sends_the_same_body", sent[0].Body, sent[1].Body)
		}
		failed := cSend(t, s, cChat("ct12-exhausted", false, cStatus(500)))
		row = s.Admin(t).Log(t, failed.ID, failed.SentAt)
		r.Equal("failed_retries_give_one_log_row", object{"http_status": 500, "status": "error", "number_of_retries": 1, "attempts": 2},
			object{"http_status": failed.Status, "status": row.Get("status"), "number_of_retries": row.Get("number_of_retries"), "attempts": len(cTrail(row))})

		// Streams: a retry is possible only while the caller has seen nothing.
		for name, step := range map[string]mockupstream.Directive{
			"http_error":  cStatus(500),
			"error_event": {Scenario: mockupstream.MidstreamError, Chunks: new(0)},
		} {
			id := "ct12-stream-" + name
			stream := cSend(t, s, cChat(id, true, thenServed(step)))
			r.Equal("a_stream_is_retried_before_the_first_chunk_"+name,
				object{"http_status": 200, "chunks": 3, "done": true, "clean_end": true, "error": nil, "upstream_requests": 2},
				cMerge(stream.ending(), object{"upstream_requests": attempts(s, id)}))
		}
		partial := cSend(t, s, cChat("ct12-stream-partial", true, thenServed(drop)))
		r.Equal("a_stream_is_not_retried_after_the_first_chunk", object{"chunks": 3, "upstream_requests": 1},
			object{"chunks": partial.Chunks, "upstream_requests": attempts(s, "ct12-stream-partial")})
	})

	t.Run("variants", func(t *testing.T) {
		t.Parallel()
		fast := harness.Replace(cNetwork+"retry_backoff_initial", 50)
		none := harness.Replace(cNetwork+"max_retries", 0)
		s := harness.New(t, harness.Options{Patch: []harness.PatchOp{fast, none}})
		failed := cSend(t, s, cChat("ct12-none", false, thenServed(cStatus(500))))
		r.Control("without_max_retries_there_is_one_request", failed.Status == 500 && attempts(s, "ct12-none") == 1,
			"status 500 and one upstream request", object{"status": failed.Status, "upstream_requests": attempts(s, "ct12-none")})
		want, got, body := object{}, object{}, object{}
		for _, status := range []int{401, 402, 403} {
			name := fmt.Sprint(status)
			result := cSend(t, s, cChat("ct12-none-"+name, false, cStatus(status)))
			want[name], got[name], body[name] = status, result.Status, result.Failure
		}
		r.Equal("without_max_retries_an_exhausted_key_gives_the_status_of_the_provider", want, got)
		r.Observe("exhausted_platform_key_without_max_retries", body)

		// A second key, still without retries.
		two := func(patch ...harness.PatchOp) harness.Options {
			return harness.Options{Env: map[string]string{"SECOND_KEY": "dev-only-mock-second"}, Patch: append(patch, fast,
				harness.Add(cKeys+"/-", object{"id": "second", "name": "second", "value": "env.SECOND_KEY", "models": []string{"mock-chat-1"}, "weight": 1}),
				harness.Add("/governance/virtual_keys/0/provider_configs/0/key_ids/-", "second"))}
		}
		s.Reconfigure(t, two(none))
		walked := cSend(t, s, cChat("ct12-walk", false, thenServed(cStatus(401))))
		r.Observe("max_retries_0_with_two_keys", object{
			"dead_key":  object{"status": walked.Status, "upstream_requests": attempts(s, "ct12-walk")},
			"transient": object{"status": cSend(t, s, cChat("ct12-walk-500", false, thenServed(cStatus(500)))).Status, "upstream_requests": attempts(s, "ct12-walk-500")},
		})

		// Two keys with the retry of the template.
		s.Reconfigure(t, two())
		rotated := func(name string, status int, class string) {
			id := "ct12-rotate-" + name
			result := cSend(t, s, cChat(id, false, thenServed(cStatus(status))))
			row := s.Admin(t).Log(t, result.ID, result.SentAt)
			used := keysUsed(s, id)
			r.Equal("a_key_refused_with_"+name+"_is_replaced", object{
				"status": 200, "usage": wantUsage, "upstream_requests": 2, "another_key": true, "number_of_retries": 1,
				"attempt_trail": []object{
					{"status_code": status, "failure_class": class, "triggered_rotation": true},
					{"status_code": nil, "failure_class": nil, "triggered_rotation": false},
				},
			}, object{
				"status": result.Status, "usage": totals(result.Usage), "upstream_requests": len(used), "another_key": len(used) == 2 && used[0] != used[1],
				"number_of_retries": row.Get("number_of_retries"), "attempt_trail": cTrail(row),
			})
		}
		rotated("401", 401, "credential")
		rotated("402", 402, "quota")
		rotated("403", 403, "credential")
		rotated("429", 429, "rate_limit")
		same := cSend(t, s, cChat("ct12-same-key", false, thenServed(cStatus(500))))
		used := keysUsed(s, "ct12-same-key")
		r.Equal("a_server_error_is_retried_with_the_same_key", object{"status": 200, "same_key": true},
			object{"status": same.Status, "same_key": len(used) == 2 && used[0] == used[1]})

		pool := cSend(t, s, cChat("ct12-pool", false, cStatus(401)))
		r.Observe("exhausted_pool_of_two_keys", object{"http_status": pool.Status, "error": pool.Failure, "upstream_requests": attempts(s, "ct12-pool")})
		r.Equal("exhausted_pool_can_be_told_from_a_refusal_by_policy", "provider", cDomain(pool.Status, pool.Failure))

		// The timeout hierarchy counts on max_retries + 1 calls.
		cSend(t, s, cChat("ct12-bound", false, mockupstream.Directive{Scenario: mockupstream.Error, Status: 500, Steps: []mockupstream.Directive{cStatus(401)}}))
		r.Expect("upstream_calls_never_exceed_max_retries_plus_one", attempts(s, "ct12-bound") <= 2, "at most 2 with max_retries 1",
			object{"max_retries": 1, "keys": 2, "upstream_requests": attempts(s, "ct12-bound")})

		// A key that is refused stays in the draw. The chance that none of 30
		// requests draws it a second time is about one in 30 million.
		dead := 0
		for i := range 30 {
			id := fmt.Sprintf("ct12-dead-%d", i)
			cSend(t, s, cChat(id, false, mockupstream.Directive{RejectKeys: []string{s.Env("MOCK_UPSTREAM_API_KEY")}}))
			if attempts(s, id) == 2 {
				dead++
			}
		}
		r.Observe("a_refused_key_is_tried_again_by_later_requests", dead > 1)
		r.Measure("requests_out_of_30_that_drew_the_refused_key_first", float64(dead), "requests")
	})
}

func cMerge(a, b object) object {
	merged := maps.Clone(a)
	maps.Copy(merged, b)
	return merged
}

// cCoreMaxDuration is Core's maximum request duration (apps/core/internal/inference).
// Core has no stream idle timeout yet; it has to be longer than Bifrost's.
const cCoreMaxDuration = 5 * time.Minute

// TestC_CT26_TimeoutOrder: with the timers of the template Bifrost gives up before
// Core does. This test waits for the real timers, about two minutes.
func TestC_CT26_TimeoutOrder(t *testing.T) {
	t.Parallel()
	r := harness.Record(t, "CT-26")
	hang := mockupstream.Directive{Scenario: mockupstream.Hang}
	idle := mockupstream.Directive{Scenario: mockupstream.Hang, HangAfterChunks: new(2)}

	t.Run("template", func(t *testing.T) {
		t.Parallel()
		s := harness.Base(t)
		requests := map[string]harness.Request{
			"unary": cChat("ct26-unary", false, hang), "stream_deadline": cChat("ct26-deadline", true, hang), "stream_idle": cChat("ct26-idle", true, idle),
		}
		results := cAll(t, slices.Collect(maps.Keys(requests)), func(name string) cResult { return cSend(t, s, requests[name]) })
		for name, after := range map[string]time.Duration{"unary": 120 * time.Second, "stream_deadline": 120 * time.Second, "stream_idle": 60 * time.Second} {
			took := results[name].Took
			r.MeasureDuration("bifrost_ends_"+name, took)
			r.Expect(name+"_ends_before_core_gives_up", results[name].Failure != nil && took >= after && took < after+5*time.Second && took < cCoreMaxDuration,
				"an error from Bifrost at its own timer, before Core's 300 s",
				object{"error": results[name].Failure != nil, "timer_seconds": after.Seconds(), "within_5_s": took >= after && took < after+5*time.Second})
		}
		r.Equal("a_timeout_is_not_retried", object{"unary": 1, "stream_deadline": 1, "stream_idle": 1}, object{
			"unary": len(s.Mock.Requests(t, "ct26-unary")), "stream_deadline": len(s.Mock.Requests(t, "ct26-deadline")), "stream_idle": len(s.Mock.Requests(t, "ct26-idle")),
		})
		r.Equal("a_unary_timeout_is_a_504_and_records_no_usage",
			object{"http_status": 504, "status_code": 504, "error.type": "request_timed_out", "billed_usage": nil, "status": "error", "token_usage": nil, "cost": nil},
			cMerge(cMerge(cTimeout(results["unary"].Failure), cLogUsage(t, s, results["unary"])),
				object{"http_status": results["unary"].Status, "billed_usage": results["unary"].failure().billedUsage}))
		for _, name := range []string{"stream_deadline", "stream_idle"} {
			failure := results[name].Failure
			r.Equal(name+"_is_a_504_with_billed_usage", cMerge(cGatewayTimeout, object{"billed_usage": true}),
				cMerge(cTimeout(failure), object{"billed_usage": failure.billedUsage != nil}))
		}
		r.Expect("heartbeats_go_on_while_the_provider_is_silent", results["stream_idle"].Comments > 10,
			"comment lines that a stream idle timer in Core must not count as output", object{"more_than_10": results["stream_idle"].Comments > 10})
		r.Measure("heartbeats_in_60_s_of_silence", float64(results["stream_idle"].Comments), "comments")
	})

	t.Run("short timers", func(t *testing.T) {
		t.Parallel()
		s := harness.New(t, harness.Options{Patch: cShortTimeouts()})
		long := cSend(t, s, cChat("ct26-long", true, mockupstream.Directive{Chunks: new(10), ChunkDelayMS: new(500)}))
		r.Expect("the_request_timeout_does_not_bound_a_stream", long.Took > 2*cShortRequest && long.Done && long.Failure == nil,
			"a complete stream that is longer than the request timeout", long.ending())
		r.MeasureDuration("stream_with_a_request_timeout_of_2_s", long.Took)

		// The longest a request can take: a failure just before the timer, the
		// backoff, then a second attempt that runs into the timer.
		worst := cSend(t, s, cChat("ct26-worst", false, mockupstream.Directive{Scenario: mockupstream.Hang, Steps: []mockupstream.Directive{
			{Scenario: mockupstream.Error, Status: 500, FirstByteDelayMS: new(1700)},
		}}))
		bound := 2*cShortRequest + 2*time.Second // max_retries + 1 attempts, and retry_backoff_max.
		r.Equal("each_attempt_has_its_own_request_timeout", object{"status": 504, "upstream_requests": 2, "longer_than_one_timeout": true, "within_the_formula": true},
			object{"status": worst.Status, "upstream_requests": len(s.Mock.Requests(t, "ct26-worst")), "longer_than_one_timeout": worst.Took > cShortRequest+time.Second, "within_the_formula": worst.Took < bound})
		r.MeasureDuration("late_failure_then_timeout_with_a_request_timeout_of_2_s", worst.Took)

		// The wrong order: Core's timer fires first.
		early := object{}
		for name, req := range map[string]harness.Request{"unary": cChat("ct26-early-unary", false, hang), "stream": cChat("ct26-early-stream", true, idle)} {
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			req.ID = harness.NewID()
			sent := time.Now()
			resp, err := s.TrySend(ctx, req)
			cancel()
			answered := resp != nil && strings.Contains(string(resp.Body), `"error"`)
			row := s.Admin(t).Log(t, req.ID, sent)
			early[name] = object{
				"core_timer_fired": errors.Is(err, context.DeadlineExceeded), "error_from_bifrost": answered,
				"log": object{"status": row.Get("status"), "status_code": row.Get("error_details.status_code"), "error.type": row.Get("error_details.error.type"),
					"usage_is_an_estimate": harness.Lookup(row.Get("token_usage"), "estimation") != nil},
			}
		}
		ok := true
		for _, name := range []string{"unary", "stream"} {
			ok = ok && harness.Lookup(early, name+".core_timer_fired") == true && harness.Lookup(early, name+".error_from_bifrost") == false
		}
		r.Control("in_the_wrong_order_core_gets_no_answer", ok, "Core's timer fires and no error arrives from Bifrost", early)

		// What applies when the profile leaves the settings out.
		s.Reconfigure(t, harness.Options{Patch: []harness.PatchOp{
			harness.Remove(cNetwork + "default_request_timeout_in_seconds"), harness.Remove(cNetwork + "stream_idle_timeout_in_seconds"), harness.Remove(cNetwork + "max_retries"),
		}})
		resp := s.Admin(t).Do(t, http.MethodGet, "/api/providers/mock-upstream", nil)
		r.Observe("settings_reported_when_the_file_leaves_them_out", object{
			"default_request_timeout_in_seconds": resp.Get("network_config.default_request_timeout_in_seconds"),
			"stream_idle_timeout_in_seconds":     resp.Get("network_config.stream_idle_timeout_in_seconds"),
			"max_retries":                        resp.Get("network_config.max_retries"),
		})
	})
}
