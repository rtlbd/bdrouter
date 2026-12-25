//go:build integration

package settlement

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/rtlbd/bdrouter/apps/core/internal/aigateway"
	"github.com/rtlbd/bdrouter/apps/core/internal/billing"
)

// count returns the value of a counter or gauge.
func (f *fixture) count(registry *prometheus.Registry, name, label string) float64 {
	f.t.Helper()
	families, err := registry.Gather()
	if err != nil {
		f.t.Fatal(err)
	}
	for _, family := range families {
		if family.GetName() != name {
			continue
		}
		for _, m := range family.GetMetric() {
			values := ""
			for _, l := range m.GetLabel() {
				values += " " + l.GetValue()
			}
			if values == " "+label {
				return m.GetCounter().GetValue() + m.GetGauge().GetValue()
			}
		}
	}
	return 0
}

func (f *fixture) alerts(event string) float64 {
	f.t.Helper()
	return f.count(f.registry, "bdrouter_settlement_alerts_total", event)
}

// TestDecisions goes through the table of deferred settlement: what is known about a request,
// and how one round of a job ends it.
func TestDecisions(t *testing.T) {
	f := newFixture(t)
	const stays = "settling - held - 0 -"
	worker, sweeper := f.service.settle, f.service.sweep
	estimateOnly := func(d billing.Deferral) *billing.Deferral { return &d }
	noOutput := answerLost
	noOutput.OutputEstimate = 100

	for name, c := range map[string]struct {
		deferral *billing.Deferral // nil after a crash
		evidence aigateway.Evidence
		over     []func(uuid.UUID)
		job      func(context.Context)
		want     string
		items    string
		alert    string
	}{
		"success, provider usage": {estimateOnly(usageUnknown), reported, nil, worker, "settled success captured worker 937500 gateway_reported/937500", "-", ""},
		"success, gateway count":  {estimateOnly(usageUnknown), estimated, nil, worker, "settled success captured worker 812500 gateway_estimated/812500", "-", ""},
		"success, no tokens":      {estimateOnly(usageUnknown), noTokens, nil, worker, "settled success captured worker 500000 core_estimate/500000", "-", ""},
		"success, impossible":     {estimateOnly(usageUnknown), impossible, nil, worker, "settled success captured worker 500000 core_estimate/500000", "-", ""},
		"success, still running":  {estimateOnly(usageUnknown), processing, nil, worker, stays, "-", ""},
		"success, no record yet":  {estimateOnly(usageUnknown), notFound, nil, worker, stays, "-", ""},
		"success, record lost":    {estimateOnly(usageUnknown), notFound, []func(uuid.UUID){f.graceOver}, worker, "settled success captured worker 500000 core_estimate/500000", "-", ""},
		"success, above the cap":  {estimateOnly(usageUnknown), aboveTheCap, nil, worker, stays, "usage_above_cap", "usage_above_cap"},
		"lost, provider usage":    {estimateOnly(answerLost), reported, nil, worker, "settled gateway_error captured worker 937500 gateway_reported/937500", "-", ""},
		"lost, gateway count":     {estimateOnly(answerLost), estimated, nil, worker, "released gateway_error released worker 0 gateway_estimated/0", "released_after_platform_fault", "uncharged_after_fault"},
		"lost, no tokens":         {estimateOnly(noOutput), noTokens, nil, worker, "released gateway_error released worker 0 core_estimate/0", "released_after_platform_fault", "uncharged_after_fault"},
		"lost, impossible":        {estimateOnly(answerLost), impossible, nil, worker, "released gateway_error released worker 0 core_estimate/0", "released_after_platform_fault", "uncharged_after_fault"},
		"lost, no record yet":     {estimateOnly(answerLost), notFound, nil, worker, stays, "-", ""},
		"lost, record lost":       {estimateOnly(answerLost), processing, []func(uuid.UUID){f.graceOver}, worker, "released gateway_error released worker 0 core_estimate/0", "released_after_platform_fault", "uncharged_after_fault"},
		"review, provider usage":  {estimateOnly(forReview), reported, []func(uuid.UUID){f.graceOver}, worker, stays, "usage_above_cap", ""},
		"review, overdue":         {estimateOnly(forReview), reported, []func(uuid.UUID){f.holdOver}, sweeper, "released abandoned expired sweeper 0 -", "hold_expired usage_above_cap", "hold_expired"},
		"crash, lease lives":      {nil, reported, nil, worker, "in_flight - held - 0 -", "-", ""},
		"crash, provider usage":   {nil, reported, []func(uuid.UUID){f.leaseOver}, worker, "settled success captured worker 937500 gateway_reported/937500", "-", ""},
		"crash, gateway count":    {nil, estimated, []func(uuid.UUID){f.leaseOver}, worker, "released success released worker 0 gateway_estimated/0", "released_after_platform_fault", "uncharged_after_fault"},
		"crash, no tokens":        {nil, noTokens, []func(uuid.UUID){f.leaseOver}, worker, "released upstream_error released worker 0 -", "released_after_platform_fault", "uncharged_after_fault"},
		"crash, no record":        {nil, notFound, []func(uuid.UUID){f.leaseOver}, worker, "in_flight - held - 0 -", "-", ""},
		"crash, overdue, worker":  {nil, notFound, []func(uuid.UUID){f.holdOver}, worker, "in_flight - held - 0 -", "-", ""},
		"crash, above the cap":    {nil, aboveTheCap, []func(uuid.UUID){f.leaseOver}, worker, stays, "usage_above_cap", "usage_above_cap"},
		"overdue, no record":      {nil, notFound, []func(uuid.UUID){f.holdOver}, sweeper, "released abandoned expired sweeper 0 -", "hold_expired", "hold_expired"},
		"overdue, provider usage": {nil, reported, []func(uuid.UUID){f.holdOver}, sweeper, "settled success captured worker 937500 gateway_reported/937500", "-", ""},
		"overdue, gateway count":  {nil, estimated, []func(uuid.UUID){f.holdOver}, sweeper, "released abandoned expired sweeper 0 -", "hold_expired", "hold_expired"},
		"overdue, above the cap":  {nil, aboveTheCap, []func(uuid.UUID){f.holdOver}, sweeper, "released abandoned expired sweeper 0 -", "hold_expired usage_above_cap", "hold_expired"},
		"parked, not overdue":     {estimateOnly(usageUnknown), reported, []func(uuid.UUID){f.leaseOver}, sweeper, stays, "-", ""},
	} {
		t.Run(name, func(t *testing.T) {
			f := *f
			f.t = t
			r := f.dispatched()
			f.gateway.record(r.attempt, c.evidence)
			if c.deferral != nil {
				if err := f.billing.Defer(t.Context(), r.id, *c.deferral); err != nil {
					t.Fatal(err)
				}
			}
			for _, pass := range c.over {
				pass(r.id)
			}
			before := f.alerts(c.alert)
			c.job(t.Context())
			f.expect(c.want, stateOf, r.id)
			f.expect(c.items, itemsOf, r.id)
			if c.alert != "" && f.alerts(c.alert) != before+1 {
				t.Errorf("no alert %s", c.alert)
			}
			f.invariants()
			// Leave nothing that the next case could pick up.
			f.gateway.record(r.attempt, noTokens)
			f.holdOver(r.id)
			f.service.sweep(t.Context())
			f.exec("UPDATE inference_requests SET settle_after = NULL WHERE status = 'released'")
		})
	}
	if n := f.alerts("settlement_failed"); n != 0 {
		t.Errorf("%v failures", n)
	}
}

