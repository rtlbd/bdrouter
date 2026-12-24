package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/rtlbd/bdrouter/apps/core/internal/inference"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/database"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/health"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/httpserver"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/logging"
)

// shutdownGrace is how long running requests may take to finish after a stop signal: as long
// as the other limits let a request take from its first byte to its settlement. A request
// that is cut off is lost for the customer and leaves its hold open. Without such requests
// the process stops at once. The platform that runs the container must wait longer than this
// before it kills the process.
const shutdownGrace = httpserver.BodyReadTimeout + inference.HoldLease

// serve runs every listener in one process until ctx ends.
func serve(ctx context.Context, env environment) error {
	cfg, err := config.LoadServe(env.getenv)
	if err != nil {
		return fmt.Errorf("invalid configuration:\n%w", err)
	}
	gateway, err := newGateway(cfg.Gateway)
	if err != nil {
		return fmt.Errorf("invalid configuration:\n%w", err)
	}
	log := logging.New(env.stdout, cfg.LogLevel)

	pool, err := database.OpenPool(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()

	registry := prometheus.NewRegistry()
	registry.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	metrics := httpserver.NewMetrics(registry)

	ready := health.New(log, health.Check{Name: "postgres", Probe: pool.Ping}, health.GatewayCheck(gateway))
	completions := inference.New(pool, cfg.APIKeyPepper, gateway, log, registry)

	listeners := make([]httpserver.Listener, 0, 4)
	for _, l := range []struct {
		addr    string
		surface httpserver.Surface
	}{
		{cfg.InferenceAddr, inferenceSurface(completions)},
		{cfg.ManagementAddr, managementSurface()},
		{cfg.AdminAddr, adminSurface()},
	} {
		l.surface.MaxBodyBytes, l.surface.Log, l.surface.Metrics = cfg.MaxRequestBodyBytes, log, metrics
		listeners = append(listeners, httpserver.Listener{Name: l.surface.Name, Addr: l.addr, Handler: l.surface.Handler()})
	}
	listeners = append(listeners, httpserver.Listener{
		Name: "internal", Addr: cfg.InternalAddr, Handler: internalHandler(ready, registry, log),
	})

	group, err := httpserver.Listen(ctx, log, listeners...)
	if err != nil {
		return err
	}
	context.AfterFunc(ctx, ready.Drain)
	return group.Serve(ctx, shutdownGrace)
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

// internalHandler serves the operational endpoints, which are never routed publicly.
func internalHandler(h *health.Health, registry *prometheus.Registry, log *slog.Logger) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", h.Live)
	mux.HandleFunc("GET /readyz", h.Ready)
	mux.Handle("GET /metrics", promhttp.HandlerFor(registry, promhttp.HandlerOpts{
		ErrorLog: slog.NewLogLogger(log.Handler(), slog.LevelError),
	}))
	return mux
}
