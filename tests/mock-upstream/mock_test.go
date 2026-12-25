package mockupstream

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

// patience bounds every wait for something that is expected to happen.
const patience = 5 * time.Second

func ptr[T any](v T) *T { return &v }

func start(t *testing.T, opts Options) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(New(opts))
	t.Cleanup(srv.Close)
	return srv
}

// chatBody builds a request with an earlier turn, so that every test also shows
// that only the last user message is scripted.
func chatBody(content string, extra object) object {
	body := object{"model": ChatModel, "messages": []object{
		{"role": "user", "content": Directive{Scenario: RateLimit}.String()},
		{"role": "assistant", "content": "earlier answer"},
		{"role": "user", "content": content},
	}}
	for k, v := range extra {
		body[k] = v
	}
	return body
}

var streaming = object{"stream": true, "stream_options": object{"include_usage": true}}

func post(t *testing.T, ctx context.Context, url, key string, body any) (*http.Response, error) {
	t.Helper()
	b, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+key)
	return http.DefaultClient.Do(req)
}

type result struct {
	status int
	header http.Header
	body   string
	err    error // Error while reading the body.
}

func send(t *testing.T, url string, body any) result { return sendAs(t, url, "dev-only-key", body) }

func sendAs(t *testing.T, url, key string, body any) result {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), patience)
	defer cancel()
	resp, err := post(t, ctx, url, key, body)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	return result{resp.StatusCode, resp.Header, string(b), err}
}

// call sends a request without a body.
func call(t *testing.T, method, url string) result {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	return result{resp.StatusCode, resp.Header, string(b), err}
}

func get(t *testing.T, url string) result {
	t.Helper()
	return call(t, http.MethodGet, url)
}

func chat(t *testing.T, srv *httptest.Server, content string, extra object) result {
	t.Helper()
	return send(t, srv.URL+"/v1/chat/completions", chatBody(content, extra))
}

type completion struct {
	ID      string `json:"id"`
	Object  string `json:"object"`
	Model   string `json:"model"`
	Choices []struct {
		Message, Delta struct{ Role, Content string }
		FinishReason   *string `json:"finish_reason"`
	} `json:"choices"`
	Usage *struct {
		Prompt        int64    `json:"prompt_tokens"`
		Completion    int64    `json:"completion_tokens"`
		Total         int64    `json:"total_tokens"`
		Cost          *float64 `json:"cost"`
		PromptDetails struct {
			Cached int64 `json:"cached_tokens"`
		} `json:"prompt_tokens_details"`
		CompletionDetails struct {
			Reasoning int64 `json:"reasoning_tokens"`
		} `json:"completion_tokens_details"`
	} `json:"usage"`
}

func decode[T any](t *testing.T, s string) T {
	t.Helper()
	var v T
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		t.Fatalf("decoding %q: %v", s, err)
	}
	return v
}

func mustOK(t *testing.T, r result) completion {
	t.Helper()
	if r.status != http.StatusOK || r.err != nil {
		t.Fatalf("status %d, read error %v, body %s", r.status, r.err, r.body)
	}
	return decode[completion](t, r.body)
}

// events splits a stream into the data of its events.
func events(t *testing.T, body string) []string {
	t.Helper()
	var out []string
	for _, block := range strings.Split(strings.TrimSuffix(body, "\n\n"), "\n\n") {
		data, ok := strings.CutPrefix(block, "data: ")
		if !ok || strings.Contains(data, "\n") {
			t.Fatalf("malformed event %q", block)
		}
		out = append(out, data)
	}
	return out
}

type errorEnvelope struct {
	Error struct {
		Message, Type string
		Code          *string
	}
}

func records(t *testing.T, srv *httptest.Server, id string) RecordList {
	t.Helper()
	return decode[RecordList](t, get(t, srv.URL+"/_mock/requests?id="+id).body)
}

