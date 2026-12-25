//go:build integration

package migrations_test

import (
	"crypto/sha256"
	"fmt"
	"io"
	"log/slog"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/rtlbd/bdrouter/apps/core/internal/devseed"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/database/dbtest"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/migrate"
	"github.com/rtlbd/bdrouter/apps/core/migrations"
	"github.com/rtlbd/bdrouter/apps/core/migrations/migrationstest"
)

func TestIdentityConstraints(t *testing.T) {
	owner, _, _ := seeded(t)
	const user = "(SELECT id FROM users)"
	const staff = "(SELECT id FROM staff_users)"
	expect(t, owner, "", "",
		"INSERT INTO sessions (id, user_id, token_hash, expires_at) VALUES (gen_random_uuid(), "+user+", 'a', now())",
		"INSERT INTO staff_sessions (id, staff_user_id, token_hash, expires_at) VALUES (gen_random_uuid(), "+staff+", 'a', now())",
		"INSERT INTO email_tokens (id, user_id, purpose, token_hash, expires_at) VALUES (gen_random_uuid(), "+user+", 'verify_email', 'a', now())",
		"INSERT INTO user_mfa_factors (id, user_id, type, secret_encrypted) VALUES (gen_random_uuid(), "+user+", 'totp', 'a')",
		"INSERT INTO org_limits (org_id, rpm_limit) SELECT id, 1 FROM organizations",
		"INSERT INTO org_notification_settings (org_id) SELECT id FROM organizations")
	for _, c := range []struct{ code, message, statement string }{
		{uniqueViolation, "users_email_key", // the case does not matter
			"INSERT INTO users (id, email, password_hash) VALUES (gen_random_uuid(), 'DEV-ONLY-CUSTOMER@example.invalid', '!')"},
		{checkViolation, "users_status_check", "UPDATE users SET status = 'locked'"},
		{notNullViolation, "password_hash", "INSERT INTO users (id, email) VALUES (gen_random_uuid(), 'a@example.invalid')"},
		{uniqueViolation, "sessions_token_hash_key",
			"INSERT INTO sessions (id, user_id, token_hash, expires_at) VALUES (gen_random_uuid(), " + user + ", 'a', now())"},
		{uniqueViolation, "staff_sessions_token_hash_key",
			"INSERT INTO staff_sessions (id, staff_user_id, token_hash, expires_at) VALUES (gen_random_uuid(), " + staff + ", 'a', now())"},
		{foreignKeyMissing, "sessions_user_id_fkey", // a staff user is not a customer
			"INSERT INTO sessions (id, user_id, token_hash, expires_at) VALUES (gen_random_uuid(), " + staff + ", 'b', now())"},
		{foreignKeyMissing, "staff_sessions_staff_user_id_fkey",
			"INSERT INTO staff_sessions (id, staff_user_id, token_hash, expires_at) VALUES (gen_random_uuid(), " + user + ", 'b', now())"},
		{uniqueViolation, "email_tokens_token_hash_key",
			"INSERT INTO email_tokens (id, user_id, purpose, token_hash, expires_at) VALUES (gen_random_uuid(), " + user + ", 'reset_password', 'a', now())"},
		{checkViolation, "email_tokens_purpose_check",
			"INSERT INTO email_tokens (id, user_id, purpose, token_hash, expires_at) VALUES (gen_random_uuid(), " + user + ", 'invite', 'b', now())"},
		{uniqueViolation, "user_mfa_factors_user_id_type_key",
			"INSERT INTO user_mfa_factors (id, user_id, type, secret_encrypted) VALUES (gen_random_uuid(), " + user + ", 'totp', 'b')"},
		{checkViolation, "user_mfa_factors_type_check",
			"INSERT INTO user_mfa_factors (id, user_id, type, secret_encrypted) VALUES (gen_random_uuid(), " + user + ", 'sms', 'b')"},
		{checkViolation, "organization_members_role_check",
			"INSERT INTO organization_members (org_id, user_id, role) SELECT id, " + user + ", 'admin' FROM organizations"},
		{uniqueViolation, "organization_members_pkey",
			"INSERT INTO organization_members (org_id, user_id, role) SELECT id, " + user + ", 'owner' FROM organizations"},
		{checkViolation, "staff_users_access_changed_check", "UPDATE staff_users SET access_changed_by = id"},
		{"", "", "UPDATE staff_users SET access_changed_by = id, access_changed_at = now()"},
		{checkViolation, "org_limits_rpm_limit_check", "UPDATE org_limits SET rpm_limit = 0"},
		{checkViolation, "org_limits_tpm_limit_check", "UPDATE org_limits SET tpm_limit = -1"},
		{checkViolation, "org_limits_max_concurrent_requests_check", "UPDATE org_limits SET max_concurrent_requests = 0"},
		{"", "", "UPDATE org_limits SET rpm_limit = NULL, tpm_limit = NULL, max_concurrent_requests = NULL"},
		{foreignKeyMissing, "api_keys_created_by_fkey",
			`INSERT INTO api_keys (id, org_id, created_by, name, key_prefix, secret_hash, pepper_version, last4, scopes)
			 SELECT gen_random_uuid(), id, gen_random_uuid(), 'x', 'aaaaaaaaaaaa', 'a', 1, 'aaaa', '{}' FROM organizations`},
	} {
		expect(t, owner, c.code, c.message, c.statement)
	}
}

