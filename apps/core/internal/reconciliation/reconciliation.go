// Package reconciliation proves that the money path has kept its invariants. It compares Core's
// records with each other and turns every disagreement into an item for a person; it never
// changes money. Design: docs/BILLING_DESIGN.md section 14, levels R1 and R2.
//
// It also consumes the outbox: the events of closed requests are what lets it check a request
// soon after its settlement, however long ago the request began.
package reconciliation

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/rtlbd/bdrouter/apps/core/internal/aigateway"
	"github.com/rtlbd/bdrouter/apps/core/internal/billing"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
)

const (
	// readTimeout bounds the reads of one run. A full run reads the whole ledger.
	readTimeout = 30 * time.Minute
	// writeTimeout bounds one short transaction. The writes of a step that has begun do not
	// stop when the process is asked to stop.
	writeTimeout = 30 * time.Second
	// healthTimeout bounds the question to the gateway about its records.
	healthTimeout = 10 * time.Second
)

// Service runs reconciliation and consumes the outbox. Any number of processes may run it:
// repeating a check opens no second item, and repeating an event changes nothing.
type Service struct {
	pool      *pgxpool.Pool
	health    aigateway.EvidenceHealthReader
	intervals config.Intervals
	log       *slog.Logger

	alerts        *prometheus.CounterVec
	openItems     *prometheus.GaugeVec
	outboxPending prometheus.Gauge
	outboxOldest  prometheus.Gauge
	stuckAlertAt  time.Time // the last outbox_stuck alert; only the outbox loop uses it

	// Constants that a test shortens.
	settledAfter      time.Duration
	checkpointEntries int
}

// New returns the service. The health reader is asked about lost evidence only.
func New(pool *pgxpool.Pool, health aigateway.EvidenceHealthReader, intervals config.Intervals, log *slog.Logger,
	registry prometheus.Registerer) *Service {
	s := &Service{
		pool: pool, health: health, intervals: intervals, log: log,
		alerts: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "bdrouter_reconciliation_alerts_total",
			Help: "Events of reconciliation that staff must look at.",
		}, []string{"event"}),
		openItems: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "bdrouter_reconciliation_open_items",
			Help: "Reconciliation items that nobody has resolved.",
		}, []string{"severity"}),
		outboxPending: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "bdrouter_outbox_pending",
			Help: "Outbox events that have not been processed.",
		}),
		outboxOldest: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "bdrouter_outbox_oldest_seconds",
			Help: "Age of the oldest outbox event that has not been processed.",
		}),
		settledAfter:      settledAfter,
		checkpointEntries: checkpointEntries,
	}
	registry.MustRegister(s.alerts, s.openItems, s.outboxPending, s.outboxOldest)
	return s
}

// Run works until ctx ends and then finishes the step it is in. A round that fails is reported
// and repeated after the next interval.
func (s *Service) Run(ctx context.Context) error {
	var loops sync.WaitGroup
	loops.Go(func() { every(ctx, s.intervals.Outbox, s.consumeOutbox) })
	loops.Go(func() { every(ctx, s.intervals.Reconciliation, s.reconcile) })
	loops.Wait()
	return nil
}

// every waits before the first round too: after a pause of the worker, the sweeper gets its
// chance to clear up before a check of its work.
func every(ctx context.Context, pause time.Duration, round func(context.Context)) {
	ticker := time.NewTicker(pause)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			round(ctx)
		}
	}
}

// reconcile runs both levels once.
func (s *Service) reconcile(ctx context.Context) {
	for _, l := range levels {
		if err := s.run(ctx, l); err != nil {
			s.failed(ctx, string(l.kind), err)
		}
	}
	if err := s.countOpenItems(ctx); err != nil {
		s.failed(ctx, "open_items", err)
	}
}

func (s *Service) countOpenItems(ctx context.Context) error {
	rows, err := s.pool.Query(ctx, "SELECT severity, count(*) FROM reconciliation_items WHERE status = 'open' GROUP BY severity")
	if err != nil {
		return err
	}
	defer rows.Close()
	counts := map[billing.Severity]int64{billing.SeverityInfo: 0, billing.SeverityWarning: 0, billing.SeverityCritical: 0}
	for rows.Next() {
		var severity billing.Severity
		var n int64
		if err := rows.Scan(&severity, &n); err != nil {
			return err
		}
		counts[severity] = n
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for severity, n := range counts {
		s.openItems.WithLabelValues(string(severity)).Set(float64(n))
	}
	return nil
}

// failed reports work that did not succeed. Work that was cut off by the end of the process is
// no failure.
func (s *Service) failed(ctx context.Context, job string, err error) {
	if ctx.Err() != nil {
		return
	}
	s.alert("run_failed", "job", job, "error", err.Error())
}

func (s *Service) alert(event string, attrs ...any) {
	s.alerts.WithLabelValues(event).Inc()
	s.log.Error("reconciliation alert", append([]any{"event", event}, attrs...)...)
}

func detached(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), writeTimeout)
}