func TestLateEvidence(t *testing.T) {
	const expired = "released abandoned expired sweeper 0 -"
	f := newFixture(t)
	for name, c := range map[string]struct {
		deferral *billing.Deferral
		evidence aigateway.Evidence
		want     string
		looking  string
	}{
		"provider usage":            {nil, reported, "settled success captured worker 937500 gateway_reported/937500", "false"},
		"gateway count":             {nil, estimated, expired, "false"},
		"no tokens":                 {nil, noTokens, expired, "false"},
		"above the cap":             {nil, aboveTheCap, expired, "false"},
		"no record":                 {nil, notFound, expired, "true"},
		"still running":             {nil, processing, expired, "true"},
		"success, gateway count":    {&usageUnknown, estimated, "settled success captured worker 812500 gateway_estimated/812500", "false"},
		"success, nothing recorded": {&usageUnknown, notFound, expired, "true"},
	} {
		t.Run(name, func(t *testing.T) {
			f := *f
			f.t = t
			r := f.dispatched()
			if c.deferral != nil {
				if err := f.billing.Defer(t.Context(), r.id, *c.deferral); err != nil {
					t.Fatal(err)
				}
			}
			f.holdOver(r.id)
			f.service.sweep(t.Context())
			f.expect(expired, stateOf, r.id)
			f.gateway.record(r.attempt, c.evidence)
			f.service.settle(t.Context())
			f.expect(c.want, stateOf, r.id)
			const looking = "SELECT (settle_after IS NOT NULL)::text FROM inference_requests WHERE id = $1"
			f.expect(c.looking, looking, r.id)
			// The search does not go on for ever.
			f.pauseOver(r.id)
			f.graceOver(r.id)
			f.service.settle(t.Context())
			f.expect(c.want, stateOf, r.id)
			f.expect("false", looking, r.id)
			f.invariants()
		})
	}
	if late, alerts := f.text("SELECT count(*)::text FROM reconciliation_items WHERE code = 'late_capture'"), f.alerts("late_capture"); late != "2" || alerts != 2 {
		t.Errorf("%s late captures, %v alerts", late, alerts)
	}
	f.expect("498250000 0", money)
}

