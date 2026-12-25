//go:build e2e

package e2e

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	mockupstream "github.com/rtlbd/bdrouter/tests/mock-upstream"
)

// Exit criteria 5 and 6 of Phase 2 (docs/DEVELOPMENT_ROADMAP.md section 5.1): streams of every
// kind through the real gateway, with its real time limits.

// reading is a streamed answer that a test reads line by line.
type reading struct {
	t        *testing.T
	began    time.Time
	response *http.Response
	lines    *bufio.Reader

	raw    strings.Builder // every byte of the body so far
	events []string        // the data of the events
	at     []time.Duration // when each of them came
	err    error           // how the body ended; nil is an orderly end
}

// stream sends a streaming request and returns when the status has come. It does not judge it.
func stream(t *testing.T, ctx context.Context, body object) *reading {
	t.Helper()
	body["stream"] = true
	request, err := newRequest(ctx, body)
	if err != nil {
		t.Fatal(err)
	}
	s := &reading{t: t, began: time.Now()}
	client := http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
	if s.response, err = client.Do(request); err != nil { //nolint:bodyclose // the cleanup below closes it
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.response.Body.Close() })
	s.lines = bufio.NewReader(s.response.Body)
	return s
}

func (s *reading) id() string { return s.response.Header.Get("X-Request-Id") }

// next waits for one more event and reports whether it came.
func (s *reading) next() bool {
	for {
		line, err := s.lines.ReadString('\n')
		s.raw.WriteString(line)
		if err != nil {
			if err.Error() != "EOF" {
				s.err = err
			}
			return false
		}
		if data, isData := strings.CutPrefix(line, "data: "); isData {
			s.events, s.at = append(s.events, strings.TrimSuffix(data, "\n")), append(s.at, time.Since(s.began))
			return true
		}
	}
}

// rest reads to the end.
func (s *reading) rest() {
	for s.next() {
	}
}

// transcript checks every byte of the answer and returns it in short: the text of the deltas,
// <finish reason>, {prompt+completion}, !error code and [DONE]. What the test does not know is
// an error, so nothing of the gateway can pass unseen.
func (s *reading) transcript() string {
	s.t.Helper()
	if s.response.StatusCode != http.StatusOK || s.response.Header.Get("Content-Type") != "text/event-stream" {
		s.t.Fatalf("got %d, %v", s.response.StatusCode, s.response.Header)
	}
	onlyDocumentedHeaders(s.t, reply{header: s.response.Header})
	var whole, short strings.Builder
	for i, event := range s.events {
		fmt.Fprintf(&whole, "data: %s\n\n", event)
		if event == "[DONE]" {
			short.WriteString(event)
			continue
		}
		short.WriteString(s.shorten(i, event))
	}
	// No heartbeat, no event name, no other line.
	if raw := s.raw.String(); raw != whole.String() {
		s.t.Errorf("more than events of data:\n%q", raw)
	}
	for _, text := range []string{marker, "bifrost", "extra_fields", "mock-upstream", "chatcmpl-mock"} {
		if strings.Contains(strings.ToLower(s.raw.String()), text) {
			s.t.Errorf("the stream contains %q:\n%s", text, s.raw.String())
		}
	}
	return short.String()
}

