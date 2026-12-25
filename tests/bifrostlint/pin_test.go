package bifrostlint

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

const deployDir = "../../deploy/bifrost/"

// TestVersionPin checks the form of the pin: a release tag and a full digest.
func TestVersionPin(t *testing.T) {
	version := string(readFile(t, deployDir+"VERSION"))
	for _, line := range []string{
		`BIFROST_VERSION=v\d+\.\d+\.\d+`,
		`BIFROST_IMAGE_REPOSITORY=\S+`,
		`BIFROST_IMAGE_DIGEST=sha256:[0-9a-f]{64}`,
	} {
		if !regexp.MustCompile(`(?m)^` + line + `$`).MatchString(version) {
			t.Errorf("VERSION has no line matching %s", line)
		}
	}
}

// TestComposeUsesThePin fails when an upgrade changes the pin in one place only.
func TestComposeUsesThePin(t *testing.T) {
	pin := map[string]string{}
	for line := range strings.Lines(string(readFile(t, deployDir+"VERSION"))) {
		if key, value, ok := strings.Cut(strings.TrimSpace(line), "="); ok && !strings.HasPrefix(line, "#") {
			pin[key] = value
		}
	}
	image := pin["BIFROST_IMAGE_REPOSITORY"] + ":" + pin["BIFROST_VERSION"] + "@" + pin["BIFROST_IMAGE_DIGEST"]
	if !strings.Contains(string(readFile(t, "../../deploy/compose/docker-compose.dev.yml")), "image: "+image+"\n") {
		t.Errorf("the Compose file does not use %s", image)
	}
}

// TestTheAdapterKnowsThePin compares the pin with the version that the Admin API shows.
func TestTheAdapterKnowsThePin(t *testing.T) {
	adapter := string(readFile(t, "../../apps/core/internal/aigateway/bifrost/platform.go"))
	match := regexp.MustCompile(`(?m)^const Version = "(.+)"$`).FindStringSubmatch(adapter)
	if match == nil || !strings.Contains(string(readFile(t, deployDir+"VERSION")), "\nBIFROST_VERSION="+match[1]+"\n") {
		t.Errorf("the adapter has %q", match)
	}
}

// TestTheAdapterChecksTheTemplate compares the values that the drift check of Core expects with those of
// the template. A change of the template alone would raise an alarm in every deployment.
func TestTheAdapterChecksTheTemplate(t *testing.T) {
	adapter := string(readFile(t, "../../apps/core/internal/aigateway/bifrost/platform.go"))
	var template struct {
		Client    map[string]any `json:"client"`
		Framework struct {
			Pricing map[string]any `json:"pricing"`
		} `json:"framework"`
	}
	if err := json.Unmarshal(readFile(t, templatePath), &template); err != nil {
		t.Fatal(err)
	}
	pricing, client := template.Framework.Pricing, template.Client
	for name, want := range map[string]any{
		"wantPricingURL": pricing["pricing_url"], "wantModelParametersURL": pricing["model_parameters_url"],
		"wantEnforceAuth": client["enforce_auth_on_inference"], "wantAllowDirectKeys": client["allow_direct_keys"],
		"wantDisableContentLogging": client["disable_content_logging"],
	} {
		match := regexp.MustCompile(`(?m)^\t` + name + `\s*= (.+)$`).FindStringSubmatch(adapter)
		value, err := json.Marshal(want)
		if err != nil {
			t.Fatal(err)
		}
		if want == nil || match == nil || match[1] != string(value) {
			t.Errorf("%s of the adapter is %q, the template has %s", name, match, value)
		}
	}
	if _, set := client["hidden_request_types"]; set {
		t.Error("the template hides requests from the log, and the adapter expects that none are hidden")
	}
}

