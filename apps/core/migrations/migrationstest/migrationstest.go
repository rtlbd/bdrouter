//go:build integration

// Package migrationstest gives an integration test a database with the current schema.
package migrationstest

import (
	"context"
	"io"
	"log/slog"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/database"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/database/dbtest"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/migrate"
	"github.com/rtlbd/bdrouter/apps/core/migrations"
)

// New creates a database and applies every migration as bdrouter_owner.
func New(t *testing.T) dbtest.Roles {
	t.Helper()
	roles := dbtest.NewWithRoles(t)
	Migrate(t, roles)
	return roles
}

// Migrate applies the pending migrations as bdrouter_owner and returns their number.
func Migrate(t *testing.T, roles dbtest.Roles) int {
	t.Helper()
	all, err := migrate.Load(migrations.FS)
	if err != nil {
		t.Fatal(err)
	}
	n, err := migrate.Run(t.Context(), Connect(t, roles.Owner), all, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// Connect opens a connection that is closed when the test ends.
func Connect(t *testing.T, url config.Secret) *pgx.Conn {
	t.Helper()
	conn, err := database.Connect(t.Context(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}
