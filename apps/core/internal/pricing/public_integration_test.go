//go:build integration

package pricing_test

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/rtlbd/bdrouter/apps/core/internal/catalog"
	"github.com/rtlbd/bdrouter/apps/core/internal/catalog/catalogtest"
	"github.com/rtlbd/bdrouter/apps/core/internal/devseed"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/database"
	"github.com/rtlbd/bdrouter/apps/core/internal/pricing"
	"github.com/rtlbd/bdrouter/apps/core/migrations/migrationstest"
)

// What everybody sees is what a request would be charged now, for every model.
func TestPublic(t *testing.T) {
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
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := owner.Exec(t.Context(), sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	// add gives a model a list price, or its provider model a provider price: "<columns>|<values>|<begins>".
	add := func(table, key string, id uuid.UUID, version string) {
		t.Helper()
		part := strings.Split(version, "|")
		source, value := "", ""
		if table == "provider_price_versions" {
			source, value = ", source", ", 'ILLUSTRATIVE'"
		}
		exec(`WITH a AS (INSERT INTO approval_requests (id, kind, subject_type, payload, reason, status, requested_by, decided_by, decided_at, single_operator)
		      SELECT gen_random_uuid(), 'price_change', 'test', '{}', 'test', 'approved', id, id, now(), true FROM staff_users LIMIT 1 RETURNING id)
		      SELECT set_config('test.approval', id::text, false) FROM a`)
		exec(`INSERT INTO `+table+` (id, `+key+`, approval_request_id, created_by`+source+`, `+part[0]+`, effective_from)
		      SELECT gen_random_uuid(), $1, current_setting('test.approval')::uuid, (SELECT id FROM staff_users LIMIT 1)`+value+`, `+part[1]+`, `+part[2], id)
	}
	provider := func(m catalogtest.Model, version string) {
		t.Helper()
		add("provider_price_versions", "provider_model_id", m.ProviderModelID, version)
	}
	list := func(m catalogtest.Model, version string) {
		t.Helper()
		add("model_price_versions", "model_id", m.ID, version)
	}
	const tokens = "input_usd_per_mtok, output_usd_per_mtok"
	made := map[string]catalogtest.Model{}
	model := func(slug string) catalogtest.Model {
		t.Helper()
		made[slug] = catalogtest.Servable(t, owner, slug, catalog.Capabilities{})
		return made[slug]
	}

	catalogtest.Priced(t, owner, model("fixed"), "1", "1.50")

	m := model("cost-plus")
	provider(m, tokens+", cached_read_usd_per_mtok, cached_write_usd_per_mtok, per_request_usd|0.15, 0.60, 0.05, 0.20, 0.0002|now() - interval '1 hour'")
	list(m, "pricing_mode, markup_bps|'cost_plus', 2000|now() - interval '2 hours'")

	m = model("all-five")
	provider(m, tokens+"|1, 1|now() - interval '1 hour'")
	list(m, "pricing_mode, "+tokens+", cached_read_usd_per_mtok, cached_write_usd_per_mtok, per_request_usd|'fixed', 3, 4, 0.5, 0, 0.0000000001|now() - interval '2 hours'")

	m = model("planned") // the version of now ends when the next one begins
	provider(m, tokens+"|1, 1|now() - interval '1 hour'")
	list(m, "pricing_mode, "+tokens+"|'fixed', 7, 8|now() - interval '1 hour'")
	exec("UPDATE model_price_versions SET effective_to = now() + interval '1 day' WHERE model_id = $1", m.ID)
	list(m, "pricing_mode, "+tokens+"|'fixed', 99, 99|now() + interval '1 day'")

	// Without a price in the sense of Current.
	provider(model("no-list-price"), tokens+"|1, 1|now() - interval '1 hour'")
	list(model("no-provider-price"), "pricing_mode, "+tokens+"|'fixed', 7, 8|now() - interval '1 hour'")
	m = model("only-planned")
	provider(m, tokens+"|1, 1|now() - interval '1 hour'")
	list(m, "pricing_mode, "+tokens+"|'fixed', 7, 8|now() + interval '1 hour'")
	m = model("withdrawn")
	provider(m, tokens+"|1, 1|now() - interval '1 hour'")
	list(m, "pricing_mode, "+tokens+"|'fixed', 7, 8|now() + interval '1 hour'")
	exec("UPDATE model_price_versions SET effective_to = effective_from WHERE model_id = $1", m.ID)
	catalogtest.Priced(t, owner, model("no-route"), "1", "2")
	exec("UPDATE model_routes SET status = 'disabled' WHERE model_id = $1", made["no-route"].ID)

	book := pricing.Book{Pool: pool}
	shown, err := book.Public(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	priced := map[string]bool{"fixed": true, "cost-plus": true, "all-five": true, "planned": true}
	if len(shown) != len(priced)+1 { // and the one of the seed
		t.Errorf("%d prices: %+v", len(shown), shown)
	}
	for slug, m := range made {
		price, found := shown[m.ID]
		current, err := book.Current(t.Context(), m.ID, m.ProviderModelID, "BDT", maxAge)
		if found != priced[slug] || slug != "no-route" && (err == nil) != found || err != nil && !errors.Is(err, pricing.ErrUnavailable) {
			t.Errorf("%s: %+v, %t; Current: %v", slug, price, found, err)
			continue
		}
		if found && !equal(price.Rates, current.List) {
			t.Errorf("%s: shown %+v, charged %+v", slug, price.Rates, current.List)
		}
	}
	number := decimal.RequireFromString
	if got, want := shown[made["cost-plus"].ID].Rates, (pricing.Rates{
		Input: number("0.18"), Output: number("0.72"), CachedRead: decimal.NewNullDecimal(number("0.06")),
		CachedWrite: decimal.NewNullDecimal(number("0.24")), PerRequest: decimal.NewNullDecimal(number("0.00024")),
	}); !equal(got, want) {
		t.Errorf("cost_plus: %+v", got)
	}
	// A cost_plus price is as young as the later one of its two parts.
	for slug, age := range map[string]time.Duration{"cost-plus": time.Hour, "all-five": 2 * time.Hour} {
		if got := time.Since(shown[made[slug].ID].EffectiveFrom); (got - age).Abs() > time.Minute {
			t.Errorf("%s began %s ago", slug, got)
		}
	}

	// An old exchange rate stops the requests and not the list.
	exec("ALTER TABLE fx_rates DISABLE TRIGGER USER")
	exec("UPDATE fx_rates SET effective_from = now() - interval '169 hours'")
	if _, err := book.Current(t.Context(), made["fixed"].ID, made["fixed"].ProviderModelID, "BDT", maxAge); !errors.Is(err, pricing.ErrRateTooOld) {
		t.Errorf("Current: %v", err)
	}
	if again, err := book.Public(t.Context()); err != nil || len(again) != len(shown) {
		t.Errorf("got %+v, %v", again, err)
	}

	exec("REVOKE SELECT ON model_price_versions FROM bdrouter_app")
	if got, err := book.Public(t.Context()); err == nil {
		t.Errorf("got %+v from a table that cannot be read", got)
	}
}

// equal compares amounts, whatever their number of zeros is.
func equal(a, b pricing.Rates) bool {
	text := func(r pricing.Rates) []any {
		out := []any{r.Input.String(), r.Output.String()}
		for _, d := range []decimal.NullDecimal{r.CachedRead, r.CachedWrite, r.PerRequest} {
			out = append(out, d.Valid, d.Decimal.String())
		}
		return out
	}
	return reflect.DeepEqual(text(a), text(b))
}
