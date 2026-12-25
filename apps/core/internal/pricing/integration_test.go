//go:build integration

package pricing_test

import (
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/rtlbd/bdrouter/apps/core/internal/aigateway"
	"github.com/rtlbd/bdrouter/apps/core/internal/catalog"
	"github.com/rtlbd/bdrouter/apps/core/internal/catalog/catalogtest"
	"github.com/rtlbd/bdrouter/apps/core/internal/devseed"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/database"
	"github.com/rtlbd/bdrouter/apps/core/internal/pricing"
	"github.com/rtlbd/bdrouter/apps/core/migrations/migrationstest"
)

const maxAge = 168 * time.Hour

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

	v, err := book.Current(t.Context(), model, providerModel, "BDT", maxAge)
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
	exec(`DO $$ DECLARE t timestamptz := clock_timestamp(); cost uuid := gen_random_uuid(); list uuid := gen_random_uuid(); BEGIN
	  -- each version needs an approval of its own
	  INSERT INTO approval_requests (id, kind, subject_type, payload, reason, status, requested_by, decided_by, decided_at, single_operator)
	  SELECT a.id, a.kind, 'test', '{}', 'test', 'approved', s.id, s.id, now(), true FROM staff_users s, (VALUES (cost, 'price_change'), (list, 'price_change')) a (id, kind);
	  UPDATE provider_price_versions SET effective_to = t;
	  UPDATE model_price_versions SET effective_to = t;
	  INSERT INTO provider_price_versions (id, provider_model_id, input_usd_per_mtok, output_usd_per_mtok,
	         cached_read_usd_per_mtok, cached_write_usd_per_mtok, per_request_usd, effective_from, source, approval_request_id, created_by)
	  SELECT gen_random_uuid(), provider_model_id, 0.15, 0.60, 0.05, 0.20, 0.0002, t, 'ILLUSTRATIVE', cost, created_by
	    FROM provider_price_versions;
	  INSERT INTO model_price_versions (id, model_id, pricing_mode, markup_bps, effective_from, approval_request_id, created_by)
	  SELECT gen_random_uuid(), model_id, 'cost_plus', 2000, t, list, created_by FROM model_price_versions;
	END $$`)
	next, err := book.Current(t.Context(), model, providerModel, "BDT", maxAge)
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

	if _, err := book.Current(t.Context(), model, providerModel, "USD", maxAge); !errors.Is(err, pricing.ErrUnavailable) {
		t.Errorf("no rate for the currency: %v", err)
	}

	// A rate as old as allowed is good, and one that is older is not. The clock is that of the database,
	// so that the first statement gives the age that the next one finds a little higher.
	exec("ALTER TABLE fx_rates DISABLE TRIGGER USER")
	for ago, want := range map[string]error{"167 hours 59 minutes": nil, "168 hours": pricing.ErrRateTooOld} {
		exec("UPDATE fx_rates SET effective_from = clock_timestamp() - interval '" + ago + "'")
		_, err := book.Current(t.Context(), model, providerModel, "BDT", maxAge)
		if !errors.Is(err, want) || (err != nil) != errors.Is(err, pricing.ErrUnavailable) {
			t.Errorf("a rate from %s ago: %v", ago, err)
		}
		if _, err := book.Pinned(t.Context(), next.ProviderPriceID, next.ModelPriceID, next.FXRateID); err != nil {
			t.Errorf("a pinned rate from %s ago: %v", ago, err)
		}
	}
	exec("ALTER TABLE fx_rates ENABLE TRIGGER USER")

	exec("UPDATE fx_rates SET effective_to = clock_timestamp()")
	if _, err := book.Current(t.Context(), model, providerModel, "BDT", maxAge); !errors.Is(err, pricing.ErrUnavailable) {
		t.Errorf("the rate has ended: %v", err)
	}
}

