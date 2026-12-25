//go:build integration

package inference

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/rtlbd/bdrouter/apps/core/internal/aigateway"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/httpserver"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/logging"
)

const streamBody = `{"model":"mock-chat-1","stream":true,"messages":[{"role":"user","content":"` + prompt + `"}]}`

var (
	delta  = step{event: aigateway.Delta{Content: "Dhaka"}}
	finish = step{event: aigateway.Finish{Reason: "stop", Served: aigateway.ServedRoute{Provider: "mock-upstream", Model: "mock-chat-1"}}}
	eof    = step{err: io.EOF}
)

func usageStep(u aigateway.Usage) step { return step{event: aigateway.StreamUsage{Usage: u}} }

func broken(e aigateway.Error) step { return step{err: &e} }

// spoken is a complete stream of two pieces of text.
func spoken(text string, input, output int64) []step {
	half := len(text) / 2
	return []step{
		{event: aigateway.Delta{Content: text[:half]}}, {event: aigateway.Delta{Content: text[half:]}}, finish,
		usageStep(aigateway.Usage{InputTokens: input, OutputTokens: output, TotalTokens: input + output}), eof,
	}
}

// streams lets the gateway answer every streaming call with these steps.
func (e *environment) streams(steps ...step) {
	e.onStream(func(ctx context.Context, _ aigateway.ChatRequest) (aigateway.ChatStream, error) {
		return &script{ctx: ctx, steps: steps}, nil
	})
}

func (e *environment) onStream(f func(context.Context, aigateway.ChatRequest) (aigateway.ChatStream, error)) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.play = f
}

// transcript shortens the events of a stream: text, <finish reason>, {usage}, !error code.
func transcript(t *testing.T, r reply) string {
	t.Helper()
	if r.status != 200 || r.header.Get("Content-Type") != "text/event-stream" {
		t.Errorf("got %d %s %s", r.status, r.header.Get("Content-Type"), r.body)
	}
	var short strings.Builder
	for event := range strings.SplitSeq(strings.TrimSuffix(r.body, "\n\n"), "\n\n") {
		data, ok := strings.CutPrefix(event, "data: ")
		if !ok || strings.Contains(data, "\n") {
			t.Errorf("not one data line: %q", event)
		}
		if data == "[DONE]" {
			short.WriteString(" [DONE]")
			continue
		}
		var chunk struct {
			ID      string
			Object  string
			Model   string
			Choices []struct {
				Delta        struct{ Role, Content, Refusal string }
				FinishReason *string `json:"finish_reason"`
			}
			Usage *struct {
				Prompt     int `json:"prompt_tokens"`
				Completion int `json:"completion_tokens"`
			}
			Error *struct{ Type, Code string }
		}
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			t.Errorf("%q: %v", data, err)
		}
		if chunk.Error != nil {
			short.WriteString(" !" + chunk.Error.Type + "/" + chunk.Error.Code)
			continue
		}
		if chunk.ID != "chatcmpl-"+r.id || chunk.Object != "chat.completion.chunk" || chunk.Model != "mock-chat-1" {
			t.Errorf("head of %s", data)
		}
		for _, choice := range chunk.Choices {
			if (choice.Delta.Role == "assistant") != (short.Len() == 0) {
				t.Errorf("role in %s", data)
			}
			short.WriteString(choice.Delta.Content + choice.Delta.Refusal)
			if choice.FinishReason != nil {
				short.WriteString("<" + *choice.FinishReason + ">")
			}
		}
		if chunk.Usage != nil {
			fmt.Fprintf(&short, "{%d+%d}", chunk.Usage.Prompt, chunk.Usage.Completion)
		}
	}
	return short.String()
}