func TestDecidedApprovalsDoNotChange(t *testing.T) {
	owner, staff, _ := seeded(t)
	const insert = `INSERT INTO approval_requests (id, kind, subject_type, payload, reason, requested_by)
	                SELECT md5('%s')::uuid, 'org_limit_change', 'organization', '{}', 'test', id FROM staff_users`
	decide := func(name, status string) string {
		return fmt.Sprintf(`UPDATE approval_requests SET status = '%s', decided_by = requested_by, decided_at = now(),
		                           single_operator = true WHERE id = md5('%s')::uuid`, status, name)
	}
	for _, status := range []string{"approved", "rejected", "cancelled", "expired"} {
		expect(t, staff, "", "", fmt.Sprintf(insert, status), decide(status, status))
		for _, next := range []string{"pending", "approved", "rejected"} {
			expect(t, staff, restrictViolation, "is "+status, decide(status, next))
		}
		expect(t, owner, restrictViolation, "is "+status, fmt.Sprintf("UPDATE approval_requests SET reason = 'other' WHERE id = md5('%s')::uuid", status))
		expect(t, owner, restrictViolation, "is "+status, fmt.Sprintf("DELETE FROM approval_requests WHERE id = md5('%s')::uuid", status))
	}

	// While it is pending, only the decision is open, even for the owner.
	expect(t, staff, "", "", fmt.Sprintf(insert, "open"))
	for _, change := range []string{"payload = '{\"rpm_limit\": 1}'", "kind = 'refund'", "reason = 'other'", "created_at = now() - interval '1 day'",
		"subject_type = 'wallet'", "subject_id = gen_random_uuid()", "amount_micros = 1, currency = 'BDT'"} {
		expect(t, owner, restrictViolation, "only the decision", "UPDATE approval_requests SET "+change+" WHERE id = md5('open')::uuid")
	}
	// Nobody decides a request of their own outside single-operator mode.
	expect(t, staff, checkViolation, "maker_checker",
		"UPDATE approval_requests SET status = 'approved', decided_by = requested_by, decided_at = now() WHERE id = md5('open')::uuid")
}

func TestAnApprovalAuthorizesOnePostingOfAType(t *testing.T) {
	owner, _, _ := seeded(t)
	request, id := approvalRequest("refund", "approved")
	posting := func(key, kind string) []string {
		return []string{
			fmt.Sprintf(`INSERT INTO ledger_transactions (id, type, idempotency_key, reference_type, approval_request_id)
			             VALUES (md5('%[1]s')::uuid, '%[2]s', '%[1]s', 'test', %[3]s)`, key, kind, id),
			entry(key, wallet, "debit", 5, "BDT"), entry(key, revenue, "credit", 5, "BDT"),
		}
	}
	expect(t, owner, "", "", request)
	expect(t, owner, "", "", append(posting("first", "refund"), posting("payout", "refund_payout")...)...)
	expect(t, owner, uniqueViolation, "ledger_transactions_approval_request_id_type_key", posting("second", "refund")...)
}

const auditRow = `INSERT INTO audit_logs (id, actor_type, actor_id, org_id, action, target_type, target_id, ip, user_agent, before, after)
                  VALUES (gen_random_uuid(), %s)`

