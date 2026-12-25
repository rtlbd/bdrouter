//go:build integration

package settings

import (
	"testing"
	"time"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/database"
	"github.com/rtlbd/bdrouter/apps/core/migrations/migrationstest"
)

func TestCurrent(t *testing.T) {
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
	expect := func(want Values) {
		t.Helper()
		if got, err := s.Current(t.Context()); err != nil || got != want {
			t.Errorf("got %+v, %v; want %+v", got, err, want)
		}
	}
	age := func(d time.Duration) { s.readAt = time.Now().Add(-d) }

	migrated := Values{ReservationSafetyBps: 500, PlatformOutputCap: 32_768, MaxRequestDuration: 5 * time.Minute, FXMaxAge: 168 * time.Hour}
	expect(migrated)

	exec("UPDATE system_settings SET value = '100' WHERE key = 'platform_output_cap'")
	exec("UPDATE system_settings SET value = '2e1' WHERE key = 'max_request_duration'")
	exec("UPDATE system_settings SET value = '24' WHERE key = 'fx_max_age'")
	age(maxAge - time.Second)
	expect(migrated)
	age(maxAge)
	changed := Values{ReservationSafetyBps: 500, PlatformOutputCap: 100, MaxRequestDuration: 20 * time.Second, FXMaxAge: 24 * time.Hour}
	expect(changed)

	// Without the table, the known values serve until they are too old.
	exec("REVOKE SELECT ON system_settings FROM bdrouter_app")
	expect(changed)
	age(maxAge)
	if got, err := s.Current(t.Context()); err == nil {
		t.Errorf("got %+v from a table that cannot be read", got)
	}
	exec("GRANT SELECT ON system_settings TO bdrouter_app")
	exec("DELETE FROM system_settings WHERE key = 'reservation_safety_bps'")
	if got, err := s.Current(t.Context()); err == nil {
		t.Errorf("got %+v although a setting is missing", got)
	}
}
