//go:build integration

package migrations_test

import (
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/rtlbd/bdrouter/apps/core/internal/devseed"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/database/dbtest"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/migrate"
	"github.com/rtlbd/bdrouter/apps/core/migrations"
	"github.com/rtlbd/bdrouter/apps/core/migrations/migrationstest"
)

// request inserts a request in the status and returns its id. The changes are an UPDATE list.
func request(t *testing.T, conn *pgx.Conn, status, changes string) uuid.UUID {
	t.Helper()
	id := ids.New()
	expect(t, conn, "", "", fmt.Sprintf(`
		INSERT INTO inference_requests (id, org_id, api_key_id, model_id, provider_model_id, gateway_profile_id,
		                                endpoint, stream, status, attempt_id, output_cap)
		SELECT '%s', k.org_id, k.id, r.model_id, r.provider_model_id, r.gateway_profile_id,
		       'chat_completions', false, 'in_flight', gen_random_uuid(), 4096
		  FROM api_keys k, model_routes r`, id),
		fmt.Sprintf("UPDATE inference_requests SET status = '%s'%s WHERE id = '%s'", status, changes, id))
	return id
}

// hold inserts an open hold of 10 micros for a request.
func hold(t *testing.T, conn *pgx.Conn, requestID uuid.UUID) {
	t.Helper()
	expect(t, conn, "", "", fmt.Sprintf(`
		INSERT INTO wallet_reservations (id, wallet_id, request_id, original_amount_micros, amount_micros,
		                                 price_snapshot, lease_owner, lease_until, expires_at)
		SELECT gen_random_uuid(), id, '%s', 10, 10, '{"output_cap": 4096}', 'test', now(), now() FROM wallets`, requestID))
}

func closing(status, by string, requestID uuid.UUID) string {
	captured := "NULL"
	if status == "captured" {
		captured = "7"
	}
	return fmt.Sprintf(`UPDATE wallet_reservations SET status = '%s', closed_by = '%s', captured_micros = %s, closed_at = now()
	                     WHERE request_id = '%s'`, status, by, captured, requestID)
}

func TestHoldsFollowTheAllowedTransitions(t *testing.T) {
	owner, _, app := seeded(t)
	// The way to each status, and the closer that takes each allowed step.
	ways := map[string][]string{"held": nil, "captured": {"captured inline"}, "released": {"released inline"}, "expired": {"expired sweeper"}}
	allowed := map[string]string{
		"held captured": "inline worker", "held released": "inline worker staff", "held expired": "sweeper",
		"expired captured": "worker",
	}
	for from, steps := range ways {
		for to := range ways {
			for _, by := range []string{"inline", "worker", "sweeper", "staff"} {
				if from == to {
					continue
				}
				id := ids.New()
				hold(t, app, id)
				for _, step := range steps {
					status, closer, _ := strings.Cut(step, " ")
					expect(t, app, "", "", closing(status, closer, id))
				}
				statement := closing(to, by, id)
				if to == "held" {
					statement = fmt.Sprintf(`UPDATE wallet_reservations SET status = 'held', closed_by = NULL, closed_at = NULL,
					                                captured_micros = NULL WHERE request_id = '%s'`, id)
				}
				closers, listed := allowed[from+" "+to]
				for _, conn := range []*pgx.Conn{owner, app} { // the owner first: only a refused step may be tried twice
					switch {
					case listed && strings.Contains(" "+closers+" ", " "+by+" "):
						if conn == app {
							expect(t, conn, "", "", statement)
						}
					case to != "held" && !strings.Contains(" "+allowed["held "+to]+" ", " "+by+" "):
						expect(t, conn, checkViolation, "wallet_reservations_closer_status_check", statement)
					default:
						expect(t, conn, restrictViolation, "reservation", statement)
					}
				}
			}
		}
	}
}

