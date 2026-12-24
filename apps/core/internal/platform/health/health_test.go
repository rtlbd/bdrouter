package health

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/logging"
)

type gateway func(context.Context) error

func (g gateway) Health(ctx context.Context) error { return g(ctx) }

func passing(context.Context) error { return nil }

type answer struct {
	Status string
	Checks map[string]string
}

func ready(t *testing.T, h *Health) (int, answer) {
	t.Helper()
	w := httptest.NewRecorder()
	h.Ready(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/readyz", nil))
	var a answer
	if err := json.Unmarshal(w.Body.Bytes(), &a); err != nil {
		t.Fatal(err)
	}
	return w.Code, a
}

func newHealth(checks ...Check) (*Health, *bytes.Buffer) {
	var logs bytes.Buffer
	return New(logging.New(&logs, slog.LevelInfo), checks...), &logs
}

func TestReadyNeedsEveryCheck(t *testing.T) {
	failing := func(context.Context) error { return errors.New("connection refused") }
	cases := []struct {
		name              string
		postgres, gateway func(context.Context) error
		code              int
	}{
		{"both available", passing, passing, 200},
		{"PostgreSQL unavailable", failing, passing, 503},
		{"gateway unavailable", passing, failing, 503},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h, _ := newHealth(Check{"postgres", c.postgres}, GatewayCheck(gateway(c.gateway)))
			if code, a := ready(t, h); code != c.code || len(a.Checks) != 2 || (a.Status == "ready") != (c.code == 200) {
				t.Errorf("%d %+v", code, a)
			}
		})
	}
}

func TestNotReadyWithoutAGateway(t *testing.T) {
	h, _ := newHealth(Check{"postgres", passing}, GatewayCheck(nil))
	if code, a := ready(t, h); code != 503 || a.Checks["gateway"] != "unavailable" || a.Checks["postgres"] != "ok" {
		t.Errorf("%d %+v", code, a)
	}
}

func TestReasonGoesToTheLogOnceAndNotToTheCaller(t *testing.T) {
	h, logs := newHealth(Check{"postgres", func(context.Context) error { return errors.New("some-reason") }})
	w := httptest.NewRecorder()
	h.Ready(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/readyz", nil))
	h.Ready(httptest.NewRecorder(), httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/readyz", nil))
	if strings.Contains(w.Body.String(), "some-reason") {
		t.Errorf("the answer contains the reason: %s", w.Body)
	}
	if n := strings.Count(logs.String(), "some-reason"); n != 1 {
		t.Errorf("logged %d times, want once: %s", n, logs)
	}
}

func TestAHangingCheckTimesOut(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	h, _ := newHealth(Check{"stuck", func(context.Context) error { <-release; return nil }})
	h.timeout = 20 * time.Millisecond
	if code, _ := ready(t, h); code != 503 {
		t.Errorf("got %d", code)
	}
}

func TestDrain(t *testing.T) {
	h, _ := newHealth(Check{"postgres", passing})
	h.Drain()
	if code, a := ready(t, h); code != 503 || a.Status != "draining" {
		t.Errorf("%d %+v", code, a)
	}
	w := httptest.NewRecorder()
	h.Live(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/healthz", nil))
	if w.Code != 200 {
		t.Errorf("liveness while draining: %d", w.Code)
	}
}
