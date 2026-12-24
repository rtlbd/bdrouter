package bifrostlint

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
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
// template and expects one finding for that rule and that path, one finding of
// rule 7 for each path in "also", and no other.
func TestNegativeFixtures(t *testing.T) {
	template := readFile(t, templatePath)
	for rule := 1; rule <= 8; rule++ {
		var fixtures []struct {
			Name  string   `json:"name"`
			Path  string   `json:"path"`
			Also  []string `json:"also"`
			Patch object   `json:"patch"`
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
				want := []string{fmt.Sprintf("rule %d: %s", rule, fixture.Path)}
				for _, path := range fixture.Also {
					want = append(want, "rule 7: "+path)
				}
				var got []string
				for _, finding := range findings {
					got = append(got, fmt.Sprintf("rule %d: %s", finding.Rule, finding.Path))
				}
				slices.Sort(want)
				slices.Sort(got)
				if !slices.Equal(got, want) {
					t.Errorf("want findings %q, got %v", want, findings)
				}
			})
		}
	}
}

// TestEveryKeyIsMatchedExactly changes the template at one place at a time: it
// spells a key in another case, adds an unknown key to an object, and puts an
// object where a plain value belongs. The lint must see each change.
func TestEveryKeyIsMatchedExactly(t *testing.T) {
	template := readFile(t, templatePath)
	// change applies edit to the n-th key of the template and reports whether there
	// is one.
	change := func(n int, edit func(parent object, key string)) bool {
		var doc object
		if err := json.Unmarshal(template, &doc); err != nil {
			t.Fatal(err)
		}
		var parent object
		var path, name string
		walkParents(doc, "", func(at string, node object, key string) {
			if n == 0 {
				path, parent, name = at, node, key
			}
			n--
		})
		if parent == nil {
			return false
		}
		edit(parent, name)
		changed, err := json.Marshal(doc)
		if err != nil {
			t.Fatal(err)
		}
		findings, err := Check(changed)
		if err != nil {
			t.Fatal(err)
		}
		if len(findings) == 0 {
			t.Errorf("no finding after a change at %s", path)
		}
		return true
	}

	edits := map[string]func(parent object, key string){
		"another case": func(parent object, key string) {
			parent[strings.ToUpper(key)] = parent[key]
			delete(parent, key)
		},
		"unknown sibling": func(parent object, _ string) { parent["unreviewed"] = false },
		"object form": func(parent object, key string) {
			switch parent[key].(type) {
			case object:
				parent[key] = "plain"
			default:
				parent[key] = object{"value": parent[key]}
			}
		},
	}
	for name, edit := range edits {
		t.Run(name, func(t *testing.T) {
			count := 0
			for change(count, edit) {
				count++
			}
			if count < 50 {
				t.Errorf("only %d keys visited", count)
			}
		})
	}
}

// walkParents calls visit for every key below v with the object that holds it.
func walkParents(v any, path string, visit func(path string, parent object, key string)) {
	switch node := v.(type) {
	case object:
		for _, key := range sortedKeys(node) {
			visit(join(path, key), node, key)
			walkParents(node[key], join(path, key), visit)
		}
	case []any:
		for i, item := range node {
			walkParents(item, fmt.Sprintf("%s[%d]", path, i), visit)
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