// The gateway sends the finish reason and the usage in one chunk. A customer who did not ask
// for the usage still gets the reason.
func TestStream(t *testing.T) {
	const withUsage = `"stream":true,"stream_options":{"include_usage":true}`
	for name, test := range map[string]struct{ body, want string }{
		"plain":         {streamBody, "Dhaka<stop> [DONE]"},
		"with usage":    {strings.Replace(streamBody, `"stream":true`, withUsage, 1), "Dhaka<stop>{1000+500} [DONE]"},
		"without usage": {strings.Replace(streamBody, `"stream":true`, strings.Replace(withUsage, "e\":true}", "e\":false}", 1), 1), "Dhaka<stop> [DONE]"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnvironment(t)
			var sent aigateway.ChatRequest
			var closed atomic.Bool
			e.onStream(func(ctx context.Context, r aigateway.ChatRequest) (aigateway.ChatStream, error) {
				sent = r
				e.expect("in_flight - - - -", requestRow, r.RequestID)
				time.Sleep(20 * time.Millisecond)
				return &script{ctx: ctx, steps: spoken("Dhaka", 1000, 500), closed: &closed}, nil
			})
			r := e.post(test.body)
			if got := transcript(t, r); got != test.want {
				t.Errorf("got %q, want %q", got, test.want)
			}
			if limit := r.header.Get("X-Bdrouter-Max-Output-Tokens"); limit != "4096" || sent.MaxOutputTokens != 4096 {
				t.Errorf("cap in the header %q, sent %d", limit, sent.MaxOutputTokens)
			}
			if strings.Contains(r.body, "mock-upstream") || !closed.Load() || e.calls.Load() != 1 {
				t.Errorf("closed %v, %d calls, body %s", closed.Load(), e.calls.Load(), r.body)
			}
			// The body ends after the settlement.
			e.expect("settled success 200 - -", requestRow, r.id)
			e.expect("true mock-upstream mock-chat-1 200 true", `SELECT concat_ws(' ', stream::text, served_provider, served_model,
				upstream_status, (ttfb_ms BETWEEN 20 AND duration_ms)::text) FROM inference_requests WHERE id = $1`, r.id)
			e.expect("captured 937500 inline", holdRow, r.id)
			e.expect("1000 500 provider_reported 0.0060000000 - 0.0075000000 937500 5382563 0", usageRow, r.id)
			e.expect("499062500 0 499062500", walletRow)
			e.invariants()
			if log := e.log.String(); strings.Contains(log, prompt) || strings.Contains(log, "Dhaka") || strings.Contains(log, `"level":"ERROR"`) {
				t.Errorf("log:\n%s", log)
			}
		})
	}
}

