package harness

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	mockupstream "github.com/rtlbd/bdrouter/tests/mock-upstream"
)

func TestApplyPatch(t *testing.T) {
	const document = `{"a":{"list":[1,2,3],"x/y":"old"},"b":true}`
	for name, tc := range map[string]struct {
		patch []PatchOp
		want  string // Empty: the patch must be refused.
	}{
		"add a member":                {[]PatchOp{Add("/a/new", map[string]int{"n": 1})}, `{"a":{"list":[1,2,3],"x/y":"old","new":{"n":1}},"b":true}`},
		"add below an added value":    {[]PatchOp{Add("/c", map[string]any{}), Add("/c/d", 1)}, `{"a":{"list":[1,2,3],"x/y":"old"},"b":true,"c":{"d":1}}`},
		"append":                      {[]PatchOp{Add("/a/list/-", 4)}, `{"a":{"list":[1,2,3,4],"x/y":"old"},"b":true}`},
		"insert":                      {[]PatchOp{Add("/a/list/0", 0)}, `{"a":{"list":[0,1,2,3],"x/y":"old"},"b":true}`},
		"replace a list element":      {[]PatchOp{Replace("/a/list/1", 9)}, `{"a":{"list":[1,9,3],"x/y":"old"},"b":true}`},
		"remove a list element":       {[]PatchOp{Remove("/a/list/1")}, `{"a":{"list":[1,3],"x/y":"old"},"b":true}`},
		"remove a member":             {[]PatchOp{Remove("/b")}, `{"a":{"list":[1,2,3],"x/y":"old"}}`},
		"escaped slash":               {[]PatchOp{Replace("/a/x~1y", "new")}, `{"a":{"list":[1,2,3],"x/y":"new"},"b":true}`},
		"replace what does not exist": {[]PatchOp{Replace("/a/typo", 1)}, ""},
		"remove what does not exist":  {[]PatchOp{Remove("/typo")}, ""},
		"add below a missing parent":  {[]PatchOp{Add("/typo/x", 1)}, ""},
		"index out of range":          {[]PatchOp{Replace("/a/list/3", 1)}, ""},
		"append is not replace":       {[]PatchOp{Replace("/a/list/-", 1)}, ""},
		"below a scalar":              {[]PatchOp{Add("/b/x", 1)}, ""},
		"relative path":               {[]PatchOp{Add("a", 1)}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := applyPatch([]byte(document), tc.patch)
			switch {
			case tc.want == "" && err == nil:
				t.Fatalf("accepted: %s", got)
			case tc.want != "" && (err != nil || !equalJSON(json.RawMessage(got), json.RawMessage(tc.want))):
				t.Fatalf("got %s, %v\nwant %s", got, err, tc.want)
			}
		})
	}
}

// TestBuiltInProviderFitsTheTemplate also shows that the patch paths exist.
func TestBuiltInProviderFitsTheTemplate(t *testing.T) {
	template, err := os.ReadFile(repoPath("deploy/bifrost/config.json"))
	if err != nil {
		t.Fatal(err)
	}
	data, err := applyPatch(template, BuiltInProvider("openai", "some-model"))
	if err != nil {
		t.Fatal(err)
	}
	config, err := decodeJSON(data)
	if err != nil {
		t.Fatal(err)
	}
	if got := Lookup(config, "governance.virtual_keys.0.provider_configs.1.key_ids.0"); got != "openai-key" {
		t.Errorf("the virtual key refers to %v", got)
	}
}

// mockStack is a stack without containers: the mock upstream takes Bifrost's place.
func mockStack(t *testing.T) (*Stack, *mockupstream.Server) {
	mock := mockupstream.New(mockupstream.Options{})
	server := httptest.NewServer(mock)
	t.Cleanup(server.Close)
	address := strings.TrimPrefix(server.URL, "http://")
	s := &Stack{
		addresses: map[string]string{"bifrost": address, "mock": address},
		env:       map[string]string{"BIFROST_VK_MANAGED_DEFAULT": "sk-bf-dev-only-unit"},
	}
	s.Mock = &Mock{Container: &Container{stack: s}}
	return s, mock
}

