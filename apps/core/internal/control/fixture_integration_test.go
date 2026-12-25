//go:build integration

package control

import (
	"bytes"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/rtlbd/bdrouter/apps/core/internal/approvals"
	"github.com/rtlbd/bdrouter/apps/core/internal/devseed"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/database"
	"github.com/rtlbd/bdrouter/apps/core/internal/staff"
	"github.com/rtlbd/bdrouter/apps/core/internal/staff/stafftest"
	"github.com/rtlbd/bdrouter/apps/core/migrations/migrationstest"
)

// fixture is a seeded database with the service on it and the people who use it.
type fixture struct {
	*testing.T
	*Service
	requests             *approvals.Service
	owner                *pgx.Conn
	app                  *pgxpool.Pool // role bdrouter_app
	editor, second, book staff.Session // two owners, and one of finance
	log                  *output
}

type output struct {
	mu   sync.Mutex
	text bytes.Buffer
}

func (o *output) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.text.Write(p)
}

func setUp(t *testing.T) *fixture {
	t.Helper()
	roles := migrationstest.New(t)
	if _, err := devseed.Run(t.Context(), migrationstest.Connect(t, roles.Owner), config.NewSecret(strings.Repeat("dev-only-pepper-", 4))); err != nil {
		t.Fatal(err)
	}
	open := func(db config.Database) *pgxpool.Pool {
		pool, err := database.OpenPool(t.Context(), db)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(pool.Close)
		return pool
	}
	pool := open(roles.Staff)
	f := &fixture{T: t, owner: migrationstest.Connect(t, roles.Owner), app: open(roles.App), log: &output{}}
	alerts := NewAlerts(slog.New(slog.NewTextHandler(f.log, nil)), prometheus.NewRegistry())
	f.requests = approvals.New(pool, Kinds(alerts))
	f.Service = New(pool, f.requests, alerts)
	f.exec("UPDATE staff_users SET status = 'disabled'") // the one of the seed
	f.editor, f.second, f.book = stafftest.New(t, f.owner, staff.Owner), stafftest.New(t, f.owner, staff.Owner), stafftest.New(t, f.owner, staff.Finance)
	return f
}

func (f *fixture) exec(sql string, args ...any) {
	f.Helper()
	if _, err := f.owner.Exec(f.Context(), sql, args...); err != nil {
		f.Fatalf("%s: %v", sql, err)
	}
}

func (f *fixture) one(sql string, args ...any) string {
	f.Helper()
	var got string
	if err := f.owner.QueryRow(f.Context(), "SELECT coalesce(("+sql+")::text, 'null')", args...).Scan(&got); err != nil {
		f.Fatalf("%s: %v", sql, err)
	}
	return got
}

// alerted returns the names of the alerts since the last call.
func (f *fixture) alerted() string {
	f.log.mu.Lock()
	defer f.log.mu.Unlock()
	var events []string
	for line := range strings.Lines(f.log.text.String()) {
		_, rest, _ := strings.Cut(line, " event=")
		event, _, _ := strings.Cut(rest, " ")
		events = append(events, event)
	}
	f.log.text.Reset()
	return strings.Join(events, " ")
}
