// Command mock-upstream runs the scriptable mock provider, or a TCP forwarder.
//
//	mock-upstream [serve] [-listen :8080] [-datasheets DIR]
//	mock-upstream forward LISTEN=TARGET [LISTEN=TARGET ...]
//	mock-upstream healthcheck [-url http://127.0.0.1:8080/_mock/healthz]
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	mockupstream "github.com/rtlbd/bdrouter/tests/mock-upstream"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "mock-upstream:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	command := "serve"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		command, args = args[0], args[1:]
	}
	switch command {
	case "serve":
		return serve(ctx, args)
	case "forward":
		return forward(ctx, args)
	case "healthcheck":
		return healthcheck(ctx, args)
	default:
		return fmt.Errorf("unknown command %q", command)
	}
}

func serve(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("serve", flag.ContinueOnError)
	listen := flags.String("listen", ":8080", "address to listen on")
	datasheets := flags.String("datasheets", "", "directory to serve under /datasheets/")
	if err := parse(flags, args); err != nil {
		return err
	}
	var opts mockupstream.Options
	if *datasheets != "" {
		if info, err := os.Stat(*datasheets); err != nil {
			return err
		} else if !info.IsDir() {
			return fmt.Errorf("%s is not a directory", *datasheets)
		}
		opts.Datasheets = os.DirFS(*datasheets)
	}
	ln, err := new(net.ListenConfig).Listen(ctx, "tcp", *listen)
	if err != nil {
		return err
	}
	srv := &http.Server{
		Handler:           mockupstream.New(opts),
		ReadHeaderTimeout: 10 * time.Second,
		// Ending every request with the process releases the scripted hangs.
		BaseContext: func(net.Listener) context.Context { return ctx },
	}
	context.AfterFunc(ctx, func() { _ = srv.Close() })
	slog.Info("mock upstream listening", "addr", ln.Addr().String())
	if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func forward(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errors.New("forward needs at least one LISTEN=TARGET argument")
	}
	ctx, cancel := context.WithCancel(ctx)
	var active sync.WaitGroup
	defer active.Wait()
	defer cancel()
	failed := make(chan error, len(args))
	for _, arg := range args {
		listen, target, ok := strings.Cut(arg, "=")
		if !ok || listen == "" || target == "" {
			return fmt.Errorf("%q is not LISTEN=TARGET", arg)
		}
		ln, err := new(net.ListenConfig).Listen(ctx, "tcp", listen)
		if err != nil {
			return err
		}
		slog.Info("forwarding", "addr", ln.Addr().String(), "target", target)
		active.Go(func() { failed <- mockupstream.Forward(ctx, ln, target) })
	}
	return <-failed // Nil when ctx ended.
}

// healthcheck lets a container without a shell or curl check itself.
func healthcheck(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("healthcheck", flag.ContinueOnError)
	url := flags.String("url", "http://127.0.0.1:8080/_mock/healthz", "address to check")
	if err := parse(flags, args); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, *url, nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("unhealthy: %s", resp.Status)
	}
	return nil
}

func parse(flags *flag.FlagSet, args []string) error {
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", flags.Arg(0))
	}
	return nil
}
