//go:build integration

package admin

import (
	"slices"
	"testing"

	"github.com/rtlbd/bdrouter/apps/core/api/openapi"
	"github.com/rtlbd/bdrouter/apps/core/internal/approvals"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
	"github.com/rtlbd/bdrouter/apps/core/internal/staff"
)

// The three routes of a decision are open to whoever may decide something. The kind says who may decide
// this: support no price, and finance no limit. A refusal there is recorded like one of the router.
func TestTheKindSaysWhoDecides(t *testing.T) {
	s := setup(t)
	matrix, err := openapi.Permissions()
	if err != nil {
		t.Fatal(err)
	}
	visible, err := openapi.ApprovalVisibility()
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]struct{ subject, request, approve string }{
		approvals.PriceChange:    {"model", "prices.request", "prices.approve"},
		approvals.FXChange:       {"fx_rate", "prices.request", "prices.approve"},
		approvals.OrgLimitChange: {"organization", "org_limits.request", "org_limits.approve"},
		approvals.SettingChange:  {"system_setting", "settings.edit", "settings.approve"},
	}
	maker := s.person(staff.Owner)
	for _, role := range []staff.Role{staff.Owner, staff.Finance, staff.Support, staff.Catalog, staff.Readonly} {
		b := s.person(role)
		for kind, c := range kinds {
			pending := func(by *browser) string {
				id := ids.New()
				s.exec(`INSERT INTO approval_requests (id, kind, subject_type, payload, reason, requested_by)
				        SELECT $1, $2, $3, '{}', 'x', id FROM staff_users WHERE email = $4`, id, kind, c.subject, by.login.Email)
				return "/approvals/" + id.String()
			}
			for _, step := range []struct {
				route, permission, path string
				body                    any
			}{
				{"approvals.decide", c.approve, pending(maker) + "/reject", map[string]string{"reason": "no"}},
				{"approvals.withdraw", c.request, pending(b) + "/cancel", nil},
			} {
				may := slices.Contains(matrix[step.permission], string(role))
				status, code := 200, ""
				switch {
				case may:
				case !slices.Contains(matrix[step.route], string(role)) || slices.Contains(visible[kind], string(role)):
					status, code = 403, "forbidden"
				default:
					status, code = 404, "not_found" // the role does not see such requests
				}
				denied := s.one("SELECT count(*) FROM security_events WHERE kind = 'permission_denied'")
				got := b.do("POST", step.path, step.body)
				if got.status != status || got.code != code {
					t.Errorf("%s, %s as %s: got %d %q, want %d %q", kind, step.permission, role, got.status, got.code, status, code)
				}
				if recorded := s.one("SELECT count(*) FROM security_events WHERE kind = 'permission_denied'") != denied; recorded != (status == 403) {
					t.Errorf("%s, %s as %s: recorded %v", kind, step.permission, role, recorded)
				}
			}
		}
	}
}
