//go:build e2e

package billing

import (
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/rtlbd/bdrouter/apps/core/internal/aigateway"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/database"
	"github.com/rtlbd/bdrouter/apps/core/internal/pricing"
	"github.com/rtlbd/bdrouter/apps/core/internal/wallet"
)

// TestReplayOfServedRequests closes requests again that Core has served and closed.
// tests/e2e starts it, and compares the database before and after.
func TestReplayOfServedRequests(t *testing.T) {
	pool, err := database.OpenPool(t.Context(), config.Database{Secret: config.NewSecret(os.Getenv("E2E_DATABASE_URL")), Role: config.RoleApp})
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	b := New(pool)
	p := Priced{
		Usage:  aigateway.Usage{InputTokens: 1000, OutputTokens: 500, TotalTokens: 1500},
		Charge: pricing.Charge{Micros: 937_500},
	}
	for id := range strings.SplitSeq(os.Getenv("E2E_REQUEST_IDS"), ",") {
		request, err := uuid.Parse(id)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := b.Settle(t.Context(), request, p, Result{Outcome: OutcomeSuccess, HTTPStatus: 200}); !errors.Is(err, wallet.ErrClosed) {
			t.Errorf("second settlement of %s: %v", id, err)
		}
		if err := b.Release(t.Context(), request, Result{Outcome: OutcomeUpstreamError}, nil); !errors.Is(err, wallet.ErrClosed) {
			t.Errorf("second release of %s: %v", id, err)
		}
	}
}