func TestAHoldKeepsItsIdentityAndOnlyShrinks(t *testing.T) {
	owner, _, app := seeded(t)
	id := ids.New()
	hold(t, app, id)
	set := func(changes string) string {
		return fmt.Sprintf("UPDATE wallet_reservations SET %s WHERE request_id = '%s'", changes, id)
	}
	expect(t, app, "", "", set("lease_until = now() + interval '1 minute', lease_owner = 'other'"))
	for _, change := range []string{
		"id = gen_random_uuid()", "request_id = gen_random_uuid()", "original_amount_micros = 11", "price_snapshot = '{}'",
		"created_at = created_at - interval '1 second'",
	} {
		expect(t, owner, restrictViolation, "only its state may change", set(change))
	}
	expect(t, owner, restrictViolation, "must not change its amount",
		set("status = 'released', closed_by = 'worker', closed_at = now(), amount_micros = 9"))
	expect(t, owner, "", "", set("amount_micros = 9"))
	expect(t, owner, restrictViolation, "may only shrink", set("amount_micros = 10"))
	expect(t, owner, checkViolation, "wallet_reservations_captured_only_check", set("captured_micros = 1"))

	expect(t, app, "", "", closing("expired", "sweeper", id))
	for _, change := range []string{"amount_micros = 1", "lease_until = now() + interval '2 minutes'", "closed_at = closed_at + interval '1 second'"} {
		expect(t, owner, restrictViolation, "is closed", set(change))
	}
	expect(t, app, "", "", closing("captured", "worker", id))
	expect(t, app, restrictViolation, "is closed", set("captured_micros = 8"))
}

// The rule that a crash of Core never leads to an estimated charge rests on these checks:
// nothing but a finished success can carry the permission.
func TestOnlyASuccessCanAllowAnEstimate(t *testing.T) {
	_, _, app := seeded(t)
	inFlight := request(t, app, "in_flight", "")
	set := func(changes string) string {
		return fmt.Sprintf("UPDATE inference_requests SET %s WHERE id = '%s'", changes, inFlight)
	}
	const (
		parked   = "status = 'settling', settle_after = now()"
		complete = parked + ", settle_rule = 'estimate_allowed', output_estimate = 5, evidence_until = now(), pending_outcome = 'success'"
	)
	for _, rule := range []string{"estimate_allowed", "provider_usage_only", "manual_review"} {
		expect(t, app, checkViolation, "inference_requests_rule_check", set(
			"output_estimate = 5, evidence_until = now(), pending_outcome = 'success', settle_rule = '"+rule+"'"))
	}
	for _, change := range []string{
		"output_estimate = NULL", "evidence_until = NULL", "pending_outcome = NULL", "pending_outcome = 'timeout'",
		"pending_outcome = 'upstream_error'", "termination_cause = 'core_shutdown'",
	} {
		name, _, _ := strings.Cut(change, " ")
		without := make([]string, 0, 6)
		for _, part := range strings.Split(complete, ", ") {
			if !strings.HasPrefix(part, name+" ") {
				without = append(without, part)
			}
		}
		expect(t, app, checkViolation, "inference_requests_estimate_check", set(strings.Join(append(without, change), ", ")))
	}
	expect(t, app, checkViolation, "settle_rule", set(parked+", settle_rule = 'other'"))
	expect(t, app, checkViolation, "output_estimate", set("output_estimate = -1"))
	expect(t, app, checkViolation, "pending_outcome", set("pending_outcome = 'abandoned'"))
	for _, cause := range []string{"core_backstop_timeout", "core_idle_timeout", "core_shutdown", "gateway_connection_lost"} {
		expect(t, app, "", "", set("termination_cause = '"+cause+"'"))
	}
	for _, cause := range []string{"", "client_disconnect", "Core_Shutdown"} {
		expect(t, app, checkViolation, "inference_requests_termination_cause_check", set("termination_cause = '"+cause+"'"))
	}
	expect(t, app, "", "", set("termination_cause = NULL"), set(complete))
	// The permission cannot be combined with a cause later either.
	expect(t, app, checkViolation, "inference_requests_estimate_check", set("termination_cause = 'core_backstop_timeout'"))
	expect(t, app, "", "", set("settle_rule = 'manual_review'"))
}

func TestWalletEntriesCarryTheBalance(t *testing.T) {
	_, _, app := seeded(t)
	without := strings.Replace(entry("a", wallet, "debit", 5, "BDT"), "'BDT', 0", "'BDT', NULL", 1)
	with := strings.Replace(entry("b", revenue, "credit", 5, "BDT"), "'BDT', NULL", "'BDT', 0", 1)
	const message = "wallet_balance_after_micros"
	expect(t, app, checkViolation, message, header("a"), without, entry("a", revenue, "credit", 5, "BDT"))
	expect(t, app, checkViolation, message, header("b"), entry("b", wallet, "debit", 5, "BDT"), with)
	expect(t, app, "", "", header("c"), entry("c", wallet, "debit", 5, "BDT"), entry("c", revenue, "credit", 5, "BDT"))
}

