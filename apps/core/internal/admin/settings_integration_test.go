//go:build integration

package admin

import (
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/rtlbd/bdrouter/apps/core/internal/approvals"
	"github.com/rtlbd/bdrouter/apps/core/internal/staff"
)

type newValue struct {
	Value  any    `json:"value"`
	Reason string `json:"reason"`
}

func namesOf(t *testing.T, body string) string {
	t.Helper()
	var object map[string]any
	if err := json.Unmarshal([]byte(body), &object); err != nil {
		t.Fatalf("%s: %v", body, err)
	}
	return strings.Join(slices.Sorted(maps.Keys(object)), " ")
}

func TestSettingsThroughTheAPI(t *testing.T) {
	s := setup(t)
	owner, reader := s.person(staff.Owner), s.person(staff.Readonly)
	const path = "/system-settings/platform_output_cap"
	audits := func() string { return s.one("SELECT count(*) FROM audit_logs WHERE action = 'system_setting.updated'") }

	list := reader.do("GET", "/system-settings", nil)
	var settings struct {
		Data       []json.RawMessage `json:"data"`
		NextCursor *string           `json:"next_cursor"`
	}
	list.into(t, &settings)
	if len(settings.Data) != 10 || settings.NextCursor != nil || !strings.Contains(list.body, `"next_cursor":null`) {
		t.Errorf("got %s", list.body)
	}
	one := reader.do("GET", path, nil)
	if one.status != 200 || namesOf(t, one.body) != "key raise_needs_approval updated_at updated_by value" || !strings.Contains(list.body, strings.TrimSpace(one.body)) ||
		!strings.Contains(one.body, `"updated_by":null`) {
		t.Errorf("got %s", one.body)
	}
	reader.want(reader.do("GET", "/system-settings/none", nil), 404, "not_found")
	reader.want(reader.do("PUT", path, newValue{17, "x"}), 403, "forbidden")
	owner.want(owner.do("PUT", "/system-settings/none", newValue{17, "x"}), 404, "not_found")
	owner.want(owner.do("PUT", "/system-settings/none", map[string]any{}), 404, "not_found")
	for _, body := range []any{map[string]any{}, newValue{Reason: "x"}, newValue{15, "x"}, newValue{"17", "x"}, newValue{true, "x"}, newValue{17, " "}, map[string]any{"value": 17, "reason": "x", "other": 1}} {
		owner.want(owner.do("PUT", path, body), 422, "validation_failed")
	}
	if audits() != "0" {
		t.Error("a refused change is recorded")
	}

	owner.key = "one"
	first := owner.do("PUT", path, newValue{17, "x"})
	owner.want(first, 200, "")
	if !strings.Contains(first.body, `"value":17,`) || strings.Contains(first.body, `"updated_by":null`) || audits() != "1" {
		t.Errorf("got %s, %s audit rows", first.body, audits())
	}
	owner.want(owner.do("PUT", path, newValue{18, "x"}), 200, "")
	owner.key = "one"
	if again := owner.do("PUT", path, newValue{17, "x"}); again.status != 200 || namesOf(t, again.body) != namesOf(t, first.body) || !strings.Contains(again.body, `"value":17,`) {
		t.Errorf("the repetition: %d %s", again.status, again.body)
	}
	if got := s.one("SELECT value FROM system_settings WHERE key = 'platform_output_cap'"); got != "18" || audits() != "2" {
		t.Errorf("the repetition changed the value to %s, %s audit rows", got, audits())
	}
	owner.key = "one"
	owner.want(owner.do("PUT", path, newValue{19, "x"}), 409, "idempotency_key_reused")
}

// Exit criterion 3 of Phase 4: raising the guard rail is 202 and not approved alone.
func TestRaisingTheGuardRailTakesTwoPeople(t *testing.T) {
	s := setup(t)
	owner := s.person(staff.Owner)
	const path = "/system-settings/price_guard_rail_bps"
	stored := func() string { return s.one("SELECT value FROM system_settings WHERE key = 'price_guard_rail_bps'") }

	owner.key = "raise"
	asked := owner.do("PUT", path, newValue{501, "x"})
	owner.key = "raise"
	again := owner.do("PUT", path, newValue{501, "x"})
	var request, repeated approvals.Approval
	asked.into(t, &request)
	again.into(t, &repeated)
	if asked.status != http.StatusAccepted || again.status != http.StatusAccepted || request.ID != repeated.ID || request.Kind != approvals.SettingChange || stored() != "500" {
		t.Errorf("got %d %s, then %s; stored %s", asked.status, asked.body, again.body, stored())
	}
	if n := s.one("SELECT count(*) FROM approval_requests"); n != "1" {
		t.Errorf("%s requests", n)
	}
	approve := "/approvals/" + request.ID.String() + "/approve"
	owner.want(owner.do("POST", approve, nil), 403, "guard_rail_exceeded")
	if status := s.one("SELECT status FROM approval_requests"); status != "pending" || stored() != "500" {
		t.Errorf("after one person: %s, %s", status, stored())
	}

	support, finance := s.person(staff.Support), s.person(staff.Finance)
	support.want(support.do("POST", approve, nil), 404, "not_found") // this role does not see such requests
	owner.want(owner.do("POST", approve, nil), 403, "self_approval_not_allowed")
	finance.want(finance.do("PUT", path, newValue{400, "x"}), 403, "forbidden")
	finance.want(finance.do("POST", approve, nil), 200, "")
	if stored() != "501" {
		t.Errorf("after the second person: %s", stored())
	}
	owner.want(owner.do("PUT", path, newValue{100, "x"}), 200, "")

	// Two people agreed on a step from a value that it no longer has.
	var stale approvals.Approval
	owner.do("PUT", path, newValue{200, "x"}).into(t, &stale)
	owner.want(owner.do("PUT", path, newValue{50, "x"}), 200, "")
	finance.want(finance.do("POST", "/approvals/"+stale.ID.String()+"/approve", nil), 409, "approval_precondition_failed")
	if stored() != "50" || s.one("SELECT status FROM approval_requests WHERE id = $1", stale.ID) != "pending" {
		t.Errorf("a stale approval: %s", stored())
	}

	// One audit row for each write.
	if got := s.one("SELECT string_agg(action, ' ' ORDER BY seq) FROM audit_logs WHERE target_type IN ('system_setting', 'approval_request')"); got !=
		"approval_request.created approval_request.approved system_setting.updated approval_request.created system_setting.updated" {
		t.Errorf("audit: %s", got)
	}
}
