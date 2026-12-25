package control

import (
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// The console and staff read the ranges in the contract.
func TestTheContractHasTheSameRanges(t *testing.T) {
	contract, err := os.ReadFile("../../api/openapi/admin.yaml")
	if err != nil {
		t.Fatal(err)
	}
	found := regexp.MustCompile("\\| `([a-z_]+)` \\| (boolean|[0-9,]+ to [0-9,]+) \\|").FindAllStringSubmatch(string(contract), -1)
	if len(found) != len(known) {
		t.Errorf("%d settings in the contract, %d in Core", len(found), len(known))
	}
	for _, row := range found {
		want := "boolean"
		if s := known[row[1]]; !s.boolean() {
			want = strconv.FormatInt(s.smallest, 10) + " to " + strconv.FormatInt(s.largest, 10)
		}
		if got := strings.ReplaceAll(row[2], ",", ""); got != want {
			t.Errorf("%s: %s in the contract, %s in Core", row[1], got, want)
		}
	}
}
