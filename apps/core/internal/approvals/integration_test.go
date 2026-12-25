//go:build integration

package approvals

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/crypto"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/database"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/problem"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/webapi"

	"github.com/rtlbd/bdrouter/apps/core/internal/idempotency"
	"github.com/rtlbd/bdrouter/apps/core/internal/staff"
	"github.com/rtlbd/bdrouter/apps/core/internal/staff/stafftest"
	"github.com/rtlbd/bdrouter/apps/core/migrations/migrationstest"
)

type fixture struct {
	*testing.T
	*Service
	owner   *pgx.Conn
	watcher *pgx.Conn // the pool may have no connection left
	worker  *pgxpool.Pool
	orgID   uuid.UUID
	refuse  error // what Check and Apply return
	alone   error // what Alone returns
	calls   []string
}

// setup offers org_limit_change, and manual_topup as the kind with an amount. Both only count.
func setup(t *testing.T) *fixture {
	t.Helper()
	roles := migrationstest.New(t)
	pool, err := database.OpenPool(t.Context(), roles.Staff)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	worker, err := database.OpenPool(t.Context(), roles.Worker)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(worker.Close)
	f := &fixture{T: t, worker: worker, owner: migrationstest.Connect(t, roles.Owner), watcher: migrationstest.Connect(t, roles.Owner), orgID: ids.New()}
	f.exec("INSERT INTO organizations (id, name, slug) VALUES ($1, 'o', 'o')", f.orgID)
	kind := Kind{
		Request: staff.RequestOrgLimits, Approve: staff.ApproveOrgLimits,
		Check: func(context.Context, pgx.Tx, Approval) error { return f.refuse },
		Apply: func(ctx context.Context, tx pgx.Tx, a Approval) (map[string]any, map[string]any, error) {
			if a.Status != "approved" || a.DecidedBy == nil {
				t.Errorf("Apply got %+v", a)
			}
			if _, err := tx.Exec(ctx, "INSERT INTO org_limits AS l (org_id, rpm_limit) VALUES ($1, 1) ON CONFLICT (org_id) DO UPDATE SET rpm_limit = l.rpm_limit + 1", f.orgID); err != nil {
				return nil, nil, err
			}
			return map[string]any{"rpm_limit": nil}, map[string]any{"rpm_limit": 7}, f.refuse
		},
	}
	more := kind
	more.Alone = func(_ context.Context, _ pgx.Tx, a Approval) error {
		f.calls = append(f.calls, "alone "+a.Status)
		return f.alone
	}
	more.Review = func(ctx context.Context, tx pgx.Tx, a Approval) (any, error) {
		f.calls = append(f.calls, "review "+a.Status)
		var mode string
		if err := tx.QueryRow(ctx, "SHOW transaction_read_only").Scan(&mode); err != nil || mode != "on" {
			t.Errorf("read only is %s, %v", mode, err)
		}
		return map[string]int{"margin": 3}, f.refuse
	}
	more.Applied = func(a Approval, after map[string]any) {
		f.calls = append(f.calls, fmt.Sprint("applied ", a.Status, " ", after["rpm_limit"], " ",
			value[string](f, "SELECT status FROM approval_requests WHERE id = $1", a.ID))) // through another connection: committed
	}
	f.Service = New(pool, map[string]Kind{OrgLimitChange: kind, "manual_topup": kind, SettingChange: more})
	return f
}

func value[T any](f *fixture, sql string, args ...any) (v T) {
	f.Helper()
	if err := f.owner.QueryRow(f.Context(), sql, args...).Scan(&v); err != nil {
		f.Fatal(err)
	}
	return v
}

func (f *fixture) exec(sql string, args ...any) {
	f.Helper()
	if _, err := f.owner.Exec(f.Context(), sql, args...); err != nil {
		f.Fatal(err)
	}
}

// rewrite changes the history, which the database allows nobody.
func (f *fixture) rewrite(sql string, args ...any) {
	f.Helper()
	f.exec("ALTER TABLE approval_requests DISABLE TRIGGER USER")
	f.exec(sql, args...)
	f.exec("ALTER TABLE approval_requests ENABLE TRIGGER USER")
}