func TestOutboxAndReconciliationConstraints(t *testing.T) {
	owner, _, _ := seeded(t)
	event := func(topic, payload string) string {
		return fmt.Sprintf("INSERT INTO outbox_events (id, topic, payload) VALUES (gen_random_uuid(), '%s', '%s')", topic, payload)
	}
	run := func(kind, status, window, finished string) string {
		return fmt.Sprintf(`INSERT INTO reconciliation_runs (id, kind, status, window_start, window_end, finished_at)
		                    VALUES (gen_random_uuid(), '%s', '%s', now(), now() + interval '%s', %s)`, kind, status, window, finished)
	}
	item := func(columns, values string) string {
		return fmt.Sprintf(`INSERT INTO reconciliation_items (id, subject_id%s) VALUES (gen_random_uuid(), 's'%s)`, columns, values)
	}
	const full = ", code, subject_type, severity"
	checkpoint := func(currency string) string {
		return fmt.Sprintf(`INSERT INTO ledger_balance_checkpoints (account_id, as_of_entry_id, balance_micros, currency)
		                    SELECT account_id, id, amount_micros, '%s' FROM ledger_entries`, currency)
	}
	for _, c := range []struct{ code, constraint, statement string }{
		{"", "", event("request_settled", `{"request_id": "x"}`)},
		{"", "", event("request_released", `{}`)},
		{checkViolation, "outbox_events_topic_check", event("other", `{}`)},
		{checkViolation, "outbox_events_payload_check", event("request_settled", `"x"`)},
		{"", "", "UPDATE outbox_events SET processed_at = now(), attempts = 1, available_at = now()"},
		{"", "", "DELETE FROM outbox_events"},

		{"", "", run("ledger_integrity", "running", "1 second", "NULL")},
		{"", "", run("request_settlement", "failed", "1 second", "now()")},
		{checkViolation, "reconciliation_runs_kind_check", run("other", "running", "1 second", "NULL")},
		{checkViolation, "reconciliation_runs_status_check", run("margin", "other", "1 second", "now()")},
		{checkViolation, "reconciliation_runs_window_check", run("margin", "running", "0 seconds", "NULL")},
		{checkViolation, "reconciliation_runs_finished_check", run("margin", "running", "1 second", "now()")},
		{checkViolation, "reconciliation_runs_finished_check", run("margin", "succeeded", "1 second", "NULL")},
		{"", "", `UPDATE reconciliation_runs SET status = 'succeeded', finished_at = now(), summary = '{"items": 0}'`},
		{checkViolation, "reconciliation_runs_summary_check", "UPDATE reconciliation_runs SET summary = '1'"},

		{"", "", item(full, ", 'hold_expired', 'inference_request', 'warning'")},
		{uniqueViolation, "reconciliation_items_open_key", item(full, ", 'hold_expired', 'inference_request', 'critical'")},
		{"", "", item(full, ", 'late_capture', 'inference_request', 'info'")},
		{"", "", item(full+", status, resolved_at", ", 'hold_expired', 'inference_request', 'info', 'resolved', now()")},
		{"", "", item(full+", delta_micros, currency", ", 'a', 'wallet', 'critical', -5, 'BDT'")},
		{checkViolation, "reconciliation_items_delta_currency_check", item(full+", delta_micros", ", 'b', 'wallet', 'critical', 5")},
		{checkViolation, "reconciliation_items_currency_check", item(full+", delta_micros, currency", ", 'b', 'wallet', 'critical', 5, 'bdt'")},
		{checkViolation, "reconciliation_items_code_check", item(full, ", 'Has spaces', 'wallet', 'info'")},
		{checkViolation, "reconciliation_items_subject_type_check", item(full, ", 'c', 'other', 'info'")},
		{checkViolation, "reconciliation_items_severity_check", item(full, ", 'c', 'wallet', 'other'")},
		{checkViolation, "reconciliation_items_status_check", item(full+", status, resolved_at", ", 'c', 'wallet', 'info', 'other', now()")},
		{checkViolation, "reconciliation_items_resolved_check", item(full+", status", ", 'c', 'wallet', 'info', 'ignored'")},
		{checkViolation, "reconciliation_items_resolved_check", item(full+", resolved_at", ", 'c', 'wallet', 'info', now()")},
		{checkViolation, "reconciliation_items_resolution_check",
			item(full+", resolved_by", ", 'c', 'wallet', 'info', (SELECT id FROM staff_users)")},
		{foreignKeyMissing, "reconciliation_items_run_id_fkey", item(full+", run_id", ", 'c', 'wallet', 'info', gen_random_uuid()")},

		{foreignKeyMissing, "ledger_balance_checkpoints_account_id_currency_fkey", checkpoint("USD")},
		{"", "", checkpoint("BDT")},
		{uniqueViolation, "ledger_balance_checkpoints_pkey", checkpoint("BDT")},
		{foreignKeyMissing, "ledger_balance_checkpoints_as_of_entry_id_fkey",
			"INSERT INTO ledger_balance_checkpoints SELECT account_id, gen_random_uuid(), 1, 'BDT' FROM ledger_entries LIMIT 1"},

		{checkViolation, "fx_rates_currency_check",
			strings.Replace(fmt.Sprintf(oldVersions["fx_rates"], "approval_request_id"), "'BDT'", "'bdt'", 1)},
	} {
		expect(t, owner, c.code, c.constraint, c.statement)
	}

	expect(t, owner, checkViolation, "approval_requests_currency_check", "UPDATE approval_requests SET currency = 'bdt', amount_micros = 1")

	usage := func(currency, listPrice string) string {
		return fmt.Sprintf(`
			INSERT INTO usage_records (request_id, org_id, api_key_id, model_id, provider_model_id, billing_mode, usage_source,
			                           provider_cost_usd, list_price_usd, charge_micros, hold_micros, currency,
			                           fx_rate_id, provider_price_version_id, model_price_version_id)
			SELECT gen_random_uuid(), k.org_id, k.id, r.model_id, r.provider_model_id, 'managed', 'none', 0, %s, 0, 0, '%s',
			       f.id, p.id, m.id
			  FROM api_keys k, model_routes r, fx_rates f, provider_price_versions p, model_price_versions m`, listPrice, currency)
	}
	expect(t, owner, checkViolation, "usage_records_currency_check", usage("bdt", "0"))
	expect(t, owner, checkViolation, "usage_records_list_price_check", usage("BDT", "-1"))
	expect(t, owner, "", "", usage("BDT", "0"))
}

