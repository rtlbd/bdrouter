package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/rtlbd/bdrouter/apps/core/internal/admin"
	"github.com/rtlbd/bdrouter/apps/core/internal/aigateway"
	"github.com/rtlbd/bdrouter/apps/core/internal/apikeys"
	"github.com/rtlbd/bdrouter/apps/core/internal/inference"
	"github.com/rtlbd/bdrouter/apps/core/internal/management"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/database"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/health"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/httpserver"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/valkey"
	"github.com/rtlbd/bdrouter/apps/core/internal/ratelimit"
	"github.com/rtlbd/bdrouter/apps/core/internal/securityevents"
)

// shutdownGrace is how long running requests may take to finish after a stop signal: as long
// as the other limits let a request take from its first byte to its settlement. A request
// that is cut off is lost for the customer and leaves its hold open. Without such requests
// the process stops at once. The platform that runs the container must wait longer than this
// before it kills the process, because the server and the jobs have work to finish after it.
const shutdownGrace = httpserver.BodyReadTimeout + inference.HoldLease

// edge runs the Inference API until ctx ends.
func edge(ctx context.Context, env environment) error {
	cfg, err := config.LoadEdge(env.getenv)
	if err != nil {
		return invalidConfiguration(err)
	}
	gateway, err := newGateway(cfg.Gateway)
	if err != nil {
		return invalidConfiguration(err)
	}
	client, err := valkey.Open(cfg.ValkeyURL, "edge")
	if err != nil {
		return invalidConfiguration(err)
	}
	defer client.Close()
	b, err := newBase(ctx, env, cfg.LogLevel, cfg.Database)
	if err != nil {
		return err
	}
	inferenceAPI, err := b.inferenceAPI(cfg, client, securityevents.NewRecorder(b.pool, b.log, b.registry), gateway)
	if err != nil {
		return invalidConfiguration(err)
	}
	return b.run(ctx, parts{
		checks:       []health.Check{b.databaseCheck(), health.GatewayCheck(gateway)},
		surfaces:     b.listeners(cfg.MaxRequestBodyBytes, surfaceAt{cfg.InferenceAddr, inferenceSurface(inferenceAPI)}),
		internalAddr: cfg.InternalAddr, grace: shutdownGrace,
	})
}

func (b base) inferenceAPI(cfg config.Edge, client valkey.Client, events *securityevents.Recorder, gateway aigateway.Gateway) (*inference.Service, error) {
	return inference.NewService(inference.Deps{
		Pool:    b.pool,
		Keys:    apikeys.NewGate(b.pool, client, cfg.APIKeyPeppers, cfg.AuthCacheKey, b.log, b.registry),
		PreAuth: ratelimit.NewPreAuth(cfg.Limits.IPFailuresPerMinute),
		Limiter: ratelimit.NewLimiter(client, cfg.Limits, b.log, b.registry),
		Events:  events, Gateway: gateway, TrustedProxies: cfg.TrustedProxies, MessagesPerRequest: cfg.Limits.MessagesPerRequest,
		Log: b.log, Registry: b.registry,
	})
}

// serve runs every listener and every background job in one process until ctx ends.
func serve(ctx context.Context, env environment) error {
	cfg, err := config.LoadServe(env.getenv)
	workerCfg, workerErr := config.LoadJobs(env.getenv)
	if err := errors.Join(err, workerErr); err != nil {
		return invalidConfiguration(err)
	}
	gateway, err := newGateway(cfg.Edge.Gateway)
	if err != nil {
		return invalidConfiguration(err)
	}
	forWorker, err := newPlatformGateway(workerCfg.Gateway, workerCfg.Evidence)
	if err != nil {
		return invalidConfiguration(err)
	}
	client, err := valkey.Open(cfg.Edge.ValkeyURL, "serve")
	if err != nil {
		return invalidConfiguration(err)
	}
	defer client.Close()
	b, err := newBase(ctx, env, cfg.Edge.LogLevel, cfg.Edge.Database)
	if err != nil {
		return err
	}
	// The staff part and the jobs have the role that each has as a process of its own, so that a missing
	// right shows here and not in staging. The mail job belongs to the Management API.
	forStaff, forJobs := b, b
	if forStaff.pool, err = database.OpenPool(ctx, cfg.Admin.Database); err != nil {
		return err
	}
	if forJobs.pool, err = database.OpenPool(ctx, workerCfg.Database); err != nil {
		return err
	}
	events := securityevents.NewRecorder(b.pool, b.log, b.registry)
	inferenceAPI, err := b.inferenceAPI(cfg.Edge, client, events, gateway)
	if err != nil {
		return invalidConfiguration(err)
	}
	managementAPI, mail, err := b.managementAPI(cfg.API, client, events)
	if err != nil {
		return invalidConfiguration(err)
	}
	adminAPI, err := forStaff.adminAPI(cfg.Admin, client, events.On(forStaff.pool))
	if err != nil {
		return invalidConfiguration(err)
	}
	return b.run(ctx, parts{
		checks: []health.Check{
			b.databaseCheck(), {Name: "postgres_staff", Probe: forStaff.pool.Ping}, {Name: "postgres_worker", Probe: forJobs.pool.Ping},
			health.GatewayCheck(gateway),
		},
		surfaces: b.listeners(cfg.Edge.MaxRequestBodyBytes,
			surfaceAt{cfg.Edge.InferenceAddr, inferenceSurface(inferenceAPI)},
			surfaceAt{cfg.API.ManagementAddr, managementSurface(managementAPI)},
			surfaceAt{cfg.Admin.AdminAddr, adminSurface(adminAPI)}),
		internalAddr: cfg.Edge.InternalAddr, grace: shutdownGrace,
		jobs:  append(forJobs.jobs(forWorker, workerCfg), mail),
		pools: []*pgxpool.Pool{forStaff.pool, forJobs.pool},
	})
}

// invalidConfiguration names each problem once. Two parts of a process can read the same variable.
func invalidConfiguration(err error) error {
	lines := []string{}
	for line := range strings.Lines(err.Error()) {
		if line = strings.TrimSpace(line); !slices.Contains(lines, line) {
			lines = append(lines, line)
		}
	}
	return fmt.Errorf("invalid configuration:\n%s", strings.Join(lines, "\n"))
}

// The three public surfaces. A route added here must also be described in
// api/openapi; a test compares the two.

func inferenceSurface(s *inference.Service) httpserver.Surface {
	return httpserver.Surface{Name: "inference", Routes: s.Routes(), WriteError: httpserver.WriteOpenAIError}
}

func managementSurface(a *management.API) httpserver.Surface {
	return httpserver.Surface{Name: "management", Routes: a.Routes(), WriteError: httpserver.WriteProblem}
}

func adminSurface(a *admin.API) httpserver.Surface {
	return httpserver.Surface{Name: "admin", Routes: a.Routes(), WriteError: httpserver.WriteProblem}
}

type surfaceAt struct {
	addr    string
	surface httpserver.Surface
}

func (b base) listeners(maxBodyBytes int64, surfaces ...surfaceAt) []httpserver.Listener {
	metrics := httpserver.NewMetrics(b.registry)
	listeners := make([]httpserver.Listener, 0, len(surfaces))
	for _, s := range surfaces {
		s.surface.MaxBodyBytes, s.surface.Log, s.surface.Metrics = maxBodyBytes, b.log, metrics
		listeners = append(listeners, httpserver.Listener{Name: s.surface.Name, Addr: s.addr, Handler: s.surface.Handler()})
	}
	return listeners
}
