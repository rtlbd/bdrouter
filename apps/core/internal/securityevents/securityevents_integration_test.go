//go:build integration

package securityevents_test

import (
	"log/slog"
	"net/netip"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/database"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
	"github.com/rtlbd/bdrouter/apps/core/internal/securityevents"
	"github.com/rtlbd/bdrouter/apps/core/migrations/migrationstest"
)

func TestRecord(t *testing.T) {
	roles := migrationstest.New(t)
	owner := migrationstest.Connect(t, roles.Owner)
	pool, err := database.OpenPool(t.Context(), roles.App)
	if err != nil {
		t.Fatal(err)
	}
	staffPool, err := database.OpenPool(t.Context(), roles.Staff)
	if err != nil {
		t.Fatal(err)
	}
	defer staffPool.Close()
	var logged strings.Builder
	registry := prometheus.NewRegistry()
	r := securityevents.NewRecorder(pool, slog.New(slog.NewTextHandler(&logged, nil)), registry)
	id := ids.New()
	r.Record(t.Context(), securityevents.Event{Kind: securityevents.LoginFailed, ActorType: securityevents.User, IP: netip.MustParseAddr("2001:db8::1")})
	r.On(staffPool).Record(t.Context(), securityevents.Event{
		Kind: securityevents.PermissionDenied, ActorType: securityevents.Staff, ActorID: &id, Detail: map[string]any{"permission": "staff.manage"},
	})
	rows, _ := owner.Query(t.Context(), "SELECT concat_ws(' ', kind, actor_type, actor_id, host(ip), detail) FROM security_events ORDER BY id")
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	want := "login_failed user 2001:db8::1 {}\npermission_denied staff " + id.String() + ` {"permission": "staff.manage"}`
	if err != nil || strings.Join(got, "\n") != want || logged.Len() > 0 {
		t.Errorf("got %q, %v, logged %s", got, err, logged.String())
	}

	// A burst, as the inference path reports it.
	for range 25 {
		r.KeyFailed(t.Context(), netip.MustParseAddr("192.0.2.1"), "AAA")
	}
	var burst string
	if err := owner.QueryRow(t.Context(), `
		SELECT string_agg(concat_ws(' ', actor_type, actor_id, host(ip), detail), ';')
		  FROM security_events WHERE kind = 'key_auth_failed_burst'`).Scan(&burst); err != nil ||
		burst != `user 192.0.2.1 {"failures": 20, "prefixes": 1, "window_seconds": 60}` {
		t.Errorf("burst %q, %v", burst, err)
	}

	// A failure is an alert, not a panic and not an answer of its own.
	r.Record(t.Context(), securityevents.Event{Kind: "unknown", ActorType: securityevents.User})
	// Neither role stores an event of the other surface.
	r.Record(t.Context(), securityevents.Event{Kind: securityevents.StaffLogin, ActorType: securityevents.Staff, ActorID: &id})
	r.On(staffPool).Record(t.Context(), securityevents.Event{Kind: securityevents.LoginFailed, ActorType: securityevents.User})
	pool.Close()
	r.Record(t.Context(), securityevents.Event{Kind: securityevents.LoginFailed, ActorType: securityevents.User})
	if strings.Count(logged.String(), "event_not_stored") != 4 {
		t.Errorf("logged %s", logged.String())
	}
}
