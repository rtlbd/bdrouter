//go:build integration

package billing

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/rtlbd/bdrouter/apps/core/internal/aigateway"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
	"github.com/rtlbd/bdrouter/apps/core/internal/wallet"
)

func (f *fixture) exec(sql string, args ...any) {
	f.t.Helper()
	if _, err := f.owner.Exec(f.t.Context(), sql, args...); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) expect(want, sql string, args ...any) {
	f.t.Helper()
	var got string
	if err := f.pool.QueryRow(f.t.Context(), sql, args...).Scan(&got); err != nil {
		f.t.Fatal(err)
	}
	if got != want {
		f.t.Errorf("got  %s\nwant %s", got, want)
	}
}

// leaseOver and holdOver move the clock of one request.
func (f *fixture) leaseOver(id uuid.UUID) {
	f.t.Helper()
	f.exec("UPDATE wallet_reservations SET lease_until = now() - interval '1 second' WHERE request_id = $1", id)
}

func (f *fixture) holdOver(id uuid.UUID) {
	f.t.Helper()
	f.leaseOver(id)
	f.exec("UPDATE wallet_reservations SET expires_at = now() - interval '1 second' WHERE request_id = $1", id)
}

func (f *fixture) claim(queue Queue) Claim {
	f.t.Helper()
	claims, err := f.billing.Claim(f.t.Context(), queue, 10)
	if err != nil || len(claims) != 1 {
		f.t.Fatalf("%d claims, %v", len(claims), err)
	}
	return claims[0]
}

func (f *fixture) deferred(d Deferral) uuid.UUID {
	f.t.Helper()
	id := f.dispatched()
	if err := f.billing.Defer(f.t.Context(), id, d); err != nil {
		f.t.Fatal(err)
	}
	return id
}

const (
	requestState = `SELECT concat_ws(' ', status, coalesce(outcome, '-'), coalesce(settle_rule, '-'), coalesce(pending_outcome, '-'),
		coalesce(termination_cause, '-'), settle_after IS NOT NULL) FROM inference_requests WHERE id = $1`
	holdState = `SELECT concat_ws(' ', status, coalesce(closed_by, '-'), coalesce(captured_micros, -1))
		FROM wallet_reservations WHERE request_id = $1`
	usageState = `SELECT coalesce((SELECT concat_ws(' ', usage_source, estimated, charge_micros, hold_micros, overage_micros,
		coalesce(estimation_detail::text, '-')) FROM usage_records WHERE request_id = $1), 'none')`
	itemsOf = `SELECT coalesce(string_agg(severity || ' ' || code, ', ' ORDER BY code), 'none')
		FROM reconciliation_items WHERE subject_type = 'inference_request' AND subject_id = $1::uuid::text`
	eventsOf = `SELECT coalesce(string_agg(topic, ', ' ORDER BY id), 'none') FROM outbox_events
		WHERE payload = jsonb_build_object('request_id', $1::uuid)`
	walletState = "SELECT concat_ws(' ', balance_micros, reserved_micros) FROM wallets"
)

var (
	unknownUsage = Deferral{Rule: RuleEstimateAllowed, Result: success, OutputEstimate: 100, Grace: time.Minute}
	lostAnswer   = Deferral{
		Rule: RuleProviderUsageOnly, Cause: CauseConnectionLost, OutputEstimate: 100, Grace: time.Minute,
		Result: Result{Outcome: OutcomeGatewayError, HTTPStatus: 502, ErrorType: "api_error", ErrorCode: "upstream_error", FaultDomain: aigateway.FaultGateway},
	}
	review = Deferral{
		Rule: RuleManualReview, Result: success, Grace: time.Minute,
		Reported: &aigateway.Usage{InputTokens: 10, OutputTokens: 5000, TotalTokens: 5010},
	}
)