// TestStreamBranches takes a stream through the failure branches of docs/ARCHITECTURE.md
// section 8.5 while the customer stays.
func TestStreamBranches(t *testing.T) {
	const provider, gateway = aigateway.FaultProvider, aigateway.FaultGateway
	billed := func(input, output int64, estimated bool) *aigateway.Usage {
		return &aigateway.Usage{InputTokens: input, OutputTokens: output, TotalTokens: input + output, Estimated: estimated}
	}
	usage := usageStep(*billed(1000, 500, false))
	const (
		deferred = "held - -"
		released = "released - inline"
		charged  = "captured 937500 inline"
		done     = " [DONE]"
	)
	for name, test := range map[string]struct {
		steps    []step
		want     string // the transcript
		request  string
		hold     string
		usage    string // "" is none
		deferral string // "" is none
		alert    string
	}{
		"refusal of the model": {
			[]step{{event: aigateway.Delta{Refusal: "no"}}, finish, usage, eof}, "no<stop>" + done,
			"settled success 200 - -", charged, "1000 500 provider_reported", "", "",
		},
		"content filter without text": {
			[]step{{event: aigateway.Finish{Reason: "content_filter"}}, usage, eof}, "<content_filter>" + done,
			"settled content_filtered 200 - -", charged, "1000 500 provider_reported", "", "",
		},
		"no finish reason": {
			[]step{delta, usage, eof}, "Dhaka" + done, "settled success 200 - -", charged, "1000 500 provider_reported", "", "",
		},

		// Usage unknown is never free (branch 9).
		"no usage":        {[]step{delta, finish, eof}, "Dhaka<stop>" + done, "settling - 200 - -", deferred, "", "estimate_allowed success 10 10", "usage_unknown"},
		"zero usage":      {[]step{delta, finish, usageStep(*billed(0, 0, false)), eof}, "Dhaka<stop>" + done, "settling - 200 - -", deferred, "", "estimate_allowed success 10 10", "usage_unknown"},
		"estimated usage": {[]step{delta, finish, usageStep(*billed(1000, 500, true)), eof}, "Dhaka<stop>" + done, "settling - 200 - -", deferred, "", "estimate_allowed success 10 10", "usage_unknown"},
		"negative usage":  {[]step{delta, finish, usageStep(*billed(1000, -5, false)), eof}, "Dhaka<stop>" + done, "settling - 200 - -", deferred, "", "estimate_allowed success 10 10", "usage_invalid"},
		"nothing at all":  {[]step{eof}, done, "settling - 200 - -", deferred, "", "estimate_allowed success 0 10", "usage_unknown"},
		"output above the cap": {
			[]step{delta, finish, usageStep(*billed(1000, 4097, false)), eof}, "Dhaka<stop>{1000+4097}" + done,
			"settling - 200 - -", deferred, "", "manual_review success 10 10", "output_above_cap",
		},
		"charge above the hold": {
			[]step{delta, finish, usageStep(*billed(5000, 4096, false)), eof}, "Dhaka<stop>{5000+4096}" + done,
			"settled success 200 - -", "captured 6682500 inline", "5000 4096 provider_reported", "", "overage",
		},

		// The usage came, and only the end marker is missing.
		"broken after the usage": {[]step{delta, finish, usage, {err: unknownOutcome}}, "Dhaka<stop>" + done, "settled success 200 - -", charged, "1000 500 provider_reported", "", ""},
		"broken after zero usage": {
			[]step{delta, finish, usageStep(*billed(0, 0, false)), {err: unknownOutcome}}, "Dhaka<stop> !upstream_error/upstream_error",
			"settling - 200 upstream_error gateway_connection_lost", deferred, "", "provider_usage_only gateway_error 10 10", "outcome_unknown",
		},

		// The gateway ends a silent stream (branch 8).
		"idle, usage reported": {
			[]step{delta, broken(aigateway.Error{FaultDomain: provider, Reason: aigateway.ReasonTimeout, BilledUsage: billed(1000, 500, false)})},
			"Dhaka !upstream_error/upstream_timeout", "settled timeout 200 upstream_timeout -", charged, "1000 500 provider_reported", "", "",
		},
		"idle, usage estimated": {
			[]step{delta, broken(aigateway.Error{FaultDomain: provider, Reason: aigateway.ReasonTimeout, BilledUsage: billed(1000, 500, true)})},
			"Dhaka !upstream_error/upstream_timeout", "settled timeout 200 upstream_timeout -", charged, "1000 500 gateway_estimated", "", "",
		},
		"idle, estimate above the hold": {
			[]step{delta, broken(aigateway.Error{FaultDomain: provider, Reason: aigateway.ReasonTimeout, BilledUsage: billed(1000, 9000, true)})},
			"Dhaka !upstream_error/upstream_timeout", "settled timeout 200 upstream_timeout -", "captured 5382563 inline", "1000 9000 gateway_estimated", "", "",
		},
		"idle, reported above the cap": {
			[]step{delta, broken(aigateway.Error{FaultDomain: provider, Reason: aigateway.ReasonTimeout, BilledUsage: billed(1000, 4097, false)})},
			"Dhaka !upstream_error/upstream_timeout", "settling - 200 upstream_timeout -", deferred, "", "manual_review timeout 10 10", "output_above_cap",
		},
		"idle, usage impossible": {
			[]step{delta, broken(aigateway.Error{FaultDomain: provider, Reason: aigateway.ReasonTimeout, BilledUsage: billed(1000, -1, false)})},
			"Dhaka !upstream_error/upstream_timeout", "released timeout 200 upstream_timeout -", released, "", "", "usage_invalid",
		},
		"idle, usage zero": {
			[]step{delta, broken(aigateway.Error{FaultDomain: provider, Reason: aigateway.ReasonTimeout, BilledUsage: &aigateway.Usage{}})},
			"Dhaka !upstream_error/upstream_timeout", "released timeout 200 upstream_timeout -", released, "", "", "",
		},
		"idle, no usage": {
			[]step{delta, broken(aigateway.Error{FaultDomain: provider, Reason: aigateway.ReasonTimeout})},
			"Dhaka !upstream_error/upstream_timeout", "released timeout 200 upstream_timeout -", released, "", "", "",
		},

		// The provider breaks the stream (branch 18).
		"truncated": {
			[]step{delta, broken(aigateway.Error{FaultDomain: provider, UpstreamStatus: 500})},
			"Dhaka !upstream_error/upstream_error", "released upstream_error 200 upstream_error -", released, "", "", "",
		},
		"truncated, billed all the same": {
			[]step{delta, broken(aigateway.Error{FaultDomain: provider, BilledUsage: billed(1000, 500, true)})},
			"Dhaka !upstream_error/upstream_error", "released upstream_error 200 upstream_error -", released, "1000 500 gateway_estimated", "", "",
		},
		"truncated, billed above the cap": {
			[]step{delta, broken(aigateway.Error{FaultDomain: provider, BilledUsage: billed(1000, 4097, false)})},
			"Dhaka !upstream_error/upstream_error", "released upstream_error 200 upstream_error -", released, "1000 4097 provider_reported", "", "output_above_cap",
		},
		"provider limits the rate": {
			[]step{delta, broken(aigateway.Error{FaultDomain: provider, Reason: aigateway.ReasonRateLimited, UpstreamStatus: 429})},
			"Dhaka !rate_limit_error/rate_limit_exceeded", "released upstream_error 200 rate_limit_exceeded -", released, "", "", "",
		},
		"gateway fault": {
			[]step{delta, broken(aigateway.Error{FaultDomain: gateway})},
			"Dhaka !upstream_error/upstream_error", "released gateway_error 200 upstream_error -", released, "", "", "gateway_fault",
		},
		"cap dropped": {
			[]step{delta, finish, usage, broken(aigateway.Error{FaultDomain: gateway, Reason: aigateway.ReasonCapNotEnforced})},
			"Dhaka<stop> !upstream_error/upstream_error", "released gateway_error 200 upstream_error -", released, "", "", "output_cap_not_enforced",
		},

		// Nobody knows how the call ended (branch 2a).
		"connection lost": {
			[]step{delta, {err: unknownOutcome}}, "Dhaka !upstream_error/upstream_error",
			"settling - 200 upstream_error gateway_connection_lost", deferred, "", "provider_usage_only gateway_error 10 10", "outcome_unknown",
		},
		"an error that the port does not know": {
			[]step{delta, {err: io.ErrUnexpectedEOF}}, "Dhaka !upstream_error/upstream_error",
			"settling - 200 upstream_error gateway_connection_lost", deferred, "", "provider_usage_only gateway_error 10 10", "outcome_unknown",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnvironment(t)
			e.streams(test.steps...)
			body := streamBody
			if strings.Contains(test.want, "{") || strings.Contains(name, "usage") {
				body = strings.Replace(body, "{", `{"stream_options":{"include_usage":true},`, 1)
			}
			r := e.post(body)
			want := test.want
			if test.hold == charged && strings.HasSuffix(want, done) && body != streamBody {
				want = strings.TrimSuffix(want, done) + "{1000+500}" + done
			}
			if got := transcript(t, r); got != want {
				t.Errorf("got %q, want %q", got, want)
			}
			e.expect(test.request, requestRow, r.id)
			e.expect(test.hold, holdRow, r.id)
			usage := e.text(usageRow, r.id)
			if test.usage == "" && usage != "none" || !strings.HasPrefix(usage, test.usage) {
				t.Errorf("usage record %s, want %q", usage, test.usage)
			}
			if test.deferral != "" {
				e.expect(test.deferral, deferralRow, r.id)
			}
			if test.alert != "" {
				e.alerted(test.alert)
			}
			e.expect("0", `SELECT count(*)::text FROM usage_records WHERE estimated <> (usage_source = 'gateway_estimated')`)
			e.invariants()
			// Without a cap that holds, the next hold would be no upper bound. Nothing else stops a route.
			next := e.post(streamBody)
			if name == "cap dropped" || test.alert == "output_above_cap" {
				next.expect(t, 503, "model_unavailable")
				e.alerted("route_stopped")
			} else if next.status != 200 && next.status != 402 && !strings.Contains(next.body, "upstream_error") {
				t.Errorf("the next request: %d %s", next.status, next.body)
			}
		})
	}
}

