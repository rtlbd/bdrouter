package billing

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/rtlbd/bdrouter/apps/core/internal/aigateway"
	"github.com/rtlbd/bdrouter/apps/core/internal/pricing"
	"github.com/rtlbd/bdrouter/apps/core/internal/wallet"
)

// ErrEstimateNotAllowed says that an estimate was about to be charged for a request that no
// success allows it for (docs/BILLING_DESIGN.md section 7.1).
var ErrEstimateNotAllowed = errors.New("an estimate must not be charged for this request")

// Source is where usage comes from (ADR-15). The database fixes the list.
type Source string

// The sources, from the best to the worst.
const (
	SourceProviderReported Source = "provider_reported" // in the answer
	SourceGatewayReported  Source = "gateway_reported"  // in evidence, counted by the provider
	SourceGatewayEstimated Source = "gateway_estimated" // counted by the gateway
	SourceCoreEstimate     Source = "core_estimate"     // upper bounds of Core
	SourceNone             Source = "none"
)

// Estimation is usage_records.estimation_detail: how an estimate was made. Counts and names
// only, never content.
type Estimation struct {
	Method         EstimationMethod `json:"method"`
	Fields         []string         `json:"fields"`                 // the counts that are estimated, as column names
	UncappedMicros int64            `json:"uncapped_charge_micros"` // the price before the limit of the hold
}

// EstimationMethod names a way to estimate.
type EstimationMethod string

// The methods.
const (
	MethodGatewayTokenizer EstimationMethod = "gateway_tokenizer"
	MethodCoreUpperBound   EstimationMethod = "core_upper_bound"
)

// PriceEstimate prices Core's own estimate: the input estimate of the reservation and an upper
// bound of the output that Core received, at most the output cap. The result has the source
// core_estimate and its Estimation. It refuses a negative count.
func PriceEstimate(v pricing.Versions, q pricing.Quote, outputTokens int64) (Priced, error) {
	if outputTokens < 0 {
		return Priced{}, ErrUsage
	}
	output := min(outputTokens, q.OutputCap)
	p, err := Price(v, aigateway.Usage{
		InputTokens: q.EstInputTokens, OutputTokens: output, TotalTokens: q.EstInputTokens + output, Estimated: true,
	})
	p.Source = SourceCoreEstimate
	p.Estimation = &Estimation{
		Method: MethodCoreUpperBound, Fields: []string{"input_tokens", "output_tokens"}, UncappedMicros: p.Charge.Micros,
	}
	return p, err
}

// SettleEstimate captures an estimate inline, limited to the hold. It exists for one case: a
// stream that the gateway ended for silence and whose billed usage the gateway has marked as
// its own estimate. Any other usage is refused with ErrEstimateNotAllowed. It returns
// wallet.ErrClosed as Settle does.
func (b *Billing) SettleEstimate(ctx context.Context, requestID uuid.UUID, p Priced, r Result) (wallet.Closed, error) {
	if !p.Usage.Estimated || p.Source == SourceCoreEstimate {
		return wallet.Closed{}, ErrEstimateNotAllowed
	}
	return b.settleInline(ctx, requestID, p, r)
}

// RenewLease keeps the hold of a running request in the hands of this process for the length
// from now on. It returns wallet.ErrClosed when the hold is no longer open or no longer its own.
func (b *Billing) RenewLease(ctx context.Context, requestID uuid.UUID, length time.Duration) error {
	attempt, cancel := detached(ctx)
	defer cancel()
	return wallet.RenewLease(attempt, b.pool, requestID, b.instance, length)
}

// Rule is what deferred settlement may do with a request. The database fixes the list.
type Rule string

// The rules. A request without one is treated as RuleProviderUsageOnly: that is what a crash
// leaves behind.
const (
	// RuleEstimateAllowed: the model answered, and its usage is missing or impossible. Evidence
	// comes first, then an estimate, never above the hold.
	RuleEstimateAllowed Rule = "estimate_allowed"
	// RuleProviderUsageOnly: Core did not see how the call ended. Only usage that the provider
	// reported is charged.
	RuleProviderUsageOnly Rule = "provider_usage_only"
	// RuleManualReview: the reported output is above the cap that Core sent. Nothing is captured
	// without a person; the hold ends by its expiry.
	RuleManualReview Rule = "manual_review"
)

