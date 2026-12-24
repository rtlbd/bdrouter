package httpserver

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/logging"
)

// syncBuffer collects log output written by server goroutines.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func newSurface(write ErrorWriter, routes ...Route) (Surface, *syncBuffer, *prometheus.Registry) {
	logs, registry := &syncBuffer{}, prometheus.NewRegistry()
	return Surface{
		Name: "test", Routes: routes, WriteError: write, MaxBodyBytes: 64,
		Log: logging.New(logs, slog.LevelDebug), Metrics: NewMetrics(registry),
	}, logs, registry
}

func do(t *testing.T, h http.Handler, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body)))
	return w
}

func echo(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if _, tooLarge := errors.AsType[*http.MaxBytesError](err); tooLarge {
		WriteOpenAIError(w, r, BodyTooLarge)
		return
	}
	WriteJSON(w, http.StatusOK, len(body))
}

func TestErrorFormats(t *testing.T) {
	t.Run("OpenAI", func(t *testing.T) {
		s, _, _ := newSurface(WriteOpenAIError)
		w := do(t, s.Handler(), "GET", "/v1/nothing", "")
		want := `{"error":{"message":"This endpoint does not exist.","type":"not_found_error","code":"not_found","param":null}}`
		if w.Code != 404 || strings.TrimSpace(w.Body.String()) != want || w.Header().Get("Content-Type") != "application/json" {
			t.Errorf("%d %s %s", w.Code, w.Header(), w.Body)
		}
	})
	t.Run("problem details", func(t *testing.T) {
		s, _, _ := newSurface(WriteProblem)
		w := do(t, s.Handler(), "GET", "/api/v1/nothing", "")
		var got map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if w.Header().Get("Content-Type") != "application/problem+json" || got["type"] != "urn:bdrouter:problem:not_found" ||
			got["status"] != 404.0 || got["code"] != "not_found" || got["request_id"] != w.Header().Get("X-Request-Id") {
			t.Errorf("%s %v", w.Header(), got)
		}
	})
}

func TestRequestIDIsAlwaysAssignedByCore(t *testing.T) {
	var seen uuid.UUID
	s, _, _ := newSurface(WriteOpenAIError, Route{"GET /x", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		seen = RequestID(r.Context())
	})})
	r := httptest.NewRequestWithContext(t.Context(), "GET", "/x", nil)
	r.Header.Set("X-Request-Id", "chosen-by-the-caller")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	if seen.Version() != 7 || w.Header().Get("X-Request-Id") != seen.String() {
		t.Errorf("handler saw %s, header is %q", seen, w.Header().Get("X-Request-Id"))
	}
}

func TestBodyLimit(t *testing.T) {
	s, _, _ := newSurface(WriteOpenAIError, Route{"POST /echo", http.HandlerFunc(echo)})
	h := s.Handler()
	if w := do(t, h, "POST", "/echo", strings.Repeat("a", 64)); w.Code != 200 {
		t.Errorf("a body at the limit: %d", w.Code)
	}
	if w := do(t, h, "POST", "/echo", strings.Repeat("a", 65)); w.Code != 413 || !strings.Contains(w.Body.String(), "request_too_large") {
		t.Errorf("a declared length above the limit: %d %s", w.Code, w.Body)
	}
	r := httptest.NewRequestWithContext(t.Context(), "POST", "/echo", io.MultiReader(strings.NewReader(strings.Repeat("a", 65))))
	r.ContentLength = -1
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 413 {
		t.Errorf("an undeclared length above the limit: %d", w.Code)
	}
}

// The acceptance criterion of work package 1.2: request bodies never appear in the
// log. The path, the query and the headers are caller-supplied text as well.
func TestLogsHoldNoRequestContent(t *testing.T) {
	const marker = "customer-content-marker"
	s, logs, registry := newSurface(WriteOpenAIError,
		Route{"POST /ok", http.HandlerFunc(echo)},
		Route{"POST /panic", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			panic("cannot handle " + string(body))
		})},
	)
	h := s.Handler()
	for _, path := range []string{"/ok", "/panic", "/" + marker, "/ok?q=" + marker} {
		for _, body := range []string{marker, strings.Repeat(marker, 10)} { // within and above the size limit
			r := httptest.NewRequestWithContext(t.Context(), "POST", path, strings.NewReader(body))
			r.Header.Set("Authorization", "Bearer "+marker)
			r.Header.Set("User-Agent", marker)
			h.ServeHTTP(httptest.NewRecorder(), r)
		}
	}
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(t.Context(), marker, "/ok", nil))

	out := logs.String()
	if strings.Contains(out, marker) {
		t.Errorf("request content in the log:\n%s", out)
	}
	if n := strings.Count(out, `"msg":"request"`); n != 9 {
		t.Errorf("%d request lines, want 9", n)
	}
	families, err := registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, family := range families {
		if strings.Contains(family.String(), marker) {
			t.Errorf("request content in metric %s", family.GetName())
		}
	}
}

func TestPanicIsAnsweredAndLocated(t *testing.T) {
	s, logs, _ := newSurface(WriteOpenAIError, Route{"GET /panic", http.HandlerFunc(explode)})
	w := do(t, s.Handler(), "GET", "/panic", "")
	if w.Code != 500 || !strings.Contains(w.Body.String(), "internal_error") || strings.Contains(w.Body.String(), "boom") {
		t.Errorf("%d %s", w.Code, w.Body)
	}
	if out := logs.String(); !strings.Contains(out, "httpserver.explode (surface_test.go:") || !strings.Contains(out, `"status":500`) {
		t.Errorf("log does not locate the panic: %s", out)
	}
}