// The charge may exceed the hold when the provider reports the usage. It is captured in full.
func TestOverageFromEvidence(t *testing.T) {
	f := newFixture(t)
	r := f.dispatched()
	f.gateway.record(r.attempt, finished(aigateway.Usage{InputTokens: 100_000, OutputTokens: 500, TotalTokens: 100_500}))
	f.leaseOver(r.id)
	f.service.settle(t.Context())
	f.expect("settled success captured worker 31875000 gateway_reported/31875000", stateOf, r.id)
	if f.alerts("overage") != 1 {
		t.Error("no alert")
	}
	f.invariants()
}

// Only the evidence says how often the gateway repeated a call.
func TestRetriesOfTheGateway(t *testing.T) {
	f := newFixture(t)
	r := f.dispatched()
	repeated := reported
	repeated.Retries = 1
	f.gateway.record(r.attempt, repeated)
	f.leaseOver(r.id)
	f.service.settle(t.Context())
	f.expect("settled 1", "SELECT concat_ws(' ', status, upstream_retries) FROM inference_requests WHERE id = $1", r.id)
}

// Holds that Phase 1 left behind: no rule, no time for evidence, and long overdue.
func TestHoldsOfPhase1(t *testing.T) {
	for name, job := range map[string]string{"the worker first": "worker", "the sweeper first": "sweeper"} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			calls := map[string]call{}
			for key, evidence := range map[string]aigateway.Evidence{
				"crash usage": reported, "crash none": notFound, "crash impossible": impossible,
				"parked usage": reported, "parked none": notFound, "parked impossible": impossible, "parked cap": aboveTheCap,
				"timeout usage": reported, "timeout estimate": estimated,
			} {
				r := f.dispatched()
				calls[key] = r
				f.gateway.record(r.attempt, evidence)
				// How Phase 1 parked a request.
				const park = "UPDATE inference_requests SET status = 'settling', settle_after = now(), http_status = $2, termination_cause = $3 WHERE id = $1"
				switch key[:5] {
				case "parke":
					f.exec(park, r.id, 200, nil)
				case "timeo":
					f.exec(park, r.id, 504, billing.CauseBackstopTimeout)
				}
				f.holdOver(r.id)
			}
			never := f.reserved()
			f.holdOver(never.id)
			f.exec("UPDATE inference_requests SET started_at = started_at - interval '60 days'") // more milliseconds than an integer holds
			for range 3 {
				if job == "worker" {
					f.service.settle(t.Context())
				}
				f.service.sweep(t.Context())
				f.service.settle(t.Context())
			}
			f.expect("0", "SELECT count(*)::text FROM wallet_reservations WHERE status = 'held'")
			f.expect("497187500 0", money) // three times the charge
			for key, want := range map[string]string{
				"crash usage":   "settled success captured worker 937500 gateway_reported/937500",
				"parked usage":  "settled success captured worker 937500 gateway_reported/937500",
				"timeout usage": "settled timeout captured worker 937500 gateway_reported/937500",
				"parked cap":    "released abandoned expired sweeper 0 -",
				"crash none":    "released abandoned expired sweeper 0 -",
			} {
				f.expect(want, stateOf, calls[key].id)
			}
			f.expect("0", "SELECT count(*)::text FROM usage_records WHERE estimated AND charge_micros > 0")
			f.expect("-", itemsOf, calls["crash usage"].id)
			f.expect("hold_expired usage_above_cap", itemsOf, calls["parked cap"].id)
			f.invariants()
			if n := f.alerts("settlement_failed"); n != 0 {
				t.Errorf("%v failures", n)
			}
		})
	}
}

