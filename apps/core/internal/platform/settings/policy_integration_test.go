//go:build integration

package settings

import (
	"testing"
	"time"

	"github.com/rtlbd/bdrouter/apps/core/migrations/migrationstest"
)

func TestReadPolicy(t *testing.T) {
	roles := migrationstest.New(t)
	owner, app := migrationstest.Connect(t, roles.Owner), migrationstest.Connect(t, roles.App)
	got, err := ReadPolicy(t.Context(), app)
	if want := (Policy{EmailVerificationRequired: true, ApprovalLifetime: 7 * 24 * time.Hour}); err != nil || got != want {
		t.Errorf("got %+v, %v; want %+v", got, err, want)
	}
	if _, err := owner.Exec(t.Context(), "UPDATE system_settings SET value = 'false' WHERE key = 'email_verification_required'"); err != nil {
		t.Fatal(err)
	}
	if got, err := ReadPolicy(t.Context(), app); err != nil || got.EmailVerificationRequired {
		t.Errorf("got %+v, %v", got, err)
	}
	if _, err := owner.Exec(t.Context(), "DELETE FROM system_settings WHERE key = 'single_operator_daily_cap_micros'"); err != nil {
		t.Fatal(err)
	}
	if got, err := ReadPolicy(t.Context(), app); err == nil {
		t.Errorf("got %+v although a setting is missing", got)
	}
}
