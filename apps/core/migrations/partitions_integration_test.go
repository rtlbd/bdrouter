//go:build integration

package migrations_test

import (
	"encoding/binary"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/rtlbd/bdrouter/apps/core/migrations/migrationstest"
)

// uuid7 returns a version 7 id of the given time whose other bits are all zero or all one.
func uuid7(at time.Time, fill byte) uuid.UUID {
	var id uuid.UUID
	binary.BigEndian.PutUint64(id[:8], uint64(at.UnixMilli())<<16)
	for i := 6; i < len(id); i++ {
		id[i] = fill
	}
	id[6] = id[6]&0x0f | 0x70
	id[8] = id[8]&0x3f | 0x80
	return id
}

func TestRowsLandInThePartitionOfTheirRequestMonth(t *testing.T) {
	roles, owner := seededRoles(t)
	worker := migrationstest.Connect(t, roles.Worker) // it may read what it inserts
	january := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		id    uuid.UUID
		month string
	}{
		{uuid7(time.Date(2026, 11, 30, 23, 59, 59, 999e6, time.UTC), 0xff), "default"},
		{uuid7(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), 0), "2026_12"},
		{uuid7(january.Add(-time.Millisecond), 0xff), "2026_12"},
		{uuid7(january, 0), "2027_01"},
		{uuid.MustParse("01a2ce8b-d400-7000-8000-000000000000"), "2027_01"}, // the example of DATABASE_SCHEMA.md 5.1
		{uuid7(time.Date(2027, 2, 28, 12, 0, 0, 0, time.UTC), 0), "2027_02"},
		{uuid7(time.Date(2027, 12, 31, 23, 59, 59, 999e6, time.UTC), 0xff), "2027_12"},
		{uuid7(time.Date(2028, 1, 1, 0, 0, 0, 0, time.UTC), 0), "default"},
	} {
		if c.id == uuid7(january, 0) && c.id.String() != "01a2ce8b-d400-7000-8000-000000000000" {
			t.Fatalf("the test helper is wrong: %s", c.id)
		}
		// Some ids above are equal on purpose; each round starts from empty tables.
		tx, err := worker.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		var request, usage string
		if err := tx.QueryRow(t.Context(), `
			INSERT INTO inference_requests (id, org_id, api_key_id, model_id, provider_model_id, gateway_profile_id,
			                                endpoint, stream, status, attempt_id)
			SELECT $1, k.org_id, k.id, r.model_id, r.provider_model_id, r.gateway_profile_id,
			       'chat_completions', false, 'reserved', gen_random_uuid()
			  FROM api_keys k, model_routes r
			RETURNING tableoid::regclass::text`, c.id).Scan(&request); err != nil {
			t.Fatal(err)
		}
		if err := tx.QueryRow(t.Context(), `
			INSERT INTO usage_records (request_id, org_id, api_key_id, model_id, provider_model_id, billing_mode, usage_source,
			                           provider_cost_usd, list_price_usd, charge_micros, hold_micros, currency,
			                           fx_rate_id, provider_price_version_id, model_price_version_id)
			SELECT i.id, i.org_id, i.api_key_id, i.model_id, i.provider_model_id, 'managed', 'none', 0, 0, 0, 0, 'BDT',
			       f.id, p.id, m.id
			  FROM inference_requests i, fx_rates f, provider_price_versions p, model_price_versions m
			RETURNING tableoid::regclass::text`).Scan(&usage); err != nil {
			t.Fatal(err)
		}
		if err := tx.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
		if request != "inference_requests_"+c.month || usage != "usage_records_"+c.month {
			t.Errorf("%s: stored in %s and %s, want month %s", c.id, request, usage, c.month)
		}
	}

	const bounds = `
		SELECT replace(c.relname, i.inhparent::regclass::text, '') || ' ' || pg_get_expr(c.relpartbound, c.oid)
		  FROM pg_inherits i JOIN pg_class c ON c.oid = i.inhrelid
		 WHERE i.inhparent = $1::regclass ORDER BY c.relname`
	requests := query[string](t, owner, bounds, "inference_requests")
	usage := query[string](t, owner, bounds, "usage_records")
	if len(requests) != 14 || len(usage) != 14 {
		t.Fatalf("%d and %d partitions, want 13 months and the default one", len(requests), len(usage))
	}
	for i := range requests {
		if requests[i] != usage[i] {
			t.Errorf("different bounds: %s and %s", requests[i], usage[i])
		}
	}
}
