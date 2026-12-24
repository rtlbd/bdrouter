package main

import (
	"context"
	"time"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/health"
	"github.com/rtlbd/bdrouter/apps/core/internal/reconciliation"
	"github.com/rtlbd/bdrouter/apps/core/internal/settlement"
)

// worker runs the background jobs until ctx ends. It serves no customer.
func worker(ctx context.Context, env environment) error {
	cfg, err := config.LoadWorker(env.getenv)
	if err != nil {
		return invalidConfiguration(err)
	}
	records, err := newEvidence(cfg.Evidence)
	if err != nil {
		return invalidConfiguration(err)
	}
	b, err := newBase(ctx, env, cfg.LogLevel, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	return b.run(ctx, parts{
		// Without the gateway the jobs still expire holds and check the ledger, so its absence
		// is an alert of settlement and not a reason to call the worker unfit.
		checks:       []health.Check{b.databaseCheck()},
		internalAddr: cfg.InternalAddr, grace: time.Second,
		jobs: b.jobs(records, cfg.Intervals),
	})
}

// jobs returns the background jobs (docs/ARCHITECTURE.md section 6.1).
func (b base) jobs(records evidence, intervals config.Intervals) []job {
	return []job{
		{"settlement", settlement.New(b.pool, records, intervals, b.log, b.registry).Run},
		{"reconciliation", reconciliation.New(b.pool, records, intervals, b.log, b.registry).Run},
	}
}
