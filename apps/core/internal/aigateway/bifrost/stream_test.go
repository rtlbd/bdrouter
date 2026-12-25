package bifrost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rtlbd/bdrouter/apps/core/internal/aigateway"
)

// Chunks as the pinned image sends them (CT-05, CT-06, CT-09), with text that must be dropped.
const (
	routed      = `"extra_fields":{"request_type":"` + marker + `","routing_info":{"provider":"a-provider","model":"vendor/a-model","key":"` + marker + `"}}`
	firstChunk  = `{"id":"` + marker + `","choices":[{"index":0,"delta":{"role":"assistant","content":"Dha"},"finish_reason":null,"logprobs":null}],"usage":null,` + routed + `}`
	secondChunk = `{"id":"` + marker + `","choices":[{"index":0,"delta":{"content":"ka বাংলা"},"finish_reason":null}],"usage":null,` + routed + `}`
	finalChunk  = `{"model":"` + marker + `","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":120,"prompt_tokens_details":{"cached_read_tokens":80,"cached_tokens":80},"completion_tokens":40,"completion_tokens_details":{"reasoning_tokens":24},"total_tokens":160},` + routed + `}`

	idleTimeout = `{"is_bifrost_error":true,"error":{"error":"` + marker + `","message":"` + marker + `"},"extra_fields":{"routing_info":{"provider":"a-provider"}%s}}`
)

var (
	delta1     = aigateway.Delta{Content: "Dha"}
	delta2     = aigateway.Delta{Content: "ka বাংলা"}
	finish     = aigateway.Finish{Reason: "stop", Served: aigateway.ServedRoute{Provider: "a-provider", Model: "vendor/a-model"}}
	finalUsage = aigateway.StreamUsage{Usage: aigateway.Usage{InputTokens: 120, CachedReadTokens: 80, OutputTokens: 40, ReasoningTokens: 24, TotalTokens: 160}}
	lost       = aigateway.Error{FaultDomain: aigateway.FaultGateway, Reason: aigateway.ReasonOutcomeUnknown, UpstreamStatus: 200}
)

// sse builds a stream of events. A text that begins with a colon or a field name is sent as it is.
func sse(events ...string) string {
	var b strings.Builder
	for _, e := range events {
		if strings.HasPrefix(e, ":") || strings.HasPrefix(e, "event:") {
			b.WriteString(e)
		} else {
			fmt.Fprintf(&b, "data: %s\n\n", e)
		}
	}
	return b.String()
}

func streaming(text string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, text)
	}
}

// drain reads the stream to its end and closes it. It leaves out Progress, which has a test of
// its own.
func drain(t *testing.T, s aigateway.ChatStream) ([]aigateway.StreamEvent, error) {
	t.Helper()
	defer func() { _ = s.Close() }()
	var events []aigateway.StreamEvent
	for {
		e, err := s.Next()
		if err == nil && e != (aigateway.Progress{}) {
			events = append(events, e)
		}
		if err == nil {
			continue
		}
		if again, sameErr := s.Next(); again != nil || !errors.Is(sameErr, err) {
			t.Errorf("after %v, Next returned %v, %v", err, again, sameErr)
		}
		var known *aigateway.Error
		if !errors.Is(err, io.EOF) && !errors.As(err, &known) {
			t.Errorf("an error that is not of the port: %v", err)
		}
		return events, err
	}
}

// portError returns the error of the port by value, or the zero value for io.EOF.
func portError(err error) aigateway.Error {
	var e *aigateway.Error
	if errors.As(err, &e) {
		return *e
	}
	return aigateway.Error{}
}