// Before the first event an error is an ordinary answer with its own status.
func TestStreamFailsBeforeItStarts(t *testing.T) {
	timeout := &aigateway.Error{FaultDomain: aigateway.FaultProvider, Reason: aigateway.ReasonTimeout, UpstreamStatus: 504}
	silent := &aigateway.Error{FaultDomain: aigateway.FaultGateway, UpstreamStatus: 500} // headers, and then nothing
	billed := &aigateway.Error{
		FaultDomain: aigateway.FaultProvider, Reason: aigateway.ReasonTimeout,
		BilledUsage: &aigateway.Usage{InputTokens: 1000, OutputTokens: 500, TotalTokens: 1500},
	}
	for name, test := range map[string]struct {
		opening error
		steps   []step
		status  int
		code    string
		request string
		hold    string
		usage   string
	}{
		"provider timeout":        {timeout, nil, 504, "upstream_timeout", "released timeout 504 upstream_timeout -", "released - inline", "none"},
		"silent before a chunk":   {silent, nil, 502, "upstream_error", "released gateway_error 502 upstream_error -", "released - inline", "none"},
		"error as first event":    {nil, []step{{err: timeout}}, 504, "upstream_timeout", "released timeout 504 upstream_timeout -", "released - inline", "none"},
		"billed without an event": {nil, []step{{err: billed}}, 504, "upstream_timeout", "released timeout 504 upstream_timeout -", "released - inline", "1000 500 provider_reported 0.0000000000 0.0060000000"},
		"connection lost":         {unknownOutcome, nil, 502, "upstream_error", "settling - 502 upstream_error gateway_connection_lost", "held - -", "none"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnvironment(t)
			e.onStream(func(ctx context.Context, _ aigateway.ChatRequest) (aigateway.ChatStream, error) {
				if test.opening != nil {
					return nil, test.opening
				}
				return &script{ctx: ctx, steps: test.steps}, nil
			})
			r := e.post(streamBody)
			r.expect(t, test.status, test.code)
			if kind := r.header.Get("Content-Type"); kind != "application/json" {
				t.Errorf("content type %s", kind)
			}
			e.expect(test.request, requestRow, r.id)
			e.expect(test.hold, holdRow, r.id)
			if got := e.text(usageRow, r.id); !strings.HasPrefix(got, test.usage) {
				t.Errorf("usage record %s, want %s", got, test.usage)
			}
			e.invariants()
		})
	}
}

// open sends a streaming request and returns its body once the headers are there, and the
// function that disconnects.
func (e *environment) open(ctx context.Context) (*http.Response, context.CancelFunc, error) {
	customer, disconnect := context.WithCancel(ctx)
	r, err := http.NewRequestWithContext(customer, http.MethodPost, e.server.URL+"/v1/chat/completions", strings.NewReader(streamBody))
	if err != nil {
		e.t.Fatal(err)
	}
	r.Header.Set("Authorization", "Bearer "+e.key)
	response, err := e.server.Client().Do(r)
	return response, disconnect, err
}

