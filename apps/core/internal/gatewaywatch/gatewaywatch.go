// Package gatewaywatch watches the gateway in the worker: the probes that staff request, the check of
// every active route, the health and the configuration of the gateway, and what the providers cost.
//
// It stops nothing by itself. The one exception is a provider model that does not keep its output cap;
// a function of the database stops its routes. Design: docs/ARCHITECTURE.md, ADR-29, and
// docs/BILLING_DESIGN.md, section 15.4.
package gatewaywatch

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/rtlbd/bdrouter/apps/core/internal/aigateway"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/settings"
	"github.com/rtlbd/bdrouter/apps/core/internal/pricing"
)

// Working defaults.
const (
	callTimeout  = 60 * time.Second // of a probe or a check
	probeLease   = 2 * time.Minute  // longer than the call and storing its result
	askTimeout   = 30 * time.Second // of a question to the gateway that calls no provider
	readTimeout  = 30 * time.Second // of a read of the database
	drainTimeout = time.Second      // of the read of drain mode, before an alert
	writeTimeout = 5 * time.Second  // of a result, also when the process has to stop
	alertRepeat  = time.Hour        // while a condition lasts
)

// Gateway is the gateway as this package uses it.
type Gateway interface {
	aigateway.Chatter
	aigateway.HealthInspector
	aigateway.ConfigurationChecker
	aigateway.EvidenceLister
	aigateway.EvidenceHealthReader
}

// Service does the work. Only one process at a time needs to run it. With two of them a probe still runs
// once; the other checks run twice and repeat their alerts.
type Service struct {
	pool      *pgxpool.Pool
	gateway   Gateway
	prices    pricing.Book
	settings  *settings.Settings
	intervals config.Intervals
	log       *slog.Logger
	alerts    *alerts
	spent     *prometheus.GaugeVec

	callTimeout time.Duration // a test shortens it
}

// New returns the service. The pool has the role of the worker.
func New(pool *pgxpool.Pool, gateway Gateway, intervals config.Intervals, log *slog.Logger, registry prometheus.Registerer) *Service {
	s := &Service{
		pool: pool, gateway: gateway, prices: pricing.Book{Pool: pool}, settings: settings.New(pool), intervals: intervals, log: log,
		alerts: newAlerts(log),
		spent: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "bdrouter_provider_spend_usd",
			Help: "What a provider cost in the last hour.",
		}, []string{"provider", "part"}),
		callTimeout: callTimeout,
	}
	registry.MustRegister(s.alerts.count, s.spent)
	return s
}

// Run works until ctx ends and returns nil. The jobs do not wait for each other: a gateway that hangs
// must not delay the spend alarm. A round that fails is reported, and the next one tries again.
func (s *Service) Run(ctx context.Context) error {
	var jobs sync.WaitGroup
	for _, job := range []struct {
		name  string
		pause time.Duration
		round func(context.Context) error
	}{
		{"probes", s.intervals.RouteProbe, s.probe},
		{"drift", s.intervals.DriftCheck, s.checkDrift},
		{"health", s.intervals.GatewayCheck, s.checkHealth},
		{"spend", s.intervals.SpendCheck, s.checkSpend},
	} {
		jobs.Go(func() {
			every(ctx, job.pause, func(ctx context.Context) {
				err := job.round(ctx)
				switch {
				case ctx.Err() != nil: // work that was cut off by the end of the process is no failure
				case err != nil:
					s.raise(ctx, checkFailed, job.name, "job", job.name, "error", err.Error())
				default:
					s.alerts.clear(checkFailed, job.name)
				}
			})
		})
	}
	jobs.Wait()
	return nil
}

func every(ctx context.Context, pause time.Duration, round func(context.Context)) {
	ticker := time.NewTicker(pause)
	defer ticker.Stop()
	for ctx.Err() == nil {
		round(ctx)
		select {
		case <-ctx.Done():
		case <-ticker.C:
		}
	}
}

// storing gives a result the time to be stored, also when the process has to stop.
func storing(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), writeTimeout)
}
