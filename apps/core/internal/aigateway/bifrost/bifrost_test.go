package bifrost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/rtlbd/bdrouter/apps/core/internal/aigateway"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
)

const (
	testKey = "sk-bf-dev-only-test"
	// marker stands for text that must never leave the adapter.
	marker = "s3cr3t-marker"

	attemptID = "01900000-0000-7000-8000-00000000000a"
	requestID = "01900000-0000-7000-8000-00000000000b"
	orgID     = "01900000-0000-7000-8000-00000000000c"
)

// newClient returns a client for a server that behaves as handler does.
func newClient(t *testing.T, handler http.HandlerFunc) *Client {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return clientFor(t, server.URL)
}

func clientFor(t *testing.T, address string) *Client {
	t.Helper()
	base, err := url.Parse(address)
	if err != nil {
		t.Fatal(err)
	}
	c, err := New(config.Gateway{BaseURL: base, ManagedDefaultKey: config.NewSecret(testKey), CanaryProvider: "a-provider"})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// Bifrost would silently replace each of the refused values (CT-21).
func TestKeyThatBifrostWouldReplace(t *testing.T) {
	for key, valid := range map[string]bool{
		testKey: true,
		"":      false, marker: false, "sk-" + marker: false,
		"SK-BF-" + marker: false, " " + keyPrefix + marker: false, marker + keyPrefix: false,
	} {
		c, err := New(config.Gateway{ManagedDefaultKey: config.NewSecret(key)})
		if valid != (err == nil) || valid != (c != nil) {
			t.Errorf("%q: %v", key, err)
		}
		if err != nil && (strings.Contains(err.Error(), marker) || !strings.Contains(err.Error(), "GATEWAY_PROFILE_KEY_MANAGED_DEFAULT")) {
			t.Errorf("%q: the error quotes the key or does not name the setting: %v", key, err)
		}
	}
}

func chatCall() aigateway.ChatRequest {
	return aigateway.ChatRequest{
		AttemptID: uuid.MustParse(attemptID), RequestID: uuid.MustParse(requestID), OrgID: uuid.MustParse(orgID),
		Route:           aigateway.Route{Profile: "managed-default", Provider: "a-provider", Model: "vendor/a-model"},
		Messages:        []aigateway.Message{{Role: "user", Parts: aigateway.Text("Hello")}},
		MaxOutputTokens: 100,
	}
}

func respond(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

// failed returns the error of a call that must fail.
func failed(t *testing.T, response aigateway.ChatResponse, err error) aigateway.Error {
	t.Helper()
	var e *aigateway.Error
	if !errors.As(err, &e) {
		t.Fatalf("got %+v, %v, want an error of the port", response, err)
	}
	if !reflect.DeepEqual(response, aigateway.ChatResponse{}) {
		t.Errorf("an answer next to the error: %+v", response)
	}
	return *e
}

// What is sent is written down completely: a header or a field more is a failure.
func TestRequestIsBuiltFromScratch(t *testing.T) {
	var got *http.Request
	var body string
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		got, body = r, string(data)
		respond(200, `{"choices":[{"message":{"content":"x"}}]}`)(w, r)
	})
	number := func(v float64) *float64 { return &v }
	seed := int64(-7)
	full := chatCall()
	full.Messages = []aigateway.Message{
		{Role: "system", Parts: aigateway.Text("a", "b")},
		{Role: "user", Parts: aigateway.Text("<b>&\u2028 বাংলা")},
	}
	full.Temperature, full.TopP, full.FrequencyPenalty, full.PresencePenalty = number(0), number(0.5), number(-2), number(1.5)
	full.Seed, full.Stop = &seed, []string{"x", "y"}
	yes, no := true, false
	full.LogitBias, full.ReasoningEffort, full.ParallelToolCalls = map[string]int64{"7": -100}, "none", &no
	full.Tools = []aigateway.Tool{
		{Name: "find", Description: "<a>", Parameters: json.RawMessage("{ \"z\": 1.0,\n \"a\": \"<\u2028\" }"), Strict: &yes},
		{Name: "read", Parameters: json.RawMessage(`{}`)},
	}
	full.ToolChoice = &aigateway.ToolChoice{Mode: "function", Name: "find"}
	full.ResponseFormat = &aigateway.ResponseFormat{Type: "json_schema", Name: "n", Description: "d", Strict: &no, Schema: json.RawMessage(`{"z":1,"a":2}`)}
	conversation := chatCall()
	conversation.Messages = []aigateway.Message{
		{Role: "user", Parts: []aigateway.Part{{Text: "a"}, {Image: &aigateway.Image{MediaType: "image/png", Base64: "AA+/", Detail: "low"}}}},
		{Role: "user", Parts: []aigateway.Part{{Image: &aigateway.Image{MediaType: "image/gif", Base64: "AAAA"}}}},
		{Role: "assistant", ToolCalls: []aigateway.ToolCall{{ID: "c1", Name: "find", Arguments: `{"q":"<"`}, {ID: "c2", Name: "read"}}},
		{Role: "tool", ToolCallID: "c1", Parts: aigateway.Text("r")},
		{Role: "tool", ToolCallID: "c2", Parts: aigateway.Text("r", "s")},
		{Role: "assistant", Refusal: "No."},
		{Role: "user", Parts: aigateway.Text("")},
		{Role: "assistant", Parts: aigateway.Text("t"), ToolCalls: []aigateway.ToolCall{{ID: "c3", Name: "read", Arguments: "{}"}}},
	}
	conversation.ToolChoice, conversation.ParallelToolCalls = &aigateway.ToolChoice{Mode: "required"}, &yes
	conversation.ResponseFormat = &aigateway.ResponseFormat{Type: "json_object"}
	marked := full
	marked.Purpose = aigateway.PurposeProbe

	for name, test := range map[string]struct {
		call aigateway.ChatRequest
		want string
	}{
		"minimal": {chatCall(), `{"model":"a-provider/vendor/a-model","messages":[{"role":"user","content":"Hello"}],"max_completion_tokens":100}`},
		"full": {full, `{"model":"a-provider/vendor/a-model","messages":[` +
			`{"role":"system","content":[{"type":"text","text":"a"},{"type":"text","text":"b"}]},` +
			`{"role":"user","content":"<b>&\u2028 বাংলা"}],` +
			`"max_completion_tokens":100,"temperature":0,"top_p":0.5,"frequency_penalty":-2,"presence_penalty":1.5,"seed":-7,"stop":["x","y"],"logit_bias":{"7":-100},"reasoning_effort":"none",` +
			`"tools":[{"type":"function","function":{"name":"find","description":"<a>","parameters":{"z":1.0,"a":"<\u2028"},"strict":true}},` +
			`{"type":"function","function":{"name":"read","parameters":{}}}],` +
			`"tool_choice":{"type":"function","function":{"name":"find"}},"parallel_tool_calls":false,` +
			`"response_format":{"type":"json_schema","json_schema":{"name":"n","description":"d","strict":false,"schema":{"z":1,"a":2}}}}`},
		"conversation": {conversation, `{"model":"a-provider/vendor/a-model","messages":[` +
			`{"role":"user","content":[{"type":"text","text":"a"},{"type":"image_url","image_url":{"url":"data:image/png;base64,AA+/","detail":"low"}}]},` +
			`{"role":"user","content":[{"type":"image_url","image_url":{"url":"data:image/gif;base64,AAAA"}}]},` +
			`{"role":"assistant","tool_calls":[{"id":"c1","type":"function","function":{"name":"find","arguments":"{\"q\":\"<\""}},{"id":"c2","type":"function","function":{"name":"read","arguments":""}}]},` +
			`{"role":"tool","content":"r","tool_call_id":"c1"},` +
			`{"role":"tool","content":[{"type":"text","text":"r"},{"type":"text","text":"s"}],"tool_call_id":"c2"},` +
			`{"role":"assistant","refusal":"No."},{"role":"user","content":""},` +
			`{"role":"assistant","content":"t","tool_calls":[{"id":"c3","type":"function","function":{"name":"read","arguments":"{}"}}]}],` +
			`"max_completion_tokens":100,"tool_choice":"required","parallel_tool_calls":true,"response_format":{"type":"json_object"}}`},
		"marked": {marked, ""},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := c.Chat(t.Context(), test.call); err != nil {
				t.Fatal(err)
			}
			if test.want != "" && strings.TrimSpace(body) != test.want {
				t.Errorf("body\n%s\nwant\n%s", body, test.want)
			}
			want := http.Header{
				"Content-Type": {"application/json"}, "Content-Length": {fmt.Sprint(len(body))},
				"X-Bf-Vk": {testKey}, "X-Request-Id": {attemptID},
				"Traceparent":     {"00-0190000000007000800000000000000b-800000000000000a-01"},
				"X-Bf-Lh-Org":     {orgID},
				"X-Bf-Lh-Request": {requestID},
			}
			if test.call.Purpose != "" { // no id of a customer, and none that is empty
				delete(want, "X-Bf-Lh-Org")
				delete(want, "X-Bf-Lh-Request")
				want.Set("X-Bf-Lh-Purpose", "probe")
				want.Set("Traceparent", "00-0190000000007000800000000000000a-800000000000000a-01")
			}
			if got.Method != "POST" || got.RequestURI != "/v1/chat/completions" || !reflect.DeepEqual(got.Header, want) {
				t.Errorf("%s %s\n%v\nwant\n%v", got.Method, got.RequestURI, got.Header, want)
			}
		})
	}
}