// closed waits until the only request has left the hands of the server, and returns its id.
func (e *environment) closed() string {
	e.t.Helper()
	for range 200 {
		if e.text("SELECT count(*)::text FROM inference_requests WHERE status IN ('settled', 'released', 'settling')") == "1" {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	return e.text("SELECT id::text FROM inference_requests")
}

// A customer who leaves changes the outcome and nothing else, whenever that is.
func TestStreamIsDrainedAfterDisconnect(t *testing.T) {
	const noticed = 200 * time.Millisecond
	usage := usageStep(aigateway.Usage{InputTokens: 1000, OutputTokens: 500, TotalTokens: 1500})
	idle := broken(aigateway.Error{FaultDomain: aigateway.FaultProvider, Reason: aigateway.ReasonTimeout, BilledUsage: &aigateway.Usage{
		InputTokens: 1000, OutputTokens: 500, TotalTokens: 1500,
	}})
	for name, test := range map[string]struct {
		before  time.Duration // how long the gateway waits before it answers
		leaveAt int           // the step before which the customer leaves; -1 is before the answer
		steps   []step
		request string
		hold    string
	}{
		"before the answer":         {noticed, -1, []step{delta, finish, usage, eof}, "settled client_cancelled - - -", "captured 937500 inline"},
		"after the first event":     {0, 1, []step{delta, delta, finish, usage, eof}, "settled client_cancelled 200 - -", "captured 937500 inline"},
		"before the finish reason":  {0, 2, []step{delta, delta, finish, usage, eof}, "settled client_cancelled 200 - -", "captured 937500 inline"},
		"before the usage":          {0, 2, []step{delta, finish, usage, eof}, "settled client_cancelled 200 - -", "captured 937500 inline"},
		"before the end":            {0, 3, []step{delta, finish, usage, eof}, "settled client_cancelled 200 - -", "captured 937500 inline"},
		"and there is no usage":     {0, 1, []step{delta, finish, eof}, "settling - 200 - -", "held - -"},
		"and the stream goes quiet": {0, 1, []step{delta, idle}, "settled timeout 200 upstream_timeout -", "captured 937500 inline"},
		"and the provider fails":    {0, 1, []step{delta, broken(aigateway.Error{FaultDomain: aigateway.FaultProvider})}, "released upstream_error 200 upstream_error -", "released - inline"},
		"and the gateway dies":      {0, 1, []step{delta, {err: unknownOutcome}}, "settling - 200 upstream_error gateway_connection_lost", "held - -"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnvironment(t)
			leave := make(chan struct{})
			steps := append([]step(nil), test.steps...)
			if test.leaveAt >= 0 {
				steps[test.leaveAt].do = func() { close(leave); time.Sleep(noticed) }
			}
			e.onStream(func(ctx context.Context, _ aigateway.ChatRequest) (aigateway.ChatStream, error) {
				if test.leaveAt < 0 {
					close(leave)
				}
				time.Sleep(test.before)
				return &script{ctx: ctx, steps: steps}, ctx.Err()
			})
			customer, cancel := context.WithCancel(t.Context())
			go func() { <-leave; cancel() }()
			response, disconnect, err := e.open(customer)
			defer disconnect()
			if err == nil {
				_, _ = io.Copy(io.Discard, response.Body)
				_ = response.Body.Close()
			}
			id := e.closed()
			e.expect(test.request, requestRow, id)
			e.expect(test.hold, holdRow, id)
			if test.hold == "held - -" && !strings.Contains(test.request, "lost") {
				e.expect("estimate_allowed client_cancelled 10 10", deferralRow, id)
			}
			e.invariants()
		})
	}
}

// Somebody who does not read must not hold the model up: the stream would then run into Core's
// own limit, after which hardly anything is charged.
func TestStreamToACustomerWhoDoesNotRead(t *testing.T) {
	e := newEnvironment(t)
	const pieces = 2000
	steps := make([]step, 0, pieces+3)
	for range pieces {
		steps = append(steps, step{event: aigateway.Delta{Content: strings.Repeat("x", 16<<10)}})
	}
	steps = append(steps, finish, usageStep(aigateway.Usage{InputTokens: 1000, OutputTokens: 500, TotalTokens: 1500}), eof)
	e.streams(steps...)
	conn, err := net.Dial("tcp", e.server.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	start := time.Now()
	_, _ = fmt.Fprintf(conn, "POST /v1/chat/completions HTTP/1.1\r\nHost: x\r\nAuthorization: Bearer %s\r\nContent-Length: %d\r\n\r\n%s", e.key, len(streamBody), streamBody)
	id := e.closed()
	if took := time.Since(start); took > 8*time.Second {
		t.Errorf("settled after %s", took)
	}
	e.expect("settled client_cancelled 200 - -", requestRow, id)
	e.expect("captured 937500 inline", holdRow, id)
	e.invariants()
}

func TestStreamLimitsOfCore(t *testing.T) {
	forever := step{wait: time.Hour}
	for name, test := range map[string]struct {
		opens   bool
		steps   []step
		status  int
		request string
		rule    string
		alert   string
	}{
		// The wait for the headers of the gateway counts: it sends none before the first output.
		"no answer": {false, nil, 504, "settling - 504 upstream_timeout core_backstop_timeout", "provider_usage_only timeout 0 10", "backstop_timeout"},
		"no event":  {true, []step{forever}, 504, "settling - 504 upstream_timeout core_backstop_timeout", "provider_usage_only timeout 0 10", "backstop_timeout"},
		"silence": {
			true, []step{delta, forever}, 200, "settling - 200 upstream_timeout core_idle_timeout", "provider_usage_only timeout 10 10", "core_idle_timeout",
		},
		// A model that reasons sends no text for a while, and this is no silence.
		"progress": {
			true, []step{
				delta, {wait: 200 * time.Millisecond, event: aigateway.Progress{}}, {wait: 200 * time.Millisecond, event: aigateway.Progress{}},
				finish, usageStep(aigateway.Usage{InputTokens: 1000, OutputTokens: 500, TotalTokens: 1500}), eof,
			}, 200, "settled success 200 - -", "", "",
		},
		"without end": {
			true, []step{{wait: 50 * time.Millisecond, event: aigateway.Delta{Content: "x"}}}, 200,
			"settling - 200 upstream_timeout core_backstop_timeout", "", "backstop_timeout",
		},
		"silence after the usage": {
			true, []step{delta, finish, usageStep(aigateway.Usage{InputTokens: 1000, OutputTokens: 500, TotalTokens: 1500}), forever}, 200,
			"settled success 200 - -", "", "",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnvironment(t)
			e.exec("UPDATE system_settings SET value = '1' WHERE key = 'max_request_duration'")
			e.service.streamIdle = 300 * time.Millisecond
			ended := make(chan string, 1)
			e.onStream(func(ctx context.Context, r aigateway.ChatRequest) (aigateway.ChatStream, error) {
				context.AfterFunc(ctx, func() {
					ended <- e.text("SELECT coalesce(termination_cause, '-') FROM inference_requests WHERE id = $1", r.RequestID)
				})
				if !test.opens {
					<-ctx.Done()
					return nil, unknownOutcome
				}
				return &script{ctx: ctx, steps: test.steps}, nil
			})
			r := e.post(streamBody)
			cause := <-ended
			if test.status == 504 {
				r.expect(t, 504, "upstream_timeout")
			} else if got := transcript(t, r); strings.HasPrefix(test.request, "settled") != strings.HasSuffix(got, " [DONE]") ||
				strings.HasPrefix(test.request, "settling") != strings.HasSuffix(got, " !upstream_error/upstream_timeout") {
				t.Errorf("got %s", got)
			}
			e.expect(test.request, requestRow, r.id)
			if test.alert != "" {
				e.alerted(test.alert)
				if !strings.HasSuffix(test.request, cause) {
					t.Errorf("when the connection was closed, the stored cause was %s", cause)
				}
			}
			if test.rule != "" {
				e.expect(test.rule, deferralRow, r.id)
			}
			e.invariants()
		})
	}
}

func TestStreamRenewsItsLease(t *testing.T) {
	const lease = "SELECT extract(epoch FROM lease_until - created_at)::text FROM wallet_reservations"
	long := func() []step {
		return []step{delta, {wait: time.Second, event: finish.event}, usageStep(aigateway.Usage{InputTokens: 1000, OutputTokens: 500, TotalTokens: 1500}), eof}
	}
	t.Run("while it runs", func(t *testing.T) {
		t.Parallel()
		e := newEnvironment(t)
		e.service.leaseRenewal = 100 * time.Millisecond
		var at string
		steps := long()
		steps[1].do = func() { at = e.text(lease) }
		e.streams(steps...)
		r := e.post(streamBody)
		if at < "360.5" || at > "362" {
			t.Errorf("after a second the lease ends %s s after the reservation", at)
		}
		e.expect("settled success 200 - -", requestRow, r.id)
		if strings.Contains(e.log.String(), "lease_lost") {
			t.Error("the end of the request looks like a lost lease")
		}
	})
	t.Run("until it is lost", func(t *testing.T) {
		t.Parallel()
		e := newEnvironment(t)
		e.service.leaseRenewal = 100 * time.Millisecond
		steps := long()
		steps[0].do = func() { e.exec("UPDATE wallet_reservations SET lease_owner = 'another process'") }
		e.streams(steps...)
		r := e.post(streamBody)
		if got := transcript(t, r); got != "Dhaka<stop> [DONE]" {
			t.Errorf("got %s", got)
		}
		e.expect("settled success 200 - -", requestRow, r.id)
		if n := strings.Count(e.log.String(), "lease_lost"); n != 1 {
			t.Errorf("%d alerts", n)
		}
		e.invariants()
	})
}

// A streamed answer is complete before the money is settled. It must not wait for a database
// that is away, and the hold must survive.
func TestStreamWithoutADatabaseAtTheEnd(t *testing.T) {
	e := newEnvironment(t)
	e.exec("REVOKE INSERT ON ledger_entries FROM bdrouter_app")
	r := e.post(streamBody)
	if got := transcript(t, r); got != "Dhaka<stop> [DONE]" {
		t.Errorf("got %s", got)
	}
	e.expect("in_flight - - - -", requestRow, r.id)
	e.expect("held - -", holdRow, r.id)
	e.alerted("settlement_failed")
	e.invariants()
}

// The renewal of the lease can hang as well. The customer gets the end of the answer all the
// same, and one who closes the connection at [DONE], as clients do, has cancelled nothing.
func TestStreamEndsForTheCustomerBeforeItIsSettled(t *testing.T) {
	e := newEnvironment(t)
	e.service.leaseRenewal = 20 * time.Millisecond
	steps := spoken("Dhaka", 1000, 500)
	steps[1].do = func() { e.exec("BEGIN"); e.exec("SELECT 1 FROM wallet_reservations FOR UPDATE") }
	steps[2].wait = 200 * time.Millisecond // a renewal waits for the lock now
	e.streams(steps...)
	start := time.Now()
	response, disconnect, err := e.open(t.Context())
	defer disconnect()
	if err != nil {
		t.Fatal(err)
	}
	last := ""
	for lines := bufio.NewScanner(response.Body); last != "data: [DONE]" && lines.Scan(); {
		last = lines.Text()
	}
	if took := time.Since(start); last != "data: [DONE]" || took > 2*time.Second {
		t.Errorf("the stream ended with %q after %s", last, took)
	}
	disconnect()
	_ = response.Body.Close()
	time.Sleep(200 * time.Millisecond) // the server notices
	e.exec("ROLLBACK")
	id := e.closed()
	e.expect("settled success 200 - -", requestRow, id)
	e.expect("captured 937500 inline", holdRow, id)
	if strings.Contains(e.log.String(), "lease_lost") {
		t.Error("the end of the request looks like a lost lease")
	}
	e.invariants()
}

// When the process has to stop and the grace period is over, a request that still runs is
// told, its cause is stored, and its hold goes to the worker.
func TestShutdownAfterTheGracePeriod(t *testing.T) {
	for name, test := range map[string]struct {
		body    string
		request string
		rule    string
	}{
		"stream":      {streamBody, "settling - 200 service_unavailable core_shutdown", "provider_usage_only platform_error 10 10"},
		"not started": {streamBody, "settling - 503 service_unavailable core_shutdown", "provider_usage_only platform_error 0 10"},
		"no stream":   {validBody, "settling - 503 service_unavailable core_shutdown", "provider_usage_only platform_error 0 10"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnvironment(t)
			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			steps := []step{delta, {wait: time.Hour, do: nil}}
			if name == "not started" {
				steps = steps[1:]
			}
			e.onStream(func(call context.Context, _ aigateway.ChatRequest) (aigateway.ChatStream, error) {
				time.AfterFunc(100*time.Millisecond, stop)
				return &script{ctx: call, steps: steps}, nil
			})
			e.onChat(func(call context.Context, _ aigateway.ChatRequest) (aigateway.ChatResponse, error) {
				stop()
				<-call.Done()
				return aigateway.ChatResponse{}, unknownOutcome
			})
			log := logging.New(e.log, slog.LevelDebug)
			group, err := httpserver.Listen(ctx, log, httpserver.Listener{Name: "inference", Addr: "127.0.0.1:0", Handler: httpserver.Surface{
				Name: "inference", Routes: e.service.Routes(), WriteError: httpserver.WriteOpenAIError,
				MaxBodyBytes: 10_000, Log: log, Metrics: httpserver.NewMetrics(prometheus.NewRegistry()),
			}.Handler()})
			if err != nil {
				t.Fatal(err)
			}
			served := make(chan error, 1)
			go func() { served <- group.Serve(ctx, 300*time.Millisecond) }()
			e.server.URL = "http://" + group.Addr("inference")
			r := e.post(test.body)
			if name == "stream" {
				if got := transcript(t, r); got != "Dhaka !api_error/service_unavailable" {
					t.Errorf("got %s", got)
				}
			} else {
				r.expect(t, 503, "service_unavailable")
			}
			if err := <-served; err == nil {
				t.Error("the process reports a clean stop")
			}
			e.expect(test.request, requestRow, r.id)
			e.expect(test.rule, deferralRow, r.id)
			e.alerted("core_shutdown")
			e.invariants()
		})
	}
}

