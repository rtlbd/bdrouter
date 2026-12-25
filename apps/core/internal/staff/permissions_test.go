package staff

import (
	"slices"
	"testing"

	"github.com/rtlbd/bdrouter/apps/core/api/openapi"
)

func TestTheMatrixIsThatOfTheContract(t *testing.T) {
	documented, err := openapi.Permissions()
	if err != nil {
		t.Fatal(err)
	}
	if len(documented) != len(matrix)-1 { // Self is not in the contract's matrix
		t.Errorf("%d permissions, documented %d", len(matrix)-1, len(documented))
	}
	for name, roles := range documented {
		for _, role := range everyRole {
			want := slices.Contains(roles, string(role))
			if role.May(Permission(name)) != want || slices.Contains(role.Permissions(), Permission(name)) != want {
				t.Errorf("%s and %s: documented %v", role, name, want)
			}
		}
	}
	for _, role := range everyRole {
		if !role.May(Self) || slices.Contains(role.Permissions(), Self) {
			t.Errorf("%s: Self is wrong", role)
		}
	}
	if Role("root").May(Self) || Role("").May(ViewOrgs) || Owner.May("unknown") {
		t.Error("something unknown has a permission")
	}
}