func TestWhatIsNotSent(t *testing.T) {
	c := newClient(t, func(http.ResponseWriter, *http.Request) { t.Error("a request was sent") })
	for name, test := range map[string]struct {
		change func(*aigateway.ChatRequest)
		want   aigateway.Error
	}{
		"unknown profile": {func(r *aigateway.ChatRequest) { r.Route.Profile = "other" }, aigateway.Error{FaultDomain: aigateway.FaultGateway}},
		"no cap":          {func(r *aigateway.ChatRequest) { r.MaxOutputTokens = 0 }, aigateway.Error{FaultDomain: aigateway.FaultGateway}},
		"cap that Bifrost would raise": {
			func(r *aigateway.ChatRequest) { r.MaxOutputTokens = aigateway.MinOutputTokens - 1 }, aigateway.Error{FaultDomain: aigateway.FaultGateway},
		},
		// Each asks for something that the body cannot express: it must not get lost.
		"message without anything": {func(r *aigateway.ChatRequest) { r.Messages[0].Parts = nil }, aigateway.Error{FaultDomain: aigateway.FaultGateway}},
		"text beside an image":     {func(r *aigateway.ChatRequest) { r.Messages[0].Parts[0].Image = &aigateway.Image{} }, aigateway.Error{FaultDomain: aigateway.FaultGateway}},
		"tool without parameters":  {func(r *aigateway.ChatRequest) { r.Tools = []aigateway.Tool{{Name: "f"}} }, aigateway.Error{FaultDomain: aigateway.FaultGateway}},
		"tool with broken parameters": {func(r *aigateway.ChatRequest) {
			r.Tools = []aigateway.Tool{{Name: "f", Parameters: json.RawMessage("{")}}
		}, aigateway.Error{FaultDomain: aigateway.FaultGateway}},
		"unknown choice":              {func(r *aigateway.ChatRequest) { r.ToolChoice = &aigateway.ToolChoice{Mode: "any"} }, aigateway.Error{FaultDomain: aigateway.FaultGateway}},
		"named choice without a name": {func(r *aigateway.ChatRequest) { r.ToolChoice = &aigateway.ToolChoice{Mode: "function"} }, aigateway.Error{FaultDomain: aigateway.FaultGateway}},
		"other choice with a name":    {func(r *aigateway.ChatRequest) { r.ToolChoice = &aigateway.ToolChoice{Mode: "auto", Name: "f"} }, aigateway.Error{FaultDomain: aigateway.FaultGateway}},
		"unknown format":              {func(r *aigateway.ChatRequest) { r.ResponseFormat = &aigateway.ResponseFormat{Type: "text"} }, aigateway.Error{FaultDomain: aigateway.FaultGateway}},
		"schema format without schema": {func(r *aigateway.ChatRequest) {
			r.ResponseFormat = &aigateway.ResponseFormat{Type: "json_schema", Name: "n"}
		}, aigateway.Error{FaultDomain: aigateway.FaultGateway}},
		"object format with a name": {func(r *aigateway.ChatRequest) {
			r.ResponseFormat = &aigateway.ResponseFormat{Type: "json_object", Name: "n"}
		}, aigateway.Error{FaultDomain: aigateway.FaultGateway}},
		"too large": {
			func(r *aigateway.ChatRequest) { r.Messages[0].Parts[0].Text = strings.Repeat("x", maxRequestBytes) },
			aigateway.Error{FaultDomain: aigateway.FaultCaller},
		},
	} {
		call := chatCall()
		test.change(&call)
		response, err := c.Chat(t.Context(), call)
		if got := failed(t, response, err); got != test.want {
			t.Errorf("%s: got %+v", name, got)
		}
	}
}

