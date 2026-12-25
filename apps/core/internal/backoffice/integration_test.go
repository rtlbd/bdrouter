//go:build integration

package backoffice

import (
	"encoding/json"
	"errors"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/rtlbd/bdrouter/apps/core/internal/approvals"
	"github.com/rtlbd/bdrouter/apps/core/internal/devseed"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/database"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/problem"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/webapi"
	"github.com/rtlbd/bdrouter/apps/core/internal/staff"
	"github.com/rtlbd/bdrouter/apps/core/internal/staff/stafftest"
	"github.com/rtlbd/bdrouter/apps/core/migrations/migrationstest"
)

var client = webapi.Client{IP: netip.MustParseAddr("192.0.2.9")}

type fixture struct {
	*testing.T
	*Service
	owner                         *pgx.Conn
	ownerURL, workerURL           config.Database
	orgID, userID, keyID, wallet  uuid.UUID // of the development seed
	readonly, support, supervisor staff.Session
}

func setup(t *testing.T) *fixture {
	t.Helper()
	roles := migrationstest.New(t)
	pool, err := database.OpenPool(t.Context(), roles.Staff)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	f := &fixture{T: t, owner: migrationstest.Connect(t, roles.Owner), ownerURL: roles.Owner, workerURL: roles.Worker}
	f.Service = New(pool, approvals.New(pool, Kinds()))
	if _, err := devseed.Run(t.Context(), migrationstest.Connect(t, roles.Owner), config.NewSecret("dev-only-pepper")); err != nil {
		t.Fatal(err)
	}
	if err := f.owner.QueryRow(t.Context(), `
		SELECT o.id, m.user_id, k.id, w.id FROM organizations o JOIN organization_members m ON m.org_id = o.id
		  JOIN api_keys k ON k.org_id = o.id JOIN wallets w ON w.org_id = o.id`).Scan(&f.orgID, &f.userID, &f.keyID, &f.wallet); err != nil {
		t.Fatal(err)
	}
	f.exec("UPDATE staff_users SET status = 'disabled'") // the one of the seed
	f.readonly, f.support, f.supervisor = stafftest.New(t, f.owner, staff.Readonly), stafftest.New(t, f.owner, staff.Support), stafftest.New(t, f.owner, staff.Owner)
	return f
}

func (f *fixture) exec(sql string, args ...any) {
	f.Helper()
	if _, err := f.owner.Exec(f.Context(), sql, args...); err != nil {
		f.Fatal(err)
	}
}

func (f *fixture) one(sql string, args ...any) string {
	f.Helper()
	var got string
	if err := f.owner.QueryRow(f.Context(), "SELECT coalesce(("+sql+")::text, 'null')", args...).Scan(&got); err != nil {
		f.Fatal(err)
	}
	return got
}

func (f *fixture) want(got, want any, what string) {
	f.Helper()
	if got != want {
		f.Errorf("%s: got %v, want %v", what, got, want)
	}
}

func (f *fixture) wantErr(err, want error, what string) {
	f.Helper()
	if !errors.Is(err, want) || want == nil && err != nil {
		f.Errorf("%s: got %v, want %v", what, err, want)
	}
}

// audited returns the rows since the last call: action, actor, target, organization, after.
func (f *fixture) audited() string {
	f.Helper()
	rows := f.one(`SELECT string_agg(concat_ws(' ', action, CASE actor_id WHEN $1 THEN 'readonly' WHEN $2 THEN 'support' WHEN $3 THEN 'owner' END,
		                 target_type, CASE WHEN target_id = $4::text THEN 'org' WHEN target_id = $5::text THEN 'user' WHEN target_id = $6::text THEN 'wallet' ELSE target_id END,
		                 CASE WHEN org_id::text = $4::text THEN 'in-org' ELSE org_id::text END, host(ip), before, after), '; ' ORDER BY seq)
		            FROM audit_logs WHERE actor_type = 'staff' AND seq > (SELECT coalesce(max(seq), 0) FROM read_so_far)`,
		f.readonly.User.ID, f.support.User.ID, f.supervisor.User.ID, f.orgID, f.userID, f.wallet)
	f.exec("INSERT INTO read_so_far SELECT coalesce(max(seq), 0) FROM audit_logs")
	return rows
}

