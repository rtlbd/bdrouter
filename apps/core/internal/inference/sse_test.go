package inference

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/rtlbd/bdrouter/apps/core/internal/aigateway"
)

func TestEventStream(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		customer, leave := context.WithCancel(t.Context())
		w := httptest.NewRecorder()
		out := newEventStream(w, customer, leave, time.Now().Add(time.Hour))
		out.wait() // returns although nothing was sent
		if out.started() || len(w.Header()) > 0 {
			t.Error("started without an event")
		}
		c := newChunks(uuid.MustParse("019b4f00-0000-7000-8000-000000000001"), "public/slug", time.Unix(1797724800, 0))
		out.send(c.delta(aigateway.Delta{Content: "one\n\ndata: [DONE]\r"}))
		synctest.Wait()
		if !w.Flushed || !strings.Contains(w.Body.String(), "one") {
			t.Error("the first event waits for the next one")
		}
		out.send(c.delta(aigateway.Delta{Refusal: "no"}))
		out.send(c.finish("stop"))
		out.send(c.usage(aigateway.Usage{InputTokens: 12, OutputTokens: 9, TotalTokens: 21}))
		out.finish(func() {
			if strings.HasSuffix(w.Body.String(), "data: [DONE]\n\n") || !strings.Contains(w.Body.String(), "total_tokens") {
				t.Errorf("before the last event the customer has %q", w.Body.String())
			}
		})
		out.wait()

		const head = `data: {"id":"chatcmpl-019b4f00-0000-7000-8000-000000000001","object":"chat.completion.chunk","created":1797724800,"model":"public/slug","choices":`
		want := head + `[{"index":0,"delta":{"role":"assistant","content":"one\n\ndata: [DONE]\r"},"finish_reason":null}]}` + "\n\n" +
			head + `[{"index":0,"delta":{"refusal":"no"},"finish_reason":null}]}` + "\n\n" +
			head + `[{"index":0,"delta":{},"finish_reason":"stop"}]}` + "\n\n" +
			head + `[],"usage":{"prompt_tokens":12,"completion_tokens":9,"total_tokens":21}}` + "\n\n" +
			"data: [DONE]\n\n"
		if got := w.Body.String(); got != want {
			t.Errorf("got\n%s\nwant\n%s", got, want)
		}
		if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "text/event-stream" || w.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("got %d %v", w.Code, w.Header())
		}
		if customer.Err() != nil {
			t.Error("the customer was given up")
		}
	})
}

// slowWriter accepts one write each time it is allowed to.
type slowWriter struct {
	httptest.ResponseRecorder
	delay time.Duration
	err   error
}

func (w *slowWriter) Write(p []byte) (int, error) {
	time.Sleep(w.delay)
	if w.err != nil {
		return 0, w.err
	}
	return w.ResponseRecorder.Write(p)
}

// Whatever the customer does, adding an event takes no time, and in the end nothing is left.
func TestEventStreamGivesSlowCustomersUp(t *testing.T) {
	for name, test := range map[string]struct {
		writer *slowWriter
		events int
	}{
		"does not keep up":   {&slowWriter{delay: 10 * time.Second}, 50_000},
		"connection broken":  {&slowWriter{err: errors.New("broken pipe")}, 10},
		"takes far too long": {&slowWriter{delay: 2 * time.Minute}, 10},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				customer, leave := context.WithCancel(t.Context())
				test.writer.ResponseRecorder = *httptest.NewRecorder()
				start := time.Now()
				out := newEventStream(test.writer, customer, leave, start.Add(time.Minute))
				for range test.events {
					out.send(strings.Repeat("x", 100))
				}
				out.finish(func() { t.Error("the customer has not got everything else") })
				if time.Since(start) != 0 {
					t.Errorf("the model had to wait %s for the customer", time.Since(start))
				}
				out.wait()
				if customer.Err() == nil {
					t.Error("the customer was not given up")
				}
				if n := bytes.Count(test.writer.Body.Bytes(), []byte("data: ")); n >= test.events && test.events > 10 {
					t.Error("everything was sent")
				}
				if len(out.pending) > maxPending {
					t.Errorf("%d bytes are pending", len(out.pending))
				}
			})
		})
	}
}
