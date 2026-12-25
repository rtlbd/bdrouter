//go:build integration

package control

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/rtlbd/bdrouter/apps/core/internal/approvals"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/problem"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/webapi"
	"github.com/rtlbd/bdrouter/apps/core/internal/staff"
)

func (f *fixture) put(session staff.Session, key, value string) (Setting, *approvals.Approval, error) {
	return f.Update(f.Context(), webapi.Client{}, session, nil, key, Change{Value: json.RawMessage(value), Reason: "test"})
}

func (f *fixture) stored(key string) string {
	f.Helper()
	return f.one("SELECT concat_ws(' ', value, coalesce(updated_by::text, 'nobody')) FROM system_settings WHERE key = $1", key)
}

func (f *fixture) audits() string {
	f.Helper()
	return f.one("SELECT count(*) FROM audit_logs WHERE actor_type = 'staff'")
}

// Core and the table know the same settings. Core accepts a border, the table stores it,
// and one step further both refuse.
func TestTheRangesAreThoseOfTheTable(t *testing.T) {
	f := setUp(t)
	list, err := f.List(t.Context())
	if err != nil || list.NextCursor != nil || len(list.Data) != len(known) {
		t.Fatalf("%d settings, %v", len(list.Data), err)
	}
	if !slices.IsSortedFunc(list.Data, func(a, b Setting) int { return strings.Compare(a.Key, b.Key) }) {
		t.Error("not in the order of the keys")
	}
	f.exec("UPDATE staff_users SET status = 'disabled' WHERE id = $1", f.book.User.ID)
	tables := func(key, value string) bool { // whether the table takes it
		tx, err := f.owner.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(t.Context()) }()
		_, err = tx.Exec(t.Context(), "UPDATE system_settings SET value = $2::text::jsonb WHERE key = $1", key, value)
		return err == nil
	}
	refusal := func(key, value string) {
		t.Helper()
		_, _, err := f.put(f.editor, key, value)
		var refused *problem.Error
		if !errors.As(err, &refused) || refused.Status != 422 || refused.Details.Errors[0].Field != "value" {
			t.Errorf("%s = %s: %v", key, value, err)
		}
	}
	for _, s := range list.Data {
		rule, found := known[s.Key]
		if !found {
			t.Errorf("Core does not know %s", s.Key)
			continue
		}
		before := f.stored(s.Key)
		for _, value := range []string{"", "null", `"1"`, `"true"`, "1.5", "1e3", "1.0", "{}", "[]", "99999999999999999999"} {
			refusal(s.Key, value)
		}
		if rule.boolean() {
			refusal(s.Key, "1")
			refusal(s.Key, "0")
			for _, value := range []string{"true", "false"} {
				if got, asked, err := f.put(f.editor, s.Key, value); err != nil || asked != nil || string(got.Value) != value {
					t.Errorf("%s = %s: %+v, %v", s.Key, value, got, err)
				}
			}
			continue
		}
		refusal(s.Key, "true")
		smallest, largest := strconv.FormatInt(rule.smallest, 10), strconv.FormatInt(rule.largest, 10)
		below, above := strconv.FormatInt(rule.smallest-1, 10), strconv.FormatInt(rule.largest+1, 10)
		refusal(s.Key, below)
		refusal(s.Key, above)
		if got := f.stored(s.Key); got != before {
			t.Errorf("%s: %s after the refusals, before %s", s.Key, got, before)
		}
		// The table does not know that the gateway needs 270 seconds.
		if tables(s.Key, below) != (s.Key == "max_request_duration") || tables(s.Key, above) {
			t.Errorf("%s: the table has another range", s.Key)
		}
		for _, value := range []string{largest, smallest} {
			_, asked, err := f.put(f.editor, s.Key, value)
			if err != nil {
				t.Errorf("%s = %s: %v", s.Key, value, err)
			}
			if raise := slices.Contains(raisedByTwo, s.Key) && value == largest; (asked != nil) != raise || s.RaiseNeedsApproval != slices.Contains(raisedByTwo, s.Key) {
				t.Errorf("%s = %s: approval %+v", s.Key, value, asked)
			} else if raise {
				if _, err := f.requests.Approve(t.Context(), webapi.Client{}, f.second, asked.ID, ""); err != nil {
					t.Errorf("%s = %s: %v", s.Key, value, err)
				}
			}
			if got, err := f.Get(t.Context(), s.Key); err != nil || string(got.Value) != value {
				t.Errorf("%s = %s: stored %+v, %v", s.Key, value, got, err)
			}
		}
	}
	for _, key := range []string{"", "none", "Fx_max_age"} {
		if _, err := f.Get(t.Context(), key); !errors.Is(err, problem.NotFound) {
			t.Errorf("%q: %v", key, err)
		}
		if _, _, err := f.put(f.editor, key, "1"); !errors.Is(err, problem.NotFound) {
			t.Errorf("%q: %v", key, err)
		}
	}
}

