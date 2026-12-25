//go:build integration

package control

import (
	"strings"
	"testing"

	"github.com/rtlbd/bdrouter/apps/core/internal/devseed"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
	"github.com/rtlbd/bdrouter/apps/core/migrations/migrationstest"
)

func TestReadDrain(t *testing.T) {
	roles := migrationstest.New(t)
	owner, staff := migrationstest.Connect(t, roles.Owner), migrationstest.Connect(t, roles.Staff)
	if _, err := devseed.Run(t.Context(), migrationstest.Connect(t, roles.Owner), config.NewSecret(strings.Repeat("dev-only-pepper-", 4))); err != nil {
		t.Fatal(err)
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := owner.Exec(t.Context(), sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	expect := func(when string, on bool, open int64, quiet bool) {
		t.Helper()
		d, err := ReadDrain(t.Context(), staff)
		if err != nil || d.On != on || (d.Since != nil) != on || d.OpenRequests != open || d.Quiet != quiet {
			t.Errorf("%s: got %+v, %v", when, d, err)
		}
	}
	since := func(ago string) {
		t.Helper()
		exec("UPDATE system_settings SET value = 'true', updated_at = now() - $1::text::interval WHERE key = 'inference_drain'", ago)
	}
	expect("off", false, 0, false)
	since("0")
	expect("just on", true, 0, false)
	since("14 seconds")
	expect("not for long enough", true, 0, false)
	since("15 seconds")
	expect("quiet", true, 0, true)

	// One request for each state, with a lease that still runs.
	exec(`DO $$ DECLARE r uuid; s text; BEGIN
	  FOREACH s IN ARRAY ARRAY['reserved', 'in_flight', 'settling'] LOOP
	    r := gen_random_uuid();
	    INSERT INTO inference_requests (id, org_id, api_key_id, model_id, provider_model_id, gateway_profile_id, gateway_instance, endpoint, stream, billing_mode, status, attempt_id, output_cap, settle_after)
	    SELECT r, k.org_id, k.id, m.id, t.provider_model_id, t.gateway_profile_id, 'default', 'chat_completions', false, 'managed', s, gen_random_uuid(), 16, now()
	      FROM api_keys k, models m JOIN model_routes t ON t.model_id = m.id;
	    INSERT INTO wallet_reservations (id, wallet_id, request_id, amount_micros, status, expires_at, lease_until, price_snapshot, original_amount_micros)
	    SELECT gen_random_uuid(), id, r, 1, 'held', now() + interval '1 hour', now() + interval '1 minute', '{}', 1 FROM wallets;
	  END LOOP; END $$`)
	expect("two of them run", true, 2, false)
	exec("UPDATE wallet_reservations SET lease_until = NULL WHERE request_id = (SELECT id FROM inference_requests WHERE status = 'reserved')")
	expect("without a lease", true, 1, false)
	exec("UPDATE wallet_reservations SET lease_until = now()")
	expect("their processes are gone", true, 0, true)
	exec("UPDATE system_settings SET value = 'false' WHERE key = 'inference_drain'")
	expect("off again", false, 0, false)

	exec("DELETE FROM system_settings WHERE key = 'inference_drain'")
	if d, err := ReadDrain(t.Context(), staff); err == nil {
		t.Errorf("got %+v although the setting is missing", d)
	}
}