// Test T1: the admission statement decides alone, whatever the number of callers.
func TestAdmissionRace(t *testing.T) {
	const affordable, callers = 5, 40
	f := newFixture(t)
	hold := f.request.Quote.HoldMicros
	f.exec("UPDATE wallets SET balance_micros = $1", affordable*hold+hold-1)
	race := func() (admitted int) {
		var group sync.WaitGroup
		results := make(chan error, callers)
		for range callers {
			group.Go(func() {
				r := f.request
				r.ID, r.AttemptID = ids.New(), ids.New()
				results <- f.billing.Reserve(t.Context(), r)
			})
		}
		group.Wait()
		close(results)
		for err := range results {
			switch {
			case err == nil:
				admitted++
			case !errors.Is(err, wallet.ErrNotAdmitted):
				t.Error(err)
			}
		}
		return admitted
	}
	if n := race(); n != affordable {
		t.Errorf("%d admitted, want %d", n, affordable)
	}
	f.expect("true", "SELECT (reserved_micros = $1 AND reserved_micros <= balance_micros)::text FROM wallets", affordable*hold)
	f.expect("true", "SELECT (count(*) = $1 AND sum(amount_micros) = $2)::text FROM wallet_reservations WHERE status = 'held'", affordable, affordable*hold)
	f.expect("5", "SELECT count(*)::text FROM inference_requests")
	for _, status := range []string{"frozen", "closed"} {
		f.exec("UPDATE wallets SET status = $1, balance_micros = 500000000", status)
		if n := race(); n != 0 {
			t.Errorf("a %s wallet admitted %d", status, n)
		}
	}
}

func TestStreamsAreMarked(t *testing.T) {
	f := newFixture(t)
	f.request.Stream = true
	id := f.dispatched()
	r := success
	r.FirstByte = 1500 * time.Microsecond
	if _, err := f.billing.Settle(t.Context(), id, f.priced(1000, 500), r); err != nil {
		t.Fatal(err)
	}
	f.expect("t 2 t", "SELECT concat_ws(' ', stream, ttfb_ms, duration_ms >= 0) FROM inference_requests WHERE id = $1", id)
	f.expect("request_settled", eventsOf, id)
}

func TestLeaseRenewal(t *testing.T) {
	f := newFixture(t)
	id := f.dispatched()
	f.holdOver(id)
	if err := New(f.pool).RenewLease(t.Context(), id, time.Hour); !errors.Is(err, wallet.ErrClosed) {
		t.Errorf("another process renewed the lease: %v", err)
	}
	overdue := f.claim(QueueOverdue)
	if err := f.billing.RenewLease(t.Context(), id, time.Hour); err != nil {
		t.Fatal(err)
	}
	f.expect("true", "SELECT (lease_until - now() BETWEEN interval '59 minutes' AND interval '1 hour')::text FROM wallet_reservations")

	// A live lease protects the hold from everybody who claimed it before.
	before := f.state(id)
	if err := f.billing.Expire(t.Context(), id, time.Hour); !errors.Is(err, wallet.ErrClosed) {
		t.Errorf("expired in spite of the lease: %v", err)
	}
	if err := f.billing.ReleaseClaim(t.Context(), overdue, success, nil); !errors.Is(err, wallet.ErrClosed) {
		t.Errorf("released in spite of the lease: %v", err)
	}
	if _, err := f.billing.SettleClaim(t.Context(), overdue, f.priced(1000, 500), success); !errors.Is(err, wallet.ErrClosed) {
		t.Errorf("captured in spite of the lease: %v", err)
	}
	if err := f.billing.ReviewClaim(t.Context(), overdue, *review.Reported); !errors.Is(err, wallet.ErrClosed) {
		t.Errorf("taken over in spite of the lease: %v", err)
	}
	if after := f.state(id); after != before {
		t.Errorf("before %s\nafter  %s", before, after)
	}
	for _, queue := range []Queue{QueueOrphaned, QueueOverdue} {
		if claims, err := f.billing.Claim(t.Context(), queue, 10); err != nil || len(claims) != 0 {
			t.Errorf("%s: %d claims, %v", queue, len(claims), err)
		}
	}
	if _, err := f.billing.Settle(t.Context(), id, f.priced(1000, 500), success); err != nil {
		t.Error(err)
	}
	if err := f.billing.RenewLease(t.Context(), id, time.Hour); !errors.Is(err, wallet.ErrClosed) {
		t.Errorf("a closed hold got a lease: %v", err)
	}
}

