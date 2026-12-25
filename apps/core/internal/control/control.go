// Package control is what staff steer of the platform: the settings and the drain mode. Only the Admin
// API may import it.
package control

import (
	"context"
	"log/slog"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/rtlbd/bdrouter/apps/core/internal/approvals"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/problem"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/unbuilt"
	"github.com/rtlbd/bdrouter/apps/core/internal/staff"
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

// Kinds returns the kinds of approval that change the data of this package, for approvals.New.
func Kinds(*Alerts) map[string]approvals.Kind {
	return map[string]approvals.Kind{approvals.SettingChange: {
		Request: staff.EditSettings, Approve: staff.ApproveSettings,
		Check: func(context.Context, pgx.Tx, approvals.Approval) error { return unbuilt.Err },
		Apply: func(context.Context, pgx.Tx, approvals.Approval) (before, after map[string]any, err error) {
			return nil, nil, unbuilt.Err
		},
		// A higher limit of what one person may do alone always needs a second person.
		Alone: func(context.Context, pgx.Tx, approvals.Approval) error { return problem.GuardRail },
	}}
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
