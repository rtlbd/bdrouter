//go:build integration

package migrations_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/rtlbd/bdrouter/apps/core/internal/devseed"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/database/dbtest"
	"github.com/rtlbd/bdrouter/apps/core/migrations/migrationstest"
)

// SQLSTATE codes.
const (
	noPrivilege        = "42501"
	restrictViolation  = "23001"
	notNullViolation   = "23502"
	foreignKeyMissing  = "23503"
	uniqueViolation    = "23505"
	checkViolation     = "23514"
	exclusionViolation = "23P01"
)

// seeded returns connections of the owner and of the application role to a migrated
// database that holds the development seed.
func seeded(t *testing.T) (owner, app *pgx.Conn) {
	t.Helper()
	roles := migrationstest.New(t)
	app = migrationstest.Connect(t, roles.App)
	if _, err := devseed.Run(t.Context(), app, config.NewSecret("dev-only-test-pepper")); err != nil {
		t.Fatal(err)
	}
	return migrationstest.Connect(t, roles.Owner), app
}

// expect executes the statements in one transaction and compares the outcome with a
// SQLSTATE code and part of the message. An empty code means success.
func expect(t *testing.T, conn *pgx.Conn, code, message string, statements ...string) {
	t.Helper()
	tx, err := conn.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	for _, statement := range statements {
		if _, err = tx.Exec(t.Context(), statement); err != nil {
			break
		}
	}
	if err == nil {
		err = tx.Commit(t.Context())
	}
	var got string
	if pgErr := (*pgconn.PgError)(nil); errors.As(err, &pgErr) {
		got = pgErr.Code
	} else if err != nil {
		t.Fatal(err)
	}
	if got != code || (err != nil && !strings.Contains(err.Error(), message)) {
		t.Errorf("got %v, want code %q and message %q for:\n%s", err, code, message, strings.Join(statements, ";\n"))
	}
}

func query[T any](t *testing.T, conn *pgx.Conn, sql string, args ...any) []T {
	t.Helper()
	rows, err := conn.Query(t.Context(), sql, args...)
	if err != nil {
		t.Fatal(err)
	}
	values, err := pgx.CollectRows(rows, pgx.RowTo[T])
	if err != nil {
		t.Fatal(err)
	}
	return values
}

func TestSecondRunChangesNothing(t *testing.T) {
	roles := dbtest.NewWithRoles(t)
	if n := migrationstest.Migrate(t, roles); n == 0 {
		t.Fatal("no migration was applied")
	}
	owner := migrationstest.Connect(t, roles.Owner)
	// xmin changes when a catalog entry or a seeded row is written again.
	state := func() string {
		return query[string](t, owner, `
			SELECT string_agg(entry, ',' ORDER BY entry) FROM (
				      SELECT 'class ' || oid || ':' || xmin FROM pg_class
				UNION SELECT 'attribute ' || attrelid || '.' || attnum || ':' || xmin FROM pg_attribute
				UNION SELECT 'constraint ' || oid || ':' || xmin FROM pg_constraint
				UNION SELECT 'trigger ' || oid || ':' || xmin FROM pg_trigger
				UNION SELECT 'function ' || oid || ':' || xmin FROM pg_proc
				UNION SELECT 'history ' || version || ':' || xmin FROM migration.history
				UNION SELECT 'profile ' || id || ':' || xmin FROM gateway_profiles
				UNION SELECT 'account ' || id || ':' || xmin FROM ledger_accounts
			) AS catalog (entry)`)[0]
	}
	before := state()
	if n := migrationstest.Migrate(t, roles); n != 0 {
		t.Errorf("the second run applied %d migrations", n)
	}
	if state() != before {
		t.Error("the second run changed the database")
	}
}