// Exit criterion 4: without one of the three versions, or with a rate that is too old, there is no price.
func TestNoPriceWithoutEveryVersion(t *testing.T) {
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
	book := pricing.Book{Pool: pool}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := owner.Exec(t.Context(), sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	tables := []string{"provider_price_versions", "model_price_versions", "fx_rates"}
	for _, table := range tables {
		exec("ALTER TABLE " + table + " DISABLE TRIGGER USER") // the versions of a published table do not change
	}
	for i, table := range tables {
		m := catalogtest.Servable(t, owner, "m"+strconv.Itoa(i), catalog.Capabilities{})
		catalogtest.Priced(t, owner, m, "1", "2")
		where := map[string]string{"provider_price_versions": " WHERE provider_model_id = '" + m.ProviderModelID.String() + "'",
			"model_price_versions": " WHERE model_id = '" + m.ID.String() + "'"}[table]
		for name, c := range map[string]struct {
			change string
			want   error
		}{
			"in force":  {"effective_from = now() - interval '1 hour', effective_to = NULL", nil},
			"ends":      {"effective_from = now() - interval '1 hour', effective_to = now() + interval '1 hour'", nil},
			"ended":     {"effective_from = now() - interval '1 hour', effective_to = now()", pricing.ErrUnavailable},
			"planned":   {"effective_from = now() + interval '1 hour', effective_to = NULL", pricing.ErrUnavailable},
			"withdrawn": {"effective_from = now() + interval '1 hour', effective_to = now() + interval '1 hour'", pricing.ErrUnavailable},
		} {
			exec("UPDATE " + table + " SET " + c.change + where)
			_, err := book.Current(t.Context(), m.ID, m.ProviderModelID, "BDT", maxAge)
			if !errors.Is(err, c.want) || c.want == nil && err != nil || errors.Is(err, pricing.ErrRateTooOld) {
				t.Errorf("%s, %s: got %v, want %v", table, name, err, c.want)
			}
		}
		exec("UPDATE " + table + " SET effective_from = now() - interval '1 hour', effective_to = NULL" + where)
	}

	// Exactly as old as allowed, and one microsecond older, in a transaction whose clock stands still.
	tx, err := owner.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	m := catalogtest.Servable(t, tx, "age", catalog.Capabilities{})
	catalogtest.Priced(t, tx, m, "1", "2")
	for age, want := range map[string]bool{"168 hours": false, "168 hours 1 microsecond": true} {
		if _, err := tx.Exec(t.Context(), "UPDATE fx_rates SET effective_from = now() - $1::text::interval", age); err != nil {
			t.Fatal(err)
		}
		var tooOld bool
		query := "SELECT v.old FROM (" + pricing.CurrentVersions + ") v (old)"
		if err := tx.QueryRow(t.Context(), query, m.ProviderModelID, m.ID, "BDT", maxAge).Scan(&tooOld); err != nil || tooOld != want {
			t.Errorf("a rate of %s: too old is %v, %v", age, tooOld, err)
		}
	}
}

// The worker prices what Core itself asked for, by the names that the gateway gives.
func TestProviderCost(t *testing.T) {
	roles := migrationstest.New(t)
	owner := migrationstest.Connect(t, roles.Owner)
	if _, err := devseed.Run(t.Context(), migrationstest.Connect(t, roles.Owner), config.NewSecret(strings.Repeat("dev-only-pepper-", 4))); err != nil {
		t.Fatal(err)
	}
	pool, err := database.OpenPool(t.Context(), roles.Worker)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	var began, middle, ended time.Time
	// The seeded price is 2 and 8 USD. It ends in an hour, and the next one costs ten times as much.
	if err := owner.QueryRow(t.Context(), `UPDATE provider_price_versions SET effective_to = now() + interval '1 hour'
		RETURNING effective_from, effective_from + interval '1 minute', effective_to`).Scan(&began, &middle, &ended); err != nil {
		t.Fatal(err)
	}
	if _, err := owner.Exec(t.Context(), `
		WITH a AS (INSERT INTO approval_requests (id, kind, subject_type, payload, reason, status, requested_by, decided_by, decided_at, single_operator)
		           SELECT gen_random_uuid(), 'price_change', 'test', '{}', 'test', 'approved', id, id, now(), true FROM staff_users RETURNING id)
		INSERT INTO provider_price_versions (id, provider_model_id, input_usd_per_mtok, output_usd_per_mtok, per_request_usd, effective_from, source, approval_request_id, created_by)
		SELECT gen_random_uuid(), provider_model_id, 20, 80, 0.5, effective_to, 'ILLUSTRATIVE', a.id, created_by FROM provider_price_versions, a`); err != nil {
		t.Fatal(err)
	}
	book, usage := pricing.Book{Pool: pool}, aigateway.Usage{InputTokens: 1000, OutputTokens: 500, TotalTokens: 1500}
	route := aigateway.ServedRoute{Provider: "mock-upstream", Model: "mock-chat-1"}
	for name, test := range map[string]struct {
		served aigateway.ServedRoute
		at     time.Time
		want   string // empty for ErrUnavailable
	}{
		"at the beginning": {route, began, "0.006"},
		"in between":       {route, middle, "0.006"},
		"the next version": {route, ended, "0.56"},
		"before any price": {route, began.Add(-time.Minute), ""},
		"no route":         {aigateway.ServedRoute{}, middle, ""},
		"no such provider": {aigateway.ServedRoute{Provider: "other", Model: "mock-chat-1"}, middle, ""},
		"no such model":    {aigateway.ServedRoute{Provider: "mock-upstream", Model: "other"}, middle, ""},
		"no name":          {aigateway.ServedRoute{Provider: "mock-upstream", Model: "a\x00"}, middle, ""},
	} {
		got, err := book.ProviderCost(t.Context(), test.served, test.at, usage)
		switch {
		case test.want == "" && !errors.Is(err, pricing.ErrUnavailable):
			t.Errorf("%s: got %s, %v", name, got, err)
		case test.want != "" && (err != nil || !got.Equal(decimal.RequireFromString(test.want))):
			t.Errorf("%s: got %s, %v, want %s", name, got, err, test.want)
		}
	}
	if got, err := book.ProviderCost(t.Context(), route, middle, aigateway.Usage{}); err != nil || !got.IsZero() {
		t.Errorf("a call without tokens: %s, %v", got, err)
	}
}