func (f *fixture) startAudit() {
	f.Helper()
	f.exec("CREATE TEMP TABLE read_so_far (seq bigint)")
	f.exec("INSERT INTO read_so_far SELECT coalesce(max(seq), 0) FROM audit_logs")
}

var all = webapi.Page{Limit: 100, Before: uuid.Max}

func TestOrganizations(t *testing.T) {
	f := setup(t)
	f.startAudit()
	f.exec("UPDATE organizations SET name = 'Anna 100% Ltd', slug = 'anna-1' WHERE id = $1", f.orgID)
	other := ids.New()
	f.exec("INSERT INTO organizations (id, name, slug, status) VALUES ($1, 'Other_', 'other', 'closed')", other)
	for _, c := range []struct {
		text, status string
		want         []uuid.UUID
	}{
		{"", "", []uuid.UUID{other, f.orgID}}, {"NNA", "", []uuid.UUID{f.orgID}}, {"NA-1", "", []uuid.UUID{f.orgID}}, {"0%", "", []uuid.UUID{f.orgID}},
		{"%", "", []uuid.UUID{f.orgID}}, {"_", "", []uuid.UUID{other}}, {"", "closed", []uuid.UUID{other}}, {"anna", "closed", nil},
	} {
		list, err := f.ListOrganizations(t.Context(), client, f.readonly, c.text, c.status, all)
		f.wantErr(err, nil, "list")
		f.want(len(list.Data), len(c.want), "organizations for "+c.text+c.status)
		for i := range min(len(list.Data), len(c.want)) {
			f.want(list.Data[i].ID, c.want[i], "organization")
		}
	}
	f.audited()
	_, err := f.ListOrganizations(t.Context(), client, f.readonly, "anna", "active", all)
	f.wantErr(err, nil, "list")
	f.want(f.audited(), `organization.listed readonly organization 192.0.2.9 {"filters": ["q", "status"]}`, "audit of a search, without its text")
	first, err := f.ListOrganizations(t.Context(), client, f.readonly, "", "", webapi.Page{Limit: 1, Before: uuid.Max})
	f.wantErr(err, nil, "first page")
	f.want(first.NextCursor != nil, true, "another page")
	f.want(f.audited(), `organization.listed readonly organization 192.0.2.9 {"filters": []}`, "audit of the whole list")

	detail, err := f.Organization(t.Context(), client, f.readonly, f.orgID)
	f.wantErr(err, nil, "one")
	if detail.Name != "Anna 100% Ltd" || len(detail.Members) != 1 || detail.Members[0].UserID != f.userID || detail.Wallet == nil || detail.Wallet.ID != f.wallet {
		t.Errorf("got %+v", detail)
	}
	f.want(f.audited(), "organization.viewed readonly organization org in-org 192.0.2.9", "audit")
	catalog := stafftest.New(t, f.owner, staff.Catalog)
	detail, err = f.Organization(t.Context(), client, catalog, f.orgID)
	f.wantErr(err, nil, "one")
	f.want(detail.Wallet == nil, true, "no wallet for a role that may not see it")
	f.audited()
	_, err = f.Organization(t.Context(), client, f.readonly, ids.New())
	f.wantErr(err, problem.NotFound, "an unknown id")
	f.want(f.audited(), "null", "audit of nothing")
}

