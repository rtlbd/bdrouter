//go:build integration

package devseed_test

import (
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/rtlbd/bdrouter/apps/core/internal/apikeys"
	"github.com/rtlbd/bdrouter/apps/core/internal/devseed"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
	"github.com/rtlbd/bdrouter/apps/core/migrations/migrationstest"
)

var pepper = config.NewSecret("dev-only-test-pepper")

func value[T any](t *testing.T, conn *pgx.Conn, sql string, args ...any) (v T) {
	t.Helper()
	if err := conn.QueryRow(t.Context(), sql, args...).Scan(&v); err != nil {
		t.Fatalf("%v in %s", err, sql)
	}
	return v
}

func TestSeed(t *testing.T) {
	roles := migrationstest.New(t)
	// Runs at the same time share one set of fixtures, and each gets a key of its own.
	const runs = 4
	keys := make([]apikeys.Key, runs)
	errs := make([]error, runs)
	var wg sync.WaitGroup
	for i := range runs {
		conn := migrationstest.Connect(t, roles.Owner)
		wg.Go(func() { keys[i], errs[i] = devseed.Run(t.Context(), conn, pepper) })
	}
	wg.Wait()
	db := migrationstest.Connect(t, roles.Owner)

	for i, key := range keys {
		if errs[i] != nil {
			t.Fatal(errs[i])
		}
		var hash []byte
		var last4 string
		var version int
		if err := db.QueryRow(t.Context(), `
			SELECT secret_hash, last4, pepper_version FROM api_keys JOIN organizations o ON o.id = org_id
			 WHERE key_prefix = $1 AND o.slug = 'dev-seed'`, key.Prefix()).Scan(&hash, &last4, &version); err != nil {
			t.Fatal(err)
		}
		if !key.Matches(pepper, hash) || last4 != key.Last4() || version != 1 {
			t.Error("the stored key does not verify")
		}
	}
	for table, want := range map[string]int{
		"organizations": 1, "staff_users": 1, "wallets": 1, "api_keys": runs, "providers": 1, "provider_models": 1,
		"models": 1, "model_routes": 1, "provider_price_versions": 1, "model_price_versions": 1, "fx_rates": 1,
		"approval_requests": 4, "ledger_transactions": 1, "ledger_entries": 2,
	} {
		if got := value[int](t, db, "SELECT count(*) FROM "+table); got != want {
			t.Errorf("%d rows in %s, want %d", got, table, want)
		}
	}

	for name, check := range map[string]string{
		"approvals": `
			SELECT string_agg(kind, ' ' ORDER BY kind) = 'fx_change goodwill_credit price_change price_change'
			       AND bool_and(status = 'approved' AND single_operator) FROM approval_requests`,
		"canonical charge: 1,000 input and 500 output tokens cost 937,500 micros": `
			SELECT ceil((1000 * input_usd_per_mtok + 500 * output_usd_per_mtok) / 1000000 * rate * 1000000) = 937500
			  FROM model_price_versions, fx_rates`,
		"canonical hold: 1,200 input tokens and a cap of 4,096 need 5,769,750 micros": `
			SELECT ceil((1200 * input_usd_per_mtok + default_output_cap * output_usd_per_mtok) / 1000000 * rate * 1.05 * 1000000)
			       = 5769750
			  FROM model_price_versions, fx_rates, provider_models`,
		"wallet balance equals the ledger (I2)": `
			SELECT balance_micros = (
			           SELECT sum(CASE direction WHEN 'credit' THEN amount_micros ELSE -amount_micros END)
			             FROM ledger_entries JOIN ledger_accounts a ON a.id = account_id WHERE a.wallet_id = w.id)
			       AND balance_micros = (SELECT max(wallet_balance_after_micros) FROM ledger_entries)
			       AND balance_micros > 0 AND reserved_micros = 0
			  FROM wallets w`,
		"the active route leads to the mock upstream": `
			SELECT m.slug = 'mock-chat-1' AND m.status = 'active' AND g.name = 'managed-default'
			       AND p.gateway_provider_name || '/' || pm.upstream_model_id = 'mock-upstream/mock-chat-1'
			  FROM model_routes r JOIN models m ON m.id = r.model_id
			  JOIN provider_models pm ON pm.id = r.provider_model_id JOIN providers p ON p.id = pm.provider_id
			  JOIN gateway_profiles g ON g.id = r.gateway_profile_id
			 WHERE r.status = 'active'`,
		"the way to the active route, without an exception": `
			SELECT cardinality(route_unmet(r.id, true)) = 0 AND cardinality(model_unmet(r.model_id)) = 0
			       AND pm.capabilities = '{"streaming": true, "sampling": true}'
			  FROM model_routes r JOIN provider_models pm ON pm.id = r.provider_model_id`,
	} {
		if !value[bool](t, db, check) {
			t.Errorf("wrong: %s", name)
		}
	}

	// The credit of an organization that signed up is the same posting; one without a wallet has none.
	if err := devseed.Credit(t.Context(), migrationstest.Connect(t, roles.Owner), value[uuid.UUID](t, db, "SELECT id FROM organizations")); err != nil {
		t.Fatal(err)
	}
	if !value[bool](t, db, `
		SELECT balance_micros = 1000000000 AND non_refundable_micros = balance_micros AND balance_micros = (
		       SELECT sum(amount_micros) FROM ledger_entries WHERE direction = 'credit')
		       AND balance_micros = (SELECT max(wallet_balance_after_micros) FROM ledger_entries) FROM wallets`) {
		t.Error("the second credit is wrong")
	}
	if err := devseed.Credit(t.Context(), migrationstest.Connect(t, roles.Owner), uuid.New()); err == nil {
		t.Error("an unknown organization got credit")
	}
	if !value[bool](t, db, "SELECT count(*) = 1 AND bool_and(status = 'disabled') FROM staff_users") {
		t.Error("the seeded staff user is not disabled")
	}

	// The secret is nowhere in the database.
	secret := strings.Split(keys[0].Reveal(), "_")[3]
	rows, err := db.Query(t.Context(), "SELECT oid::regclass::text FROM pg_class WHERE relnamespace = 'public'::regnamespace AND relkind = 'r'")
	if err != nil {
		t.Fatal(err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	for _, table := range tables {
		if value[bool](t, db, "SELECT EXISTS (SELECT FROM "+table+" t WHERE strpos(t::text, $1) > 0)", secret[:43]) {
			t.Errorf("table %s contains the secret of a key", table)
		}
	}
}

// A second run makes a database usable again in which the model was stopped and the rate grew old, and
// changes nothing in one where neither is so.
func TestSeedAgain(t *testing.T) {
	roles := migrationstest.New(t)
	db := migrationstest.Connect(t, roles.Owner)
	seed := func() {
		t.Helper()
		if _, err := devseed.Run(t.Context(), db, pepper); err != nil {
			t.Fatal(err)
		}
	}
	state := func() string {
		return value[string](t, db, `
			SELECT concat_ws(' ', r.status, m.status, pm.cap_verified, pm.usage_reliability, r.updated_at, m.updated_at, pm.updated_at,
			                 (SELECT count(*) FROM fx_rates), (SELECT count(*) FROM approval_requests))
			  FROM model_routes r JOIN models m ON m.id = r.model_id JOIN provider_models pm ON pm.id = r.provider_model_id`)
	}
	seed()
	before := state()
	seed()
	if after := state(); after != before {
		t.Errorf("the second run changed %s to %s", before, after)
	}

	for _, sql := range []string{
		"SELECT withdraw_output_cap(id, 'output_above_cap') FROM provider_models", "UPDATE models SET status = 'disabled'",
		"UPDATE provider_models SET capabilities = '{}'",
		"ALTER TABLE fx_rates DISABLE TRIGGER USER", "UPDATE fx_rates SET effective_from = now() - interval '85 hours'",
		"ALTER TABLE fx_rates ENABLE TRIGGER USER",
	} {
		if _, err := db.Exec(t.Context(), sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	seed()
	if !value[bool](t, db, `
		SELECT r.status = 'active' AND m.status = 'active' AND cardinality(route_unmet(r.id, true)) = 0
		       AND (SELECT count(*) FROM fx_rates) = 2
		       AND (SELECT count(*) FROM fx_rates WHERE effective_from <= now() AND effective_to IS NULL AND effective_from > now() - interval '1 minute') = 1
		  FROM model_routes r JOIN models m ON m.id = r.model_id`) {
		t.Errorf("the seed did not repair the database: %s", state())
	}
}

// What somebody stopped or changed in the staff console never costs the developer the new API key.
func TestSeedAfterWorkInTheStaffConsole(t *testing.T) {
	roles := migrationstest.New(t)
	db := migrationstest.Connect(t, roles.Owner)
	previous := slog.Default()
	t.Cleanup(func() { slog.SetDefault(previous) })
	exec := func(statements ...string) {
		t.Helper()
		for _, sql := range statements {
			if _, err := db.Exec(t.Context(), sql); err != nil {
				t.Fatalf("%s: %v", sql, err)
			}
		}
	}
	// seed runs again and returns the log. The key it gives has to work.
	seed := func() string {
		t.Helper()
		var log strings.Builder
		slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
		key, err := devseed.Run(t.Context(), db, pepper)
		if err != nil {
			t.Fatal(err)
		}
		if !key.Matches(pepper, value[[]byte](t, db, "SELECT secret_hash FROM api_keys WHERE key_prefix = $1", key.Prefix())) {
			t.Error("the key does not verify")
		}
		return log.String()
	}
	const state = "SELECT concat_ws(' ', r.status, r.last_probe_error, m.status) FROM model_routes r JOIN models m ON m.id = r.model_id"
	if log := seed(); log != "" {
		t.Errorf("the first run warns: %s", log)
	}

	for _, change := range []string{"UPDATE providers SET status = 'disabled'", "UPDATE gateway_profiles SET status = 'disabled' WHERE name = 'managed-default'"} {
		exec(change)
		if got := value[string](t, db, state); got != "disabled active" {
			t.Fatalf("%s: %s", change, got)
		}
		if log := seed(); log != "" || value[string](t, db, state) != "active active" {
			t.Errorf("%s: %s %s", change, value[string](t, db, state), log)
		}
	}

	// A provider price above the list price: only two people can say that the model may lose money.
	id := uuid.New()
	exec("UPDATE model_routes SET status = 'disabled', last_probe_status = 'failed', last_probe_error = 'timeout'", "UPDATE models SET status = 'disabled'",
		"UPDATE provider_price_versions SET effective_to = clock_timestamp()",
		`INSERT INTO approval_requests (id, kind, subject_type, payload, reason, status, requested_by, decided_by, decided_at, single_operator)
		 SELECT '`+id.String()+`', 'price_change', 'provider_model', '{}', 'test', 'approved', id, id, now(), true FROM staff_users`,
		`INSERT INTO provider_price_versions (id, provider_model_id, input_usd_per_mtok, output_usd_per_mtok, effective_from, source, approval_request_id, created_by)
		 SELECT a.id, pm.id, 100, 100, now(), 'test', a.id, a.requested_by FROM approval_requests a, provider_models pm WHERE a.id = '`+id.String()+"'")
	keys := value[int](t, db, "SELECT count(*) FROM api_keys")
	log := seed()
	if strings.Count(log, "\n") != 1 || !strings.Contains(log, "level=WARN") || !strings.Contains(log, "price_not_confirmed") {
		t.Errorf("the log: %q", log)
	}
	if got := value[string](t, db, state); got != "disabled timeout disabled" {
		t.Errorf("after a price that loses: %s", got)
	}
	if got := value[int](t, db, "SELECT count(*) FROM api_keys"); got != keys+1 {
		t.Errorf("%d keys, want %d", got, keys+1)
	}
}
