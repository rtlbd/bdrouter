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
	units := map[string]time.Duration{"Second": time.Second, "Minute": time.Minute}
	constant := func(file, name string) time.Duration {
		pattern := regexp.MustCompile(`(?m)\b` + name + `\s*= (?:(\d+) \* )?time\.(Second|Minute)$`)
		match := pattern.FindStringSubmatch(string(readFile(t, "../../apps/core/internal/"+file)))
		if match == nil {
			t.Fatalf("%s has no constant %s as this test reads it", file, name)
		}
		factor := 1
		if match[1] != "" {
			factor, _ = strconv.Atoi(match[1])
		}
		return time.Duration(factor) * units[match[2]]
	}

	request := constant("inference/inference.go", "maxRequestDuration")
	const bifrostCleanUp = 30 * time.Second // transports/bifrost-http/server/server.go at v2.9.2
	if got, limit := grace("bifrost"), request+bifrostCleanUp; got <= limit {
		t.Errorf("bifrost is killed after %s, but a request and the clean-up take up to %s", got, limit)
	}
	// This is shutdownGrace of cmd/bdrouter/serve.go.
	limit := constant("platform/httpserver/surface.go", "BodyReadTimeout") + request + constant("inference/inference.go", "leaseMargin")
	if got := grace("core"); got <= limit {
		t.Errorf("core is killed after %s, but waits up to %s for its requests", got, limit)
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