// The body is one that the pinned image gave (CT-23), with more fields that must be dropped.
func TestAnswerIsDecodedIntoCoreFields(t *testing.T) {
	c := newClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Bifrost-Provider", marker)
		w.Header().Set("Openai-Organization", marker)
		_, _ = io.WriteString(w, `{"id":"`+marker+`","object":"`+marker+`","model":"`+marker+`","created":1,"system_fingerprint":"`+marker+`",
			"choices":[{"index":0,"finish_reason":"stop","logprobs":{"content":[]},
			            "message":{"role":"assistant","content":"Dhaka","reasoning":"`+marker+`"}}],
			"usage":{"prompt_tokens":120,"prompt_tokens_details":{"cached_tokens":80,"cached_read_tokens":80,"cached_write_tokens":16,"cache_write_tokens":16},
			         "completion_tokens":40,"completion_tokens_details":{"reasoning_tokens":24},"total_tokens":160,"cost":{"total_cost":0.5}},
			"extra_fields":{"provider":"a-provider","original_model_requested":"`+marker+`","latency":12,"dropped_compat_plugin_params":["temperature"],
			                "provider_response_headers":{"X-Custom":"`+marker+`"},
			                "routing_info":{"provider":"a-provider","model":"vendor/a-model","key":"`+marker+`"}}}`)
	})
	got, err := c.Chat(t.Context(), chatCall())
	if err != nil {
		t.Fatal(err)
	}
	content := "Dhaka"
	want := aigateway.ChatResponse{
		Content: &content, FinishReason: "stop",
		Usage:  &aigateway.Usage{InputTokens: 120, CachedReadTokens: 80, CachedWriteTokens: 16, OutputTokens: 40, ReasoningTokens: 24, TotalTokens: 160},
		Served: aigateway.ServedRoute{Provider: "a-provider", Model: "vendor/a-model"}, UpstreamStatus: 200,
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
	if text, _ := json.Marshal(got); strings.Contains(string(text), marker) {
		t.Errorf("text of the gateway came through: %s", text)
	}
}