func TestOrganizationStatus(t *testing.T) {
	f := setup(t)
	f.startAudit()
	change := func(status, reason string) error {
		o, err := f.SetOrganizationStatus(t.Context(), client, f.support, f.orgID, StatusChange{Status: status, Reason: reason})
		if err == nil {
			f.want(o.Status, status, "answer")
		}
		return err
	}
	f.wantErr(change("suspended", " fraud "), nil, "suspend")
	f.want(f.audited(), `organization.status_changed support organization org in-org 192.0.2.9 {"status": "active"} {"reason": "fraud", "status": "suspended"}`, "audit")
	f.wantErr(change("suspended", "again"), nil, "the same status")
	f.want(f.audited(), "null", "audit of no change")
	f.wantErr(change("active", "cleared"), nil, "reactivate")
	f.audited()
	f.wantErr(change("closed", "x"), problem.Invalid("", ""), "another status")
	f.wantErr(change("suspended", " "), problem.Invalid("", ""), "no reason")
	_, err := f.SetOrganizationStatus(t.Context(), client, f.support, ids.New(), StatusChange{Status: "active", Reason: "x"})
	f.wantErr(err, problem.NotFound, "an unknown id")
	f.exec("UPDATE organizations SET status = 'closed'")
	f.wantErr(change("active", "x"), problem.Conflict, "a closed organization")
	f.exec("UPDATE staff_sessions SET revoked_at = now()")
	f.wantErr(change("active", "x"), problem.Unauthenticated, "a session that has ended")
	f.want(f.audited(), "null", "audit of refusals")
}

func TestUsers(t *testing.T) {
	f := setup(t)
	f.startAudit()
	email := f.one("SELECT email FROM users WHERE id = $1", f.userID)
	for _, c := range []struct {
		email, status string
		want          int
		filters       string
	}{{"", "", 1, "[]"}, {" " + strings.ToUpper(email), "", 1, `["email"]`}, {email[:8], "", 0, `["email"]`}, {email, "suspended", 0, `["email", "status"]`}} {
		list, err := f.ListUsers(t.Context(), client, f.readonly, c.email, c.status, all)
		f.wantErr(err, nil, "list")
		f.want(len(list.Data), c.want, "users for "+c.email+c.status)
		f.want(f.audited(), `user.listed readonly user 192.0.2.9 {"filters": `+c.filters+`}`, "audit")
	}
	detail, err := f.User(t.Context(), client, f.readonly, f.userID)
	f.wantErr(err, nil, "one")
	if detail.Email != email || detail.MFAEnabled || len(detail.Organizations) != 1 || detail.Organizations[0].ID != f.orgID || detail.Organizations[0].Role != "owner" {
		t.Errorf("got %+v", detail)
	}
	f.want(f.audited(), "user.viewed readonly user user 192.0.2.9", "audit")
	f.exec("INSERT INTO user_mfa_factors (id, user_id, type, secret_encrypted) VALUES ($1, $1, 'totp', 'x')", f.userID)
	for _, confirmed := range []bool{false, true} {
		detail, err = f.User(t.Context(), client, f.readonly, f.userID)
		f.wantErr(err, nil, "one")
		f.want(detail.MFAEnabled, confirmed, "second factor")
		f.exec("UPDATE user_mfa_factors SET confirmed_at = now()")
	}
	_, err = f.User(t.Context(), client, f.readonly, ids.New())
	f.wantErr(err, problem.NotFound, "an unknown id")
}

