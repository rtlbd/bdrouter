package settlement

import (
	"context"
	"errors"

	"github.com/rtlbd/bdrouter/apps/core/internal/aigateway"
	"github.com/rtlbd/bdrouter/apps/core/internal/billing"
	"github.com/rtlbd/bdrouter/apps/core/internal/catalog"
	"github.com/rtlbd/bdrouter/apps/core/internal/pricing"
	"github.com/rtlbd/bdrouter/apps/core/internal/wallet"
)

// settleOne decides about one request of the worker's queues. Doing nothing means that the
// request comes back after its back-off. Missing evidence is never taken for missing usage:
// only the time that has passed ends the wait.
func (r *round) settleOne(ctx context.Context, c billing.Claim) error {
	if !c.Dispatched {
		return r.release(ctx, c, billing.Result{Outcome: billing.OutcomePlatformError}, nil)
	}
	e, err := r.fetch(ctx, c)
	if err != nil {
		if c.Queue == billing.QueueExpired && c.EvidenceOver && recordOnly(err) {
			return r.billing.StopLooking(ctx, c.RequestID) // nobody will be able to read this record
		}
		return nil
	}
	ended := e.State == aigateway.EvidenceTerminal
	if !ended && !c.EvidenceOver {
		return nil
	}
	versions, err := r.pinned(ctx, c)
	if err != nil {
		return err
	}
	if p := priced(versions, e, false); p != nil {
		return r.reported(ctx, c, e, *p)
	}

	expired := c.Queue == billing.QueueExpired
	if c.Rule == billing.RuleEstimateAllowed && (ended || !expired) {
		if p := estimate(versions, c, e); p != nil {
			return r.capture(ctx, c, *p, result(c, e))
		}
	}
	switch {
	case expired:
		return r.billing.StopLooking(ctx, c.RequestID)
	case c.Queue == billing.QueueOrphaned && !ended:
		return nil // nobody knows how the call ended: the sweeper closes it
	default:
		return r.release(ctx, c, result(c, e), estimate(versions, c, e))
	}
}

// sweepOne ends one overdue hold. Evidence gets a last chance. Whatever goes wrong with it, the
// hold ends: a customer's money must not stay blocked because the gateway is away.
func (r *round) sweepOne(ctx context.Context, c billing.Claim) error {
	if c.Dispatched && c.Rule != billing.RuleManualReview {
		closed, err := r.lastChance(ctx, c)
		if closed || errors.Is(err, wallet.ErrClosed) {
			return nil
		}
		if err != nil {
			r.alert("settlement_failed", "request_id", c.RequestID.String(), "queue", string(c.Queue), "error", err.Error())
		}
	}
	if err := r.billing.Expire(ctx, c.RequestID, lateEvidence); err != nil {
		return err
	}
	r.closes.WithLabelValues(string(wallet.Sweeper), "expired").Inc()
	r.alert("hold_expired", "request_id", c.RequestID.String(), "hold_micros", c.Quote.HoldMicros, "currency", c.Currency)
	return nil
}

// lastChance captures an overdue request whose usage the provider reported, and reports
// whether it did.
func (r *round) lastChance(ctx context.Context, c billing.Claim) (bool, error) {
	e, err := r.fetch(ctx, c)
	if err != nil {
		return false, nil // fetch has raised the alert
	}
	versions, err := r.pinned(ctx, c)
	if err != nil {
		return false, err
	}
	p := priced(versions, e, false)
	if p == nil {
		return false, nil
	}
	err = r.reported(ctx, c, e, *p)
	return err == nil && !aboveCap(c, *p), err
}

func (r *round) pinned(ctx context.Context, c billing.Claim) (pricing.Versions, error) {
	return r.prices.Pinned(ctx, c.Quote.ProviderPriceID, c.Quote.ModelPriceID, c.Quote.FXRateID)
}

// reported deals with usage that the provider has counted.
func (r *round) reported(ctx context.Context, c billing.Claim, e aigateway.Evidence, p billing.Priced) error {
	if !aboveCap(c, p) {
		return r.capture(ctx, c, p, result(c, e))
	}
	if err := r.billing.ReviewClaim(ctx, c, p.Usage); err != nil {
		return err
	}
	r.alert("usage_above_cap", "request_id", c.RequestID.String(), "output_tokens", p.Usage.OutputTokens, "output_cap", c.Quote.OutputCap)
	r.withdrawCap(ctx, c)
	return nil
}