// A direct change is in force at once, with one audit row and the alert that belongs to it.
func TestADirectChange(t *testing.T) {
	f := setUp(t)
	f.exec("UPDATE system_settings SET value = '7' WHERE key = 'single_operator_daily_cap_micros'")
	for _, test := range []struct{ key, value, alert string }{
		{"fx_max_age", "24", "money_guard_changed"},
		{"fx_max_age", "720", "money_guard_changed"}, // a raise of this one needs one person
		{"provider_spend_alarm_usd_micros", "1", "money_guard_changed"},
		{"price_guard_rail_bps", "100", "money_guard_changed"},
		{"single_operator_daily_cap_micros", "0", "money_guard_changed"},
		{"inference_drain", "true", "drain_on"},
		{"inference_drain", "false", "drain_off"},
		{"platform_output_cap", "17", ""},
	} {
		before, rows := f.one("SELECT value FROM system_settings WHERE key = $1", test.key), f.audits()
		got, asked, err := f.put(f.editor, test.key, " "+test.value+" ")
		if err != nil || asked != nil || string(got.Value) != test.value || got.UpdatedBy == nil || *got.UpdatedBy != f.editor.User.ID {
			t.Errorf("%s: %+v, %+v, %v", test.key, got, asked, err)
		}
		if alert := f.alerted(); alert != test.alert {
			t.Errorf("%s: alerts %q, want %q", test.key, alert, test.alert)
		}
		want := fmt.Sprintf(`%s 1 {"value": %s} {"value": %s, "reason": "test"} system_setting.updated system_setting %s`, f.editor.User.ID, before, test.value, test.key)
		if row := f.one(`SELECT concat_ws(' ', actor_id, count(*) OVER () - $1::text::int, before, after, action, target_type, target_id)
			FROM audit_logs WHERE actor_type = 'staff' ORDER BY seq DESC LIMIT 1`, rows); row != want {
			t.Errorf("audit: %s\nwant   %s", row, want)
		}

		// The same again changes nothing, not even who and when.
		rows = f.audits()
		same, _, err := f.put(f.second, test.key, test.value)
		if err != nil || !same.UpdatedAt.Equal(got.UpdatedAt) || *same.UpdatedBy != *got.UpdatedBy || f.audits() != rows || f.alerted() != "" {
			t.Errorf("%s again: %+v, %v", test.key, same, err)
		}
	}
	var refused *problem.Error
	for _, reason := range []string{"", "  ", strings.Repeat("a", 1001)} {
		_, _, err := f.Update(t.Context(), webapi.Client{}, f.editor, nil, "fx_max_age", Change{Value: json.RawMessage("5"), Reason: reason})
		if !errors.As(err, &refused) || refused.Status != 422 || refused.Details.Errors[0].Field != "reason" {
			t.Errorf("a reason of %d characters: %v", len(reason), err)
		}
	}

	// A session that has ended changes nothing.
	f.exec("UPDATE staff_sessions SET revoked_at = now() WHERE id = $1", f.editor.ID)
	before, rows := f.stored("fx_max_age"), f.audits()
	if _, _, err := f.put(f.editor, "fx_max_age", "5"); !errors.Is(err, problem.Unauthenticated) || f.stored("fx_max_age") != before || f.audits() != rows {
		t.Errorf("after the end of the session: %v", err)
	}
}

// Exit criterion 3 of Phase 4: nobody widens alone what one person may do alone.
func TestARaiseNeedsTwoPeople(t *testing.T) {
	for _, key := range raisedByTwo {
		t.Run(key, func(t *testing.T) {
			f := setUp(t)
			f.exec("UPDATE system_settings SET value = '500' WHERE key = $1", key)
			before := f.stored(key)
			_, asked, err := f.put(f.editor, key, "501")
			if err != nil || asked == nil || asked.Status != "pending" || asked.Kind != approvals.SettingChange || asked.SubjectType != "system_setting" || asked.SubjectID != nil {
				t.Fatalf("%+v, %v", asked, err)
			}
			if f.stored(key) != before || f.alerted() != "" {
				t.Errorf("the request changed the setting: %s", f.stored(key))
			}

			// Beside others, and as the only one who is left.
			if _, err := f.requests.Approve(t.Context(), webapi.Client{}, f.editor, asked.ID, ""); !errors.Is(err, problem.SelfApproval) {
				t.Errorf("one of three: %v", err)
			}
			f.exec("UPDATE staff_users SET status = 'disabled' WHERE id <> $1", f.editor.User.ID)
			if _, err := f.requests.Approve(t.Context(), webapi.Client{}, f.editor, asked.ID, ""); !errors.Is(err, problem.GuardRail) {
				t.Errorf("the only one: %v", err)
			}
			if f.stored(key) != before || f.one("SELECT status FROM approval_requests WHERE id = $1", asked.ID) != "pending" {
				t.Error("one person has raised the limit")
			}

			f.exec("UPDATE staff_users SET status = 'active' WHERE id = $1", f.book.User.ID)
			rows := f.audits()
			if _, err := f.requests.Approve(t.Context(), webapi.Client{}, f.book, asked.ID, ""); err != nil {
				t.Fatal(err)
			}
			if got := f.stored(key); got != "501 "+f.book.User.ID.String() || f.alerted() != "money_guard_changed" {
				t.Errorf("after the approval: %s", got)
			}
			want := fmt.Sprintf(`1 approval_request.approved {"key": "%[1]s", "value": 500} "%[1]s" 501`, key)
			if row := f.one(`SELECT concat_ws(' ', count(*) OVER () - $1::text::int, action, before, after -> 'key', after -> 'value')
				FROM audit_logs WHERE actor_type = 'staff' ORDER BY seq DESC LIMIT 1`, rows); row != want {
				t.Errorf("audit: %s\nwant   %s", row, want)
			}

			// Back again needs nobody else.
			if _, asked, err := f.put(f.editor, key, "500"); err != nil || asked != nil {
				t.Errorf("lowered: %+v, %v", asked, err)
			}
		})
	}
}