func (f *fixture) want(want, what, sql string, args ...any) {
	f.Helper()
	var got string
	if err := f.owner.QueryRow(f.Context(), "SELECT coalesce(("+sql+")::text, 'null')", args...).Scan(&got); err != nil {
		f.Fatal(err)
	}
	if got != want {
		f.Errorf("%s: got %s, want %s", what, got, want)
	}
}

func (f *fixture) wantErr(err, want error, what string) {
	f.Helper()
	if !errors.Is(err, want) || want == nil && err != nil {
		f.Errorf("%s: got %v, want %v", what, err, want)
	}
}

func (f *fixture) staff(role staff.Role) staff.Session {
	f.Helper()
	return stafftest.New(f.T, f.owner, role)
}

func (f *fixture) request(by staff.Session) Approval { f.Helper(); return f.requestAmount(by, 0) }

func (f *fixture) requestAmount(by staff.Session, amount int64) Approval {
	f.Helper()
	p := Proposal{Kind: OrgLimitChange, SubjectType: "organization", SubjectID: &f.orgID, OrgID: &f.orgID, Payload: map[string]any{"rpm_limit": 7}, Reason: " why "}
	if amount != 0 {
		currency := "BDT"
		p.Kind, p.AmountMicros, p.Currency = "manual_topup", &amount, &currency
	}
	a, err := f.Request(f.Context(), webapi.Client{}, by, nil, p)
	if err != nil {
		f.Fatal(err)
	}
	return a
}

func (f *fixture) approve(by staff.Session, a Approval) (Approval, error) {
	return f.Approve(f.Context(), webapi.Client{}, by, a.ID, "")
}

func (f *fixture) wantStatus(a Approval, want string) {
	f.Helper()
	f.want(want, "status", "SELECT status FROM approval_requests WHERE id = $1", a.ID)
}

func (f *fixture) wantApplied(times int) {
	f.Helper()
	f.want(strconv.Itoa(times), "changes", "SELECT coalesce((SELECT rpm_limit FROM org_limits), 0)")
}

func TestARequestWaitsForASecondPerson(t *testing.T) {
	f := setup(t)
	maker, checker := f.staff(staff.Support), f.staff(staff.Owner)
	a := f.request(maker)
	if a.Status != "pending" || a.Reason != "why" || a.RequestedBy != maker.User.ID || string(a.Payload) != `{"rpm_limit": 7}` || a.DecidedAt != nil {
		t.Errorf("got %+v", a)
	}
	f.wantApplied(0)

	decided, err := f.Approve(t.Context(), webapi.Client{}, checker, a.ID, " fine ")
	f.wantErr(err, nil, "approve")
	if decided.Status != "approved" || decided.SingleOperator || decided.DecidedBy == nil || *decided.DecidedBy != checker.User.ID || decided.DecidedAt == nil {
		t.Errorf("got %+v", decided)
	}
	f.wantApplied(1)
	_, err = f.approve(checker, a)
	f.wantErr(err, problem.ApprovalNotPending, "a second approval")
	_, err = f.Reject(t.Context(), webapi.Client{}, checker, a.ID, "late")
	f.wantErr(err, problem.ApprovalNotPending, "a rejection after the approval")
	_, err = f.Cancel(t.Context(), webapi.Client{}, maker, a.ID)
	f.wantErr(err, problem.ApprovalNotPending, "a cancellation after the approval")
	f.wantApplied(1)

	f.want("approval_request.created approval_request.approved", "audit", "SELECT string_agg(action, ' ' ORDER BY seq) FROM audit_logs WHERE target_id = $1 AND org_id = $2", a.ID.String(), f.orgID)
	f.want(`{"rpm_limit": null} {"kind": "org_limit_change", "note": "fine", "rpm_limit": 7, "subject_id": "`+f.orgID.String()+`", "subject_type": "organization", "single_operator": false}`,
		"audited change", "SELECT concat(before, ' ', after) FROM audit_logs WHERE action = 'approval_request.approved'")
}

