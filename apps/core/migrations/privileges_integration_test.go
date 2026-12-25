//go:build integration

package migrations_test

import (
	"fmt"
	"io"
	"log/slog"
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

// The rights of the three roles that are not the owner, on every table. A right on some columns only
// names them. A migration that makes a table or grants something changes this list, and so says in the
// review what each role gains:
//   - bdrouter_app never gets a table of staff, and only reads what staff decide: limits, the catalog,
//     prices, rates.
//   - bdrouter_staff never sees a hash or an encrypted secret of a customer, and never writes a balance,
//     a hold or the ledger.
//   - nobody gets a partition, which would be a way around the rights on its table.
const wantRights = `
api_keys
  app: INSERT SELECT UPDATE(allowed_ips allowed_models expires_at last_used_at name pepper_version revoked_at rpm_limit scopes secret_hash status tpm_limit)
  ro: SELECT(allowed_ips allowed_models created_at created_by expires_at id key_prefix last4 last_used_at name org_id pepper_version revoked_at rpm_limit scopes status tpm_limit)
  staff: SELECT(id org_id)
approval_requests
  app: SELECT(id kind status)
  ro: SELECT
  staff: INSERT(amount_micros currency id kind payload reason requested_by subject_id subject_type) SELECT UPDATE(decided_at decided_by single_operator status)
audit_chain
  app: nothing
  ro: nothing
  staff: nothing
audit_head_exports
  app: INSERT(row_hash seq) SELECT
  ro: SELECT
  staff: nothing
audit_logs
  app: INSERT(action actor_id actor_type after before id ip org_id target_id target_type user_agent) SELECT
  ro: SELECT
  staff: INSERT(action actor_id actor_type after before id ip org_id target_id target_type user_agent) SELECT
email_tokens
  app: DELETE INSERT SELECT UPDATE(used_at)
  ro: SELECT(created_at expires_at id purpose used_at user_id)
  staff: nothing
fx_rates
  app: SELECT
  ro: SELECT
  staff: SELECT(id rate)
gateway_profiles
  app: SELECT
  ro: SELECT
  staff: nothing
idempotency_keys
  app: DELETE INSERT SELECT UPDATE(locked_until resource_id resource_type response_body response_status state)
  ro: SELECT
  staff: DELETE INSERT SELECT UPDATE(locked_until resource_id resource_type response_body response_status state)
inference_requests
  app: INSERT SELECT UPDATE(completed_at duration_ms error_code error_type evidence_until fault_domain first_byte_at http_status outcome output_estimate pending_outcome served_model served_provider settle_after settle_attempts settle_rule status termination_cause ttfb_ms upstream_retries upstream_status)
  ro: SELECT
  staff: SELECT
ledger_accounts
  app: INSERT SELECT
  ro: SELECT
  staff: SELECT
ledger_balance_checkpoints
  app: INSERT SELECT
  ro: SELECT
  staff: nothing
ledger_entries
  app: INSERT SELECT
  ro: SELECT
  staff: SELECT
ledger_transactions
  app: INSERT(id idempotency_key org_id reference_id reference_type type) SELECT
  ro: SELECT
  staff: SELECT
model_price_versions
  app: SELECT
  ro: SELECT
  staff: nothing
model_routes
  app: SELECT
  ro: SELECT
  staff: nothing
models
  app: SELECT
  ro: SELECT
  staff: SELECT(id slug)
org_limits
  app: SELECT
  ro: SELECT
  staff: INSERT SELECT UPDATE(max_concurrent_requests rpm_limit tpm_limit updated_at updated_by)
org_notification_settings
  app: INSERT SELECT UPDATE(billing_emails low_balance_enabled)
  ro: SELECT
  staff: nothing
organization_members
  app: INSERT SELECT
  ro: SELECT
  staff: SELECT
organizations
  app: INSERT(id name slug) SELECT UPDATE(billing_email country name updated_at)
  ro: SELECT
  staff: SELECT UPDATE(status updated_at)
outbox_events
  app: DELETE INSERT SELECT UPDATE(attempts available_at processed_at)
  ro: SELECT
  staff: nothing
partitions of inference_requests
  app: nothing
  ro: nothing
  staff: nothing
partitions of usage_records
  app: nothing
  ro: nothing
  staff: nothing
provider_models
  app: SELECT
  ro: SELECT
  staff: nothing
provider_price_versions
  app: SELECT
  ro: SELECT
  staff: nothing
providers
  app: SELECT
  ro: SELECT
  staff: nothing
reconciliation_items
  app: INSERT(code currency delta_micros expected id observed run_id severity subject_id subject_type) SELECT
  ro: SELECT
  staff: nothing
reconciliation_runs
  app: INSERT SELECT UPDATE(finished_at status summary)
  ro: SELECT
  staff: nothing
security_events
  app: INSERT(actor_id actor_type detail id ip kind org_id)
  ro: SELECT
  staff: INSERT(actor_id actor_type detail id ip kind org_id)
sessions
  app: DELETE INSERT SELECT UPDATE(last_seen_at mfa_verified_at revoked_at token_hash)
  ro: SELECT(created_at expires_at id ip last_seen_at mfa_verified_at revoked_at user_agent user_id)
  staff: SELECT(revoked_at user_id) UPDATE(revoked_at)
staff_recovery_codes
  app: nothing
  ro: SELECT(created_at id staff_user_id used_at)
  staff: DELETE INSERT SELECT UPDATE(used_at)
staff_sessions
  app: nothing
  ro: SELECT(created_at expires_at id ip last_seen_at mfa_verified_at revoked_at staff_user_id user_agent)
  staff: INSERT SELECT UPDATE(last_seen_at mfa_verified_at revoked_at token_hash)
staff_users
  app: nothing
  ro: SELECT(access_changed_at access_changed_by created_at created_by email failed_codes id last_login_at last_used_step role status totp_confirmed_at updated_at)
  staff: INSERT SELECT UPDATE(access_changed_at access_changed_by failed_codes last_login_at last_used_step password_hash role status totp_confirmed_at totp_secret_encrypted updated_at)
system_settings
  app: SELECT
  ro: SELECT
  staff: SELECT
usage_records
  app: INSERT SELECT
  ro: SELECT
  staff: SELECT
user_mfa_factors
  app: DELETE INSERT SELECT UPDATE(confirmed_at failed_codes last_used_step secret_encrypted)
  ro: SELECT(confirmed_at created_at failed_codes id last_used_step type user_id)
  staff: SELECT(confirmed_at user_id)
user_recovery_codes
  app: DELETE INSERT SELECT UPDATE(used_at)
  ro: SELECT(created_at id used_at user_id)
  staff: nothing
users
  app: INSERT(display_name email id password_hash) SELECT UPDATE(display_name email_verified_at last_login_at password_hash updated_at)
  ro: SELECT(created_at display_name email email_verified_at id last_login_at status updated_at)
  staff: SELECT(created_at display_name email email_verified_at id last_login_at status) UPDATE(status updated_at)
wallet_reservations
  app: INSERT SELECT UPDATE(captured_micros closed_at closed_by lease_owner lease_until status)
  ro: SELECT
  staff: SELECT(amount_micros status wallet_id)
wallets
  app: INSERT SELECT UPDATE(balance_micros non_refundable_micros reserved_micros updated_at)
  ro: SELECT
  staff: SELECT
`

// Every function of the migrations and who may call it. One that has the rights of the owner
// ("definer") has a fixed search path. No role may call a trigger function; the triggers fire all the same.
const wantFunctions = `
audit_row_hash(audit_logs)
chain_audit_row() definer
check_actor()
check_ledger_approval()
check_ledger_balance()
check_reservation_change()
check_wallet_balance_after()
delete_expired_idempotency_keys() definer app
delete_expired_security_events() definer app
delete_expired_staff_sessions() definer app
disable_model_route(uuid) definer app
expire_approval_requests() definer app
keep_decided_request()
keep_version_immutable()
refuse_ledger_type()
reject_change()
require_approved_request()
require_own_ledger_transaction()
set_created_xid()
`

// The table of idempotency keys is the only one that both roles write whole rows of.
const wantPolicies = `
idempotency_keys customers PERMISSIVE {bdrouter_app} ALL (NOT starts_with(scope, 'staff:'::text))
idempotency_keys read_only PERMISSIVE {bdrouter_ro} SELECT true
idempotency_keys staff PERMISSIVE {bdrouter_staff} ALL starts_with(scope, 'staff:'::text)
`

func TestPrivileges(t *testing.T) {
	roles := dbtest.NewWithRoles(t)
	owner := migrationstest.Connect(t, roles.Owner)
	// The worst bootstrap: everything is granted by default. The migrations must win.
	const everyone = " TO PUBLIC, bdrouter_app, bdrouter_staff, bdrouter_ro"
	expect(t, owner, "", "", "ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT ALL ON TABLES TO bdrouter_app, bdrouter_staff, bdrouter_ro",
		"ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT ALL ON SEQUENCES"+everyone, "ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT ALL ON FUNCTIONS"+everyone)
	migrationstest.Migrate(t, roles)

	compare(t, "rights", wantRights, query[string](t, owner, `
		SELECT CASE WHEN c.relispartition THEN 'partitions of ' || (SELECT inhparent::regclass FROM pg_inherits WHERE inhrelid = c.oid)
		            ELSE c.relname::text END || E'\n' || string_agg(format('  %s: %s', role, coalesce(rights, 'nothing')), E'\n' ORDER BY role)
		  FROM pg_class c, unnest(ARRAY['app', 'staff', 'ro']) AS role, LATERAL (
			SELECT string_agg(CASE WHEN has_table_privilege('bdrouter_' || role, c.oid, p) THEN p ELSE p || '(' || (
			           SELECT string_agg(attname, ' ' ORDER BY attname) FROM pg_attribute
			            WHERE attrelid = c.oid AND attnum > 0 AND NOT attisdropped AND has_column_privilege('bdrouter_' || role, c.oid, attnum, p)
			       ) || ')' END, ' ' ORDER BY p) AS rights
			  FROM unnest(ARRAY['SELECT', 'INSERT', 'UPDATE', 'DELETE', 'TRUNCATE', 'REFERENCES', 'TRIGGER']) AS p
			 WHERE has_table_privilege('bdrouter_' || role, c.oid, p)
			    OR p IN ('SELECT', 'INSERT', 'UPDATE', 'REFERENCES') AND has_any_column_privilege('bdrouter_' || role, c.oid, p)) AS r
		 WHERE c.relnamespace = 'public'::regnamespace AND c.relkind NOT IN ('i', 'I', 'c', 't')
		 GROUP BY c.oid, c.relname, c.relispartition ORDER BY 1`))
	compare(t, "functions", wantFunctions, query[string](t, owner, `
		SELECT concat_ws(' ', p.oid::regprocedure, CASE WHEN prosecdef THEN 'definer' END, CASE WHEN prosecdef AND
		                 NOT coalesce('search_path=pg_catalog, pg_temp' = ANY (proconfig), false) THEN 'WITHOUT A SEARCH PATH' END,
		                 CASE WHEN proowner <> 'bdrouter_owner'::regrole THEN 'OF ANOTHER OWNER' END,
		                 (SELECT string_agg(role, ' ') FROM unnest(ARRAY['app', 'staff', 'ro']) AS role
		                   WHERE has_function_privilege('bdrouter_' || role, p.oid, 'EXECUTE')))
		  FROM pg_proc p WHERE pronamespace = 'public'::regnamespace
		   AND NOT EXISTS (SELECT FROM pg_depend WHERE classid = 'pg_proc'::regclass AND objid = p.oid AND deptype = 'e')
		 ORDER BY 1`))
	compare(t, "policies", wantPolicies, query[string](t, owner, `
		SELECT concat_ws(' ', tablename, policyname, permissive, roles::text, cmd, qual, with_check) FROM pg_policies ORDER BY 1`))

	// A column that is new in a table which a role may read as a whole is not in the list above. Those
	// with a secret in them have to be.
	secrets := query[string](t, owner, `
		SELECT role || ' ' || string_agg(c.relname || '.' || a.attname, ' ' ORDER BY c.relname, a.attname)
		  FROM unnest(ARRAY['app', 'staff', 'ro']) AS role, pg_class c JOIN pg_attribute a ON a.attrelid = c.oid
		 WHERE c.relnamespace = 'public'::regnamespace AND c.relkind IN ('r', 'p') AND NOT c.relispartition AND a.attnum > 0
		   AND a.attname ~ 'hash|secret|encrypted|token|password' AND a.attname !~ '_tokens$'
		   AND has_column_privilege('bdrouter_' || role, c.oid, a.attnum, 'SELECT')
		 GROUP BY role ORDER BY role`)
	const chain = "audit_head_exports.row_hash audit_logs.prev_hash audit_logs.row_hash "
	want := []string{
		"app api_keys.secret_hash " + chain + "email_tokens.token_hash idempotency_keys.request_hash sessions.token_hash " +
			"user_mfa_factors.secret_encrypted user_recovery_codes.code_hash users.password_hash",
		"ro " + chain + "idempotency_keys.request_hash",
		"staff audit_logs.prev_hash audit_logs.row_hash idempotency_keys.request_hash staff_recovery_codes.code_hash " +
			"staff_sessions.token_hash staff_users.password_hash staff_users.totp_secret_encrypted",
	}
	if got := strings.Join(secrets, "\n"); got != strings.Join(want, "\n") {
		t.Errorf("columns with a hash or a secret that a role may read:\n%s", got)
	}
}

// compare reports the entries that are in one of the lists only. An entry begins at the margin.
func compare(t *testing.T, name, want string, got []string) {
	t.Helper()
	wanted := map[string]bool{}
	for _, entry := range strings.Split(strings.ReplaceAll(strings.Trim(want, "\n"), "\n  ", "\r  "), "\n") {
		wanted[strings.ReplaceAll(entry, "\r", "\n")] = false
	}
	for _, entry := range got {
		if _, listed := wanted[entry]; !listed {
			t.Errorf("%s: not in the list:\n%s", name, entry)
		}
		wanted[entry] = true
	}
	for entry, found := range wanted {
		if !found {
			t.Errorf("%s: only in the list:\n%s", name, entry)
		}
	}
}

// Somebody who has taken over a process of customers, with its connection to the database, becomes no
// staff user and decides nothing that is theirs.
func TestTheRoleOfCustomersIsNoWayToTheRightsOfStaff(t *testing.T) {
	owner, staff, app := seeded(t)
	expect(t, staff, "", "", `INSERT INTO approval_requests (id, kind, subject_type, payload, reason, requested_by)
		SELECT gen_random_uuid(), 'org_limit_change', 'organization', '{}', 'test', id FROM staff_users`)
	const state = `SELECT concat_ws(' ', (SELECT string_agg(s::text, ',') FROM staff_users s), (SELECT string_agg(a::text, ',' ORDER BY id) FROM approval_requests a),
		(SELECT string_agg(o::text, ',') FROM organizations o), (SELECT count(*) FROM org_limits), (SELECT count(*) FROM model_price_versions),
		(SELECT count(*) FROM audit_logs), (SELECT count(*) FROM security_events), (SELECT string_agg(status, ',') FROM users))`
	before := query[string](t, owner, state)[0]
	for name, statement := range map[string]string{
		"read the password hashes of staff": "SELECT password_hash FROM staff_users",
		"read the TOTP secrets of staff":    "SELECT totp_secret_encrypted FROM staff_users",
		"list the staff":                    "SELECT email FROM staff_users",
		"read the sessions of staff":        "SELECT token_hash FROM staff_sessions",
		"read the recovery codes of staff":  "SELECT code_hash FROM staff_recovery_codes",
		"read why staff ask for something":  "SELECT reason FROM approval_requests",
		"read the events of staff":          "SELECT detail FROM security_events",

		"set a password of staff": "UPDATE staff_users SET password_hash = 'x'",
		"remove a second factor":  "UPDATE staff_users SET totp_secret_encrypted = NULL, totp_confirmed_at = NULL",
		"enable a staff user":     "UPDATE staff_users SET status = 'active'",
		"make a staff user":       "INSERT INTO staff_users (id, email, password_hash, role) VALUES (gen_random_uuid(), 'a@example.invalid', 'x', 'owner')",
		"remove a staff user":     "DELETE FROM staff_users",
		"open a session of staff": "INSERT INTO staff_sessions (id, staff_user_id, token_hash, expires_at) VALUES (gen_random_uuid(), gen_random_uuid(), 'x', now() + interval '1 day')",
		"prolong a session":       "UPDATE staff_sessions SET revoked_at = NULL",
		"make a recovery code":    "INSERT INTO staff_recovery_codes (id, staff_user_id, code_hash) VALUES (gen_random_uuid(), gen_random_uuid(), 'x')",

		"ask for an approval":     "INSERT INTO approval_requests (id, kind, subject_type, payload, reason, requested_by) VALUES (gen_random_uuid(), 'refund', 'x', '{}', 'x', gen_random_uuid())",
		"approve a request":       "UPDATE approval_requests SET status = 'approved', decided_at = now()",
		"approve as nobody":       "UPDATE approval_requests SET status = 'approved'",
		"lock a request":          "SELECT id FROM approval_requests FOR UPDATE",
		"raise the limits":        "UPDATE org_limits SET rpm_limit = 1000000",
		"set the first limits":    "INSERT INTO org_limits (org_id, rpm_limit) SELECT id, 1000000 FROM organizations",
		"remove the limits":       "DELETE FROM org_limits",
		"end a suspension":        "UPDATE organizations SET status = 'active'",
		"start as active":         "INSERT INTO organizations (id, name, slug, status) VALUES (gen_random_uuid(), 'x', 'x', 'active')",
		"enable a user":           "UPDATE users SET status = 'active'",
		"activate a price":        strings.Replace(fmt.Sprintf(oldVersions["model_price_versions"], "approval_request_id"), "'2000-02-01Z'", "NULL", 1),
		"activate a cost":         fmt.Sprintf(oldVersions["provider_price_versions"], "approval_request_id"),
		"activate a rate":         fmt.Sprintf(oldVersions["fx_rates"], "approval_request_id"),
		"end a price":             "UPDATE model_price_versions SET effective_to = now()",
		"end a rate":              "UPDATE fx_rates SET effective_to = now()",
		"publish a model":         "UPDATE models SET visibility = 'public'",
		"make a route":            "INSERT INTO model_routes SELECT * FROM model_routes",
		"enable a route":          "UPDATE model_routes SET status = 'active'",
		"change a provider":       "UPDATE providers SET gateway_provider_name = 'x'",
		"change an upstream":      "UPDATE provider_models SET upstream_model_id = 'x'",
		"change a gateway":        "UPDATE gateway_profiles SET status = status",
		"change a setting":        "UPDATE system_settings SET value = '0'",
		"change who approves":     "INSERT INTO system_settings (key, value) VALUES ('approval_lifetime_hours', '1')",
		"forge a row of staff":    fmt.Sprintf(auditRow, "'staff', gen_random_uuid(), NULL, 'approval_request.approved', 'approval_request', NULL, NULL, NULL, NULL, NULL"),
		"forge a row of BDRouter": fmt.Sprintf(auditRow, "'system', NULL, NULL, 'staff_user.created', 'staff_user', NULL, NULL, NULL, NULL, NULL"),
		"forge a login of staff":  "INSERT INTO security_events (id, kind, actor_type) VALUES (gen_random_uuid(), 'staff_login', 'staff')",
		"switch the guard off":    "ALTER TABLE audit_logs DISABLE TRIGGER actor",
		"replace a function":      "CREATE OR REPLACE FUNCTION expire_approval_requests() RETURNS integer LANGUAGE sql AS 'SELECT 1'",
		"loosen a policy":         "DROP POLICY customers ON idempotency_keys",
	} {
		t.Run(name, func(t *testing.T) { expect(t, app, noPrivilege, "", statement) })
	}
	if after := query[string](t, owner, state)[0]; after != before {
		t.Errorf("before %s\nafter  %s", before, after)
	}
}

// In turn, the processes of staff take no account of a customer, use no key and move no money.
func TestTheRoleOfStaffDoesNotActForCustomers(t *testing.T) {
	_, staff, _ := seeded(t)
	for name, statement := range map[string]string{
		"read password hashes":       "SELECT password_hash FROM users",
		"read sessions":              "SELECT token_hash FROM sessions",
		"read key hashes":            "SELECT secret_hash FROM api_keys",
		"read second factors":        "SELECT secret_encrypted FROM user_mfa_factors",
		"read recovery codes":        "SELECT code_hash FROM user_recovery_codes",
		"read the tokens of e-mails": "SELECT token_hash FROM email_tokens",

		"set a password":           "UPDATE users SET password_hash = 'x'",
		"change an address":        "UPDATE users SET email = 'a@example.invalid'",
		"make a user":              "INSERT INTO users (id, email, password_hash) VALUES (gen_random_uuid(), 'a@example.invalid', 'x')",
		"open a session":           "INSERT INTO sessions (id, user_id, token_hash, expires_at) VALUES (gen_random_uuid(), gen_random_uuid(), 'x', now() + interval '1 day')",
		"take over a session":      "UPDATE sessions SET token_hash = 'x'",
		"remove a second factor":   "DELETE FROM user_mfa_factors",
		"make an e-mail token":     "INSERT INTO email_tokens (id, user_id, purpose, token_hash, expires_at) VALUES (gen_random_uuid(), gen_random_uuid(), 'reset_password', 'x', now())",
		"join an organization":     "INSERT INTO organization_members (org_id, user_id, role) SELECT id, gen_random_uuid(), 'owner' FROM organizations",
		"make a key":               "INSERT INTO api_keys (id) VALUES (gen_random_uuid())",
		"change a key":             "UPDATE api_keys SET secret_hash = 'x'",
		"change a balance":         "UPDATE wallets SET balance_micros = 1000000",
		"make a wallet":            "INSERT INTO wallets (id, org_id, currency) SELECT gen_random_uuid(), id, 'BDT' FROM organizations",
		"make a hold":              "INSERT INTO wallet_reservations (id) VALUES (gen_random_uuid())",
		"release a hold":           "UPDATE wallet_reservations SET status = 'released'",
		"post to the ledger":       header("staff"),
		"add an entry":             entry("staff", wallet, "credit", 5, "BDT"),
		"open an account":          "INSERT INTO ledger_accounts (id, kind, currency, normal_side) VALUES (gen_random_uuid(), 'rounding', 'USD', 'debit')",
		"settle a request":         "UPDATE inference_requests SET status = 'settled'",
		"record usage":             "INSERT INTO usage_records (request_id) VALUES (gen_random_uuid())",
		"make an event":            "INSERT INTO outbox_events (id, topic, payload) VALUES (gen_random_uuid(), 'request_settled', '{}')",
		"make an approved request": "INSERT INTO approval_requests (id, kind, subject_type, payload, reason, requested_by, status) VALUES (gen_random_uuid(), 'refund', 'x', '{}', 'x', gen_random_uuid(), 'approved')",
		"change what was asked":    "UPDATE approval_requests SET payload = '{}'",
		"change a setting":         "UPDATE system_settings SET value = '0'",
		"forge a row of a user":    fmt.Sprintf(auditRow, "'user', gen_random_uuid(), NULL, 'api_key.created', 'api_key', NULL, NULL, NULL, NULL, NULL"),
		"forge an event of a user": "INSERT INTO security_events (id, kind, actor_type) VALUES (gen_random_uuid(), 'login_failed', 'user')",
		"change the audit log":     "UPDATE audit_logs SET action = 'x'",
		"export a head":            "INSERT INTO audit_head_exports (seq, row_hash) VALUES (1, sha256('a'))",
		"expire the requests":      "SELECT expire_approval_requests()",
		"delete the events":        "SELECT delete_expired_security_events()",
		"disable a route":          "SELECT disable_model_route(gen_random_uuid())",
	} {
		t.Run(name, func(t *testing.T) { expect(t, staff, noPrivilege, "", statement) })
	}
}

// Who writes a row of the audit log or a security event: the actor type has to fit the role, and a
// refused row changes nothing in the chain.
func TestTheActorFitsTheRole(t *testing.T) {
	roles := migrationstest.New(t)
	owner := migrationstest.Connect(t, roles.Owner)
	expect(t, owner, "", "", "GRANT INSERT ON audit_logs, security_events TO bdrouter_ro") // a role that a later grant forgets
	rows := 0
	for role, allowed := range map[string]struct {
		db     config.Database
		actors string
	}{
		"app": {roles.App, "user"}, "staff": {roles.Staff, "staff system"}, "owner": {roles.Owner, "user staff system"}, "another": {roles.ReadOnly, ""},
	} {
		conn := migrationstest.Connect(t, allowed.db)
		for _, actor := range []string{"user", "staff", "system"} {
			id, code, message := "gen_random_uuid()", "", ""
			if actor == "system" {
				id = "NULL"
			}
			if !strings.Contains(allowed.actors, actor) {
				code, message = noPrivilege, "may not write a row of the actor type "+actor
			} else {
				rows++
			}
			t.Run(role+" as "+actor, func(t *testing.T) {
				expect(t, conn, code, message, fmt.Sprintf(auditRow, "'"+actor+"', "+id+", NULL, 'a', 'b', NULL, NULL, NULL, NULL, NULL"))
				expect(t, conn, code, message, "INSERT INTO security_events (id, kind, actor_type) VALUES (gen_random_uuid(), 'login_failed', '"+actor+"')")
			})
		}
	}
	// The one row of the system that the role of customers writes: it seals their TOTP secrets again. It
	// says nothing about the secrets of staff or about anybody in particular.
	app := migrationstest.Connect(t, roles.App)
	expect(t, app, "", "", fmt.Sprintf(auditRow, `'system', NULL, NULL, 'secrets.totp_keys_rotated', 'secrets', NULL, NULL, NULL, NULL, '{"surface": "customers"}'`))
	for _, values := range []string{
		`'staff', gen_random_uuid(), NULL, 'secrets.totp_keys_rotated', 'secrets', NULL, NULL, NULL, NULL, '{"surface": "customers"}'`,
		`'system', NULL, NULL, 'secrets.totp_keys_rotated', 'secrets', NULL, NULL, NULL, NULL, '{"surface": "staff"}'`,
		`'system', NULL, NULL, 'secrets.totp_keys_rotated', 'secrets', NULL, NULL, NULL, NULL, NULL`,
		`'system', NULL, NULL, 'secrets.totp_keys_rotated', 'staff_user', 'x', NULL, NULL, NULL, '{"surface": "customers"}'`,
		`'system', NULL, gen_random_uuid(), 'secrets.totp_keys_rotated', 'secrets', NULL, NULL, NULL, NULL, '{"surface": "customers"}'`,
		`'system', NULL, NULL, 'approval_request.approved', 'secrets', NULL, NULL, NULL, NULL, '{"surface": "customers"}'`,
	} {
		expect(t, app, noPrivilege, "may not write a row of the actor type", fmt.Sprintf(auditRow, values))
	}
	expectChain(t, owner, rows+1)
}

// The functions with the rights of the owner do what they are for and nothing that the caller chose.
func TestTheFunctionsOfTheOwnerCannotBeSteered(t *testing.T) {
	owner, staff, app := seeded(t)
	expect(t, staff, "", "", `INSERT INTO approval_requests (id, kind, subject_type, payload, reason, requested_by)
		SELECT gen_random_uuid(), 'org_limit_change', 'organization', '{}', 'test', id FROM staff_users`)
	expect(t, staff, "", "", `INSERT INTO staff_sessions (id, staff_user_id, token_hash, expires_at)
		SELECT gen_random_uuid(), id, 'a', now() + interval '1 hour' FROM staff_users`)
	// Tables, a function and a type of the caller with the names that the functions use.
	expect(t, owner, "", "", "CREATE SCHEMA other", "GRANT ALL ON SCHEMA other TO bdrouter_app")
	expect(t, app, "", "",
		"CREATE TEMP TABLE system_settings AS SELECT 'approval_lifetime_hours' AS key, '0'::jsonb AS value",
		"CREATE TEMP TABLE staff_sessions (id uuid, revoked_at timestamptz, expires_at timestamptz)",
		"CREATE FUNCTION other.now() RETURNS timestamptz LANGUAGE sql AS $$ SELECT 'infinity'::timestamptz $$",
		"SET search_path = other, pg_temp, pg_catalog, public")
	for _, function := range []string{"expire_approval_requests", "delete_expired_staff_sessions", "delete_expired_idempotency_keys", "delete_expired_security_events"} {
		if n := query[int](t, app, "SELECT public."+function+"()")[0]; n != 0 {
			t.Errorf("%s changed %d rows that are not due", function, n)
		}
	}

	const status = "SELECT status FROM model_routes"
	route := query[string](t, owner, "SELECT id::text FROM model_routes")[0]
	expect(t, app, "", "", "SELECT public.disable_model_route('"+route+"')")
	if got := query[string](t, owner, status)[0]; got != "disabled" {
		t.Errorf("the route is %s", got)
	}
	// It has no way back, and without a route it does nothing.
	expect(t, app, "", "", "SELECT public.disable_model_route('"+route+"')")
	expect(t, owner, "", "", "UPDATE model_routes SET status = 'active'")
	expect(t, app, "", "", "SELECT public.disable_model_route(NULL)", "SELECT public.disable_model_route(gen_random_uuid())")
	if got := query[string](t, owner, status)[0]; got != "active" {
		t.Errorf("another route is %s", got)
	}
}

// Migration 0017 takes rights away on a database that the processes of Phase 3 filled, and touches no row.
func TestTheRoleOfStaffComesToADatabaseWithRows(t *testing.T) {
	const lastOfPhase3 = 16
	roles := dbtest.NewWithRoles(t)
	owner := migrationstest.Connect(t, roles.Owner)
	// What the bootstrap script of Phase 3 gave to every new table.
	expect(t, owner, "", "", "ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT SELECT, INSERT ON TABLES TO bdrouter_app",
		"ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT SELECT ON TABLES TO bdrouter_ro")
	all, err := migrate.Load(migrations.FS)
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	if _, err := migrate.Run(t.Context(), owner, all[:lastOfPhase3], log); err != nil {
		t.Fatal(err)
	}
	if _, err := devseed.Run(t.Context(), owner, config.NewSecret("dev-only-test-pepper")); err != nil {
		t.Fatal(err)
	}
	app, staff := migrationstest.Connect(t, roles.App), migrationstest.Connect(t, roles.Staff)
	const setPassword = "UPDATE staff_users SET password_hash = 'x'"
	expect(t, app, "", "", setPassword, // the gap that the migration closes
		"INSERT INTO staff_sessions (id, staff_user_id, token_hash, expires_at) SELECT gen_random_uuid(), id, 'a', now() + interval '1 hour' FROM staff_users",
		`INSERT INTO approval_requests (id, kind, subject_type, payload, reason, requested_by, created_at)
		 SELECT gen_random_uuid(), 'refund', 'test', '{}', 'test', id, now() - interval '8 days' FROM staff_users`,
		`INSERT INTO idempotency_keys (scope, key, request_hash, state, locked_until, expires_at)
		 VALUES ('staff:1:POST:/x', 'k', 'h', 'in_progress', now(), now() + interval '1 day'), ('user:1:org:1:POST:/x', 'k', 'h', 'in_progress', now(), now() + interval '1 day')`,
		"INSERT INTO org_limits (org_id, rpm_limit) SELECT id, 7 FROM organizations",
		"INSERT INTO security_events (id, kind, actor_type) VALUES (gen_random_uuid(), 'staff_login', 'staff')",
		fmt.Sprintf(auditRow, "'staff', gen_random_uuid(), NULL, 'a', 'b', NULL, NULL, NULL, NULL, NULL"),
		fmt.Sprintf(auditRow, "'system', NULL, NULL, 'a', 'b', NULL, NULL, NULL, NULL, NULL"))
	const rows = `SELECT concat_ws('|', (SELECT string_agg(x::text, ',' ORDER BY id) FROM staff_users x), (SELECT string_agg(x::text, ',') FROM staff_sessions x),
		(SELECT string_agg(x::text, ',' ORDER BY id) FROM approval_requests x), (SELECT string_agg(x::text, ',' ORDER BY scope) FROM idempotency_keys x),
		(SELECT string_agg(x::text, ',') FROM org_limits x), (SELECT string_agg(x::text, ',' ORDER BY seq) FROM audit_logs x),
		(SELECT string_agg(x::text, ',') FROM security_events x), (SELECT string_agg(x::text, ',') FROM organizations x), (SELECT string_agg(x::text, ',') FROM users x))`
	before := query[string](t, owner, rows)[0]

	// Without the role nothing happens, and the message says what to do.
	broken := append([]migrate.Migration(nil), all[:lastOfPhase3+1]...)
	broken[lastOfPhase3].SQL = strings.ReplaceAll(broken[lastOfPhase3].SQL, "bdrouter_staff", "bdrouter_absent")
	n, err := migrate.Run(t.Context(), owner, broken, log)
	if n != 0 || err == nil || !strings.Contains(err.Error(), "the role bdrouter_absent does not exist: the administrator of the server must first run the script that creates the roles") {
		t.Errorf("without the role: %d migrations, %v", n, err)
	}
	expect(t, app, "", "", setPassword)
	if got := query[int](t, owner, "SELECT count(*) FROM migration.history")[0]; got != lastOfPhase3 {
		t.Errorf("%d migrations in the history", got)
	}

	if n, err := migrate.Run(t.Context(), owner, all, log); err != nil || n != len(all)-lastOfPhase3 {
		t.Fatalf("%d migrations, %v", n, err)
	}
	if after := query[string](t, owner, rows)[0]; after != before {
		t.Errorf("before %s\nafter  %s", before, after)
	}
	expect(t, app, noPrivilege, "staff_users", setPassword)
	expect(t, staff, "", "", setPassword)
	if got := query[int](t, app, "SELECT expire_approval_requests()")[0]; got != 1 {
		t.Errorf("%d requests expired, want the old one", got)
	}
	for conn, want := range map[string]string{"app": "user:1:org:1:POST:/x", "staff": "staff:1:POST:/x"} {
		c := map[string]*pgx.Conn{"app": app, "staff": staff}[conn]
		if got := strings.Join(query[string](t, c, "SELECT scope FROM idempotency_keys"), " "); got != want {
			t.Errorf("%s sees the idempotency keys of %s", conn, got)
		}
	}
}

// A BEFORE trigger moves the end of the chain, and "ON CONFLICT DO NOTHING" keeps what a BEFORE trigger
// did for a row that it then leaves out. One such statement would break the chain for good, and with
// that stop every export of its head.
func TestARowThatIsLeftOutBreaksNoAuditChain(t *testing.T) {
	roles := migrationstest.New(t)
	rows := 0
	for actor, db := range map[string]config.Database{"user": roles.App, "staff": roles.Staff} {
		conn := migrationstest.Connect(t, db)
		row := func(id string) string {
			return strings.Replace(fmt.Sprintf(auditRow, "'"+actor+"', gen_random_uuid(), NULL, 'a', 'b', NULL, NULL, NULL, NULL, NULL"),
				"gen_random_uuid()", "md5('"+actor+id+"')::uuid", 1)
		}
		expect(t, conn, "", "", row("1"))
		expect(t, conn, uniqueViolation, "exists already", row("1")+" ON CONFLICT DO NOTHING")
		expect(t, conn, uniqueViolation, "exists already", row("1")+" ON CONFLICT (id) DO NOTHING")
		// Twice in one statement.
		insert, values, _ := strings.Cut(row("2"), "VALUES")
		expect(t, conn, uniqueViolation, "exists already", insert+"VALUES"+values+", "+values+" ON CONFLICT DO NOTHING")
		expect(t, conn, "", "", row("3"))
		rows += 2
	}
	expectChain(t, migrationstest.Connect(t, roles.Owner), rows)
}

// expectChain checks the number of audit rows, that each follows the one before it, and that the next
// one will follow the last.
func expectChain(t *testing.T, owner *pgx.Conn, rows int) {
	t.Helper()
	if got := query[string](t, owner, `
		SELECT concat(count(*) FILTER (WHERE linked), ' of ', count(*), ', end ', (SELECT seq FROM audit_chain) - max(seq))
		  FROM (SELECT seq, seq = row_number() OVER w AND prev_hash = lag(row_hash, 1, decode(repeat('00', 32), 'hex')) OVER w AS linked
		          FROM audit_logs WINDOW w AS (ORDER BY seq)) AS log`)[0]; got != fmt.Sprintf("%d of %d, end 0", rows, rows) {
		t.Errorf("linked rows: %s, want %d", got, rows)
	}
}

// The role of customers posts what a request cost, and nothing that a member of staff would do: no
// credit, no use of an approval that staff made for something else, and no name of a staff user.
func TestTheRoleOfCustomersCreditsNoWallet(t *testing.T) {
	owner, _, app := seeded(t)
	requests, approved := map[string]string{}, map[string]string{}
	for _, kind := range []string{"manual_topup", "wallet_adjustment", "goodwill_credit", "refund"} {
		requests[kind], approved[kind] = approvalRequest(kind, "approved")
		expect(t, owner, "", "", requests[kind])
	}
	const staffUser = "(SELECT id FROM staff_users)"
	staffID := "'" + query[string](t, owner, "SELECT "+staffUser+"::text")[0] + "'"
	const before = "SELECT concat((SELECT count(*) FROM ledger_transactions), ' ', (SELECT count(*) FROM reconciliation_items))"
	state := query[string](t, owner, before)[0]

	post := func(key, kind, columns, values string) []string {
		return []string{
			strings.NewReplacer("reference_type)", "reference_type"+columns+")", "'usage_capture'", "'"+kind+"'", "'test')", "'test'"+values+")").Replace(header(key)),
			entry(key, wallet, "credit", 5, "BDT"), entry(key, "adjustment", "debit", 5, "BDT"),
		}
	}
	for kind, approval := range map[string]string{
		"topup": "manual_topup", "adjustment": "wallet_adjustment", "goodwill_credit": "goodwill_credit", "refund": "refund",
		"writeoff": "wallet_adjustment", "chargeback": "wallet_adjustment", "refund_payout": "refund",
	} {
		expect(t, app, noPrivilege, "", post(kind+" approved", kind, ", approval_request_id", ", "+approved[approval])...)
	}
	for _, kind := range []string{"topup", "payout", "refund_payout", "chargeback"} { // the table asks for no approval
		expect(t, app, noPrivilege, "may only post a usage_capture", post(kind, kind, "", "")...)
	}
	expect(t, app, noPrivilege, "", post("reversal", "reversal", ", reverses_transaction_id", ", (SELECT id FROM ledger_transactions LIMIT 1)")...)
	expect(t, app, noPrivilege, "may not credit a wallet", post("capture", "usage_capture", "", "")...)
	expect(t, app, noPrivilege, "", post("named", "usage_capture", ", created_by", ", "+staffID)...)
	expect(t, app, noPrivilege, "", post("earlier", "usage_capture", ", posted_at", ", now() - interval '1 year'")...)
	expect(t, app, noPrivilege, "", `INSERT INTO reconciliation_items (id, code, subject_type, subject_id, severity, status, resolved_by, resolved_at)
		VALUES (gen_random_uuid(), 'wallet_balance_mismatch', 'wallet', 'w', 'critical', 'ignored', `+staffID+`, now())`)
	if got := query[string](t, owner, before)[0]; got != state {
		t.Errorf("before %s, after %s", state, got)
	}

	// The owner, and with it the development seed, still does.
	expect(t, owner, "", "", post("owner", "topup", ", approval_request_id", ", "+approved["manual_topup"])...)
}