// awaitRecord polls until the only record of id satisfies the condition.
func awaitRecord(t *testing.T, srv *httptest.Server, id string, ok func(Record) bool) Record {
	t.Helper()
	deadline := time.Now().Add(patience)
	for {
		list := records(t, srv, id).Requests
		if len(list) == 1 && ok(list[0]) {
			return list[0]
		}
		if time.Now().After(deadline) {
			t.Fatalf("no matching record for %q: %+v", id, list)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func disconnected(r Record) bool { return r.ClientDisconnectedAt != nil }

func TestNormalUnary(t *testing.T) {
	srv := start(t, Options{})
	c := mustOK(t, chat(t, srv, "hello", nil))
	if c.Object != "chat.completion" || c.Model != ChatModel || len(c.Choices) != 1 {
		t.Fatalf("unexpected completion %+v", c)
	}
	if m := c.Choices[0].Message; m.Role != "assistant" || m.Content != "mock-1 mock-2 mock-3 " {
		t.Errorf("message = %+v", m)
	}
	if *c.Choices[0].FinishReason != "stop" {
		t.Errorf("finish_reason = %q", *c.Choices[0].FinishReason)
	}
	if u := c.Usage; u == nil || u.Prompt != 20 || u.Completion != 10 || u.Total != 30 || u.Cost != nil {
		t.Errorf("usage = %+v", u)
	}
}

func TestNormalStream(t *testing.T) {
	srv := start(t, Options{})
	r := chat(t, srv, "hello", streaming)
	if ct := r.header.Get("Content-Type"); r.status != 200 || ct != "text/event-stream" {
		t.Fatalf("status %d, content type %q", r.status, ct)
	}
	ev := events(t, r.body)
	if len(ev) != 6 || ev[5] != "[DONE]" { // Three content chunks, finish, usage, terminator.
		t.Fatalf("events = %q", ev)
	}
	var text string
	for i, data := range ev[:4] {
		if !strings.Contains(data, `"usage":null`) {
			t.Errorf("chunk %d has no null usage: %s", i, data)
		}
		c := decode[completion](t, data)
		text += c.Choices[0].Delta.Content
		if isLast := c.Choices[0].FinishReason != nil; isLast != (i == 3) {
			t.Errorf("chunk %d: finish_reason = %v", i, c.Choices[0].FinishReason)
		}
		if hasRole := c.Choices[0].Delta.Role == "assistant"; hasRole != (i == 0) {
			t.Errorf("chunk %d: role present = %t", i, hasRole)
		}
	}
	if text != content(defaultChunks) {
		t.Errorf("text = %q", text)
	}
	if !strings.Contains(ev[4], `"choices":[]`) || decode[completion](t, ev[4]).Usage.Total != 30 {
		t.Errorf("usage chunk = %s", ev[4])
	}
}

func TestStreamReportsUsageOnlyOnRequest(t *testing.T) {
	srv := start(t, Options{})
	r := chat(t, srv, "hello", object{"stream": true})
	if ev := events(t, r.body); len(ev) != 5 || ev[4] != "[DONE]" || strings.Contains(r.body, `"usage"`) {
		t.Fatalf("events = %q", ev)
	}
}

func TestResponsesAreDeterministic(t *testing.T) {
	for name, extra := range map[string]object{"unary": nil, "stream": streaming} {
		t.Run(name, func(t *testing.T) {
			d := Directive{ID: "same"}.String()
			first := chat(t, start(t, Options{}), d, extra)
			second := chat(t, start(t, Options{}), d, extra)
			if first.body != second.body {
				t.Errorf("bodies differ:\n%s\n%s", first.body, second.body)
			}
		})
	}
}

func TestScriptedUsageCostAndHeaders(t *testing.T) {
	srv := start(t, Options{})
	d := Directive{
		Usage:     &Usage{Prompt: ptr[int64](100), Completion: ptr[int64](50), Cached: ptr[int64](40), Reasoning: ptr[int64](30)},
		UsageCost: ptr(0.0125),
		Headers:   map[string]string{"x-upstream-region": "nowhere", "openai-processing-ms": "7"},
	}
	unary := chat(t, srv, d.String(), nil)
	stream := chat(t, srv, d.String(), streaming)
	ev := events(t, stream.body)
	for name, c := range map[string]completion{
		"unary":  mustOK(t, unary),
		"stream": decode[completion](t, ev[len(ev)-2]),
	} {
		u := c.Usage
		if u.Prompt != 100 || u.Completion != 50 || u.Total != 150 || u.PromptDetails.Cached != 40 ||
			u.CompletionDetails.Reasoning != 30 || u.Cost == nil || *u.Cost != 0.0125 {
			t.Errorf("%s: usage = %+v", name, u)
		}
	}
	for name, h := range map[string]http.Header{"unary": unary.header, "stream": stream.header} {
		if h.Get("X-Upstream-Region") != "nowhere" || h.Get("Openai-Processing-Ms") != "7" {
			t.Errorf("%s: headers = %v", name, h)
		}
	}
}

func TestCacheWriteTokens(t *testing.T) {
	srv := start(t, Options{})
	for want, usage := range map[string]*Usage{
		`"cache_write_tokens":16,"cached_tokens":8`: {Cached: ptr[int64](8), CacheWrite: ptr[int64](16)},
		`"audio_tokens":0,"cached_tokens":8}`:       {Cached: ptr[int64](8)},
	} {
		if got := chat(t, srv, Directive{Usage: usage}.String(), nil).body; !strings.Contains(got, want) {
			t.Errorf("%s does not contain %s", got, want)
		}
	}
}

func TestExplicitZeroUsage(t *testing.T) {
	srv := start(t, Options{})
	d := Directive{Usage: &Usage{Prompt: ptr[int64](0), Completion: ptr[int64](0)}}
	if u := mustOK(t, chat(t, srv, d.String(), nil)).Usage; u == nil || u.Total != 0 {
		t.Errorf("usage = %+v", u)
	}
}

func TestOutputCap(t *testing.T) {
	srv := start(t, Options{})
	scripted := &Usage{Completion: ptr[int64](500)}
	for name, tc := range map[string]struct {
		d      Directive
		extra  object
		want   int64
		finish string
	}{
		"honoured":                     {Directive{}, object{"max_completion_tokens": 4}, 4, "length"},
		"honoured, legacy field":       {Directive{}, object{"max_tokens": 4}, 4, "length"},
		"honoured, scripted usage":     {Directive{Usage: scripted}, object{"max_completion_tokens": 4}, 4, "length"},
		"not reached":                  {Directive{}, object{"max_completion_tokens": 100}, 10, "stop"},
		"ignores_cap":                  {Directive{Scenario: IgnoresCap}, object{"max_completion_tokens": 4}, 8, "stop"},
		"ignores_cap, scripted usage":  {Directive{Scenario: IgnoresCap, Usage: scripted}, object{"max_completion_tokens": 4}, 500, "stop"},
		"ignores_cap without any cap":  {Directive{Scenario: IgnoresCap}, nil, 10, "stop"},
		"cap in the newer field first": {Directive{}, object{"max_completion_tokens": 3, "max_tokens": 9}, 3, "length"},
	} {
		t.Run(name, func(t *testing.T) {
			c := mustOK(t, chat(t, srv, tc.d.String(), tc.extra))
			if c.Usage.Completion != tc.want || *c.Choices[0].FinishReason != tc.finish {
				t.Errorf("completion tokens %d, finish_reason %q", c.Usage.Completion, *c.Choices[0].FinishReason)
			}
		})
	}
}

// TestReasoningTokensAreInsideTheCompletion: a cap never leaves more reasoning
// tokens than completion tokens. A script that asks for the contradiction gets it.
func TestReasoningTokensAreInsideTheCompletion(t *testing.T) {
	srv := start(t, Options{})
	for name, tc := range map[string]struct {
		usage                 Usage
		extra                 object
		completion, reasoning int64
	}{
		"cap below the reasoning":    {Usage{Completion: ptr[int64](50), Reasoning: ptr[int64](30)}, object{"max_completion_tokens": 4}, 4, 4},
		"cap above the reasoning":    {Usage{Completion: ptr[int64](50), Reasoning: ptr[int64](30)}, object{"max_completion_tokens": 40}, 40, 30},
		"no cap":                     {Usage{Completion: ptr[int64](50), Reasoning: ptr[int64](30)}, nil, 50, 30},
		"scripted contradiction":     {Usage{Completion: ptr[int64](5), Reasoning: ptr[int64](30)}, nil, 5, 30},
		"completion left to default": {Usage{Reasoning: ptr[int64](30)}, nil, 30, 30},
	} {
		t.Run(name, func(t *testing.T) {
			u := mustOK(t, chat(t, srv, Directive{Usage: &tc.usage}.String(), tc.extra)).Usage
			if u.Completion != tc.completion || u.CompletionDetails.Reasoning != tc.reasoning || u.Total != u.Prompt+tc.completion {
				t.Errorf("usage = %+v", u)
			}
		})
	}
}

func TestMissingUsage(t *testing.T) {
	srv := start(t, Options{})
	d := Directive{Scenario: MissingUsage}.String()
	if c := mustOK(t, chat(t, srv, d, nil)); c.Usage != nil || len(c.Choices) != 1 {
		t.Errorf("unary = %+v", c)
	}
	r := chat(t, srv, d, streaming)
	if ev := events(t, r.body); len(ev) != 5 || ev[4] != "[DONE]" || strings.Contains(r.body, `"usage"`) {
		t.Errorf("events = %q", ev)
	}
	e := send(t, srv.URL+"/v1/embeddings", object{"model": EmbeddingModel, "input": d})
	if e.status != 200 || strings.Contains(e.body, `"usage"`) {
		t.Errorf("embeddings = %d %s", e.status, e.body)
	}
}

func TestMidstreamErrorEvent(t *testing.T) {
	srv := start(t, Options{})
	d := Directive{ID: "mid", Scenario: MidstreamError, Chunks: ptr(2)}
	r := chat(t, srv, d.String(), streaming)
	if r.status != 200 || r.err != nil {
		t.Fatalf("status %d, read error %v", r.status, r.err)
	}
	ev := events(t, r.body)
	if len(ev) != 3 || decode[errorEnvelope](t, ev[2]).Error.Type != "server_error" {
		t.Errorf("events = %q", ev)
	}
	awaitRecord(t, srv, "mid", func(r Record) bool { return r.Finished && !disconnected(r) })
}

func TestMidstreamErrorDrop(t *testing.T) {
	srv := start(t, Options{})
	stream := chat(t, srv, Directive{ID: "s", Scenario: MidstreamError, ErrorMode: ErrorDrop, Chunks: ptr(2)}.String(), streaming)
	if !errors.Is(stream.err, io.ErrUnexpectedEOF) || len(events(t, stream.body)) != 2 {
		t.Errorf("stream: read error %v, body %q", stream.err, stream.body)
	}
	unary := chat(t, srv, Directive{ID: "u", Scenario: MidstreamError}.String(), nil)
	if !errors.Is(unary.err, io.ErrUnexpectedEOF) || unary.body == "" || json.Valid([]byte(unary.body)) {
		t.Errorf("unary: read error %v, body %q", unary.err, unary.body)
	}
	for _, id := range []string{"s", "u"} {
		awaitRecord(t, srv, id, func(r Record) bool { return r.Finished && !disconnected(r) })
	}
}

func TestMidstreamErrorEnd(t *testing.T) {
	srv := start(t, Options{})
	r := chat(t, srv, Directive{Scenario: MidstreamError, ErrorMode: ErrorEnd, Chunks: ptr(2)}.String(), streaming)
	if r.status != 200 || r.err != nil || len(events(t, r.body)) != 2 || strings.Contains(r.body, `"finish_reason":"`) {
		t.Errorf("status %d, read error %v, body %q", r.status, r.err, r.body)
	}
}

func TestFinishWithContent(t *testing.T) {
	srv := start(t, Options{})
	ev := events(t, chat(t, srv, Directive{FinishWithContent: true, Chunks: ptr(2)}.String(), streaming).body)
	if len(ev) != 4 || strings.Contains(ev[0], `"finish_reason":"`) || ev[3] != "[DONE]" ||
		!strings.Contains(ev[1], `"content":"mock-2 "`) || !strings.Contains(ev[1], `"finish_reason":"stop"`) {
		t.Errorf("events = %q", ev)
	}
}

func TestRefusal(t *testing.T) {
	srv := start(t, Options{})
	ev := events(t, chat(t, srv, Directive{Refusal: true, Chunks: ptr(1)}.String(), streaming).body)
	if len(ev) != 4 || !strings.Contains(ev[0], `"refusal":"mock-1 "`) || strings.Contains(ev[0], `"content"`) {
		t.Errorf("events = %q", ev)
	}
}

func TestHangWithoutAnswer(t *testing.T) {
	srv := start(t, Options{})
	for name, extra := range map[string]object{"unary": nil, "stream": streaming} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
			defer cancel()
			body := chatBody(Directive{ID: name, Scenario: Hang}.String(), extra)
			resp, err := post(t, ctx, srv.URL+"/v1/chat/completions", "dev-only-key", body)
			if err == nil {
				_ = resp.Body.Close()
				t.Fatalf("got an answer: %s", resp.Status)
			}
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatal(err)
			}
			if r := awaitRecord(t, srv, name, disconnected); r.Finished {
				t.Error("a hanging request is reported as finished")
			}
		})
	}
}