func TestUserStatus(t *testing.T) {
	f := setup(t)
	f.startAudit()
	f.exec(`INSERT INTO sessions (id, user_id, token_hash, expires_at) VALUES ($1, $1, 'dev-only', now() + interval '1 hour')`, f.userID)
	open := func() string { return f.one("SELECT count(*) FROM sessions WHERE revoked_at IS NULL") }
	change := func(status string) error {
		u, err := f.SetUserStatus(t.Context(), client, f.support, f.userID, StatusChange{Status: status, Reason: "why"})
		if err == nil {
			f.want(u.Status, status, "answer")
		}
		return err
	}
	f.wantErr(change("active"), nil, "the same status")
	f.want(open(), "1", "sessions after no change")
	f.want(f.audited(), "null", "audit of no change")
	f.wantErr(change("suspended"), nil, "disable")
	f.want(open(), "0", "sessions")
	f.want(f.one("SELECT status FROM api_keys"), "active", "the key of the organization")
	f.want(f.audited(), `user.status_changed support user user 192.0.2.9 {"status": "active"} {"reason": "why", "status": "suspended"}`, "audit")
	f.wantErr(change("active"), nil, "enable")
	f.want(open(), "0", "sessions after the user is enabled")
	_, err := f.SetUserStatus(t.Context(), client, f.support, ids.New(), StatusChange{Status: "active", Reason: "x"})
	f.wantErr(err, problem.NotFound, "an unknown id")
	f.wantErr(change("deleted"), problem.Invalid("", ""), "another status")
	f.exec("UPDATE users SET status = 'deleted'")
	f.wantErr(change("active"), problem.Conflict, "a deleted user")
	f.exec("UPDATE staff_users SET status = 'disabled'")
	f.wantErr(change("active"), problem.Unauthenticated, "by a disabled staff user")
}

func TestLimitsNeedTwoPeople(t *testing.T) {
	f := setup(t)
	f.startAudit()
	field := func(v int64) webapi.Field[int64] { return webapi.Field[int64]{Set: true, Value: &v} }
	null := webapi.Field[int64]{Set: true}
	for _, bad := range []LimitsChange{
		{RPMLimit: field(1), TPMLimit: null, Reason: "x"}, {RPMLimit: field(0), TPMLimit: null, MaxConcurrentRequests: null, Reason: "x"},
		{RPMLimit: field(1 << 31), TPMLimit: null, MaxConcurrentRequests: null, Reason: "x"}, {RPMLimit: null, TPMLimit: null, MaxConcurrentRequests: null},
	} {
		_, err := f.RequestLimits(t.Context(), client, f.support, nil, f.orgID, bad)
		f.wantErr(err, problem.Invalid("", ""), "a wrong change")
	}
	in := LimitsChange{RPMLimit: field(600), TPMLimit: null, MaxConcurrentRequests: field(40), Reason: "growth"}
	_, err := f.RequestLimits(t.Context(), client, f.support, nil, ids.New(), in)
	f.wantErr(err, problem.NotFound, "an unknown organization")
	_, err = f.RequestLimits(t.Context(), client, f.readonly, nil, f.orgID, in)
	f.wantErr(err, problem.Forbidden, "a role without the permission")
	f.want(f.audited(), "null", "audit of refusals")

	request, err := f.RequestLimits(t.Context(), client, f.support, nil, f.orgID, in)
	f.wantErr(err, nil, "request")
	limits, err := f.Limits(t.Context(), client, f.readonly, f.orgID)
	f.wantErr(err, nil, "limits")
	f.want(limits, Limits{}, "limits before the approval")
	f.want(strings.HasSuffix(f.audited(), "; organization.viewed readonly organization org in-org 192.0.2.9"), true, "audit of the limits")
	_, err = f.approvals.Approve(t.Context(), client, f.supervisor, request.ID, "")
	f.wantErr(err, nil, "approve")
	f.want(f.audited(), "approval_request.approved owner approval_request "+request.ID.String()+` in-org 192.0.2.9 {"rpm_limit": null, "tpm_limit": null, "max_concurrent_requests": null} `+
		`{"kind": "org_limit_change", "rpm_limit": 600, "tpm_limit": null, "subject_id": "`+f.orgID.String()+`", "subject_type": "organization", "single_operator": false, "max_concurrent_requests": 40}`, "audit")
	limits, err = f.Limits(t.Context(), client, f.readonly, f.orgID)
	f.wantErr(err, nil, "limits")
	if limits.RPMLimit == nil || *limits.RPMLimit != 600 || limits.TPMLimit != nil || *limits.MaxConcurrentRequests != 40 || *limits.UpdatedBy != f.supervisor.User.ID {
		t.Errorf("got %+v", limits)
	}

	// Back to the defaults, by a request that waits while the organization is closed.
	back, err := f.RequestLimits(t.Context(), client, f.support, nil, f.orgID, LimitsChange{RPMLimit: null, TPMLimit: null, MaxConcurrentRequests: null, Reason: "back"})
	f.wantErr(err, nil, "request")
	f.exec("UPDATE organizations SET status = 'closed'")
	_, err = f.RequestLimits(t.Context(), client, f.support, nil, f.orgID, in)
	f.wantErr(err, problem.Conflict, "a closed organization")
	_, err = f.approvals.Approve(t.Context(), client, f.supervisor, back.ID, "")
	f.wantErr(err, problem.ApprovalNotApplied, "approve for a closed organization")
	f.want(f.one("SELECT status FROM approval_requests WHERE id = $1", back.ID), "pending", "status")
	f.want(f.one("SELECT rpm_limit FROM org_limits"), "600", "limit")
	f.exec("UPDATE organizations SET status = 'active'")
	_, err = f.approvals.Approve(t.Context(), client, f.supervisor, back.ID, "")
	f.wantErr(err, nil, "approve")
	f.want(f.one("SELECT num_nonnulls(rpm_limit, tpm_limit, max_concurrent_requests) FROM org_limits"), "0", "limits")

	_, err = f.Limits(t.Context(), client, f.readonly, ids.New())
	f.wantErr(err, problem.NotFound, "the limits of an unknown organization")
}

