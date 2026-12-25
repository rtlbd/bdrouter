package gatewaywatch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/shopspring/decimal"

	"github.com/rtlbd/bdrouter/apps/core/internal/aigateway"
	"github.com/rtlbd/bdrouter/apps/core/internal/billing"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/settings"
	"github.com/rtlbd/bdrouter/apps/core/internal/pricing"
)

// spendWindow is the time over which the cost of a provider is added up, anew in each round. So what
// arrives late counts too, and nothing has to be remembered.
const spendWindow = time.Hour

// spending is what a provider cost in the window, in USD. The parts are disjoint.
type spending struct {
	slug, gatewayName string

	recorded  decimal.Decimal // usage records: charged and absorbed
	unsettled decimal.Decimal // the worst case of requests whose cost is not recorded, or only by an estimate of Core
	platform  decimal.Decimal // the calls that Core made for itself
}

const recordedSpend = `
SELECT p.id, p.slug, p.gateway_provider_name, coalesce(c.cost, 0)::text
  FROM providers p
  LEFT JOIN (SELECT pm.provider_id, sum(u.provider_cost_usd + coalesce(u.absorbed_cost_usd, 0)) AS cost
               FROM usage_records u JOIN provider_models pm ON pm.id = u.provider_model_id
              WHERE u.created_at >= now() - $1::interval
              GROUP BY pm.provider_id) c ON c.provider_id = p.id
 ORDER BY p.slug`

// The requests of the window that were dispatched and whose cost nobody knows: it is not recorded, or only
// by an estimate of Core that nobody was charged. One with a live lease still runs. What runs away is among
// the others: output above the cap waits for a person, and without the records of the gateway everything
// with a lost answer waits. The release of a request does not end the doubt. The provider may bill all of it
// when the worker found no usage, and when the call ended by a timeout. So such a request stays until the
// window is over. One without a cause that ended as platform_error was never dispatched. What Core absorbed
// is in the recorded part. The ids contain the time of the request.
const unsettledRequests = `
SELECT pm.provider_id, h.price_snapshot::text,
       ARRAY(SELECT i.observed::text FROM reconciliation_items i
              WHERE i.subject_type = 'inference_request' AND i.subject_id = r.id::text AND i.code = $2 AND i.observed IS NOT NULL),
       coalesce(u.absorbed_cost_usd, 0)::text
  FROM inference_requests r
  JOIN wallet_reservations h ON h.request_id = r.id
  JOIN provider_models pm    ON pm.id = r.provider_model_id
  LEFT JOIN usage_records u  ON u.request_id = r.id AND u.request_id >= $1
 WHERE r.id >= $1
   AND (r.status = 'settling'
        OR r.status = 'in_flight' AND (h.lease_until IS NULL OR h.lease_until <= now())
        OR r.status = 'released' AND r.outcome = 'abandoned' AND (r.settle_rule IS NOT NULL OR r.evidence_until IS NOT NULL)
        OR r.status = 'released' AND r.outcome = 'timeout'
        OR r.status = 'released' AND h.closed_by = 'worker' AND (r.termination_cause IS NOT NULL OR r.outcome <> 'platform_error'))
   AND (u.request_id IS NULL OR u.usage_source = 'core_estimate' AND u.absorbed_cost_usd IS NOT NULL)`

type unsettledRequest struct {
	Provider uuid.UUID
	Snapshot string
	Reported []string // the usage of each finding that the provider counted more output than the cap
	Absorbed string   // USD, by the estimate of Core
}

// checkSpend compares what each provider cost in the last hour with the level that staff have set. It
// is the main guard against a cost that runs away, so what it cannot find out never keeps it from
// judging the rest. It stops nothing.
func (s *Service) checkSpend(ctx context.Context) error {
	now := time.Now()
	providers, level, open, err := s.readSpend(ctx, now.Add(-spendWindow))
	if err != nil {
		return err
	}
	unpriced := s.addUnsettled(ctx, providers, open)
	evidence := s.addPlatformCalls(ctx, providers, now)
	if ctx.Err() != nil {
		return nil // what is missing was cut off
	}
	if evidence != nil {
		s.raise(ctx, evidenceUnavailable, "", "error", evidence.Error())
	} else {
		s.alerts.clear(evidenceUnavailable, "")
	}
	for _, p := range providers {
		s.judge(ctx, *p, level, evidence == nil)
	}
	return unpriced
}

