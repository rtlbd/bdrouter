// Command devseed loads the development seed into a migrated database and prints a new
// API key on standard output, once. It is not part of the bdrouter binary and refuses to
// run without the flag -dev.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/rtlbd/bdrouter/apps/core/internal/devseed"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/database"
)

// Exit codes.
const (
	exitOK      = 0
	exitFailure = 1
	exitUsage   = 2
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	context.AfterFunc(ctx, stop)
	os.Exit(run(ctx, os.Args[1:], os.Getenv, os.Stdout, os.Stderr))
}

func run(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("devseed", flag.ContinueOnError)
	flags.SetOutput(stderr)
	dev := flags.Bool("dev", false, "confirm that DATABASE_URL names a development database")
	if err := flags.Parse(args); err != nil {
		return exitUsage
	}
	if !*dev || flags.NArg() > 0 {
		_, _ = fmt.Fprintln(stderr, "devseed: writes fake credit and prices; run it as \"devseed -dev\", on a development database only")
		return exitUsage
	}
	if err := seed(ctx, getenv, stdout, stderr); err != nil {
		_, _ = fmt.Fprintf(stderr, "devseed: %v\n", err)
		return exitFailure
	}
	return exitOK
}

func seed(ctx context.Context, getenv func(string) string, stdout, stderr io.Writer) error {
	cfg, err := config.LoadDevSeed(getenv)
	if err != nil {
		return fmt.Errorf("invalid configuration:\n%w", err)
	}
	conn, err := database.Connect(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()

	key, err := devseed.Run(ctx, conn, cfg.APIKeyPepper)
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintln(stderr, "Development API key, shown only once. Prices and exchange rate are illustrative.")
	// The key is alone on standard output, so that a script can capture it.
	_, err = fmt.Fprintln(stdout, key.Reveal())
	return err
}
