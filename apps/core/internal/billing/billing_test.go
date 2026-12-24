package billing

import (
	"errors"
	"fmt"
	"math"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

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
			wallet.ErrClosed, errState, pricing.ErrOutOfRange,
			&pgconn.PgError{Code: "42501"}, // no privilege
			&pgconn.PgError{Code: "23514"}, // a check constraint
		},
	} {
		for _, err := range errs {
			if got := transient(fmt.Errorf("wrapped: %w", err)); got != want {
				t.Errorf("%v: got %v", err, got)
			}
		}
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
