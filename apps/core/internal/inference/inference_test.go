package inference

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/rtlbd/bdrouter/apps/core/internal/aigateway"
	"github.com/rtlbd/bdrouter/apps/core/internal/billing"
)

// chatFunc is a fake gateway.
type chatFunc func(context.Context, aigateway.ChatRequest) (aigateway.ChatResponse, error)

func (f chatFunc) Chat(ctx context.Context, r aigateway.ChatRequest) (aigateway.ChatResponse, error) {
	return f(ctx, r)
}

func TestDispatchDrainsAfterDisconnect(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		customer, disconnect := context.WithCancel(t.Context())
		gateway := chatFunc(func(call context.Context, _ aigateway.ChatRequest) (aigateway.ChatResponse, error) {
			disconnect()
			time.Sleep(time.Minute)
			return aigateway.ChatResponse{FinishReason: "stop"}, call.Err()
		})
		r, timedOut, err := dispatch(customer, gateway, aigateway.ChatRequest{}, 2*time.Minute, func() { t.Error("closed") })
		if err != nil || timedOut || r.FinishReason != "stop" {
			t.Errorf("got %+v, timed out %v, error %v", r, timedOut, err)
		}
	})
}

func TestDispatchStoresTheCauseBeforeItCloses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var order []string
		start := time.Now()
		gateway := chatFunc(func(call context.Context, _ aigateway.ChatRequest) (aigateway.ChatResponse, error) {
			<-call.Done()
			order = append(order, "closed")
			return aigateway.ChatResponse{}, &aigateway.Error{FaultDomain: aigateway.FaultGateway, Reason: aigateway.ReasonOutcomeUnknown}
		})
		_, timedOut, err := dispatch(t.Context(), gateway, aigateway.ChatRequest{}, time.Minute, func() {
			time.Sleep(time.Second) // a slow database
			order = append(order, "stored")
		})
		if !timedOut || err == nil || !slices.Equal(order, []string{"stored", "closed"}) || time.Since(start) != 61*time.Second {
			t.Errorf("timed out %v, error %v, order %q, after %s", timedOut, err, order, time.Since(start))
		}
	})
}

func TestClassify(t *testing.T) {
	const caller, policy, provider, gateway = aigateway.FaultCaller, aigateway.FaultPolicy, aigateway.FaultProvider, aigateway.FaultGateway
	for _, test := range []struct {
		domain  aigateway.FaultDomain
		reason  aigateway.Reason
		status  int
		code    string
		outcome billing.Outcome
		alert   bool
	}{
		{caller, "", 400, "invalid_request", billing.OutcomeUpstreamError, false},
		{caller, aigateway.ReasonContextLength, 400, "context_length_exceeded", billing.OutcomeUpstreamError, false},
		{provider, aigateway.ReasonContentFilter, 400, "content_filter", billing.OutcomeUpstreamError, false},
		{provider, "", 502, "upstream_error", billing.OutcomeUpstreamError, false},
		{provider, "new reason", 502, "upstream_error", billing.OutcomeUpstreamError, false},
		{provider, aigateway.ReasonRateLimited, 429, "rate_limit_exceeded", billing.OutcomeUpstreamError, false},
		{provider, aigateway.ReasonCredentials, 503, "service_unavailable", billing.OutcomePlatformError, true},
		{provider, aigateway.ReasonTimeout, 504, "upstream_timeout", billing.OutcomeTimeout, false},
		{policy, "", 503, "service_unavailable", billing.OutcomeGatewayError, true},
		{policy, aigateway.ReasonPolicyLimit, 503, "service_unavailable", billing.OutcomeGatewayError, true},
		{gateway, "", 502, "upstream_error", billing.OutcomeGatewayError, true},
		{gateway, aigateway.ReasonUnreachable, 503, "service_unavailable", billing.OutcomeGatewayError, true},
		{gateway, aigateway.ReasonCapNotEnforced, 502, "upstream_error", billing.OutcomeGatewayError, true},
		{"", "", 502, "upstream_error", billing.OutcomeGatewayError, true},
		{gateway, aigateway.ReasonOutcomeUnknown, 502, "upstream_error", "", true},
	} {
		f := classify(&aigateway.Error{FaultDomain: test.domain, Reason: test.reason})
		if f.answer.Status != test.status || f.answer.Code != test.code || f.outcome != test.outcome || f.alert != "" != test.alert ||
			f.unknown != (test.reason == aigateway.ReasonOutcomeUnknown) {
			t.Errorf("%s, %s: got %+v", test.domain, test.reason, f)
		}
	}
}

func TestEncodeChat(t *testing.T) {
	id := uuid.MustParse("019b4f00-0000-7000-8000-000000000001")
	const head = `{"id":"chatcmpl-019b4f00-0000-7000-8000-000000000001","object":"chat.completion","created":1797724800,"model":"public/slug",`
	for name, test := range map[string]struct {
		response aigateway.ChatResponse
		usage    *aigateway.Usage
		want     string
	}{
		"plain": {
			aigateway.ChatResponse{Content: ptr("hello"), FinishReason: "stop", Served: aigateway.ServedRoute{Provider: "p", Model: "internal"}},
			&aigateway.Usage{InputTokens: 12, OutputTokens: 9, TotalTokens: 21},
			`"choices":[{"index":0,"message":{"role":"assistant","content":"hello"},"finish_reason":"stop"}],` +
				`"usage":{"prompt_tokens":12,"completion_tokens":9,"total_tokens":21}}`,
		},
		"token details": {
			aigateway.ChatResponse{Content: ptr("hello"), FinishReason: "length"},
			&aigateway.Usage{InputTokens: 12, CachedReadTokens: 5, CachedWriteTokens: 1, OutputTokens: 9, ReasoningTokens: 4, TotalTokens: 21},
			`"choices":[{"index":0,"message":{"role":"assistant","content":"hello"},"finish_reason":"length"}],` +
				`"usage":{"prompt_tokens":12,"completion_tokens":9,"total_tokens":21,` +
				`"prompt_tokens_details":{"cached_tokens":5},"completion_tokens_details":{"reasoning_tokens":4}}}`,
		},
		"refusal without usage": {
			aigateway.ChatResponse{Refusal: ptr("no")}, nil,
			`"choices":[{"index":0,"message":{"role":"assistant","content":null,"refusal":"no"},"finish_reason":null}]}`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := json.Marshal(encodeChat(id, "public/slug", time.Unix(1797724800, 0), test.response, test.usage))
			if err != nil || string(got) != head+test.want {
				t.Errorf("got  %s\nwant %s\nerror %v", got, head+test.want, err)
			}
		})
	}
}