// TestStopGracePeriods compares how long Docker waits for a process to stop with how
// long a request in flight may take. Docker kills a process that is slower, and the
// requests with it.
func TestStopGracePeriods(t *testing.T) {
	compose := string(readFile(t, "../../deploy/compose/docker-compose.dev.yml"))
	grace := func(service string) time.Duration {
		_, block, _ := strings.Cut(compose, "\n  "+service+":\n")
		// The next line with the indentation of a service ends the block.
		if end := regexp.MustCompile(`(?m)^ {0,2}\S`).FindStringIndex(block); end != nil {
			block = block[:end[0]]
		}
		match := regexp.MustCompile(`(?m)^    stop_grace_period: (\S+)$`).FindStringSubmatch(block)
		if match == nil {
			t.Fatalf("the service %s has no stop_grace_period", service)
		}
		period, err := time.ParseDuration(match[1])
		if err != nil {
			t.Fatal(err)
		}
		return period
	}
	constant := func(file, name string) time.Duration { t.Helper(); return constantOfCore(t, file, name) }
	request := constant("internal/inference/inference.go", "longestRequest")
	const bifrostCleanUp = 30 * time.Second // transports/bifrost-http/server/server.go at v2.9.2
	if got, limit := grace("bifrost"), request+bifrostCleanUp; got <= limit {
		t.Errorf("bifrost is killed after %s, but a request and the clean-up take up to %s", got, limit)
	}
	// The first line is shutdownGrace of cmd/bdrouter/serve.go. The others follow it when requests are cut off.
	limit := constant("internal/platform/httpserver/surface.go", "BodyReadTimeout") + request + constant("internal/inference/inference.go", "leaseMargin") +
		constant("internal/platform/httpserver/server.go", "lastWords") + constant("internal/platform/httpserver/server.go", "lastListener") +
		constant("cmd/bdrouter/process.go", "jobGrace")
	for _, service := range []string{"core", "core-edge"} {
		if got := grace(service); got <= limit {
			t.Errorf("%s is killed after %s, but takes up to %s to stop", service, got, limit)
		}
	}
	// apiGrace of cmd/bdrouter/apis.go takes the place of the first line.
	limit += constant("internal/platform/httpserver/surface.go", "WriteTimeout") - request - constant("internal/inference/inference.go", "leaseMargin")
	for _, service := range []string{"core-api", "core-admin"} {
		if got := grace(service); got <= limit {
			t.Errorf("%s is killed after %s, but takes up to %s to stop", service, got, limit)
		}
	}
}

// TestJobsStopWithinTheirGrace: a call of a job that has begun goes on after the signal. One that may
// take longer than jobGrace makes an ordinary stop of the worker an error.
func TestJobsStopWithinTheirGrace(t *testing.T) {
	grace := constantOfCore(t, "cmd/bdrouter/process.go", "jobGrace")
	for file, name := range map[string]string{
		"internal/audit/chain.go":                   "writeTimeout",
		"internal/billing/billing.go":               "AttemptTimeout",
		"internal/reconciliation/reconciliation.go": "writeTimeout",
		"internal/retention/retention.go":           "stopGrace",
	} {
		if got := constantOfCore(t, file, name); got >= grace {
			t.Errorf("%s of %s is %s, the job has %s to stop", name, file, got, grace)
		}
	}
}

// constantOfCore reads a duration from the source of Core, which is another Go module.
func constantOfCore(t *testing.T, file, name string) time.Duration {
	t.Helper()
	pattern := regexp.MustCompile(`(?m)\b` + name + `\s*= (?:(\d+) \* )?time\.(Second|Minute)$`)
	match := pattern.FindStringSubmatch(string(readFile(t, "../../apps/core/"+file)))
	if match == nil {
		t.Fatalf("%s has no constant %s as this test reads it", file, name)
	}
	factor := 1
	if match[1] != "" {
		factor, _ = strconv.Atoi(match[1])
	}
	return time.Duration(factor) * map[string]time.Duration{"Second": time.Second, "Minute": time.Minute}[match[2]]
}