// A request holds all three limits. Approved late, it would undo a change that was decided after it.
func TestARequestFromBeforeAnotherChangeIsNotApplied(t *testing.T) {
	f := setup(t)
	request := func(rpm int64) approvals.Approval {
		a, err := f.RequestLimits(t.Context(), client, f.support, nil, f.orgID, LimitsChange{
			RPMLimit: webapi.Field[int64]{Set: true, Value: &rpm}, TPMLimit: webapi.Field[int64]{Set: true}, MaxConcurrentRequests: webapi.Field[int64]{Set: true}, Reason: "x"})
		f.wantErr(err, nil, "request")
		return a
	}
	approve := func(a approvals.Approval) error {
		_, err := f.approvals.Approve(t.Context(), client, f.supervisor, a.ID, "")
		return err
	}
	wide, narrow := request(10_000), request(5)
	f.wantErr(approve(narrow), nil, "the limits after an incident")
	f.wantErr(approve(wide), problem.ApprovalNotApplied, "a request from before the incident")
	f.want(f.one("SELECT rpm_limit FROM org_limits"), "5", "limit")
	f.want(f.one("SELECT status FROM approval_requests WHERE id = $1", wide.ID), "pending", "status")
	f.wantErr(approve(request(10_000)), nil, "a request that knows the present limits")
}

func TestAPayloadWithAnUnknownFieldIsNotApplied(t *testing.T) {
	f := setup(t)
	request, err := f.approvals.Request(t.Context(), client, f.support, nil, approvals.Proposal{Kind: approvals.OrgLimitChange, SubjectType: "organization",
		SubjectID: &f.orgID, Payload: map[string]any{"rpm_limit": 1, "monthly_limit": 2}, Reason: "x"})
	f.wantErr(err, nil, "request")
	_, err = f.approvals.Approve(t.Context(), client, f.supervisor, request.ID, "")
	if err == nil || !strings.Contains(err.Error(), "monthly_limit") {
		t.Errorf("got %v", err)
	}
	f.want(f.one("SELECT count(*) FROM org_limits"), "0", "limits")
}