// Privileges of the two runtime roles. SELECT on a table with secret columns is granted
// to bdrouter_ro by column; see the test below.
var privileges = map[string]struct{ app, ro string }{
	"organizations":           {"DELETE INSERT SELECT UPDATE", "SELECT"},
	"staff_users":             {"DELETE INSERT SELECT UPDATE", ""},
	"approval_requests":       {"DELETE INSERT SELECT UPDATE", "SELECT"},
	"api_keys":                {"DELETE INSERT SELECT UPDATE", ""},
	"providers":               {"DELETE INSERT SELECT UPDATE", "SELECT"},
	"provider_models":         {"DELETE INSERT SELECT UPDATE", "SELECT"},
	"models":                  {"DELETE INSERT SELECT UPDATE", "SELECT"},
	"gateway_profiles":        {"DELETE INSERT SELECT UPDATE", "SELECT"},
	"model_routes":            {"DELETE INSERT SELECT UPDATE", "SELECT"},
	"provider_price_versions": {"INSERT SELECT", "SELECT"},
	"model_price_versions":    {"INSERT SELECT", "SELECT"},
	"fx_rates":                {"INSERT SELECT", "SELECT"},
	"wallets":                 {"DELETE INSERT SELECT UPDATE", "SELECT"},
	"wallet_reservations":     {"INSERT SELECT UPDATE", "SELECT"},
	"ledger_accounts":         {"DELETE INSERT SELECT UPDATE", "SELECT"},
	"ledger_transactions":     {"INSERT SELECT", "SELECT"},
	"ledger_entries":          {"INSERT SELECT", "SELECT"},
	"inference_requests":      {"DELETE INSERT SELECT UPDATE", "SELECT"},
	"usage_records":           {"INSERT SELECT", "SELECT"},
}

func TestPrivileges(t *testing.T) {
	roles := dbtest.NewWithRoles(t)
	owner := migrationstest.Connect(t, roles.Owner)
	// The worst bootstrap: everything is granted by default. The migrations must win.
	expect(t, owner, "", "", `ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT ALL ON TABLES TO bdrouter_app, bdrouter_ro`)
	migrationstest.Migrate(t, roles)

	const granted = `
		SELECT coalesce(string_agg(p, ' ' ORDER BY p), '')
		  FROM unnest(ARRAY['SELECT', 'INSERT', 'UPDATE', 'DELETE', 'TRUNCATE', 'REFERENCES', 'TRIGGER']) AS p
		 WHERE has_table_privilege($1, $2, p)`
	tables := query[string](t, owner, `SELECT relname::text FROM pg_class
	                                    WHERE relnamespace = 'public'::regnamespace AND relkind IN ('r', 'p')`)
	found := 0
	for _, table := range tables {
		want, listed := privileges[table]
		partition := strings.HasPrefix(table, "inference_requests_") || strings.HasPrefix(table, "usage_records_")
		if !listed && !partition {
			t.Errorf("table %s is not expected in Phase 1", table)
		}
		if listed {
			found++
		}
		for role, want := range map[string]string{"bdrouter_app": want.app, "bdrouter_ro": want.ro} {
			if got := query[string](t, owner, granted, role, table)[0]; got != want {
				t.Errorf("%s on %s: %q, want %q", role, table, got, want)
			}
		}
	}
	if found != len(privileges) {
		t.Errorf("%d of %d tables exist", found, len(privileges))
	}

	const columns = `
		SELECT attrelid::regclass || '.' || attname FROM pg_attribute JOIN pg_class ON pg_class.oid = attrelid
		 WHERE relnamespace = 'public'::regnamespace AND relkind IN ('r', 'p') AND attnum > 0
		   AND has_column_privilege($1, attrelid, attnum, $2) = $3 AND NOT has_table_privilege($1, attrelid, $2)
		   AND NOT relispartition AND attrelid::regclass::text = ANY ($4)
		 ORDER BY 1`
	hidden := query[string](t, owner, columns, "bdrouter_ro", "SELECT", false, []string{"api_keys", "staff_users"})
	if got := strings.Join(hidden, " "); got != "api_keys.secret_hash staff_users.password_hash staff_users.totp_secret_encrypted" {
		t.Errorf("columns hidden from bdrouter_ro: %s", got)
	}
	versions := []string{"provider_price_versions", "model_price_versions", "fx_rates"}
	updatable := query[string](t, owner, columns, "bdrouter_app", "UPDATE", true, versions)
	if got := strings.Join(updatable, " "); got != "fx_rates.effective_to model_price_versions.effective_to provider_price_versions.effective_to" {
		t.Errorf("version columns bdrouter_app may update: %s", got)
	}
}