// The chain is recomputed here without the function of the database. The verification job
// does the same: the format is a contract between the two.
func TestTheAuditChainCanBeRecomputedOutsideTheDatabase(t *testing.T) {
	roles, owner := seededRoles(t)
	staff, app, worker := migrationstest.Connect(t, roles.Staff), migrationstest.Connect(t, roles.App), migrationstest.Connect(t, roles.Worker)
	for _, values := range []string{
		`'system', NULL, NULL, 'a', 'b', NULL, NULL, NULL, NULL, NULL`,
		`'staff', gen_random_uuid(), gen_random_uuid(), 'org.suspend', 'organization', 'x', '192.0.2.1', 'agent; "é"', '{"b": 1, "aa": "é"}', '{"status": null}'`,
		`'user', gen_random_uuid(), NULL, 'a:b', '-', '', '2001:db8::1', '', '{}', '{"n": 1.50}'`,
	} {
		conn := staff
		if strings.HasPrefix(values, "'user'") {
			conn = app
		}
		expect(t, conn, "", "", fmt.Sprintf(auditRow, values))
	}
	for i, message := range map[string]string{
		`'staff', NULL, NULL, 'a', 'b', NULL, NULL, NULL, NULL, NULL`:                "audit_logs_actor_check",
		`'system', gen_random_uuid(), NULL, 'a', 'b', NULL, NULL, NULL, NULL, NULL`:  "audit_logs_actor_check",
		`'robot', gen_random_uuid(), NULL, 'a', 'b', NULL, NULL, NULL, NULL, NULL`:   "audit_logs_actor_type_check",
		`'system', NULL, NULL, 'a', 'b', NULL, NULL, NULL, '"text"', NULL`:           "audit_logs_before_check",
		`'system', NULL, NULL, 'a', 'b', NULL, NULL, NULL, NULL, '["no", "object"]'`: "audit_logs_after_check",
	} {
		expect(t, owner, checkViolation, message, fmt.Sprintf(auditRow, i))
	}
	// A refused row leaves no gap: the position was never committed.
	expect(t, staff, "", "", fmt.Sprintf(auditRow, `'system', NULL, NULL, 'last', 'b', NULL, NULL, NULL, NULL, NULL`))

	verify := func() string {
		rows, err := worker.Query(t.Context(), `
			SELECT ARRAY[seq::text, id::text, actor_type, actor_id::text, org_id::text, action, target_type, target_id, ip::text,
			             user_agent, before::text, after::text, (extract(epoch FROM created_at) * 1000000)::bigint::text],
			       prev_hash, row_hash FROM audit_logs ORDER BY seq`)
		if err != nil {
			t.Fatal(err)
		}
		type row struct {
			Fields    []*string
			Prev, Own []byte
		}
		all, err := pgx.CollectRows(rows, pgx.RowToStructByPos[row])
		if err != nil {
			t.Fatal(err)
		}
		head := make([]byte, sha256.Size)
		for i, r := range all {
			if *r.Fields[0] != strconv.Itoa(i+1) || string(r.Prev) != string(head) {
				return "broken link at " + *r.Fields[0]
			}
			var text strings.Builder
			for _, field := range r.Fields {
				if field == nil {
					text.WriteString("-")
				} else {
					fmt.Fprintf(&text, "%d:%s", len(*field), *field)
				}
			}
			sum := sha256.Sum256(append(head, text.String()...))
			if string(r.Own) != string(sum[:]) {
				return "wrong hash at " + *r.Fields[0]
			}
			head = sum[:]
		}
		return strconv.Itoa(len(all))
	}
	if got := verify(); got != "4" {
		t.Fatal(got)
	}
	// Somebody who can switch the triggers off leaves a trace in the chain.
	expect(t, owner, "", "", "ALTER TABLE audit_logs DISABLE TRIGGER append_only", "UPDATE audit_logs SET action = 'org.view' WHERE seq = 2",
		"ALTER TABLE audit_logs ENABLE TRIGGER append_only")
	if got := verify(); got != "wrong hash at 2" {
		t.Error(got)
	}
	expect(t, owner, "", "", "ALTER TABLE audit_logs DISABLE TRIGGER append_only", "DELETE FROM audit_logs WHERE seq = 2",
		"ALTER TABLE audit_logs ENABLE TRIGGER append_only")
	if got := verify(); got != "broken link at 3" {
		t.Error(got)
	}
}

