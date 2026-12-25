//go:build integration

package settings

import (
	"sync"
	"testing"
	"time"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/database"
	"github.com/rtlbd/bdrouter/apps/core/migrations/migrationstest"
)

func TestDraining(t *testing.T) {
	roles := migrationstest.New(t)
	owner := migrationstest.Connect(t, roles.Owner)
	pool, err := database.OpenPool(t.Context(), roles.App)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	exec := func(sql string) {
		t.Helper()
		if _, err := owner.Exec(t.Context(), sql); err != nil {
			t.Fatal(err)
		}
	}
	s := New(pool)
	expect := func(want bool, when string) {
		t.Helper()
		if got := s.Draining(t.Context()); got != want {
			t.Errorf("%s: %t", when, got)
		}
	}
	older := func() { s.drainAskedAt = time.Now().Add(-drainMaxAge) }

	// Unknown at first: billing.Reserve decides.
	exec("REVOKE SELECT ON system_settings FROM bdrouter_app")
	expect(false, "never read")
	exec("GRANT SELECT ON system_settings TO bdrouter_app")
	exec("UPDATE system_settings SET value = 'true' WHERE key = 'inference_drain'")
	expect(false, "asked a moment ago")
	older()
	expect(true, "on")

	exec("UPDATE system_settings SET value = 'false' WHERE key = 'inference_drain'")
	exec("REVOKE SELECT ON system_settings FROM bdrouter_app")
	expect(true, "remembered")
	older()
	expect(true, "the last answer stays when it cannot be read")
	exec("GRANT SELECT ON system_settings TO bdrouter_app")
	older()
	expect(false, "off again")

	older()
	var all sync.WaitGroup
	for range 20 {
		all.Go(func() { s.Draining(t.Context()) })
	}
	all.Wait()
}

func TestSpendAlarm(t *testing.T) {
	roles := migrationstest.New(t)
	owner, worker := migrationstest.Connect(t, roles.Owner), migrationstest.Connect(t, roles.Worker)
	if got, err := SpendAlarm(t.Context(), worker); err != nil || got != 20_000_000 {
		t.Errorf("got %d, %v", got, err)
	}
	if _, err := owner.Exec(t.Context(), "DELETE FROM system_settings WHERE key = 'provider_spend_alarm_usd_micros'"); err != nil {
		t.Fatal(err)
	}
	if got, err := SpendAlarm(t.Context(), worker); err == nil {
		t.Errorf("got %d although the setting is missing", got)
	}
}