func TestApplicationRoleCannotChangeTheSchemaOrTheLedger(t *testing.T) {
	owner, app := seeded(t)
	for _, statement := range []string{
		"CREATE TABLE stolen (id int)",
		"CREATE SCHEMA stolen",
		"CREATE FUNCTION public.stolen() RETURNS int LANGUAGE sql AS 'SELECT 1'",
		"ALTER TABLE wallets ADD COLUMN extra int",
		"ALTER TABLE ledger_entries DISABLE TRIGGER append_only",
		"DROP TRIGGER balanced ON ledger_entries",
		"DROP TABLE wallets",
		"CREATE INDEX ON wallets (status)",
		"TRUNCATE wallets",
		"TRUNCATE ledger_entries",
		"UPDATE ledger_transactions SET description = 'changed'",
		"DELETE FROM ledger_transactions",
		"UPDATE ledger_entries SET amount_micros = 1",
		"DELETE FROM ledger_entries",
		"UPDATE usage_records SET charge_micros = 0",
		"DELETE FROM usage_records",
		"DELETE FROM wallet_reservations",
		"DELETE FROM migration.history",
	} {
		expect(t, app, noPrivilege, "", statement)
	}
	// The owner has the privilege and is stopped by the triggers.
	for _, statement := range []string{
		"UPDATE ledger_transactions SET description = 'changed'",
		"DELETE FROM ledger_transactions",
		"TRUNCATE ledger_transactions, ledger_entries, usage_records",
		"UPDATE ledger_entries SET amount_micros = 1",
		"DELETE FROM ledger_entries",
		"TRUNCATE ledger_entries",
	} {
		expect(t, owner, restrictViolation, "append-only", statement)
	}
}

// One closed version of each kind in the year 2000, with the approval request %s.
var oldVersions = map[string]string{
	"provider_price_versions": `
		INSERT INTO provider_price_versions (id, provider_model_id, input_usd_per_mtok, output_usd_per_mtok,
		                                     effective_from, effective_to, source, approval_request_id, created_by)
		SELECT gen_random_uuid(), provider_model_id, 1, 1, '2000-01-01Z', '2000-02-01Z', 'test', %s, created_by
		  FROM provider_price_versions WHERE source <> 'test'`,
	"model_price_versions": `
		INSERT INTO model_price_versions (id, model_id, pricing_mode, input_usd_per_mtok, output_usd_per_mtok,
		                                  effective_from, effective_to, approval_request_id, created_by)
		SELECT gen_random_uuid(), model_id, 'fixed', 1, 1, '2000-01-01Z', '2000-02-01Z', %s, created_by
		  FROM model_price_versions WHERE effective_to IS NULL`,
	"fx_rates": `
		INSERT INTO fx_rates (id, base_currency, quote_currency, mid_rate, spread_bps, rate,
		                      effective_from, effective_to, source, approval_request_id, created_by)
		SELECT gen_random_uuid(), 'USD', 'BDT', 120, 250, 123, '2000-01-01Z', '2000-02-01Z', 'test', %s, created_by
		  FROM fx_rates WHERE source <> 'test'`,
}

func TestVersionsNeedAnApprovedRequestOfTheRightKind(t *testing.T) {
	_, app := seeded(t)
	for table, insert := range oldVersions {
		kind, otherKind := "price_change", "fx_change"
		if table == "fx_rates" {
			kind, otherKind = otherKind, kind
		}
		request := func(kind, status string) (statement, id string) {
			id = query[string](t, app, "SELECT gen_random_uuid()::text")[0]
			return fmt.Sprintf(`
				INSERT INTO approval_requests (id, kind, subject_type, payload, reason, status,
				                               requested_by, decided_by, decided_at, single_operator)
				SELECT '%s', '%s', 'test', '{}', 'test', '%s', id, id, now(), true FROM staff_users`, id, kind, status), "'" + id + "'"
		}
		expect(t, app, checkViolation, "approved request", fmt.Sprintf(insert, "NULL"))
		expect(t, app, checkViolation, "approved request", fmt.Sprintf(insert, "gen_random_uuid()"))
		for _, status := range []string{"pending", "rejected", "cancelled", "expired"} {
			statement, id := request(kind, status)
			expect(t, app, checkViolation, "approved request", statement, fmt.Sprintf(insert, id))
		}
		statement, id := request(otherKind, "approved")
		expect(t, app, checkViolation, "approved request", statement, fmt.Sprintf(insert, id))
		statement, id = request(kind, "approved")
		expect(t, app, "", "", statement, fmt.Sprintf(insert, id))
		// The same period again.
		expect(t, app, exclusionViolation, table+"_no_overlap", fmt.Sprintf(insert, id))
	}
}

