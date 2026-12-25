// Package pricebook is what staff see and change of the prices and the exchange rate. Every change is a
// new version that a second person approves, or one person alone within the guard rail. Only the Admin
// API may import it. Design: docs/BILLING_DESIGN.md, section 3.6.
package pricebook

import (
	"context"
	"log/slog"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/rtlbd/bdrouter/apps/core/internal/approvals"
	"github.com/rtlbd/bdrouter/apps/core/internal/staff"
)

// Alerts tell staff of a price that they must look at.
type Alerts struct {
	log    *slog.Logger
	events *prometheus.CounterVec
}

// NewAlerts returns the alerts of this package. A process has one.
func NewAlerts(log *slog.Logger, registry prometheus.Registerer) *Alerts {
	a := &Alerts{log: log, events: prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "bdrouter_pricing_alerts_total",
		Help: "Changes of the prices that staff must look at.",
	}, []string{"event"})}
	registry.MustRegister(a.events)
	return a
}

func (a *Alerts) raise(event string, attrs ...any) {
	a.events.WithLabelValues(event).Inc()
	a.log.Error("pricing alert", append([]any{"event", event}, attrs...)...)
}

// Kinds returns the kinds of approval that change the data of this package, for approvals.New.
func Kinds(alerts *Alerts) map[string]approvals.Kind {
	kind := approvals.Kind{
		Request: staff.RequestPrices, Approve: staff.ApprovePrices,
		Check: check, Apply: apply, Alone: alone,
		Review: func(ctx context.Context, tx pgx.Tx, a approvals.Approval) (any, error) { return review(ctx, tx, a) },
		Applied: func(a approvals.Approval, after map[string]any) {
			if after[belowCost] == true {
				alerts.raise(belowCost, "approval_request_id", a.ID.String(), "subject_type", a.SubjectType, "single_operator", a.SingleOperator)
			}
		},
	}
	return map[string]approvals.Kind{approvals.PriceChange: kind, approvals.FXChange: kind}
}

// Service reads the versions for staff and asks for new ones.
type Service struct {
	pool      *pgxpool.Pool
	approvals *approvals.Service
	alerts    *Alerts
}

// New returns the service.
func New(pool *pgxpool.Pool, requests *approvals.Service, alerts *Alerts) *Service {
	return &Service{pool: pool, approvals: requests, alerts: alerts}
}
