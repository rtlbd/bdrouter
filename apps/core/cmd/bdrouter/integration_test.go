//go:build integration

package main

import (
	"fmt"
	"strings"
	"testing"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/database/dbtest"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/migrate"
	"github.com/rtlbd/bdrouter/apps/core/migrations"
)

func TestServeReportsEachDependency(t *testing.T) {
	env := serveEnv(t, dbtest.New(t).Reveal())
	stop := startServe(t, env)
	defer stop()
	// No gateway adapter exists yet, so the process must not call itself ready.
	if code, checks := readiness(t, env); code != 503 || checks["postgres"] != "ok" || checks["gateway"] != "unavailable" {
		t.Errorf("/readyz: %d %v", code, checks)
	}
}

func TestMigrateCommandIsRepeatable(t *testing.T) {
	all, err := migrate.Load(migrations.FS)
	if err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"MIGRATE_DATABASE_URL": dbtest.New(t).Reveal()}
	for _, applied := range []int{len(all), 0} {
		code, stdout, stderr := command(t.Context(), env, "migrate")
		if code != exitOK || !strings.Contains(stdout, fmt.Sprintf(`"applied":%d,"total":%d`, applied, len(all))) {
			t.Fatalf("exit code %d, stdout %q, stderr %q, want %d applied", code, stdout, stderr, applied)
		}
	}
}