func TestWallets(t *testing.T) {
	f := setup(t)
	f.startAudit()
	yes, no, unknown := true, false, ids.New()
	for _, c := range []struct {
		filter WalletFilter
		want   int
		audit  string
	}{
		{WalletFilter{}, 1, "null"},
		{WalletFilter{Negative: &no, Status: "active"}, 1, "null"},
		{WalletFilter{Negative: &yes}, 0, "null"},
		{WalletFilter{Status: "frozen"}, 0, "null"},
		{WalletFilter{OrgID: &f.orgID, Status: "frozen"}, 0, `organization.viewed readonly organization org in-org 192.0.2.9 {"filters": ["org_id", "status"]}`},
		{WalletFilter{OrgID: &unknown}, 0, "null"},
	} {
		list, err := f.ListWallets(t.Context(), client, f.readonly, c.filter, all)
		f.wantErr(err, nil, "list")
		f.want(len(list.Data), c.want, "wallets")
		f.want(f.audited(), c.audit, "audit")
	}

	for i, status := range []string{"held", "held", "released"} {
		f.exec(`INSERT INTO wallet_reservations (id, wallet_id, request_id, original_amount_micros, amount_micros, status, closed_by, closed_at, price_snapshot, expires_at)
			VALUES (gen_random_uuid(), $1, gen_random_uuid(), 100, $2, $3, CASE WHEN $3 <> 'held' THEN 'worker' END, CASE WHEN $3 <> 'held' THEN now() END, '{}', now())`, f.wallet, 10+i, status)
	}
	f.exec("UPDATE wallets SET reserved_micros = 21")
	w, err := f.Wallet(t.Context(), client, f.readonly, f.wallet)
	f.wantErr(err, nil, "one")
	if w.OpenHoldsCount != 2 || w.OpenHoldsMicros != 21 || w.BalanceMicros != 500_000_000 || w.AvailableMicros != 499_999_979 || w.OrgID != f.orgID {
		t.Errorf("got %+v", w)
	}
	f.want(f.audited(), "wallet.viewed readonly wallet wallet in-org 192.0.2.9", "audit")
	_, err = f.Wallet(t.Context(), client, f.readonly, unknown)
	f.wantErr(err, problem.NotFound, "an unknown id")
}

func TestLedger(t *testing.T) {
	f := setup(t)
	f.startAudit()
	now := time.Now().Add(time.Minute)
	before := now.Add(-time.Hour)
	for _, c := range []struct {
		filter LedgerFilter
		want   int
		names  string
	}{
		{LedgerFilter{}, 1, "[]"}, {LedgerFilter{Type: "goodwill_credit", From: &before, To: &now}, 1, `["from", "to", "type"]`},
		{LedgerFilter{Type: "topup"}, 0, `["type"]`}, {LedgerFilter{From: &now}, 0, `["from"]`}, {LedgerFilter{To: &before}, 0, `["to"]`},
	} {
		list, err := f.Ledger(t.Context(), client, f.readonly, f.wallet, c.filter, all)
		f.wantErr(err, nil, "list")
		f.want(len(list.Data), c.want, "entries for "+c.names)
		if len(list.Data) == 1 {
			e := list.Data[0]
			if e.Direction != "credit" || e.AmountMicros != 500_000_000 || e.WalletBalanceAfterMicros != 500_000_000 || e.Type != "goodwill_credit" || e.ApprovalRequestID == nil {
				t.Errorf("got %+v", e)
			}
		}
		f.want(f.audited(), `wallet.ledger_viewed readonly wallet wallet in-org 192.0.2.9 {"filters": `+c.names+`}`, "audit")
	}
	_, err := f.Ledger(t.Context(), client, f.readonly, ids.New(), LedgerFilter{}, all)
	f.wantErr(err, problem.NotFound, "an unknown wallet")
	f.want(f.audited(), "null", "audit of nothing")
}