func TestAnswerVariants(t *testing.T) {
	refusal := "No."
	c := newClient(t, respond(200, `{"choices":[{"finish_reason":"content_filter","message":{"content":null,"refusal":"No."}}],"usage":null}`))
	got, err := c.Chat(t.Context(), chatCall())
	want := aigateway.ChatResponse{Refusal: &refusal, FinishReason: "content_filter", UpstreamStatus: 200}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, %v", got, err)
	}
}

// The index of Bifrost is dropped, and what the model wrote is not touched.
func TestToolCallsOfAnAnswer(t *testing.T) {
	c := newClient(t, respond(200, `{"choices":[{"finish_reason":"tool_calls","message":{"content":null,"tool_calls":[
		{"index":0,"id":"c1","type":"function","function":{"name":"find","arguments":"{\"q\": \"x"}},
		{"index":1,"id":"c2","type":"function","function":{"name":"read","arguments":""}}]}}]}`))
	got, err := c.Chat(t.Context(), chatCall())
	want := aigateway.ChatResponse{FinishReason: "tool_calls", UpstreamStatus: 200, ToolCalls: []aigateway.ToolCall{
		{ID: "c1", Name: "find", Arguments: `{"q": "x`}, {ID: "c2", Name: "read"}}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, %v", got, err)
	}
	// Core offers functions only. Another kind of call must not look like an answer without one.
	c = newClient(t, respond(200, `{"choices":[{"message":{"content":"x","tool_calls":[{"id":"c1","type":"custom","custom":{"name":"n","input":"i"}}]}}]}`))
	response, err := c.Chat(t.Context(), chatCall())
	if got := failed(t, response, err); got.Reason != aigateway.ReasonOutcomeUnknown {
		t.Errorf("a call of another kind: %+v", got)
	}
}

