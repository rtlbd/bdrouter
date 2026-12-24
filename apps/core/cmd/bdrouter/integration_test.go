//go:build integration

package main

import (
	"fmt"
	"strings"
	"testing"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/database/dbtest"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/migrate"
	"github.com/rtlbd/bdrouter/apps/core/migrations"
	"github.com/rtlbd/bdrouter/apps/core/migrations/migrationstest"
)

func TestServeReportsEachDependency(t *testing.T) {
	env := serveEnv(t, dbtest.New(t).Reveal())
	stop := startServe(t, env)
	defer stop()
	// Nothing listens at the address of the gateway.
	if code, checks := readiness(t, env); code != 503 || checks["postgres"] != "ok" || checks["gateway"] != "unavailable" {
		t.Errorf("/readyz: %d %v", code, checks)
	}
}

// The gateway being away is no reason to call the worker unfit: it still expires holds.
func TestWorkerIsReadyWithoutTheGateway(t *testing.T) {
	env := workerEnv(serveEnv(t, migrationstest.New(t).App.Reveal()))
	stop := start(t, env, "worker")
	if code, checks := readiness(t, env); code != 200 || checks["postgres"] != "ok" || len(checks) != 1 {
		t.Errorf("/readyz: %d %v", code, checks)
	}
	if code, text := stop(); code != exitOK {
		t.Errorf("exit code %d: %s", code, text)
	}
}

// Neither API needs the gateway or Valkey to be fit for work.
func TestTheAPIsAreReadyWithTheDatabaseAlone(t *testing.T) {
	database := migrationstest.New(t).App.Reveal()
	for _, name := range []string{"api", "admin"} {
		env := envOf(name, serveEnv(t, database))
		stop := start(t, env, name)
		if code, checks := readiness(t, env); code != 200 || checks["postgres"] != "ok" || len(checks) != 1 {
			t.Errorf("%s /readyz: %d %v", name, code, checks)
		}
		if code, text := stop(); code != exitOK {
			t.Errorf("%s: exit code %d: %s", name, code, text)
		}
	}
}

func TestMigrateCommandIsRepeatable(t *testing.T) {
	all, err := migrate.Load(migrations.FS)
	if err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"BDROUTER_ENVIRONMENT": "development", "MIGRATE_DATABASE_URL": dbtest.New(t).Reveal()}
	for _, applied := range []int{len(all), 0} {
		code, stdout, stderr := command(t.Context(), env, "migrate")
		if code != exitOK || !strings.Contains(stdout, fmt.Sprintf(`"applied":%d,"total":%d`, applied, len(all))) {
			t.Fatalf("exit code %d, stdout %q, stderr %q, want %d applied", code, stdout, stderr, applied)
		}
	}
}