func TestHangAfterChunks(t *testing.T) {
	srv := start(t, Options{})
	for id, chunks := range map[string]int{"headers-only": 0, "two-chunks": 2} {
		t.Run(id, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			d := Directive{ID: id, Scenario: Hang, HangAfterChunks: &chunks}
			resp, err := post(t, ctx, srv.URL+"/v1/chat/completions", "dev-only-key", chatBody(d.String(), streaming))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = resp.Body.Close() }()
			body := bufio.NewReader(resp.Body)
			for range chunks {
				readEvent(t, body)
			}
			time.AfterFunc(50*time.Millisecond, cancel)
			if rest, err := io.ReadAll(body); !errors.Is(err, context.Canceled) || len(rest) != 0 {
				t.Errorf("after the last chunk: %q, read error %v", rest, err)
			}
			awaitRecord(t, srv, id, disconnected)
		})
	}
}

func TestHangAfterFinish(t *testing.T) {
	srv := start(t, Options{})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	d := Directive{ID: "finish", Scenario: Hang, HangAfterChunks: ptr(1), HangAfterFinish: true}
	resp, err := post(t, ctx, srv.URL+"/v1/chat/completions", "dev-only-key", chatBody(d.String(), streaming))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body := bufio.NewReader(resp.Body)
	readEvent(t, body)
	if last := readEvent(t, body); !strings.Contains(last, `"finish_reason":"stop"`) {
		t.Errorf("last event %s", last)
	}
	time.AfterFunc(50*time.Millisecond, cancel)
	if rest, err := io.ReadAll(body); !errors.Is(err, context.Canceled) || len(rest) != 0 {
		t.Errorf("after the finish reason: %q, read error %v", rest, err)
	}
}

