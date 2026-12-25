//go:build gateway

package bifrost

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/rtlbd/bdrouter/apps/core/internal/aigateway"
)

// The parameters of Phase 4, and what Core asks the pinned Bifrost for itself. Like pinned_test.go,
// started by tests/adapter.

// TestPinnedParameters sends every field of the port at once and compares what the provider got. That
// each of them arrives also alone, and with a built-in provider, is what CT-29 shows.
func TestPinnedParameters(t *testing.T) {
	c := pinned(t)
	yes, number := true, 0.5
	call := scripted(`"tool_calls":[{"name":"lookup","arguments":"{\"b\": \"<x>\"}"},{"name":"read","arguments":"not finis"}],"chunks":1`)
	call.Messages = []aigateway.Message{
		{Role: "developer", Parts: aigateway.Text("Be brief.")},
		{Role: "user", Parts: []aigateway.Part{{Text: "What is this?"}, {Image: &aigateway.Image{MediaType: "image/jpeg", Base64: "/9j/4A==", Detail: "high"}}, {Image: &aigateway.Image{MediaType: "image/webp", Base64: "UklGRg=="}}}},
		{Role: "assistant", ToolCalls: []aigateway.ToolCall{{ID: "c1", Name: "lookup", Arguments: `{"b": "<x>"`}, {ID: "c2", Name: "read", Arguments: "{}"}}},
		{Role: "tool", ToolCallID: "c1", Parts: aigateway.Text(`{"n":1.0}`)},
		{Role: "tool", ToolCallID: "c2", Parts: aigateway.Text("one", "two")},
		{Role: "assistant", Refusal: "I cannot."},
		call.Messages[1],
	}
	call.Temperature, call.TopP, call.FrequencyPenalty, call.PresencePenalty = &number, &number, &number, &number
	call.LogitBias, call.ReasoningEffort, call.ParallelToolCalls = map[string]int64{"50256": -100}, "high", &yes
	call.Tools = []aigateway.Tool{
		{Name: "lookup", Description: "Looks <it> up.", Strict: &yes, Parameters: json.RawMessage(
			`{"type":"object","title":"T","description":"D","properties":{"b":{"$ref":"#/$defs/z"},"a":{"type":["string","null"]}},"required":["b","a"],"additionalProperties":false,"$defs":{"z":{"type":"string"}}}`)},
		{Name: "read", Parameters: json.RawMessage(`{"type":"object","properties":{}}`)},
	}
	call.ToolChoice = &aigateway.ToolChoice{Mode: "function", Name: "lookup"}
	call.ResponseFormat = &aigateway.ResponseFormat{Type: "json_schema", Name: "answer", Description: "The answer.", Strict: &yes,
		Schema: json.RawMessage(`{"type":"object","properties":{"z":{"type":"integer"}},"required":["z"],"additionalProperties":false}`)}

	// arrived compares the body at the provider with the one that the adapter wrote.
	arrived := func(attempt uuid.UUID, stream bool) {
		t.Helper()
		data, err := encodeChat(call, stream)
		if err != nil {
			t.Fatal(err)
		}
		var want, got map[string]any
		requests := upstream(t, attempt.String())
		if len(requests) != 1 {
			t.Fatalf("%d upstream requests", len(requests))
		}
		if err := errors.Join(json.Unmarshal(data, &want), json.Unmarshal([]byte(requests[0].Body), &got)); err != nil {
			t.Fatal(err)
		}
		want["model"] = call.Route.Model
		if stream {
			want["stream_options"] = map[string]any{"include_usage": true}
		}
		// What Bifrost adds: the place of a call in its message.
		calls := want["messages"].([]any)[2].(map[string]any)["tool_calls"].([]any)
		for i, added := range got["messages"].([]any)[2].(map[string]any)["tool_calls"].([]any) {
			calls[i].(map[string]any)["index"] = added.(map[string]any)["index"]
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("the provider got\n%v\nwant\n%v", got, want)
		}
	}
	calls := []aigateway.ToolCall{{ID: "call-mock-1", Name: "lookup", Arguments: `{"b": "<x>"}`}, {ID: "call-mock-2", Name: "read", Arguments: "not finis"}}

	response, err := c.Chat(t.Context(), call)
	if err != nil {
		t.Fatal(err)
	}
	if response.Content == nil || *response.Content != "mock-1 " || response.FinishReason != "tool_calls" || !slices.Equal(response.ToolCalls, calls) || response.Usage == nil {
		t.Errorf("got %+v", response)
	}
	arrived(call.AttemptID, false)

	// The same as a stream, under another id: the mock counts the requests of one.
	streamed := scripted("")
	call.Messages[6].Parts[0].Text = strings.Replace(call.Messages[6].Parts[0].Text, call.AttemptID.String(), streamed.AttemptID.String(), 1)
	call.AttemptID = streamed.AttemptID
	events, err := run(t, c, call)
	if !errors.Is(err, io.EOF) {
		t.Fatal(err)
	}
	var assembled []aigateway.ToolCall
	var finish aigateway.StreamEvent
	for _, event := range events {
		delta, ok := event.(aigateway.Delta)
		if !ok {
			if finish == nil {
				finish = event
			}
			continue
		}
		for _, piece := range delta.ToolCalls {
			if piece.Index == len(assembled) && piece.ID != "" && piece.Name != "" {
				assembled = append(assembled, aigateway.ToolCall{ID: piece.ID, Name: piece.Name})
			} else if piece.Index != len(assembled)-1 || piece.ID+piece.Name != "" {
				t.Fatalf("piece %+v after %d calls", piece, len(assembled))
			}
			assembled[piece.Index].Arguments += piece.Arguments
		}
	}
	if content, _ := text(events); content != "mock-1 " || !slices.Equal(assembled, calls) {
		t.Errorf("got %q, %+v", content, assembled)
	}
	if want := (aigateway.Finish{Reason: "tool_calls", Served: response.Served}); finish != aigateway.StreamEvent(want) {
		t.Errorf("finish %+v", finish)
	}
	arrived(call.AttemptID, true)
}