func TestInferenceRequests(t *testing.T) {
	f := setup(t)
	open, settled, attempt := ids.New(), ids.New(), ids.New()
	for _, id := range []uuid.UUID{open, settled} {
		f.exec(`INSERT INTO inference_requests (id, org_id, api_key_id, model_id, provider_model_id, gateway_profile_id, endpoint, stream, status, outcome, attempt_id, error_code)
			SELECT $1, $2, $3, m.id, pm.id, g.id, 'chat_completions', true, CASE WHEN $4 THEN 'settled' ELSE 'in_flight' END, CASE WHEN $4 THEN 'success' END,
			       CASE WHEN $4 THEN $5::uuid ELSE gen_random_uuid() END, CASE WHEN $4 THEN 'odd' END
			  FROM models m, provider_models pm, gateway_profiles g LIMIT 1`, id, f.orgID, f.keyID, id == settled, attempt)
	}
	f.exec(`INSERT INTO usage_records (request_id, org_id, api_key_id, model_id, provider_model_id, billing_mode, usage_source, input_tokens, total_tokens,
		       provider_cost_usd, list_price_usd, charge_micros, hold_micros, currency, fx_rate_id, provider_price_version_id, model_price_version_id, ledger_transaction_id, estimation_detail)
		SELECT r.id, r.org_id, r.api_key_id, r.model_id, r.provider_model_id, 'managed', 'provider_reported', 12, 12, 0.0000240, 0.0100000, 1250000, 2000000, 'BDT', x.id, p.id, l.id, t.id, '{"a": 1}'
		  FROM inference_requests r, fx_rates x, provider_price_versions p, model_price_versions l, ledger_transactions t WHERE r.id = $1 LIMIT 1`, settled)
	f.startAudit()

	r, err := f.Request(t.Context(), client, f.readonly, settled)
	f.wantErr(err, nil, "one")
	text, err := json.Marshal(r)
	f.wantErr(err, nil, "encode")
	for _, part := range []string{`"charge_micros":1250000`, `"list_price_usd":"0.01"`, `"fx_rate":"125"`, `"provider_cost_usd":"0.000024"`, `"absorbed_cost_usd":null`,
		`"input_tokens":12`, `"estimation_detail":{"a": 1}`, `"currency":"BDT"`, `"outcome":"success"`} {
		if !strings.Contains(strings.ReplaceAll(string(text), `{"a":1}`, `{"a": 1}`), part) {
			t.Errorf("%s is missing in %s", part, text)
		}
	}
	f.want(f.audited(), "inference_request.viewed readonly inference_request "+settled.String()+" in-org 192.0.2.9", "audit")
	r, err = f.Request(t.Context(), client, f.readonly, open)
	f.wantErr(err, nil, "one without usage")
	if r.ChargeMicros != nil || r.InputTokens != nil || r.FXRate != nil || r.EstimationDetail != nil || r.Outcome != nil {
		t.Errorf("got %+v", r)
	}
	_, err = f.Request(t.Context(), client, f.readonly, ids.New())
	f.wantErr(err, problem.NotFound, "an unknown id")
	f.audited()

	later, unknown, other := time.Now().Add(time.Hour), ids.New(), ids.New()
	f.exec("INSERT INTO organizations (id, name, slug) VALUES ($1, 'other', 'other')", other)
	const viewed = "organization.viewed readonly organization org in-org 192.0.2.9 "
	for _, c := range []struct {
		what   string
		filter RequestFilter
		want   int
		audit  string
	}{
		{"all", RequestFilter{}, 2, "null"},
		{"status", RequestFilter{Status: "settled", Outcome: "success", ErrorCode: "odd"}, 1, "null"},
		{"model", RequestFilter{ModelID: &r.ModelID, ProviderModelID: &r.ProviderModelID}, 2, "null"},
		{"unknown model", RequestFilter{ModelID: &unknown}, 0, "null"},
		{"from", RequestFilter{From: &later}, 0, "null"},
		{"to", RequestFilter{To: &later}, 2, "null"},
		{"organization", RequestFilter{OrgID: &f.orgID}, 2, viewed + `{"filters": ["org_id"]}`},
		{"key", RequestFilter{APIKeyID: &f.keyID, Status: "in_flight"}, 1, viewed + `{"filters": ["api_key_id", "status"]}`},
		{"attempt", RequestFilter{AttemptID: &attempt}, 1, viewed + `{"filters": ["attempt_id"]}`},
		{"all three", RequestFilter{OrgID: &f.orgID, APIKeyID: &f.keyID, AttemptID: &attempt}, 1, viewed + `{"filters": ["api_key_id", "attempt_id", "org_id"]}`},
		{"unknown key", RequestFilter{APIKeyID: &unknown}, 0, "null"},
		{"unknown attempt", RequestFilter{AttemptID: &unknown}, 0, "null"},
	} {
		list, err := f.ListRequests(t.Context(), client, f.readonly, c.filter, all)
		f.wantErr(err, nil, c.what)
		f.want(len(list.Data), c.want, c.what)
		f.want(f.audited(), c.audit, c.what+": audit")
	}
	// The empty answer tells that the key is not of the other organization: both were looked at.
	_, err = f.ListRequests(t.Context(), client, f.readonly, RequestFilter{OrgID: &other, APIKeyID: &f.keyID}, all)
	f.wantErr(err, nil, "a key of another organization")
	f.want(strings.Count(f.audited(), "organization.viewed"), 2, "audit rows for two organizations")
}