func TestVersionsCanOnlyBeClosedOnce(t *testing.T) {
	owner, app := seeded(t)
	for table, column := range map[string]string{
		"provider_price_versions": "input_usd_per_mtok",
		"model_price_versions":    "input_usd_per_mtok",
		"fx_rates":                "effective_from",
	} {
		change := "UPDATE " + table + " SET " + column + " = " + column
		expect(t, app, noPrivilege, "", change)
		expect(t, app, noPrivilege, "", "DELETE FROM "+table)
		expect(t, owner, restrictViolation, "immutable", change)
		expect(t, owner, restrictViolation, "immutable", "DELETE FROM "+table)
		expect(t, owner, restrictViolation, "immutable",
			"UPDATE "+table+" SET effective_to = now() + interval '1 day', created_at = now() - interval '1 day'")
		expect(t, app, checkViolation, table+"_range_check", "UPDATE "+table+" SET effective_to = effective_from")
		expect(t, app, "", "", "UPDATE "+table+" SET effective_to = now() + interval '1 day'")
		expect(t, app, restrictViolation, "immutable", "UPDATE "+table+" SET effective_to = now() + interval '2 days'")
		expect(t, app, restrictViolation, "immutable", "UPDATE "+table+" SET effective_to = NULL")
	}
}

func TestLedgerTransactionsMustBalance(t *testing.T) {
	_, app := seeded(t)
	header := func(key string) string {
		return `INSERT INTO ledger_transactions (id, type, idempotency_key, reference_type)
		        VALUES (md5('` + key + `')::uuid, 'usage_capture', '` + key + `', 'test')`
	}
	entry := func(key, kind, direction string, amount int, currency string) string {
		return fmt.Sprintf(`INSERT INTO ledger_entries (id, transaction_id, account_id, direction, amount_micros, currency)
		                    SELECT gen_random_uuid(), md5('%s')::uuid, id, '%s', %d, '%s'
		                      FROM ledger_accounts WHERE kind = '%s'`, key, direction, amount, currency, kind)
	}
	const wallet, revenue = "customer_wallet", "revenue_usage"

	expect(t, app, "", "", header("good"), entry("good", wallet, "debit", 5, "BDT"), entry("good", revenue, "credit", 5, "BDT"))
	expect(t, app, uniqueViolation, "idempotency_key",
		strings.Replace(header("good"), "md5('good')::uuid", "gen_random_uuid()", 1))
	expect(t, app, checkViolation, "has no entries", header("empty"))
	expect(t, app, checkViolation, "not balanced", header("single"), entry("single", wallet, "debit", 5, "BDT"))
	expect(t, app, checkViolation, "not balanced", header("unequal"),
		entry("unequal", wallet, "debit", 5, "BDT"), entry("unequal", revenue, "credit", 4, "BDT"))
	expect(t, app, checkViolation, "not balanced", header("same side"),
		entry("same side", wallet, "debit", 5, "BDT"), entry("same side", revenue, "debit", 5, "BDT"))
	expect(t, app, checkViolation, "not balanced", entry("good", revenue, "credit", 5, "BDT"))
	expect(t, app, checkViolation, "amount_micros", header("zero"), entry("zero", wallet, "debit", 0, "BDT"))
	expect(t, app, foreignKeyMissing, "account_id_currency_fkey", header("currency"), entry("currency", wallet, "debit", 5, "USD"))

	// Equal totals in two currencies are not a balance.
	expect(t, app, checkViolation, "not balanced",
		`INSERT INTO ledger_accounts (id, kind, currency, normal_side) VALUES (gen_random_uuid(), 'rounding', 'USD', 'debit')`,
		header("mixed"), entry("mixed", wallet, "debit", 5, "BDT"),
		strings.Replace(entry("mixed", "rounding", "credit", 5, "USD"), "WHERE", "WHERE currency = 'USD' AND", 1))

	expect(t, app, checkViolation, "approval_check", strings.Replace(header("free"), "usage_capture", "goodwill_credit", 1))
	expect(t, app, checkViolation, "reversal_check", strings.Replace(header("undo"), "usage_capture", "reversal", 1))
}

