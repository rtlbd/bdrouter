package main

import (
	"context"
	"time"

	"github.com/rtlbd/bdrouter/apps/core/internal/apikeys"
	"github.com/rtlbd/bdrouter/apps/core/internal/approvals"
	"github.com/rtlbd/bdrouter/apps/core/internal/audit"
	"github.com/rtlbd/bdrouter/apps/core/internal/gatewaywatch"
	"github.com/rtlbd/bdrouter/apps/core/internal/idempotency"
	"github.com/rtlbd/bdrouter/apps/core/internal/identity"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/health"
	"github.com/rtlbd/bdrouter/apps/core/internal/reconciliation"
	"github.com/rtlbd/bdrouter/apps/core/internal/retention"
	"github.com/rtlbd/bdrouter/apps/core/internal/settlement"
	"github.com/rtlbd/bdrouter/apps/core/internal/staff"
)

// worker runs the background jobs until ctx ends. It serves no customer.
func worker(ctx context.Context, env environment) error {
	cfg, err := config.LoadWorker(env.getenv)
	if err != nil {
		return invalidConfiguration(err)
	}
	gateway, err := newPlatformGateway(cfg.Gateway, cfg.Evidence)
	if err != nil {
		return invalidConfiguration(err)
	}
	b, err := newBase(ctx, env, cfg.LogLevel, cfg.Database)
	if err != nil {
		return err
	}
	return b.run(ctx, parts{
		// Without the gateway the jobs still expire holds and check the ledger, so its absence
		// is an alert of settlement and not a reason to call the worker unfit.
		checks:       []health.Check{b.databaseCheck()},
		internalAddr: cfg.InternalAddr, grace: time.Second,
		jobs: b.jobs(gateway, cfg),
	})
}

// jobs returns the background jobs (docs/ARCHITECTURE.md section 6.1).
func (b base) jobs(gateway platformGateway, cfg config.Worker) []job {
	heads := audit.FileStore{Path: cfg.AuditHeadFile}
	return []job{
		{"settlement", settlement.New(b.pool, gateway, cfg.Intervals, b.log, b.registry).Run},
		{"reconciliation", reconciliation.New(b.pool, gateway, cfg.Intervals, b.log, b.registry).Run},
		{"gateway", gatewaywatch.New(b.pool, gateway, cfg.Intervals, b.log, b.registry).Run},
		{"audit", audit.New(b.pool, heads, cfg.Intervals, b.log, b.registry).Run},
		{"clean-up", retention.New(b.pool, cleanUpSteps(), cfg.Intervals, b.log, b.registry).Run},
	}
}

// cleanUpSteps end what has expired first and delete afterwards. The audit log is never deleted.
func cleanUpSteps() []retention.Step {
	return []retention.Step{
		{Name: "expire_api_keys", Run: apikeys.ExpireDue},
		{Name: "expire_approval_requests", Run: approvals.ExpireDue},
		{Name: "delete_customer_sessions_and_tokens", Run: identity.DeleteExpired},
		{Name: "delete_staff_sessions", Run: staff.DeleteExpired},
		{Name: "delete_idempotency_keys", Run: idempotency.DeleteExpired},
		{Name: "delete_security_events", Run: retention.DeleteSecurityEvents},
	}
}