func TestChunkUsage(t *testing.T) {
	srv := start(t, Options{})
	d := Directive{ChunkUsage: true, Chunks: ptr(2), Usage: &Usage{Prompt: ptr(int64(7))}}
	for name, extra := range map[string]object{
		"requested":     {"stream": true, "stream_options": object{"include_usage": true}},
		"not requested": {"stream": true},
	} {
		var counts []int64
		for _, event := range events(t, chat(t, srv, d.String(), extra).body)[:2] {
			if u := decode[completion](t, event).Usage; u != nil && u.Prompt == 7 && u.Total == 7+u.Completion {
				counts = append(counts, u.Completion)
			}
		}
		if want := map[string][]int64{"requested": {1, 2}}[name]; !slices.Equal(counts, want) {
			t.Errorf("%s: completion tokens %v, want %v", name, counts, want)
		}
	}
}

// readEvent returns the data of the next event of an open stream.
func readEvent(t *testing.T, r *bufio.Reader) string {
	t.Helper()
	line, err := r.ReadString('\n')
	data, ok := strings.CutPrefix(line, "data: ")
	if err != nil || !ok {
		t.Errorf("event line %q, error %v", line, err)
	}
	if _, err := r.ReadString('\n'); err != nil {
		t.Error(err)
	}
	return data
}