// Deferral hands a dispatched request over to the worker.
type Deferral struct {
	Rule Rule
	// Cause is required for RuleProviderUsageOnly and empty for the other rules.
	Cause Cause
	// Result is what is known now. Its Outcome is kept as the pending outcome and becomes the
	// outcome if the request is captured.
	Result Result
	// OutputEstimate is the upper bound of the output that Core received. RuleEstimateAllowed
	// needs it; for the other rules it documents the absorbed cost.
	OutputEstimate int64
	// Grace is how long the worker waits for evidence, from now on by the database clock.
	Grace time.Duration
	// Reported is the usage that RuleManualReview is about. It is kept in the item.
	Reported *aigateway.Usage
}

// Defer parks a dispatched request with its rule. The hold stays in place. For
// RuleManualReview the same transaction opens a critical item. A repeated call, after an answer
// of the database was lost, succeeds. It returns wallet.ErrClosed when the request is no longer
// this process's to park: its lease had lapsed and the worker has dealt with it.
func (b *Billing) Defer(ctx context.Context, requestID uuid.UUID, d Deferral) error {
	if (d.Rule == RuleProviderUsageOnly) != (d.Cause != "") {
		return fmt.Errorf("defer the request: the rule %q does not go with the cause %q", d.Rule, d.Cause)
	}
	answerLost := false
	return retry(ctx, func(ctx context.Context) error {
		err := pgx.BeginFunc(ctx, b.pool, func(tx pgx.Tx) error {
			return b.park(ctx, tx, requestID, d)
		})
		if errors.Is(err, wallet.ErrClosed) && answerLost {
			return nil // the lost try has parked it, and the worker was quick
		}
		answerLost = answerLost || err != nil
		return err
	})
}

func (b *Billing) park(ctx context.Context, tx pgx.Tx, requestID uuid.UUID, d Deferral) error {
	r := d.Result
	var outputCap *int64
	err := tx.QueryRow(ctx, `
		UPDATE inference_requests
		   SET status = 'settling', settle_rule = $2, termination_cause = nullif($3, ''), pending_outcome = nullif($4, ''),
		       output_estimate = $5, evidence_until = now() + $6::interval, settle_after = `+firstLookup("$2")+`,
		       http_status = nullif($7, 0), error_type = nullif($8, ''), error_code = nullif($9, ''),
		       fault_domain = nullif($10, ''), upstream_status = nullif($11, 0),
		       served_provider = nullif($12, ''), served_model = nullif($13, ''), ttfb_ms = nullif($14, 0),
		       duration_ms = `+sinceStart+`
		 WHERE id = $1 AND status = 'in_flight'
		RETURNING output_cap`,
		requestID, string(d.Rule), string(d.Cause), string(r.Outcome), min(d.OutputEstimate, math.MaxInt32), d.Grace,
		r.HTTPStatus, r.ErrorType, r.ErrorCode, string(r.FaultDomain), r.UpstreamStatus,
		storable(r.Served.Provider), storable(r.Served.Model), millis(r.FirstByte)).Scan(&outputCap)
	if errors.Is(err, pgx.ErrNoRows) {
		return parkedBefore(ctx, tx, requestID, d.Rule)
	}
	if err != nil {
		return fmt.Errorf("defer the request: %w", err)
	}
	if d.Rule != RuleManualReview {
		return nil
	}
	return AddItem(ctx, tx, aboveCap(requestID, outputCap, d.Reported))
}

// firstLookup is the settle_after of a request that is parked now. One for manual review is
// nobody's to claim; it names the time at which its hold ends.
func firstLookup(rule string) string {
	return `CASE ` + rule + ` WHEN 'manual_review'
		            THEN (SELECT expires_at FROM wallet_reservations WHERE request_id = inference_requests.id)
		            ELSE now() END`
}

func parkedBefore(ctx context.Context, tx pgx.Tx, requestID uuid.UUID, rule Rule) error {
	var parked bool
	err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT FROM inference_requests WHERE id = $1 AND status = 'settling' AND settle_rule = $2)",
		requestID, string(rule)).Scan(&parked)
	if err == nil && !parked {
		err = wallet.ErrClosed
	}
	return err
}

