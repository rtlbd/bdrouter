// Package settlement runs the background jobs that close what the serving process could not
// (docs/BILLING_DESIGN.md section 6.5): the worker settles parked requests, recovers requests
// whose process died and captures evidence that arrives late, and the sweeper ends holds that
// are past their expiry. This package decides; package billing moves the money.
package settlement

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/rtlbd/bdrouter/apps/core/internal/aigateway"
	"github.com/rtlbd/bdrouter/apps/core/internal/billing"
	"github.com/rtlbd/bdrouter/apps/core/internal/catalog"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
	"github.com/rtlbd/bdrouter/apps/core/internal/pricing"
	"github.com/rtlbd/bdrouter/apps/core/internal/wallet"
)

const (
	batchSize     = 50
	lookupTimeout = 10 * time.Second
	stopTimeout   = 5 * time.Second // to stop the routes of a provider model

	// lateEvidence is how long the worker looks for evidence after a hold has expired.
	lateEvidence = 24 * time.Hour

	// After so many failures in a row the gateway, or the database, is away, and the rest of the
	// round does not wait for it. A failure that is about one request does not count: the claims
	// of a batch come due together again, so odd requests would hold up the others for good.
	maxFailures = 3
)

// Service is the worker and the sweeper. Several processes may run one at the same time.
type Service struct {
	billing   *billing.Billing
	prices    pricing.Book
	catalog   catalog.Catalog
	evidence  aigateway.EvidenceReader
	intervals config.Intervals
	log       *slog.Logger

	alerts *prometheus.CounterVec
	closes *prometheus.CounterVec
	depth  *prometheus.GaugeVec
	oldest *prometheus.GaugeVec
}

// New returns the service.
func New(pool *pgxpool.Pool, evidence aigateway.EvidenceReader, intervals config.Intervals, log *slog.Logger, registry prometheus.Registerer) *Service {
	s := &Service{
		billing:   billing.New(pool),
		prices:    pricing.Book{Pool: pool},
		catalog:   catalog.Catalog{Pool: pool},
		evidence:  evidence,
		intervals: intervals,
		log:       log,
		alerts: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "bdrouter_settlement_alerts_total",
			Help: "Events of deferred settlement that staff must look at.",
		}, []string{"event"}),
		closes: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "bdrouter_settlement_closes_total",
			Help: "Holds closed by the background jobs.",
		}, []string{"closer", "result"}),
		depth: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "bdrouter_settlement_queue_depth",
			Help: "Requests that wait for the background jobs.",
		}, []string{"queue"}),
		oldest: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "bdrouter_settlement_oldest_seconds",
			Help: "Time that the oldest request of a queue has been waiting.",
		}, []string{"queue"}),
	}
	registry.MustRegister(s.alerts, s.closes, s.depth, s.oldest)
	return s
}

// Run works until ctx ends, finishes the request it is at and returns nil. A failure is
// logged and counted, and the next round tries again.
func (s *Service) Run(ctx context.Context) error {
	var jobs sync.WaitGroup
	jobs.Go(func() { every(ctx, s.intervals.Settlement, s.settle) })
	jobs.Go(func() { every(ctx, s.intervals.Sweeper, s.sweep) })
	jobs.Wait()
	return nil
}

func every(ctx context.Context, interval time.Duration, round func(context.Context)) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for ctx.Err() == nil {
		round(ctx)
		select {
		case <-ctx.Done():
		case <-ticker.C:
		}
	}
}

// settle is one round of the worker.
func (s *Service) settle(ctx context.Context) {
	r := &round{Service: s}
	for _, queue := range []billing.Queue{billing.QueueParked, billing.QueueOrphaned, billing.QueueExpired} {
		r.drain(ctx, queue, r.settleOne)
	}
	s.measure(ctx)
}

// sweep is one round of the sweeper.
func (s *Service) sweep(ctx context.Context) {
	r := &round{Service: s}
	r.drain(ctx, billing.QueueOverdue, r.sweepOne)
}

func (s *Service) measure(ctx context.Context) {
	for _, queue := range []billing.Queue{billing.QueueParked, billing.QueueOrphaned, billing.QueueExpired, billing.QueueOverdue} {
		count, oldest, err := s.billing.Backlog(ctx, queue)
		if err != nil {
			s.log.Warn("settlement backlog not measured", "queue", string(queue), "error", err.Error())
			return
		}
		s.depth.WithLabelValues(string(queue)).Set(float64(count))
		s.oldest.WithLabelValues(string(queue)).Set(oldest.Seconds())
	}
}

// round is one pass over the queues.
type round struct {
	*Service
	lookupFailures int // in a row
	alerted        bool
}

// drain works through the due requests of a queue, one at a time.
func (r *round) drain(ctx context.Context, queue billing.Queue, handle func(context.Context, billing.Claim) error) {
	failures, failed := 0, false
	for ctx.Err() == nil {
		claims, err := r.billing.Claim(ctx, queue, batchSize)
		if err != nil {
			r.alert("settlement_failed", "queue", string(queue), "error", err.Error())
			return
		}
		for _, c := range claims {
			if ctx.Err() != nil || failures == maxFailures {
				return // the claims that are left come back after their back-off
			}
			// Stopping must not cut a lookup short and take it for a failure.
			err := handle(context.WithoutCancel(ctx), c)
			switch {
			case err == nil, errors.Is(err, wallet.ErrClosed): // another actor was faster
				failures = 0
			default:
				failed = true
				if billing.Transient(err) {
					failures++
				}
				r.alert("settlement_failed", "request_id", c.RequestID.String(), "queue", string(queue), "error", err.Error())
			}
		}
		// The sweeper's queue shows a request again that could not be closed.
		if len(claims) < batchSize || failed {
			return
		}
	}
}

var errNotAsked = errors.New("the gateway did not answer the lookups before")

// fetch looks up the evidence of a request. An error says nothing about the request.
func (r *round) fetch(ctx context.Context, c billing.Claim) (aigateway.Evidence, error) {
	if r.lookupFailures >= maxFailures {
		return aigateway.Evidence{}, errNotAsked
	}
	ctx, cancel := context.WithTimeout(ctx, lookupTimeout)
	defer cancel()
	e, err := r.evidence.FetchEvidence(ctx, c.AttemptID)
	if err == nil {
		r.lookupFailures = 0
		return e, nil
	}
	if recordOnly(err) {
		r.lookupFailures = 0
	} else {
		r.lookupFailures++
	}
	if !r.alerted { // once per round
		r.alerted = true
		r.alert("evidence_unavailable", "request_id", c.RequestID.String(), "error", err.Error())
	}
	return aigateway.Evidence{}, err
}

// recordOnly reports whether a failed lookup is about its record only: the gateway has answered,
// and nobody can read the record.
func recordOnly(err error) bool {
	var e *aigateway.Error
	return errors.As(err, &e) && e.UpstreamStatus == http.StatusOK
}

// alert logs and counts an event that staff must look at.
func (s *Service) alert(event string, attrs ...any) {
	s.alerts.WithLabelValues(event).Inc()
	s.log.Error("settlement alert", append([]any{"event", event}, attrs...)...)
}
