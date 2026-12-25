//go:build integration

package migrate

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/database"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/database/dbtest"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

func connect(t *testing.T, url config.Database) *pgx.Conn {
	t.Helper()
	conn, err := database.Connect(t.Context(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

func load(t *testing.T, contents map[string]string) []Migration {
	t.Helper()
	m, err := Load(files(contents))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func count(t *testing.T, conn *pgx.Conn, query string) (n int) {
	t.Helper()
	if err := conn.QueryRow(t.Context(), query).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestRunAppliesOnceAndContinues(t *testing.T) {
	conn := connect(t, dbtest.New(t))
	first := map[string]string{"0001_items.sql": "CREATE TABLE items (id int); INSERT INTO items VALUES (1);"}
	for run, want := range []int{1, 0} {
		if n, err := Run(t.Context(), conn, load(t, first), quiet); err != nil || n != want {
			t.Fatalf("run %d applied %d (%v), want %d", run+1, n, err, want)
		}
	}
	first["0002_more.sql"] = "INSERT INTO items VALUES (2);"
	if n, err := Run(t.Context(), conn, load(t, first), quiet); err != nil || n != 1 {
		t.Fatalf("applied %d (%v), want 1", n, err)
	}
	if n := count(t, conn, "SELECT count(*) FROM items"); n != 2 {
		t.Errorf("%d rows, want 2", n)
	}
}

func TestRunRefusesChangedAndUnknownHistory(t *testing.T) {
	conn := connect(t, dbtest.New(t))
	two := map[string]string{"0001_a.sql": "CREATE TABLE a (id int)", "0002_b.sql": "CREATE TABLE b (id int)"}
	if _, err := Run(t.Context(), conn, load(t, two), quiet); err != nil {
		t.Fatal(err)
	}
	edited := map[string]string{"0001_a.sql": "CREATE TABLE a (id bigint)", "0002_b.sql": two["0002_b.sql"]}
	if _, err := Run(t.Context(), conn, load(t, edited), quiet); err == nil || !strings.Contains(err.Error(), "0001_a changed") {
		t.Errorf("edited file: %v", err)
	}
	older := map[string]string{"0001_a.sql": two["0001_a.sql"]}
	if _, err := Run(t.Context(), conn, load(t, older), quiet); err == nil || !strings.Contains(err.Error(), "does not know") {
		t.Errorf("older binary: %v", err)
	}
}

func TestFailedMigrationLeavesNothingBehind(t *testing.T) {
	conn := connect(t, dbtest.New(t))
	broken := map[string]string{
		"0001_good.sql": "CREATE TABLE good (id int)",
		"0002_bad.sql":  "CREATE TABLE half (id int); SELECT no_such_column;",
	}
	n, err := Run(t.Context(), conn, load(t, broken), quiet)
	if n != 1 || err == nil || !strings.Contains(err.Error(), "0002_bad") {
		t.Fatalf("applied %d, error %v", n, err)
	}
	if n := count(t, conn, "SELECT count(*) FROM pg_tables WHERE tablename IN ('good', 'half')"); n != 1 {
		t.Errorf("%d tables, want only the one of the good migration", n)
	}
	broken["0002_bad.sql"] = "CREATE TABLE half (id int)"
	if n, err := Run(t.Context(), conn, load(t, broken), quiet); err != nil || n != 1 {
		t.Errorf("after the fix: applied %d (%v), want 1", n, err)
	}
}

func TestMigrationCannotEndItsTransaction(t *testing.T) {
	conn := connect(t, dbtest.New(t))
	escaping := load(t, map[string]string{"0001_escape.sql": "CREATE TABLE a (id int); COMMIT;"})
	if n, err := Run(t.Context(), conn, escaping, quiet); err == nil || n != 0 {
		t.Errorf("applied %d (%v), want an error", n, err)
	}
	if n := count(t, conn, "SELECT count(*) FROM migration.history"); n != 0 {
		t.Errorf("%d history rows, want 0", n)
	}
}

func TestConcurrentRunsDoNotOverlap(t *testing.T) {
	url := dbtest.New(t)
	slow := load(t, map[string]string{"0001_slow.sql": "CREATE TABLE slow (id int); SELECT pg_sleep(0.3);"})
	const runs = 4
	applied := make([]int, runs)
	errs := make([]error, runs)
	var wg sync.WaitGroup
	for i := range runs {
		conn := connect(t, url)
		wg.Go(func() { applied[i], errs[i] = Run(t.Context(), conn, slow, quiet) })
	}
	wg.Wait()
	total := 0
	for i := range runs {
		if errs[i] != nil {
			t.Errorf("run %d: %v", i, errs[i])
		}
		total += applied[i]
	}
	if total != 1 {
		t.Errorf("the migration was applied %d times", total)
	}
}

// The role that owns the schema may give every new table to the application role by
// default. The history must stay out of its reach all the same.
func TestApplicationRoleCannotTouchTheHistory(t *testing.T) {
	url := dbtest.New(t)
	owner := connect(t, url)
	role := "app_" + strings.TrimPrefix(owner.Config().Database, "test_")
	for _, statement := range []string{
		"CREATE ROLE " + role,
		"ALTER DEFAULT PRIVILEGES GRANT ALL ON TABLES TO " + role,
	} {
		if _, err := owner.Exec(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		_, _ = owner.Exec(context.Background(), "RESET ROLE; DROP OWNED BY "+role+"; DROP ROLE "+role)
	})
	if _, err := Run(t.Context(), owner, load(t, map[string]string{"0001_a.sql": "CREATE TABLE a (id int)"}), quiet); err != nil {
		t.Fatal(err)
	}
	if _, err := owner.Exec(t.Context(), "SET ROLE "+role); err != nil {
		t.Fatal(err)
	}
	if _, err := owner.Exec(t.Context(), "SELECT * FROM a"); err != nil {
		t.Errorf("the default privileges did not apply: %v", err)
	}
	if _, err := owner.Exec(t.Context(), "DELETE FROM migration.history"); err == nil {
		t.Error("the application role changed the migration history")
	}
}