func TestRequestIsRefused(t *testing.T) {
	f := setup(t)
	support := f.staff(staff.Support)
	request := func(by staff.Session, kind, reason string) error {
		_, err := f.Request(t.Context(), webapi.Client{}, by, nil, Proposal{Kind: kind, SubjectType: "organization", SubjectID: &f.orgID, OrgID: &f.orgID, Payload: 1, Reason: reason})
		return err
	}
	f.wantErr(request(f.staff(staff.Finance), OrgLimitChange, "x"), problem.Forbidden, "a role without the permission")
	f.wantErr(request(f.staff(staff.Owner), "price_change", "x"), problem.Forbidden, "a kind that is not offered")
	f.wantErr(request(support, OrgLimitChange, "  "), problem.Invalid("", ""), "an empty reason")
	f.wantErr(request(support, OrgLimitChange, strings.Repeat("x", 1001)), problem.Invalid("", ""), "a long reason")
	f.refuse = problem.Conflict
	f.wantErr(request(support, OrgLimitChange, "x"), problem.Conflict, "a refusal by Check")
	f.refuse = nil
	f.exec("UPDATE staff_sessions SET revoked_at = now()")
	f.wantErr(request(support, OrgLimitChange, "x"), problem.Unauthenticated, "a session that has ended")
	f.want("0 0", "rows", "SELECT concat((SELECT count(*) FROM approval_requests), ' ', (SELECT count(*) FROM audit_logs))")
}

func TestARepeatedRequestIsStoredOnce(t *testing.T) {
	f := setup(t)
	by := f.staff(staff.Support)
	store := idempotency.New(f.pool, crypto.NewHasher(config.NewSecret("dev-only-idempotency-key"), crypto.ForIdempotency))
	scope := idempotency.Scope{Principal: "staff:" + by.User.ID.String(), OrgID: f.orgID, Operation: "PUT /x"}
	claim, _, err := store.Begin(t.Context(), scope, "k", []byte("{}"))
	f.wantErr(err, nil, "claim")
	a, err := f.Request(t.Context(), webapi.Client{}, by, claim, Proposal{Kind: OrgLimitChange, SubjectType: "organization", SubjectID: &f.orgID, Payload: 1, Reason: "x"})
	f.wantErr(err, nil, "request")
	_, replayed, err := store.Begin(t.Context(), scope, "k", []byte("{}"))
	f.wantErr(err, nil, "repetition")
	var again Approval
	if replayed == nil || replayed.Status != 202 || json.Unmarshal(replayed.Body, &again) != nil || again.ID != a.ID {
		t.Errorf("got %+v, want %s", replayed, a.ID)
	}
}