func TestSettingsAreRefusedWhenCoreCannotUseThem(t *testing.T) {
	owner, _, app := seeded(t)
	const seededSettings = "SELECT string_agg(key || '=' || value, ' ' ORDER BY key) FROM system_settings"
	if got := query[string](t, app, seededSettings)[0]; got != "approval_lifetime_hours=168 "+
		"email_verification_required=true fx_max_age=168 inference_drain=false max_request_duration=300 platform_output_cap=32768 "+
		"price_guard_rail_bps=500 provider_spend_alarm_usd_micros=20000000 reservation_safety_bps=500 single_operator_daily_cap_micros=0" {
		t.Errorf("settings: %s", got)
	}
	for key, values := range map[string]struct{ good, bad []string }{
		"reservation_safety_bps": {[]string{"0", "10000"}, []string{"-1", "10001", "0.5"}},
		"platform_output_cap":    {[]string{"16", "2147483647"}, []string{"15", "2147483648"}},
		"max_request_duration":   {[]string{"1", "300"}, []string{"0", "301"}},

		"single_operator_daily_cap_micros": {[]string{"0", "9007199254740991"}, []string{"-1", "9007199254740992"}},
		"approval_lifetime_hours":          {[]string{"1", "720"}, []string{"0", "721"}},
		"fx_max_age":                       {[]string{"1", "720"}, []string{"0", "721", "1.5"}},
		"price_guard_rail_bps":             {[]string{"0", "5000"}, []string{"-1", "5001"}},
		"provider_spend_alarm_usd_micros":  {[]string{"1", "9007199254740991"}, []string{"0", "9007199254740992"}},
	} {
		update := func(value string) string {
			return fmt.Sprintf("UPDATE system_settings SET value = '%s' WHERE key = '%s'", value, key)
		}
		for _, value := range values.good {
			expect(t, owner, "", "", update(value))
		}
		for _, value := range append(values.bad, `"5"`, "null", "true", "{}", "[5]") {
			expect(t, owner, checkViolation, "system_settings_value_check", update(value))
		}
	}
	for value, code := range map[string]string{"true": "", "false": "", "1": checkViolation, "null": checkViolation, `"true"`: checkViolation} {
		for _, key := range []string{"email_verification_required", "inference_drain"} {
			expect(t, owner, code, "", fmt.Sprintf("UPDATE system_settings SET value = '%s' WHERE key = '%s'", value, key))
		}
	}
	expect(t, owner, checkViolation, "system_settings_value_check", "INSERT INTO system_settings (key, value) VALUES ('unknown', '1')")
}