// More output than the cap: the next hold would be no upper bound, so the worker stops the routes. It is
// news once. When that fails, the request is decided all the same, and the next finding tries again.
func TestOutputAboveTheCapStopsTheRoute(t *testing.T) {
	f := newFixture(t)
	const (
		catalog = `SELECT concat_ws(' ', r.status, r.last_probe_error, pm.cap_verified::text) FROM model_routes r JOIN provider_models pm ON pm.id = r.provider_model_id`
		log     = "SELECT coalesce(string_agg(concat_ws(' ', actor_type, action, after ->> 'finding', after ->> 'found_by'), ','), '-') FROM audit_logs WHERE action LIKE 'provider_model.%'"
		stopped = "disabled output_above_cap false"
	)
	settle := func(stops, failures float64, want string) {
		t.Helper()
		r := f.dispatched()
		f.gateway.record(r.attempt, aboveTheCap)
		f.leaseOver(r.id)
		f.service.settle(t.Context())
		f.expect("settling manual_review usage_above_cap", `SELECT concat_ws(' ', status, settle_rule, (SELECT string_agg(code, ' ') FROM reconciliation_items WHERE subject_id = r.id::text))
		                                                      FROM inference_requests r WHERE id = $1`, r.id)
		f.expect(want, catalog)
		if s, n := f.alerts("route_stopped"), f.alerts("route_not_disabled"); s != stops || n != failures {
			t.Errorf("%v times stopped and %v times not, want %v and %v", s, n, stops, failures)
		}
	}
	f.exec("ALTER FUNCTION withdraw_output_cap(uuid, text) RENAME TO withdraw_output_cap_away")
	settle(0, 1, "active true")
	f.exec("ALTER FUNCTION withdraw_output_cap_away(uuid, text) RENAME TO withdraw_output_cap")
	f.expect("-", log)
	settle(1, 1, stopped)
	settle(1, 1, stopped)
	f.expect("system provider_model.cap_withdrawn output_above_cap bdrouter_worker", log)
	f.invariants()
}

// Test T13: the prices of the admission count, for the worker and for a late capture as well.
func TestPriceChangeDuringTheRequest(t *testing.T) {
	f := newFixture(t)
	parked, crashed, late := f.dispatched(), f.dispatched(), f.dispatched()
	if err := f.billing.Defer(t.Context(), parked.id, usageUnknown); err != nil {
		t.Fatal(err)
	}
	f.exec(`DO $$ DECLARE
	  t timestamptz := clock_timestamp(); cost uuid := gen_random_uuid(); list uuid := gen_random_uuid(); fx uuid := gen_random_uuid();
	BEGIN
	  -- each version needs an approval of its own
	  INSERT INTO approval_requests (id, kind, subject_type, payload, reason, status, requested_by, decided_by, decided_at, single_operator)
	  SELECT a.id, a.kind, 'test', '{}', 'test', 'approved', s.id, s.id, now(), true FROM staff_users s, (VALUES (cost, 'price_change'), (list, 'price_change'), (fx, 'fx_change')) a (id, kind);
	  UPDATE provider_price_versions SET effective_to = t;
	  UPDATE model_price_versions SET effective_to = t;
	  UPDATE fx_rates SET effective_to = t;
	  INSERT INTO provider_price_versions (id, provider_model_id, input_usd_per_mtok, output_usd_per_mtok, effective_from, source, approval_request_id, created_by)
	  SELECT gen_random_uuid(), provider_model_id, 20, 80, t, source, cost, created_by FROM provider_price_versions;
	  INSERT INTO model_price_versions (id, model_id, pricing_mode, markup_bps, effective_from, approval_request_id, created_by)
	  SELECT gen_random_uuid(), model_id, 'cost_plus', 5000, t, list, created_by FROM model_price_versions;
	  INSERT INTO fx_rates (id, base_currency, quote_currency, mid_rate, spread_bps, rate, effective_from, source, approval_request_id, created_by)
	  SELECT gen_random_uuid(), base_currency, quote_currency, 250, 0, 250, t, source, fx, created_by FROM fx_rates;
	END $$`)
	f.holdOver(late.id)
	f.service.sweep(t.Context())
	for _, r := range []call{parked, crashed, late} {
		f.gateway.record(r.attempt, reported)
	}
	f.leaseOver(crashed.id)
	f.service.settle(t.Context())
	for _, r := range []call{parked, crashed, late} {
		f.expect("settled success captured worker 937500 gateway_reported/937500", stateOf, r.id)
	}
	f.expect("true", `SELECT bool_and(u.model_price_version_id = $1 AND u.fx_rate_id = $2 AND u.provider_price_version_id = $3
	                                  AND u.provider_cost_usd = 0.006)::text FROM usage_records u`,
		f.request.Quote.ModelPriceID, f.request.Quote.FXRateID, f.request.Quote.ProviderPriceID)
	f.invariants()
}