func (s *Service) judge(ctx context.Context, p spending, level decimal.Decimal, complete bool) {
	for part, usd := range map[string]decimal.Decimal{"recorded": p.recorded, "unsettled": p.unsettled, "platform": p.platform} {
		if part == "platform" && !complete {
			s.spent.DeleteLabelValues(p.slug, part) // not known is not zero
			continue
		}
		s.spent.WithLabelValues(p.slug, part).Set(usd.InexactFloat64())
	}
	sum := p.recorded.Add(p.unsettled).Add(p.platform)
	if !sum.GreaterThan(level) {
		s.alerts.clear(spendRate, p.slug)
		return
	}
	s.raise(ctx, spendRate, p.slug, "provider", p.slug, "usd", sum.String(), "level_usd", level.String(),
		"recorded_usd", p.recorded.String(), "unsettled_usd", p.unsettled.String(), "platform_usd", p.platform.String(),
		"platform_known", complete)
}

// readSpend reads what the database knows, at one moment: a request that is settled meanwhile must not
// be missing from both parts, nor be in both.
func (s *Service) readSpend(ctx context.Context, from time.Time) (providers map[uuid.UUID]*spending, level decimal.Decimal, open []unsettledRequest, err error) {
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	providers = map[uuid.UUID]*spending{}
	err = pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		micros, err := settings.SpendAlarm(ctx, tx)
		if err != nil {
			return err
		}
		level = decimal.New(micros, -6)
		var id uuid.UUID
		var p spending
		var cost string
		rows, err := tx.Query(ctx, recordedSpend, spendWindow)
		if err != nil {
			return err
		}
		if _, err := pgx.ForEachRow(rows, []any{&id, &p.slug, &p.gatewayName, &cost}, func() (err error) {
			row := p
			row.recorded, err = decimal.NewFromString(cost)
			providers[id] = &row
			return err
		}); err != nil {
			return err
		}
		if rows, err = tx.Query(ctx, unsettledRequests, firstID(from), string(billing.ItemUsageAboveCap)); err != nil {
			return err
		}
		open, err = pgx.CollectRows(rows, pgx.RowToStructByPos[unsettledRequest])
		return err
	})
	if err != nil {
		return nil, decimal.Decimal{}, nil, fmt.Errorf("read the cost of the providers: %w", err)
	}
	return providers, level, open, nil
}

// addUnsettled prices each request at the versions of its hold. The processes that customers can reach
// write the snapshots and findings, so one that cannot be read must not hide the others: it counts as
// nothing, and the error says how many there are.
func (s *Service) addUnsettled(ctx context.Context, providers map[uuid.UUID]*spending, open []unsettledRequest) error {
	type key struct{ provider, model, rate uuid.UUID }
	known := map[key]pricing.Versions{}
	var unpriced int
	var first error
	for _, r := range open {
		var q pricing.Quote
		err := json.Unmarshal([]byte(r.Snapshot), &q)
		k := key{q.ProviderPriceID, q.ModelPriceID, q.FXRateID}
		v, ok := known[k]
		if err == nil && !ok {
			if v, err = s.pinned(ctx, q); err == nil {
				known[k] = v
			} else if !errors.Is(err, pricing.ErrUnavailable) {
				return err // the database is away
			}
		}
		var absorbed decimal.Decimal
		if err == nil {
			absorbed, err = decimal.NewFromString(r.Absorbed)
		}
		if err != nil {
			if unpriced++; first == nil {
				first = err
			}
			continue
		}
		p := providers[r.Provider]
		p.unsettled = p.unsettled.Add(decimal.Max(decimal.Zero, costOf(v, q, r.Reported).Sub(absorbed)))
	}
	if unpriced > 0 {
		return fmt.Errorf("%d requests whose cost is not known cannot be priced, one of them: %w", unpriced, first)
	}
	return nil
}

func (s *Service) pinned(ctx context.Context, q pricing.Quote) (pricing.Versions, error) {
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	return s.prices.Pinned(ctx, q.ProviderPriceID, q.ModelPriceID, q.FXRateID)
}