var createdAt = regexp.MustCompile(`"created":\d+`)

// The exact bytes that a customer gets. Nothing else may ever leave Core on this path.
func TestStreamBytes(t *testing.T) {
	e := newEnvironment(t)
	e.streams([]step{
		{event: aigateway.Delta{Content: "a\nb"}}, finish,
		usageStep(aigateway.Usage{InputTokens: 12, CachedReadTokens: 5, CachedWriteTokens: 1, OutputTokens: 9, ReasoningTokens: 4, TotalTokens: 21}), eof,
	}...)
	r := e.post(strings.Replace(streamBody, "{", `{"stream_options":{"include_usage":true},`, 1))
	got := createdAt.ReplaceAllString(strings.ReplaceAll(r.body, r.id, "ID"), `"created":NOW`)
	const head = `data: {"id":"chatcmpl-ID","object":"chat.completion.chunk","created":NOW,"model":"mock-chat-1","choices":`
	want := head + `[{"index":0,"delta":{"role":"assistant","content":"a\nb"},"finish_reason":null}]}` + "\n\n" +
		head + `[{"index":0,"delta":{},"finish_reason":"stop"}]}` + "\n\n" +
		head + `[],"usage":{"prompt_tokens":12,"completion_tokens":9,"total_tokens":21,` +
		`"prompt_tokens_details":{"cached_tokens":5},"completion_tokens_details":{"reasoning_tokens":4}}}` + "\n\ndata: [DONE]\n\n"
	if got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}

