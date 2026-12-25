package bifrost

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/rtlbd/bdrouter/apps/core/internal/aigateway"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/health"
)

const (
	keyAccepted = `{"type":"model_blocked","error":{"message":"` + marker + `"},"extra_fields":{"routing_info":{},"error_type":"policy_model_blocked"}}`
	keyUnknown  = `{"type":"access_not_found","error":{"message":"` + marker + `"},"extra_fields":{"routing_info":{},"error_type":"policy_access_denied"}}`
)

// fakeBifrost answers liveness and canaries and counts them.
type fakeBifrost struct {
	unhealthy atomic.Bool
	canary    atomic.Pointer[http.HandlerFunc]
	canaries  atomic.Int64
}

func (f *fakeBifrost) set(h http.HandlerFunc) { f.canary.Store(&h) }

func (f *fakeBifrost) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path != "/health":
		f.canaries.Add(1)
		(*f.canary.Load())(w, r)
	case f.unhealthy.Load():
		w.WriteHeader(http.StatusServiceUnavailable)
	}
}

func TestCanaryRequest(t *testing.T) {
	f := &fakeBifrost{}
	f.set(func(w http.ResponseWriter, r *http.Request) {
		h := r.Header
		if h.Get("X-Bf-Lh-Purpose") != "canary" || h.Get("X-Bf-Vk") != testKey || h.Get("X-Request-Id") == "" ||
			h.Get("X-Bf-Lh-Org") != "" || h.Get("X-Bf-Lh-Request") != "" {
			t.Errorf("headers %v", h)
		}
		var body struct{ Model string }
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Model != "a-provider/bdrouter-canary" {
			t.Errorf("model %q, %v", body.Model, err)
		}
		respond(403, keyAccepted)(w, r)
	})
	if err := newClient(t, f.ServeHTTP).Health(t.Context()); err != nil || f.canaries.Load() != 1 {
		t.Errorf("%v after %d canaries", err, f.canaries.Load())
	}
}

// Bifrost calls itself healthy in every case here.
func TestCanaryFailures(t *testing.T) {
	for name, answer := range map[string]http.HandlerFunc{
		"key not accepted":       respond(401, keyUnknown),
		"provider not on key":    respond(403, strings.Replace(keyAccepted, "policy_model_blocked", "policy_provider_blocked", 1)),
		"any model accepted":     respond(200, `{"choices":[{"message":{"content":"x"}}]}`),
		"right type, other code": respond(500, keyAccepted),
		"provider undeclared":    respond(400, `{"error":{"message":"`+marker+`"},"extra_fields":{"routing_info":{}}}`),
		"not JSON":               respond(403, marker),
		"connection cut":         func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) },
	} {
		f := &fakeBifrost{}
		f.set(answer)
		err := newClient(t, f.ServeHTTP).Health(t.Context())
		if err == nil || !strings.Contains(err.Error(), "profile managed-default") || strings.Contains(err.Error(), marker) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestCanaryIsRemembered(t *testing.T) {
	f := &fakeBifrost{}
	f.set(respond(403, keyAccepted))
	c := newClient(t, f.ServeHTTP)
	health := func(healthy bool, canaries int64) {
		t.Helper()
		if err := c.Health(t.Context()); (err == nil) != healthy || f.canaries.Load() != canaries {
			t.Errorf("%v after %d canaries, want healthy %t after %d", err, f.canaries.Load(), healthy, canaries)
		}
	}
	age := func(d time.Duration) { c.profiles["managed-default"].canary.until = time.Now().Add(d) }

	var polls sync.WaitGroup
	for range 20 {
		polls.Go(func() {
			if err := c.Health(t.Context()); err != nil {
				t.Error(err)
			}
		})
	}
	polls.Wait()
	health(true, 1)

	// Liveness is asked every time, and after an outage the key is checked again.
	f.unhealthy.Store(true)
	health(false, 1)
	f.unhealthy.Store(false)
	health(true, 2)

	f.set(respond(401, keyUnknown))
	health(true, 2)
	age(-1)
	health(false, 3)
	health(false, 3) // a failure is remembered too, for a shorter time
	if left := time.Until(c.profiles["managed-default"].canary.until); left > failedFor {
		t.Errorf("a failure is remembered for %s", left)
	}
	f.set(respond(403, keyAccepted))
	age(-1)
	health(true, 4)
}

// inProcess answers requests without a network, which the fake clock of synctest needs.
type inProcess struct{ http.Handler }

func (h inProcess) RoundTrip(r *http.Request) (*http.Response, error) {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w.Result(), nil
}

// The canary is no check of the start only. A key can pass for an hour and then stop
// working, while Bifrost goes on calling itself healthy (CT-21).
func TestKeyThatStopsWorkingTurnsReadinessOff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const interval = 10 * time.Second // of the health check in the Compose file
		f := &fakeBifrost{}
		f.set(respond(403, keyAccepted))
		c := clientFor(t, "http://gateway")
		c.http.Transport = inProcess{f}
		ready := health.New(slog.New(slog.DiscardHandler), health.GatewayCheck(c))
		poll := func() int {
			time.Sleep(interval)
			w := httptest.NewRecorder()
			ready.Ready(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/readyz", nil))
			return w.Code
		}
		// until polls up to that answer and returns the time it took.
		until := func(code int) time.Duration {
			start := time.Now()
			for poll() != code {
				if time.Since(start) > time.Hour {
					t.Fatalf("no answer %d within an hour", code)
				}
			}
			return time.Since(start)
		}

		for start := time.Now(); time.Since(start) < time.Hour; {
			if code := poll(); code != http.StatusOK {
				t.Fatalf("not ready while the key works: %d", code)
			}
		}
		if n, want := f.canaries.Load(), int64(time.Hour/(passedFor+interval)); n < want {
			t.Errorf("%d canaries in an hour, want at least %d", n, want)
		}
		f.set(respond(401, keyUnknown))
		if took := until(http.StatusServiceUnavailable); took > passedFor+interval {
			t.Errorf("not ready only after %s", took)
		}
		f.set(respond(403, keyAccepted))
		if took := until(http.StatusOK); took > failedFor+interval {
			t.Errorf("ready again only after %s", took)
		}
	})
}