// A database that Phase 1 filled has holds that nothing closed. The migrations leave the rows
// alone, the new checks accept them, and each of them can still be closed.
func TestHoldsOfPhase1SurviveTheMigrations(t *testing.T) {
	const lastOfPhase1 = 7
	roles := dbtest.NewWithRoles(t)
	owner := migrationstest.Connect(t, roles.Owner)
	all, err := migrate.Load(migrations.FS)
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	if _, err := migrate.Run(t.Context(), owner, all[:lastOfPhase1], log); err != nil {
		t.Fatal(err)
	}
	app := migrationstest.Connect(t, roles.App)
	if _, err := devseed.Run(t.Context(), owner, config.NewSecret("dev-only-test-pepper")); err != nil {
		t.Fatal(err)
	}

	const parked = ", settle_after = now(), http_status = 200"
	open := []uuid.UUID{
		request(t, app, "reserved", ""),
		request(t, app, "in_flight", ""),
		request(t, app, "in_flight", ", termination_cause = 'core_backstop_timeout'"),
		request(t, app, "settling", parked),
		request(t, app, "settling", parked+", termination_cause = 'core_backstop_timeout'"),
		request(t, app, "settling", parked+", termination_cause = 'gateway_connection_lost'"),
	}
	settled := request(t, app, "settled", ", outcome = 'success', completed_at = now()")
	released := request(t, app, "released", ", outcome = 'timeout', completed_at = now()")
	for _, id := range append(open, settled, released) {
		hold(t, app, id)
	}
	expect(t, app, "", "", closing("captured", "inline", settled), closing("released", "inline", released))

	const rows = `
		SELECT string_agg(concat_ws(' ', r.id, r.status, r.outcome, r.termination_cause, r.settle_after, h.status, h.closed_by,
		                            h.captured_micros, h.amount_micros, h.lease_until, h.expires_at), ',' ORDER BY r.id)
		  FROM inference_requests r JOIN wallet_reservations h ON h.request_id = r.id`
	before := query[string](t, app, rows)[0]
	if n, err := migrate.Run(t.Context(), owner, all, log); err != nil || n != len(all)-lastOfPhase1 {
		t.Fatalf("%d migrations, %v", n, err)
	}
	if after := query[string](t, app, rows)[0]; after != before {
		t.Errorf("before %s\nafter  %s", before, after)
	}
	// None carries the permission to charge an estimate.
	if n := query[int](t, app, "SELECT count(*) FROM inference_requests WHERE settle_rule IS NOT NULL")[0]; n != 0 {
		t.Errorf("%d requests got a rule", n)
	}
	for i, id := range open {
		closer := []string{closing("captured", "worker", id), closing("released", "worker", id), closing("expired", "sweeper", id)}[i%3]
		expect(t, app, "", "", closer,
			fmt.Sprintf("UPDATE inference_requests SET status = 'released', outcome = 'abandoned', settle_after = NULL WHERE id = '%s'", id))
	}
}

// The queries that run all the time must be able to use an index: their tables only grow.
func TestTheWorkerQueriesHaveIndexes(t *testing.T) {
	roles, _ := seededRoles(t)
	worker := migrationstest.Connect(t, roles.Worker)
	// With almost empty tables the planner prefers a scan, so take that choice away.
	expect(t, worker, "", "", "SET enable_seqscan = off", "SET enable_sort = off", "SET enable_bitmapscan = off")
	const id = "'01a2ce8b-d400-7000-8000-000000000105'"
	for index, statement := range map[string]string{
		"wallet_reservations_lease_until_idx": "SELECT FROM wallet_reservations WHERE status = 'held' AND lease_until < now() ORDER BY lease_until",
		"wallet_reservations_expires_at_idx":  "SELECT FROM wallet_reservations WHERE status = 'held' AND expires_at < now() ORDER BY expires_at",
		"wallet_reservations_wallet_id_idx":   "SELECT sum(amount_micros) FROM wallet_reservations WHERE status = 'held' AND wallet_id = " + id,
		"_settle_after_idx":                   "SELECT FROM inference_requests WHERE status = 'settling' AND settle_after <= now()",
		"_settle_after_idx ":                  "SELECT FROM inference_requests WHERE status = 'released' AND settle_after <= now()",
		"ledger_entries_account_id_id_idx":    "SELECT FROM ledger_entries WHERE account_id = " + id + " AND id > " + id + " ORDER BY id",
		"_ledger_transaction_id_idx":          "SELECT FROM usage_records WHERE ledger_transaction_id = " + id,
		"outbox_events_available_at_id_idx":   "SELECT FROM outbox_events WHERE processed_at IS NULL AND available_at <= now() ORDER BY available_at, id",
	} {
		plan := strings.Join(query[string](t, worker, "EXPLAIN "+statement), "\n")
		if !strings.Contains(plan, strings.TrimSpace(index)) {
			t.Errorf("%s does not use %s:\n%s", statement, index, plan)
		}
	}
}
