// Command bdrouter is BDRouter Core. The subcommand decides which part of the system
// the process runs.
package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
)

// Exit codes.
const (
	exitOK           = 0
	exitFailure      = 1
	exitUsage        = 2
	exitNotAvailable = 3
)

const usage = `Usage: bdrouter <command>

Commands:
  serve        run every listener and every background job in one process (development)
  edge         public inference ingress
  worker       background jobs: deferred settlement, expiry of holds, reconciliation
  migrate      apply the database migrations, then exit
  healthcheck  ask the local process whether it is ready (for container health checks)

Not available yet:
  api          customer management API (Phase 3)
  admin        staff admin API (Phase 3)
  staff        operator command line (Phase 3)

Settings come from environment variables; see .env.example.
`

// plannedPhase names the roadmap phase that delivers a command which only exists as an
// entry point today.
var plannedPhase = map[string]int{"api": 3, "admin": 3, "staff": 3}

// environment is what a command receives from the operating system.
type environment struct {
	getenv func(string) string
	stdout io.Writer
	stderr io.Writer
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	// After the first signal the default behaviour returns, so that a second one kills
	// a process that does not stop.
	context.AfterFunc(ctx, stop)
	os.Exit(run(ctx, os.Args[1:], environment{getenv: os.Getenv, stdout: os.Stdout, stderr: os.Stderr}))
}

func run(ctx context.Context, args []string, env environment) int {
	if len(args) == 0 {
		_, _ = fmt.Fprint(env.stderr, usage)
		return exitUsage
	}
	command := args[0]
	if phase, planned := plannedPhase[command]; planned {
		_, _ = fmt.Fprintf(env.stderr, "bdrouter %s: not available until Phase %d\n", command, phase)
		return exitNotAvailable
	}
	if len(args) > 1 {
		_, _ = fmt.Fprintf(env.stderr, "bdrouter %s: takes no arguments\n", command)
		return exitUsage
	}
	var err error
	switch command {
	case "serve":
		err = serve(ctx, env)
	case "edge":
		err = edge(ctx, env)
	case "worker":
		err = worker(ctx, env)
	case "migrate":
		err = runMigrations(ctx, env)
	case "healthcheck":
		err = healthcheck(ctx, env)
	case "help", "-h", "--help":
		_, _ = fmt.Fprint(env.stdout, usage)
	default:
		_, _ = fmt.Fprintf(env.stderr, "bdrouter: unknown command %q\n\n%s", command, usage)
		return exitUsage
	}
	if err != nil {
		_, _ = fmt.Fprintf(env.stderr, "bdrouter %s: %v\n", command, err)
		return exitFailure
	}
	return exitOK
}