// aboveCap is the item about a provider that reports more output than Core allowed.
func aboveCap(requestID uuid.UUID, outputCap *int64, reported *aigateway.Usage) Item {
	i := Item{
		Code: ItemUsageAboveCap, SubjectType: SubjectRequest, SubjectID: requestID.String(), Severity: SeverityCritical,
		Expected: map[string]any{"output_cap": outputCap},
	}
	if u := reported; u != nil {
		i.Observed = map[string]any{
			"input_tokens": u.InputTokens, "cached_read_tokens": u.CachedReadTokens, "cached_write_tokens": u.CachedWriteTokens,
			"output_tokens": u.OutputTokens, "reasoning_tokens": u.ReasoningTokens, "total_tokens": u.TotalTokens,
		}
	}
	return i
}

// Queue is one kind of work of the background jobs.
type Queue string

// The queues.
const (
	// QueueParked: status settling, settle_after has come, the rule is not manual review.
	QueueParked Queue = "parked"
	// QueueOrphaned: reserved or in flight, held, and the lease has lapsed.
	QueueOrphaned Queue = "orphaned"
	// QueueExpired: released, hold expired, settle_after has come: evidence may arrive late.
	QueueExpired Queue = "expired"
	// QueueOverdue: any open request whose hold is past expires_at without a live lease. This
	// queue belongs to the sweeper and does not look at settle_after.
	QueueOverdue Queue = "overdue"
)

// Claim is a request that one worker has taken for a while. All its times are judged by the
// database clock at the moment of the claim.
type Claim struct {
	RequestID       uuid.UUID
	AttemptID       uuid.UUID
	ProviderModelID uuid.UUID
	GatewayInstance string
	Queue           Queue

	// Dispatched is false when Core stopped between reservation and dispatch. No provider has
	// seen such a request, so there is no evidence to look for.
	Dispatched bool
	Rule       Rule   // never empty: a missing one is RuleProviderUsageOnly
	Cause      Cause  // empty after a success and after a crash
	Result     Result // as Defer stored it; the zero value after a crash
	Attempts   int    // lookups so far, this one included

	Quote    pricing.Quote // the price snapshot; its HoldMicros is the amount of the hold now
	Currency string
	// OutputEstimate is nil when the serving process left none. Without it Core cannot make an
	// estimate of its own.
	OutputEstimate *int64

	// EvidenceOver: evidence_until has passed, or an open hold is overdue. In QueueExpired, where
	// every hold is, only the time that Expire has set counts.
	EvidenceOver bool
	Overdue      bool // the hold is past expires_at
}

// queueSQL says which rows r (request) and h (hold) make up a queue, which of them are due, in
// which order they are served, and since when each of them has been waiting.
type queueSQL struct{ member, due, order, since string }

// lapsed is true for a hold without a live lease.
const lapsed = "(h.lease_until IS NULL OR h.lease_until <= now())"

var queues = map[Queue]queueSQL{
	QueueParked: {
		member: "r.status = 'settling' AND r.settle_rule IS DISTINCT FROM 'manual_review' AND h.status = 'held'",
		due:    "r.settle_after <= now()",
		order:  "r.settle_after",
		since:  "r.started_at",
	},
	QueueOrphaned: {
		member: "r.status IN ('reserved', 'in_flight') AND h.status = 'held' AND " + lapsed,
		due:    "(r.settle_after IS NULL OR r.settle_after <= now())",
		order:  "h.lease_until",
		since:  "coalesce(h.lease_until, r.started_at)",
	},
	QueueExpired: {
		member: "r.status = 'released' AND r.settle_after IS NOT NULL AND h.status = 'expired'",
		due:    "r.settle_after <= now()",
		order:  "r.settle_after",
		since:  "h.closed_at",
	},
	QueueOverdue: {
		member: "r.status IN ('reserved', 'in_flight', 'settling') AND h.status = 'held' AND h.expires_at <= now() AND " + lapsed,
		due:    "true",
		// A claim moves settle_after, so a row that cannot be closed does not block the others.
		order: "greatest(h.expires_at, r.settle_after)",
		since: "h.expires_at",
	},
}

const fromQueue = " FROM inference_requests r JOIN wallet_reservations h ON h.request_id = r.id WHERE "