func TestUsageIsNormalised(t *testing.T) {
	for body, want := range map[string]*aigateway.Usage{
		`null`: nil,
		`{}`:   {},
		// Bifrost leaves out a count of zero.
		`{"prompt_tokens":20,"prompt_tokens_details":{"cached_tokens":0,"cache_write_tokens":0},"total_tokens":20}`: {InputTokens: 20, TotalTokens: 20},
		// The total is what was reported, not a sum.
		`{"prompt_tokens":1,"completion_tokens":2,"total_tokens":0}`: {InputTokens: 1, OutputTokens: 2},
		// The same tokens under two names are counted once, and one name is enough.
		`{"prompt_tokens":9,"prompt_tokens_details":{"cached_tokens":4,"cache_write_tokens":3},"total_tokens":9}`: {
			InputTokens: 9, CachedReadTokens: 4, CachedWriteTokens: 3, TotalTokens: 9,
		},
		`{"prompt_tokens":9,"prompt_tokens_details":{"cached_read_tokens":4,"cached_write_tokens":3},"total_tokens":9}`: {
			InputTokens: 9, CachedReadTokens: 4, CachedWriteTokens: 3, TotalTokens: 9,
		},
		`{"prompt_tokens":30,"completion_tokens":7,"total_tokens":37,"estimation":{"prompt":true,"completion":true,"tokenizer":"cl100k_base"}}`: {
			InputTokens: 30, OutputTokens: 7, TotalTokens: 37, Estimated: true,
		},
	} {
		var u *usage
		if err := json.Unmarshal([]byte(body), &u); err != nil {
			t.Fatal(err)
		}
		if got := u.normalized(); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: got %+v, want %+v", body, got, want)
		}
	}
}

func TestWithoutOutputCapTheCallFails(t *testing.T) {
	const usage = `"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}`
	billed := &aigateway.Usage{InputTokens: 10, OutputTokens: 5, TotalTokens: 15}
	for name, test := range map[string]struct {
		status int
		body   string
		billed *aigateway.Usage
	}{
		"dropped":         {200, `{"choices":[{"message":{"content":"x"}}],` + usage + `,"extra_fields":{"dropped_compat_plugin_params":["temperature","max_completion_tokens"]}}`, billed},
		"dropped, old":    {200, `{"choices":[{"message":{"content":"x"}}],` + usage + `,"extra_fields":{"dropped_compat_plugin_params":["max_tokens"]}}`, billed},
		"converted":       {200, `{"choices":[{"message":{"content":"x"}}],"usage":{"total_tokens":0},"extra_fields":{"converted_request_type":"responses"}}`, nil},
		"with an error":   {500, `{"error":{"type":"server_error"},"extra_fields":{"converted_request_type":"responses","routing_info":{"provider":"a-provider"}}}`, nil},
		"without choices": {200, `{"extra_fields":{"converted_request_type":"responses"}}`, nil},
	} {
		t.Run(name, func(t *testing.T) {
			response, err := newClient(t, respond(test.status, test.body)).Chat(t.Context(), chatCall())
			want := aigateway.Error{
				FaultDomain: aigateway.FaultGateway, Reason: aigateway.ReasonCapNotEnforced,
				BilledUsage: test.billed, UpstreamStatus: test.status,
			}
			if got := failed(t, response, err); !reflect.DeepEqual(got, want) {
				t.Errorf("got %+v, want %+v", got, want)
			}
		})
	}
}