func TestConstraints(t *testing.T) {
	_, app := seeded(t)
	reservation := func(columns, values string) string {
		return `INSERT INTO wallet_reservations (id, wallet_id, request_id, original_amount_micros, amount_micros,
		                                         price_snapshot, expires_at` + columns + `)
		        SELECT gen_random_uuid(), id, md5('request')::uuid, 10, 10, '{}', now()` + values + ` FROM wallets`
	}
	for _, c := range []struct{ code, constraint, statement string }{
		{checkViolation, "wallets_reserved_micros_check", "UPDATE wallets SET reserved_micros = -1"},
		{checkViolation, "wallets_non_refundable_micros_check", "UPDATE wallets SET non_refundable_micros = -1"},
		{"", "", "UPDATE wallets SET balance_micros = -1"}, // possible after an overage
		{uniqueViolation, "wallets_org_id_currency_key",
			"INSERT INTO wallets (id, org_id, currency) SELECT gen_random_uuid(), org_id, currency FROM wallets"},

		{"", "", reservation("", "")},
		{uniqueViolation, "wallet_reservations_request_id_key", reservation("", "")},
		{checkViolation, "wallet_reservations_amount_check", "UPDATE wallet_reservations SET amount_micros = 11"},
		{checkViolation, "wallet_reservations_close", "UPDATE wallet_reservations SET status = 'released'"},
		{checkViolation, "wallet_reservations_captured_check",
			"UPDATE wallet_reservations SET status = 'captured', closed_at = now(), closed_by = 'inline'"},

		{uniqueViolation, "ledger_accounts_kind_wallet_id_ref_currency_key",
			`INSERT INTO ledger_accounts (id, kind, currency, normal_side)
			 VALUES (gen_random_uuid(), 'revenue_usage', 'BDT', 'credit')`},
		{foreignKeyMissing, "ledger_accounts_wallet_id_currency_fkey",
			`INSERT INTO ledger_accounts (id, kind, wallet_id, currency, normal_side)
			 SELECT gen_random_uuid(), 'customer_wallet', id, 'USD', 'credit' FROM wallets`},

		{checkViolation, "approval_requests_maker_checker_check", "UPDATE approval_requests SET single_operator = false"},
		{checkViolation, "approval_requests_decision_check", "UPDATE approval_requests SET decided_at = NULL"},
		{checkViolation, "approval_requests_amount_currency_check",
			"UPDATE approval_requests SET currency = NULL WHERE amount_micros IS NOT NULL"},
		{notNullViolation, "secret_hash", "UPDATE api_keys SET secret_hash = NULL"},
		{checkViolation, "api_keys_scopes_check", "UPDATE api_keys SET scopes = '{admin}'"},
		{checkViolation, "api_keys_revoked_check", "UPDATE api_keys SET status = 'revoked'"},
		{checkViolation, "provider_models_cancel_check", "UPDATE provider_models SET on_disconnect = 'cancel'"},
		{checkViolation, "model_routes_probed_check", "UPDATE model_routes SET last_probe_at = NULL"},
		{uniqueViolation, "model_routes_active_model_id_key",
			`INSERT INTO model_routes (id, model_id, provider_model_id, gateway_profile_id, status, last_probe_at)
			 SELECT gen_random_uuid(), model_id, provider_model_id, gateway_profile_id, status, now() FROM model_routes`},
		{checkViolation, "model_price_versions_mode_check",
			strings.Replace(fmt.Sprintf(oldVersions["model_price_versions"], "approval_request_id"), "'fixed'", "'cost_plus'", 1)},
		{checkViolation, "fx_rates_rate_check",
			strings.Replace(fmt.Sprintf(oldVersions["fx_rates"], "approval_request_id"), "123", "125", 1)},
	} {
		expect(t, app, c.code, c.constraint, c.statement)
	}
}

func TestMoneyIsNeverFloatingPoint(t *testing.T) {
	owner, _ := seeded(t)
	const columns = `
		SELECT c.relname || '.' || a.attname || ' ' || format_type(a.atttypid, a.atttypmod)
		  FROM pg_attribute a JOIN pg_class c ON c.oid = a.attrelid
		 WHERE c.relnamespace = 'public'::regnamespace AND c.relkind IN ('r', 'p') AND a.attnum > 0 AND NOT a.attisdropped
		   AND NOT c.relispartition AND `
	for _, c := range []struct{ name, condition string }{
		{"floating-point columns", `a.atttypid IN ('real'::regtype, 'double precision'::regtype)`},
		{"*_micros columns that are not bigint", `a.attname LIKE '%\_micros' AND a.atttypid <> 'bigint'::regtype`},
		{"price and rate columns that are not numeric(20,10)",
			`(a.attname LIKE '%usd%' OR a.attname IN ('rate', 'mid_rate')) AND format_type(a.atttypid, a.atttypmod) <> 'numeric(20,10)'`},
		// A reservation takes its currency from its wallet.
		{"amounts without a currency", `a.attname LIKE '%\_micros' AND c.relname <> 'wallet_reservations' AND NOT EXISTS (
			SELECT FROM pg_attribute WHERE attrelid = c.oid AND attname = 'currency' AND atttypid = 'bpchar'::regtype)`},
	} {
		if found := query[string](t, owner, columns+c.condition); len(found) > 0 {
			t.Errorf("%s: %v", c.name, found)
		}
	}
}
