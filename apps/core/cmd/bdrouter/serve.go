package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/rtlbd/bdrouter/apps/core/internal/inference"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/health"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/httpserver"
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
	b, err := newBase(ctx, env, cfg.LogLevel, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	return b.run(ctx, parts{
		checks: []health.Check{b.databaseCheck(), health.GatewayCheck(gateway)},
		surfaces: b.listeners(cfg.MaxRequestBodyBytes,
			surfaceAt{cfg.InferenceAddr, inferenceSurface(inference.New(b.pool, cfg.APIKeyPepper, gateway, b.log, b.registry))}),
		internalAddr: cfg.InternalAddr, grace: shutdownGrace,
	})
}

// serve runs every listener and every background job in one process until ctx ends.
func serve(ctx context.Context, env environment) error {
	cfg, err := config.LoadServe(env.getenv)
	workerCfg, workerErr := config.LoadWorker(env.getenv)
	if err := errors.Join(err, workerErr); err != nil {
		return invalidConfiguration(err)
	}
	gateway, err := newGateway(cfg.Gateway)
	if err != nil {
		return invalidConfiguration(err)
	}
	records, err := newEvidence(workerCfg.Evidence)
	if err != nil {
		return invalidConfiguration(err)
	}
	b, err := newBase(ctx, env, cfg.LogLevel, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	return b.run(ctx, parts{
		checks: []health.Check{b.databaseCheck(), health.GatewayCheck(gateway)},
		surfaces: b.listeners(cfg.MaxRequestBodyBytes,
			surfaceAt{cfg.InferenceAddr, inferenceSurface(inference.New(b.pool, cfg.APIKeyPepper, gateway, b.log, b.registry))},
			surfaceAt{cfg.ManagementAddr, managementSurface()},
			surfaceAt{cfg.AdminAddr, adminSurface()}),
		internalAddr: cfg.InternalAddr, grace: shutdownGrace,
		jobs: b.jobs(records, workerCfg.Intervals),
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

func managementSurface() httpserver.Surface {
	return httpserver.Surface{Name: "management", WriteError: httpserver.WriteProblem}
}

func adminSurface() httpserver.Surface {
	return httpserver.Surface{Name: "admin", WriteError: httpserver.WriteProblem}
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
