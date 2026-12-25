package pricebook

import (
	"bytes"
	"encoding/json"

	"github.com/shopspring/decimal"
)

// terms are the values of a version, with the names that they have in the Admin API. Decimal numbers
// are text in JSON and exact here.
type terms interface {
	// measured returns the values that the guard rail compares, and nil for an amount that the version
	// does not have. Two versions with the same mode have the same number of them.
	measured() []*decimal.Decimal
	mode() string
}

type amounts struct {
	Input       *decimal.Decimal `json:"input_usd_per_mtok"`
	Output      *decimal.Decimal `json:"output_usd_per_mtok"`
	CachedRead  *decimal.Decimal `json:"cached_read_usd_per_mtok"`
	CachedWrite *decimal.Decimal `json:"cached_write_usd_per_mtok"`
	PerRequest  *decimal.Decimal `json:"per_request_usd"`
}

func (a amounts) all() []*decimal.Decimal {
	return []*decimal.Decimal{a.Input, a.Output, a.CachedRead, a.CachedWrite, a.PerRequest}
}

// providerTerms are what a provider charges for one of its models.
type providerTerms struct {
	amounts
	Source string `json:"source"`
}

func (t providerTerms) measured() []*decimal.Decimal { return t.all() }
func (t providerTerms) mode() string                 { return "" }

const (
	fixed    = "fixed"
	costPlus = "cost_plus"
)

// modelTerms are the list price of a model: amounts with fixed, a mark-up with cost_plus.
type modelTerms struct {
	PricingMode string `json:"pricing_mode"`
	MarkupBps   *int64 `json:"markup_bps"`
	amounts
}

func (t modelTerms) measured() []*decimal.Decimal {
	if t.PricingMode == costPlus {
		factor := t.factor()
		return []*decimal.Decimal{&factor}
	}
	return t.all()
}

func (t modelTerms) mode() string { return t.PricingMode }

// factor is what the provider price is multiplied with, in hundredths of a percent.
func (t modelTerms) factor() decimal.Decimal { return withBps(*t.MarkupBps) }

// rateTerms are the exchange rate: what customers are charged at is the market rate and a spread.
type rateTerms struct {
	Base      string          `json:"base_currency"`
	Quote     string          `json:"quote_currency"`
	MidRate   decimal.Decimal `json:"mid_rate"`
	SpreadBps int64           `json:"spread_bps"`
	Rate      decimal.Decimal `json:"rate"`
	Source    string          `json:"source"`
}

// measured has the market rate too. Otherwise somebody could raise it, lower the spread and hide both.
func (t rateTerms) measured() []*decimal.Decimal { return []*decimal.Decimal{&t.MidRate, &t.Rate} }
func (t rateTerms) mode() string                 { return "" }

// whole is 100 % in hundredths of a percent.
const whole = 10_000

func withBps(bps int64) decimal.Decimal { return decimal.NewFromInt(whole + bps) }

// decode reads the terms of one kind. A field that this version does not know must not be dropped in
// silence.
func decode[T terms](raw []byte) (terms, error) {
	var t T
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	err := decoder.Decode(&t)
	return t, err
}
