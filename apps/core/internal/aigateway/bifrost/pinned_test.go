//go:build gateway

package bifrost

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rtlbd/bdrouter/apps/core/internal/aigateway"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
)

// These tests need the pinned Bifrost with the mock upstream behind it, in a configuration
// that differs from test to test. tests/adapter starts them: `make test-adapter`.

func pinned(t *testing.T) *Client {
	t.Helper()
	base, err := url.Parse(os.Getenv("TEST_GATEWAY_URL"))
	if err != nil || base.Host == "" {
		t.Fatal("TEST_GATEWAY_URL is not set; run make test-adapter")
	}
	c, err := New(config.Gateway{
		BaseURL: base, ManagedDefaultKey: config.NewSecret(os.Getenv("TEST_GATEWAY_KEY")), CanaryProvider: "mock-upstream",
	})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// withKey returns a client that has not checked its key.
func withKey(c *Client, key string) *Client {
	other := *c
	other.profiles = map[string]*profile{"managed-default": {key: config.NewSecret(key)}}
	return &other
}

// scripted is a request whose answer the directive scripts (tests/mock-upstream). The mock
// records it under the attempt id.
func scripted(directive string) aigateway.ChatRequest {
	attempt := ids.New()
	return aigateway.ChatRequest{
		AttemptID: attempt, RequestID: ids.New(), OrgID: ids.New(),
		Route: aigateway.Route{Profile: "managed-default", Provider: "mock-upstream", Model: "mock-chat-1"},
		Messages: []aigateway.Message{
			{Role: "system", Parts: aigateway.Text("one", "<two>")},
			{Role: "user", Parts: aigateway.Text("প্রশ্ন [[mock:{" + strings.TrimSuffix(`"id":"`+attempt.String()+`",`+directive, ",") + "}]]")},
		},
		MaxOutputTokens: 1000,
	}
}

type upstreamRequest struct {
	Headers http.Header
	Body    string
}

// upstream returns what reached the provider, for one request or for all.
func upstream(t *testing.T, id string) []upstreamRequest {
	t.Helper()
	response, err := http.Get(os.Getenv("TEST_MOCK_URL") + "/_mock/requests?id=" + url.QueryEscape(id))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	var list struct{ Requests []upstreamRequest }
	if err := json.NewDecoder(response.Body).Decode(&list); err != nil {
		t.Fatal(err)
	}
	return list.Requests
}

func TestPinnedTemplate(t *testing.T) {
	c := pinned(t)

	t.Run("answer", func(t *testing.T) {
		call := scripted(`"usage":{"prompt":1000,"completion":500,"cached":200,"reasoning":30,"cache_write":50},"usage_cost":0.5,"headers":{"X-Custom":"` + marker + `","Openai-Organization":"` + marker + `"}`)
		temperature, seed := 0.25, int64(7)
		call.Temperature, call.Seed, call.Stop = &temperature, &seed, []string{"never"}
		got, err := c.Chat(t.Context(), call)
		if err != nil {
			t.Fatal(err)
		}
		if got.Content == nil || *got.Content == "" {
			t.Error("no content")
		}
		got.Content = nil
		want := aigateway.ChatResponse{
			FinishReason: "stop", UpstreamStatus: 200,
			Usage:  &aigateway.Usage{InputTokens: 1000, CachedReadTokens: 200, CachedWriteTokens: 50, OutputTokens: 500, ReasoningTokens: 30, TotalTokens: 1500},
			Served: aigateway.ServedRoute{Provider: "mock-upstream", Model: "mock-chat-1"},
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("got  %+v %+v\nwant %+v %+v", got, got.Usage, want, want.Usage)
		}

		requests := upstream(t, call.AttemptID.String())
		if len(requests) != 1 {
			t.Fatalf("%d upstream requests", len(requests))
		}
		var body map[string]any
		if err := json.Unmarshal([]byte(requests[0].Body), &body); err != nil {
			t.Fatal(err)
		}
		wantBody := map[string]any{
			"model": "mock-chat-1", "max_completion_tokens": 1000.0, "temperature": 0.25, "seed": 7.0, "stop": []any{"never"},
			"messages": []any{
				map[string]any{"role": "system", "content": []any{
					map[string]any{"type": "text", "text": "one"}, map[string]any{"type": "text", "text": "<two>"},
				}},
				map[string]any{"role": "user", "content": call.Messages[1].Parts[0].Text},
			},
		}
		if !reflect.DeepEqual(body, wantBody) {
			t.Errorf("the provider got\n%v\nwant\n%v", body, wantBody)
		}
		for name := range requests[0].Headers {
			if strings.HasPrefix(name, "X-") || name == "Traceparent" {
				t.Errorf("the provider got the header %s", name)
			}
		}
	})

	t.Run("smallest cap", func(t *testing.T) {
		call := scripted("")
		call.MaxOutputTokens = aigateway.MinOutputTokens
		if _, err := c.Chat(t.Context(), call); err != nil {
			t.Fatal(err)
		}
		if body := upstream(t, call.AttemptID.String())[0].Body; !strings.Contains(body, `"max_completion_tokens":16`) {
			t.Errorf("the provider got %s", body)
		}
	})

	t.Run("usage", func(t *testing.T) {
		for directive, want := range map[string]*aigateway.Usage{
			`"scenario":"missing_usage"`:                       nil,
			`"usage":{"prompt":0,"completion":0}`:              {},
			`"usage":{"prompt":12,"completion":0}`:             {InputTokens: 12, TotalTokens: 12},
			`"usage":{"prompt":12,"completion":3,"cached":12}`: {InputTokens: 12, CachedReadTokens: 12, OutputTokens: 3, TotalTokens: 15},
		} {
			got, err := c.Chat(t.Context(), scripted(directive))
			if err != nil || !reflect.DeepEqual(got.Usage, want) {
				t.Errorf("%s: got %+v, %v", directive, got.Usage, err)
			}
		}
	})

	t.Run("errors", func(t *testing.T) {
		const caller, provider, policy = aigateway.FaultCaller, aigateway.FaultProvider, aigateway.FaultPolicy
		for _, test := range []struct {
			name   string
			call   aigateway.ChatRequest
			want   aigateway.Error
			routed bool
		}{
			{"400", scripted(`"status":400`), aigateway.Error{FaultDomain: caller, UpstreamStatus: 400}, true},
			{"401", scripted(`"status":401`), aigateway.Error{FaultDomain: provider, Reason: aigateway.ReasonCredentials, UpstreamStatus: 502}, true},
			{"404", scripted(`"status":404`), aigateway.Error{FaultDomain: provider, UpstreamStatus: 404}, true},
			{"422", scripted(`"status":422`), aigateway.Error{FaultDomain: caller, UpstreamStatus: 422}, true},
			{"429", scripted(`"status":429`), aigateway.Error{FaultDomain: provider, Reason: aigateway.ReasonRateLimited, Retryable: true, UpstreamStatus: 429}, true},
			{"500", scripted(`"status":500`), aigateway.Error{FaultDomain: provider, Retryable: true, UpstreamStatus: 500}, true},
			{"504", scripted(`"status":504`), aigateway.Error{FaultDomain: provider, Retryable: true, UpstreamStatus: 504}, true},
			{"dropped connection", scripted(`"scenario":"midstream_error","error_mode":"drop"`), aigateway.Error{FaultDomain: provider, Retryable: true, UpstreamStatus: 502}, true},
			{"model not allowed", func() aigateway.ChatRequest {
				r := scripted("")
				r.Route.Model = "mock-chat-2"
				return r
			}(), aigateway.Error{FaultDomain: policy, Reason: aigateway.ReasonRouteRefused, UpstreamStatus: 403}, false},
			{"undeclared provider", func() aigateway.ChatRequest {
				r := scripted("")
				r.Route.Provider = "nobody"
				return r
			}(), aigateway.Error{FaultDomain: aigateway.FaultGateway, UpstreamStatus: 400}, false},
		} {
			response, err := c.Chat(t.Context(), test.call)
			if got := failed(t, response, err); got != test.want {
				t.Errorf("%s: got %+v, want %+v", test.name, got, test.want)
			}
			if routed := len(upstream(t, test.call.AttemptID.String())) > 0; routed != test.routed {
				t.Errorf("%s: reached the provider: %t", test.name, routed)
			}
		}
	})

	t.Run("health", func(t *testing.T) {
		before := len(upstream(t, ""))
		if err := c.Health(t.Context()); err != nil {
			t.Error(err)
		}
		if report := c.Inspect(t.Context()); !reflect.DeepEqual(report, aigateway.HealthReport{Canaries: map[string]string{"managed-default": ""}}) {
			t.Errorf("inspection: %+v", report)
		}
		if after := len(upstream(t, "")); after != before {
			t.Errorf("the canary made %d requests to the provider", after-before)
		}
		healthFails(t, withKey(c, "sk-bf-dev-only-unknown"))
	})

	t.Run("configuration", func(t *testing.T) {
		if differences, err := pinnedEvidence(t).CheckConfiguration(t.Context()); err != nil || len(differences) != 0 {
			t.Errorf("got %q, %v", differences, err)
		}
	})
}

// healthFails checks that the canary fails although the gateway calls itself healthy.
func healthFails(t *testing.T, c *Client) {
	t.Helper()
	if err := c.live(t.Context()); err != nil {
		t.Errorf("liveness: %v", err)
	}
	err := c.Health(t.Context())
	var e *aigateway.Error
	if want := (aigateway.Error{FaultDomain: aigateway.FaultPolicy, UpstreamStatus: 401}); !errors.As(err, &e) || *e != want {
		t.Errorf("health: %v", err)
	}
	if report := c.Inspect(t.Context()); !reflect.DeepEqual(report, aigateway.HealthReport{Canaries: map[string]string{"managed-default": "key_refused"}}) {
		t.Errorf("inspection: %+v", report)
	}
}

// Bifrost was given a key without the prefix and has replaced it. New refuses such a key; a
// client that has it all the same shows why.
func TestPinnedKeyReplaced(t *testing.T) {
	healthFails(t, withKey(pinned(t), os.Getenv("TEST_REPLACED_VALUE")))
}

// Bifrost has another key now, and the one of Core works until the cooldown ends.
func TestPinnedKeyStopsWorking(t *testing.T) {
	c := pinned(t)
	if err := c.Health(t.Context()); err != nil {
		t.Fatalf("the key does not work at first, so the test shows nothing: %v", err)
	}
	for deadline := time.Now().Add(time.Minute); c.Health(t.Context()) == nil; time.Sleep(time.Second) {
		if time.Now().After(deadline) {
			t.Fatal("the key goes on working")
		}
	}
	healthFails(t, c)
}

// answers has one recorded answer of the pinned Bifrost for each kind that Core can get from
// a chat request. cmd/bdrouter tests with it that nothing of them reaches the customer.
const answers = "testdata/answers.json"

type recordedAnswer struct {
	Status int             `json:"status"`
	Header http.Header     `json:"header"`
	Body   json.RawMessage `json:"body"`
}

// TestPinnedAnswers keeps the recording true: Bifrost must send the same headers and fields.
func TestPinnedAnswers(t *testing.T) {
	recording, err := os.ReadFile(answers)
	if err != nil {
		t.Fatal(err)
	}
	var recorded map[string]recordedAnswer
	if err := json.Unmarshal(recording, &recorded); err != nil {
		t.Fatal(err)
	}
	// The directives of CT-23, with every count that can appear in the usage.
	const headers = `"headers":{"X-Request-Id":"marker-id","Openai-Organization":"marker-org","Openai-Processing-Ms":"marker-ms",` +
		`"X-Ratelimit-Remaining-Tokens":"marker-limit","Cf-Ray":"marker-ray","X-Custom":"marker-custom","Set-Cookie":"a=marker",` +
		`"Server":"marker-server","X-Bifrost-Provider":"marker-forged","X-Bifrost-Forged":"marker-forged"},"first_byte_delay_ms":20`
	const success = headers + `,"usage_cost":0.5,"usage":{"prompt":1000,"completion":500,"cached":200,"reasoning":30,"cache_write":50}`
	live := map[string]recordedAnswer{}
	for kind, call := range map[string]aigateway.ChatRequest{
		"chat":           scripted(success),
		"tool_call":      scripted(success + `,"tool_call":{"name":"lookup","arguments":"{}"}`),
		"upstream_error": scripted(headers + `,"status":429,"error_message":"marker-text"`),
		"refusal": func() aigateway.ChatRequest {
			r := scripted("")
			r.Route.Model = canaryModel
			return r
		}(),
	} {
		body, err := encodeChat(call, false)
		if err != nil {
			t.Fatal(err)
		}
		request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, os.Getenv("TEST_GATEWAY_URL")+"/v1/chat/completions", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("X-Bf-Vk", os.Getenv("TEST_GATEWAY_KEY"))
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		text, err := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		live[kind] = recordedAnswer{response.StatusCode, response.Header, text}
		if got, want := live[kind].surface(t), recorded[kind].surface(t); !slices.Equal(got, want) {
			t.Errorf("%s: Bifrost sends\n%q\nrecorded is\n%q", kind, got, want)
		}
	}
	if len(live) != len(recorded) {
		t.Errorf("%d kinds were sent, %d are recorded", len(live), len(recorded))
	}
	if t.Failed() {
		text, err := json.MarshalIndent(live, "", "  ")
		t.Logf("%s would now be\n%s\n%v", answers, text, err)
	}
}

// surface lists the status, the names of the headers and the paths of the fields.
func (a recordedAnswer) surface(t *testing.T) []string {
	t.Helper()
	found := []string{fmt.Sprint("status ", a.Status)}
	for name := range a.Header {
		found = append(found, "header "+name)
	}
	var walk func(value any, path string)
	walk = func(value any, path string) {
		switch v := value.(type) {
		case map[string]any:
			for name, member := range v {
				walk(member, path+"."+name)
			}
		case []any:
			for _, item := range v {
				walk(item, path+"[]")
			}
		}
		found = append(found, "field "+path)
	}
	if len(a.Body) > 0 {
		var body any
		if err := json.Unmarshal(a.Body, &body); err != nil {
			t.Fatal(err)
		}
		walk(body, "")
	}
	slices.Sort(found)
	return slices.Compact(found)
}

func TestPinnedTimeout(t *testing.T) {
	response, err := pinned(t).Chat(t.Context(), scripted(`"scenario":"hang"`))
	want := aigateway.Error{FaultDomain: aigateway.FaultProvider, Reason: aigateway.ReasonTimeout, Retryable: true, UpstreamStatus: 504}
	if got := failed(t, response, err); got != want {
		t.Errorf("got %+v", got)
	}
}

// One request is served, one waits, and every other one is shed.
func TestPinnedFullQueue(t *testing.T) {
	c := pinned(t)
	const slow = `"first_byte_delay_ms":3000`
	accepted := make(chan error, 2)
	for range 2 {
		go func() {
			_, err := c.Chat(t.Context(), scripted(slow))
			accepted <- err
		}()
		time.Sleep(500 * time.Millisecond)
	}
	call := scripted("")
	response, err := c.Chat(t.Context(), call)
	want := aigateway.Error{FaultDomain: aigateway.FaultGateway, Reason: aigateway.ReasonUnreachable, Retryable: true, UpstreamStatus: 503}
	if got := failed(t, response, err); got != want {
		t.Errorf("got %+v", got)
	}
	if n := len(upstream(t, call.AttemptID.String())); n != 0 {
		t.Errorf("%d upstream requests", n)
	}
	for range 2 {
		if err := <-accepted; err != nil {
			t.Error(err)
		}
	}
}

// Bifrost drops the cap in one configuration and converts the request type in another.
func TestPinnedCapNotEnforced(t *testing.T) {
	// A stream says so in its first chunk, before any text is passed on.
	if events, err := run(t, pinned(t), scripted("")); len(events) != 0 || portError(err).Reason != aigateway.ReasonCapNotEnforced {
		t.Errorf("stream: got %+v, %v", events, err)
	}
	response, err := pinned(t).Chat(t.Context(), scripted(""))
	got := failed(t, response, err)
	if got.FaultDomain != aigateway.FaultGateway || got.Reason != aigateway.ReasonCapNotEnforced ||
		got.BilledUsage == nil || got.BilledUsage.TotalTokens == 0 {
		t.Errorf("got %+v", got)
	}
}

func TestPinnedProviderDown(t *testing.T) {
	c := pinned(t)
	response, err := c.Chat(t.Context(), scripted(""))
	want := aigateway.Error{FaultDomain: aigateway.FaultProvider, Retryable: true, UpstreamStatus: 502}
	if got := failed(t, response, err); got != want {
		t.Errorf("got %+v", got)
	}
	// One provider that is down does not make the gateway unable to serve.
	if err := c.Health(t.Context()); err != nil {
		t.Errorf("health: %v", err)
	}
}
