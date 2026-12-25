//go:build integration

package audit_test

import (
	"errors"
	"net/netip"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/rtlbd/bdrouter/apps/core/internal/audit"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/problem"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/webapi"
	"github.com/rtlbd/bdrouter/apps/core/migrations/migrationstest"
)

func TestWrite(t *testing.T) {
	roles := migrationstest.New(t)
	app, admin := migrationstest.Connect(t, roles.App), migrationstest.Connect(t, roles.Staff)
	user, staff, org := ids.New(), ids.New(), ids.New()
	client := webapi.Client{IP: netip.MustParseAddr("192.0.2.1"), UserAgent: "a browser"}
	write := func(e audit.Entry, end error) error {
		conn := admin
		if strings.HasPrefix(string(e.Action), "api_key.") {
			conn = app
		}
		return pgx.BeginFunc(t.Context(), conn, func(tx pgx.Tx) error {
			if err := audit.Write(t.Context(), tx, e); err != nil {
				return err
			}
			return end
		})
	}

	for _, e := range []audit.Entry{
		{Actor: audit.User(user), OrgID: &org, Action: audit.KeyUpdated, TargetType: "api_key", TargetID: ids.New().String(), Client: client,
			Before: map[string]any{"rpm_limit": nil}, After: map[string]any{"rpm_limit": 5, "key_prefix": "ABC", "totp_confirmed": true, "name": `the "token": of "password":`}},
		{Actor: audit.Staff(staff), Action: audit.UsersViewed, TargetType: "user"},
		{Actor: audit.System, Action: audit.ApprovalExpired, TargetType: "approval_request"},
	} {
		if err := write(e, nil); err != nil {
			t.Errorf("%s: %v", e.Action, err)
		}
	}
	rolledBack := errors.New("the change failed")
	if err := write(audit.Entry{Actor: audit.User(user), Action: audit.KeyCreated, TargetType: "api_key"}, rolledBack); !errors.Is(err, rolledBack) {
		t.Fatal(err)
	}

	rows, _ := admin.Query(t.Context(), `
		SELECT concat_ws(' ', seq, actor_type, actor_id, org_id, action, target_type, host(ip), user_agent, before, after)
		  FROM audit_logs ORDER BY seq`)
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	want := []string{
		"1 user " + user.String() + " " + org.String() + ` api_key.updated api_key 192.0.2.1 a browser {"rpm_limit": null} ` +
			`{"name": "the \"token\": of \"password\":", "rpm_limit": 5, "key_prefix": "ABC", "totp_confirmed": true}`,
		"2 staff " + staff.String() + " user.listed user",
		"3 system approval_request.expired approval_request",
	}
	if err != nil || strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("got\n%s\n%v, want\n%s", strings.Join(got, "\n"), err, strings.Join(want, "\n"))
	}

	// A row stays forever, so a field that sounds like a secret stops the change.
	for _, fields := range []map[string]any{
		{"password": "x"}, {"totp_secret": "x"}, {"token_hash": "x"}, {"nested": map[string]any{"recovery_code": "x"}},
		{"list": []any{map[string]any{"client_secret": "x"}}}, {"struct": struct {
			Name string `json:"tokenHash"`
		}{"x"}},
	} {
		err := write(audit.Entry{Actor: audit.System, Action: audit.KeyCreated, TargetType: "api_key", After: fields}, nil)
		if err == nil || !strings.Contains(err.Error(), "must not be stored") {
			t.Errorf("%v: %v", fields, err)
		}
	}
}

func TestAWriterDoesNotWaitForAStuckOneForever(t *testing.T) {
	roles := migrationstest.New(t)
	stuck, admin := migrationstest.Connect(t, roles.Staff), migrationstest.Connect(t, roles.Staff)
	entry := audit.Entry{Actor: audit.System, Action: audit.ApprovalExpired, TargetType: "approval_request"}
	tx, err := stuck.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := audit.Write(t.Context(), tx, entry); err != nil {
		t.Fatal(err)
	}
	write := func() error {
		return pgx.BeginFunc(t.Context(), admin, func(tx pgx.Tx) error { return audit.Write(t.Context(), tx, entry) })
	}
	if err := write(); !errors.Is(err, problem.Unavailable(0)) {
		t.Errorf("while the log is locked: %v", err)
	}
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := write(); err != nil {
		t.Errorf("after it: %v", err)
	}
}