// The envelopes are those that the contract tests observed on the pinned image.
func TestErrorsAreClassified(t *testing.T) {
	const (
		called = `"routing_info":{"provider":"a-provider","model":"a-model"}`
		none   = `"routing_info":{}`
	)
	provider := func(kind, code string) string {
		return `{"is_bifrost_error":false,"error":{"type":"` + kind + `","code":"` + code + `","message":"` + marker + `"},"extra_fields":{` + called + `}}`
	}
	refused := func(errorType string) string {
		return `{"type":"x","is_bifrost_error":false,"error":{"message":"` + marker + `"},"extra_fields":{` + none + `,"error_type":"` + errorType + `"}}`
	}
	gateway := func(isBifrost bool, kind string) string {
		return fmt.Sprintf(`{"is_bifrost_error":%t,"error":{"type":%q,"message":%q},"extra_fields":{%s}}`, isBifrost, kind, marker, none)
	}
	for _, test := range []struct {
		status    int
		body      string
		domain    aigateway.FaultDomain
		reason    aigateway.Reason
		retryable bool
	}{
		{400, provider("invalid_request_error", ""), aigateway.FaultCaller, "", false},
		{409, provider("invalid_request_error", ""), aigateway.FaultCaller, "", false},
		{413, provider("invalid_request_error", ""), aigateway.FaultCaller, "", false},
		{422, provider("invalid_request_error", ""), aigateway.FaultCaller, "", false},
		{400, provider("invalid_request_error", "context_length_exceeded"), aigateway.FaultCaller, aigateway.ReasonContextLength, false},
		{400, provider("invalid_request_error", "content_filter"), aigateway.FaultCaller, aigateway.ReasonContentFilter, false},
		{400, `{"error":{"code":42},"extra_fields":{` + called + `}}`, aigateway.FaultCaller, "", false},
		{404, provider("invalid_request_error", ""), aigateway.FaultProvider, "", false},
		{408, provider("invalid_request_error", ""), aigateway.FaultProvider, "", true},
		{429, provider("requests", "rate_limit_exceeded"), aigateway.FaultProvider, aigateway.ReasonRateLimited, true},
		{500, provider("server_error", ""), aigateway.FaultProvider, "", true},
		{503, provider("server_error", ""), aigateway.FaultProvider, "", true},
		{504, provider("server_error", ""), aigateway.FaultProvider, "", true},
		{529, provider("server_error", ""), aigateway.FaultProvider, "", true},
		{502, provider("provider_connection_failed", ""), aigateway.FaultProvider, "", true},
		{504, provider("request_timed_out", ""), aigateway.FaultProvider, aigateway.ReasonTimeout, true},
		{504, gateway(true, "request_timed_out"), aigateway.FaultProvider, aigateway.ReasonTimeout, true},

		// The platform's key, in both forms.
		{502, `{"type":"upstream_credentials_exhausted","error":{"type":"upstream_credentials_exhausted"},"extra_fields":{` + called + `,"error_type":"provider_credentials_exhausted"}}`,
			aigateway.FaultProvider, aigateway.ReasonCredentials, false},
		{401, provider("invalid_request_error", "invalid_api_key"), aigateway.FaultProvider, aigateway.ReasonCredentials, false},
		{402, provider("insufficient_quota", "insufficient_quota"), aigateway.FaultProvider, aigateway.ReasonCredentials, false},
		{403, provider("invalid_request_error", ""), aigateway.FaultProvider, aigateway.ReasonCredentials, false},

		{401, refused("policy_access_denied"), aigateway.FaultPolicy, "", false},
		{403, refused("policy_model_blocked"), aigateway.FaultPolicy, aigateway.ReasonRouteRefused, false},
		{403, refused("policy_provider_blocked"), aigateway.FaultPolicy, aigateway.ReasonRouteRefused, false},
		{402, refused("policy_budget_exceeded"), aigateway.FaultPolicy, aigateway.ReasonPolicyLimit, true},
		{429, refused("policy_rate_limited"), aigateway.FaultPolicy, aigateway.ReasonPolicyLimit, true},
		{400, refused("caller_model_not_available"), aigateway.FaultPolicy, aigateway.ReasonRouteRefused, false},

		// Bifrost refuses a request of Core with a 400 of its own: no fault of the customer.
		{400, gateway(false, ""), aigateway.FaultGateway, "", false},
		{500, gateway(true, ""), aigateway.FaultGateway, "", true},
		{503, gateway(true, "request_dropped"), aigateway.FaultGateway, aigateway.ReasonUnreachable, true},
		{413, `{"error":{"type":"request_too_large"}}`, aigateway.FaultGateway, "", false},

		// Not an answer of Bifrost.
		{502, "<html>" + marker, aigateway.FaultGateway, "", true},
		{404, "", aigateway.FaultGateway, "", false},
	} {
		response, err := newClient(t, respond(test.status, test.body)).Chat(t.Context(), chatCall())
		want := aigateway.Error{FaultDomain: test.domain, Reason: test.reason, Retryable: test.retryable, UpstreamStatus: test.status}
		if got := failed(t, response, err); got != want {
			t.Errorf("%d %s\ngot  %+v\nwant %+v", test.status, test.body, got, want)
		}
		if strings.Contains(err.Error(), marker) {
			t.Errorf("text of the gateway came through: %v", err)
		}
	}
}