// TestPinnedRouteRefusals: the four ways in which Bifrost refuses a route. The configuration has a
// provider that the key does not allow, and a model on the key that no key of the provider has.
func TestPinnedRouteRefusals(t *testing.T) {
	c := pinned(t)
	const policy, gateway, refused = aigateway.FaultPolicy, aigateway.FaultGateway, aigateway.ReasonRouteRefused
	for name, test := range map[string]struct {
		route           aigateway.Route
		platform, other aigateway.Error // with a purpose, and for a customer
	}{
		"model not on the key": {aigateway.Route{Provider: "mock-upstream", Model: "mock-chat-3"},
			aigateway.Error{FaultDomain: policy, Reason: refused, UpstreamStatus: 403}, aigateway.Error{FaultDomain: policy, Reason: refused, UpstreamStatus: 403}},
		"provider not on the key": {aigateway.Route{Provider: "mock-second", Model: "mock-chat-1"},
			aigateway.Error{FaultDomain: policy, Reason: refused, UpstreamStatus: 403}, aigateway.Error{FaultDomain: policy, Reason: refused, UpstreamStatus: 403}},
		"no key has the model": {aigateway.Route{Provider: "mock-upstream", Model: "mock-chat-2"},
			aigateway.Error{FaultDomain: policy, Reason: refused, UpstreamStatus: 400}, aigateway.Error{FaultDomain: policy, Reason: refused, UpstreamStatus: 400}},
		"provider not declared": {aigateway.Route{Provider: "nobody", Model: "mock-chat-1"},
			aigateway.Error{FaultDomain: gateway, Reason: refused, UpstreamStatus: 400}, aigateway.Error{FaultDomain: gateway, UpstreamStatus: 400}},
	} {
		for _, purpose := range []aigateway.Purpose{aigateway.PurposeProbe, aigateway.PurposeDriftCheck, ""} {
			want := test.platform
			if purpose == "" {
				want = test.other
			}
			call := scripted("")
			call.Purpose = purpose
			call.Route.Provider, call.Route.Model = test.route.Provider, test.route.Model
			response, err := c.Chat(t.Context(), call)
			if got := failed(t, response, err); got != want {
				t.Errorf("%s, %q: got %+v, want %+v", name, purpose, got, want)
			}
			if events, err := run(t, c, call); len(events) != 0 || portError(err) != want {
				t.Errorf("%s, %q, stream: got %+v, want %+v", name, purpose, portError(err), want)
			}
			if n := len(upstream(t, call.AttemptID.String())); n != 0 {
				t.Errorf("%s: %d upstream requests", name, n)
			}
		}
	}

	// The customer's own content makes a request that Bifrost cannot read. The route is good.
	unreadable := scripted("")
	unreadable.Tools = []aigateway.Tool{{Name: "f", Parameters: json.RawMessage(`{"type":"object","required":5}`)}}
	response, err := c.Chat(t.Context(), unreadable)
	if got := failed(t, response, err); got != (aigateway.Error{FaultDomain: gateway, UpstreamStatus: 400}) {
		t.Errorf("unreadable: got %+v", got)
	}
	call := scripted("")
	call.Purpose = aigateway.PurposeProbe
	if _, err := c.Chat(t.Context(), call); err != nil {
		t.Errorf("the good route: %v", err)
	}
	// A wrong key is not a refused route.
	response, err = withKey(c, "sk-bf-dev-only-unknown").Chat(t.Context(), call)
	if got := failed(t, response, err); got != (aigateway.Error{FaultDomain: policy, UpstreamStatus: 401}) {
		t.Errorf("wrong key: got %+v", got)
	}
}