func TestWhoMayDecide(t *testing.T) {
	f := setup(t)
	maker, other := f.staff(staff.Support), f.staff(staff.Support)
	a := f.request(maker)
	topup := f.requestAmount(maker, 5)
	decisions := map[string]func(staff.Session, uuid.UUID) error{
		"approve": func(s staff.Session, id uuid.UUID) error {
			_, err := f.Approve(t.Context(), webapi.Client{}, s, id, "")
			return err
		},
		"reject": func(s staff.Session, id uuid.UUID) error {
			_, err := f.Reject(t.Context(), webapi.Client{}, s, id, "no")
			return err
		},
		"cancel": func(s staff.Session, id uuid.UUID) error {
			_, err := f.Cancel(t.Context(), webapi.Client{}, s, id)
			return err
		},
	}
	price := ids.New()
	f.exec(`INSERT INTO approval_requests (id, kind, subject_type, payload, reason, requested_by) VALUES ($1, 'price_change', 'model', '{}', 'x', $2)`, price, maker.User.ID)
	ended := f.staff(staff.Owner)
	f.exec("UPDATE staff_sessions SET revoked_at = now() WHERE id = $1", ended.ID)
	demoted := f.staff(staff.Owner)
	f.exec("UPDATE staff_users SET role = 'readonly' WHERE id = $1", demoted.User.ID)
	for name, decide := range decisions {
		f.wantErr(decide(f.staff(staff.Finance), a.ID), problem.Forbidden, name+" without the permission")
		f.wantErr(decide(f.staff(staff.Catalog), topup.ID), problem.NotFound, name+" of a kind that the role does not see")
		f.wantErr(decide(other, ids.New()), problem.NotFound, name+" of nothing")
		f.wantErr(decide(other, price), problem.Forbidden, name+" of a kind that is not offered")
		f.wantErr(decide(ended, a.ID), problem.Unauthenticated, name+" after the logout")
		f.wantErr(decide(demoted, a.ID), problem.Unauthenticated, name+" after the loss of the role")
	}
	f.wantErr(decisions["approve"](maker, a.ID), problem.SelfApproval, "the requester approves")
	f.wantErr(decisions["reject"](maker, a.ID), problem.SelfApproval, "the requester rejects")
	f.wantErr(decisions["cancel"](other, a.ID), problem.Forbidden, "somebody else cancels")
	f.wantStatus(a, "pending")
	f.wantApplied(0)
	f.want("2", "audit rows", "SELECT count(*) FROM audit_logs") // the requests

	f.wantErr(decisions["reject"](other, a.ID), nil, "somebody else rejects")
	f.wantErr(decisions["cancel"](maker, topup.ID), nil, "the requester cancels")
	f.wantStatus(a, "rejected")
	f.wantStatus(topup, "cancelled")
	f.wantApplied(0)
	f.want(`approval_request.rejected {"kind": "org_limit_change", "reason": "no"} approval_request.cancelled {"kind": "manual_topup"}`, "audit",
		"SELECT string_agg(action || ' ' || after::text, ' ' ORDER BY seq) FROM audit_logs WHERE action <> 'approval_request.created'")
	f.want("2", "decisions", "SELECT count(*) FROM approval_requests WHERE decided_at IS NOT NULL")
}

func TestListShowsWhatTheRoleMaySee(t *testing.T) {
	f := setup(t)
	maker := f.staff(staff.Support)
	limits, topup := f.request(maker), f.requestAmount(maker, 5)
	yes := true
	for _, c := range []struct {
		role   staff.Role
		filter Filter
		want   []uuid.UUID
	}{
		{staff.Finance, Filter{}, []uuid.UUID{topup.ID, limits.ID}},
		{staff.Readonly, Filter{}, []uuid.UUID{limits.ID}},
		{staff.Catalog, Filter{Kind: "manual_topup"}, nil},
		{staff.Owner, Filter{Kind: "manual_topup", Status: "pending", RequestedBy: &maker.User.ID}, []uuid.UUID{topup.ID}},
		{staff.Owner, Filter{Status: "approved"}, nil},
		{staff.Owner, Filter{SingleOperator: &yes}, nil},
	} {
		session := f.staff(c.role)
		list, err := f.List(t.Context(), session, c.filter, webapi.Page{Limit: 10, Before: uuid.Max})
		f.wantErr(err, nil, "list")
		got := []uuid.UUID{}
		for _, a := range list.Data {
			got = append(got, a.ID)
		}
		if len(got) != len(c.want) {
			t.Fatalf("%s %+v: %v, want %v", c.role, c.filter, got, c.want)
		}
		for i := range got {
			if got[i] != c.want[i] {
				t.Errorf("%s %+v: %v, want %v", c.role, c.filter, got, c.want)
			}
		}
	}
	_, err := f.Get(t.Context(), f.staff(staff.Readonly), topup.ID)
	f.wantErr(err, problem.NotFound, "a kind that the role does not see")
	_, err = f.Get(t.Context(), f.staff(staff.Readonly), limits.ID)
	f.wantErr(err, nil, "a kind that the role sees")
}