// A provider that the gateway does not have and a body that it cannot read get the same answer. Only a
// call of Core itself, which has a body that Core wrote, says which of them it was.
func TestRouteRefusalWithoutAnErrorType(t *testing.T) {
	const undeclared = `{"is_bifrost_error":false,"error":{"message":"` + marker + `"},"extra_fields":{"routing_info":{}}}`
	for _, test := range []struct {
		purpose aigateway.Purpose
		status  int
		body    string
		want    aigateway.Error
	}{
		{"", 400, undeclared, aigateway.Error{FaultDomain: aigateway.FaultGateway}},
		{aigateway.PurposeProbe, 400, undeclared, aigateway.Error{FaultDomain: aigateway.FaultGateway, Reason: aigateway.ReasonRouteRefused}},
		{aigateway.PurposeDriftCheck, 400, undeclared, aigateway.Error{FaultDomain: aigateway.FaultGateway, Reason: aigateway.ReasonRouteRefused}},
		// Neither of these is about the route.
		{aigateway.PurposeProbe, 413, undeclared, aigateway.Error{FaultDomain: aigateway.FaultGateway}},
		{aigateway.PurposeProbe, 400, "<html>", aigateway.Error{FaultDomain: aigateway.FaultGateway}},
		{aigateway.PurposeProbe, 400, strings.Replace(undeclared, `"routing_info":{}`, `"routing_info":{"provider":"a-provider"}`, 1), aigateway.Error{FaultDomain: aigateway.FaultCaller}},
		{aigateway.PurposeProbe, 401, strings.Replace(undeclared, `"routing_info":{}`, `"error_type":"policy_access_denied"`, 1), aigateway.Error{FaultDomain: aigateway.FaultPolicy}},
	} {
		test.want.UpstreamStatus = test.status
		call := chatCall()
		call.Purpose = test.purpose
		c := newClient(t, respond(test.status, test.body))
		response, err := c.Chat(t.Context(), call)
		if got := failed(t, response, err); got != test.want {
			t.Errorf("%q %d %s: got %+v", test.purpose, test.status, test.body, got)
		}
		s, err := c.ChatStream(t.Context(), call)
		if got := noStream(t, s, err); got != test.want {
			t.Errorf("stream, %q %d %s: got %+v", test.purpose, test.status, test.body, got)
		}
	}
}

func TestBilledUsageOfAnError(t *testing.T) {
	c := newClient(t, respond(504, `{"is_bifrost_error":true,"error":{"type":"request_timed_out"},"extra_fields":{
		"billed_usage":{"prompt_tokens":30,"completion_tokens":7,"total_tokens":37,"estimation":{"prompt":true}}}}`))
	response, err := c.Chat(t.Context(), chatCall())
	want := aigateway.Usage{InputTokens: 30, OutputTokens: 7, TotalTokens: 37, Estimated: true}
	if got := failed(t, response, err); got.BilledUsage == nil || *got.BilledUsage != want {
		t.Errorf("got %+v", got.BilledUsage)
	}
}

