//go:build integration

package settlement

import (
	"testing"

	"github.com/google/uuid"

	"github.com/rtlbd/bdrouter/apps/core/internal/aigateway"
	"github.com/rtlbd/bdrouter/apps/core/internal/billing"
)

// Requests that nobody can close must not keep the jobs from the others. The database refuses
// their statements for good, which says nothing about the next request.
func TestRequestsThatCannotBeClosedBlockNoOthers(t *testing.T) {
	for name, job := range map[string]string{"worker": "worker", "sweeper": "sweeper"} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.exec(`
				CREATE TABLE poison (id uuid);
				GRANT SELECT ON poison TO bdrouter_app;
				CREATE FUNCTION refuse() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
					IF NEW.status <> 'held' AND EXISTS (SELECT FROM public.poison WHERE id = NEW.request_id) THEN
						RAISE EXCEPTION 'refused' USING ERRCODE = 'check_violation';
					END IF;
					RETURN NEW;
				END $$;
				CREATE TRIGGER refuse BEFORE UPDATE ON wallet_reservations FOR EACH ROW EXECUTE FUNCTION refuse()`)
			var good []uuid.UUID
			for i := range 2*maxFailures + 4 {
				r := f.dispatched()
				f.gateway.record(r.attempt, reported)
				if i < 2*maxFailures {
					f.exec("INSERT INTO poison VALUES ($1)", r.id)
				} else {
					good = append(good, r.id)
				}
				f.leaseOver(r.id)
			}
			run := f.service.settle
			if job == "sweeper" {
				f.exec("UPDATE wallet_reservations SET expires_at = now() - interval '1 second'")
				run = f.service.sweep
			}
			for range 3 {
				f.exec("UPDATE inference_requests SET settle_after = now() WHERE settle_after IS NOT NULL")
				run(t.Context())
			}
			for _, id := range good {
				f.expect("settled success captured worker 937500 gateway_reported/937500", stateOf, id)
			}
			if f.alerts("settlement_failed") == 0 {
				t.Error("no alert about the requests that stay")
			}
			f.invariants()
		})
	}
}

// The gateway answers, but some of its records cannot be read. That is no reason to leave the
// other requests alone, and the search for such a record ends like any other.
func TestUnreadableRecordsBlockNoOthers(t *testing.T) {
	f := newFixture(t)
	var odd []call
	for range 2 * maxFailures {
		r := f.dispatched()
		f.gateway.refuse(r.attempt, &aigateway.Error{FaultDomain: aigateway.FaultGateway, Retryable: true, UpstreamStatus: 200})
		f.holdOver(r.id)
		odd = append(odd, r)
	}
	f.service.sweep(t.Context()) // every hold ends
	f.expect("0", "SELECT count(*)::text FROM wallet_reservations WHERE status = 'held'")
	f.exec("UPDATE inference_requests SET settle_after = now() - interval '1 minute'")

	late := f.dispatched()
	f.holdOver(late.id)
	if err := billing.New(f.worker).Expire(t.Context(), late.id, lateEvidence); err != nil {
		t.Fatal(err)
	}
	f.gateway.record(late.attempt, reported)
	f.service.settle(t.Context())
	f.expect("settled success captured worker 937500 gateway_reported/937500", stateOf, late.id)

	const looking = "SELECT count(*)::text FROM inference_requests WHERE settle_after IS NOT NULL"
	f.expect("6", looking)
	for _, r := range odd {
		f.pauseOver(r.id)
		f.graceOver(r.id)
	}
	f.service.settle(t.Context())
	f.expect("0", looking)

	// A gateway that does not answer at all does not end the search.
	away := f.dispatched()
	f.holdOver(away.id)
	f.gateway.unplug(true)
	f.service.sweep(t.Context())
	f.graceOver(away.id)
	f.service.settle(t.Context())
	f.expect("1", looking)
	f.invariants()
}