func TestStream(t *testing.T) {
	estimate := &aigateway.Usage{InputTokens: 30, OutputTokens: 7, TotalTokens: 37, Estimated: true}
	idle := aigateway.Error{FaultDomain: aigateway.FaultProvider, Reason: aigateway.ReasonTimeout, Retryable: true}
	provider := aigateway.Error{FaultDomain: aigateway.FaultProvider, Retryable: true, UpstreamStatus: 502}
	billed := func(e aigateway.Error, u *aigateway.Usage) aigateway.Error { e.BilledUsage = u; return e }
	const estimated = `,"billed_usage":{"prompt_tokens":30,"completion_tokens":7,"total_tokens":37,"estimation":{"prompt":true,"completion":true,"tokenizer":"x"}}`
	noCap := aigateway.Error{FaultDomain: aigateway.FaultGateway, Reason: aigateway.ReasonCapNotEnforced, UpstreamStatus: 200}

	for name, test := range map[string]struct {
		text string
		want []aigateway.StreamEvent
		err  aigateway.Error // zero: the stream is complete
	}{
		"complete": {
			sse(firstChunk, ": heartbeat\n", secondChunk, ": heartbeat\n: heartbeat\n", finalChunk, "[DONE]"),
			[]aigateway.StreamEvent{delta1, delta2, finish, finalUsage}, aigateway.Error{},
		},
		"nothing after the end counts": {
			sse(firstChunk, finalChunk, "[DONE]", secondChunk, "x"), []aigateway.StreamEvent{delta1, finish, finalUsage}, aigateway.Error{},
		},
		// Bifrost forwards a finish reason that comes with text and leaves it out of the last chunk.
		"finish reason with text": {
			sse(`{"choices":[{"index":0,"delta":{"content":"Dha"},"finish_reason":"stop"}],`+routed+`}`,
				`{"choices":[{"index":0,"delta":{},"finish_reason":null}],"usage":{"prompt_tokens":3,"total_tokens":3},`+routed+`}`, "[DONE]"),
			[]aigateway.StreamEvent{delta1, finish, aigateway.StreamUsage{Usage: aigateway.Usage{InputTokens: 3, TotalTokens: 3}}}, aigateway.Error{},
		},
		"the last usage counts": {
			sse(`{"choices":[{"index":0,"delta":{"content":"Dha"}}],"usage":{"prompt_tokens":120,"completion_tokens":1,"total_tokens":121}}`,
				finalChunk, "[DONE]"), []aigateway.StreamEvent{delta1, finish, finalUsage}, aigateway.Error{},
		},
		"zero usage": {
			sse(firstChunk, `{"choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"total_tokens":0},`+routed+`}`, "[DONE]"),
			[]aigateway.StreamEvent{delta1, finish, aigateway.StreamUsage{}}, aigateway.Error{},
		},
		"no usage": {
			sse(firstChunk, `{"choices":[{"index":0,"delta":{},"finish_reason":"length"}],"usage":null}`, "[DONE]"),
			[]aigateway.StreamEvent{delta1, aigateway.Finish{Reason: "length", Served: finish.Served}}, aigateway.Error{},
		},
		"no finish reason": {
			sse(firstChunk, "[DONE]"), []aigateway.StreamEvent{delta1, aigateway.Finish{Served: finish.Served}}, aigateway.Error{},
		},
		"refusal": {
			sse(`{"choices":[{"index":0,"delta":{"refusal":"No."}}]}`, finalChunk, "[DONE]"),
			[]aigateway.StreamEvent{aigateway.Delta{Refusal: "No."}, finish, finalUsage}, aigateway.Error{},
		},
		// Only the first piece of a call has its name; the index says to which call a piece belongs.
		"tool calls": {
			sse(firstChunk, `{"choices":[{"index":0,"delta":{"tool_calls":[{"index":1,"type":"function","id":"c2","function":{"name":"read","arguments":""}}]}}]}`,
				`{"choices":[{"index":0,"delta":{"content":"Dha","tool_calls":[{"index":0,"function":{"arguments":"{\"q"}},{"index":1,"function":{"arguments":"1"}}]}}]}`,
				`{"choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}],`+routed+`}`, "[DONE]"),
			[]aigateway.StreamEvent{delta1, aigateway.Delta{ToolCalls: []aigateway.ToolCallDelta{{Index: 1, ID: "c2", Name: "read"}}},
				aigateway.Delta{Content: "Dha", ToolCalls: []aigateway.ToolCallDelta{{Arguments: `{"q`}, {Index: 1, Arguments: "1"}}},
				aigateway.Finish{Reason: "tool_calls", Served: finish.Served}}, aigateway.Error{},
		},
		"a call of another kind": {
			sse(firstChunk, `{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"type":"custom","id":"c1","custom":{"name":"n","input":""}}]}}]}`, finalChunk, "[DONE]"),
			[]aigateway.StreamEvent{delta1}, lost,
		},
		"without output": {
			sse(`{}`, `{"choices":[]}`, `{"choices":null}`, `{"choices":[{"index":0,"delta":null}]}`, `{"error":null,"choices":[{"index":0,"delta":{"role":"assistant","content":"","reasoning":"`+marker+`"}}]}`,
				`{"choices":[{"index":1,"delta":{"content":"`+marker+`"},"finish_reason":"length"}]}`, finalChunk, "[DONE]"),
			[]aigateway.StreamEvent{finish, finalUsage}, aigateway.Error{},
		},
		"data on several lines, CRLF": {
			"data: {\"choices\":\r\ndata: [{\"index\":0,\"delta\":{\"content\":\"Dha\"}}]}\r\n\r\ndata: [DONE]\r\n\r\n",
			[]aigateway.StreamEvent{delta1, aigateway.Finish{}}, aigateway.Error{},
		},

		// Without the end marker the outcome is unknown, unless the final usage has arrived.
		"nothing":                {"", nil, lost},
		"only heartbeats":        {": heartbeat\n: heartbeat\n", nil, lost},
		"no end marker":          {sse(firstChunk, secondChunk), []aigateway.StreamEvent{delta1, delta2}, lost},
		"no marker after usage":  {sse(firstChunk, finalChunk), []aigateway.StreamEvent{delta1, finish, finalUsage}, lost},
		"incomplete end marker":  {sse(firstChunk) + "data: [DONE]\n", []aigateway.StreamEvent{delta1}, lost},
		"early usage only":       {sse(`{"choices":[{"index":0,"delta":{"content":"Dha"}}],"usage":{"prompt_tokens":9,"completion_tokens":1,"total_tokens":10}}`), []aigateway.StreamEvent{delta1}, lost},
		"not JSON":               {sse(firstChunk, marker, finalChunk, "[DONE]"), []aigateway.StreamEvent{delta1}, lost},
		"wrong shape":            {sse(firstChunk, `{"choices":"x"}`, finalChunk, "[DONE]"), []aigateway.StreamEvent{delta1}, lost},
		"count that is too long": {sse(`{"choices":[],"usage":{"prompt_tokens":99999999999999999999}}`, "[DONE]"), nil, lost},
		"event that is too large": {
			sse(firstChunk, strings.Repeat("x", 5000), finalChunk, "[DONE]"), []aigateway.StreamEvent{delta1}, lost,
		},

		// Error events. Bifrost sends no end marker after them.
		"idle timeout": {
			sse(firstChunk, ": heartbeat\n", fmt.Sprintf(idleTimeout, estimated)), []aigateway.StreamEvent{delta1}, billed(idle, estimate),
		},
		"idle timeout after reported usage": {
			sse(firstChunk, fmt.Sprintf(idleTimeout, `,"billed_usage":{"prompt_tokens":20,"completion_tokens":2,"total_tokens":22}`)),
			[]aigateway.StreamEvent{delta1}, billed(idle, &aigateway.Usage{InputTokens: 20, OutputTokens: 2, TotalTokens: 22}),
		},
		"idle timeout without usage": {sse(firstChunk, fmt.Sprintf(idleTimeout, "")), []aigateway.StreamEvent{delta1}, idle},
		"billed usage of zero":       {sse(fmt.Sprintf(idleTimeout, `,"billed_usage":{"total_tokens":0}`)), nil, idle},
		"deadline": {
			sse(firstChunk, `{"is_bifrost_error":false,"status_code":504,"error":{"type":"request_timed_out","message":"`+marker+`"},"extra_fields":{"routing_info":{"provider":"a-provider"}`+estimated+`}}`),
			[]aigateway.StreamEvent{delta1}, func() aigateway.Error { e := billed(idle, estimate); e.UpstreamStatus = 504; return e }(),
		},
		"error of the provider": {
			sse(firstChunk, `{"is_bifrost_error":false,"status_code":502,"error":{"type":"server_error","message":"`+marker+`"},`+routed+`}`),
			[]aigateway.StreamEvent{delta1}, provider,
		},
		"broken connection to the provider": {
			sse(firstChunk, `{"is_bifrost_error":false,"status_code":502,"error":{"type":"provider_connection_failed","message":"`+marker+`"},`+routed+`}`),
			[]aigateway.StreamEvent{delta1}, provider,
		},
		"error of the provider with billed usage": {
			sse(firstChunk, `{"is_bifrost_error":false,"status_code":502,"error":{"type":"server_error"},"extra_fields":{"routing_info":{"provider":"a-provider"}`+estimated+`}}`),
			[]aigateway.StreamEvent{delta1}, billed(provider, estimate),
		},
		// A crash inside Bifrost is not a timeout, although it carries billed usage as well.
		"fault inside Bifrost": {
			sse(firstChunk, `{"is_bifrost_error":true,"status_code":500,"error":{"type":"server_error","message":"`+marker+`"},"extra_fields":{"routing_info":{"provider":"a-provider"}`+estimated+`}}`),
			[]aigateway.StreamEvent{delta1}, aigateway.Error{FaultDomain: aigateway.FaultGateway, Retryable: true, UpstreamStatus: 500, BilledUsage: estimate},
		},
		"error in another shape": {
			sse(firstChunk, `{"error":"`+marker+`","status_code":502,"extra_fields":{"routing_info":{"provider":"a-provider"}`+estimated+`}}`),
			[]aigateway.StreamEvent{delta1}, billed(provider, estimate),
		},
		// A plugin that fails after the last chunk: the answer and its usage are complete.
		"named error after the usage": {
			sse(firstChunk, finalChunk, "event: error\ndata: {\"error\":\""+marker+"\"}\n\n", "[DONE]"),
			[]aigateway.StreamEvent{delta1, finish, finalUsage}, aigateway.Error{FaultDomain: aigateway.FaultGateway},
		},
		"named error without the field": {
			sse(firstChunk, "event: error\ndata: {\"message\":\""+marker+"\"}\n\n"), []aigateway.StreamEvent{delta1}, aigateway.Error{FaultDomain: aigateway.FaultGateway},
		},

		"cap dropped": {
			sse(`{"choices":[{"index":0,"delta":{"content":"`+marker+`"}}],"extra_fields":{"dropped_compat_plugin_params":["temperature","max_completion_tokens"]}}`, finalChunk, "[DONE]"),
			nil, noCap,
		},
		"another parameter dropped": {
			sse(`{"choices":[{"index":0,"delta":{"content":"Dha"}}],"extra_fields":{"dropped_compat_plugin_params":["temperature"]}}`, finalChunk, "[DONE]"),
			[]aigateway.StreamEvent{delta1, finish, finalUsage}, aigateway.Error{},
		},
		"converted, reported in the last chunk": {
			sse(firstChunk, `{"choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15},"extra_fields":{"converted_request_type":"responses"}}`, "[DONE]"),
			[]aigateway.StreamEvent{delta1}, billed(noCap, &aigateway.Usage{InputTokens: 10, OutputTokens: 5, TotalTokens: 15}),
		},
	} {
		t.Run(name, func(t *testing.T) {
			var calls atomic.Int64
			c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				streaming(test.text)(w, r)
			})
			c.maxResponseBytes = 4000
			s, err := c.ChatStream(t.Context(), chatCall())
			if err != nil {
				t.Fatal(err)
			}
			got, err := drain(t, s)
			if !reflect.DeepEqual(got, test.want) {
				t.Errorf("got  %+v\nwant %+v", got, test.want)
			}
			if (errors.Is(err, io.EOF)) != (test.err == aigateway.Error{}) || !reflect.DeepEqual(portError(err), test.err) {
				t.Errorf("got  %+v, %v\nwant %+v", portError(err), err, test.err)
			}
			if text, _ := json.Marshal(got); strings.Contains(string(text)+err.Error(), marker) {
				t.Errorf("text of the gateway came through: %s, %v", text, err)
			}
			if calls.Load() != 1 {
				t.Errorf("%d requests", calls.Load())
			}
		})
	}
}