func TestRequestCarriesOnlyTheHeadersOfCore(t *testing.T) {
	s, _ := mockStack(t)
	for name, tc := range map[string]struct {
		req  Request
		want []string
	}{
		"customer request": {Request{}, []string{"Content-Type", "Traceparent", "X-Bf-Lh-Org", "X-Bf-Lh-Request", "X-Bf-Vk", "X-Request-Id"}},
		"canary":           {Request{Purpose: "canary"}, []string{"Content-Type", "Traceparent", "X-Bf-Lh-Purpose", "X-Bf-Vk", "X-Request-Id"}},
		"bare":             {Request{Bare: true}, nil},
		"changed":          {Request{Bare: true, Header: map[string]string{"x-test": "1"}}, []string{"X-Test"}},
		"removed":          {Request{Header: map[string]string{"x-bf-vk": "", "traceparent": "", "x-bf-lh-org": "", "x-bf-lh-request": ""}}, []string{"Content-Type", "X-Request-Id"}},
	} {
		t.Run(name, func(t *testing.T) {
			id := "headers-" + strings.ReplaceAll(name, " ", "-")
			tc.req.Body = ChatBody(mockupstream.Directive{ID: id})
			resp := s.Send(t, tc.req)
			records := s.Mock.Requests(t, id)
			if len(records) != 1 {
				t.Fatalf("%d requests arrived", len(records))
			}
			var got []string
			for name := range records[0].Headers {
				if name != "Host" && name != "Content-Length" { // Part of every HTTP request.
					got = append(got, name)
				}
			}
			slices.Sort(got)
			if !slices.Equal(got, tc.want) {
				t.Errorf("headers %v, want %v", got, tc.want)
			}
			if sent := records[0].Headers.Get("X-Request-Id"); sent != resp.ID {
				t.Errorf("Response.ID is %q, sent was %q", resp.ID, sent)
			}
		})
	}
}

func TestResponseKeepsTheExactBytes(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer func() { _ = conn.Close() }()
		_, _ = fmt.Fprint(conn, "HTTP/1.1 429 Too Many\r\nx-LOWER-case: a\r\nTransfer-Encoding: chunked\r\n\r\n3\r\nabc\r\n2\r\nde\r\n0\r\n\r\n")
	}))
	t.Cleanup(server.Close)
	s := &Stack{addresses: map[string]string{"bifrost": strings.TrimPrefix(server.URL, "http://")}}
	resp := s.Send(t, Request{Method: http.MethodGet, Path: "/", Bare: true})
	if resp.Status != 429 || string(resp.Body) != "abcde" || resp.HeaderLines[0] != "x-LOWER-case: a" ||
		!bytes.HasSuffix(resp.Raw, []byte("3\r\nabc\r\n2\r\nde\r\n0\r\n\r\n")) {
		t.Errorf("status %d, body %q, headers %q, raw %q", resp.Status, resp.Body, resp.HeaderLines, resp.Raw)
	}
}

func TestStreamEvents(t *testing.T) {
	const text = "data: {\"a\":{\"b\":[1,2]}}\n\n" +
		": heartbeat\n" +
		"event: error\ndata: one\ndata: two\n\n" +
		": with an empty line\n\n" +
		"data: [DONE]\n\n" +
		"data: cut off"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = fmt.Fprint(w, text) }))
	t.Cleanup(server.Close)
	s := &Stack{addresses: map[string]string{"bifrost": strings.TrimPrefix(server.URL, "http://")}}
	events, err := s.Open(t, Request{Bare: true}).ReadAll()
	if err != nil || len(events) != 6 {
		t.Fatalf("%d events, %v: %+v", len(events), err, events)
	}
	for i, want := range []Event{
		{Data: `{"a":{"b":[1,2]}}`, Raw: "data: {\"a\":{\"b\":[1,2]}}\n\n"},
		{Comment: "heartbeat", Raw: ": heartbeat\n"},
		{Name: "error", Data: "one\ntwo", Raw: "event: error\ndata: one\ndata: two\n\n"},
		{Comment: "with an empty line", Raw: ": with an empty line\n"},
		{Data: "[DONE]", Raw: "data: [DONE]\n\n"},
		{Data: "cut off", Raw: "data: cut off"},
	} {
		events[i].At = 0
		if events[i] != want {
			t.Errorf("event %d: got %+v, want %+v", i, events[i], want)
		}
	}
	if got := events[0].JSON("a.b.1"); got != 2.0 {
		t.Errorf("JSON path: %v", got)
	}
}

