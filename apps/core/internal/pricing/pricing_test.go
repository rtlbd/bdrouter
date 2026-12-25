package pricing

import (
	"encoding/json"
	"errors"
	"math/big"
	"math/rand/v2"
	"testing"

	"github.com/shopspring/decimal"

	"github.com/rtlbd/bdrouter/apps/core/internal/aigateway"
)

func num(s string) decimal.Decimal { return decimal.RequireFromString(s) }

// rates takes the five prices in the order of the price tables; "" is a missing price.
func rates(input, output, cachedRead, cachedWrite, perRequest string) Rates {
	optional := func(s string) decimal.NullDecimal {
		if s == "" {
			return decimal.NullDecimal{}
		}
		return decimal.NewNullDecimal(num(s))
	}
	return Rates{num(input), num(output), optional(cachedRead), optional(cachedWrite), optional(perRequest)}
}

// The worked examples of docs/BILLING_DESIGN.md section 4.
var (
	canonical = Versions{
		Provider: rates("2.00", "8.00", "", "", ""), List: rates("2.50", "10.00", "", "", ""), FXRate: num("125.0000"),
	}
	exampleB = Versions{
		Provider: rates("2.40", "12.00", "0.24", "3.00", ""), List: rates("3.00", "15.00", "0.30", "3.75", ""), FXRate: num("123.0000"),
	}
	exampleC = Versions{
		Provider: rates("0.15", "0.60", "", "", "0.0002"),
		List:     rates("0.15", "0.60", "", "", "0.0002").withMarkup(2000),
		FXRate:   num("123.0000"),
	}
)

func TestCharge(t *testing.T) {
	for name, test := range map[string]struct {
		versions       Versions
		usage          aigateway.Usage
		micros         int64
		provider, list string
	}{
		"canonical example": {canonical, aigateway.Usage{InputTokens: 1000, OutputTokens: 500}, 937_500, "0.006", "0.0075"},
		"B, cached tokens are disjoint classes": {
			exampleB, aigateway.Usage{InputTokens: 5200, CachedReadTokens: 4000, CachedWriteTokens: 800, OutputTokens: 640},
			1_845_000, "0.012", "0.015",
		},
		"C, mark-up, fee and rounding up": {
			exampleC, aigateway.Usage{InputTokens: 1234, OutputTokens: 567}, 107_055, "0.0007253", "0.00087036",
		},
		"D, usage above the hold":    {canonical, aigateway.Usage{InputTokens: 5000, OutputTokens: 4096}, 6_682_500, "0.042768", "0.05346"},
		"reasoning is inside output": {canonical, aigateway.Usage{InputTokens: 1000, OutputTokens: 500, ReasoningTokens: 400}, 937_500, "0.006", "0.0075"},
		"cached without a price":     {canonical, aigateway.Usage{InputTokens: 1000, CachedReadTokens: 900, OutputTokens: 500}, 937_500, "0.006", "0.0075"},
		"more cached than input":     {exampleB, aigateway.Usage{InputTokens: 10, CachedReadTokens: 20}, 738, "0.0000048", "0.000006"},
		"more cached than input, no price": {
			canonical, aigateway.Usage{InputTokens: 10, CachedReadTokens: 20, CachedWriteTokens: 30}, 3125, "0.00002", "0.000025",
		},
		"only cached reads have a price": {
			Versions{Provider: canonical.Provider, List: rates("3.00", "15.00", "0.30", "", ""), FXRate: num("123")},
			aigateway.Usage{InputTokens: 100, CachedReadTokens: 40, CachedWriteTokens: 30}, 23_616, "0.0002", "0.000192",
		},
		"one token costs over 0": {canonical, aigateway.Usage{InputTokens: 1}, 313, "0.000002", "0.0000025"},
		"a free model charges nothing": {
			Versions{Provider: canonical.Provider, FXRate: num("125")}, aigateway.Usage{InputTokens: 1000, OutputTokens: 500}, 0, "0.006", "0",
		},
	} {
		t.Run(name, func(t *testing.T) {
			c, err := test.versions.Charge(test.usage)
			if err != nil || c.Micros != test.micros || !c.ProviderCostUSD.Equal(num(test.provider)) || !c.ListPriceUSD.Equal(num(test.list)) {
				t.Errorf("got %d micros, provider cost %s, list price %s, error %v; want %d, %s, %s",
					c.Micros, c.ProviderCostUSD, c.ListPriceUSD, err, test.micros, test.provider, test.list)
			}
		})
	}
}