func TestDefer(t *testing.T) {
	f := newFixture(t)
	for name, c := range map[string]struct {
		deferral   Deferral
		row, items string
	}{
		"unknown usage":   {unknownUsage, "settling - estimate_allowed success - t", "none"},
		"lost answer":     {lostAnswer, "settling - provider_usage_only gateway_error gateway_connection_lost t", "none"},
		"above the cap":   {review, "settling - manual_review success - t", "critical usage_above_cap"},
		"nobody to blame": {Deferral{Rule: RuleEstimateAllowed, Result: Result{Outcome: OutcomeClientCancelled}}, "settling - estimate_allowed client_cancelled - t", "none"},
	} {
		id := f.deferred(c.deferral)
		f.expect(c.row, requestState, id)
		f.expect(c.items, itemsOf, id)
		f.expect("held - -1", holdState, id)
		f.expect("none", eventsOf, id)
		if err := f.billing.Defer(t.Context(), id, c.deferral); err != nil { // the first answer was lost
			t.Errorf("%s: repeated: %v", name, err)
		}
		f.expect(c.items, itemsOf, id)
	}
	f.expect(`{"output_cap": 4096} {"input_tokens": 10, "total_tokens": 5010, "output_tokens": 5000, "reasoning_tokens": 0, "cached_read_tokens": 0, "cached_write_tokens": 0}`,
		"SELECT expected::text || ' ' || observed::text FROM reconciliation_items")

	// Nothing that is closed, or that the worker has handed over for review, is parked again.
	settled, reviewed := f.dispatched(), f.dispatched()
	if _, err := f.billing.Settle(t.Context(), settled, f.priced(1, 1), success); err != nil {
		t.Fatal(err)
	}
	f.leaseOver(reviewed)
	if err := f.billing.ReviewClaim(t.Context(), f.claim(QueueOrphaned), *review.Reported); err != nil {
		t.Fatal(err)
	}
	for _, id := range []uuid.UUID{settled, reviewed, ids.New()} {
		if err := f.billing.Defer(t.Context(), id, unknownUsage); !errors.Is(err, wallet.ErrClosed) {
			t.Errorf("deferred: %v", err)
		}
	}
	f.expect("settling - manual_review - - t", requestState, reviewed)

	dispatched := f.dispatched()
	for name, d := range map[string]Deferral{
		"an estimate after a fault":  {Rule: RuleEstimateAllowed, Cause: CauseShutdown, Result: success},
		"a fault without a cause":    {Rule: RuleProviderUsageOnly, Result: success},
		"an estimate after an error": {Rule: RuleEstimateAllowed, Result: Result{Outcome: OutcomeUpstreamError}},
	} {
		if err := f.billing.Defer(t.Context(), dispatched, d); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	f.expect("in_flight - - - - f", requestState, dispatched)
}

func TestClaimsGoToOneWorkerAndComeBackLater(t *testing.T) {
	f := newFixture(t)
	const requests = 30
	for range requests {
		f.deferred(unknownUsage)
	}
	var group sync.WaitGroup
	var mu sync.Mutex
	seen := map[uuid.UUID]int{}
	for range 6 {
		group.Go(func() {
			for {
				claims, err := New(f.pool).Claim(t.Context(), QueueParked, 4)
				if err != nil {
					t.Error(err)
				}
				if len(claims) == 0 {
					return
				}
				mu.Lock()
				for _, c := range claims {
					seen[c.RequestID]++
				}
				mu.Unlock()
			}
		})
	}
	group.Wait()
	// A worker may leave while others still hold locks, so ask once more for what was skipped.
	rest, err := f.billing.Claim(t.Context(), QueueParked, requests)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range rest {
		seen[c.RequestID]++
	}
	for id, n := range seen {
		if n != 1 {
			t.Errorf("%s was claimed %d times", id, n)
		}
	}
	if len(seen) != requests {
		t.Errorf("%d claimed", len(seen))
	}

	// Each claim doubles the pause, up to five minutes.
	var pauses []int
	for range 9 {
		f.exec("UPDATE inference_requests SET settle_after = now()")
		f.claimAll(QueueParked)
		var seconds int
		if err := f.pool.QueryRow(t.Context(),
			"SELECT round(extract(epoch FROM max(settle_after) - now()) / 5) * 5 FROM inference_requests").Scan(&seconds); err != nil {
			t.Fatal(err)
		}
		pauses = append(pauses, seconds)
	}
	if want := []int{10, 20, 40, 80, 160, 300, 300, 300, 300}; !slices.Equal(pauses, want) {
		t.Errorf("pauses %v, want %v", pauses, want)
	}
	if n, oldest, err := f.billing.Backlog(t.Context(), QueueParked); n != requests || oldest <= 0 || err != nil {
		t.Errorf("backlog of %d, %s, %v", n, oldest, err)
	}
}

func (f *fixture) claimAll(queue Queue) []Claim {
	f.t.Helper()
	claims, err := f.billing.Claim(f.t.Context(), queue, 1000)
	if err != nil {
		f.t.Fatal(err)
	}
	return claims
}

func TestWhatAClaimTells(t *testing.T) {
	f := newFixture(t)
	parked := lostAnswer
	parked.Result.Served = aigateway.ServedRoute{Provider: "p", Model: "m"}
	parked.Result.UpstreamStatus, parked.Result.FirstByte = 200, 20*time.Millisecond
	id := f.deferred(parked)
	c := f.claim(QueueParked)
	if c.RequestID != id || !c.Dispatched || c.Rule != RuleProviderUsageOnly || c.Cause != CauseConnectionLost ||
		c.Result != parked.Result || c.Attempts != 1 || c.Currency != "BDT" || *c.OutputEstimate != 100 || c.EvidenceOver || c.Overdue {
		t.Errorf("got %+v", c)
	}
	if q := f.request.Quote; c.Quote.HoldMicros != q.HoldMicros || c.Quote.OutputCap != q.OutputCap ||
		c.Quote.EstInputTokens != q.EstInputTokens || c.Quote.ProviderPriceID != q.ProviderPriceID || !c.Quote.FXRate.Equal(q.FXRate) {
		t.Errorf("quote %+v", c.Quote)
	}
	again := func(changes string) Claim {
		f.exec("UPDATE inference_requests SET settle_after = now()" + changes)
		return f.claim(QueueParked)
	}
	if c := again(", evidence_until = now()"); !c.EvidenceOver || c.Overdue || c.Attempts != 2 {
		t.Errorf("after the grace: %+v", c)
	}
	// A row of Phase 1 has no rule and no time for evidence.
	if c := again(", evidence_until = NULL, settle_rule = NULL, output_estimate = NULL"); c.EvidenceOver || c.Rule != RuleProviderUsageOnly || c.OutputEstimate != nil {
		t.Errorf("without a grace: %+v", c)
	}
	f.holdOver(id)
	if c := again(""); !c.EvidenceOver || !c.Overdue {
		t.Errorf("overdue: %+v", c)
	}
	if err := f.billing.Expire(t.Context(), id, time.Hour); err != nil {
		t.Fatal(err)
	}
	if c := f.claim(QueueExpired); c.EvidenceOver || !c.Overdue {
		t.Errorf("just expired: %+v", c)
	}
	f.exec("UPDATE inference_requests SET settle_after = now(), evidence_until = now()")
	if c := f.claim(QueueExpired); !c.EvidenceOver {
		t.Errorf("after the search: %+v", c)
	}
	if err := errors.Join(f.billing.StopLooking(t.Context(), id), f.billing.StopLooking(t.Context(), id)); err != nil {
		t.Error(err)
	}
	f.expect("released abandoned - gateway_error gateway_connection_lost f", requestState, id)

	reserved := f.request
	reserved.ID, reserved.AttemptID = ids.New(), ids.New()
	if err := f.billing.Reserve(t.Context(), reserved); err != nil {
		t.Fatal(err)
	}
	f.leaseOver(reserved.ID)
	if c := f.claim(QueueOrphaned); c.Dispatched || c.AttemptID != reserved.AttemptID || c.Result != (Result{}) || c.Cause != "" {
		t.Errorf("never dispatched: %+v", c)
	}
}

// A request that was not dispatched at the claim may be in flight when the worker acts.
func TestUndispatchedReleaseLosesAgainstDispatch(t *testing.T) {
	f := newFixture(t)
	r := f.request
	r.ID, r.AttemptID = ids.New(), ids.New()
	if err := f.billing.Reserve(t.Context(), r); err != nil {
		t.Fatal(err)
	}
	f.leaseOver(r.ID)
	c := f.claim(QueueOrphaned)
	if err := f.billing.Start(t.Context(), r.ID); err != nil {
		t.Fatal(err)
	}
	failed := Result{Outcome: OutcomePlatformError}
	if err := f.billing.ReleaseClaim(t.Context(), c, failed, nil); !errors.Is(err, wallet.ErrClosed) {
		t.Errorf("released a running request: %v", err)
	}
	f.expect("held - -1", holdState, r.ID)

	r.ID, r.AttemptID = ids.New(), ids.New()
	if err := f.billing.Reserve(t.Context(), r); err != nil {
		t.Fatal(err)
	}
	f.leaseOver(r.ID)
	if err := f.billing.ReleaseClaim(t.Context(), f.claim(QueueOrphaned), failed, nil); err != nil {
		t.Fatal(err)
	}
	f.expect("none", itemsOf, r.ID)
	f.expect("released worker -1", holdState, r.ID)
	if err := f.billing.Start(t.Context(), r.ID); err == nil {
		t.Error("a released request was dispatched")
	}
}

func TestEstimatesAreCappedAndNeedPermission(t *testing.T) {
	f := newFixture(t)
	estimated := func(input, output int64) Priced {
		p, err := Price(f.prices, aigateway.Usage{InputTokens: input, OutputTokens: output, TotalTokens: input + output, Estimated: true})
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	core, err := PriceEstimate(f.prices, f.request.Quote, 100)
	if err != nil {
		t.Fatal(err)
	}
	reported := f.priced(1000, 500)

	// Inline, only the gateway's own estimate, and never above the hold.
	id := f.dispatched()
	if _, err := f.billing.Settle(t.Context(), id, estimated(1000, 500), success); !errors.Is(err, ErrEstimateNotAllowed) {
		t.Errorf("Settle took an estimate: %v", err)
	}
	for _, p := range []Priced{core, reported} {
		if _, err := f.billing.SettleEstimate(t.Context(), id, p, success); !errors.Is(err, ErrEstimateNotAllowed) {
			t.Errorf("SettleEstimate took %s: %v", p.Source, err)
		}
	}
	timeout := Result{Outcome: OutcomeTimeout, HTTPStatus: 200}
	closed, err := f.billing.SettleEstimate(t.Context(), id, estimated(100_000, 5000), timeout)
	if err != nil || closed.ChargeMicros != closed.HoldMicros || closed.OverageMicros() != 0 {
		t.Errorf("got %+v, %v", closed, err)
	}
	f.expect(`gateway_estimated t 5769750 5769750 0 {"fields": ["input_tokens", "output_tokens"], "method": "gateway_tokenizer", "uncapped_charge_micros": 37500000}`, usageState, id)

	// The worker: the stored rule decides, not the claim.
	f.deferred(lostAnswer)
	c := f.claim(QueueParked)
	c.Rule = RuleEstimateAllowed
	before := f.state(c.RequestID)
	for _, p := range []Priced{core, estimated(1, 1)} {
		if _, err := f.billing.SettleClaim(t.Context(), c, p, success); !errors.Is(err, ErrEstimateNotAllowed) {
			t.Errorf("an estimate was charged after a fault: %v", err)
		}
	}
	if after := f.state(c.RequestID); after != before {
		t.Errorf("before %s\nafter  %s", before, after)
	}
	if err := f.billing.ReleaseClaim(t.Context(), c, lostAnswer.Result, &core); err != nil {
		t.Fatal(err)
	}
	f.expect(`core_estimate t 0 5769750 0 {"fields": ["input_tokens", "output_tokens"], "method": "core_upper_bound", "uncapped_charge_micros": 500000}`, usageState, c.RequestID)
	f.expect("0.0032000000", "SELECT absorbed_cost_usd::text FROM usage_records WHERE request_id = $1", c.RequestID)
	f.expect("warning released_after_platform_fault", itemsOf, c.RequestID)
	f.expect("released gateway_error provider_usage_only gateway_error gateway_connection_lost f", requestState, c.RequestID)
	f.expect("502 upstream_error gateway", "SELECT concat_ws(' ', http_status, error_code, fault_domain) FROM inference_requests WHERE id = $1", c.RequestID)

	f.deferred(unknownUsage)
	c = f.claim(QueueParked)
	if closed, err := f.billing.SettleClaim(t.Context(), c, core, success); err != nil || closed.ChargeMicros != 500_000 {
		t.Errorf("got %+v, %v", closed, err)
	}
	f.expect("settled success estimate_allowed success - f", requestState, c.RequestID)
	f.expect("none", itemsOf, c.RequestID)
	f.expect("request_settled", eventsOf, c.RequestID)
}

// Test T3: a release is final.
func TestReleaseThenCapture(t *testing.T) {
	f := newFixture(t)
	id := f.deferred(unknownUsage)
	c := f.claim(QueueParked)
	if err := f.billing.ReleaseClaim(t.Context(), c, success, nil); err != nil {
		t.Fatal(err)
	}
	before := f.state(id)
	for _, late := range []error{
		func() error {
			_, err := f.billing.SettleClaim(t.Context(), c, f.priced(1000, 500), success)
			return err
		}(),
		func() error { _, err := f.billing.Settle(t.Context(), id, f.priced(1000, 500), success); return err }(),
		f.billing.ReleaseClaim(t.Context(), c, success, nil),
		f.billing.ReviewClaim(t.Context(), c, *review.Reported),
		f.billing.Expire(t.Context(), id, time.Hour),
	} {
		if !errors.Is(late, wallet.ErrClosed) {
			t.Errorf("after the release: %v", late)
		}
	}
	if after := f.state(id); after != before {
		t.Errorf("before %s\nafter  %s", before, after)
	}
	f.expect("500000000 0", walletState)
	f.expect("request_released", eventsOf, id)
}

// Test T4: the expiry gives the hold back once, and the late capture takes only the charge.
func TestExpiryThenLateCapture(t *testing.T) {
	f := newFixture(t)
	other := f.dispatched() // its hold must survive
	id := f.dispatched()
	if err := f.billing.Expire(t.Context(), id, time.Hour); !errors.Is(err, wallet.ErrClosed) {
		t.Errorf("expired before its time: %v", err)
	}
	f.leaseOver(id)
	if err := f.billing.Expire(t.Context(), id, time.Hour); !errors.Is(err, wallet.ErrClosed) {
		t.Errorf("a lapsed lease alone expired the hold: %v", err)
	}
	f.holdOver(id)
	overdue := f.claim(QueueOverdue)
	if err := f.billing.Expire(t.Context(), id, time.Hour); err != nil {
		t.Fatal(err)
	}
	f.expect("released abandoned - - - t", requestState, id)
	f.expect("expired sweeper -1", holdState, id)
	f.expect("500000000 5769750", walletState)
	f.expect("warning hold_expired", itemsOf, id)

	// Only the worker may capture an expired hold, and nobody may release it.
	if _, err := f.billing.Settle(t.Context(), id, f.priced(1000, 500), success); !errors.Is(err, wallet.ErrClosed) {
		t.Errorf("inline settlement of an expired hold: %v", err)
	}
	if err := f.billing.ReleaseClaim(t.Context(), overdue, success, nil); !errors.Is(err, wallet.ErrClosed) {
		t.Errorf("release of an expired hold: %v", err)
	}
	c := f.claim(QueueExpired)
	closed, err := f.billing.SettleClaim(t.Context(), c, f.priced(1000, 500), success)
	if err != nil || !closed.Late || closed.ChargeMicros != 937_500 {
		t.Fatalf("got %+v, %v", closed, err)
	}
	f.expect("settled success - - - f", requestState, id)
	f.expect("captured worker 937500", holdState, id)
	f.expect("gateway_reported f 937500 5769750 0 -", usageState, id)
	f.expect("499062500 5769750", walletState)
	f.expect("warning hold_expired, info late_capture", itemsOf, id)
	f.expect("request_released, request_settled", eventsOf, id)
	if _, err := f.billing.SettleClaim(t.Context(), c, f.priced(1000, 500), success); !errors.Is(err, wallet.ErrClosed) {
		t.Errorf("second late capture: %v", err)
	}
	f.expect("held - -1", holdState, other)

	// Nothing to look for: a person decides, or no provider was called.
	reviewed := f.deferred(review)
	never := f.request
	never.ID, never.AttemptID = ids.New(), ids.New()
	if err := f.billing.Reserve(t.Context(), never); err != nil {
		t.Fatal(err)
	}
	for _, id := range []uuid.UUID{reviewed, never.ID} {
		f.holdOver(id)
		if err := f.billing.Expire(t.Context(), id, time.Hour); err != nil {
			t.Fatal(err)
		}
	}
	if claims := f.claimAll(QueueExpired); len(claims) != 0 {
		t.Errorf("%d claims", len(claims))
	}
}

func TestReviewOfAnExpiredHoldEndsTheSearch(t *testing.T) {
	f := newFixture(t)
	id := f.dispatched()
	f.holdOver(id)
	if err := f.billing.Expire(t.Context(), id, time.Hour); err != nil {
		t.Fatal(err)
	}
	c := f.claim(QueueExpired)
	if err := f.billing.ReviewClaim(t.Context(), c, *review.Reported); err != nil {
		t.Fatal(err)
	}
	f.expect("released abandoned manual_review - - f", requestState, id)
	f.expect("warning hold_expired, critical usage_above_cap", itemsOf, id)
	if _, err := f.billing.SettleClaim(t.Context(), c, f.priced(1, 1), success); !errors.Is(err, wallet.ErrClosed) {
		t.Errorf("captured without a person: %v", err)
	}
}

// The answer to the commit is lost, and the worker closes the request before the second try.
// For this process that looks the same as a commit that failed and a second one that someone
// else made, which is what the test does.
func TestDeferAfterALostAnswer(t *testing.T) {
	f := newFixture(t)
	id := f.dispatched()
	other := *f
	config := f.pool.Config()
	config.ConnConfig.Tracer = &commitTracer{lose: func() {
		if err := other.billing.Defer(t.Context(), id, unknownUsage); err != nil {
			t.Error(err)
		}
		if err := other.billing.ReleaseClaim(t.Context(), other.claim(QueueParked), success, nil); err != nil {
			t.Error(err)
		}
	}}
	f.withPool(config)
	if err := f.billing.Defer(t.Context(), id, unknownUsage); err != nil {
		t.Errorf("the first try had succeeded: %v", err)
	}
	f.expect("released worker -1", holdState, id)
	if err := f.billing.Defer(t.Context(), id, unknownUsage); !errors.Is(err, wallet.ErrClosed) {
		t.Errorf("a new call for a closed request must say so: %v", err)
	}
}

// commitTracer breaks the connection of the first commit and then calls lose.
type commitTracer struct{ lose func() }

func (c *commitTracer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, q pgx.TraceQueryStartData) context.Context {
	if lose := c.lose; lose != nil && q.SQL == "commit" {
		c.lose = nil
		_ = conn.PgConn().Conn().Close()
		lose()
	}
	return ctx
}

func (*commitTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestItemsStayOneWhileOpen(t *testing.T) {
	f := newFixture(t)
	delta := int64(-5)
	item := Item{Code: "test_code", SubjectType: SubjectWallet, SubjectID: "w", Expected: 1, Observed: map[string]int{"n": 2}, DeltaMicros: &delta, Currency: "BDT", Severity: SeverityInfo}
	open := func() {
		t.Helper()
		if err := AddItem(t.Context(), f.pool, item); err != nil {
			t.Error(err)
		}
	}
	open()
	open()
	f.expect(`1 {"n": 2} -5 BDT info`, "SELECT string_agg(concat_ws(' ', expected, observed, delta_micros, currency, severity), ',') FROM reconciliation_items")
	f.exec("UPDATE reconciliation_items SET status = 'resolved', resolved_at = now()")
	open()
	f.expect("2", "SELECT count(*)::text FROM reconciliation_items")
	item.Code, item.Expected = "Not a code", nil
	if err := AddItem(t.Context(), f.pool, item); err == nil || !strings.Contains(err.Error(), "Not a code") {
		t.Errorf("got %v", err)
	}
}

// Test T15: every deadline and every time that Core stores comes from the database, so a wrong
// clock of the host changes none. No statement may therefore carry a time.
func TestNoHostTimeReachesTheDatabase(t *testing.T) {
	f := newFixture(t)
	config := f.pool.Config()
	tracer := &argumentTracer{t: t}
	config.ConnConfig.Tracer = tracer
	f.withPool(config)

	settled, parked, expired := f.dispatched(), f.dispatched(), f.dispatched()
	_, err1 := f.billing.Settle(t.Context(), settled, f.priced(1, 1), success)
	err2 := f.billing.RenewLease(t.Context(), parked, time.Minute)
	err3 := f.billing.Defer(t.Context(), parked, review)
	f.holdOver(expired)
	f.claim(QueueOverdue)
	err4 := f.billing.Expire(t.Context(), expired, time.Hour)
	_, err5 := f.billing.SettleClaim(t.Context(), f.claim(QueueExpired), f.priced(1, 1), success)
	if err := errors.Join(err1, err2, err3, err4, err5); err != nil {
		t.Fatal(err)
	}
	if tracer.statements < 20 {
		t.Errorf("only %d statements seen", tracer.statements)
	}
}

type argumentTracer struct {
	t          *testing.T
	statements int
}

func (a *argumentTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, q pgx.TraceQueryStartData) context.Context {
	a.statements++
	for _, arg := range q.Args {
		switch arg.(type) {
		case time.Time, *time.Time:
			a.t.Errorf("a host time in %s", q.SQL)
		}
	}
	return ctx
}

func (*argumentTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// The lease of a slow process lapses, the worker takes the request, and then the process comes
// back and hands the request over itself. What it knows counts, not what the worker saw before.
func TestStaleClaimLosesAgainstDefer(t *testing.T) {
	f := newFixture(t)
	id := f.dispatched()
	f.leaseOver(id)
	c := f.claim(QueueOrphaned)
	if err := f.billing.Defer(t.Context(), id, unknownUsage); err != nil {
		t.Fatal(err)
	}
	if err := f.billing.ReleaseClaim(t.Context(), c, Result{Outcome: OutcomePlatformError}, nil); !errors.Is(err, wallet.ErrClosed) {
		t.Errorf("released a request for which an estimate may be charged: %v", err)
	}
	f.expect("settling - estimate_allowed success - t", requestState, id)
	f.expect("none", itemsOf, id)

	// Usage of the provider is charged all the same, with the outcome that the process saw.
	if _, err := f.billing.SettleClaim(t.Context(), c, f.priced(1000, 500), Result{Outcome: OutcomeUpstreamError}); err != nil {
		t.Fatal(err)
	}
	f.expect("settled success estimate_allowed success - f", requestState, id)
}
