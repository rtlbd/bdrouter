// Package httpserver runs the listeners of a Core process and gives every public API
// surface the same request handling: a request id, limits, one log line, metrics and
// errors authored by Core.
package httpserver

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"
)

const (
	readHeaderTimeout = 10 * time.Second
	idleTimeout       = 120 * time.Second
	maxHeaderBytes    = 32 << 10
)

// Listener is one address and the handler that serves it.
type Listener struct {
	Name    string
	Addr    string
	Handler http.Handler
}

// Group is a set of bound listeners that start and stop together.
type Group struct {
	log     *slog.Logger
	servers []*server
}

type server struct {
	name string
	http *http.Server
	net  net.Listener
}

// Listen binds every address, or none. The last listener is shut down after the
// others, so that health and metrics stay available while requests finish.
func Listen(ctx context.Context, log *slog.Logger, listeners ...Listener) (*Group, error) {
	g := &Group{log: log}
	for _, l := range listeners {
		bound, err := new(net.ListenConfig).Listen(ctx, "tcp", l.Addr)
		if err != nil {
			g.close()
			return nil, fmt.Errorf("listen for %s: %w", l.Name, err)
		}
		g.servers = append(g.servers, &server{name: l.Name, net: bound, http: &http.Server{
			Handler:           l.Handler,
			ReadHeaderTimeout: readHeaderTimeout,
			IdleTimeout:       idleTimeout,
			MaxHeaderBytes:    maxHeaderBytes,
			ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelWarn),
		}})
	}
	return g, nil
}

// Addr returns the bound address of the named listener.
func (g *Group) Addr(name string) string {
	for _, s := range g.servers {
		if s.name == name {
			return s.net.Addr().String()
		}
	}
	return ""
}

// Serve answers requests until ctx ends or a listener fails. It then accepts no new
// connection and gives running requests the grace period to finish.
func (g *Group) Serve(ctx context.Context, grace time.Duration) error {
	failed := make(chan error, len(g.servers))
	for _, s := range g.servers {
		g.log.InfoContext(ctx, "listening", "surface", s.name, "address", s.net.Addr().String())
		go func() {
			if err := s.http.Serve(s.net); !errors.Is(err, http.ErrServerClosed) {
				failed <- fmt.Errorf("serve %s: %w", s.name, err)
			}
		}()
	}
	var err error
	select {
	case <-ctx.Done():
		g.log.InfoContext(ctx, "shutting down", "grace_seconds", grace.Seconds())
	case err = <-failed:
	}
	return errors.Join(err, g.shutdown(ctx, grace))
}

func (g *Group) shutdown(ctx context.Context, grace time.Duration) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), grace)
	defer cancel()
	defer g.close()

	errs := make([]error, len(g.servers))
	stop := func(i int) {
		if err := g.servers[i].http.Shutdown(ctx); err != nil {
			errs[i] = fmt.Errorf("shut down %s: %w", g.servers[i].name, err)
		}
	}
	last := len(g.servers) - 1
	var wg sync.WaitGroup
	for i := range last {
		wg.Go(func() { stop(i) })
	}
	wg.Wait()
	stop(last)
	return errors.Join(errs...)
}

// close cuts whatever is still open.
func (g *Group) close() {
	for _, s := range g.servers {
		_ = s.http.Close()
		_ = s.net.Close()
	}
}