// TestChargeIsTheExactAmountRoundedUp compares random charges with exact fractions, and a
// hold with the charge of any usage that stays within the estimate and the cap.
func TestChargeIsTheExactAmountRoundedUp(t *testing.T) {
	random := rand.New(rand.NewPCG(1, 2))
	price := func(limit int64) decimal.Decimal { return decimal.New(random.Int64N(limit), -10) }
	for range 20_000 {
		v := Versions{FXRate: price(2_000_000_000_000)}
		v.List = Rates{Input: price(1e12), Output: price(1e12), PerRequest: decimal.NewNullDecimal(price(1e10))}
		v.List.CachedRead = decimal.NewNullDecimal(v.List.Input.Mul(num("0.1")))
		v.List.CachedWrite = decimal.NewNullDecimal(v.List.Input.Mul(num("1.25")))
		u := aigateway.Usage{InputTokens: random.Int64N(200_000), OutputTokens: random.Int64N(40_000)}
		u.CachedReadTokens = random.Int64N(u.InputTokens + 1)
		u.CachedWriteTokens = random.Int64N(u.InputTokens - u.CachedReadTokens + 1)

		exact := new(big.Rat)
		for _, class := range []struct {
			tokens int64
			rate   decimal.Decimal
		}{
			{u.InputTokens - u.CachedReadTokens - u.CachedWriteTokens, v.List.Input}, {u.CachedReadTokens, v.List.CachedRead.Decimal},
			{u.CachedWriteTokens, v.List.CachedWrite.Decimal}, {u.OutputTokens, v.List.Output}, {1_000_000, v.List.PerRequest.Decimal},
		} {
			exact.Add(exact, new(big.Rat).Mul(big.NewRat(class.tokens, 1), class.rate.Rat()))
		}
		exact.Mul(exact, v.FXRate.Rat()) // per million tokens in units is per token in micros
		up := new(big.Int).Add(exact.Num(), new(big.Int).Sub(exact.Denom(), big.NewInt(1)))
		want := up.Div(up, exact.Denom()).Int64()

		c, err := v.Charge(u)
		if err != nil || c.Micros != want {
			t.Fatalf("%+v at %+v: got %d, %v, want %d", u, v, c.Micros, err, want)
		}
		q, err := v.Quote(InputEstimate{NonASCIICodepoints: (u.InputTokens + 1) / 2}, u.OutputTokens, 0)
		if err != nil || q.HoldMicros < c.Micros {
			t.Fatalf("%+v at %+v: a hold of %d, %v, for a charge of %d", u, v, q.HoldMicros, err, c.Micros)
		}
	}
}

func TestQuote(t *testing.T) {
	for name, test := range map[string]struct {
		versions  Versions
		input     int64 // tokens
		outputCap int64
		hold      int64
	}{
		"canonical example":             {canonical, 1200, 4096, 5_769_750},
		"B, the cache write rate rules": {exampleB, 6000, 1000, 4_843_125},
		"C, mark-up and fee":            {exampleC, 1500, 4096, 446_746},
	} {
		t.Run(name, func(t *testing.T) {
			// One part has a fixed overhead; ASCII text makes up the rest.
			rest := test.input - overheadTokensPerPart
			estimate := InputEstimate{TextParts: 1, ASCIIBytes: rest * asciiBytesPerToken}
			q, err := test.versions.Quote(estimate, test.outputCap, 500)
			if err != nil || q.EstInputTokens != test.input || q.HoldMicros != test.hold {
				t.Errorf("got %d tokens, %d micros, error %v; want %d, %d", q.EstInputTokens, q.HoldMicros, err, test.input, test.hold)
			}
		})
	}
}

