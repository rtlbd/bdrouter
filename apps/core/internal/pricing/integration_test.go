//go:build integration

package pricing_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/rtlbd/bdrouter/apps/core/internal/devseed"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/database"
	"github.com/rtlbd/bdrouter/apps/core/internal/pricing"
	"github.com/rtlbd/bdrouter/apps/core/migrations/migrationstest"
)

func TestCurrentVersions(t *testing.T) {
	roles := migrationstest.New(t)
	owner := migrationstest.Connect(t, roles.Owner)
	if _, err := devseed.Run(t.Context(), migrationstest.Connect(t, roles.Owner), config.NewSecret(strings.Repeat("dev-only-pepper-", 4))); err != nil {
		t.Fatal(err)
	}
	pool, err := database.OpenPool(t.Context(), roles.App)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	exec := func(sql string) {
		t.Helper()
		if _, err := owner.Exec(t.Context(), sql); err != nil {
			t.Fatal(err)
		}
	}
	var model, providerModel uuid.UUID
	if err := owner.QueryRow(t.Context(), "SELECT model_id, provider_model_id FROM model_routes").Scan(&model, &providerModel); err != nil {
		t.Fatal(err)
	}
	book := pricing.Book{Pool: pool}
	same := func(name string, got decimal.Decimal, want string) {
		t.Helper()
		if !got.Equal(decimal.RequireFromString(want)) {
			t.Errorf("%s: got %s, want %s", name, got, want)
		}
	}

	v, err := book.Current(t.Context(), model, providerModel, "BDT")
	if err != nil {
		t.Fatal(err)
	}
	same("provider input", v.Provider.Input, "2")
	same("provider output", v.Provider.Output, "8")
	same("list input", v.List.Input, "2.5")
	same("list output", v.List.Output, "10")
	same("exchange rate", v.FXRate, "125")
	if v.List.CachedRead.Valid || v.List.CachedWrite.Valid || v.List.PerRequest.Valid {
		t.Errorf("prices that do not exist: %+v", v.List)
	}

	// The next versions: a cost_plus price on a provider price with all five dimensions. The
	// old ones end at the instant at which the new ones begin, which counts for the new ones.
	exec(`DO $$ DECLARE t timestamptz := clock_timestamp(); BEGIN
	  UPDATE provider_price_versions SET effective_to = t;
	  UPDATE model_price_versions SET effective_to = t;
	  INSERT INTO provider_price_versions (id, provider_model_id, input_usd_per_mtok, output_usd_per_mtok,
	         cached_read_usd_per_mtok, cached_write_usd_per_mtok, per_request_usd, effective_from, source, approval_request_id, created_by)
	  SELECT gen_random_uuid(), provider_model_id, 0.15, 0.60, 0.05, 0.20, 0.0002, t, 'ILLUSTRATIVE', approval_request_id, created_by
	    FROM provider_price_versions;
	  INSERT INTO model_price_versions (id, model_id, pricing_mode, markup_bps, effective_from, approval_request_id, created_by)
	  SELECT gen_random_uuid(), model_id, 'cost_plus', 2000, t, approval_request_id, created_by FROM model_price_versions;
	END $$`)
	next, err := book.Current(t.Context(), model, providerModel, "BDT")
	if err != nil {
		t.Fatal(err)
	}
	if next.ProviderPriceID == v.ProviderPriceID || next.ModelPriceID == v.ModelPriceID || next.FXRateID != v.FXRateID {
		t.Error("wrong versions")
	}
	same("provider input", next.Provider.Input, "0.15")
	same("list input", next.List.Input, "0.18")
	same("list output", next.List.Output, "0.72")
	same("list cached read", next.List.CachedRead.Decimal, "0.06")
	same("list cached write", next.List.CachedWrite.Decimal, "0.24")
	same("list fee", next.List.PerRequest.Decimal, "0.00024")

	// A hold keeps the versions of its admission, also when they are no longer in force.
	pinned, err := book.Pinned(t.Context(), v.ProviderPriceID, v.ModelPriceID, v.FXRateID)
	if err != nil {
		t.Fatal(err)
	}
	same("pinned provider input", pinned.Provider.Input, "2")
	same("pinned list output", pinned.List.Output, "10")
	pinned, err = book.Pinned(t.Context(), next.ProviderPriceID, next.ModelPriceID, next.FXRateID)
	if err != nil {
		t.Fatal(err)
	}
	same("pinned list input with a mark-up", pinned.List.Input, "0.18")
	if _, err := book.Pinned(t.Context(), v.ProviderPriceID, v.ModelPriceID, uuid.New()); !errors.Is(err, pricing.ErrUnavailable) {
		t.Errorf("a version that does not exist: %v", err)
	}

	if _, err := book.Current(t.Context(), model, providerModel, "USD"); !errors.Is(err, pricing.ErrUnavailable) {
		t.Errorf("no rate for the currency: %v", err)
	}
	exec("UPDATE fx_rates SET effective_to = clock_timestamp()")
	if _, err := book.Current(t.Context(), model, providerModel, "BDT"); !errors.Is(err, pricing.ErrUnavailable) {
		t.Errorf("the rate has ended: %v", err)
	}
}