func TestAuditRowsOfConcurrentTransactionsAreChained(t *testing.T) {
	roles := migrationstest.New(t)
	const writers, rows = 4, 10
	errs := make(chan error, writers)
	for i := range writers {
		conn, actor := migrationstest.Connect(t, roles.App), "'user', gen_random_uuid()"
		if i%2 == 0 {
			conn, actor = migrationstest.Connect(t, roles.Staff), "'system', NULL"
		}
		go func() {
			for range rows {
				if _, err := conn.Exec(t.Context(), fmt.Sprintf(auditRow, actor+`, NULL, 'a', 'b', NULL, NULL, NULL, NULL, NULL`)); err != nil {
					errs <- err
					return
				}
			}
			errs <- nil
		}()
	}
	for range writers {
		if err := <-errs; err != nil {
			t.Error(err)
		}
	}
	linked := query[int](t, migrationstest.Connect(t, roles.Worker), `
		SELECT count(*) FROM (SELECT seq, prev_hash, created_at, lag(row_hash) OVER w AS before, lag(created_at) OVER w AS earlier,
		                             row_number() OVER w AS n FROM audit_logs WINDOW w AS (ORDER BY seq)) AS log
		 WHERE seq = n AND (n = 1 OR prev_hash = before AND created_at >= earlier)`)[0]
	if linked != writers*rows {
		t.Errorf("%d of %d rows are linked", linked, writers*rows)
	}
}

