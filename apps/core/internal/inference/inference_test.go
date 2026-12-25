package inference

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync/atomic"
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

// fakeGateway is a gateway of two functions.
type fakeGateway struct {
	chatFunc
	stream func(context.Context, aigateway.ChatRequest) (aigateway.ChatStream, error)
}

func (g fakeGateway) ChatStream(ctx context.Context, r aigateway.ChatRequest) (aigateway.ChatStream, error) {
	return g.stream(ctx, r)
}

// script is a stream that a test writes down step by step. Its last step repeats, as the port
// demands of an error.
type script struct {
	ctx   context.Context
	steps []step
	// closed is set by Close.
	closed *atomic.Bool
}

// step waits, or fails when the call is closed meanwhile; then it runs a function and gives an
// event or an error.
type step struct {
	wait  time.Duration
	do    func()
	event aigateway.StreamEvent
	err   error
}

func (s *script) Next() (aigateway.StreamEvent, error) {
	now := s.steps[0]
	if len(s.steps) > 1 {
		s.steps = s.steps[1:]
	}
	select {
	case <-time.After(now.wait):
	case <-s.ctx.Done():
	}
	if now.do != nil {
		now.do()
	}
	if s.ctx.Err() != nil {
		return nil, unknownOutcome
	}
	return now.event, now.err
}

func (s *script) Close() error {
	if s.closed != nil {
		s.closed.Store(true)
	}
	return nil
}

var unknownOutcome = &aigateway.Error{FaultDomain: aigateway.FaultGateway, Reason: aigateway.ReasonOutcomeUnknown}

func TestDispatchDrainsAfterDisconnect(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		customer, disconnect := context.WithCancel(t.Context())
		gateway := chatFunc(func(call context.Context, _ aigateway.ChatRequest) (aigateway.ChatResponse, error) {
			disconnect()
			time.Sleep(time.Minute)
			return aigateway.ChatResponse{FinishReason: "stop"}, call.Err()
		})
		r, closedByCore, err := dispatch(customer, gateway, aigateway.ChatRequest{},
			limits{total: 2 * time.Minute, beforeClose: func(billing.Cause) { t.Error("closed") }})
		if err != nil || closedByCore != "" || r.FinishReason != "stop" {
			t.Errorf("got %+v, closed by Core %q, error %v", r, closedByCore, err)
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
		_, closedByCore, err := dispatch(t.Context(), gateway, aigateway.ChatRequest{}, limits{total: time.Minute, beforeClose: func(c billing.Cause) {
			time.Sleep(time.Second) // a slow database
			order = append(order, "stored")
			if c != billing.CauseBackstopTimeout {
				t.Errorf("cause %q", c)
			}
		}})
		if closedByCore != billing.CauseBackstopTimeout || err == nil || !slices.Equal(order, []string{"stored", "closed"}) || time.Since(start) != 61*time.Second {
			t.Errorf("closed by Core %q, error %v, order %q, after %s", closedByCore, err, order, time.Since(start))
		}
	})
}

