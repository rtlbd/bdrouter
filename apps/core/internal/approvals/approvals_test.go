package approvals

import (
	"errors"
	"slices"
	"testing"

	"github.com/rtlbd/bdrouter/apps/core/api/openapi"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/problem"
	"github.com/rtlbd/bdrouter/apps/core/internal/staff"
)

func TestTheVisibilityIsThatOfTheContract(t *testing.T) {
	contract, err := openapi.ApprovalVisibility()
	if err != nil {
		t.Fatal(err)
	}
	if len(contract) == 0 || len(contract) != len(visibility) {
		t.Fatalf("%d kinds in the contract, %d in the code", len(contract), len(visibility))
	}
	for kind, roles := range contract {
		for _, role := range []staff.Role{staff.Owner, staff.Finance, staff.Support, staff.Catalog, staff.Readonly, "unknown"} {
			if got, want := slices.Contains(visible(role), kind), slices.Contains(roles, string(role)); got != want {
				t.Errorf("%s as %s: visible %v, want %v", kind, role, got, want)
			}
		}
	}
}

func TestOnlyOfferedKindsArePermitted(t *testing.T) {
	s := New(nil, map[string]Kind{OrgLimitChange: {Request: staff.RequestOrgLimits, Approve: staff.ManageStaff}})
	for _, c := range []struct {
		role    staff.Role
		kind    string
		need    func(Kind) staff.Permission
		missing staff.Permission
	}{
		{staff.Support, OrgLimitChange, requesting, ""},
		{staff.Support, OrgLimitChange, approving, staff.ManageStaff},
		{staff.Finance, OrgLimitChange, requesting, staff.RequestOrgLimits},
		{staff.Owner, OrgLimitChange, approving, ""},
		{staff.Owner, "price_change", approving, "price_change"},
	} {
		_, err := s.permitted(c.role, c.kind, c.need)
		var denied *Denied
		if got := errors.As(err, &denied); got != (c.missing != "") || got && (denied.Permission != c.missing || !errors.Is(err, problem.Forbidden)) {
			t.Errorf("%s, %s: %v, want %q", c.role, c.kind, err, c.missing)
		}
	}
}