// When the audit row cannot be written, nobody sees the data and nothing changes.
func TestWithoutItsAuditRowNothingIsShown(t *testing.T) {
	f := setup(t)
	f.exec("CREATE FUNCTION refuse_for_test() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'refused for a test'; END $$")
	f.exec("CREATE TRIGGER refuse_for_test BEFORE INSERT ON audit_logs FOR EACH ROW EXECUTE FUNCTION refuse_for_test()")
	detail, err := f.Organization(t.Context(), client, f.readonly, f.orgID)
	f.want(detail.ID, uuid.Nil, "organization")
	user, err2 := f.User(t.Context(), client, f.readonly, f.userID)
	f.want(user.Email, "", "user")
	users, err3 := f.ListUsers(t.Context(), client, f.readonly, "", "", all)
	f.want(len(users.Data), 0, "users")
	w, err4 := f.Wallet(t.Context(), client, f.readonly, f.wallet)
	f.want(w.BalanceMicros, int64(0), "wallet")
	wallets, err5 := f.ListWallets(t.Context(), client, f.readonly, WalletFilter{OrgID: &f.orgID}, all)
	f.want(len(wallets.Data), 0, "wallets")
	ledger, err6 := f.Ledger(t.Context(), client, f.readonly, f.wallet, LedgerFilter{}, all)
	f.want(len(ledger.Data), 0, "entries")
	orgs, err10 := f.ListOrganizations(t.Context(), client, f.readonly, "", "", all)
	f.want(len(orgs.Data), 0, "organizations")
	_, err11 := f.Limits(t.Context(), client, f.readonly, f.orgID)
	_, err7 := f.ListRequests(t.Context(), client, f.readonly, RequestFilter{OrgID: &f.orgID}, all)
	_, err8 := f.SetOrganizationStatus(t.Context(), client, f.support, f.orgID, StatusChange{Status: "suspended", Reason: "x"})
	_, err9 := f.SetUserStatus(t.Context(), client, f.support, f.userID, StatusChange{Status: "suspended", Reason: "x"})
	for i, err := range []error{err, err2, err3, err4, err5, err6, err7, err8, err9, err10, err11} {
		if err == nil || !strings.Contains(err.Error(), "refused for a test") {
			t.Errorf("%d: %v", i+1, err)
		}
	}
	f.want(f.one("SELECT concat((SELECT status FROM organizations), ' ', (SELECT status FROM users))"), "active active", "statuses")
}