// An approval says what the value was. When it is another one now, two people saw something else.
func TestAnApprovalOfAnOldValueIsNotApplied(t *testing.T) {
	f := setUp(t)
	const key = "price_guard_rail_bps"
	_, asked, err := f.put(f.editor, key, "600")
	if err != nil || asked == nil {
		t.Fatalf("%+v, %v", asked, err)
	}
	if _, _, err := f.put(f.editor, key, "100"); err != nil {
		t.Fatal(err)
	}
	f.alerted()
	if _, err := f.requests.Approve(t.Context(), webapi.Client{}, f.second, asked.ID, ""); !errors.Is(err, problem.ApprovalNotApplied) {
		t.Errorf("got %v", err)
	}
	if f.one("SELECT value FROM system_settings WHERE key = $1", key) != "100" || f.one("SELECT status FROM approval_requests WHERE id = $1", asked.ID) != "pending" || f.alerted() != "" {
		t.Error("the refused approval changed something")
	}

	// Nor is one whose payload this version does not understand, or that is no raise.
	for payload, applied := range map[string]bool{
		`{"key": "price_guard_rail_bps", "value": 600, "before": 100}`:             true,
		`{"key": "price_guard_rail_bps", "value": 600, "before": 100, "extra": 1}`: false,
		`{"key": "price_guard_rail_bps", "value": 5001, "before": 100}`:            false,
		`{"key": "price_guard_rail_bps", "value": 50, "before": 100}`:              false,
		`{"key": "price_guard_rail_bps", "value": true, "before": 100}`:            false,
		`{"key": "fx_max_age", "value": 200, "before": 168}`:                       false,
		`{"key": "none", "value": 1, "before": 0}`:                                 false,
		`{"value": 600}`: false,
	} {
		f.exec("UPDATE system_settings SET value = CASE key WHEN 'fx_max_age' THEN '168' ELSE '100' END::jsonb WHERE key IN ('price_guard_rail_bps', 'fx_max_age')")
		request := *asked
		request.Payload, request.DecidedBy = json.RawMessage(payload), &f.second.User.ID
		err := pgx.BeginFunc(t.Context(), f.pool, func(tx pgx.Tx) error {
			_, _, err := applyRaise(t.Context(), tx, request)
			return err
		})
		if (err == nil) != applied {
			t.Errorf("%s: %v", payload, err)
		}
	}
}

// Of a raise that is applied and a direct change, one waits for the other and then sees its value.
func TestADirectChangeThatBecameARaise(t *testing.T) {
	f := setUp(t)
	const key = "price_guard_rail_bps"
	tx, err := f.owner2().Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	if _, err := tx.Exec(t.Context(), "UPDATE system_settings SET value = '100' WHERE key = $1", key); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, _, err := f.put(f.editor, key, "400") // lower than the 500 that it reads first
		done <- err
	}()
	waitFor(t, f.waiting)
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, problem.Conflict) {
		t.Errorf("got %v", err)
	}
	if got := f.one("SELECT value FROM system_settings WHERE key = $1", key); got != "100" || f.audits() != "0" {
		t.Errorf("stored %s", got)
	}
}

// Many changes at once: each audit row begins where the one before it ended.
func TestChangesAtOnceFollowEachOther(t *testing.T) {
	f := setUp(t)
	var all sync.WaitGroup
	for i := range 12 {
		all.Go(func() {
			if _, _, err := f.put([]staff.Session{f.editor, f.second}[i%2], "platform_output_cap", strconv.Itoa(1000+i)); err != nil {
				t.Error(err)
			}
		})
	}
	all.Wait()
	if broken := f.one(`SELECT concat_ws(' ', count(*), count(*) FILTER (WHERE before -> 'value' <> previous)) FROM
		(SELECT before, lag(after -> 'value') OVER (ORDER BY seq) AS previous FROM audit_logs WHERE actor_type = 'staff') a`); broken != "12 0" {
		t.Errorf("rows and gaps: %s", broken)
	}
}

func waitFor(t *testing.T, ready func() bool) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); !ready(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("it did not happen")
		}
	}
}