// Whoever makes, enables or gives a role to an account can use it. It is no second person for a week.
func TestANewAccountIsNoSecondPerson(t *testing.T) {
	f := setup(t)
	maker, checker, third := f.staff(staff.Owner), f.staff(staff.Owner), f.staff(staff.Owner)
	changed := func(whom, by staff.Session, ago string) {
		f.exec("UPDATE staff_users SET access_changed_by = NULL, access_changed_at = NULL")
		f.exec("UPDATE staff_users SET access_changed_by = $2, access_changed_at = now() - $3::text::interval WHERE id = $1", whom.User.ID, by.User.ID, ago)
	}
	for _, c := range []struct {
		what     string
		whom, by staff.Session
		ago      string
		want     error
	}{
		{"the approver, by the requester", checker, maker, "0", problem.SelfApproval},
		{"the approver, through a third account", checker, third, "1 day", problem.SelfApproval},
		{"the requester, by the approver", maker, checker, "1 day", problem.SelfApproval},
		{"the requester, through a third account", maker, third, "6 days 23 hours 59 minutes", problem.SelfApproval},
		{"the approver, a week ago", checker, maker, "7 days", nil},
		{"the requester, a week ago", maker, checker, "7 days", nil},
		{"somebody else", third, maker, "0", nil},
	} {
		a := f.request(maker)
		changed(c.whom, c.by, c.ago)
		_, err := f.approve(checker, a)
		f.wantErr(err, c.want, c.what)
		if c.want != nil {
			f.wantStatus(a, "pending")
		}
	}
	f.wantApplied(3)
	// Nothing changes by a rejection.
	a := f.request(maker)
	changed(checker, maker, "0")
	_, err := f.Reject(t.Context(), webapi.Client{}, checker, a.ID, "no")
	f.wantErr(err, nil, "a rejection by a new account")
}

func TestASingleOperator(t *testing.T) {
	f := setup(t)
	alone, second := f.staff(staff.Owner), f.staff(staff.Readonly)
	a := f.request(alone)
	_, err := f.approve(alone, a)
	f.wantErr(err, problem.SelfApproval, "while a second staff user is active")
	f.exec("UPDATE staff_users SET status = 'disabled' WHERE id = $1", second.User.ID)
	decided, err := f.approve(alone, a)
	f.wantErr(err, nil, "as the only one")
	if !decided.SingleOperator {
		t.Error("not marked as the decision of a single operator")
	}
	f.want("true", "audit", "SELECT after->>'single_operator' FROM audit_logs WHERE action = 'approval_request.approved'")

	// The only active staff user may have a new account when somebody else made the request.
	b := f.request(alone)
	f.rewrite("UPDATE approval_requests SET requested_by = $2 WHERE id = $1", b.ID, second.User.ID)
	f.exec("UPDATE staff_users SET access_changed_by = id, access_changed_at = now() WHERE id = $1", second.User.ID)
	_, err = f.approve(alone, b)
	f.wantErr(err, problem.SelfApproval, "the request of a new account that is disabled")
}

func TestTheCapOfASingleOperator(t *testing.T) {
	f := setup(t)
	alone := f.staff(staff.Owner)
	approve := func(amount int64) error {
		_, err := f.approve(alone, f.requestAmount(alone, amount))
		return err
	}
	f.wantErr(approve(1), problem.SingleOperatorCap, "the seeded cap is zero")
	f.exec("UPDATE system_settings SET value = '100' WHERE key = 'single_operator_daily_cap_micros'")
	f.wantErr(approve(60), nil, "60 of 100")
	f.wantErr(approve(41), problem.SingleOperatorCap, "101 of 100")
	f.wantErr(approve(-41), problem.SingleOperatorCap, "a correction downwards counts as well")
	f.wantErr(approve(-40), nil, "100 of 100")
	f.wantErr(approve(1), problem.SingleOperatorCap, "101 of 100 after a correction")
	_, err := f.approve(alone, f.request(alone))
	f.wantErr(err, nil, "a request without an amount")
	f.wantErr(approve(-9223372036854775808), problem.SingleOperatorCap, "the smallest number")

	f.rewrite("UPDATE approval_requests SET currency = 'USD' WHERE amount_micros = 60")
	f.wantErr(approve(60), nil, "another currency counts by itself")
	f.rewrite("UPDATE approval_requests SET decided_at = date_trunc('day', now(), 'UTC') - interval '1 second' WHERE amount_micros IS NOT NULL AND status = 'approved'")
	f.wantErr(approve(100), nil, "another day")

	f.rewrite("UPDATE approval_requests SET single_operator = false, decided_by = NULL, status = 'cancelled'")
	f.wantErr(approve(100), nil, "only approvals of a single operator count")
}