func explode(http.ResponseWriter, *http.Request) { panic("boom") }

func TestPanicAfterTheAnswerStartedCutsTheConnection(t *testing.T) {
	s, _, _ := newSurface(WriteOpenAIError, Route{"GET /panic", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "partial")
		_ = http.NewResponseController(w).Flush()
		panic("boom")
	})})
	server := httptest.NewServer(s.Handler())
	defer server.Close()
	response, err := server.Client().Get(server.URL + "/panic")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	if body, err := io.ReadAll(response.Body); err == nil {
		t.Errorf("a cut answer looks complete: %q", body)
	}
}

// The body deadline must stop a slow sender without cancelling a request whose answer
// takes longer than the deadline.
func TestBodyDeadlineEndsWithTheBody(t *testing.T) {
	const limit = 150 * time.Millisecond
	s, _, _ := newSurface(WriteOpenAIError,
		Route{"POST /slow-answer", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.ReadAll(r.Body)
			select {
			case <-r.Context().Done():
				w.WriteHeader(http.StatusServiceUnavailable)
			case <-time.After(3 * limit):
			}
		})},
		Route{"POST /slow-body", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if _, err := io.ReadAll(r.Body); err != nil {
				w.WriteHeader(http.StatusRequestTimeout)
			}
		})},
	)
	s.bodyReadTimeout = limit
	server := httptest.NewServer(s.Handler())
	defer server.Close()

	send := func(request string) string {
		conn, err := net.Dial("tcp", server.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = conn.Close() }()
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		_, _ = io.WriteString(conn, request)
		status := make([]byte, len("HTTP/1.1 200"))
		if _, err := io.ReadFull(conn, status); err != nil {
			t.Fatal(err)
		}
		return string(status)
	}
	if got := send("POST /slow-answer HTTP/1.1\r\nHost: x\r\nContent-Length: 2\r\n\r\nhi"); got != "HTTP/1.1 200" {
		t.Errorf("slow answer: %s, want 200", got)
	}
	if got := send("POST /slow-body HTTP/1.1\r\nHost: x\r\nContent-Length: 2\r\n\r\nh"); got != "HTTP/1.1 408" {
		t.Errorf("slow body: %s, want 408", got)
	}
}

// Every piece of an answer has its own deadline: it ends a caller who has stopped reading,
// and neither a long answer nor the next request on the connection.
func TestWriteDeadline(t *testing.T) {
	const limit, size = 200 * time.Millisecond, 32 << 20
	type end struct{ written, canceled error }
	ends := make(chan end, 1)
	s, _, _ := newSurface(WriteOpenAIError,
		Route{"GET /large", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, err := w.Write(make([]byte, size))
			ends <- end{err, r.Context().Err()}
		})},
		Route{"GET /slow", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			for range 3 {
				time.Sleep(2 * limit)
				_, _ = io.WriteString(w, "piece ")
				_ = http.NewResponseController(w).Flush()
			}
		})},
	)
	s.writeTimeout = limit
	server := httptest.NewServer(s.Handler())
	defer server.Close()

	conn, err := net.Dial("tcp", server.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	_, _ = io.WriteString(conn, "GET /large HTTP/1.1\r\nHost: x\r\n\r\n")
	select {
	case got := <-ends:
		if got.written == nil || got.canceled == nil {
			t.Errorf("nobody read the answer: write error %v, request %v", got.written, got.canceled)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the handler waits for a caller who does not read")
	}

	for _, path := range []string{"/slow", "/large", "/slow"} {
		response, err := server.Client().Get(server.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		n, pieces := 0, make([]byte, 1<<20)
		for err == nil {
			var read int
			read, err = response.Body.Read(pieces)
			n += read
			if path == "/large" {
				time.Sleep(time.Millisecond) // steady, and longer than the limit in total
			}
		}
		_ = response.Body.Close()
		if want := map[string]int{"/slow": len("piece ") * 3, "/large": size}[path]; !errors.Is(err, io.EOF) || n != want {
			t.Errorf("%s: %d bytes of %d, %v", path, n, want, err)
		}
		time.Sleep(2 * limit) // the connection stays open, with the deadline of this answer
	}
	<-ends
}

func TestMetrics(t *testing.T) {
	s, _, registry := newSurface(WriteOpenAIError, Route{"POST /echo", http.HandlerFunc(echo)})
	h := s.Handler()
	do(t, h, "POST", "/echo", "hi")
	do(t, h, "GET", "/unknown", "")
	families, err := registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]float64{}
	for _, family := range families {
		if family.GetName() == "bdrouter_http_requests_total" {
			for _, metric := range family.GetMetric() {
				var labels []string
				for _, label := range metric.GetLabel() {
					labels = append(labels, label.GetValue())
				}
				got[strings.Join(labels, "|")] = metric.GetCounter().GetValue()
			}
		}
	}
	if got["POST|POST /echo|200|test"] != 1 || got["GET|unmatched|404|test"] != 1 || len(got) != 2 {
		t.Errorf("got %v", got)
	}
}