// TestDisconnects checks both ways to go away: closing a stream, and giving up
// before the response headers.
func TestDisconnects(t *testing.T) {
	s, _ := mockStack(t)
	gone := func(r mockupstream.Record) bool { return r.ClientDisconnectedAt != nil }

	stream := s.Open(t, Request{Body: StreamBody(mockupstream.Directive{ID: "close", Scenario: mockupstream.Hang, HangAfterChunks: new(1)})})
	if event, err := stream.Next(); err != nil || event.JSON("choices.0.delta.content") == nil {
		t.Fatalf("first event %+v, %v", event, err)
	}
	stream.Close()
	stream.Close()
	if _, ok := s.Mock.WaitRequest(t, "close", 5*time.Second, gone); !ok {
		t.Error("closing the stream was no disconnect")
	}

	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if _, err := s.TrySend(ctx, Request{Body: ChatBody(mockupstream.Directive{ID: "cancel", Scenario: mockupstream.Hang})}); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("error %v", err)
	}
	if _, ok := s.Mock.WaitRequest(t, "cancel", 5*time.Second, gone); !ok {
		t.Error("the end of the context was no disconnect")
	}
}

func TestBrokenStreamIsAnError(t *testing.T) {
	s, _ := mockStack(t)
	events, err := s.Open(t, Request{Body: StreamBody(mockupstream.Directive{Scenario: mockupstream.MidstreamError, ErrorMode: mockupstream.ErrorDrop, Chunks: new(2)})}).ReadAll()
	if err == nil || len(events) != 2 {
		t.Errorf("%d events, error %v", len(events), err)
	}
}

// fakeT collects what a recorder reports.
type fakeT struct {
	testing.TB
	errors  int
	cleanup func()
}

func (f *fakeT) Helper()               {}
func (f *fakeT) Logf(string, ...any)   {}
func (f *fakeT) Errorf(string, ...any) { f.errors++ }
func (f *fakeT) Cleanup(c func())      { f.cleanup = c }
func (f *fakeT) Failed() bool          { return f.errors > 0 }
func (f *fakeT) Skipped() bool         { return false }

func TestRecorderOutcomes(t *testing.T) {
	known := Disposition{Check: "x", Outcome: Fail, Observed: map[string]any{"status": 500}, Consequence: "c", Basis: "proposed"}
	for name, tc := range map[string]struct {
		dispositions  []Disposition
		test          func(r *Recorder, t *fakeT)
		outcome       Outcome
		dispositioned bool
		testFails     bool
	}{
		"pass":              {nil, func(r *Recorder, _ *fakeT) { r.Equal("x", 1, 1.0); r.Observe("y", 2) }, Pass, false, false},
		"failure":           {nil, func(r *Recorder, _ *fakeT) { r.Equal("x", 1, 2); r.Inconclusive("y", "", "why") }, Fail, false, true},
		"inconclusive":      {nil, func(r *Recorder, _ *fakeT) { r.Inconclusive("x", "", "why") }, Inconclusive, false, true},
		"dispositioned":     {[]Disposition{known}, func(r *Recorder, _ *fakeT) { r.Expect("x", false, "", map[string]int{"status": 500}) }, Fail, true, false},
		"another deviation": {[]Disposition{known}, func(r *Recorder, _ *fakeT) { r.Expect("x", false, "", map[string]int{"status": 502}) }, Fail, false, true},
		"dispositioned, and a second": {[]Disposition{known}, func(r *Recorder, _ *fakeT) {
			r.Expect("x", false, "", map[string]int{"status": 500})
			r.Equal("y", 1, 2)
		}, Fail, false, true},
		"disposition out of date":   {[]Disposition{known}, func(r *Recorder, _ *fakeT) { r.Expect("x", true, "", map[string]int{"status": 500}) }, Inconclusive, false, true},
		"disposition without check": {[]Disposition{known}, func(r *Recorder, _ *fakeT) { r.Equal("y", 1, 1) }, Inconclusive, false, true},
		"failed control": {[]Disposition{known}, func(r *Recorder, _ *fakeT) {
			r.Equal("y", 1, 1)
			r.Control("x", false, "", map[string]int{"status": 500})
		}, Inconclusive, false, true},
		"no expectation":  {nil, func(r *Recorder, _ *fakeT) { r.Observe("x", 1); r.Control("y", true, "", 1) }, Inconclusive, false, true},
		"aborted":         {nil, func(r *Recorder, t *fakeT) { r.Equal("x", 1, 1); t.Errorf("fatal") }, Inconclusive, false, true},
		"same name twice": {nil, func(r *Recorder, _ *fakeT) { r.Equal("x", 1, 1); r.Equal("x", 1, 1) }, Pass, false, true},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			fake := &fakeT{}
			r := newRecorder(fake, "CT-04", Pin{}, tc.dispositions, dir)
			if results, err := ReadResults(dir); err != nil || results[0].Outcome != Inconclusive {
				t.Fatalf("before the end the record says %+v, %v", results, err)
			}
			tc.test(r, fake)
			fake.cleanup()
			results, err := ReadResults(dir)
			if err != nil {
				t.Fatal(err)
			}
			got := results[0]
			if got.Outcome != tc.outcome || got.Dispositioned != tc.dispositioned || (fake.errors > 0) != tc.testFails {
				t.Errorf("outcome %s (%s), dispositioned %v, %d errors", got.Outcome, got.Reason, got.Dispositioned, fake.errors)
			}
		})
	}
}