// Many approvals at the same time: each is below the cap, all of them together are not.
func TestTheCapHoldsForDecisionsAtTheSameTime(t *testing.T) {
	f := setup(t)
	alone := f.staff(staff.Owner)
	f.exec("UPDATE system_settings SET value = '100' WHERE key = 'single_operator_daily_cap_micros'")
	var requests []Approval
	for range 6 {
		requests = append(requests, f.requestAmount(alone, 40))
	}
	results := f.together(alone, func() []func() error {
		var all []func() error
		for _, a := range requests {
			all = append(all, func() error { _, err := f.approve(alone, a); return err })
		}
		return all
	}())
	approved := 0
	for _, err := range results {
		if err == nil {
			approved++
		} else {
			f.wantErr(err, problem.SingleOperatorCap, "over the cap")
		}
	}
	if approved != 2 {
		t.Errorf("%d approvals of 40 below a cap of 100", approved)
	}
	f.wantApplied(2)
}

func TestOneOfManyDecisionsCounts(t *testing.T) {
	f := setup(t)
	maker, one, two := f.staff(staff.Support), f.staff(staff.Owner), f.staff(staff.Owner)
	a := f.request(maker)
	results := f.together(one, []func() error{
		func() error { _, err := f.approve(one, a); return err },
		func() error { _, err := f.approve(two, a); return err },
		func() error { _, err := f.Reject(t.Context(), webapi.Client{}, two, a.ID, "no"); return err },
		func() error { _, err := f.Cancel(t.Context(), webapi.Client{}, maker, a.ID); return err },
	})
	decided := 0
	for _, err := range results {
		if err == nil {
			decided++
		} else {
			f.wantErr(err, problem.ApprovalNotPending, "the others")
		}
	}
	if decided != 1 {
		t.Errorf("%d decisions", decided)
	}
	f.want("2", "audit rows", "SELECT count(*) FROM audit_logs")
	f.want("true", "applied only if approved", "SELECT (SELECT coalesce(sum(rpm_limit), 0) = 1 FROM org_limits) = (SELECT status = 'approved' FROM approval_requests)")
}

// A second person is enabled while the single operator decides: the decision sees the account.
func TestASecondPersonAppearsDuringTheDecision(t *testing.T) {
	f := setup(t)
	alone, second := f.staff(staff.Owner), f.staff(staff.Readonly)
	f.exec("UPDATE staff_users SET status = 'disabled' WHERE id = $1", second.User.ID)
	a := f.request(alone)
	err := f.whileLocked(alone, func() error { _, err := f.approve(alone, a); return err },
		"UPDATE staff_users SET status = 'active' WHERE id = $1", second.User.ID)
	f.wantErr(err, problem.SelfApproval, "an approval by one of two")
	f.wantStatus(a, "pending")
	f.wantApplied(0)
}

// The requester gets a role while somebody else approves: the decision waits for it and sees it.
func TestTheRequesterChangesDuringTheDecision(t *testing.T) {
	f := setup(t)
	maker, checker := f.staff(staff.Support), f.staff(staff.Owner)
	a := f.request(maker)
	err := f.whileLocked(maker, func() error { _, err := f.approve(checker, a); return err },
		"UPDATE staff_users SET access_changed_by = $2, access_changed_at = now() WHERE id = $1", maker.User.ID, checker.User.ID)
	f.wantErr(err, problem.SelfApproval, "an approval for an account that is new by now")
	f.wantStatus(a, "pending")
}