func TestRateLimit(t *testing.T) {
	srv := start(t, Options{})
	d := Directive{Scenario: RateLimit, Headers: map[string]string{"Retry-After": "1"}}
	r := chat(t, srv, d.String(), streaming)
	e := decode[errorEnvelope](t, r.body).Error
	if r.status != http.StatusTooManyRequests || r.header.Get("Retry-After") != "1" ||
		e.Code == nil || *e.Code != "rate_limit_exceeded" {
		t.Errorf("status %d, headers %v, body %s", r.status, r.header, r.body)
	}
}

func TestErrorStatus(t *testing.T) {
	srv := start(t, Options{})
	for _, status := range []int{400, 401, 402, 403, 404, 429, 500, 503} {
		// The scenario may be left out when a status is given.
		for _, d := range []Directive{{Scenario: Error, Status: status}, {Status: status}} {
			r := chat(t, srv, d.String(), nil)
			if e := decode[errorEnvelope](t, r.body).Error; r.status != status || e.Message == "" || e.Type == "" {
				t.Errorf("%s: status %d, body %s", d, r.status, r.body)
			}
		}
	}
	if r := chat(t, srv, Directive{Scenario: Error}.String(), nil); r.status != 500 {
		t.Errorf("default status = %d", r.status)
	}
}

func TestSlow(t *testing.T) {
	srv := start(t, Options{})
	d := Directive{Scenario: Slow, FirstByteDelayMS: ptr(60), ChunkDelayMS: ptr(20), Chunks: ptr(3)}
	begin := time.Now()
	resp, err := post(t, t.Context(), srv.URL+"/v1/chat/completions", "dev-only-key", chatBody(d.String(), streaming))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if waited := time.Since(begin); waited < 60*time.Millisecond {
		t.Errorf("first byte after %v", waited)
	}
	if _, err := io.ReadAll(resp.Body); err != nil {
		t.Fatal(err)
	}
	// Six events have five pauses between them.
	if waited := time.Since(begin); waited < 160*time.Millisecond {
		t.Errorf("stream ended after %v", waited)
	}

	slow := Directive{Scenario: Slow}
	if slow.firstByteDelay() != 500*time.Millisecond || slow.chunkDelay() != 100*time.Millisecond {
		t.Errorf("default delays %v and %v", slow.firstByteDelay(), slow.chunkDelay())
	}
	if (Directive{Scenario: Normal}).firstByteDelay() != 0 {
		t.Error("the normal scenario is delayed")
	}
}

func TestDisconnectDetection(t *testing.T) {
	srv := start(t, Options{})
	for name, tc := range map[string]struct {
		d     Directive
		extra object
	}{
		"unary":              {Directive{Scenario: Slow, FirstByteDelayMS: ptr(60_000)}, nil},
		"before first chunk": {Directive{Scenario: Slow, FirstByteDelayMS: ptr(60_000)}, streaming},
		"mid-stream":         {Directive{Scenario: Slow, FirstByteDelayMS: ptr(0), ChunkDelayMS: ptr(60_000)}, streaming},
	} {
		t.Run(name, func(t *testing.T) {
			tc.d.ID = strings.ReplaceAll(name, " ", "-")
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			firstChunk, done := make(chan struct{}), make(chan struct{})
			go func() {
				defer close(done)
				resp, err := post(t, ctx, srv.URL+"/v1/chat/completions", "dev-only-key", chatBody(tc.d.String(), tc.extra))
				if err != nil {
					return
				}
				defer func() { _ = resp.Body.Close() }()
				readEvent(t, bufio.NewReader(resp.Body))
				close(firstChunk)
				<-ctx.Done()
			}()
			before := awaitRecord(t, srv, tc.d.ID, func(Record) bool { return true })
			if disconnected(before) || before.Finished {
				t.Fatalf("record before the disconnect: %+v", before)
			}
			if name == "mid-stream" {
				<-firstChunk
			}
			left := time.Now()
			cancel()
			<-done
			after := awaitRecord(t, srv, tc.d.ID, disconnected)
			if after.Finished || after.ClientDisconnectedAt.Before(left) || after.ClientDisconnectedAt.Sub(left) > time.Second {
				t.Errorf("left at %v, record %+v", left, after)
			}
		})
	}
}

func TestStepsOverridePerAttempt(t *testing.T) {
	srv := start(t, Options{})
	d := Directive{
		ID:    "retry",
		Usage: &Usage{Prompt: ptr[int64](7)},
		Steps: []Directive{
			{Scenario: RateLimit},
			{Status: 503, Headers: map[string]string{"X-Step": "2"}},
			{Usage: &Usage{Completion: ptr[int64](3)}},
		},
	}
	if r := chat(t, srv, d.String(), nil); r.status != 429 {
		t.Errorf("attempt 1: %d", r.status)
	}
	if r := chat(t, srv, d.String(), nil); r.status != 503 || r.header.Get("X-Step") != "2" {
		t.Errorf("attempt 2: %d %v", r.status, r.header)
	}
	if u := mustOK(t, chat(t, srv, d.String(), nil)).Usage; u.Prompt != 7 || u.Completion != 3 {
		t.Errorf("attempt 3: %+v", u) // The step overrides only what it names.
	}
	r := chat(t, srv, d.String(), nil)
	if c := mustOK(t, r); c.Usage.Completion != 10 || c.ID != "chatcmpl-mock-retry-4" || r.header.Get("X-Step") != "" {
		t.Errorf("attempt 4: %+v", c)
	}
	// Another id has its own count.
	d.ID = "other"
	if r := chat(t, srv, d.String(), nil); r.status != 429 {
		t.Errorf("other id, attempt 1: %d", r.status)
	}
	for i, rec := range records(t, srv, "retry").Requests {
		if rec.Attempt != i+1 {
			t.Errorf("record %d has attempt %d", i, rec.Attempt)
		}
	}
}