// Claim takes up to limit requests of a queue, the oldest first. It is one short transaction
// that moves settle_after by a back-off, counts the attempt and commits, and it skips rows
// that another worker holds. A worker that dies loses nothing: the rows come back.
func (b *Billing) Claim(ctx context.Context, queue Queue, limit int) ([]Claim, error) {
	attempt, cancel := detached(ctx)
	defer cancel()
	q := queues[queue]
	rows, err := b.pool.Query(attempt, `
		WITH due AS (
		    SELECT r.id`+fromQueue+q.member+" AND "+q.due+" ORDER BY "+q.order+`
		     LIMIT $1 FOR UPDATE OF r SKIP LOCKED
		)
		UPDATE inference_requests r
		   SET settle_attempts = r.settle_attempts + 1,
		       -- 5 seconds, twice as long each time, at most 5 minutes
		       settle_after = now() + interval '5 seconds' * least(60, power(2, least(r.settle_attempts, 6)))
		  FROM due JOIN wallet_reservations h ON h.request_id = due.id
		 WHERE r.id = due.id
		RETURNING r.id, r.attempt_id, r.provider_model_id, coalesce(r.gateway_instance, ''), r.status <> 'reserved',
		          coalesce(r.settle_rule, 'provider_usage_only'), coalesce(r.termination_cause, ''), r.settle_attempts,
		          coalesce(r.pending_outcome, ''), coalesce(r.http_status, 0), coalesce(r.error_type, ''),
		          coalesce(r.error_code, ''), coalesce(r.fault_domain, ''), coalesce(r.upstream_status, 0),
		          coalesce(r.served_provider, ''), coalesce(r.served_model, ''), coalesce(r.ttfb_ms, 0),
		          h.price_snapshot, h.amount_micros, (SELECT currency FROM wallets WHERE id = h.wallet_id), r.output_estimate,
		          CASE h.status WHEN 'held' THEN coalesce(r.evidence_until <= now(), false) OR h.expires_at <= now()
		                        ELSE coalesce(r.evidence_until <= now(), true) END,
		          h.expires_at <= now()`, limit)
	if err != nil {
		return nil, fmt.Errorf("claim %s requests: %w", queue, err)
	}
	claims, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Claim, error) {
		c := Claim{Queue: queue}
		r := &c.Result
		var firstByteMillis int64
		err := row.Scan(&c.RequestID, &c.AttemptID, &c.ProviderModelID, &c.GatewayInstance, &c.Dispatched, &c.Rule, &c.Cause, &c.Attempts,
			&r.Outcome, &r.HTTPStatus, &r.ErrorType, &r.ErrorCode, &r.FaultDomain, &r.UpstreamStatus,
			&r.Served.Provider, &r.Served.Model, &firstByteMillis,
			&c.Quote, &c.Quote.HoldMicros, &c.Currency, &c.OutputEstimate, &c.EvidenceOver, &c.Overdue)
		r.FirstByte = time.Duration(firstByteMillis) * time.Millisecond
		return c, err
	})
	if err != nil {
		return nil, fmt.Errorf("claim %s requests: %w", queue, err)
	}
	return claims, nil
}

// Backlog returns how many requests are in a queue, due or not, and how long the oldest one
// has been waiting.
func (b *Billing) Backlog(ctx context.Context, queue Queue) (int64, time.Duration, error) {
	attempt, cancel := detached(ctx)
	defer cancel()
	q := queues[queue]
	var count int64
	var seconds float64
	err := b.pool.QueryRow(attempt,
		"SELECT count(*), coalesce(extract(epoch FROM now() - min("+q.since+")), 0)::float8"+fromQueue+q.member).Scan(&count, &seconds)
	if err != nil {
		return 0, 0, fmt.Errorf("measure the %s requests: %w", queue, err)
	}
	return count, time.Duration(seconds * float64(time.Second)), nil
}

