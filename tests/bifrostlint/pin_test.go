package bifrostlint

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"testing"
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