func (s *reading) shorten(i int, event string) string {
	s.t.Helper()
	var failure struct {
		Error struct{ Message, Type, Code string } `json:"error"`
	}
	if strings.HasPrefix(event, `{"error":`) {
		if err := json.Unmarshal([]byte(event), &failure); err != nil || failure.Error.Message == "" || failure.Error.Type == "" {
			s.t.Errorf("event %d: %v, %s", i, err, event)
		}
		return "!" + failure.Error.Code
	}
	var chunk struct {
		Created int64
		Choices []struct {
			Delta        struct{ Content string }
			FinishReason *string `json:"finish_reason"`
		}
		Usage *struct {
			Prompt     int64 `json:"prompt_tokens"`
			Completion int64 `json:"completion_tokens"`
		}
	}
	if err := json.Unmarshal([]byte(event), &chunk); err != nil {
		s.t.Errorf("event %d: %v, %s", i, err, event)
		return "?"
	}
	if age := time.Since(time.Unix(chunk.Created, 0)); age < 0 || age > 10*time.Minute {
		s.t.Errorf("event %d: created %d", i, chunk.Created)
	}
	// The event is rebuilt from what the documentation of the API names, and must be the same.
	head := fmt.Sprintf(`{"id":"chatcmpl-%s","object":"chat.completion.chunk","created":%d,"model":"mock-chat-1","choices":[`, s.id(), chunk.Created)
	short, tail := "", "]}"
	switch {
	case chunk.Usage != nil:
		tail = fmt.Sprintf(`],"usage":{"prompt_tokens":%d,"completion_tokens":%d,"total_tokens":%d}}`,
			chunk.Usage.Prompt, chunk.Usage.Completion, chunk.Usage.Prompt+chunk.Usage.Completion)
		short = fmt.Sprintf("{%d+%d}", chunk.Usage.Prompt, chunk.Usage.Completion)
	case len(chunk.Choices) == 1 && chunk.Choices[0].FinishReason != nil:
		tail = fmt.Sprintf(`{"index":0,"delta":{},"finish_reason":%q}]}`, *chunk.Choices[0].FinishReason)
		short = "<" + *chunk.Choices[0].FinishReason + ">"
	case len(chunk.Choices) == 1:
		short = chunk.Choices[0].Delta.Content
		role := ""
		if i == 0 {
			role = `"role":"assistant",`
		}
		tail = fmt.Sprintf(`{"index":0,"delta":{%s"content":%q},"finish_reason":null}]}`, role, short)
	}
	equal(s.t, fmt.Sprintf("event %d", i), event, head+tail)
	return short
}

// failed checks that the stream ended with the given error and without [DONE].
func (s *reading) failed(code string) {
	s.t.Helper()
	if got := s.transcript(); s.err != nil || !strings.HasSuffix(got, "!"+code) || strings.Contains(got, "[DONE]") {
		s.t.Errorf("got %q, %v, want the error %s at the end", got, s.err, code)
	}
}

