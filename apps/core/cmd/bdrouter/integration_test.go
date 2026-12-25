//go:build integration

package main

import (
	"fmt"
	"net/url"
	"strings"
	"testing"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/database/dbtest"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/migrate"
	"github.com/rtlbd/bdrouter/apps/core/migrations"
	"github.com/rtlbd/bdrouter/apps/core/migrations/migrationstest"
)

func TestServeReportsEachDependency(t *testing.T) {
	roles := dbtest.NewWithRoles(t)
	env := serveEnv(t, roles.App.Reveal(), roles.Worker.Reveal(), roles.Staff.Reveal())
	stop := startServe(t, env)
	defer stop()
	// Nothing listens at the address of the gateway.
	if code, checks := readiness(t, env); code != 503 || checks["postgres"] != "ok" || checks["postgres_staff"] != "ok" || checks["postgres_worker"] != "ok" || checks["gateway"] != "unavailable" {
		t.Errorf("/readyz: %d %v", code, checks)
	}
}

// The gateway being away is no reason to call the worker unfit: it still expires holds.
func TestWorkerIsReadyWithoutTheGateway(t *testing.T) {
	env := workerEnv(serveEnv(t, "", migrationstest.New(t).Worker.Reveal(), ""))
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
	roles := migrationstest.New(t)
	for _, name := range []string{"api", "admin"} {
		env := envOf(name, serveEnv(t, roles.App.Reveal(), roles.Worker.Reveal(), roles.Staff.Reveal()))
		stop := start(t, env, name)
		if code, checks := readiness(t, env); code != 200 || checks["postgres"] != "ok" || len(checks) != 1 {
			t.Errorf("%s /readyz: %d %v", name, code, checks)
		}
		if code, text := stop(); code != exitOK {
			t.Errorf("%s: exit code %d: %s", name, code, text)
		}
	}
}

// An address can name one role and log in as another. Then no process is ready, and the log says why.
func TestNoProcessWorksWithTheRoleOfAnotherOne(t *testing.T) {
	roles := migrationstest.New(t)
	// disguised names the role and connects as the superuser of the test server.
	disguised := func(db config.Database) string {
		u, err := url.Parse(db.Reveal())
		if err != nil {
			t.Fatal(err)
		}
		password, _ := u.User.Password()
		q := url.Values{"sslmode": {"disable"}, "user": {u.User.Username()}, "password": {password}}
		u.User, u.RawQuery = url.User(db.Role), q.Encode()
		return u.String()
	}
	settings := serveEnv(t, disguised(roles.App), disguised(roles.Worker), disguised(roles.Staff))
	for _, name := range []string{"edge", "api", "admin", "worker", "serve"} {
		env := settings
		if name != "serve" {
			env = envOf(name, settings)
		}
		stop := start(t, env, name)
		code, checks := readiness(t, env)
		if code != 503 || checks["postgres"] != "unavailable" ||
			name == "serve" && (checks["postgres_staff"] != "unavailable" || checks["postgres_worker"] != "unavailable") {
			t.Errorf("%s /readyz: %d %v", name, code, checks)
		}
		role := config.RoleApp
		switch name {
		case "admin":
			role = config.RoleStaff
		case "worker":
			role = config.RoleWorker
		}
		if _, text := stop(); !strings.Contains(text, `but this process works with the role \"`+role+`\" only`) {
			t.Errorf("%s does not say what is wrong: %s", name, text)
		}
	}
	for name, env := range map[string]map[string]string{
		"staff":   {"BDROUTER_ENVIRONMENT": "development", "STAFF_DATABASE_URL": disguised(roles.Staff)},
		"migrate": {"BDROUTER_ENVIRONMENT": "development", "MIGRATE_DATABASE_URL": disguised(roles.Owner)},
	} {
		args := []string{name}
		if name == "staff" {
			args = append(args, "create", "-email", "dev-only-a@example.invalid", "-role", "owner")
		}
		if code, _, text := command(t.Context(), env, args...); code == exitOK || !strings.Contains(text, "but this process works with the role") {
			t.Errorf("%s: exit code %d: %s", name, code, text)
		}
	}
}

func TestMigrateCommandIsRepeatable(t *testing.T) {
	all, err := migrate.Load(migrations.FS)
	if err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"BDROUTER_ENVIRONMENT": "development", "MIGRATE_DATABASE_URL": dbtest.NewWithRoles(t).Owner.Reveal()}
	for _, applied := range []int{len(all), 0} {
		code, stdout, stderr := command(t.Context(), env, "migrate")
		if code != exitOK || !strings.Contains(stdout, fmt.Sprintf(`"applied":%d,"total":%d`, applied, len(all))) {
			t.Fatalf("exit code %d, stdout %q, stderr %q, want %d applied", code, stdout, stderr, applied)
		}
	}
}
