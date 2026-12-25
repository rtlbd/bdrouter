// Package openapi holds the contracts of the three API surfaces and reads from them what
// tests are derived from: the operations and their x-bdrouter extensions. A new endpoint is
// then covered by the test of tenant isolation or of the staff matrix without a second list.
package openapi

import (
	"embed"
	"fmt"
	"regexp"
	"strings"
)

//go:embed *.yaml
var files embed.FS

// The values of Operation.Session, the session that an operation needs.
const (
	SessionNone     = "none"     // no session
	SessionOptional = "optional" // works with and without one
	SessionPending  = "pending"  // only a session that awaits the second factor
	SessionAny      = "any"      // that one or a full session
	SessionFull     = "full"     // a session with a completed login
)

// The values of Operation.Idempotency, what a repetition with the same Idempotency-Key gets.
const (
	IdempotencyStored       = "stored-response" // the first answer again
	IdempotencyResourceOnly = "resource-only"   // 409 idempotency_replay with the id of the resource
)

// PermissionSelf is the permission of an operation on the account of the caller.
const PermissionSelf = "self"

// Operation is one method on one path, with its extensions.
type Operation struct {
	Method string
	Path   string // with placeholders such as {org_id}
	ID     string // the operationId

	Session       string
	OrgScoped     bool   // Management API: the path names an organization of the caller
	Permission    string // Admin API: a key of Permissions, or PermissionSelf
	SecretBearing bool
	Idempotency   string // empty when the operation takes no Idempotency-Key
}

func (o Operation) String() string { return o.Method + " " + o.Path }

var (
	pathLine      = regexp.MustCompile(`^  (/\S*):$`)
	methodLine    = regexp.MustCompile(`^    (get|put|post|delete|options|head|patch|trace):$`)
	operationLine = regexp.MustCompile(`^      (operationId|x-bdrouter-[a-z-]+): (\S+)$`)
	matrixLine    = regexp.MustCompile(`^  ([a-z_.]+): \[([a-z, ]+)\]$`)
)

// Operations lists the operations of a surface: "inference", "management" or "admin". Like the
// matrix below it is read by line, which the block style and the two-space indentation of the
// files allow, and which spares a YAML parser.
func Operations(surface string) ([]Operation, error) {
	lines, err := section(surface, "paths")
	if err != nil {
		return nil, err
	}
	var found []Operation
	path := ""
	for _, line := range lines {
		if m := pathLine.FindStringSubmatch(line); m != nil {
			path = m[1]
			continue
		}
		if m := methodLine.FindStringSubmatch(line); m != nil {
			found = append(found, Operation{Method: strings.ToUpper(m[1]), Path: path})
			continue
		}
		m := operationLine.FindStringSubmatch(line)
		if m == nil {
			// A line that looks like an extension and is not read would hide an operation from a test.
			if strings.HasPrefix(strings.TrimSpace(line), "x-bdrouter-") {
				return nil, fmt.Errorf("%s.yaml: cannot read %q", surface, line)
			}
			continue
		}
		if len(found) == 0 {
			return nil, fmt.Errorf("%s.yaml: %q belongs to no operation", surface, line)
		}
		if err := found[len(found)-1].set(m[1], m[2]); err != nil {
			return nil, fmt.Errorf("%s.yaml: %s: %w", surface, found[len(found)-1], err)
		}
	}
	return found, nil
}

func (o *Operation) set(name, value string) error {
	isTrue := func() (bool, error) {
		if value != "true" {
			return false, fmt.Errorf("%s is %q, not true", name, value)
		}
		return true, nil
	}
	var err error
	switch name {
	case "operationId":
		o.ID = value
	case "x-bdrouter-session":
		o.Session = value
	case "x-bdrouter-org-scoped":
		o.OrgScoped, err = isTrue()
	case "x-bdrouter-permission":
		o.Permission = value
	case "x-bdrouter-secret-bearing":
		o.SecretBearing, err = isTrue()
	case "x-bdrouter-idempotency":
		o.Idempotency = value
	default:
		err = fmt.Errorf("unknown extension %s", name)
	}
	return err
}

// Permissions returns the fixed matrix of the Admin API: the roles that have each permission.
func Permissions() (map[string][]string, error) { return matrix("x-bdrouter-permissions") }

// ApprovalVisibility returns the roles that see the approval requests of each kind.
func ApprovalVisibility() (map[string][]string, error) {
	return matrix("x-bdrouter-approval-visibility")
}

func matrix(name string) (map[string][]string, error) {
	lines, err := section("admin", name)
	if err != nil {
		return nil, err
	}
	roles := map[string][]string{}
	for _, line := range lines {
		m := matrixLine.FindStringSubmatch(line)
		if m == nil {
			return nil, fmt.Errorf("admin.yaml: %s: cannot read %q", name, line)
		}
		if _, twice := roles[m[1]]; twice {
			return nil, fmt.Errorf("admin.yaml: %s: %s appears twice", name, m[1])
		}
		roles[m[1]] = strings.Split(m[2], ", ")
	}
	return roles, nil
}

// section returns the lines below a key of the top level, without empty lines and comments.
func section(surface, key string) ([]string, error) {
	document, err := files.ReadFile(surface + ".yaml")
	if err != nil {
		return nil, fmt.Errorf("read the contract: %w", err)
	}
	var lines []string
	inside, found := false, false
	for line := range strings.Lines(string(document)) {
		line = strings.TrimRight(line, "\r\n")
		switch trimmed := strings.TrimSpace(line); {
		case trimmed == "" || trimmed[0] == '#':
		case line[0] != ' ':
			inside = line == key+":"
			found = found || inside
		case inside:
			lines = append(lines, line)
		}
	}
	if !found {
		return nil, fmt.Errorf("%s.yaml has no %s", surface, key)
	}
	return lines, nil
}
