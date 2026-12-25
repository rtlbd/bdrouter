//go:build integration

// Package dbtest gives an integration test its own empty PostgreSQL database.
package dbtest

import (
	"context"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
)

// Roles is bound to one database and connects to it with the privileges of each role.
type Roles struct {
	Owner    config.Database // bdrouter_owner
	App      config.Database // bdrouter_app
	Worker   config.Database // bdrouter_worker
	Staff    config.Database // bdrouter_staff
	ReadOnly config.Database // bdrouter_ro
}

// createRoles creates the roles that the migrations refer to, as the bootstrap step of a
// real server does. Roles belong to the server and tests run in parallel, hence the lock.
// Existing roles are left alone.
const createRoles = `
SELECT pg_advisory_xact_lock(hashtext('bdrouter test roles'));
DO $$
DECLARE name text;
BEGIN
	FOREACH name IN ARRAY ARRAY['bdrouter_owner', 'bdrouter_app', 'bdrouter_worker', 'bdrouter_staff', 'bdrouter_ro'] LOOP
		IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = name) THEN
			EXECUTE format('CREATE ROLE %I', name);
		END IF;
	END LOOP;
	IF NOT pg_has_role('bdrouter_worker', 'bdrouter_app', 'USAGE') THEN
		GRANT bdrouter_app TO bdrouter_worker WITH INHERIT TRUE, SET FALSE;
	END IF;
END $$;`

// New creates a database on the server named by TEST_DATABASE_URL, whose role must
// be a superuser, and drops it when the test ends. The URL connects as that role.
func New(t *testing.T) config.Database {
	t.Helper()
	u := create(t, "")
	return config.Database{Secret: config.NewSecret(u.String()), Role: u.User.Username()}
}

// NewWithRoles is New for a database that belongs to bdrouter_owner.
func NewWithRoles(t *testing.T) Roles {
	t.Helper()
	database := create(t, " OWNER bdrouter_owner")
	as := func(role string) config.Database {
		u := *database
		q := u.Query()
		// The session starts as if it had executed SET ROLE, so no role needs a password.
		q.Set("role", role)
		u.RawQuery = q.Encode()
		return config.Database{Secret: config.NewSecret(u.String()), Role: role}
	}
	return Roles{Owner: as(config.RoleOwner), App: as(config.RoleApp), Worker: as(config.RoleWorker), Staff: as(config.RoleStaff), ReadOnly: as("bdrouter_ro")}
}

func create(t *testing.T, options string) *url.URL {
	t.Helper()
	server := os.Getenv("TEST_DATABASE_URL")
	if server == "" {
		t.Fatal("TEST_DATABASE_URL is required by the integration tests")
	}
	u, err := url.Parse(server)
	if err != nil {
		t.Fatal("TEST_DATABASE_URL is not a URL")
	}
	run(t, server, createRoles)
	name := "test_" + strings.ReplaceAll(ids.New().String(), "-", "")
	run(t, server, "CREATE DATABASE "+pgx.Identifier{name}.Sanitize()+options)
	t.Cleanup(func() { run(t, server, "DROP DATABASE "+pgx.Identifier{name}.Sanitize()+" WITH (FORCE)") })
	u.Path = "/" + name
	return u
}

func run(t *testing.T, server, statement string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, server)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	if _, err := conn.Exec(ctx, statement); err != nil {
		t.Fatal(err)
	}
}
