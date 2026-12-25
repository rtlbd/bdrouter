// Package pricing computes holds, charges and provider costs from immutable price and
// exchange-rate versions. The formulas are those of docs/BILLING_DESIGN.md, sections 4
// and 5. All arithmetic is exact decimal arithmetic; a result is rounded once, at its end.
package pricing

import (
	"errors"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/rtlbd/bdrouter/apps/core/internal/aigateway"
)

// microDigits shifts between a unit and its millionths. Token prices are per million
// tokens and wallet amounts are in micros, so both use it.
const microDigits = 6

// bpsDigits shifts basis points to a factor: 10,000 bps = 1.
const bpsDigits = 4

// ErrOutOfRange says that an amount does not fit the wallet's integer type.
var ErrOutOfRange = errors.New("the amount is out of range")

// Rates holds the five price dimensions in USD: four per 1,000,000 tokens, one per
// request. An optional rate that is not valid does not exist for the model.
type Rates struct {
	Input       decimal.Decimal
	Output      decimal.Decimal
	CachedRead  decimal.NullDecimal
	CachedWrite decimal.NullDecimal
	PerRequest  decimal.NullDecimal
}

// Versions holds the price and exchange-rate versions that apply to one request.
type Versions struct {
	ProviderPriceID uuid.UUID
	ModelPriceID    uuid.UUID
	FXRateID        uuid.UUID

	Provider Rates           // what BDRouter pays
	List     Rates           // what the customer pays; for cost_plus, Provider with the mark-up
	FXRate   decimal.Decimal // wallet currency per USD, spread included
}

// Charge is the price of the usage of one request. The USD amounts are exact.
type Charge struct {
	Micros          int64
	ProviderCostUSD decimal.Decimal
	ListPriceUSD    decimal.Decimal
}

// Charge prices reported usage. The charge is rounded up to the next micro.
func (v Versions) Charge(u aigateway.Usage) (Charge, error) {
	c := Charge{ProviderCostUSD: v.Provider.cost(u), ListPriceUSD: v.List.cost(u)}
	var err error
	c.Micros, err = ceilMicros(c.ListPriceUSD.Mul(v.FXRate))
	return c, err
}

// cost is the common formula of provider cost and list price. The token classes are
// disjoint: input tokens are reported gross, so the cached ones are taken out first. A class
// without a rate does not exist for the model: its tokens stay in the gross count, which
// makes them ordinary input. They are neither free nor counted twice. See Anomaly.
func (r Rates) cost(u aigateway.Usage) decimal.Decimal {
	uncached, cached := u.InputTokens, decimal.Zero
	for _, class := range []struct {
		tokens int64
		rate   decimal.NullDecimal
	}{{u.CachedReadTokens, r.CachedRead}, {u.CachedWriteTokens, r.CachedWrite}} {
		if class.rate.Valid {
			uncached -= class.tokens
			cached = cached.Add(tokens(class.tokens, class.rate.Decimal))
		}
	}
	return tokens(max(0, uncached), r.Input).
		Add(cached).
		Add(tokens(u.OutputTokens, r.Output)).
		Shift(-microDigits).
		Add(r.PerRequest.Decimal) // zero when there is no such fee
}

func (r Rates) withMarkup(bps int64) Rates {
	factor := withBps(bps)
	optional := func(d decimal.NullDecimal) decimal.NullDecimal {
		d.Decimal = d.Decimal.Mul(factor)
		return d
	}
	return Rates{
		Input: r.Input.Mul(factor), Output: r.Output.Mul(factor),
		CachedRead: optional(r.CachedRead), CachedWrite: optional(r.CachedWrite), PerRequest: optional(r.PerRequest),
	}
}

// Anomaly names what is suspicious about reported usage, or returns "". Suspicious usage
// is priced all the same; the model needs a review (docs/BILLING_DESIGN.md, Q11).
func (v Versions) Anomaly(u aigateway.Usage) string {
	noReadPrice := !v.List.CachedRead.Valid || !v.Provider.CachedRead.Valid
	noWritePrice := !v.List.CachedWrite.Valid || !v.Provider.CachedWrite.Valid
	switch {
	case u.CachedReadTokens+u.CachedWriteTokens > u.InputTokens:
		return "cached_tokens_exceed_input"
	case u.CachedReadTokens > 0 && noReadPrice, u.CachedWriteTokens > 0 && noWritePrice:
		return "cached_tokens_without_price"
	case u.TotalTokens != u.InputTokens+u.OutputTokens:
		return "total_differs_from_sum"
	case u.InputTokens == 0 || u.OutputTokens == 0:
		// Every request has input, and hardly an answer has no output. More likely the
		// provider left the count out, and that part of the call is not charged.
		return "input_or_output_is_zero"
	default:
		return ""
	}
}

// Quote is the worst case of a request that is about to be admitted. Its JSON form is
// wallet_reservations.price_snapshot. It holds counts and prices, never content.
type Quote struct {
	ProviderPriceID uuid.UUID       `json:"provider_price_version_id"`
	ModelPriceID    uuid.UUID       `json:"model_price_version_id"`
	FXRateID        uuid.UUID       `json:"fx_rate_id"`
	FXRate          decimal.Decimal `json:"fx_rate"`
	EstInputTokens  int64           `json:"est_input_tokens"`
	EstimateInputs  InputEstimate   `json:"estimate_inputs"`
	OutputCap       int64           `json:"output_cap"`
	InRate          decimal.Decimal `json:"in_rate_usd_per_mtok"`
	OutRate         decimal.Decimal `json:"out_rate_usd_per_mtok"`
	PerRequestUSD   decimal.Decimal `json:"per_request_usd"`
	SafetyBps       int64           `json:"reservation_safety_bps"`

	HoldMicros int64 `json:"-"`
}

// Quote computes the hold for an estimated input and an output cap at the worst list rates.
func (v Versions) Quote(input InputEstimate, outputCap, safetyBps int64) (Quote, error) {
	q := Quote{
		ProviderPriceID: v.ProviderPriceID, ModelPriceID: v.ModelPriceID, FXRateID: v.FXRateID, FXRate: v.FXRate,
		EstInputTokens: input.Tokens(), EstimateInputs: input, OutputCap: outputCap,
		InRate: v.List.Input, OutRate: v.List.Output, PerRequestUSD: v.List.PerRequest.Decimal, SafetyBps: safetyBps,
	}
	// The whole prompt can be read from the cache or be written to it, and nothing keeps either price below
	// the one of other input.
	for _, rate := range []decimal.NullDecimal{v.List.CachedRead, v.List.CachedWrite} {
		if rate.Valid {
			q.InRate = decimal.Max(q.InRate, rate.Decimal)
		}
	}
	worst := tokens(q.EstInputTokens, q.InRate).Add(tokens(outputCap, q.OutRate)).Shift(-microDigits).Add(q.PerRequestUSD)
	var err error
	q.HoldMicros, err = ceilMicros(worst.Mul(v.FXRate).Mul(withBps(safetyBps)))
	return q, err
}

func tokens(count int64, rate decimal.Decimal) decimal.Decimal {
	return decimal.NewFromInt(count).Mul(rate)
}

func withBps(bps int64) decimal.Decimal {
	return decimal.NewFromInt(1).Add(decimal.New(bps, -bpsDigits))
}

// ceilMicros converts an amount to micros and rounds up. This is the one rounding.
func ceilMicros(amount decimal.Decimal) (int64, error) {
	micros := amount.Shift(microDigits).Ceil().BigInt()
	if !micros.IsInt64() {
		return 0, ErrOutOfRange
	}
	return micros.Int64(), nil
}