// SettleClaim captures a claimed request as the worker, also when its hold has expired in the
// meantime. The usage has the source gateway_reported, gateway_estimated or core_estimate; an
// estimate is limited to the hold and refused with ErrEstimateNotAllowed unless the stored rule
// allows it. A late capture opens an item. It returns wallet.ErrClosed when another actor was
// faster.
func (b *Billing) SettleClaim(ctx context.Context, c Claim, p Priced, r Result) (wallet.Closed, error) {
	if p.Source == "" && !p.Usage.Estimated {
		p.Source = SourceGatewayReported // the answer itself never reaches the worker
	}
	return b.close(ctx, func(ctx context.Context, tx pgx.Tx) (wallet.Closed, error) {
		closed, err := capture(ctx, tx, c.RequestID, p, wallet.Worker)
		if err != nil {
			return wallet.Closed{}, err
		}
		from := []string{"in_flight", "settling"}
		if closed.Late {
			from = []string{"released"}
		}
		rule, err := takeOver(ctx, tx, c.RequestID, from)
		if err != nil {
			return wallet.Closed{}, err
		}
		if p.estimated() && rule != RuleEstimateAllowed {
			return wallet.Closed{}, ErrEstimateNotAllowed
		}
		if err := closeRequest(ctx, tx, c.RequestID, "settled", from, wallet.Worker, r); err != nil {
			return wallet.Closed{}, err
		}
		if closed.Late {
			err := AddItem(ctx, tx, Item{
				Code: ItemLateCapture, SubjectType: SubjectRequest, SubjectID: c.RequestID.String(), Severity: SeverityInfo,
				Expected:    map[string]any{"charge_micros": 0, "hold_micros": closed.HoldMicros},
				Observed:    map[string]any{"charge_micros": closed.ChargeMicros, "usage_source": p.Source},
				DeltaMicros: &closed.ChargeMicros, Currency: closed.Currency,
			})
			if err != nil {
				return wallet.Closed{}, err
			}
		}
		return closed, AddEvent(ctx, tx, TopicSettled, c.RequestID)
	})
}

// ReleaseClaim closes a claimed request without a charge, as the worker. What the provider
// probably bills goes into absorbed. It opens an item unless nothing was dispatched. It returns
// wallet.ErrClosed when the hold is not held, an expired one stays expired, and when the serving
// process has gone on with the request after the claim: it may have dispatched it, or parked it
// with the permission to charge an estimate, which this claim does not know.
func (b *Billing) ReleaseClaim(ctx context.Context, c Claim, r Result, absorbed *Priced) error {
	from := []string{"in_flight", "settling"}
	switch {
	case !c.Dispatched:
		from = []string{"reserved"}
	case c.Queue == QueueOrphaned:
		from = []string{"in_flight"}
	}
	_, err := b.close(ctx, func(ctx context.Context, tx pgx.Tx) (wallet.Closed, error) {
		closed, err := release(ctx, tx, c.RequestID, absorbed, wallet.Worker)
		if err != nil {
			return wallet.Closed{}, err
		}
		if _, err := takeOver(ctx, tx, c.RequestID, from); err != nil {
			return wallet.Closed{}, err
		}
		if err := closeRequest(ctx, tx, c.RequestID, "released", from, wallet.Worker, r); err != nil {
			return wallet.Closed{}, err
		}
		if c.Dispatched {
			observed := map[string]any{"hold_micros": closed.HoldMicros, "termination_cause": c.Cause, "settle_rule": c.Rule}
			if absorbed != nil {
				observed["absorbed_cost_usd"] = absorbed.Charge.ProviderCostUSD
			}
			err := AddItem(ctx, tx, Item{
				Code: ItemUncharged, SubjectType: SubjectRequest, SubjectID: c.RequestID.String(), Severity: SeverityWarning,
				Observed: observed,
			})
			if err != nil {
				return wallet.Closed{}, err
			}
		}
		return closed, AddEvent(ctx, tx, TopicReleased, c.RequestID)
	})
	return err
}

// takeOver locks the request row and checks that the worker may still close it: the status is
// one of the given ones, the serving process has not come back to life, and no person has to
// decide. Otherwise it returns wallet.ErrClosed. It runs just before the request row changes,
// so the lock order stays, and returns the rule as it is now, not as it was at the claim.
func takeOver(ctx context.Context, tx pgx.Tx, requestID uuid.UUID, from []string) (Rule, error) {
	var rule Rule
	err := tx.QueryRow(ctx, `
		SELECT coalesce(r.settle_rule, 'provider_usage_only')
		  FROM inference_requests r
		 WHERE r.id = $1 AND r.status = ANY ($2)
		   AND r.settle_rule IS DISTINCT FROM 'manual_review'
		   AND NOT (r.status IN ('reserved', 'in_flight')
		            AND EXISTS (SELECT FROM wallet_reservations h WHERE h.request_id = r.id AND NOT `+lapsed+`))
		   FOR NO KEY UPDATE OF r`, requestID, from).Scan(&rule)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", wallet.ErrClosed
	}
	if err != nil {
		return "", fmt.Errorf("take the request over: %w", err)
	}
	return rule, nil
}

