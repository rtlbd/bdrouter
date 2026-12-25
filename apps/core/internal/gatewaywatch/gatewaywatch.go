// Package gatewaywatch watches the gateway in the worker: the probes that staff request, the check of
// every active route, the health and the configuration of the gateway, and what the providers cost.
package gatewaywatch

import (
	"context"
	"log/slog"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/rtlbd/bdrouter/apps/core/internal/aigateway"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/unbuilt"
)

// Gateway is the gateway as this package uses it.
type Gateway interface {
	aigateway.Chatter
	aigateway.HealthInspector
	aigateway.ConfigurationChecker
	aigateway.EvidenceLister
	aigateway.EvidenceHealthReader
}

// Service does the work. Only one process at a time needs to run it.
type Service struct {
	pool      *pgxpool.Pool
	gateway   Gateway
	intervals config.Intervals
	log       *slog.Logger
	registry  prometheus.Registerer
}

// New returns the service. The pool has the role of the worker.
func New(pool *pgxpool.Pool, gateway Gateway, intervals config.Intervals, log *slog.Logger, registry prometheus.Registerer) *Service {
	return &Service{pool: pool, gateway: gateway, intervals: intervals, log: log, registry: registry}
}

// Run works until ctx ends and returns nil. Not built yet: it says so and does nothing, because an
// error would stop the process with its other jobs.
func (s *Service) Run(ctx context.Context) error {
	s.log.Error("the gateway is not watched", "error", unbuilt.Err.Error())
	<-ctx.Done()
	return nil
}
