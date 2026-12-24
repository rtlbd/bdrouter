package bifrostlint

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
)

const templatePath = "../../deploy/bifrost/config.json"

func TestTemplatePasses(t *testing.T) {
	findings, err := Check(readFile(t, templatePath))
	if err != nil {
		t.Fatal(err)
	}
	for _, finding := range findings {
		t.Error(finding)
	}
}

// TestNegativeFixtures applies each patch of testdata/ruleN.json to the real
// template and expects exactly one finding, for that rule and that path.
func TestNegativeFixtures(t *testing.T) {
	template := readFile(t, templatePath)
	for rule := 1; rule <= 7; rule++ {
		var fixtures []struct {
			Name  string `json:"name"`
			Path  string `json:"path"`
			Patch object `json:"patch"`
		}
		file := fmt.Sprintf("testdata/rule%d.json", rule)
		if err := json.Unmarshal(readFile(t, file), &fixtures); err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		if len(fixtures) == 0 {
			t.Errorf("%s: no fixtures", file)
		}
		for _, fixture := range fixtures {
			t.Run(fmt.Sprintf("rule %d/%s", rule, fixture.Name), func(t *testing.T) {
				var doc object
				if err := json.Unmarshal(template, &doc); err != nil {
					t.Fatal(err)
				}
				mergePatch(doc, fixture.Patch)
				patched, err := json.Marshal(doc)
				if err != nil {
					t.Fatal(err)
				}
				findings, err := Check(patched)
				if err != nil {
					t.Fatal(err)
				}
				if len(findings) != 1 || findings[0].Rule != rule || findings[0].Path != fixture.Path {
					t.Errorf("want one finding for rule %d at %s, got %v", rule, fixture.Path, findings)
				}
			})
		}
	}
}

func TestFindingsDoNotRevealCredentials(t *testing.T) {
	const literal = "literal-value"
	findings, err := Check([]byte(`{"setup_token": "` + literal + `", "client": {"allowed_origins": ["*` + literal + `"]}}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(findings) == 0 {
		t.Fatal("want findings")
	}
	for _, finding := range findings {
		if strings.Contains(finding.String(), literal) {
			t.Errorf("finding repeats a configured value: %s", finding)
		}
	}
}

func TestCheckRejectsMalformedDocuments(t *testing.T) {
	for _, doc := range []string{"", "null", "[]", `{"version": 2`, `{} {}`} {
		if _, err := Check([]byte(doc)); err == nil {
			t.Errorf("%q: want an error", doc)
		}
	}
}

func TestCheckRejectsRepeatedKeys(t *testing.T) {
	template := string(readFile(t, templatePath))
	const line = `"allow_direct_keys": false,`
	for _, repeated := range []string{`"allow_direct_keys": true,`, `"Allow_Direct_Keys": true,`} {
		doc := strings.Replace(template, line, repeated+line, 1)
		if doc == template {
			t.Fatalf("the template has no line %s", line)
		}
		if _, err := Check([]byte(doc)); err == nil || !strings.Contains(err.Error(), "allow_direct_keys") {
			t.Errorf("%s: got %v, want an error that names the key", repeated, err)
		}
	}
	// The same key in different objects is not a repetition.
	if _, err := Check([]byte(`{"a": [{"b": 1}, {"b": 2}], "c": {"b": 3}}`)); err != nil {
		t.Error(err)
	}
}

// mergePatch applies an RFC 7396 merge patch to target in place.
func mergePatch(target, patch object) {
	for key, value := range patch {
		if value == nil {
			delete(target, key)
			continue
		}
		nested, isObject := value.(object)
		if !isObject {
			target[key] = value
			continue
		}
		existing, ok := target[key].(object)
		if !ok {
			existing = object{}
			target[key] = existing
		}
		mergePatch(existing, nested)
	}
}

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}