func TestStreaming(t *testing.T) {
	before, began := theWallet(t), one[time.Time](t, env.db, "SELECT now()")
	ms := func(n int) *int { return &n }
	billed := expectedCharge(1000, 500)
	const text = "mock-1 mock-2 mock-3 "
	leaking := map[string]string{"X-Custom": marker}

	// The cases have one wallet and run at the same time: the slow ones wait for the time limits
	// of the gateway, 60 and 120 s. The money is compared at the end.
	t.Run("cases", func(t *testing.T) {
		for name, c := range map[string]struct {
			script     mockupstream.Directive
			extra      object
			status     int    // 0 is 200
			transcript string // or the error code, with another status
			end        string
			charge     int64 // -1: an estimate, at most the hold
			columns    string
		}{
			"normal": {
				script: mockupstream.Directive{Usage: usage(1000, 500), Headers: leaking}, transcript: text + "<stop>[DONE]", end: inline, charge: billed,
				columns: "true 200 true",
			},
			"normal with usage": {
				script: mockupstream.Directive{Usage: usage(1000, 500), Headers: leaking}, extra: object{"stream_options": object{"include_usage": true}},
				transcript: text + "<stop>{1000+500}[DONE]", end: inline, charge: billed, columns: "true 200 true",
			},
			"finish reason with the last text": {
				script: mockupstream.Directive{Usage: usage(1000, 500), FinishWithContent: true}, transcript: text + "<stop>[DONE]", end: inline, charge: billed,
				columns: "true 200 true",
			},
			"cut off at the cap": {
				script: mockupstream.Directive{Usage: usage(1000, 5000)}, transcript: text + "<length>[DONE]", end: inline, charge: expectedCharge(1000, 600),
				columns: "true 200 true",
			},
			"missing usage": {
				script: mockupstream.Directive{Scenario: mockupstream.MissingUsage}, extra: object{"stream_options": object{"include_usage": true}},
				transcript: text + "<stop>[DONE]", end: "settled success captured worker core_estimate", charge: -1, columns: "true 200 true",
			},
			"error event of the provider": {
				script: mockupstream.Directive{Scenario: mockupstream.MidstreamError, Chunks: ms(2), ErrorMessage: marker}, transcript: "mock-1 mock-2 !upstream_error",
				end: "released upstream_error released inline", columns: "true 200 true",
			},
			"connection of the provider breaks": {
				script:     mockupstream.Directive{Scenario: mockupstream.MidstreamError, ErrorMode: mockupstream.ErrorDrop, Chunks: ms(2)},
				transcript: "mock-1 mock-2 !upstream_error", end: "released upstream_error released inline", columns: "true 200 true",
			},
			"error before the first chunk": {
				script: mockupstream.Directive{Status: http.StatusInternalServerError, ErrorMessage: marker}, status: http.StatusBadGateway, transcript: "upstream_error",
				end: "released upstream_error released inline", columns: "true 502 false",
			},
			"hang after two chunks": {
				script: mockupstream.Directive{Scenario: mockupstream.Hang, HangAfterChunks: ms(2)}, transcript: "mock-1 mock-2 !upstream_timeout",
				end: "settled timeout captured inline gateway_estimated", charge: -1, columns: "true 200 true",
			},
			"hang after the headers": {
				script: mockupstream.Directive{Scenario: mockupstream.Hang, HangAfterChunks: ms(0)}, status: http.StatusBadGateway, transcript: "upstream_error",
				// The gateway gives up with an error of its own, which does not say that it was a timeout
				// (docs/ARCHITECTURE.md, "How the adapter finds the fault domain").
				end: "released gateway_error released inline", columns: "true 502 false",
			},
			"hang without an answer": {
				script: mockupstream.Directive{Scenario: mockupstream.Hang}, status: http.StatusGatewayTimeout, transcript: "upstream_timeout",
				end: "released timeout released inline", columns: "true 504 false",
			},
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				c.script.ID = "stream-" + strings.ReplaceAll(name, " ", "-")
				body := chat(c.script, object{"max_tokens": 600})
				for field, value := range c.extra {
					body[field] = value
				}
				s := stream(t, t.Context(), body)
				s.rest()
				if c.status == 0 {
					equal(t, "transcript", s.transcript(), c.transcript)
				} else {
					r := reply{s.response.StatusCode, s.response.Header, s.raw.String()}
					onlyDocumentedHeaders(t, r)
					if r.status != c.status || r.errorCode() != c.transcript || strings.Contains(r.body, marker) {
						t.Errorf("got %d %s, want %d %s", r.status, r.body, c.status, c.transcript)
					}
				}
				if s.err != nil {
					t.Errorf("the body ended with %v", s.err)
				}
				took := time.Since(s.began)
				charge := ended(t, s.id(), c.end)
				if hold := heldFor(t, s.id()); c.charge < 0 && (charge <= 0 || charge > hold) || c.charge >= 0 && charge != c.charge {
					t.Errorf("charged %d of a hold of %d, want %d", charge, hold, c.charge)
				}
				equal(t, "columns", one[string](t, env.db, "SELECT concat_ws(' ', stream::text, http_status, (ttfb_ms IS NOT NULL)::text) FROM inference_requests WHERE id = $1", s.id()), c.columns)
				reconciled(t)
				observe(t, object{"seconds": took.Seconds(), "events": len(s.events), "charge_micros": charge, "end": one[string](t, env.db, stateOf, s.id())})
			})
		}

		// Longer than the idle limits of the gateway (60 s) and of a lease renewal (60 s), and never
		// silent for long. Each piece reaches the customer when the model has written it.
		t.Run("slow", func(t *testing.T) {
			t.Parallel()
			const chunks, pause = 14, 5 * time.Second
			d := delayed("stream-slow", 3*time.Second)
			d.Chunks, d.ChunkDelayMS = ms(chunks), ms(int(pause.Milliseconds()))
			s := stream(t, t.Context(), chat(d, object{"max_tokens": 600}))
			s.next()
			lease := func() time.Time {
				return one[time.Time](t, env.db, "SELECT lease_until FROM wallet_reservations WHERE request_id = $1", s.id())
			}
			first := lease()
			for range chunks - 1 {
				s.next()
			}
			if renewed := lease(); !renewed.After(first) {
				t.Errorf("the lease until %s was not renewed", first)
			}
			s.rest()
			if got := s.transcript(); !strings.HasSuffix(got, fmt.Sprintf("mock-%d <stop>[DONE]", chunks)) {
				t.Errorf("got %q", got)
			}
			for i, at := range s.at[:chunks] {
				if late := at - 3*time.Second - time.Duration(i)*pause; late < 0 || late > 2*time.Second {
					t.Errorf("event %d came after %s", i, at)
				}
			}
			ended(t, s.id(), inline)
			reconciled(t)
			observe(t, object{"first_event_seconds": s.at[0].Seconds(), "last_event_seconds": s.at[len(s.at)-1].Seconds()})
		})

		// The customer goes, and the call goes on to its end (ADR-16).
		for name, leave := range map[string]func(t *testing.T, body object, cancel context.CancelFunc, ctx context.Context) string{
			"disconnect before the first chunk": func(t *testing.T, body object, cancel context.CancelFunc, ctx context.Context) string {
				gone := make(chan error, 1)
				const limit = 601 // no answer names the request, and no other one has this limit
				body["stream"], body["max_tokens"] = true, limit
				go func() {
					request, err := newRequest(ctx, body)
					if err == nil {
						client := http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
						_, err = client.Do(request) //nolint:bodyclose // it fails
					}
					gone <- err
				}()
				atProvider(t, "stream-disconnect-before-the-first-chunk")
				cancel()
				if err := <-gone; err == nil {
					t.Error("there was an answer")
				}
				return one[string](t, env.db, "SELECT id::text FROM inference_requests WHERE output_cap = $1", limit)
			},
			"disconnect after the first chunk": func(t *testing.T, body object, cancel context.CancelFunc, ctx context.Context) string {
				s := stream(t, ctx, body)
				s.next()
				cancel()
				return s.id()
			},
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				d := delayed("stream-"+strings.ReplaceAll(name, " ", "-"), 2*time.Second)
				d.ChunkDelayMS = ms(1000)
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				id := leave(t, chat(d, object{"max_tokens": 600}), cancel, ctx)
				equal(t, "charge", ended(t, id, "settled client_cancelled captured inline provider_reported"), billed)
				calls := received(t, d.ID)
				if len(calls) != 1 || !calls[0].Finished || calls[0].ClientDisconnectedAt != nil {
					t.Errorf("the call of the provider was not read to its end: %+v", calls)
				}
				equal(t, "status sent", one[string](t, env.db, "SELECT coalesce(http_status::text, 'none') FROM inference_requests WHERE id = $1", id),
					map[bool]string{true: "none", false: "200"}[strings.Contains(name, "before")])
				reconciled(t)
				observe(t, "read to its end and charged as reported")
			})
		}
	})

	charged := one[int64](t, env.db, `SELECT coalesce(sum(u.charge_micros), 0)::bigint FROM usage_records u JOIN inference_requests r ON r.id = u.request_id
		WHERE r.started_at >= $1`, began)
	equal(t, "wallet", theWallet(t), wallet{before.Balance - charged, before.Reserved})
	nothingOpen(t)
}