func TestStepMayReplaceTheScenarioOfTheBase(t *testing.T) {
	srv := start(t, Options{})
	d := Directive{ID: "x", Scenario: Hang, HangAfterChunks: ptr(1), Steps: []Directive{{Scenario: Normal}}}
	mustOK(t, chat(t, srv, d.String(), nil))
}

func TestRejectKeys(t *testing.T) {
	srv := start(t, Options{})
	url := srv.URL + "/v1/chat/completions"
	d := Directive{ID: "keys", RejectKeys: []string{"dev-only-a", "dev-only-b"}, Status: 402}
	for key, want := range map[string]int{"dev-only-a": 402, "dev-only-b": 402, "dev-only-c": 200, "": 200} {
		if r := sendAs(t, url, key, chatBody(d.String(), nil)); r.status != want {
			t.Errorf("key %q: status %d", key, r.status)
		}
	}
	d.Status = 0
	r := sendAs(t, url, "dev-only-a", chatBody(d.String(), nil))
	if r.status != 401 || strings.Contains(r.body, "dev-only-a") {
		t.Errorf("default rejection: %d %s", r.status, r.body)
	}
	var keys []string
	for _, rec := range records(t, srv, "keys").Requests {
		keys = append(keys, rec.Headers.Get("Authorization"))
	}
	if !slices.Contains(keys, "Bearer dev-only-b") || len(keys) != 5 {
		t.Errorf("recorded credentials = %q", keys)
	}
}

func TestDirectiveInContentParts(t *testing.T) {
	srv := start(t, Options{})
	body := object{"model": ChatModel, "messages": []object{{"role": "user", "content": []object{
		{"type": "text", "text": "first part"},
		{"type": "image_url", "image_url": object{"url": "data:,"}},
		{"type": "text", "text": "text before " + Directive{Status: 418}.String() + " and after"},
	}}}}
	if r := send(t, srv.URL+"/v1/chat/completions", body); r.status != 418 {
		t.Errorf("status %d, body %s", r.status, r.body)
	}
}

func TestInvalidScriptsAreRefused(t *testing.T) {
	srv := start(t, Options{})
	for name, inline := range map[string]string{
		"invalid JSON":          `[[mock:{"id":]]`,
		"not closed":            `[[mock:{}`,
		"two directives":        `[[mock:{}]] [[mock:{}]]`,
		"unknown field":         `[[mock:{"id":"typo","scenaro":"hang"}]]`,
		"unknown scenario":      `[[mock:{"scenario":"explode"}]]`,
		"success status":        `[[mock:{"status":200}]]`,
		"idle status":           `[[mock:{"scenario":"slow","status":500}]]`,
		"idle error_mode":       `[[mock:{"error_mode":"drop"}]]`,
		"unknown error_mode":    `[[mock:{"scenario":"midstream_error","error_mode":"boom"}]]`,
		"idle hang":             `[[mock:{"hang_after_chunks":1}]]`,
		"idle finish":           `[[mock:{"scenario":"hang","hang_after_finish":true}]]`,
		"negative chunks":       `[[mock:{"chunks":-1}]]`,
		"negative delay":        `[[mock:{"chunk_delay_ms":-1}]]`,
		"server header":         `[[mock:{"headers":{"content-length":"1"}}]]`,
		"steps without id":      `[[mock:{"steps":[{}]}]]`,
		"nested steps":          `[[mock:{"id":"a","steps":[{"steps":[]}]}]]`,
		"mistake in later step": `[[mock:{"id":"b","steps":[{},{"scenario":"nope"}]}]]`,
		"idle field in a step":  `[[mock:{"id":"c","steps":[{"error_mode":"drop"}]}]]`,
		"event without stream":  `[[mock:{"scenario":"midstream_error","error_mode":"event"}]]`,
		"end without stream":    `[[mock:{"scenario":"midstream_error","error_mode":"end"}]]`,
		"refusal, no stream":    `[[mock:{"refusal":true}]]`,
		"finish, no stream":     `[[mock:{"finish_with_content":true}]]`,
		"finish, no content":    `[[mock:{"finish_with_content":true,"chunks":0}]]`,
		"finish and failure":    `[[mock:{"finish_with_content":true,"scenario":"midstream_error"}]]`,
	} {
		t.Run(name, func(t *testing.T) {
			r := chat(t, srv, inline, nil)
			if r.status != 400 || decode[errorEnvelope](t, r.body).Error.Type != "mock_script_error" {
				t.Errorf("status %d, body %s", r.status, r.body)
			}
		})
	}
	if list := records(t, srv, "typo").Requests; len(list) != 1 || list[0].ScriptError == "" {
		t.Errorf("records = %+v", list)
	}
}

