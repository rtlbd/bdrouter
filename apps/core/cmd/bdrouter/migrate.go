package main

import (
	"context"
	"fmt"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/database"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/logging"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/migrate"
	"github.com/rtlbd/bdrouter/apps/core/migrations"
)

// runMigrations brings the database to the schema that this binary needs.
func runMigrations(ctx context.Context, env environment) error {
	cfg, err := config.LoadMigrate(env.getenv)
	if err != nil {
		return fmt.Errorf("invalid configuration:\n%w", err)
	}
	log := logging.New(env.stdout, cfg.LogLevel)

	all, err := migrate.Load(migrations.FS)
	if err != nil {
		return err
	}
	conn, err := database.Connect(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()

	applied, err := migrate.Run(ctx, conn, all, log)
	if err != nil {
		return err
	}
	log.InfoContext(ctx, "database is up to date", "applied", applied, "total", len(all))
	return nil
}