// costOf returns what the provider counted, when a finding says so, and else the worst case of the hold.
// The edge and the worker can each have a finding; the larger one counts.
func costOf(v pricing.Versions, q pricing.Quote, findings []string) decimal.Decimal {
	var cost decimal.Decimal
	reported := false
	for _, finding := range findings {
		var u struct {
			Input       int64 `json:"input_tokens"`
			CachedRead  int64 `json:"cached_read_tokens"`
			CachedWrite int64 `json:"cached_write_tokens"`
			Output      int64 `json:"output_tokens"`
		}
		counted := json.Unmarshal([]byte(finding), &u) == nil
		usage := aigateway.Usage{InputTokens: u.Input, CachedReadTokens: u.CachedRead, CachedWriteTokens: u.CachedWrite, OutputTokens: u.Output}
		if counted && countable(usage) {
			reported = true
			cost = decimal.Max(cost, providerCost(v, usage))
		}
	}
	if reported {
		return cost
	}
	// As in the hold: the whole input can have been read from the cache or written to it, and either may
	// cost more.
	worst := aigateway.Usage{InputTokens: q.EstInputTokens, OutputTokens: q.OutputCap}
	read, written := worst, worst
	read.CachedReadTokens, written.CachedWriteTokens = q.EstInputTokens, q.EstInputTokens
	return decimal.Max(decimal.Zero, providerCost(v, worst), providerCost(v, read), providerCost(v, written))
}

func providerCost(v pricing.Versions, u aigateway.Usage) decimal.Decimal {
	c, _ := v.Charge(u) // the error is about the charge in micros, which nobody is charged here
	return c.ProviderCostUSD
}

// countable refuses counts that cannot be true. A negative one would hide the cost of other calls.
func countable(u aigateway.Usage) bool {
	return u.InputTokens >= 0 && u.CachedReadTokens >= 0 && u.CachedWriteTokens >= 0 && u.OutputTokens >= 0 &&
		u.InputTokens+u.OutputTokens > 0
}

// addPlatformCalls prices what Core asked for itself. These calls have no request and no usage record,
// only the records of the gateway. An error means that the sum is not known; then it stays zero.
func (s *Service) addPlatformCalls(ctx context.Context, providers map[uuid.UUID]*spending, now time.Time) error {
	ctx, cancel := context.WithTimeout(ctx, askTimeout)
	defer cancel()
	calls, err := s.gateway.ListEvidence(ctx, now.Add(-spendWindow), now,
		[]aigateway.Purpose{aigateway.PurposeProbe, aigateway.PurposeCanary, aigateway.PurposeDriftCheck})
	if err != nil {
		return err
	}
	var unpriced []string
	costs := map[string]decimal.Decimal{} // by the name of the provider in the gateway
	for _, c := range calls {
		u := c.Evidence.Usage
		if u == nil || *u == (aigateway.Usage{Estimated: u.Estimated}) {
			continue // no tokens: the call was refused, has failed, or still runs
		}
		cost, err := decimal.Zero, pricing.ErrUnavailable
		if countable(*u) {
			cost, err = s.prices.ProviderCost(ctx, c.Evidence.Served, c.StartedAt, *u)
		}
		switch {
		case errors.Is(err, pricing.ErrUnavailable):
			unpriced = append(unpriced, c.AttemptID.String())
		case err != nil:
			return err
		default:
			costs[c.Evidence.Served.Provider] = costs[c.Evidence.Served.Provider].Add(cost)
		}
	}
	for _, p := range providers {
		p.platform = costs[p.gatewayName]
	}
	if len(unpriced) > 0 {
		s.raise(ctx, callUnpriced, "", "calls", len(unpriced), "attempt_id", unpriced[0])
	} else {
		s.alerts.clear(callUnpriced, "")
	}
	return nil
}

// firstID is the smallest id that a request can have that began at the time.
func firstID(at time.Time) (id uuid.UUID) {
	ms := max(0, at.UnixMilli())
	for i := range 6 {
		id[i] = byte(ms >> (40 - 8*i)) // #nosec G115 -- the cast takes one byte after the other
	}
	return id
}
