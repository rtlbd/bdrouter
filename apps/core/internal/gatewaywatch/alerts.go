package gatewaywatch

import (
	"context"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/settings"
)

// The alerts.
const (
	gatewayNotAlive      = "gateway_not_alive"
	canaryFailed         = "canary_failed"
	routeFailed          = "route_failed"
	configurationChanged = "gateway_configuration_changed"
	evidenceUnavailable  = "spend_evidence_unavailable"
	routeStopped         = "route_stopped"
	spendRate            = "provider_spend_rate"
	callUnpriced         = "platform_call_unpriced"
	checkFailed          = "check_failed"       // a round could not do its work, mostly because the database is away
	routeNotDisabled     = "route_not_disabled" // an output cap does not hold, and storing that failed
)

// expectedInDrain is what the restart of the gateway causes, for which staff turn drain mode on. The
// results are stored all the same, and what still lasts at the end of drain mode is reported then.
var expectedInDrain = []string{gatewayNotAlive, canaryFailed, routeFailed, configurationChanged, evidenceUnavailable}

// condition is what an alert is about: an event, and the route, profile or provider that has it.
type condition struct{ event, subject string }

// alerts reports a condition at once and then hourly while it lasts. All jobs share one.
type alerts struct {
	log   *slog.Logger
	count *prometheus.CounterVec

	mu     sync.Mutex
	last   map[condition]time.Time
	repeat time.Duration
}

func newAlerts(log *slog.Logger) *alerts {
	return &alerts{
		log: log, last: map[condition]time.Time{}, repeat: alertRepeat,
		count: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "bdrouter_gateway_alerts_total",
			Help: "Events of the gateway and of the cost at providers that staff must look at.",
		}, []string{"event"}),
	}
}

// raise reports a condition, unless that was done less than an hour ago. No attribute may hold text of
// the gateway.
func (s *Service) raise(ctx context.Context, event, subject string, attrs ...any) {
	if slices.Contains(expectedInDrain, event) && s.draining(ctx) {
		return
	}
	a, c := s.alerts, condition{event, subject}
	a.mu.Lock()
	last, raised := a.last[c]
	due := !raised || time.Since(last) >= a.repeat
	if due {
		a.last[c] = time.Now()
	}
	a.mu.Unlock()
	if due {
		a.now(event, attrs...)
	}
}

// draining reads the setting itself. Settings.Draining gives an old answer to a second caller at the same
// moment, and the jobs do find the same fault at the same moment. Here no billing.Reserve decides afterwards.
func (s *Service) draining(ctx context.Context) bool {
	read, cancel := context.WithTimeout(ctx, drainTimeout)
	defer cancel()
	on, err := settings.DrainingNow(read, s.pool)
	if err != nil {
		return s.settings.Draining(ctx)
	}
	return on
}

// now reports something that has happened and does not last.
func (a *alerts) now(event string, attrs ...any) {
	a.count.WithLabelValues(event).Inc()
	a.log.Error("gateway alert", append([]any{"event", event}, attrs...)...)
}

// clear says that a condition is over, so the next time is reported at once.
func (a *alerts) clear(event, subject string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.last, condition{event, subject})
}