// TestTimeoutsOfCore compares the limits that rule 8 uses with those of Core.
func TestTimeoutsOfCore(t *testing.T) {
	if got := constantOfCore(t, "internal/platform/settings/settings.go", "ShortestRequestDuration"); got != shortestRequestDuration {
		t.Errorf("the shortest limit of Core is %s, the lint has %s", got, shortestRequestDuration)
	}
	longest := constantOfCore(t, "internal/inference/inference.go", "longestRequest")
	if longest < shortestRequestDuration {
		t.Errorf("the longest request of Core is %s, shorter than the shortest limit %s", longest, shortestRequestDuration)
	}
	if got := constantOfCore(t, "internal/inference/inference.go", "streamIdle"); got != streamIdle {
		t.Errorf("the idle limit of Core is %s, the lint has %s", got, streamIdle)
	}
	// A later migration that changes the setting has to change this file name too.
	migration := string(readFile(t, "../../apps/core/migrations/0011_system_settings.sql"))
	if want := fmt.Sprintf("('max_request_duration', '%d')", int(longest.Seconds())); !strings.Contains(migration, want) {
		t.Errorf("the migration does not contain %s", want)
	}
}

// TestWhoGetsTheAdministrativeCredential: it gives full control of the gateway, so only the
// gateway itself and the processes with the background jobs have it (docs/SECURITY.md section 10.4).
// scripts/check-dev-stack.sh compares every secret of the running containers with that list.
func TestWhoGetsTheAdministrativeCredential(t *testing.T) {
	blocks, users := map[string]bool{}, map[string]bool{}
	block := ""
	for line := range strings.Lines(string(readFile(t, "../../deploy/compose/docker-compose.dev.yml"))) {
		if match := regexp.MustCompile(`^(?:  ([a-z-]+):|x-[a-z-]+: &([a-z-]+))\s*$`).FindStringSubmatch(line); match != nil {
			block = match[1] + match[2]
		}
		if regexp.MustCompile(`^\s+(GATEWAY|BIFROST)_ADMIN_(USERNAME|PASSWORD):`).MatchString(line) {
			blocks[block] = true
		}
		if strings.Contains(line, "*worker-env") {
			users[block] = true
		}
	}
	if len(blocks) != 2 || !blocks["bifrost"] || !blocks["worker-env"] {
		t.Errorf("the credential is in %v", blocks)
	}
	if len(users) != 2 || !users["core"] || !users["core-worker"] {
		t.Errorf("the services with the settings of the jobs are %v", users)
	}
}

// TestBodyLimitEqualsCore compares the template with the limit that Core gets.
func TestBodyLimitEqualsCore(t *testing.T) {
	var config struct {
		Client struct {
			MaxRequestBodySizeMB int64 `json:"max_request_body_size_mb"`
		} `json:"client"`
	}
	if err := json.Unmarshal(readFile(t, templatePath), &config); err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("\nMAX_REQUEST_BODY_BYTES=%d\n", config.Client.MaxRequestBodySizeMB<<20)
	if !strings.Contains(string(readFile(t, "../../.env.example")), want) {
		t.Errorf(".env.example does not have %q", strings.TrimSpace(want))
	}
}

// TestDatasheetChecksums fails when a pinned datasheet changes without its
// recorded checksum, that is, without a reviewed change.
func TestDatasheetChecksums(t *testing.T) {
	const dir = deployDir + "datasheets/"
	recorded := map[string]string{}
	for line := range strings.Lines(string(readFile(t, dir+"SHA256SUMS"))) {
		sum, name, ok := strings.Cut(strings.TrimSpace(line), "  ")
		if !ok {
			t.Fatalf("malformed line %q", line)
		}
		recorded[name] = sum
	}
	for _, name := range []string{"pricing.json", "model-parameters.json"} {
		sum := sha256.Sum256(readFile(t, dir+name))
		if got := hex.EncodeToString(sum[:]); got != recorded[name] {
			t.Errorf("%s: checksum %s, recorded %q", name, got, recorded[name])
		}
	}
}
