//go:build integration

package migrations_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/google/uuid"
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

// seeded returns connections of the owner, of the role of staff and of the role of customers to a
// migrated database that holds the development seed. What a constraint refuses is tried as the owner
// where neither of the others may write the table at all.
func seeded(t *testing.T) (owner, staff, app *pgx.Conn) {
	t.Helper()
	roles, owner := seededRoles(t)
	return owner, migrationstest.Connect(t, roles.Staff), migrationstest.Connect(t, roles.App)
}

// seededRoles is seeded for a test that also needs the role of the background jobs.
func seededRoles(t *testing.T) (dbtest.Roles, *pgx.Conn) {
	t.Helper()
	roles := migrationstest.New(t)
	owner := migrationstest.Connect(t, roles.Owner)
	if _, err := devseed.Run(t.Context(), owner, config.NewSecret("dev-only-test-pepper")); err != nil {
		t.Fatal(err)
	}
	return roles, owner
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
				UNION SELECT 'setting ' || key || ':' || xmin FROM system_settings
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

func TestApplicationRoleCannotChangeTheSchemaOrTheLedger(t *testing.T) {
	owner, _, app := seeded(t)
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
		"UPDATE ledger_accounts SET kind = 'revenue_byok_fee' WHERE kind = 'promo_expense'",
		"UPDATE ledger_accounts SET wallet_id = wallet_id",
		"DELETE FROM ledger_accounts WHERE kind = 'rounding'",
		"UPDATE ledger_transactions SET description = 'changed'",
		"DELETE FROM ledger_transactions",
		"UPDATE ledger_entries SET amount_micros = 1",
		"DELETE FROM ledger_entries",
		"UPDATE usage_records SET charge_micros = 0",
		"DELETE FROM usage_records",
		"DELETE FROM wallet_reservations",
		"UPDATE wallet_reservations SET wallet_id = wallet_id",
		"UPDATE wallet_reservations SET amount_micros = 0",
		"UPDATE wallet_reservations SET price_snapshot = '{}'",
		"UPDATE wallet_reservations SET expires_at = now()",
		"UPDATE wallet_reservations SET status = 'held', request_id = request_id", // one allowed column does not help
		"ALTER TABLE wallet_reservations DISABLE TRIGGER transition",
		"DELETE FROM inference_requests",
		"UPDATE inference_requests SET org_id = org_id",
		"UPDATE inference_requests SET attempt_id = gen_random_uuid()",
		"UPDATE inference_requests SET output_cap = 1",
		"UPDATE inference_requests SET created_at = now()",
		"UPDATE outbox_events SET payload = '{}'",
		"UPDATE reconciliation_runs SET kind = 'margin'",
		"UPDATE reconciliation_items SET status = 'ignored'",
		"DELETE FROM reconciliation_items",
		"UPDATE ledger_balance_checkpoints SET balance_micros = 0",
		"DELETE FROM ledger_balance_checkpoints",
		"UPDATE system_settings SET value = '0'",
		"INSERT INTO system_settings (key, value) VALUES ('platform_output_cap', '1')",
		"DELETE FROM wallets",
		"UPDATE wallets SET id = gen_random_uuid()",
		"UPDATE wallets SET org_id = org_id",
		"UPDATE wallets SET currency = 'USD'",
		"UPDATE wallets SET status = 'closed'",
		"UPDATE wallets SET low_balance_threshold_micros = 1",
		"UPDATE wallets SET created_at = now()",
		"UPDATE wallets SET balance_micros = 0, org_id = org_id", // one allowed column does not help
		"DELETE FROM migration.history",
		"DELETE FROM users",
		"UPDATE users SET email = 'other@example.invalid'",
		"DELETE FROM api_keys",
		"UPDATE api_keys SET org_id = org_id",
		"UPDATE api_keys SET created_by = created_by",
		"UPDATE api_keys SET key_prefix = 'aaaaaaaaaaaa'",
		"UPDATE sessions SET user_id = user_id",
		"UPDATE organization_members SET user_id = user_id",
		"UPDATE org_notification_settings SET low_balance_last_sent_at = NULL",
		"DELETE FROM staff_users",
		"UPDATE staff_users SET email = 'other@example.invalid'",
		"UPDATE staff_users SET created_by = NULL",
		"UPDATE staff_sessions SET staff_user_id = staff_user_id",
		"DELETE FROM approval_requests",
		"UPDATE approval_requests SET payload = '{}'",
		"UPDATE approval_requests SET requested_by = requested_by",
		"UPDATE idempotency_keys SET request_hash = ''",
		"UPDATE audit_logs SET action = 'changed'",
		"DELETE FROM audit_logs",
		"TRUNCATE audit_logs",
		"INSERT INTO audit_logs (id, seq, actor_type, action, target_type) VALUES (gen_random_uuid(), 9, 'system', 'a', 'b')",
		"ALTER TABLE audit_logs DISABLE TRIGGER chain",
		"SELECT FROM audit_chain FOR UPDATE",
		"UPDATE audit_chain SET seq = 0",
		"UPDATE audit_head_exports SET seq = 1",
		"DELETE FROM audit_head_exports",
		"UPDATE security_events SET kind = 'staff_login'",
		"DELETE FROM security_events",
	} {
		expect(t, app, noPrivilege, "", statement)
	}
	// The owner has the privilege and is stopped by the triggers.
	for _, statement := range []string{
		"UPDATE ledger_accounts SET kind = 'revenue_byok_fee' WHERE kind = 'promo_expense'",
		"DELETE FROM ledger_accounts WHERE kind = 'rounding'",
		"TRUNCATE ledger_accounts, ledger_transactions, ledger_entries, usage_records, reconciliation_items, ledger_balance_checkpoints",
		"UPDATE ledger_transactions SET description = 'changed'",
		"DELETE FROM ledger_transactions",
		"TRUNCATE ledger_transactions, ledger_entries, usage_records, reconciliation_items, ledger_balance_checkpoints",
		"UPDATE ledger_entries SET amount_micros = 1",
		"DELETE FROM ledger_entries",
		"TRUNCATE ledger_entries, ledger_balance_checkpoints",
		"UPDATE audit_logs SET action = 'changed'",
		"DELETE FROM audit_logs",
		"TRUNCATE audit_logs, audit_head_exports",
		"UPDATE audit_head_exports SET seq = 1",
		"DELETE FROM audit_head_exports",
		"TRUNCATE audit_head_exports",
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

// approvalRequest returns the statement that creates a decided request, and its id as a
// SQL literal.
func approvalRequest(kind, status string) (statement, id string) {
	id = "'" + uuid.NewString() + "'"
	return fmt.Sprintf(`
		INSERT INTO approval_requests (id, kind, subject_type, payload, reason, status,
		                               requested_by, decided_by, decided_at, single_operator)
		SELECT %s, '%s', 'test', '{}', 'test', '%s', id, id, now(), true FROM staff_users`, id, kind, status), id
}

func TestVersionsNeedAnApprovedRequestOfTheRightKind(t *testing.T) {
	owner, _, _ := seeded(t)
	for table, insert := range oldVersions {
		kind, otherKind := "price_change", "fx_change"
		if table == "fx_rates" {
			kind, otherKind = otherKind, kind
		}
		expect(t, owner, checkViolation, "approved request", fmt.Sprintf(insert, "NULL"))
		expect(t, owner, checkViolation, "approved request", fmt.Sprintf(insert, "gen_random_uuid()"))
		for _, status := range []string{"pending", "rejected", "cancelled", "expired"} {
			statement, id := approvalRequest(kind, status)
			expect(t, owner, checkViolation, "approved request", statement, fmt.Sprintf(insert, id))
		}
		statement, id := approvalRequest(otherKind, "approved")
		expect(t, owner, checkViolation, "approved request", statement, fmt.Sprintf(insert, id))
		statement, id = approvalRequest(kind, "approved")
		expect(t, owner, "", "", statement, fmt.Sprintf(insert, id))
		// The same request again, for a later period, and the same period with another request.
		later := strings.NewReplacer("2000-01-01Z", "2000-02-01Z", "2000-02-01Z", "2000-03-01Z").Replace(insert)
		expect(t, owner, uniqueViolation, table+"_approval_request_id_key", fmt.Sprintf(later, id))
		statement, id = approvalRequest(kind, "approved")
		expect(t, owner, exclusionViolation, table+"_no_overlap", statement, fmt.Sprintf(insert, id))
	}
}

func TestOnlyTheEndOfAVersionChanges(t *testing.T) {
	owner, staff, app := seeded(t)
	for table, column := range map[string]string{
		"provider_price_versions": "input_usd_per_mtok",
		"model_price_versions":    "input_usd_per_mtok",
		"fx_rates":                "effective_from",
	} {
		change := "UPDATE " + table + " SET " + column + " = " + column
		expect(t, app, noPrivilege, "", change)
		expect(t, staff, noPrivilege, "", change)
		expect(t, app, noPrivilege, "", "DELETE FROM "+table)
		expect(t, staff, noPrivilege, "", "DELETE FROM "+table)
		expect(t, owner, restrictViolation, "immutable", "UPDATE "+table+" SET created_at = now() - interval '1 day'")
		expect(t, owner, restrictViolation, "immutable", "DELETE FROM "+table)
		expect(t, owner, restrictViolation, "immutable",
			"UPDATE "+table+" SET effective_to = now() + interval '1 day', created_at = now() - interval '1 day'")

		// The end moves and goes away again, but it is never in the past, and nothing brings back what has ended.
		end := func(to string) string { return "UPDATE " + table + " SET effective_to = " + to }
		expect(t, staff, "", "", end("now() + interval '1 day'"), end("now() + interval '2 days'"), end("NULL"))
		for _, past := range []string{"effective_from", "now() - interval '1 microsecond'"} {
			expect(t, staff, restrictViolation, "immutable", end(past))
		}
		expect(t, staff, "", "", end("now()"))
		for _, to := range []string{"NULL", "now()", "now() + interval '1 day'", "effective_to"} {
			expect(t, staff, restrictViolation, "immutable", end(to))
		}
	}
}

// What takes the place of a present version, and what does not.
func TestAPlannedVersionIsWithdrawn(t *testing.T) {
	roles, owner := seededRoles(t)
	staff, other := migrationstest.Connect(t, roles.Staff), migrationstest.Connect(t, roles.Staff)
	for table, insert := range oldVersions {
		kind := "price_change"
		if table == "fx_rates" {
			kind = "fx_change"
		}
		// The next versions copy the seeded one, from a time to no end.
		version := func(from string) []string {
			statement, id := approvalRequest(kind, "approved")
			return []string{statement, fmt.Sprintf(strings.NewReplacer("'2000-01-01Z'", from, "'2000-02-01Z'", "NULL",
				"WHERE effective_to IS NULL", "ORDER BY effective_from LIMIT 1").Replace(insert), id)}
		}
		run := func(conn *pgx.Conn, code, message string, from string, before ...string) {
			t.Helper()
			statements := version(from)
			expect(t, owner, "", "", statements[0]) // staff ask, and only the owner may write a decided request at once
			expect(t, conn, code, message, append(before, statements[1])...)
		}
		const planned = "date_trunc('day', now()) + interval '10 days'"
		state := func() string {
			return query[string](t, owner, "SELECT string_agg(CASE WHEN effective_to IS NULL THEN 'open' WHEN effective_to = effective_from THEN 'withdrawn' "+
				"ELSE 'ends' END, ' ' ORDER BY effective_from, created_at) FROM "+table)[0]
		}
		end := func(which, to string) string {
			return "UPDATE " + table + " SET effective_to = " + to + " WHERE effective_from " + which + " now()"
		}

		run(staff, exclusionViolation, table+"_no_overlap", "now()")
		run(staff, exclusionViolation, table+"_no_overlap", planned)
		run(staff, "", "", planned, end("<=", planned))
		// Nothing fits on the planned version or before its end, and the present one does not grow into it.
		run(staff, exclusionViolation, table+"_no_overlap", planned+" + interval '1 day'")
		run(staff, exclusionViolation, table+"_no_overlap", "now()", end("<=", "now()"))
		expect(t, staff, exclusionViolation, table+"_no_overlap", end("<=", "NULL"))
		expect(t, staff, exclusionViolation, table+"_no_overlap", end("<=", planned+" + interval '1 second'"))
		if got := state(); got != "ends open" {
			t.Errorf("%s: %s", table, got)
		}
		// Withdrawn: it ends where it begins. The present one goes on, and another plan fits.
		expect(t, staff, "", "", end(">", "effective_from"), end("<=", "NULL"))
		for _, to := range []string{"NULL", "effective_from + interval '1 day'"} {
			expect(t, staff, restrictViolation, "immutable", end(">", to))
		}
		if got := state(); got != "open withdrawn" {
			t.Errorf("%s: %s", table, got)
		}

		// Two transactions that write a version for the same time: the second one waits and is refused.
		first, second := version("now()"), version("now()")
		expect(t, owner, "", "", first[0], second[0])
		expect(t, staff, "", "", end("<=", "now()"))
		tx, err := staff.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(t.Context(), first[1]); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() {
			_, err := other.Exec(t.Context(), second[1])
			done <- err
		}()
		blocked(t, owner, other)
		if err := tx.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := <-done; err == nil || !strings.Contains(err.Error(), exclusionViolation) {
			t.Errorf("%s: the second of two versions for the same time: %v", table, err)
		}
	}
}

// Two kinds of ledger account.
const wallet, revenue = "customer_wallet", "revenue_usage"

// header inserts a ledger transaction whose id is derived from the key.
func header(key string) string {
	return `INSERT INTO ledger_transactions (id, type, idempotency_key, reference_type)
	        VALUES (md5('` + key + `')::uuid, 'usage_capture', '` + key + `', 'test')`
}

// entry inserts an entry of that transaction on the account of the kind. On a customer's
// wallet it carries a balance, as every such entry has to.
func entry(key, kind, direction string, amount int, currency string) string {
	balance := "NULL"
	if kind == wallet {
		balance = "0"
	}
	return fmt.Sprintf(`INSERT INTO ledger_entries (id, transaction_id, account_id, direction, amount_micros, currency,
	                                                wallet_balance_after_micros)
	                    SELECT gen_random_uuid(), md5('%s')::uuid, id, '%s', %d, '%s', %s
	                      FROM ledger_accounts WHERE kind = '%s'`, key, direction, amount, currency, balance, kind)
}

func TestLedgerTransactionsMustBalance(t *testing.T) {
	owner, _, app := seeded(t)

	expect(t, app, "", "", header("good"), entry("good", wallet, "debit", 5, "BDT"), entry("good", revenue, "credit", 5, "BDT"))
	expect(t, app, uniqueViolation, "idempotency_key",
		strings.Replace(header("good"), "md5('good')::uuid", "gen_random_uuid()", 1))
	expect(t, app, checkViolation, "has no entries", header("empty"))
	expect(t, app, checkViolation, "not balanced", header("single"), entry("single", wallet, "debit", 5, "BDT"))
	expect(t, app, checkViolation, "not balanced", header("unequal"),
		entry("unequal", wallet, "debit", 5, "BDT"), entry("unequal", revenue, "credit", 4, "BDT"))
	expect(t, app, checkViolation, "not balanced", header("same side"),
		entry("same side", wallet, "debit", 5, "BDT"), entry("same side", revenue, "debit", 5, "BDT"))
	expect(t, app, checkViolation, "amount_micros", header("zero"), entry("zero", wallet, "debit", 0, "BDT"))
	expect(t, app, foreignKeyMissing, "account_id_currency_fkey", header("currency"), entry("currency", wallet, "debit", 5, "USD"))

	// Equal totals in two currencies are not a balance.
	expect(t, app, checkViolation, "not balanced",
		`INSERT INTO ledger_accounts (id, kind, currency, normal_side) VALUES (gen_random_uuid(), 'rounding', 'USD', 'debit')`,
		header("mixed"), entry("mixed", wallet, "debit", 5, "BDT"),
		strings.Replace(entry("mixed", "rounding", "credit", 5, "USD"), "WHERE", "WHERE currency = 'USD' AND", 1))

	expect(t, owner, checkViolation, "approval_check", strings.Replace(header("free"), "usage_capture", "goodwill_credit", 1))
	expect(t, owner, checkViolation, "reversal_check", strings.Replace(header("undo"), "usage_capture", "reversal", 1))
}

func TestNothingIsAddedToACommittedLedgerTransaction(t *testing.T) {
	owner, _, app := seeded(t)
	debit := func(key string) string { return entry(key, wallet, "debit", 5, "BDT") }
	credit := func(key string) string { return entry(key, revenue, "credit", 5, "BDT") }

	expect(t, app, "", "", header("good"), debit("good"), credit("good"))
	const closed = "another database transaction"
	for _, conn := range []*pgx.Conn{app, owner} {
		expect(t, conn, restrictViolation, closed, debit("good"), credit("good")) // balanced
		expect(t, conn, restrictViolation, closed, credit("good"))
		expect(t, conn, restrictViolation, closed, "SAVEPOINT a", debit("good"), credit("good"))
	}
	expect(t, app, restrictViolation, closed, debit("no header"), credit("no header"))

	// Savepoints do not separate a header from its entries.
	expect(t, app, "", "", header("before"), "SAVEPOINT a", debit("before"), "RELEASE a", credit("before"))
	expect(t, app, "", "", "SAVEPOINT a", header("inside"), "RELEASE a", debit("inside"), "SAVEPOINT b", credit("inside"))
	expect(t, app, "", "", header("retried"), "SAVEPOINT a", debit("retried"), "ROLLBACK TO a", debit("retried"), credit("retried"))
	expect(t, app, "", "", "SAVEPOINT a", header("again"), debit("again"), "ROLLBACK TO a",
		header("again"), debit("again"), credit("again"))

	// The writer cannot choose the stored transaction id, not even the owner.
	expect(t, owner, "", "",
		strings.NewReplacer("(id, type", "(created_xid, id, type", "VALUES (", "VALUES ('1', ").Replace(header("forged")),
		debit("forged"), credit("forged"))
	expect(t, app, restrictViolation, closed, debit("forged"), credit("forged"))

	if got := query[string](t, app, `SELECT string_agg(DISTINCT n::text, ',') FROM (
			SELECT sum(amount_micros) AS n FROM ledger_entries JOIN ledger_transactions h ON h.id = transaction_id
			 WHERE h.type = 'usage_capture' GROUP BY transaction_id) AS totals`)[0]; got != "10" {
		t.Errorf("totals of the transactions: %s, want 10 each", got)
	}
}

func TestLedgerPostingsNeedAnApprovedRequestOfTheRightKind(t *testing.T) {
	owner, _, _ := seeded(t) // the only role that posts more than usage
	n := 0
	// posting returns a balanced transaction of the type with the approval request.
	posting := func(kind, approval string) []string {
		n++
		key := fmt.Sprint(kind, n)
		reversed := "NULL"
		if kind == "reversal" {
			reversed = "(SELECT id FROM ledger_transactions WHERE type = 'goodwill_credit' LIMIT 1)"
		}
		return []string{
			fmt.Sprintf(`INSERT INTO ledger_transactions (id, type, idempotency_key, reference_type, reverses_transaction_id, approval_request_id)
			             VALUES (md5('%[1]s')::uuid, '%[2]s', '%[1]s', 'test', %[3]s, %[4]s)`, key, kind, reversed, approval),
			entry(key, wallet, "debit", 5, "BDT"), entry(key, revenue, "credit", 5, "BDT"),
		}
	}
	approvals := []string{"manual_topup", "wallet_adjustment", "goodwill_credit", "refund", "price_change", "fx_change", "org_limit_change"}
	const message = "approved request"
	for posted, want := range map[string]string{ // the kind of the request; empty when the type takes none
		"topup": "manual_topup", "refund": "refund", "refund_payout": "refund", "goodwill_credit": "goodwill_credit",
		"adjustment": "wallet_adjustment", "writeoff": "wallet_adjustment", "chargeback": "wallet_adjustment",
		"reversal": "wallet_adjustment", "usage_capture": "", "payout": "",
	} {
		for _, kind := range approvals {
			if kind != want {
				request, id := approvalRequest(kind, "approved")
				expect(t, owner, "", "", request)
				expect(t, owner, checkViolation, message, posting(posted, id)...)
			}
		}
		if want == "" {
			continue
		}
		for _, status := range []string{"pending", "rejected", "cancelled", "expired"} {
			request, id := approvalRequest(want, status)
			expect(t, owner, "", "", request)
			expect(t, owner, checkViolation, message, posting(posted, id)...)
		}
		request, id := approvalRequest(want, "approved")
		expect(t, owner, "", "", request)
		expect(t, owner, "", "", posting(posted, id)...)
	}

	// The check runs at commit, so the decision and the posting may come in either order. A
	// decision cannot be withdrawn, not even by the transaction that made it.
	request, id := approvalRequest("refund", "pending")
	expect(t, owner, "", "", append(append([]string{request}, posting("refund", id)...),
		"UPDATE approval_requests SET status = 'approved' WHERE id = "+id)...)
	request, id = approvalRequest("refund", "approved")
	expect(t, owner, restrictViolation, "is approved", append(append([]string{request}, posting("refund", id)...),
		"UPDATE approval_requests SET status = 'cancelled' WHERE id = "+id)...)

	// Postings of the system and customer top-up claims carry no request.
	for _, posted := range []string{"usage_capture", "topup", "payout", "refund_payout", "chargeback"} {
		expect(t, owner, "", "", posting(posted, "NULL")...)
	}
	for _, posted := range []string{"adjustment", "goodwill_credit", "refund", "writeoff"} {
		expect(t, owner, checkViolation, "approval_check", posting(posted, "NULL")...)
	}
}

func TestLedgerAccountsFollowTheChartOfAccounts(t *testing.T) {
	owner, _, app := seeded(t)
	const second = `INSERT INTO ledger_accounts (id, kind, wallet_id, ref, currency, normal_side)
	                SELECT gen_random_uuid(), 'customer_wallet', id, %s, currency, 'credit' FROM wallets`
	expect(t, app, checkViolation, "ledger_accounts_ref_check", fmt.Sprintf(second, "'second'"))
	expect(t, app, checkViolation, "ledger_accounts_ref_check", fmt.Sprintf(second, "''"))
	expect(t, app, uniqueViolation, "ledger_accounts_kind_wallet_id_ref_currency_key", fmt.Sprintf(second, "NULL"))

	// Another spelling of a currency or of a payment provider does not make another account.
	account := func(kind, ref, currency, side string) string {
		return fmt.Sprintf(`INSERT INTO ledger_accounts (id, kind, ref, currency, normal_side)
		                    VALUES (gen_random_uuid(), '%s', %s, '%s', '%s')`, kind, ref, currency, side)
	}
	for _, currency := range []string{"bdt", "Bdt", "BD", "", "BD1", "ＢDT"} {
		expect(t, app, checkViolation, "ledger_accounts_currency_check", account("revenue_usage", "NULL", currency, "credit"))
		expect(t, app, checkViolation, "wallets_currency_check",
			`INSERT INTO wallets (id, org_id, currency) SELECT gen_random_uuid(), org_id, '`+currency+`' FROM wallets`)
	}
	for _, ref := range []string{"", "Manual", " manual", "manual ", "manual\n"} {
		expect(t, app, checkViolation, "ledger_accounts_ref_check", account("gateway_clearing", "'"+ref+"'", "BDT", "debit"))
	}
	expect(t, app, uniqueViolation, "ledger_accounts_kind_wallet_id_ref_currency_key",
		account("gateway_clearing", "'manual'", "BDT", "debit"))
	expect(t, app, "", "", account("gateway_clearing", "'example_pay-2'", "BDT", "debit"))

	// The chart of docs/DATABASE_SCHEMA.md, section 4.6. Each account is tried in USD, which has none.
	expect(t, app, "", "", `INSERT INTO wallets (id, org_id, currency) SELECT gen_random_uuid(), org_id, 'USD' FROM wallets`)
	sides := map[string]string{
		"customer_wallet": "credit", "gateway_clearing": "debit", "bank_settlement": "debit", "payment_fee_expense": "debit",
		"tax_payable": "credit", "revenue_usage": "credit", "revenue_byok_fee": "credit", "promo_expense": "debit",
		"refund_payable": "credit", "chargeback_loss": "debit", "bad_debt_expense": "debit", "adjustment": "debit", "rounding": "debit",
	}
	for kind, side := range sides {
		account := func(ref, side string) string {
			return fmt.Sprintf(`INSERT INTO ledger_accounts (id, kind, wallet_id, ref, currency, normal_side)
			                    SELECT gen_random_uuid(), '%[1]s', CASE '%[1]s' WHEN 'customer_wallet' THEN id END, %[2]s, currency, '%[3]s'
			                      FROM wallets WHERE currency = 'USD'`, kind, ref, side)
		}
		ref, other := "NULL", map[string]string{"debit": "credit", "credit": "debit"}[side]
		if kind == "gateway_clearing" {
			ref = "'manual'"
		} else {
			expect(t, app, checkViolation, "ledger_accounts_ref_check", account("'x'", side))
		}
		expect(t, app, checkViolation, "ledger_accounts_normal_side_kind_check", account(ref, other))
		expect(t, app, "", "", account(ref, side))
	}
	const seededKinds = `SELECT count(DISTINCT kind) FROM ledger_accounts WHERE currency = 'BDT'`
	if got := query[int](t, owner, seededKinds)[0]; got != len(sides) {
		t.Errorf("%d kinds exist in BDT, the test knows %d", got, len(sides))
	}
}

// PostgreSQL sorts NaN above every number, so a lower bound alone lets it pass. Every
// numeric column must refuse it, including those that later migrations add.
func TestNumericColumnsRefuseNaN(t *testing.T) {
	owner, _, _ := seeded(t)
	expect(t, owner, "", "", `
		INSERT INTO usage_records (request_id, org_id, api_key_id, model_id, provider_model_id, billing_mode, usage_source,
		                           provider_cost_usd, list_price_usd, charge_micros, hold_micros, currency,
		                           fx_rate_id, provider_price_version_id, model_price_version_id)
		SELECT gen_random_uuid(), k.org_id, k.id, r.model_id, r.provider_model_id, 'managed', 'none', 0, 0, 0, 0, 'BDT',
		       f.id, p.id, m.id
		  FROM api_keys k, model_routes r, fx_rates f, provider_price_versions p, model_price_versions m`)
	columns := query[string](t, owner, `
		SELECT c.relname || ' ' || a.attname FROM pg_attribute a JOIN pg_class c ON c.oid = a.attrelid
		 WHERE c.relnamespace = 'public'::regnamespace AND c.relkind IN ('r', 'p') AND NOT c.relispartition
		   AND a.atttypid = 'numeric'::regtype AND a.attnum > 0 AND NOT a.attisdropped`)
	if len(columns) != 15 {
		t.Errorf("%d numeric columns, want 5 + 5 prices, 2 rates and 3 costs: %v", len(columns), columns)
	}
	// copied inserts a copy of the row that the seed made, with some columns changed. The
	// checks run before the unique and exclusion constraints, which a copy violates.
	copied := func(table, changes string) string {
		return fmt.Sprintf(`INSERT INTO %[1]s SELECT (jsonb_populate_record(t, '%[2]s')).* FROM %[1]s t`, table, changes)
	}
	for _, column := range columns {
		table, name, _ := strings.Cut(column, " ")
		expect(t, owner, checkViolation, table+"_not_nan_check", copied(table, `{"`+name+`": "NaN"}`))
	}
	// The rate check compares the two columns, and NaN equals NaN.
	expect(t, owner, checkViolation, "fx_rates_not_nan_check", copied("fx_rates", `{"mid_rate": "NaN", "rate": "NaN"}`))
	// Without a NaN, the same statement reaches the next constraint.
	expect(t, owner, exclusionViolation, "fx_rates_no_overlap",
		copied("fx_rates", `{"id": "`+uuid.NewString()+`"}`))
}

func TestConstraints(t *testing.T) {
	owner, _, _ := seeded(t)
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
		{notNullViolation, "secret_hash", "UPDATE api_keys SET secret_hash = NULL"},
		{checkViolation, "api_keys_scopes_check", "UPDATE api_keys SET scopes = '{admin}'"},
		{checkViolation, "api_keys_revoked_check", "UPDATE api_keys SET status = 'revoked'"},
		{checkViolation, "provider_models_cancel_check", "UPDATE provider_models SET on_disconnect = 'cancel'"},
		{checkViolation, "model_routes_probed_check", "UPDATE model_routes SET last_probe_at = NULL, last_probe_status = NULL"},
		{uniqueViolation, "model_routes_active_model_id_key",
			`INSERT INTO model_routes (id, model_id, provider_model_id, gateway_profile_id) SELECT gen_random_uuid(), model_id, provider_model_id, gateway_profile_id FROM model_routes;
			 UPDATE model_routes r SET last_probe_at = now(), last_probe_status = 'passed',
			        created_at = (SELECT max(created_at) FROM approval_requests) WHERE status = 'disabled';
			 UPDATE model_routes SET status = 'active'`},
		{checkViolation, "model_price_versions_mode_check",
			strings.Replace(fmt.Sprintf(oldVersions["model_price_versions"], "approval_request_id"), "'fixed'", "'cost_plus'", 1)},
		{checkViolation, "fx_rates_rate_check",
			strings.Replace(fmt.Sprintf(oldVersions["fx_rates"], "approval_request_id"), "123", "125", 1)},
	} {
		expect(t, owner, c.code, c.constraint, c.statement)
	}
	expect(t, owner, checkViolation, "approval_requests_amount_currency_check",
		"UPDATE approval_requests SET currency = NULL WHERE amount_micros IS NOT NULL")
	expect(t, owner, checkViolation, "wallet_reservations_amount_check", "UPDATE wallet_reservations SET amount_micros = 11")
	expect(t, owner, checkViolation, "wallet_reservations_amount_check", "UPDATE wallet_reservations SET amount_micros = -1")
}

func TestMoneyIsNeverFloatingPoint(t *testing.T) {
	owner, _, _ := seeded(t)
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
