package archcheck

import (
	"os"
	"slices"
	"testing"
)

func check(t *testing.T, dir string) []string {
	t.Helper()
	violations, err := Check(os.DirFS(dir))
	if err != nil {
		t.Fatal(err)
	}
	var found []string
	for _, v := range violations {
		found = append(found, v.String())
	}
	return found
}

// TestCore is the architecture check of the real source tree.
func TestCore(t *testing.T) {
	const root = "../.."
	if _, err := os.Stat(root + "/go.mod"); err != nil {
		t.Fatalf("the check does not look at the module root: %v", err)
	}
	for _, violation := range check(t, root) {
		t.Error(violation)
	}
}

// TestDetectsViolations proves that the check fails on a deliberately wrong tree.
func TestDetectsViolations(t *testing.T) {
	want := []string{
		`api/openapi/inference.yaml:2: only internal/aigateway/bifrost may mention "extra_fields"`,
		`cmd/bdrouter/serve.go:3: only internal/aigateway and cmd/bdrouter/gateway.go may import the gateway adapter`,
		`internal/aigateway/bifrost/sdk.go:3: Core talks to the gateway over HTTP only and must not import github.com/maximhq/bifrost/core`,
		`internal/billing/billing.go:3: only internal/aigateway and cmd/bdrouter/gateway.go may import the gateway adapter`,
		`internal/gatewaywatch/gatewaywatch.go:3: only internal/admin may import internal/control, which changes the settings of the platform`,
		`internal/inference/inference.go:5: only internal/aigateway/bifrost may mention "X-Bifrost"`,
		`internal/inference/inference.go:6: only internal/aigateway/bifrost may mention "x-bf-"`,
		`internal/inference/inference.go:7: only internal/aigateway/bifrost may mention "sk-bf-"`,
		`internal/inference/inference.go:8: only internal/aigateway/bifrost may mention "ExtraFields"`,
		`internal/inference/inference.go:9: only internal/aigateway/bifrost may mention "virtual key"`,
		`internal/management/management.go:3: only internal/admin may import internal/backoffice, whose queries cross organizations`,
		`internal/pricing/pricing.go:3: only internal/admin may import internal/pricebook, which changes prices`,
	}
	if got := check(t, "testdata/wrong"); !slices.Equal(got, want) {
		t.Errorf("got:\n%q\nwant:\n%q", got, want)
	}
}

// TestAllowsTheAdapterItsKnowledge shows where the same text and import are legitimate.
func TestAllowsTheAdapterItsKnowledge(t *testing.T) {
	if got := check(t, "testdata/right"); len(got) != 0 {
		t.Errorf("got %q", got)
	}
}
