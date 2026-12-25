//go:build integration

package pricebook_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/rtlbd/bdrouter/apps/core/internal/aigateway"
	"github.com/rtlbd/bdrouter/apps/core/internal/catalog"
	"github.com/rtlbd/bdrouter/apps/core/internal/catalog/catalogtest"
	"github.com/rtlbd/bdrouter/apps/core/internal/devseed"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/database"
	"github.com/rtlbd/bdrouter/apps/core/internal/pricebook"
	"github.com/rtlbd/bdrouter/apps/core/internal/pricing"
	"github.com/rtlbd/bdrouter/apps/core/migrations/migrationstest"
)

func TestInForce(t *testing.T) {
	roles := migrationstest.New(t)
	owner := migrationstest.Connect(t, roles.Owner)
	if _, err := devseed.Run(t.Context(), migrationstest.Connect(t, roles.Owner), config.NewSecret(strings.Repeat("dev-only-pepper-", 4))); err != nil {
		t.Fatal(err)
	}
	pool, err := database.OpenPool(t.Context(), roles.Staff)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	service := pricebook.New(pool, nil, nil)
	price := func(model uuid.UUID) *pricebook.ModelPrice {
		t.Helper()
		found, err := service.InForce(t.Context(), model)
		if err != nil {
			t.Fatal(err)
		}
		return found
	}

	one, other := catalogtest.Servable(t, owner, "one", catalog.Capabilities{}), catalogtest.Servable(t, owner, "other", catalog.Capabilities{})
	if got := price(one.ID); got != nil {
		t.Errorf("a price of a model without one: %+v", got)
	}
	catalogtest.Priced(t, owner, one, "0.10", "0.15")
	catalogtest.Priced(t, owner, other, "3", "4")

	got := price(one.ID)
	if got == nil {
		t.Fatal("no price")
	}
	text, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	from, _ := json.Marshal(got.EffectiveFrom)
	want := `{"id":"` + got.ID.String() + `","model_id":"` + one.ID.String() + `","pricing_mode":"fixed","markup_bps":null,` +
		`"input_usd_per_mtok":"0.15","output_usd_per_mtok":"0.15","cached_read_usd_per_mtok":null,"cached_write_usd_per_mtok":null,"per_request_usd":null,` +
		`"effective_from":` + string(from) + `,"effective_to":null,"status":"in_force","approval_request_id":"` + got.ApprovalRequestID.String() +
		`","created_by":"` + got.CreatedBy.String() + `"}`
	if string(text) != want {
		t.Errorf("got  %s\nwant %s", text, want)
	}

	// The model can be sold now: chat finds the prices, and a check of its route has a cost.
	book := pricing.Book{Pool: pool}
	versions, err := book.Current(t.Context(), one.ID, one.ProviderModelID, "BDT", time.Hour)
	if err != nil || versions.ModelPriceID != got.ID || versions.Provider.Output.String() != "0.1" {
		t.Errorf("got %+v, %v", versions, err)
	}
	served := aigateway.ServedRoute{Provider: other.Provider(), Model: other.Upstream()}
	cost, err := book.ProviderCost(t.Context(), served, time.Now().Add(time.Second), aigateway.Usage{InputTokens: 500_000, OutputTokens: 500_000, TotalTokens: 1_000_000})
	if err != nil || cost.String() != "3" {
		t.Errorf("the cost of the other model: %s, %v", cost, err)
	}

	// A version that has ended does not apply.
	if _, err := owner.Exec(t.Context(), "UPDATE model_price_versions SET effective_to = clock_timestamp() WHERE model_id = $1", one.ID); err != nil {
		t.Fatal(err)
	}
	if got := price(one.ID); got != nil {
		t.Errorf("a price that has ended: %+v", got)
	}
}
