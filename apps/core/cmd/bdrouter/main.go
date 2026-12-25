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
	exitOK      = 0
	exitFailure = 1
	exitUsage   = 2
)

const usage = `Usage: bdrouter <command>

Commands:
  serve        run every listener and every background job in one process (development)
  edge         public inference ingress
  api          customer management API
  admin        staff admin API
  worker       background jobs: deferred settlement, expiry of holds, reconciliation, audit chain, clean-up
  staff        operator command line for staff accounts; see bdrouter staff help
  migrate      apply the database migrations, then exit
  healthcheck  ask the local process whether it is ready (for container health checks)

Settings come from environment variables; see .env.example.
`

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
	if len(args) > 1 && command != "staff" {
		_, _ = fmt.Fprintf(env.stderr, "bdrouter %s: takes no arguments\n", command)
		return exitUsage
	}
	var err error
	switch command {
	case "serve":
		err = serve(ctx, env)
	case "edge":
		err = edge(ctx, env)
	case "api":
		err = runAPI(ctx, env)
	case "admin":
		err = runAdmin(ctx, env)
	case "worker":
		err = worker(ctx, env)
	case "staff":
		err = staffCommand(ctx, env, args[1:])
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