// whileLocked holds the row of a staff user, starts run, waits until it waits for the row, makes
// the change, commits, and returns the result of run.
func (f *fixture) whileLocked(s staff.Session, run func() error, change string, args ...any) error {
	f.Helper()
	tx, err := f.owner.Begin(f.Context())
	if err != nil {
		f.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(f.Context())) }()
	if _, err := tx.Exec(f.Context(), "SELECT FROM staff_users WHERE id = $1 FOR UPDATE", s.User.ID); err != nil {
		f.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- run() }()
	f.waitForLocks(1)
	if _, err := tx.Exec(f.Context(), change, args...); err != nil {
		f.Fatal(err)
	}
	if err := tx.Commit(f.Context()); err != nil {
		f.Fatal(err)
	}
	return <-done
}

// together starts all of them behind the lock of a staff user, and releases them at once.
func (f *fixture) together(s staff.Session, runs []func() error) []error {
	f.Helper()
	tx, err := f.owner.Begin(f.Context())
	if err != nil {
		f.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(f.Context())) }()
	if _, err := tx.Exec(f.Context(), "SELECT FROM staff_users WHERE id = $1 FOR UPDATE", s.User.ID); err != nil {
		f.Fatal(err)
	}
	done := make(chan error, len(runs))
	for _, run := range runs {
		go func() { done <- run() }()
	}
	f.waitForLocks(min(len(runs), int(f.pool.Config().MaxConns)))
	if err := tx.Commit(f.Context()); err != nil {
		f.Fatal(err)
	}
	var results []error
	for range runs {
		results = append(results, <-done)
	}
	return results
}

func (f *fixture) waitForLocks(n int) {
	f.Helper()
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		var waiting int
		if err := f.watcher.QueryRow(f.Context(), `
			SELECT count(DISTINCT l.pid) FROM pg_locks l JOIN pg_stat_activity a USING (pid) WHERE a.datname = current_database() AND NOT l.granted`).Scan(&waiting); err != nil {
			f.Fatal(err)
		}
		if waiting >= n {
			return
		}
		if time.Now().After(deadline) {
			f.Fatalf("%d statements wait for a lock, want %d", waiting, n)
		}
	}
}

func TestAChangeThatCannotBeAppliedStaysPending(t *testing.T) {
	f := setup(t)
	maker, checker := f.staff(staff.Support), f.staff(staff.Owner)
	a := f.request(maker)
	f.refuse = problem.ApprovalNotApplied
	_, err := f.approve(checker, a)
	f.wantErr(err, problem.ApprovalNotApplied, "approve")
	f.wantStatus(a, "pending")
	f.wantApplied(0)
	f.want("1", "audit rows", "SELECT count(*) FROM audit_logs")
	f.refuse = nil
	_, err = f.approve(checker, a)
	f.wantErr(err, nil, "approve later")
}

func TestAnOldRequestIsOver(t *testing.T) {
	f := setup(t)
	maker, checker := f.staff(staff.Support), f.staff(staff.Owner)
	due, fresh, approved := f.request(maker), f.request(maker), f.request(maker)
	_, err := f.approve(checker, approved)
	f.wantErr(err, nil, "approve")
	f.rewrite("UPDATE approval_requests SET created_at = now() - interval '168 hours' WHERE id = ANY($1)", []uuid.UUID{due.ID, approved.ID})
	f.rewrite("UPDATE approval_requests SET created_at = now() - interval '167 hours' WHERE id = $1", fresh.ID)

	// Before the job runs.
	_, err = f.approve(checker, due)
	f.wantErr(err, problem.ApprovalNotPending, "approve")
	_, err = f.Reject(t.Context(), webapi.Client{}, checker, due.ID, "no")
	f.wantErr(err, problem.ApprovalNotPending, "reject")
	_, err = f.Cancel(t.Context(), webapi.Client{}, maker, due.ID)
	f.wantErr(err, problem.ApprovalNotPending, "cancel")

	for _, want := range []int64{1, 0} {
		n, err := ExpireDue(t.Context(), f.worker, 1)
		f.wantErr(err, nil, "expire")
		if n != want {
			t.Errorf("%d expired, want %d", n, want)
		}
	}
	f.wantStatus(due, "expired")
	f.wantStatus(fresh, "pending")
	f.wantStatus(approved, "approved")
	f.want(`system approval_request.expired {"kind": "org_limit_change"}`, "audit",
		"SELECT concat_ws(' ', actor_type, action, after) FROM audit_logs WHERE target_id = $1 AND org_id = $2 ORDER BY seq DESC LIMIT 1", due.ID.String(), f.orgID)

	f.exec("UPDATE system_settings SET value = '1' WHERE key = 'approval_lifetime_hours'")
	n, err := ExpireDue(t.Context(), f.worker, 1)
	f.wantErr(err, nil, "expire")
	if n != 1 {
		t.Errorf("%d expired with a shorter lifetime, want 1", n)
	}
}