func TestInlineFormSurvivesNesting(t *testing.T) {
	// The closing brackets of nested arrays must not end the directive early.
	d := Directive{ID: "a]]b", Steps: []Directive{{RejectKeys: []string{"x"}}}, RejectKeys: []string{"y"}}
	raw, err := findDirective("before " + d.String() + " after]]")
	if err != nil {
		t.Fatal(err)
	}
	s, err := parseScript(raw)
	if err != nil || s.id != "a]]b" || s.forAttempt(1).RejectKeys[0] != "x" || s.forAttempt(2).RejectKeys[0] != "y" {
		t.Errorf("script %+v, error %v", s, err)
	}
}

func TestEmbeddings(t *testing.T) {
	srv := start(t, Options{})
	url := srv.URL + "/v1/embeddings"
	type response struct {
		Object, Model string
		Data          []struct {
			Object    string
			Index     int
			Embedding []float32
		}
		Usage struct {
			Prompt int64    `json:"prompt_tokens"`
			Total  int64    `json:"total_tokens"`
			Cost   *float64 `json:"cost"`
		}
	}
	for name, tc := range map[string]struct {
		input any
		count int
	}{
		"text": {"one", 1}, "texts": {[]string{"one", "two"}, 2},
		"tokens": {[]int{1, 2, 3}, 1}, "token lists": {[][]int{{1}, {2}, {3}}, 3},
	} {
		t.Run(name, func(t *testing.T) {
			r := send(t, url, object{"model": EmbeddingModel, "input": tc.input, "dimensions": 4})
			e := decode[response](t, r.body)
			if r.status != 200 || e.Object != "list" || e.Model != EmbeddingModel || len(e.Data) != tc.count ||
				len(e.Data[0].Embedding) != 4 || e.Usage.Prompt != 20 || e.Usage.Total != 20 {
				t.Fatalf("status %d, body %s", r.status, r.body)
			}
			if last := e.Data[tc.count-1]; last.Index != tc.count-1 {
				t.Errorf("last item = %+v", last)
			}
		})
	}

	d := Directive{ID: "emb", Usage: &Usage{Prompt: ptr[int64](9)}, UsageCost: ptr(0.5)}
	e := decode[response](t, send(t, url, object{"model": EmbeddingModel, "input": []string{"x", d.String()}}).body)
	if e.Usage.Total != 9 || e.Usage.Cost == nil || len(e.Data[0].Embedding) != defaultDimensions {
		t.Errorf("scripted embeddings = %+v", e)
	}
	if r := send(t, url, object{"model": EmbeddingModel, "input": Directive{Status: 503}.String()}); r.status != 503 {
		t.Errorf("scripted error: %d", r.status)
	}
	for _, bad := range []object{{}, {"input": []string{}}, {"input": "x", "dimensions": 0}, {"input": object{}}} {
		if r := send(t, url, bad); r.status != 400 {
			t.Errorf("%v: status %d", bad, r.status)
		}
	}
	if len(records(t, srv, "emb").Requests) != 1 {
		t.Error("the embeddings request was not recorded")
	}
}

func TestEmbeddingsBase64(t *testing.T) {
	srv := start(t, Options{})
	r := send(t, srv.URL+"/v1/embeddings", object{"input": "x", "dimensions": 2, "encoding_format": "base64"})
	e := decode[struct{ Data []struct{ Embedding string } }](t, r.body)
	b, err := base64.StdEncoding.DecodeString(e.Data[0].Embedding)
	if err != nil || len(b) != 8 {
		t.Fatalf("embedding %q, error %v", e.Data[0].Embedding, err)
	}
	if second := math.Float32frombits(binary.LittleEndian.Uint32(b[4:])); second != vector(0, 2)[1] {
		t.Errorf("second value = %v", second)
	}
}

func TestStaticEndpoints(t *testing.T) {
	srv := start(t, Options{Datasheets: fstest.MapFS{"pricing.json": {Data: []byte(`{"a":1}`)}}})
	for path, want := range map[string]struct {
		status int
		body   string
	}{
		"/v1/models":                 {200, `"id":"mock-embed-1"`},
		"/datasheets/pricing.json":   {200, `{"a":1}`},
		"/datasheets/missing.json":   {404, ""},
		"/v1/chat/completions":       {404, "Unknown endpoint"}, // Only POST exists.
		"/v1/anything":               {404, "Unknown endpoint"},
		"/_mock/healthz":             {200, `"ok"`},
		"/_mock/unknown":             {404, ""},
		"/datasheets/../../etc/host": {404, ""},
	} {
		if r := get(t, srv.URL+path); r.status != want.status || !strings.Contains(r.body, want.body) {
			t.Errorf("%s: %d %s", path, r.status, r.body)
		}
	}
	for _, rec := range records(t, srv, "").Requests {
		if strings.HasPrefix(rec.Path, "/_mock/") {
			t.Errorf("control request %s was recorded", rec.Path)
		}
	}
	if r := get(t, start(t, Options{}).URL+"/datasheets/pricing.json"); r.status != 404 {
		t.Errorf("datasheets without a directory: %d", r.status)
	}
}