// The hold is released only when the request was certainly not processed.
func TestLostAnswers(t *testing.T) {
	unknown := aigateway.Error{FaultDomain: aigateway.FaultGateway, Reason: aigateway.ReasonOutcomeUnknown}
	unknown200 := unknown
	unknown200.UpstreamStatus = 200
	for name, test := range map[string]struct {
		handler http.HandlerFunc
		want    aigateway.Error
	}{
		"connection cut": {func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }, unknown},
		"truncated": {func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", "1000")
			_, _ = io.WriteString(w, `{"choices":`)
		}, unknown200},
		"too large":    {respond(200, `{"choices":[{"message":{"content":"`+strings.Repeat("x", 2000)+`"}}]}`), unknown200},
		"not JSON":     {respond(200, "<html>"), unknown200},
		"wrong shape":  {respond(200, `{"choices":"x"}`), unknown200},
		"no choice":    {respond(200, `{"choices":[]}`), unknown200},
		"other status": {respond(202, `{"choices":[{"message":{"content":"x"}}]}`), func() aigateway.Error { e := unknown; e.UpstreamStatus = 202; return e }()},
		"error, truncated": {func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", "1000")
			w.WriteHeader(500)
			_, _ = io.WriteString(w, `{"error":`)
		}, aigateway.Error{FaultDomain: aigateway.FaultGateway, Retryable: true, UpstreamStatus: 500}},
	} {
		t.Run(name, func(t *testing.T) {
			var calls atomic.Int64
			c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				test.handler(w, r)
			})
			c.maxResponseBytes = 1000
			response, err := c.Chat(t.Context(), chatCall())
			if got := failed(t, response, err); got != test.want {
				t.Errorf("got %+v, want %+v", got, test.want)
			}
			if calls.Load() != 1 {
				t.Errorf("%d requests", calls.Load())
			}
		})
	}
}

// A connection that was used before is where net/http is allowed to repeat a request.
func TestNeverRepeatsARequest(t *testing.T) {
	var calls atomic.Int64
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) > 1 {
			panic(http.ErrAbortHandler)
		}
		respond(200, `{"choices":[{"message":{"content":"x"}}]}`)(w, r)
	})
	if _, err := c.Chat(t.Context(), chatCall()); err != nil {
		t.Fatal(err)
	}
	response, err := c.Chat(t.Context(), chatCall())
	if got := failed(t, response, err); got.Reason != aigateway.ReasonOutcomeUnknown || calls.Load() != 2 {
		t.Errorf("got %+v after %d requests", got, calls.Load())
	}
}

func TestUnreachableGateway(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	server.Close()
	c := clientFor(t, server.URL)
	response, err := c.Chat(t.Context(), chatCall())
	want := aigateway.Error{FaultDomain: aigateway.FaultGateway, Reason: aigateway.ReasonUnreachable, Retryable: true}
	if got := failed(t, response, err); got != want {
		t.Errorf("got %+v", got)
	}
	if err := c.Health(t.Context()); err == nil || strings.Contains(err.Error(), "127.0.0.1") {
		t.Errorf("health: %v", err)
	}
}

func TestCancellationEndsTheCall(t *testing.T) {
	gone := make(chan struct{})
	c := newClient(t, func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body) // the server notices a disconnect only after the body
		<-r.Context().Done()
		close(gone)
	})
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	response, err := c.Chat(ctx, chatCall())
	if got := failed(t, response, err); got.Reason != aigateway.ReasonOutcomeUnknown {
		t.Errorf("got %+v", got)
	}
	select {
	case <-gone:
	case <-time.After(5 * time.Second):
		t.Error("the connection stayed open")
	}
}

func TestNoRedirectAndNoProxy(t *testing.T) {
	elsewhere := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("the redirect was followed") }))
	defer elsewhere.Close()
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, elsewhere.URL, http.StatusTemporaryRedirect)
	})
	response, err := c.Chat(t.Context(), chatCall())
	want := aigateway.Error{FaultDomain: aigateway.FaultGateway, UpstreamStatus: 307}
	if got := failed(t, response, err); got != want {
		t.Errorf("got %+v", got)
	}
	if c.http.Transport.(*http.Transport).Proxy != nil {
		t.Error("a proxy of the environment would be used")
	}
}