// TestPinnedCanaryNotRefused: the key allows every model, so it is not the key of the template.
func TestPinnedCanaryNotRefused(t *testing.T) {
	c := pinned(t)
	if report := c.Inspect(t.Context()); report.Liveness != "" || report.Canaries["managed-default"] != "not_refused" {
		t.Errorf("got %+v", report)
	}
	if c.Health(t.Context()) == nil {
		t.Error("the gateway is ready")
	}
}

// rewriting changes the query of the bulk route on its way to Bifrost.
type rewriting func(url.Values)

func (change rewriting) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Path == "/api/logs" {
		r = r.Clone(r.Context())
		query := r.URL.Query()
		change(query)
		r.URL.RawQuery = query.Encode()
	}
	return http.DefaultTransport.RoundTrip(r)
}

func TestPinnedPlatformCalls(t *testing.T) {
	c, e := pinned(t), pinnedEvidence(t)
	from := time.Now()
	const reported = `"usage":{"prompt":1000,"completion":500,"cached":200,"reasoning":30,"cache_write":50}`
	var want []aigateway.PlatformCall
	for _, purpose := range []aigateway.Purpose{aigateway.PurposeProbe, "", aigateway.PurposeCanary, aigateway.PurposeDriftCheck, aigateway.PurposeProbe} {
		call := scripted(reported)
		if len(want) == 3 {
			call = scripted(`"status":500`)
		}
		call.Purpose = purpose
		before := time.Now().Truncate(time.Microsecond)
		_, _ = c.Chat(t.Context(), call)
		evidence := terminal(t, e, call.AttemptID)
		evidence.UpstreamStatus = 0
		if purpose != "" {
			want = append(want, aigateway.PlatformCall{AttemptID: call.AttemptID, StartedAt: before, Purpose: purpose, Evidence: evidence})
		}
	}
	to := time.Now()

	list := func(e *Evidence, purposes ...aigateway.Purpose) ([]aigateway.PlatformCall, error) {
		got, err := e.ListEvidence(t.Context(), from, to, purposes)
		for i := range got {
			// The clocks of the two containers are one, so the start is just after the call was made.
			if i < len(want) && len(purposes) == 3 && !got[i].StartedAt.Before(want[i].StartedAt) && got[i].StartedAt.Sub(want[i].StartedAt) < time.Second {
				got[i].StartedAt = want[i].StartedAt
			}
		}
		return got, err
	}
	got, err := list(e, allPurposes...)
	if err != nil || !reflect.DeepEqual(got, want) || want[0].Evidence.Usage.TotalTokens != 1500 || want[3].Evidence.Succeeded {
		t.Errorf("got  %+v, %v\nwant %+v", got, err, want)
	}
	if got, err := list(e, aigateway.PurposeCanary); err != nil || len(got) != 1 || got[0].AttemptID != want[1].AttemptID {
		t.Errorf("one purpose: %+v, %v", got, err)
	}

	paged := pinnedEvidence(t)
	paged.http.Transport = rewriting(func(q url.Values) { q.Set("limit", "1") })
	if got, err := list(paged, allPurposes...); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("pages of one row: %+v, %v", got, err)
	}

	// Bifrost does not say that it could not read a filter. The adapter must notice it.
	for name, change := range map[string]rewriting{
		"purpose": func(q url.Values) { q.Del("metadata_purpose") },
		"start":   func(q url.Values) { q.Set("start_time", "yesterday") },
	} {
		blind := pinnedEvidence(t)
		blind.http.Transport = change
		// The start is late, so that the calls above are outside the window.
		start := from
		if name == "start" {
			start = to
		}
		if got, err := blind.ListEvidence(t.Context(), start, to.Add(time.Second), allPurposes); err == nil || got != nil {
			t.Errorf("without the filter %s: %d calls, %v", name, len(got), err)
		}
	}
}

// TestPinnedConfigurationChanged: every setting that Core relies on is another one.
func TestPinnedConfigurationChanged(t *testing.T) {
	got, err := pinnedEvidence(t).CheckConfiguration(t.Context())
	want := []string{"pricing_url", "model_parameters_url", "enforce_auth_on_inference", "allow_direct_keys", "disable_content_logging",
		"hidden_request_types", "skills", "prompt_folders"}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("got %q, %v", got, err)
	}
}