// ReviewClaim takes a claimed request away from the worker, because its evidence reports more
// output than the cap that Core sent. The rule becomes RuleManualReview, a critical item is
// opened, and the hold ends by its expiry; when it has expired already, the search for evidence
// ends. It returns wallet.ErrClosed when another actor was faster.
func (b *Billing) ReviewClaim(ctx context.Context, c Claim, reported aigateway.Usage) error {
	_, err := b.close(ctx, func(ctx context.Context, tx pgx.Tx) (wallet.Closed, error) {
		if _, err := takeOver(ctx, tx, c.RequestID, []string{"in_flight", "settling", "released"}); err != nil {
			return wallet.Closed{}, err
		}
		tag, err := tx.Exec(ctx, `
			UPDATE inference_requests
			   SET settle_rule = 'manual_review',
			       status = CASE status WHEN 'released' THEN status ELSE 'settling' END,
			       settle_after = CASE WHEN status <> 'released' THEN `+firstLookup("'manual_review'")+` END
			 WHERE id = $1 AND (status <> 'released' OR settle_after IS NOT NULL)`, c.RequestID)
		if err != nil {
			return wallet.Closed{}, fmt.Errorf("hand the request over for review: %w", err)
		}
		if tag.RowsAffected() == 0 { // released with knowledge, not expired
			return wallet.Closed{}, wallet.ErrClosed
		}
		return wallet.Closed{}, AddItem(ctx, tx, aboveCap(c.RequestID, &c.Quote.OutputCap, &reported))
	})
	return err
}

// Expire closes an overdue hold as the sweeper: the request becomes released with the outcome
// abandoned, and an item is opened. Unless the rule is RuleManualReview or nothing was
// dispatched, the worker goes on looking for evidence for the time lookFor. It returns
// wallet.ErrClosed when the hold is no longer held or no longer overdue.
func (b *Billing) Expire(ctx context.Context, requestID uuid.UUID, lookFor time.Duration) error {
	_, err := b.close(ctx, func(ctx context.Context, tx pgx.Tx) (wallet.Closed, error) {
		closed, err := wallet.Expire(ctx, tx, requestID)
		if err != nil {
			return wallet.Closed{}, err
		}
		const nothingToFind = "(status = 'reserved' OR settle_rule IS NOT DISTINCT FROM 'manual_review')"
		tag, err := tx.Exec(ctx, `
			UPDATE inference_requests
			   SET status = 'released', outcome = 'abandoned', completed_at = now(),
			       settle_after = CASE WHEN NOT `+nothingToFind+` THEN now() END,
			       evidence_until = CASE WHEN `+nothingToFind+` THEN evidence_until ELSE now() + $2::interval END
			 WHERE id = $1 AND status IN ('reserved', 'in_flight', 'settling')`, requestID, lookFor)
		if err := changedOne(tag, err, "close the request"); err != nil {
			return wallet.Closed{}, err
		}
		err = AddItem(ctx, tx, Item{
			Code: ItemHoldExpired, SubjectType: SubjectRequest, SubjectID: requestID.String(), Severity: SeverityWarning,
			Observed: map[string]any{"hold_micros": closed.HoldMicros},
		})
		if err != nil {
			return wallet.Closed{}, err
		}
		return closed, AddEvent(ctx, tx, TopicReleased, requestID)
	})
	return err
}

// StopLooking ends the search for late evidence of a request whose hold has expired. It does
// nothing when the search has ended already.
func (b *Billing) StopLooking(ctx context.Context, requestID uuid.UUID) error {
	return retry(ctx, func(ctx context.Context) error {
		_, err := b.pool.Exec(ctx, "UPDATE inference_requests SET settle_after = NULL WHERE id = $1 AND status = 'released'", requestID)
		if err != nil {
			return fmt.Errorf("stop looking for evidence: %w", err)
		}
		return nil
	})
}
