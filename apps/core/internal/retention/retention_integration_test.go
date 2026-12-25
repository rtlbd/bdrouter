//go:build integration

package retention_test

import (
	"testing"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/database"
	"github.com/rtlbd/bdrouter/apps/core/internal/retention"
	"github.com/rtlbd/bdrouter/apps/core/migrations/migrationstest"
)

func TestDeleteSecurityEvents(t *testing.T) {
	roles := migrationstest.New(t)
	pool, err := database.OpenPool(t.Context(), roles.Worker)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	owner := migrationstest.Connect(t, roles.Owner)
	if _, err := owner.Exec(t.Context(), `
		INSERT INTO security_events (id, kind, actor_type, created_at)
		SELECT gen_random_uuid(), 'login_failed', 'user', now() - interval '90 days' + make_interval(hours => h)
		  FROM generate_series(-10001, 5) AS h WHERE h <> 0`); err != nil {
		t.Fatal(err)
	}
	for _, want := range []int64{10_000, 1, 0} {
		if n, err := retention.DeleteSecurityEvents(t.Context(), pool, 1000); err != nil || n != want {
			t.Errorf("deleted %d, %v, want %d", n, err, want)
		}
	}
	var left int
	if err := owner.QueryRow(t.Context(), "SELECT count(*) FROM security_events").Scan(&left); err != nil || left != 5 {
		t.Errorf("%d events are left, %v, want the 5 younger ones", left, err)
	}
	pool.Close()
	if _, err := retention.DeleteSecurityEvents(t.Context(), pool, 1000); err == nil {
		t.Error("no error from a pool that is closed")
	}
}
