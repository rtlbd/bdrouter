package billing

import (
	"errors"
	"fmt"
	"math"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/shopspring/decimal"

	"github.com/rtlbd/bdrouter/apps/core/internal/aigateway"
	"github.com/rtlbd/bdrouter/apps/core/internal/pricing"
	"github.com/rtlbd/bdrouter/apps/core/internal/wallet"
)

func TestTransient(t *testing.T) {
	for want, errs := range map[bool][]error{
		true: {
			errors.New("connection reset"),
			&pgconn.PgError{Code: "57P01"}, // the server is shutting down
			&pgconn.PgError{Code: "40P01"}, // deadlock
			&pgconn.PgError{Code: "53300"}, // too many connections
		},
		false: {
			wallet.ErrClosed, wallet.ErrNoAccount, errState, pricing.ErrOutOfRange, pricing.ErrUnavailable, ErrEstimateNotAllowed,
			&pgconn.PgError{Code: "42501"}, // no privilege
			&pgconn.PgError{Code: "23514"}, // a check constraint
		},
	} {
		for _, err := range errs {
			if got := Transient(fmt.Errorf("wrapped: %w", err)); got != want {
				t.Errorf("%v: got %v", err, got)
			}
		}
	}
}

func TestPriceEstimate(t *testing.T) {
	v := pricing.Versions{
		List:     pricing.Rates{Input: decimal.RequireFromString("2.50"), Output: decimal.RequireFromString("10")},
		Provider: pricing.Rates{Input: decimal.RequireFromString("2"), Output: decimal.RequireFromString("8")},
		FXRate:   decimal.RequireFromString("125"),
	}
	quote, err := v.Quote(pricing.InputEstimate{ASCIIBytes: 1192 * 3, TextParts: 1}, 4096, 500)
	if err != nil {
		t.Fatal(err)
	}
	for output, want := range map[int64]int64{0: 0, 100: 100, 4096: 4096, 1 << 40: 4096} { // never above the cap
		p, err := PriceEstimate(v, quote, output)
		if err != nil {
			t.Fatal(err)
		}
		if u := p.Usage; u.InputTokens != 1200 || u.OutputTokens != want || u.TotalTokens != 1200+want || !u.Estimated ||
			p.Source != SourceCoreEstimate || p.Estimation.UncappedMicros != p.Charge.Micros || p.Charge.Micros > quote.HoldMicros {
			t.Errorf("%d: got %+v", output, p)
		}
	}
	if _, err := PriceEstimate(v, quote, -1); !errors.Is(err, ErrUsage) {
		t.Errorf("a negative count: %v", err)
	}
}

func TestUnknown(t *testing.T) {
	for _, u := range []*aigateway.Usage{nil, {}, {InputTokens: 5, OutputTokens: 5}, {TotalTokens: 5}} {
		if !Unknown(u) {
			t.Errorf("%+v is known", u)
		}
	}
	if Unknown(&aigateway.Usage{InputTokens: 5, TotalTokens: 5}) {
		t.Error("counts are known")
	}
}

func TestPriceRefusesImpossibleCounts(t *testing.T) {
	for _, u := range []aigateway.Usage{
		{InputTokens: -1}, {OutputTokens: -1}, {CachedReadTokens: -1}, {CachedWriteTokens: -1}, {ReasoningTokens: -1},
		{TotalTokens: math.MaxInt32 + 1}, {InputTokens: math.MaxInt64},
	} {
		if _, err := Price(pricing.Versions{}, u); !errors.Is(err, ErrUsage) {
			t.Errorf("%+v: %v", u, err)
		}
	}
}