func TestStreamRequest(t *testing.T) {
	var got *http.Request
	var body string
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		got, body = r, string(data)
		streaming(sse(finalChunk, "[DONE]"))(w, r)
	})
	s, err := c.ChatStream(t.Context(), chatCall())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := drain(t, s); !errors.Is(err, io.EOF) {
		t.Error(err)
	}
	want := `{"model":"a-provider/vendor/a-model","messages":[{"role":"user","content":"Hello"}],"max_completion_tokens":100,"stream":true}`
	if strings.TrimSpace(body) != want {
		t.Errorf("body\n%s\nwant\n%s", body, want)
	}
	header := http.Header{
		"Content-Type": {"application/json"}, "Content-Length": {fmt.Sprint(len(body))},
		"X-Bf-Vk": {testKey}, "X-Request-Id": {attemptID},
		"Traceparent": {"00-0190000000007000800000000000000b-800000000000000a-01"},
		"X-Bf-Lh-Org": {orgID}, "X-Bf-Lh-Request": {requestID},
	}
	if got.Method != "POST" || got.RequestURI != "/v1/chat/completions" || !reflect.DeepEqual(got.Header, header) {
		t.Errorf("%s %s\n%v\nwant\n%v", got.Method, got.RequestURI, got.Header, header)
	}
}