// A poll that gives up must not mark the gateway as failed for the next one.
func TestAbandonedCanaryIsNotRemembered(t *testing.T) {
	f := &fakeBifrost{}
	f.set(func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		<-r.Context().Done()
	})
	c := newClient(t, f.ServeHTTP)
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if err := c.Health(ctx); err == nil {
		t.Error("a canary without an answer passed")
	}
	f.set(respond(403, keyAccepted))
	if err := c.Health(t.Context()); err != nil {
		t.Error(err)
	}
}

func TestInspect(t *testing.T) {
	for name, test := range map[string]struct {
		answer http.HandlerFunc
		want   string
	}{
		"good":                  {respond(403, keyAccepted), ""},
		"unknown key":           {respond(401, keyUnknown), "key_refused"},
		"everything allowed":    {respond(200, `{"choices":[{"message":{"content":"x"}}]}`), "not_refused"},
		"provider not on key":   {respond(403, strings.Replace(keyAccepted, "policy_model_blocked", "policy_provider_blocked", 1)), "unexpected_answer"},
		"provider undeclared":   {respond(400, `{"error":{},"extra_fields":{"routing_info":{}}}`), "unexpected_answer"},
		"right type, wrong 5xx": {respond(500, keyAccepted), "unexpected_answer"},
		"connection cut":        {func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }, "unexpected_answer"},
	} {
		t.Run(name, func(t *testing.T) {
			f := &fakeBifrost{}
			f.set(test.answer)
			c := newClient(t, f.ServeHTTP)
			want := aigateway.HealthReport{Canaries: map[string]string{"managed-default": test.want}}
			for n := int64(1); n <= 2; n++ { // nothing is remembered
				if got := c.Inspect(t.Context()); !reflect.DeepEqual(got, want) || f.canaries.Load() != n {
					t.Errorf("got %+v after %d canaries", got, f.canaries.Load())
				}
			}
		})
	}

	f := &fakeBifrost{}
	f.set(respond(403, keyAccepted))
	f.unhealthy.Store(true)
	if got := newClient(t, f.ServeHTTP).Inspect(t.Context()); !reflect.DeepEqual(got, aigateway.HealthReport{Liveness: "unhealthy"}) || f.canaries.Load() != 0 {
		t.Errorf("unhealthy: %+v", got)
	}
	server := httptest.NewServer(http.NotFoundHandler())
	server.Close()
	if got := clientFor(t, server.URL).Inspect(t.Context()); !reflect.DeepEqual(got, aigateway.HealthReport{Liveness: "unreachable"}) {
		t.Errorf("unreachable: %+v", got)
	}
}