// TestWatch shows when Core gives up a stream whose events arrive after the given pauses. The
// port hides the signs of life of the gateway, so nothing but an event can reset the timer.
func TestWatch(t *testing.T) {
	const idle, total, grace = 90 * time.Second, 5 * time.Minute, 200 * time.Second
	for name, test := range map[string]struct {
		pauses  []time.Duration
		stopped bool // the grace period of the process ends
		want    billing.Cause
		after   time.Duration
	}{
		"a complete stream":        {[]time.Duration{4 * time.Minute, time.Second}, false, "", 4*time.Minute + time.Second},
		"no answer at all":         {[]time.Duration{time.Hour}, false, billing.CauseBackstopTimeout, total},
		"silence after an event":   {[]time.Duration{2 * time.Minute, time.Hour}, false, billing.CauseIdleTimeout, 2*time.Minute + idle},
		"each event starts anew":   {[]time.Duration{0, 80 * time.Second, 80 * time.Second, time.Hour}, false, billing.CauseIdleTimeout, 160*time.Second + idle},
		"an endless stream":        {slices.Repeat([]time.Duration{10 * time.Second}, 100), false, billing.CauseBackstopTimeout, total},
		"the process has to stop":  {slices.Repeat([]time.Duration{10 * time.Second}, 100), true, billing.CauseShutdown, grace},
		"stopped before an answer": {[]time.Duration{time.Hour}, true, billing.CauseShutdown, grace},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var stored []billing.Cause
				start, over := time.Now(), make(chan struct{})
				if test.stopped {
					time.AfterFunc(grace, func() { close(over) })
				}
				var call context.Context
				ready := make(chan struct{})
				call, w := newWatch(t.Context(), limits{total: total, idle: idle, graceOver: over, beforeClose: func(c billing.Cause) {
					<-ready
					if call.Err() != nil {
						t.Error("the call was closed before its cause was stored")
					}
					stored = append(stored, c)
				}})
				close(ready)
				for _, pause := range test.pauses {
					select {
					case <-time.After(pause):
						w.event()
						continue
					case <-call.Done():
					}
					break
				}
				after := time.Since(start)
				if got := w.stop(); got != test.want || w.stop() != got || after != test.after {
					t.Errorf("got %q after %s, want %q after %s", got, after, test.want, test.after)
				}
				if test.want == "" && len(stored) > 0 || test.want != "" && !slices.Equal(stored, []billing.Cause{test.want}) {
					t.Errorf("stored %q", stored)
				}
				if call.Err() == nil {
					t.Error("the context of the call was not freed")
				}
			})
		})
	}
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
		{policy, aigateway.ReasonRouteRefused, 503, "service_unavailable", billing.OutcomeGatewayError, true},
		{gateway, "", 502, "upstream_error", billing.OutcomeGatewayError, true},
		{gateway, aigateway.ReasonUnreachable, 503, "service_unavailable", billing.OutcomeGatewayError, true},
		{gateway, aigateway.ReasonCapNotEnforced, 502, "upstream_error", billing.OutcomeGatewayError, true},
		{"", "", 502, "upstream_error", billing.OutcomeGatewayError, true},
		{gateway, aigateway.ReasonOutcomeUnknown, 502, "upstream_error", billing.OutcomeGatewayError, true},
	} {
		f := classify(&aigateway.Error{FaultDomain: test.domain, Reason: test.reason})
		if f.answer.Status != test.status || f.answer.Code != test.code || f.outcome != test.outcome || f.alert != "" != test.alert ||
			f.cause == billing.CauseConnectionLost != (test.reason == aigateway.ReasonOutcomeUnknown) {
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

// Core closing a call explains an unknown outcome, and nothing else.
func TestExplain(t *testing.T) {
	billed := &aigateway.Error{FaultDomain: aigateway.FaultProvider, Reason: aigateway.ReasonTimeout, BilledUsage: &aigateway.Usage{OutputTokens: 1}}
	for _, test := range []struct {
		err     error
		closed  billing.Cause
		cause   billing.Cause
		status  int
		outcome billing.Outcome
		alert   string
		fault   aigateway.FaultDomain
	}{
		{unknownOutcome, "", billing.CauseConnectionLost, 502, billing.OutcomeGatewayError, "outcome_unknown", aigateway.FaultGateway},
		{errors.New("not an error of the port"), "", billing.CauseConnectionLost, 502, billing.OutcomeGatewayError, "outcome_unknown", aigateway.FaultGateway},
		{unknownOutcome, billing.CauseBackstopTimeout, billing.CauseBackstopTimeout, 504, billing.OutcomeTimeout, "backstop_timeout", aigateway.FaultGateway},
		{unknownOutcome, billing.CauseIdleTimeout, billing.CauseIdleTimeout, 504, billing.OutcomeTimeout, "core_idle_timeout", aigateway.FaultGateway},
		{unknownOutcome, billing.CauseShutdown, billing.CauseShutdown, 503, billing.OutcomePlatformError, "core_shutdown", ""},
		{billed, billing.CauseIdleTimeout, "", 504, billing.OutcomeTimeout, "", aigateway.FaultProvider},
	} {
		f := explain(test.err, test.closed)
		if f.cause != test.cause || f.answer.Status != test.status || f.outcome != test.outcome || f.alert != test.alert || f.upstream.FaultDomain != test.fault {
			t.Errorf("%v, %q: got %+v", test.err, test.closed, f)
		}
	}
}
