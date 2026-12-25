package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/database"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/health"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/httpserver"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/logging"
)

// jobGrace is how long the background jobs may take to finish the step they are in. A step
// that is cut off is not lost: its claim in the database lapses, and another round repeats it.
const jobGrace = 15 * time.Second

// base is what every long-running process has.
type base struct {
	log      *slog.Logger
	pool     *pgxpool.Pool
	registry *prometheus.Registry
	jobGrace time.Duration
}

func newBase(ctx context.Context, env environment, level slog.Level, db config.Database) (base, error) {
	pool, err := database.OpenPool(ctx, db)
	if err != nil {
		return base{}, err
	}
	registry := prometheus.NewRegistry()
	registry.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	return base{log: logging.New(env.stdout, level), pool: pool, registry: registry, jobGrace: jobGrace}, nil
}

func (b base) databaseCheck() health.Check { return health.Check{Name: "postgres", Probe: b.pool.Ping} }

// job is a loop that works until its context ends.
type job struct {
	name string
	run  func(context.Context) error
}

// parts are what a process does.
type parts struct {
	checks       []health.Check
	surfaces     []httpserver.Listener // for customers and staff
	internalAddr string
	grace        time.Duration // for running requests
	jobs         []job
	pools        []*pgxpool.Pool // closed with that of base
}

// run runs the process until ctx ends or a part of it fails, and then stops it in this order:
//
//  1. Readiness turns off, the surfaces accept nothing new, and running requests finish. This
//     can take minutes. The jobs go on, because they settle what the requests leave behind.
//  2. The internal endpoints close.
//  3. The jobs finish the step they are in.
//  4. The connections to the database close.
func (b base) run(ctx context.Context, p parts) error {
	ready := health.New(b.log, p.checks...)
	group, err := httpserver.Listen(ctx, b.log, append(p.surfaces, httpserver.Listener{
		Name: "internal", Addr: p.internalAddr, Handler: internalHandler(ready, b.registry, b.log),
	})...)
	if err != nil {
		return err
	}
	jobCtx, stopJobs := context.WithCancel(context.WithoutCancel(ctx))
	defer stopJobs()
	ctx, stop := context.WithCancel(ctx) // a job that fails stops the process
	defer stop()
	context.AfterFunc(ctx, ready.Drain)

	ends := make(chan error, len(p.jobs))
	for _, j := range p.jobs {
		b.log.InfoContext(ctx, "job started", "job", j.name)
		go func() {
			err := j.run(jobCtx)
			if err == nil && jobCtx.Err() == nil {
				err = errors.New("ended without being asked to")
			}
			if err != nil {
				err = fmt.Errorf("job %s: %w", j.name, err)
				stop() // otherwise the process looks healthy and does only a part of its work
			}
			ends <- err
		}()
	}

	errs := []error{group.Serve(ctx, p.grace)}
	stopJobs()
	timeout := time.After(b.jobGrace)
	for range p.jobs {
		select {
		case err := <-ends:
			errs = append(errs, err)
		case <-timeout:
			// Its connections stay open: closing the pool would wait for them.
			return errors.Join(append(errs, fmt.Errorf("a job did not stop within %s", b.jobGrace))...)
		}
	}
	for _, pool := range append(p.pools, b.pool) {
		pool.Close()
	}
	return errors.Join(errs...)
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
