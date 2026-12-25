//go:build integration

package admin

import (
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/rtlbd/bdrouter/apps/core/internal/audit"
	"github.com/rtlbd/bdrouter/apps/core/internal/catalog"
	"github.com/rtlbd/bdrouter/apps/core/internal/catalog/catalogtest"
	"github.com/rtlbd/bdrouter/apps/core/internal/staff"
	"github.com/rtlbd/bdrouter/apps/core/migrations/migrationstest"
)

// limitRequest is a change that waits for the approval of another person.
func (s *system) limitRequest(by *browser) (path string) {
	s.Helper()
	var a struct{ ID string }
	by.do("PUT", "/orgs/"+s.orgID.String()+"/limits", map[string]any{"rpm_limit": 600, "tpm_limit": nil, "max_concurrent_requests": 40, "reason": "growth"}).into(s.T, &a)
	return "/approvals/" + a.ID + "/approve"
}

// Every role may take an advisory lock, so no request of staff may wait for one. The probes wait for a
// row that no other role can lock.
func TestNoOtherRoleHoldsUpTheProbes(t *testing.T) {
	s, roles := setupRoles(t)
	m := catalogtest.Servable(t, s.owner, "acme/one", catalog.Capabilities{})
	b := s.person(staff.Catalog)
	readOnly := migrationstest.Connect(t, roles.ReadOnly)
	// The name of the lock that a request of a probe once took.
	if _, err := readOnly.Exec(t.Context(), "SELECT pg_advisory_lock(hashtext('bdrouter route probes'))"); err != nil {
		t.Fatal(err)
	}
	b.want(b.do("POST", "/routes/"+m.RouteID.String()+"/probe", nil), 202, "")

	for name, conn := range map[string]*pgx.Conn{
		"read-only": readOnly, "app": migrationstest.Connect(t, roles.App), "worker": migrationstest.Connect(t, roles.Worker),
	} {
		for _, sql := range []string{
			"SELECT FROM system_settings WHERE key = 'provider_spend_alarm_usd_micros' FOR KEY SHARE", "SELECT FROM system_settings FOR UPDATE",
			"UPDATE system_settings SET updated_at = now()", "DO $$ BEGIN LOCK TABLE system_settings IN SHARE MODE; END $$",
		} {
			var refusal *pgconn.PgError
			if _, err := conn.Exec(t.Context(), sql); !errors.As(err, &refusal) || refusal.Code != "42501" {
				t.Errorf("%s: %s: got %v", name, sql, err)
			}
		}
	}
}

// The role of the edge can lock a provider model through withdraw_output_cap. A change of staff gives up
// after a while, so that it neither keeps a connection nor stands in the way of everybody who approves.
func TestStaffDoNotWaitForeverForTheEdge(t *testing.T) {
	s, roles := setupRoles(t)
	m := catalogtest.Servable(t, s.owner, "acme/one", catalog.Capabilities{})
	editor, owner := s.person(staff.Catalog), s.person(staff.Owner)
	approve := s.limitRequest(s.person(staff.Support))
	// Without a verified cap the function writes no audit row, so the log is not what is locked.
	s.exec("UPDATE provider_models SET cap_verified = false")
	tx, err := migrationstest.Connect(t, roles.App).Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), "SELECT withdraw_output_cap($1, 'output_above_cap')", m.ProviderModelID); err != nil {
		t.Fatal(err)
	}

	started := time.Now()
	stopped, approved := make(chan answered, 1), make(chan answered, 1)
	go func() {
		stopped <- editor.do("PATCH", "/providers/"+m.ProviderID.String(), map[string]string{"status": "disabled"})
	}()
	for s.one("SELECT count(*) FROM pg_locks WHERE NOT granted AND $1::integer = ANY (pg_blocking_pids(pid))", tx.Conn().PgConn().PID()) == "0" {
		if time.Since(started) > audit.LockTimeout {
			t.Fatal("the change does not wait")
		}
		time.Sleep(5 * time.Millisecond)
	}
	go func() { approved <- owner.do("POST", approve, nil) }()
	for name, c := range map[string]struct {
		got    chan answered
		status int
		code   string
		retry  string
	}{"stop the provider": {stopped, 503, "service_unavailable", "1"}, "approve something else": {approved, 200, "", ""}} {
		select {
		case got := <-c.got:
			s.Logf("%s: %d after %s", name, got.status, time.Since(started))
			if got.status != c.status || got.code != c.code || got.retry != c.retry {
				t.Errorf("%s: got %d %q, Retry-After %q, %s", name, got.status, got.code, got.retry, got.body)
			}
		case <-time.After(4 * audit.LockTimeout):
			t.Errorf("%s: still waits", name)
		}
	}
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	editor.want(editor.do("PATCH", "/providers/"+m.ProviderID.String(), map[string]string{"status": "disabled"}), 200, "")
}
