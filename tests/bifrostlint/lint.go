// Package bifrostlint checks the Bifrost configuration template
// (deploy/bifrost/config.json) against the deployment hardening profile of
// docs/ARCHITECTURE.md section 7.3.
//
// The gateway never validates its own configuration file: at v2.9.2 a
// misplaced or misspelled key is ignored without a warning and the gateway
// reports itself healthy. This lint is the only check between a typo and an
// unsafe gateway.
package bifrostlint

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// Finding is one violation of a lint rule. Rules 1 to 6 are defined in
// docs/DEVELOPMENT_ROADMAP.md, work package 1.5; rule 7 covers the remaining
// file properties of the hardening profile and refuses every key outside it, and rule 8
// compares the timeouts with Core's. A finding never contains the offending value,
// because that value may be a credential.
type Finding struct {
	Rule    int
	Path    string
	Message string
}

func (f Finding) String() string {
	return fmt.Sprintf("rule %d: %s: %s", f.Rule, f.Path, f.Message)
}

// object is a JSON object. Lookups on a nil object are safe and find nothing.
type object = map[string]any

// Check returns every violation in the configuration document data. The error
// is non-nil only when data is not a single JSON object or repeats a key.
func Check(data []byte) ([]Finding, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	var root object
	if err := dec.Decode(&root); err != nil {
		return nil, fmt.Errorf("parse configuration: %w", err)
	}
	if root == nil {
		return nil, errors.New("parse configuration: the document is not a JSON object")
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("parse configuration: unexpected data after the JSON object")
	}
	if err := rejectRepeatedKeys(json.NewDecoder(bytes.NewReader(data)), ""); err != nil {
		return nil, fmt.Errorf("parse configuration: %w", err)
	}

	c := &checker{root: root}
	c.passthroughClosed()
	c.credentialsAreReferences()
	c.securitySwitches()
	c.explicitDecisions()
	c.customUpstreams()
	c.datasheetSettings()
	c.remainingProfile()
	c.timeoutHierarchy()
	c.onlyReviewedKeys()
	return c.findings, nil
}

type checker struct {
	root     object
	findings []Finding
}

func (c *checker) fail(rule int, path, format string, args ...any) {
	c.findings = append(c.findings, Finding{Rule: rule, Path: path, Message: fmt.Sprintf(format, args...)})
}

// want fails unless the value at the dotted path exists and equals expected.
func (c *checker) want(rule int, path string, expected any) {
	if v, ok := lookup(c.root, path); !ok || v != expected {
		c.fail(rule, path, "must be set to %#v", expected)
	}
}

func (c *checker) wantPresent(rule int, path string) {
	if v, ok := lookup(c.root, path); !ok || v == nil {
		c.fail(rule, path, "must be set explicitly")
	}
}
