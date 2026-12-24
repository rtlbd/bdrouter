//go:build e2e

package e2e

import (
	"strings"
	"sync"
	"testing"
	"time"
)

// waitFor repeats a look until it is satisfied.
func waitFor(t *testing.T, what string, limit time.Duration, look func() bool) {
	t.Helper()
	for deadline := time.Now().Add(limit); !look(); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("after %s: still waiting for %s", limit, what)
		}
	}
}

// stateOf is how a request stands: status, outcome, hold, who closed it, where its usage comes
// from, and the codes of its reconciliation items.
const stateOf = `SELECT concat_ws(' ', r.status, r.outcome, h.status, h.closed_by, u.usage_source,
		(SELECT string_agg(code, ' ' ORDER BY code) FROM reconciliation_items WHERE subject_id = r.id::text))
	FROM inference_requests r
	JOIN wallet_reservations h ON h.request_id = r.id
	LEFT JOIN usage_records u ON u.request_id = r.id
	WHERE r.id = $1`

// The ends that the tests have seen. An end is final, so the last test compares them again.
var (
	ends   = map[string]string{}
	ending sync.Mutex
)

// ended waits until the request has reached one of the given ends, and returns its charge.
func ended(t *testing.T, id string, wants ...string) int64 {
	t.Helper()
	// The gateway writes its records up to about 5 s late, and the worker's pauses between two
	// looks grow. A test that needs a hold to expire has moved the expiry.
	deadline := time.Now().Add(45 * time.Second)
	for {
		state := one[string](t, env.db, stateOf, id)
		for _, want := range wants {
			if state == want {
				ending.Lock()
				defer ending.Unlock()
				ends[id] = state
				return one[int64](t, env.db, "SELECT coalesce((SELECT charge_micros FROM usage_records WHERE request_id = $1), 0)", id)
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("request %s\ngot  %s\nwant %s", id, state, strings.Join(wants, "\n  or "))
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// heldFor returns the hold of a request.
func heldFor(t *testing.T, id string) int64 {
	t.Helper()
	return one[int64](t, env.db, "SELECT original_amount_micros FROM wallet_reservations WHERE request_id = $1", id)
}

// act changes the database as its owner. The tests only let time pass this way.
func act(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := env.owner.Exec(t.Context(), sql, args...); err != nil {
		t.Fatalf("%v\n%s", err, sql)
	}
}

// reconciled makes Core's own reconciliation look at the whole database, levels R1 and R2, and
// requires that it finds nothing. It does so with the running worker: when the last full run
// seems old, the next run is a full one.
func reconciled(t *testing.T) {
	t.Helper()
	mark := one[time.Time](t, env.owner, `
		WITH aged AS (UPDATE reconciliation_runs SET window_end = window_end - interval '2 days'
		               WHERE window_start = to_timestamp(0) AND window_end > now() - interval '1 day')
		SELECT now()`)
	for _, level := range []string{"ledger_integrity", "request_settlement"} {
		var found string
		waitFor(t, "a full run of "+level, 30*time.Second, func() bool {
			found = one[string](t, env.db, `
				SELECT coalesce((SELECT concat(summary -> 'found', summary -> 'truncated') FROM reconciliation_runs
				                  WHERE kind = $1 AND status = 'succeeded' AND window_start = to_timestamp(0) AND started_at > $2
				                  ORDER BY started_at LIMIT 1), '')`, level, mark)
			return found != ""
		})
		equal(t, level+" found", found, "{}")
	}
	equal(t, "open critical items", one[string](t, env.db,
		"SELECT coalesce(string_agg(code || ' ' || subject_id, ', '), '') FROM reconciliation_items WHERE severity = 'critical'"), "")
	// I5, without the minute that R2 grants the sweeper: one round, and the time a look at the
	// evidence takes.
	equal(t, "holds past their expiry", one[int64](t, env.db, `SELECT count(*) FROM wallet_reservations
		WHERE status = 'held' AND greatest(expires_at, lease_until) < now() - $1::interval`, jobInterval+5*time.Second), 0)
}

// nothingOpen checks at the end of a test that every request has ended in exactly one way and
// that no end has changed since it was seen.
func nothingOpen(t *testing.T) {
	t.Helper()
	waitFor(t, "the outbox", 20*time.Second, func() bool {
		return one[int64](t, env.db, "SELECT count(*) FROM outbox_events WHERE processed_at IS NULL") == 0
	})
	equal(t, "requests without exactly one end", one[string](t, env.db, `
		SELECT coalesce(string_agg(concat_ws(' ', r.id, r.status, r.outcome, h.status, u.charge_micros), E'\n'), '')
		  FROM inference_requests r
		  LEFT JOIN wallet_reservations h ON h.request_id = r.id
		  LEFT JOIN usage_records u ON u.request_id = r.id
		 CROSS JOIN LATERAL (SELECT count(*) AS n FROM ledger_transactions t
		                      WHERE t.type = 'usage_capture' AND t.reference_id = r.id) captures
		 WHERE NOT coalesce(
		       r.status = 'settled' AND h.status = 'captured' AND u.request_id IS NOT NULL AND captures.n = (u.charge_micros > 0)::int
		    OR r.status = 'released' AND h.status IN ('released', 'expired') AND coalesce(u.charge_micros, 0) = 0 AND captures.n = 0, false)`), "")
	invariants(t)
	for id, want := range ends {
		equal(t, "the end of "+id, one[string](t, env.db, stateOf, id), want)
	}
}