// What a kind may add: a rule for one person, a review for the approver, and a word after the commit.
func TestWhatAKindAdds(t *testing.T) {
	f := setup(t)
	maker := f.staff(staff.Owner)
	request := func() Approval {
		t.Helper()
		a, err := f.Request(t.Context(), webapi.Client{}, maker, nil, Proposal{Kind: SettingChange, SubjectType: "system_setting", Payload: map[string]any{"rpm_limit": 7}, Reason: "x"})
		f.wantErr(err, nil, "request")
		if a.SubjectID != nil {
			t.Errorf("subject %v", a.SubjectID)
		}
		return a
	}
	expect := func(what string, calls ...string) {
		t.Helper()
		if !slices.Equal(f.calls, calls) {
			t.Errorf("%s: got %q, want %q", what, f.calls, calls)
		}
		f.calls = nil
	}
	a := request()
	expect("a request")

	got, err := f.Get(t.Context(), maker, a.ID)
	f.wantErr(err, nil, "get")
	if data, err := json.Marshal(got); err != nil || !strings.Contains(string(data), `"review":{"margin":3}`) {
		t.Errorf("got %s, %v", data, err)
	}
	expect("get", "review pending")
	f.refuse = problem.ApprovalNotApplied
	if got, err := f.Get(t.Context(), maker, a.ID); err == nil {
		t.Errorf("a review that failed: %+v", got)
	}
	f.refuse, f.calls = nil, nil

	// Alone is asked last of the rules, and stops everything.
	f.alone = problem.GuardRail
	other := f.staff(staff.Owner)
	_, err = f.approve(maker, a)
	f.wantErr(err, problem.SelfApproval, "while a second person is active")
	expect("another rule comes first")
	f.exec("UPDATE staff_users SET status = 'disabled' WHERE id = $1", other.User.ID)
	_, err = f.approve(maker, a)
	f.wantErr(err, problem.GuardRail, "alone")
	expect("alone", "alone pending")
	f.wantStatus(a, "pending")
	f.wantApplied(0)

	// Nothing is told when the change was not made.
	f.alone, f.refuse = nil, problem.ApprovalNotApplied
	_, err = f.approve(maker, a)
	f.wantErr(err, problem.ApprovalNotApplied, "not applied")
	expect("not applied", "alone pending")
	f.refuse = nil
	approved, err := f.approve(maker, a)
	f.wantErr(err, nil, "alone within the rule")
	if !approved.SingleOperator {
		t.Error("not marked as the decision of a single operator")
	}
	expect("alone within the rule", "alone pending", "applied approved 7 approved")
	f.wantApplied(1)

	// Two people: Alone is not asked. A decided request has no review.
	f.alone = problem.GuardRail
	b := request()
	f.exec("UPDATE staff_users SET status = 'active' WHERE id = $1", other.User.ID)
	_, err = f.approve(other, b)
	f.wantErr(err, nil, "two people")
	expect("two people", "applied approved 7 approved")
	got, err = f.Get(t.Context(), maker, b.ID)
	f.wantErr(err, nil, "get a decided one")
	if data, err := json.Marshal(got); err != nil || strings.Contains(string(data), "review") {
		t.Errorf("got %s, %v", data, err)
	}
	expect("get a decided one")
}