// withdrawCap stops every route of a provider model that does not keep its output cap: the hold of the
// next request would be no upper bound. The request itself is decided already, so nobody looks at its
// evidence again: this also happens when the worker is about to stop.
func (r *round) withdrawCap(ctx context.Context, c billing.Claim) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), stopTimeout)
	defer cancel()
	stopped, err := r.catalog.WithdrawCap(ctx, c.ProviderModelID, catalog.OutputAboveCap)
	switch {
	case err != nil:
		r.alert("route_not_disabled", "request_id", c.RequestID.String(), "error", err.Error())
	case stopped:
		r.alert("route_stopped", "request_id", c.RequestID.String(), "provider_model_id", c.ProviderModelID.String(),
			"finding", string(catalog.OutputAboveCap))
	}
}

// aboveCap says that the count cannot be true for a provider that kept to the cap.
func aboveCap(c billing.Claim, p billing.Priced) bool {
	return p.Usage.OutputTokens > c.Quote.OutputCap
}

func (r *round) capture(ctx context.Context, c billing.Claim, p billing.Priced, result billing.Result) error {
	closed, err := r.billing.SettleClaim(ctx, c, p, result)
	if err != nil {
		return err
	}
	r.closes.WithLabelValues(string(wallet.Worker), "captured").Inc()
	if closed.Late {
		r.alert("late_capture", "request_id", c.RequestID.String(), "charge_micros", closed.ChargeMicros, "currency", closed.Currency)
	}
	if over := closed.OverageMicros(); over > 0 {
		r.alert("overage", "request_id", c.RequestID.String(), "hold_micros", closed.HoldMicros, "charge_micros", closed.ChargeMicros,
			"overage_micros", over, "balance_after_micros", closed.BalanceAfterMicros)
	}
	return nil
}

func (r *round) release(ctx context.Context, c billing.Claim, result billing.Result, absorbed *billing.Priced) error {
	if err := r.billing.ReleaseClaim(ctx, c, result, absorbed); err != nil {
		return err
	}
	r.closes.WithLabelValues(string(wallet.Worker), "released").Inc()
	if c.Dispatched {
		r.alert("uncharged_after_fault", "request_id", c.RequestID.String(), "termination_cause", string(c.Cause))
	}
	return nil
}

// priced returns the usage of a finished call with its price, or nil when the evidence has
// none that can be used: absent, zero or impossible counts, or counts of the other kind.
// Estimated selects counts of the gateway instead of those of the provider.
func priced(v pricing.Versions, e aigateway.Evidence, estimated bool) *billing.Priced {
	if e.State != aigateway.EvidenceTerminal || billing.Unknown(e.Usage) || e.Usage.Estimated != estimated {
		return nil
	}
	p, err := billing.Price(v, *e.Usage)
	if err != nil {
		return nil
	}
	p.Source = billing.SourceGatewayReported
	if estimated {
		p.Source = billing.SourceGatewayEstimated
	}
	return &p
}

// estimate returns the best estimate of the usage, or nil when there is none: the gateway's,
// or else Core's own from what the serving process left behind.
func estimate(v pricing.Versions, c billing.Claim, e aigateway.Evidence) *billing.Priced {
	if p := priced(v, e, true); p != nil {
		return p
	}
	if c.OutputEstimate == nil {
		return nil
	}
	p, err := billing.PriceEstimate(v, c.Quote, *c.OutputEstimate)
	if err != nil {
		return nil
	}
	return &p
}

// result completes what the serving process has stored with what the evidence says.
func result(c billing.Claim, e aigateway.Evidence) billing.Result {
	r := billing.Result{Outcome: outcome(c, e), UpstreamRetries: e.Retries}
	if c.Result.Served == (aigateway.ServedRoute{}) {
		r.Served = e.Served
	}
	if c.Result.UpstreamStatus == 0 {
		r.UpstreamStatus = e.UpstreamStatus
	}
	return r
}

func outcome(c billing.Claim, e aigateway.Evidence) billing.Outcome {
	if c.Result.Outcome != "" {
		return c.Result.Outcome
	}
	// Nothing was stored: Core crashed, or Phase 1 parked the request.
	switch c.Cause {
	case billing.CauseBackstopTimeout, billing.CauseIdleTimeout:
		return billing.OutcomeTimeout
	case billing.CauseConnectionLost:
		return billing.OutcomeGatewayError
	case billing.CauseShutdown:
		return billing.OutcomePlatformError
	}
	switch {
	case e.Succeeded, c.Queue == billing.QueueParked: // Phase 1 parks without a cause only after an answer
		return billing.OutcomeSuccess
	case e.State == aigateway.EvidenceTerminal:
		return billing.OutcomeUpstreamError
	default:
		return billing.OutcomePlatformError
	}
}
