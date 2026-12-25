//go:build integration

package billing

import (
	"errors"
	"testing"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
)

func TestReserveInDrainMode(t *testing.T) {
	f := newFixture(t)
	running := f.dispatched()
	state := func() (s string) {
		t.Helper()
		if err := f.owner.QueryRow(t.Context(), `SELECT concat_ws(' ', (SELECT count(*) FROM inference_requests), (SELECT count(*) FROM wallet_reservations),
		(SELECT reserved_micros FROM wallets))`).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	before := state()
	for _, change := range []string{
		"UPDATE system_settings SET value = 'true' WHERE key = 'inference_drain'",
		"DELETE FROM system_settings WHERE key = 'inference_drain'", // not a setting is no permission
	} {
		f.exec(change)
		r := f.request
		r.ID, r.AttemptID = ids.New(), ids.New()
		if err := f.billing.Reserve(t.Context(), r); !errors.Is(err, ErrDraining) {
			t.Errorf("%s: %v", change, err)
		}
		if got := state(); got != before {
			t.Errorf("%s: got %s, want %s", change, got, before)
		}
	}
	// What has a hold goes on.
	if _, err := f.billing.Settle(t.Context(), running, f.priced(1000, 500), success); err != nil {
		t.Error(err)
	}
	f.exec("INSERT INTO system_settings (key, value) VALUES ('inference_drain', 'false')")
	f.dispatched()
}