func TestDispositionsFile(t *testing.T) {
	if _, err := loadDispositions(repoPath("tests/contract/dispositions.json")); err != nil {
		t.Error(err)
	}
	for name, content := range map[string]string{
		"unknown test":     `{"CT-99": []}`,
		"unknown field":    `{"CT-01": [{"check":"x","outcome":"fail","observed":1,"consequence":"c","basis":"proposed","note":""}]}`,
		"no consequence":   `{"CT-01": [{"check":"x","outcome":"fail","observed":1,"basis":"proposed"}]}`,
		"unknown basis":    `{"CT-01": [{"check":"x","outcome":"fail","observed":1,"consequence":"c","basis":"approved"}]}`,
		"disposed success": `{"CT-01": [{"check":"x","outcome":"pass","observed":1,"consequence":"c","basis":"proposed"}]}`,
	} {
		path := filepath.Join(t.TempDir(), "dispositions.json")
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := loadDispositions(path); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestSummary(t *testing.T) {
	now := time.Now()
	pass := Result{Test: "CT-01", Group: "A", Outcome: Pass, StartedAt: now, Checks: []Check{{Name: "a", Outcome: Pass}, {Name: "b", Outcome: Observed, Observed: "p|q"}}}
	disposed := Result{Test: "CT-02", Outcome: Fail, Dispositioned: true, StartedAt: now, Reason: "x",
		Checks: []Check{{Name: "x", Outcome: Fail, Observed: 1, Dispositioned: true, Consequence: "then this"}}}
	open := Result{Test: "CT-03", Outcome: Fail, StartedAt: now, Reason: "x", Checks: []Check{{Name: "x", Outcome: Fail, Observed: 1}}}
	unfinished := Result{Test: "CT-04", Outcome: Inconclusive, StartedAt: now, Reason: "the test did not finish"}
	otherPin := Result{Test: "CT-05", Outcome: Pass, StartedAt: now, Bifrost: Pin{Version: "v0"}}
	summarize := func(all bool, results ...Result) (string, bool, error) {
		var out strings.Builder
		ok, err := Summary(&out, results, all)
		return out.String(), ok, err
	}
	text, ok, err := summarize(false, pass, disposed)
	if err != nil || !ok || !strings.Contains(text, "**fail**, dispositioned") || !strings.Contains(text, "then this") ||
		!strings.Contains(text, `p\|q`) || !strings.Contains(text, "| CT-28 | E | Encryption at rest | not run |") {
		t.Errorf("ok %v, %v:\n%s", ok, err, text)
	}
	if _, ok, _ := summarize(true, pass, disposed); ok {
		t.Error("missing tests were accepted although all are required")
	}
	if _, ok, _ := summarize(false, open); ok {
		t.Error("a failure without a disposition was accepted")
	}
	if text, ok, _ := summarize(false, unfinished); ok || !strings.Contains(text, "did not finish") {
		t.Errorf("an unfinished test was accepted or not explained:\n%s", text)
	}
	if _, _, err := summarize(false, pass, otherPin); err == nil {
		t.Error("results of two pins were mixed")
	}
	if left := Since([]Result{pass, disposed}, now.Add(time.Second)); len(left) != 0 {
		t.Errorf("results of an older run were kept: %v", left)
	}
}

func TestGateHasAllTests(t *testing.T) {
	groups := map[string]int{}
	for _, test := range Gate {
		groups[test.Group]++
	}
	if len(Gate) != 27 || len(groups) != 7 {
		t.Errorf("%d tests in %d groups", len(Gate), len(groups))
	}
}