// The read-only role can neither lock the end of the chain nor, with any advisory lock, stop the
// writers of the log.
func TestTheReadOnlyRoleCannotHoldUpTheAuditLog(t *testing.T) {
	roles := migrationstest.New(t)
	app, ro := migrationstest.Connect(t, roles.App), migrationstest.Connect(t, roles.ReadOnly)
	expect(t, ro, noPrivilege, "audit_chain", "SELECT FROM audit_chain FOR UPDATE")
	expect(t, ro, noPrivilege, "audit_logs", "SELECT FROM audit_logs FOR UPDATE")
	row := fmt.Sprintf(auditRow, `'user', gen_random_uuid(), NULL, 'a', 'b', NULL, NULL, NULL, NULL, NULL`)
	for _, statement := range []string{
		"BEGIN", "SELECT pg_advisory_xact_lock(hashtextextended('bdrouter.audit_logs', 0))", "SELECT FROM audit_logs", "SELECT FROM audit_head_exports",
	} {
		if _, err := ro.Exec(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	expect(t, app, "", "", "SET lock_timeout = '2s'", row)
}

func TestExportedHeadsAndSecurityEvents(t *testing.T) {
	roles, owner := seededRoles(t)
	app, worker := migrationstest.Connect(t, roles.App), migrationstest.Connect(t, roles.Worker)
	const head = "INSERT INTO audit_head_exports (seq, row_hash) VALUES (%d, sha256('a'))"
	expect(t, worker, foreignKeyMissing, "audit_head_exports_seq_fkey", fmt.Sprintf(head, 1)) // a head of no row
	expect(t, app, "", "", fmt.Sprintf(auditRow, "'user', gen_random_uuid(), NULL, 'a', 'b', NULL, NULL, NULL, NULL, NULL"))
	expect(t, app, noPrivilege, "audit_head_exports", fmt.Sprintf(head, 1))
	expect(t, worker, "", "", fmt.Sprintf(head, 1))
	expect(t, worker, uniqueViolation, "audit_head_exports_pkey", fmt.Sprintf(head, 1))
	expect(t, worker, checkViolation, "row_hash_check", "INSERT INTO audit_head_exports (seq, row_hash) VALUES (2, 'short')")

	const event = "INSERT INTO security_events (id, kind, actor_type, detail) VALUES (gen_random_uuid(), '%s', '%s', '%s')"
	expect(t, app, "", "", fmt.Sprintf(event, "login_failed", "user", `{"reason": "unknown"}`))
	expect(t, app, checkViolation, "security_events_kind_check", fmt.Sprintf(event, "other", "user", "{}"))
	expect(t, owner, checkViolation, "security_events_actor_type_check", fmt.Sprintf(event, "login_failed", "robot", "{}"))
	expect(t, app, checkViolation, "security_events_detail_check", fmt.Sprintf(event, "login_failed", "user", "[]"))

	expect(t, owner, "", "", `INSERT INTO security_events (id, kind, actor_type, created_at)
		SELECT gen_random_uuid(), 'login_failed', 'user', now() - make_interval(days => days) FROM unnest(ARRAY[89, 91, 400]) AS days`)
	const removed = "SELECT delete_expired_security_events()"
	if first, second := query[int](t, worker, removed)[0], query[int](t, worker, removed)[0]; first != 2 || second != 0 {
		t.Errorf("removed %d, then %d events, want 2 and 0", first, second)
	}
	if left := query[int](t, owner, "SELECT count(*) FROM security_events")[0]; left != 2 {
		t.Errorf("%d events are left, want 2", left)
	}
}

func TestIdempotencyConstraints(t *testing.T) {
	_, _, app := seeded(t)
	const claim = `INSERT INTO idempotency_keys (scope, key, request_hash, state, locked_until, expires_at)
	               VALUES ('user:x:org:y:POST:/keys', '%s', 'hash', '%s', %s, now() + interval '1 day')`
	expect(t, app, "", "", fmt.Sprintf(claim, "a", "in_progress", "now()"))
	expect(t, app, uniqueViolation, "idempotency_keys_pkey", fmt.Sprintf(claim, "a", "in_progress", "now()"))
	expect(t, app, checkViolation, "idempotency_keys_key_check", fmt.Sprintf(claim, "", "in_progress", "now()"))
	expect(t, app, checkViolation, "idempotency_keys_key_check", fmt.Sprintf(claim, strings.Repeat("k", 256), "in_progress", "now()"))
	expect(t, app, checkViolation, "idempotency_keys_state_check", fmt.Sprintf(claim, "b", "failed", "now()"))
	expect(t, app, checkViolation, "idempotency_keys_completion_check", fmt.Sprintf(claim, "b", "in_progress", "NULL"))
	expect(t, app, checkViolation, "idempotency_keys_completion_check", fmt.Sprintf(claim, "b", "completed", "NULL"))
	expect(t, app, checkViolation, "idempotency_keys_completion_check", "UPDATE idempotency_keys SET response_status = 201")
	expect(t, app, "", "", "UPDATE idempotency_keys SET state = 'completed', response_status = 201, resource_type = 'api_key', "+
		"resource_id = gen_random_uuid(), locked_until = NULL")
}

// A database that Phase 2 filled has keys whose creator is nobody. They stay valid keys, get a
// creator that cannot log in, and the seed goes on working.
func TestKeysOfPhase2SurviveTheMigrations(t *testing.T) {
	const lastOfPhase2 = 11
	roles := dbtest.NewWithRoles(t)
	owner := migrationstest.Connect(t, roles.Owner)
	all, err := migrate.Load(migrations.FS)
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	if _, err := migrate.Run(t.Context(), owner, all[:lastOfPhase2], log); err != nil {
		t.Fatal(err)
	}
	seed := func() {
		if _, err := devseed.Run(t.Context(), owner, config.NewSecret("dev-only-test-pepper")); err != nil {
			t.Fatal(err)
		}
	}
	seed()
	seed()
	// The seed of Phase 2 left its staff user active.
	expect(t, owner, "", "", "UPDATE staff_users SET status = 'active' WHERE password_hash = '!'")
	const rows = `
		SELECT (SELECT string_agg(k::text, ',' ORDER BY id) FROM api_keys k) ||
		       (SELECT string_agg(a::text, ',' ORDER BY id) FROM approval_requests a) ||
		       (SELECT string_agg((to_jsonb(s) - ARRAY['status', 'updated_at', 'last_used_step', 'failed_codes', 'created_by', 'access_changed_by', 'access_changed_at'])::text, ',') FROM staff_users s) ||
		       (SELECT string_agg(t::text, ',') FROM ledger_transactions t) || (SELECT string_agg(w::text, ',') FROM wallets w)`
	before := query[string](t, owner, rows)[0]
	if n, err := migrate.Run(t.Context(), owner, all, log); err != nil || n != len(all)-lastOfPhase2 {
		t.Fatalf("%d migrations, %v", n, err)
	}
	if after := query[string](t, owner, rows)[0]; after != before {
		t.Errorf("before %s\nafter  %s", before, after)
	}
	// An active owner that nobody can use would end the rules for a platform with one person, and
	// it would let the only real owner disable itself.
	if n := query[int](t, owner, "SELECT count(*) FROM staff_users WHERE status = 'active'")[0]; n != 0 {
		t.Errorf("%d staff users without a password are active", n)
	}
	const creators = `SELECT count(DISTINCT u.id) FROM api_keys k JOIN users u ON u.id = k.created_by
	                   WHERE u.status = 'suspended' AND u.password_hash = '!'`
	if n := query[int](t, owner, creators)[0]; n != 1 {
		t.Errorf("the old keys have %d creators, want 1", n)
	}
	expect(t, owner, "", "", "UPDATE api_keys SET last_used_at = now()")
	seed()
	if got := query[string](t, owner, "SELECT string_agg(status, ' ' ORDER BY status) FROM users")[0]; got != "active suspended" {
		t.Errorf("users after the next seed: %s", got)
	}
}

func TestTheIdentityQueriesHaveIndexes(t *testing.T) {
	owner, _, _ := seeded(t)
	expect(t, owner, "", "", "SET enable_seqscan = off", "SET enable_sort = off", "SET enable_bitmapscan = off")
	const id = "'01a2ce8b-d400-7000-8000-000000000105'"
	for index, statement := range map[string]string{
		"sessions_token_hash_key":            "SELECT FROM sessions WHERE token_hash = 'a'",
		"sessions_user_id_idx":               "SELECT FROM sessions WHERE user_id = " + id + " AND revoked_at IS NULL",
		"sessions_ended_at_idx":              "SELECT FROM sessions WHERE least(revoked_at, expires_at) < now()",
		"staff_sessions_ended_at_idx":        "SELECT FROM staff_sessions WHERE least(revoked_at, expires_at) < now()",
		"staff_sessions_token_hash_key":      "SELECT FROM staff_sessions WHERE token_hash = 'a'",
		"organization_members_user_id_idx":   "SELECT FROM organization_members WHERE user_id = " + id,
		"api_keys_org_id_id_idx":             "SELECT FROM api_keys WHERE org_id = " + id + " AND id < " + id + " ORDER BY id DESC",
		"api_keys_expires_at_idx":            "SELECT FROM api_keys WHERE status = 'active' AND expires_at <= now()",
		"email_tokens_token_hash_key":        "SELECT FROM email_tokens WHERE token_hash = 'a'",
		"approval_requests_created_at_idx":   "SELECT FROM approval_requests WHERE status = 'pending' ORDER BY created_at",
		"approval_requests_decided_at_idx":   "SELECT FROM approval_requests WHERE single_operator AND decided_at > now()",
		"audit_logs_seq_key":                 "SELECT FROM audit_logs WHERE seq > 5 ORDER BY seq",
		"audit_logs_org_id_id_idx":           "SELECT FROM audit_logs WHERE org_id = " + id + " ORDER BY id DESC",
		"security_events_created_at_idx":     "SELECT FROM security_events WHERE created_at < now() ORDER BY created_at",
		"idempotency_keys_expires_at_idx":    "SELECT FROM idempotency_keys WHERE expires_at < now()",
		"user_recovery_codes_user_id_idx":    "SELECT FROM user_recovery_codes WHERE user_id = " + id + " AND used_at IS NULL",
		"staff_recovery_codes_staff_user_id": "SELECT FROM staff_recovery_codes WHERE staff_user_id = " + id + " AND used_at IS NULL",
		// Each partition has its own name for an index of the parent.
		"_org_id_id_idx on inference_requests":     "SELECT FROM inference_requests WHERE org_id = " + id + " AND id < " + id + " ORDER BY id DESC",
		"_api_key_id_id_idx on inference_requests": "SELECT FROM inference_requests WHERE api_key_id = " + id + " AND id < " + id + " ORDER BY id DESC",
		"_attempt_id_idx on inference_requests":    "SELECT FROM inference_requests WHERE attempt_id = " + id,
	} {
		plan := strings.Join(query[string](t, owner, "EXPLAIN "+statement), "\n")
		if !strings.Contains(plan, index) {
			t.Errorf("%s does not use %s:\n%s", statement, index, plan)
		}
	}
}
