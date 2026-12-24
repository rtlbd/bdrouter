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

	// lastWords is what the handlers get after the grace period to record that their request
	// was cut off. It is part of the time that the platform must wait before it kills the process.
	lastWords = 15 * time.Second
)

// Listener is one address and the handler that serves it.
type Listener struct {
	Name    string
	Addr    string
	Handler http.Handler
}

// Group is a set of bound listeners that start and stop together.
type Group struct {
	log       *slog.Logger
	servers   []*server
	graceOver chan struct{}
	lastWords time.Duration
}

type server struct {
	name string
	http *http.Server
	net  net.Listener
}

type graceOverKey struct{}

// GraceOver returns a channel that is closed when the process has to stop and the grace
// period for running requests has passed. The handler then has a few seconds to put its work
// in order. The context of the request does not end at that moment, because that would look like
// a caller who has gone. Outside a Group the channel is nil, which never delivers.
func GraceOver(ctx context.Context) <-chan struct{} {
	over, _ := ctx.Value(graceOverKey{}).(chan struct{})
	return over
}

// Listen binds every address, or none. The last listener is shut down after the
// others, so that health and metrics stay available while requests finish.
func Listen(ctx context.Context, log *slog.Logger, listeners ...Listener) (*Group, error) {
	g := &Group{log: log, graceOver: make(chan struct{}), lastWords: lastWords}
	base := context.WithValue(context.WithoutCancel(ctx), graceOverKey{}, g.graceOver)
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
			BaseContext:       func(net.Listener) context.Context { return base },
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
// connection and gives running requests the grace period to finish. Handlers that still run
// after it learn that from GraceOver, and a moment later every connection is cut.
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
	ctx = context.WithoutCancel(ctx)
	defer g.close()
	public, last := g.servers[:len(g.servers)-1], g.servers[len(g.servers)-1:]
	if len(public) == 0 {
		public, last = last, nil
	}
	err := stop(ctx, grace, public)
	if err != nil {
		g.log.WarnContext(ctx, "the grace period is over")
		close(g.graceOver)
		_ = stop(ctx, g.lastWords, public) // the first error says that requests were cut off
	}
	return errors.Join(err, stop(ctx, lastListener, last))
}

// lastListener is what a request for health or metrics may still take at the very end.
const lastListener = time.Second

// stop shuts servers down and waits for their requests, at most for the given time.
func stop(ctx context.Context, wait time.Duration, servers []*server) error {
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	errs := make([]error, len(servers))
	var wg sync.WaitGroup
	for i, s := range servers {
		wg.Go(func() {
			if err := s.http.Shutdown(ctx); err != nil {
				errs[i] = fmt.Errorf("shut down %s: %w", s.name, err)
			}
		})
	}
	wg.Wait()
	return errors.Join(errs...)
}

// close cuts whatever is still open.
func (g *Group) close() {
	for _, s := range g.servers {
		_ = s.http.Close()
		_ = s.net.Close()
	}
}
