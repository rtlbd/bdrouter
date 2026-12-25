// Package health answers the internal liveness and readiness endpoints.
package health

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/httpserver"
)

// checkTimeout bounds one readiness check.
const checkTimeout = 3 * time.Second

// Check probes one dependency. Probe returns nil when the dependency can be used.
type Check struct {
	Name  string
	Probe func(context.Context) error
}

// Gateway reports whether the AI data plane can serve requests: it is alive and an
// authenticated canary passes for every gateway profile. The gateway adapter implements it.
type Gateway interface {
	Health(context.Context) error
}

var errNoGateway = errors.New("no AI gateway is wired into this binary")

// GatewayCheck returns the readiness check of the data plane. Without a gateway the
// check always fails, because Core cannot do its job.
func GatewayCheck(g Gateway) Check {
	if g == nil {
		return Check{Name: "gateway", Probe: func(context.Context) error { return errNoGateway }}
	}
	return Check{Name: "gateway", Probe: g.Health}
}

// Health serves /healthz and /readyz.
type Health struct {
	log      *slog.Logger
	checks   []Check
	timeout  time.Duration
	draining atomic.Bool

	mu   sync.Mutex
	last map[string]string // last logged status of each check
}

// New returns the health endpoints of a process that needs the given dependencies.
func New(log *slog.Logger, checks ...Check) *Health {
	return &Health{log: log, checks: checks, timeout: checkTimeout, last: map[string]string{}}
}

// Drain makes the process report itself as not ready, before it stops.
func (h *Health) Drain() { h.draining.Store(true) }

// Live answers that the process is running. It checks no dependency.
func (h *Health) Live(w http.ResponseWriter, _ *http.Request) {
	httpserver.WriteJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// Ready runs every check. The answer names the checks and their result; the reason of
// a failure goes to the log only.
func (h *Health) Ready(w http.ResponseWriter, r *http.Request) {
	type answer struct {
		Status string            `json:"status"`
		Checks map[string]string `json:"checks,omitempty"`
	}
	if h.draining.Load() {
		httpserver.WriteJSON(w, http.StatusServiceUnavailable, answer{Status: "draining"})
		return
	}
	results := h.run(r.Context())
	a, code := answer{Status: "ready", Checks: map[string]string{}}, http.StatusOK
	for i, check := range h.checks {
		status := "ok"
		if results[i] != nil {
			status, a.Status, code = "unavailable", "not_ready", http.StatusServiceUnavailable
		}
		a.Checks[check.Name] = status
		h.logChange(r.Context(), check.Name, status, results[i])
	}
	httpserver.WriteJSON(w, code, a)
}

// run executes the checks in parallel. A check that ignores its context is abandoned
// at the timeout, so that the endpoint always answers.
func (h *Health) run(ctx context.Context) []error {
	ctx, cancel := context.WithTimeout(ctx, h.timeout)
	defer cancel()
	pending := make([]chan error, len(h.checks))
	for i, check := range h.checks {
		pending[i] = make(chan error, 1)
		go func() { pending[i] <- check.Probe(ctx) }()
	}
	results := make([]error, len(h.checks))
	for i := range pending {
		select {
		case results[i] = <-pending[i]:
		case <-ctx.Done():
			results[i] = ctx.Err()
		}
	}
	return results
}

// logChange logs a check when its status changes, not at every probe.
func (h *Health) logChange(ctx context.Context, name, status string, err error) {
	h.mu.Lock()
	changed := h.last[name] != status
	h.last[name] = status
	h.mu.Unlock()
	switch {
	case !changed:
	case err != nil:
		h.log.WarnContext(ctx, "readiness check fails", "check", name, "error", err)
	default:
		h.log.InfoContext(ctx, "readiness check passes", "check", name)
	}
}