// noStream returns the error of a stream that must not begin.
func noStream(t *testing.T, s aigateway.ChatStream, err error) aigateway.Error {
	t.Helper()
	var e *aigateway.Error
	if s != nil || !errors.As(err, &e) {
		t.Fatalf("got %v, %v, want an error of the port", s, err)
	}
	if strings.Contains(err.Error(), marker) {
		t.Errorf("text of the gateway came through: %v", err)
	}
	return *e
}

func TestStreamThatDoesNotBegin(t *testing.T) {
	const domain = aigateway.FaultGateway
	for name, test := range map[string]struct {
		handler http.HandlerFunc
		want    aigateway.Error
	}{
		"silent provider without headers": {
			respond(504, `{"is_bifrost_error":true,"status_code":504,"error":{"type":"request_timed_out","message":"`+marker+`"},`+routed+`}`),
			aigateway.Error{FaultDomain: aigateway.FaultProvider, Reason: aigateway.ReasonTimeout, Retryable: true, UpstreamStatus: 504},
		},
		"silent provider with headers": {
			respond(500, fmt.Sprintf(idleTimeout, "")), aigateway.Error{FaultDomain: domain, Retryable: true, UpstreamStatus: 500},
		},
		"error of the provider": {
			respond(429, `{"error":{"type":"requests","code":"rate_limit_exceeded"},`+routed+`}`),
			aigateway.Error{FaultDomain: aigateway.FaultProvider, Reason: aigateway.ReasonRateLimited, Retryable: true, UpstreamStatus: 429},
		},
		"full queue": {
			respond(503, `{"is_bifrost_error":true,"error":{"type":"request_dropped"},"extra_fields":{}}`),
			aigateway.Error{FaultDomain: domain, Reason: aigateway.ReasonUnreachable, Retryable: true, UpstreamStatus: 503},
		},
		"not a stream": {func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"x"}}]}`)
		}, lost},
		"other status": {func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(202)
		}, func() aigateway.Error { e := lost; e.UpstreamStatus = 202; return e }()},
		"redirect": {func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/elsewhere", http.StatusTemporaryRedirect)
		}, aigateway.Error{FaultDomain: domain, UpstreamStatus: 307}},
		"connection cut": {
			func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) },
			aigateway.Error{FaultDomain: domain, Reason: aigateway.ReasonOutcomeUnknown},
		},
	} {
		t.Run(name, func(t *testing.T) {
			var calls atomic.Int64
			c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				test.handler(w, r)
			})
			s, err := c.ChatStream(t.Context(), chatCall())
			if got := noStream(t, s, err); got != test.want {
				t.Errorf("got %+v, want %+v", got, test.want)
			}
			if calls.Load() != 1 {
				t.Errorf("%d requests", calls.Load())
			}
		})
	}
}

func TestStreamThatIsNotSent(t *testing.T) {
	c := newClient(t, func(http.ResponseWriter, *http.Request) { t.Error("a request was sent") })
	call := chatCall()
	call.MaxOutputTokens = aigateway.MinOutputTokens - 1
	s, err := c.ChatStream(t.Context(), call)
	if got := noStream(t, s, err); got != (aigateway.Error{FaultDomain: aigateway.FaultGateway}) {
		t.Errorf("got %+v", got)
	}
	c = clientFor(t, "http://127.0.0.1:1")
	s, err = c.ChatStream(t.Context(), chatCall())
	want := aigateway.Error{FaultDomain: aigateway.FaultGateway, Reason: aigateway.ReasonUnreachable, Retryable: true}
	if got := noStream(t, s, err); got != want {
		t.Errorf("got %+v", got)
	}
}

// slowly sends the pieces one by one, each when the test asks for it, and then waits for the
// end of the connection.
func slowly(pieces ...string) (handler http.HandlerFunc, send chan struct{}, gone chan struct{}) {
	send, gone = make(chan struct{}, len(pieces)), make(chan struct{})
	return func(w http.ResponseWriter, r *http.Request) {
		defer close(gone)
		_, _ = io.Copy(io.Discard, r.Body) // the server notices a disconnect only after the body
		w.Header().Set("Content-Type", "text/event-stream")
		for _, piece := range pieces {
			select {
			case <-send:
			case <-r.Context().Done():
				return
			}
			_, _ = io.WriteString(w, piece)
			_ = http.NewResponseController(w).Flush()
		}
		<-r.Context().Done()
	}, send, gone
}

func isClosed(t *testing.T, gone chan struct{}) {
	t.Helper()
	select {
	case <-gone:
	case <-time.After(5 * time.Second):
		t.Error("the connection stayed open")
	}
}

// Each chunk is handed on when it is there, also when the network cuts a character in two.
func TestStreamIsNotHeldBack(t *testing.T) {
	text := sse(secondChunk)
	cut := strings.Index(text, "বা") + 1
	handler, send, gone := slowly(sse(firstChunk), ": heartbeat\n"+text[:cut], text[cut:])
	s, err := func() (aigateway.ChatStream, error) {
		send <- struct{}{}
		return newClient(t, handler).ChatStream(t.Context(), chatCall())
	}()
	if err != nil {
		t.Fatal(err)
	}
	if e, err := s.Next(); err != nil || !reflect.DeepEqual(e, delta1) {
		t.Fatalf("got %+v, %v", e, err)
	}
	send <- struct{}{}
	time.AfterFunc(50*time.Millisecond, func() { send <- struct{}{} })
	if e, err := s.Next(); err != nil || !reflect.DeepEqual(e, delta2) {
		t.Fatalf("got %+v, %v", e, err)
	}
	if err := errors.Join(s.Close(), s.Close()); err != nil {
		t.Error(err)
	}
	isClosed(t, gone)
	if e, err := s.Next(); portError(err) != lost {
		t.Errorf("after Close: %+v, %v", e, err)
	}
}

func TestCancellationEndsTheStream(t *testing.T) {
	t.Run("before the first chunk", func(t *testing.T) {
		handler, _, gone := slowly(sse(firstChunk))
		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
		defer cancel()
		s, err := newClient(t, handler).ChatStream(ctx, chatCall())
		if got := noStream(t, s, err); got.Reason != aigateway.ReasonOutcomeUnknown {
			t.Errorf("got %+v", got)
		}
		isClosed(t, gone)
	})
	for name, end := range map[string]func(aigateway.ChatStream, context.CancelFunc){
		"by the context": func(_ aigateway.ChatStream, cancel context.CancelFunc) { cancel() },
		"by Close":       func(s aigateway.ChatStream, _ context.CancelFunc) { _ = s.Close() }, // from a timer of Core
	} {
		t.Run(name, func(t *testing.T) {
			handler, send, gone := slowly(sse(firstChunk))
			send <- struct{}{}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			s, err := newClient(t, handler).ChatStream(ctx, chatCall())
			if err != nil {
				t.Fatal(err)
			}
			time.AfterFunc(50*time.Millisecond, func() { end(s, cancel) })
			got, err := drain(t, s)
			if len(got) != 1 || portError(err) != lost {
				t.Errorf("got %+v, %v", got, err)
			}
			isClosed(t, gone)
		})
	}
}

// A model that reasons sends chunks without text for the customer. They show that the provider
// is at work, which the signs of life of Bifrost do not.
func TestProgress(t *testing.T) {
	const reasoning = `{"choices":[{"index":0,"delta":{"reasoning":"` + marker + `"}}]}`
	c := newClient(t, streaming(sse(reasoning, ": heartbeat\n", reasoning, firstChunk, ": heartbeat\n", finalChunk, "[DONE]")))
	s, err := c.ChatStream(t.Context(), chatCall())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	progress := aigateway.Progress{}
	for i, want := range []aigateway.StreamEvent{progress, progress, delta1, progress, finish, finalUsage} {
		if got, err := s.Next(); !reflect.DeepEqual(got, want) || err != nil {
			t.Errorf("event %d: got %+v, %v, want %+v", i, got, err, want)
		}
	}
	if _, err := s.Next(); !errors.Is(err, io.EOF) {
		t.Error(err)
	}
}

// Whatever the gateway sends, the events come in the order of the port, and the stream is
// complete only with the end marker.
func FuzzStream(f *testing.F) {
	f.Add(sse(firstChunk, ": heartbeat\n", secondChunk, finalChunk, "[DONE]"))
	f.Add(sse(firstChunk, fmt.Sprintf(idleTimeout, `,"billed_usage":{"total_tokens":1}`)))
	f.Add(sse(finalChunk, firstChunk, finalChunk, "[DONE]"))
	f.Add(sse(`{"choices":[{"delta":{"content":"\ud83d"},"finish_reason":"x"}],"usage":{"prompt_tokens":-1}}`, "event: error\ndata: []\n\n"))
	f.Fuzz(func(t *testing.T, text string) {
		s := &stream{body: io.NopCloser(nil), cancel: func() {}, events: newEventReader(strings.NewReader(text), 1<<20)}
		events, err := drain(t, s)
		stage := 0
		for _, e := range events {
			next := 0
			switch e := e.(type) {
			case aigateway.Delta:
				if reflect.DeepEqual(e, aigateway.Delta{}) {
					t.Error("an empty delta")
				}
			case aigateway.Finish:
				next = 1
			case aigateway.StreamUsage:
				next = 2
			}
			if next < stage || next > 0 && next == stage {
				t.Errorf("wrong order: %+v", events)
			}
			stage = next
		}
		if errors.Is(err, io.EOF) && (stage == 0 || !strings.Contains(text, endMarker)) {
			t.Errorf("complete after %q: %+v", text, events)
		}
	})
}
