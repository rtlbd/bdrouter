// Package retention is the clean-up job of the worker: it ends what has expired and deletes what is
// past its retention (docs/SECURITY.md, section 12.3; the periods are working defaults, OD-14).
package retention

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
)

const (
	// batchRows is what one call of a step may work on.
	batchRows = 1000
	// maxBatches ends the turn of a step in one round, so that one with an endless backlog, or one
	// that never gets rid of its rows, does not keep the others from their work.
	maxBatches = 200
	// stepTimeout bounds one call. A call that has begun does not stop when the process is asked to stop.
	stepTimeout = 30 * time.Second
	// stopGrace is what such a call may still use then. It is less than the grace that the process
	// gives its jobs (jobGrace of cmd/bdrouter).
	stopGrace = 10 * time.Second
)

// Step is one part of the job. It works on at most batch rows and returns how many it did.
type Step struct {
	Name string
	Run  func(ctx context.Context, pool *pgxpool.Pool, batch int) (int64, error)
}

// Service runs the steps. Any number of processes may run it.
type Service struct {
	pool      *pgxpool.Pool
	intervals config.Intervals
	log       *slog.Logger
	alerts    *prometheus.CounterVec
	rows      *prometheus.CounterVec
	steps     []Step
}

// New returns the job with these steps. DeleteSecurityEvents is one of them; the others belong to the
// packages that own the tables.
func New(pool *pgxpool.Pool, steps []Step, intervals config.Intervals, log *slog.Logger, registry prometheus.Registerer) *Service {
	s := &Service{pool: pool, steps: steps, intervals: intervals, log: log,
		alerts: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "bdrouter_retention_alerts_total",
			Help: "Steps of the clean-up that failed.",
		}, []string{"event"}),
		rows: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "bdrouter_retention_rows_total",
			Help: "Rows that the clean-up expired or deleted.",
		}, []string{"step"}),
	}
	registry.MustRegister(s.alerts, s.rows)
	return s
}

// Run works until ctx ends: every step in every round, again while it fills its batch. A step that
// fails is an alert and does not stop the others. The first round begins at once.
func (s *Service) Run(ctx context.Context) error {
	ticker := time.NewTicker(s.intervals.CleanUp)
	defer ticker.Stop()
	for {
		for _, step := range s.steps {
			s.run(ctx, step)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

func (s *Service) run(ctx context.Context, step Step) {
	for range maxBatches {
		if ctx.Err() != nil {
			return
		}
		n, err := s.call(ctx, step)
		s.rows.WithLabelValues(step.Name).Add(float64(n))
		if err != nil {
			s.alerts.WithLabelValues("step_failed").Inc()
			s.log.Error("retention alert", "event", "step_failed", "step", step.Name, "error", err.Error())
			return
		}
		if n < batchRows {
			return
		}
	}
}

func (s *Service) call(ctx context.Context, step Step) (int64, error) {
	work, cancel := context.WithTimeout(context.WithoutCancel(ctx), stepTimeout)
	defer cancel()
	defer context.AfterFunc(ctx, func() { time.AfterFunc(stopGrace, cancel) })()
	return step.Run(work, s.pool, batchRows)
}

// DeleteSecurityEvents calls the function of the database that deletes old security events. The
// function has the period and a batch of its own, 10,000 rows; the role of this process may not
// delete an event in any other way.
func DeleteSecurityEvents(ctx context.Context, pool *pgxpool.Pool, _ int) (int64, error) {
	var deleted int64
	if err := pool.QueryRow(ctx, "SELECT delete_expired_security_events()").Scan(&deleted); err != nil {
		return 0, fmt.Errorf("delete old security events: %w", err)
	}
	return deleted, nil
}
