// Package control is what staff steer of the platform: the settings and the drain mode. Only the Admin
// API may import it.
package control

import (
	"log/slog"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/rtlbd/bdrouter/apps/core/internal/approvals"
)

// Alerts tell staff of a change that they must look at.
type Alerts struct {
	log    *slog.Logger
	events *prometheus.CounterVec
}

// NewAlerts returns the alerts of this package. A process has one.
func NewAlerts(log *slog.Logger, registry prometheus.Registerer) *Alerts {
	a := &Alerts{log: log, events: prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "bdrouter_settings_alerts_total",
		Help: "Changes of the settings that staff must look at.",
	}, []string{"event"})}
	registry.MustRegister(a.events)
	return a
}

// changed reports a change after its commit, if it is one that staff must look at.
func (a *Alerts) changed(key, before, value string, by uuid.UUID) {
	event := ""
	switch {
	case known[key].guardsMoney:
		event = "money_guard_changed"
	case key == drainKey && value == "true":
		event = "drain_on"
	case key == drainKey:
		event = "drain_off"
	default:
		return
	}
	a.events.WithLabelValues(event).Inc()
	a.log.Error("settings alert", "event", event, "key", key, "before", before, "value", value, "staff_user_id", by.String())
}

// Service reads and changes the settings for staff.
type Service struct {
	pool      *pgxpool.Pool
	approvals *approvals.Service
	alerts    *Alerts
}

// New returns the service.
func New(pool *pgxpool.Pool, requests *approvals.Service, alerts *Alerts) *Service {
	return &Service{pool: pool, approvals: requests, alerts: alerts}
}