// TestStreamMoneyUnderChaos runs streams that end in every way against one wallet, with
// customers who leave at any moment, while the connections to the database are cut.
func TestStreamMoneyUnderChaos(t *testing.T) {
	const requests, workers = 300, 20
	e := newEnvironment(t)
	e.service.leaseRenewal = 5 * time.Millisecond
	e.exec("SET ROLE NONE") // only the superuser may cut connections
	pause := func(s step) step { s.wait = rand.N(10 * time.Millisecond); return s }
	usage := aigateway.Usage{InputTokens: 1000, OutputTokens: 500, TotalTokens: 1500}
	e.onStream(func(ctx context.Context, _ aigateway.ChatRequest) (aigateway.ChatStream, error) {
		time.Sleep(rand.N(10 * time.Millisecond))
		ends := [][]step{
			{finish, usageStep(usage), eof}, {finish, usageStep(usage), eof}, {finish, usageStep(usage), {err: unknownOutcome}},
			{finish, eof}, {{err: unknownOutcome}}, {broken(aigateway.Error{FaultDomain: aigateway.FaultProvider})},
			{broken(aigateway.Error{FaultDomain: aigateway.FaultProvider, Reason: aigateway.ReasonTimeout, BilledUsage: &usage})},
		}
		steps := []step{}
		for _, s := range append([]step{delta, delta}, ends[rand.N(len(ends))]...) {
			steps = append(steps, pause(s))
		}
		return &script{ctx: ctx, steps: steps}, nil
	})
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			select {
			case <-stop:
				return
			case <-time.After(100 * time.Millisecond):
				e.exec(`SELECT pg_terminate_backend(pid) FROM pg_stat_activity
					WHERE datname = current_database() AND pid <> pg_backend_pid()`)
			}
		}
	}()
	var group sync.WaitGroup
	var complete, partial atomic.Int64
	for worker := range workers {
		group.Go(func() {
			for range requests / workers {
				response, disconnect, err := e.open(t.Context())
				if err != nil {
					t.Error(err)
					continue
				}
				if worker%4 == 0 { // some customers leave
					time.AfterFunc(rand.N(30*time.Millisecond), disconnect)
				}
				last := ""
				for lines := bufio.NewScanner(response.Body); lines.Scan(); {
					if lines.Text() != "" {
						last = lines.Text()
					}
				}
				_ = response.Body.Close()
				disconnect()
				if last == "data: [DONE]" {
					complete.Add(1)
				} else {
					partial.Add(1)
				}
			}
		})
	}
	group.Wait()
	close(stop)
	<-stopped
	e.server.Close()
	t.Logf("%d complete, %d not", complete.Load(), partial.Load())
	e.pool.Reset()
	t.Log(e.text(`SELECT string_agg(s, ', ') FROM (SELECT concat_ws(' ', r.status, r.outcome, h.status, count(*)) AS s
		FROM inference_requests r JOIN wallet_reservations h ON h.request_id = r.id GROUP BY r.status, r.outcome, h.status) x`))
	if complete.Load() == 0 || partial.Load() == 0 {
		t.Error("the mixture shows nothing")
	}
	if log := e.log.String(); strings.Contains(log, "hold_already_closed") || strings.Contains(log, "lease_lost") {
		t.Error("something that succeeded was taken for the work of another actor")
	}
	e.expect("0", `SELECT count(*)::text FROM inference_requests r FULL JOIN wallet_reservations h ON h.request_id = r.id
		WHERE r.id IS NULL OR h.id IS NULL OR NOT r.stream
		   OR (h.status = 'captured') <> (r.status = 'settled') OR (h.status = 'released') <> (r.status = 'released')`)
	e.expect("true", `SELECT (500000000 - balance_micros = 937500 * (SELECT count(*) FROM wallet_reservations WHERE status = 'captured'))::text FROM wallets`)
	e.invariants()
}