// TestUncleanPathsAreRecorded: what a client really sent is recorded and answered,
// not redirected to a clean path.
func TestUncleanPathsAreRecorded(t *testing.T) {
	srv := start(t, Options{})
	paths := []string{"//v1/chat/completions", "/v1/./chat/completions", "/v1/x/../chat/completions", "/v1//files", "//_mock/requests", "/_mock/../v1/files"}
	for _, path := range paths {
		// http.Client sends the path as it is, and would follow a redirect.
		if r := send(t, srv.URL+path, chatBody("hello", nil)); r.status != http.StatusNotFound || !strings.Contains(r.body, "Unknown endpoint") {
			t.Errorf("%s: %d %s", path, r.status, r.body)
		}
	}
	var got []string
	for _, rec := range records(t, srv, "").Requests {
		if rec.Method != http.MethodPost || rec.Body == "" {
			t.Errorf("record = %+v", rec)
		}
		got = append(got, rec.Path)
	}
	if !slices.Equal(got, paths) {
		t.Errorf("recorded %q, want %q", got, paths)
	}
}

func TestRecording(t *testing.T) {
	srv := start(t, Options{})
	body := chatBody(Directive{ID: "rec"}.String(), object{"max_completion_tokens": 5, "unknown_field": "kept"})
	begin := time.Now()
	send(t, srv.URL+"/v1/chat/completions?api-version=1", body)
	r := awaitRecord(t, srv, "rec", func(r Record) bool { return r.Finished })
	want, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	if r.Method != "POST" || r.Path != "/v1/chat/completions" || r.Query != "api-version=1" || r.Body != string(want) {
		t.Errorf("record = %+v", r)
	}
	if r.Headers.Get("Authorization") != "Bearer dev-only-key" || r.Headers.Get("Host") == "" {
		t.Errorf("headers = %v", r.Headers)
	}
	if disconnected(r) || r.ReceivedAt.Before(begin) || r.Attempt != 1 {
		t.Errorf("record = %+v", r)
	}

	if bad := send(t, srv.URL+"/v1/chat/completions", "not an object"); bad.status != 400 {
		t.Errorf("invalid request: %d", bad.status)
	}
	if list := records(t, srv, ""); len(list.Requests) != 2 || list.Requests[1].Body != `"not an object"` {
		t.Errorf("records = %+v", list)
	}
}

func TestUnreadableBodies(t *testing.T) {
	srv := start(t, Options{})
	conn := dial(t, srv.Listener.Addr().String())
	_, err := io.WriteString(conn, "POST /v1/chat/completions HTTP/1.1\r\nHost: x\r\nContent-Length: 100\r\n\r\npartial")
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()
	r := awaitRecord(t, srv, "", disconnected)
	if r.Finished || r.Body != "partial" {
		t.Errorf("record of an interrupted upload: %+v", r)
	}

	w := httptest.NewRecorder()
	body := strings.NewReader(strings.Repeat("x", maxRequestBodySize+1))
	New(Options{}).ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/chat/completions", body))
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("oversized body: %d", w.Code)
	}
}

func TestReset(t *testing.T) {
	srv := start(t, Options{})
	d := Directive{ID: "a", Steps: []Directive{{Status: 500}}}
	reset := func(query string) {
		if r := call(t, http.MethodDelete, srv.URL+"/_mock/requests"+query); r.status != http.StatusNoContent {
			t.Errorf("reset: %d", r.status)
		}
	}
	chat(t, srv, d.String(), nil)
	chat(t, srv, Directive{ID: "b"}.String(), nil)
	reset("?id=a")
	if list := records(t, srv, "").Requests; len(list) != 1 || list[0].ID != "b" {
		t.Errorf("after the reset of one id: %+v", list)
	}
	if r := chat(t, srv, d.String(), nil); r.status != 500 {
		t.Errorf("attempts were not counted anew: %d", r.status)
	}
	reset("")
	if list := records(t, srv, ""); len(list.Requests) != 0 {
		t.Errorf("after a full reset: %+v", list)
	}
	if r := chat(t, srv, d.String(), nil); r.status != 500 {
		t.Errorf("attempts were not counted anew: %d", r.status)
	}
}

func TestStoreIsBounded(t *testing.T) {
	s := newStore(3, 100)
	for range 5 {
		s.add(&Record{ID: "a", Body: "0123456789"})
	}
	if list := s.list("a"); len(list.Requests) != 3 || list.Evicted != 2 || list.Requests[2].Attempt != 5 {
		t.Errorf("bounded by number: %+v", list)
	}
	s.add(&Record{ID: "b", Body: strings.Repeat("x", 95)})
	if list := s.list(""); len(list.Requests) != 1 || list.Requests[0].ID != "b" {
		t.Errorf("bounded by size: %+v", list)
	}
	if len(s.ids) != 1 || s.bytes != 95 {
		t.Errorf("counters outlive their records: %v, %d bytes", s.ids, s.bytes)
	}
	s.add(&Record{ID: "big", Body: strings.Repeat("x", 500)})
	if list := s.list(""); len(list.Requests) != 1 || list.Requests[0].ID != "big" {
		t.Errorf("the newest record must be kept: %+v", list)
	}
}
