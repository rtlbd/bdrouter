// Command devseed loads the development seed into a migrated database and prints a new
// API key on standard output, once. With -credit-org it gives an existing organization credit
// instead, and prints nothing on standard output. It is not part of the bdrouter binary and refuses to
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

	"github.com/google/uuid"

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
	dev := flags.Bool("dev", false, "confirm that MIGRATE_DATABASE_URL names a development database")
	var creditOrg uuid.UUID
	flags.TextVar(&creditOrg, "credit-org", uuid.Nil, "give 500 BDT of fake credit to the organization with this `id`")
	if err := flags.Parse(args); err != nil {
		return exitUsage
	}
	if !*dev || flags.NArg() > 0 {
		_, _ = fmt.Fprintln(stderr, "devseed: writes fake credit and prices; run it as \"devseed -dev\", on a development database only")
		return exitUsage
	}
	credit := false
	flags.Visit(func(f *flag.Flag) { credit = credit || f.Name == "credit-org" })
	if credit && creditOrg == uuid.Nil {
		_, _ = fmt.Fprintln(stderr, "devseed: -credit-org needs the id of an organization")
		return exitUsage
	}
	if err := seed(ctx, getenv, creditOrg, stdout, stderr); err != nil {
		_, _ = fmt.Fprintf(stderr, "devseed: %v\n", err)
		return exitFailure
	}
	return exitOK
}

func seed(ctx context.Context, getenv func(string) string, creditOrg uuid.UUID, stdout, stderr io.Writer) error {
	cfg, err := config.LoadDevSeed(getenv)
	if err != nil {
		return fmt.Errorf("invalid configuration:\n%w", err)
	}
	conn, err := database.Connect(ctx, cfg.Database)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()

	if creditOrg != uuid.Nil {
		if err := devseed.Credit(ctx, conn, creditOrg); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(stderr, "Organization %s has 500 BDT more. The credit is fake.\n", creditOrg)
		return nil
	}
	key, err := devseed.Run(ctx, conn, cfg.APIKeyPepper)
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintln(stderr, "Development API key, shown only once. Prices and exchange rate are illustrative.")
	// The key is alone on standard output, so that a script can capture it.
	_, err = fmt.Fprintln(stdout, key.Reveal())
	return err
}