// Test T15: an id carries the clock of its host, and nothing may depend on it.
func TestHostClockIsYearsOff(t *testing.T) {
	f := newFixture(t)
	for _, first := range []byte{0x00, 0x03} { // 1970 and about 2085
		r := f.request
		r.ID, r.AttemptID = uuid.Must(uuid.NewV7()), uuid.Must(uuid.NewV7())
		r.ID[0] = first
		if err := f.billing.Reserve(t.Context(), r); err != nil {
			t.Fatal(err)
		}
		if err := f.billing.Start(t.Context(), r.ID); err != nil {
			t.Fatal(err)
		}
		f.gateway.record(r.AttemptID, reported)
		f.service.settle(t.Context()) // the lease lives
		f.service.sweep(t.Context())
		f.expect("in_flight - held - 0 -", stateOf, r.ID)
		f.leaseOver(r.ID)
		f.service.settle(t.Context())
		f.expect("settled success captured worker 937500 gateway_reported/937500", stateOf, r.ID)
	}
	f.invariants()
}

func TestGatewayAway(t *testing.T) {
	f := newFixture(t)
	f.gateway.unplug(true)
	var parked []call
	for range 10 {
		r := f.dispatched()
		if err := f.billing.Defer(t.Context(), r.id, usageUnknown); err != nil {
			t.Fatal(err)
		}
		f.graceOver(r.id)
		f.gateway.record(r.attempt, reported)
		parked = append(parked, r)
	}
	never := f.reserved()
	f.leaseOver(never.id)
	f.service.settle(t.Context())
	for _, r := range parked { // not one was charged an estimate because nobody answered
		f.expect("settling - held - 0 -", stateOf, r.id)
	}
	f.expect("released platform_error released worker 0 -", stateOf, never.id) // needs no gateway
	if f.gateway.asked != maxFailures || f.alerts("evidence_unavailable") != 1 {
		t.Errorf("%d lookups, %v alerts", f.gateway.asked, f.alerts("evidence_unavailable"))
	}
	if n := f.count(f.registry, "bdrouter_settlement_queue_depth", "parked"); n != 10 {
		t.Errorf("queue depth %v", n)
	}
	// Holds end all the same, and the usage is charged when the gateway is back.
	for _, r := range parked {
		f.holdOver(r.id)
	}
	f.service.sweep(t.Context())
	f.expect("10", "SELECT count(*)::text FROM wallet_reservations WHERE status = 'expired'")
	f.expect("500000000 0", money)
	f.gateway.unplug(false)
	f.service.settle(t.Context())
	f.expect("490625000 0", money)
	f.invariants()
}

func TestRun(t *testing.T) {
	f := newFixture(t)
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- f.service.Run(ctx) }()
	crashed, overdue := f.dispatched(), f.dispatched()
	f.gateway.record(crashed.attempt, reported)
	f.leaseOver(crashed.id)
	f.holdOver(overdue.id)
	deadline := time.Now().Add(20 * time.Second)
	for f.text("SELECT count(*)::text FROM wallet_reservations WHERE status = 'held'") != "0" {
		if time.Now().After(deadline) {
			t.Fatal("the jobs did not close the holds")
		}
		time.Sleep(50 * time.Millisecond)
	}
	stop()
	if err := <-done; err != nil {
		t.Error(err)
	}
	f.expect("settled success captured worker 937500 gateway_reported/937500", stateOf, crashed.id)
	f.expect("released abandoned expired sweeper 0 -", stateOf, overdue.id)
	if captured, expired := f.count(f.registry, "bdrouter_settlement_closes_total", "worker captured"), f.count(f.registry, "bdrouter_settlement_closes_total", "sweeper expired"); captured != 1 || expired != 1 {
		t.Errorf("%v captured, %v expired", captured, expired)
	}
	f.invariants()
}