// Nothing keeps a cached amount below the one of other input: staff can enter any, and two that are swapped
// too. Whichever rate is the highest, the hold covers a prompt that is charged at it as a whole.
func TestTheChargeIsNeverAboveTheHold(t *testing.T) {
	const input, output = 8_010, 16
	for name, list := range map[string]Rates{
		"input": rates("10", "1", "1", "2", ""), "cached read": rates("1", "1", "10", "2", "0.01"), "cached write": rates("1", "1", "2", "10", ""),
		"cached read, the only one": rates("1", "1", "10", "", ""), "cached write, the only one": rates("1", "1", "", "10", ""),
	} {
		v := Versions{Provider: list, List: list, FXRate: num("125")}
		q, err := v.Quote(InputEstimate{TextParts: 1, ASCIIBytes: (input - overheadTokensPerPart) * asciiBytesPerToken}, output, 0)
		if err != nil || q.EstInputTokens != input || !q.InRate.Equal(num("10")) {
			t.Fatalf("%s: got %+v, %v", name, q, err)
		}
		highest := int64(0)
		for _, u := range []aigateway.Usage{{}, {CachedReadTokens: input}, {CachedWriteTokens: input}, {CachedReadTokens: input / 2, CachedWriteTokens: input / 2}} {
			u.InputTokens, u.OutputTokens, u.TotalTokens = input, output, input+output
			c, err := v.Charge(u)
			if err != nil || c.Micros > q.HoldMicros {
				t.Errorf("%s: a charge of %d micros, a hold of %d, %v for %+v", name, c.Micros, q.HoldMicros, err, u)
			}
			highest = max(highest, c.Micros)
		}
		if highest != q.HoldMicros {
			t.Errorf("%s: the hold %d is above the worst charge %d", name, q.HoldMicros, highest)
		}
	}
}

func TestAmountsOutOfRange(t *testing.T) {
	absurd := Versions{List: rates("99999999999999", "99999999999999", "", "", ""), FXRate: num("99999999")}
	if _, err := absurd.Charge(aigateway.Usage{InputTokens: 1 << 31}); !errors.Is(err, ErrOutOfRange) {
		t.Errorf("Charge: %v", err)
	}
	if _, err := absurd.Quote(InputEstimate{}, 1<<31, 500); !errors.Is(err, ErrOutOfRange) {
		t.Errorf("Quote: %v", err)
	}
}

func TestSnapshotFormat(t *testing.T) {
	var estimate InputEstimate
	estimate.Add("abcd")
	q, err := canonical.Quote(estimate, 4096, 500)
	if err != nil {
		t.Fatal(err)
	}
	got, err := json.Marshal(q)
	const none = "00000000-0000-0000-0000-000000000000"
	want := `{"provider_price_version_id":"` + none + `","model_price_version_id":"` + none + `","fx_rate_id":"` + none + `",` +
		`"fx_rate":"125","est_input_tokens":10,"estimate_inputs":{"ascii_bytes":4,"non_ascii_codepoints":0,"text_parts":1},` +
		`"output_cap":4096,"in_rate_usd_per_mtok":"2.5","out_rate_usd_per_mtok":"10","per_request_usd":"0","reservation_safety_bps":500}`
	if err != nil || string(got) != want {
		t.Errorf("got  %s\nwant %s\nerror %v", got, want, err)
	}
}

func TestAnomaly(t *testing.T) {
	for want, test := range map[string]struct {
		versions Versions
		usage    aigateway.Usage
	}{
		"":                            {exampleB, aigateway.Usage{InputTokens: 10, CachedReadTokens: 5, OutputTokens: 1, TotalTokens: 11}},
		"cached_tokens_exceed_input":  {exampleB, aigateway.Usage{InputTokens: 10, CachedReadTokens: 6, CachedWriteTokens: 5, TotalTokens: 10}},
		"cached_tokens_without_price": {canonical, aigateway.Usage{InputTokens: 10, CachedWriteTokens: 1, TotalTokens: 10}},
		"total_differs_from_sum":      {canonical, aigateway.Usage{InputTokens: 10, OutputTokens: 1, TotalTokens: 10}},
		"input_or_output_is_zero":     {canonical, aigateway.Usage{InputTokens: 10, TotalTokens: 10}},
	} {
		if got := test.versions.Anomaly(test.usage); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}
