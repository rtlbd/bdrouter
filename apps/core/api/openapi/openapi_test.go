package openapi

import (
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func operationsOf(t *testing.T, surface string) []Operation {
	t.Helper()
	operations, err := Operations(surface)
	if err != nil {
		t.Fatal(err)
	}
	if len(operations) == 0 {
		t.Fatalf("%s.yaml has no operation", surface)
	}
	return operations
}

// text returns the lines of one operation, so that a rule can look at more than the extensions.
func text(t *testing.T, surface string, o Operation) string {
	t.Helper()
	lines, err := section(surface, "paths")
	if err != nil {
		t.Fatal(err)
	}
	path, method := "", ""
	var found strings.Builder
	for _, line := range lines {
		if m := pathLine.FindStringSubmatch(line); m != nil {
			path, method = m[1], ""
		} else if m := methodLine.FindStringSubmatch(line); m != nil {
			method = strings.ToUpper(m[1])
		} else if path == o.Path && method == o.Method {
			found.WriteString(line + "\n")
		}
	}
	return found.String()
}

// TestSessionSurfaces checks the rules that hold for every operation of the two APIs with a
// session. An operation that breaks one would be missed by a test derived from the extensions.
func TestSessionSurfaces(t *testing.T) {
	const (
		noSecurity = "      security: []\n"
		withCSRF   = "      security:\n        - session: []\n          csrf: []\n"
		readOnly   = "      security:\n        - session: []\n      "
		optional   = "      security:\n        - {}\n        - session: []\n          csrf: []\n"
		keyHeader  = `"#/components/parameters/IdempotencyKey"`
	)
	for surface, prefix := range map[string]string{"management": "/api/v1/", "admin": "/admin/v1/"} {
		ids := map[string]bool{}
		for _, o := range operationsOf(t, surface) {
			t.Run(surface+" "+o.String(), func(t *testing.T) {
				body := text(t, surface, o)
				if !strings.HasPrefix(o.Path, prefix) {
					t.Errorf("the path does not begin with %s", prefix)
				}
				if o.ID == "" || ids[o.ID] {
					t.Errorf("operationId %q is empty or not unique", o.ID)
				}
				ids[o.ID] = true

				write := o.Method != "GET"
				security := ""
				switch o.Session {
				case SessionNone:
					security = noSecurity
				case SessionOptional:
					security = optional
				case SessionPending, SessionAny, SessionFull:
					security = readOnly
					if write {
						security = withCSRF
					}
				default:
					t.Fatalf("unknown session %q", o.Session)
				}
				if !strings.Contains(body, security) {
					t.Errorf("the security of a session %q must be %q", o.Session, security)
				}
				if write && !strings.Contains(body, "`csrf_failed`") {
					t.Error("a write must document csrf_failed")
				}
				if o.Session == SessionFull && !strings.Contains(body, "`mfa_required`") {
					t.Error("an operation with a full session must document mfa_required")
				}
				if o.Session != SessionNone && o.Session != SessionOptional && !strings.Contains(body, "`unauthenticated`") {
					t.Error("an operation with a session must document unauthenticated")
				}
				if strings.Contains(o.Path, "{") && !strings.Contains(body, "`not_found`") {
					t.Error("a path with an id must document not_found")
				}
				if strings.Contains(body, "requestBody:") && !strings.Contains(body, "`validation_failed`") {
					t.Error("an operation with a body must document validation_failed")
				}
				if !strings.Contains(body, "        default:\n") {
					t.Error("there is no default answer")
				}

				switch o.Idempotency {
				case "", IdempotencyStored, IdempotencyResourceOnly:
				default:
					t.Errorf("unknown idempotency %q", o.Idempotency)
				}
				if strings.Contains(body, keyHeader) != (o.Idempotency != "") {
					t.Error("the parameter Idempotency-Key and x-bdrouter-idempotency belong together")
				}
				if o.Idempotency != "" && !strings.Contains(body, "`idempotency_key_reused`") {
					t.Error("the conflicts of Idempotency-Key are not documented")
				}
				// Exit criterion 3: a repetition never stores or shows the secret again.
				if o.SecretBearing != (o.Idempotency == IdempotencyResourceOnly) {
					t.Error("an operation is secret-bearing exactly when a repetition gets the resource only")
				}
				if o.SecretBearing != strings.Contains(body, "`idempotency_replay`") {
					t.Error("idempotency_replay is documented exactly for the secret-bearing operations")
				}
			})
		}
	}
}

// TestSecretsAreMarked looks at the answers themselves, because an unmarked secret would
// escape the test of exit criterion 3.
func TestSecretsAreMarked(t *testing.T) {
	secrets := map[string][]string{
		"management": {"ApiKeyWithSecret", "TotpEnrollment", "RecoveryCodes"},
		"admin":      {"StaffUserWithPassword", "TotpEnrollment", "RecoveryCodes"},
	}
	// The names of response fields that hold a secret. Request fields are in schemas that end in
	// Request, and the names of the credentials that a caller presents are not in the list.
	field := regexp.MustCompile(`^ +(key|secret|otpauth_uri|recovery_codes|initial_password|[a-z_]*token|[a-z_]*hash):$`)
	harmless := []string{
		"AuditLog.prev_hash", "AuditLog.row_hash", // the audit chain, published on purpose
		"SystemSetting.key", // the name of a setting
	}
	for surface, schemas := range secrets {
		for _, o := range operationsOf(t, surface) {
			body := text(t, surface, o)
			shows := slices.ContainsFunc(schemas, func(schema string) bool {
				return strings.Contains(body, `"#/components/schemas/`+schema+`"`)
			})
			if shows != o.SecretBearing {
				t.Errorf("%s %s: shows a secret: %t, marked as secret-bearing: %t", surface, o, shows, o.SecretBearing)
			}
		}
		lines, err := section(surface, "components")
		if err != nil {
			t.Fatal(err)
		}
		schema := ""
		for _, line := range lines {
			if name, ok := strings.CutPrefix(line, "    "); ok && name[0] != ' ' {
				schema = strings.TrimSuffix(name, ":")
			}
			m := field.FindStringSubmatch(line)
			if m == nil || strings.HasSuffix(schema, "Request") || slices.Contains(harmless, schema+"."+m[1]) {
				continue
			}
			if !slices.Contains(schemas, schema) {
				t.Errorf("%s: the schema %s has a field %s, which looks like a secret", surface, schema, m[1])
			}
		}
	}
}

// TestOrgScope covers exit criterion 1: no path with an organization goes unmarked.
func TestOrgScope(t *testing.T) {
	scoped := 0
	for _, o := range operationsOf(t, "management") {
		if named := strings.Contains(o.Path, "{org_id}"); named != o.OrgScoped {
			t.Errorf("%s: names an organization: %t, marked as scoped: %t", o, named, o.OrgScoped)
		}
		// The organization is always in the path, never in the query or the body.
		if o.OrgScoped {
			scoped++
			if o.Session != SessionFull {
				t.Errorf("%s: needs a full session, not %q", o, o.Session)
			}
		}
		if o.Permission != "" {
			t.Errorf("%s: permissions belong to the Admin API", o)
		}
	}
	if scoped == 0 {
		t.Error("no operation is scoped to an organization")
	}
	for _, o := range operationsOf(t, "admin") {
		if o.OrgScoped {
			t.Errorf("%s: staff do not belong to an organization", o)
		}
	}
}

// TestStaffMatrix covers exit criterion 2: every operation names a permission, and the matrix
// is the one of SECURITY.md section 5.4.
func TestStaffMatrix(t *testing.T) {
	roles := []string{"owner", "finance", "support", "catalog", "readonly"}
	all := roles
	want := map[string][]string{
		"staff.manage":       {"owner"},
		"orgs.view":          all,
		"orgs.suspend":       {"owner", "support"},
		"org_limits.request": {"owner", "support"},
		"org_limits.approve": {"owner", "support"},
		"users.view":         all,
		"users.disable":      {"owner", "support"},
		"wallets.view":       {"owner", "finance", "support", "readonly"},
		"approvals.view":     all,
		"requests.view":      all,
		"audit.view":         {"owner", "finance", "readonly"},
		"catalog.view":       all,
		"catalog.edit":       {"owner", "catalog"},
		"routes.probe":       {"owner", "catalog"},
		"prices.view":        all,
		"prices.request":     {"owner", "finance", "catalog"},
		"prices.approve":     {"owner", "finance"},
		"settings.view":      {"owner", "readonly"},
		"settings.edit":      {"owner"},
		"settings.approve":   {"owner", "finance"},
		"gateway.view":       all,
		"approvals.decide":   {"owner", "finance", "support"},
		"approvals.withdraw": {"owner", "finance", "support", "catalog"},
	}
	got, err := Permissions()
	if err != nil {
		t.Fatal(err)
	}
	if !maps.EqualFunc(got, want, slices.Equal) {
		t.Errorf("the matrix is %v, want %v", got, want)
	}

	used := map[string]bool{}
	for _, o := range operationsOf(t, "admin") {
		if (o.Permission != "") != (o.Session == SessionFull) {
			t.Errorf("%s: session %q with permission %q", o, o.Session, o.Permission)
		}
		if o.Permission == "" || o.Permission == PermissionSelf {
			continue
		}
		used[o.Permission] = true
		if got[o.Permission] == nil {
			t.Errorf("%s: the matrix has no permission %q", o, o.Permission)
		}
		if !strings.Contains(text(t, "admin", o), "`forbidden`") {
			t.Errorf("%s: forbidden is not documented", o)
		}
	}
	// The decision routes serve every kind of approval request. These permissions are asked for only
	// by the kind; whoever has one also needs the permission of the route.
	ofKinds := []string{"org_limits.approve", "settings.approve"}
	for permission := range got {
		if used[permission] == slices.Contains(ofKinds, permission) {
			t.Errorf("the permission %s: an operation needs it: %t", permission, used[permission])
		}
	}
	for route, permissions := range map[string][]string{
		"approvals.decide":   {"org_limits.approve", "prices.approve", "settings.approve"},
		"approvals.withdraw": {"org_limits.request", "prices.request", "settings.edit"},
	} {
		for _, permission := range permissions {
			for _, role := range got[permission] {
				if !slices.Contains(got[route], role) {
					t.Errorf("%s has %s and cannot use it without %s", role, permission, route)
				}
			}
		}
	}
	if enum := enumOf(t, "admin", "Permission"); !slices.Equal(enum, slices.Sorted(maps.Keys(got))) {
		t.Errorf("the schema Permission lists %v", enum)
	}
	if enum := enumOf(t, "admin", "StaffRole"); !slices.Equal(enum, slices.Sorted(slices.Values(roles))) {
		t.Errorf("the schema StaffRole lists %v", enum)
	}

	visible, err := ApprovalVisibility()
	if err != nil {
		t.Fatal(err)
	}
	if enum := enumOf(t, "admin", "ApprovalKind"); !slices.Equal(enum, slices.Sorted(maps.Keys(visible))) {
		t.Errorf("the schema ApprovalKind lists %v", enum)
	}
	if who := visible["setting_change"]; !slices.Equal(who, []string{"owner", "finance", "readonly"}) {
		t.Errorf("setting_change is visible to %v", who)
	}
	for kind, who := range visible {
		for _, role := range who {
			if !slices.Contains(roles, role) {
				t.Errorf("the kind %s is visible to an unknown role %q", kind, role)
			}
		}
	}
}

// enumOf returns the sorted values of a schema that is an enumeration.
func enumOf(t *testing.T, surface, schema string) []string {
	t.Helper()
	lines, err := section(surface, "components")
	if err != nil {
		t.Fatal(err)
	}
	var values []string
	inside := false
	for _, line := range lines {
		if !strings.HasPrefix(line, "     ") {
			inside = line == "    "+schema+":"
			continue
		}
		if !inside {
			continue
		}
		if list, ok := strings.CutPrefix(line, "      enum: ["); ok {
			values = strings.Split(strings.TrimSuffix(list, "]"), ", ")
		} else if value, ok := strings.CutPrefix(line, "        - "); ok {
			values = append(values, value)
		}
	}
	if values == nil {
		t.Fatalf("%s.yaml has no enumeration %s", surface, schema)
	}
	return slices.Sorted(slices.Values(values))
}

// TestRequestsRejectUnknownFields checks that every request body is a closed schema.
func TestRequestsRejectUnknownFields(t *testing.T) {
	request := regexp.MustCompile(`requestBody:\n(?: {8,}.*\n)*? +\$ref: "#/components/schemas/(\w+)"`)
	for _, surface := range []string{"management", "admin"} {
		components, err := section(surface, "components")
		if err != nil {
			t.Fatal(err)
		}
		document := strings.Join(components, "\n")
		for _, o := range operationsOf(t, surface) {
			body := text(t, surface, o)
			m := request.FindStringSubmatch(body)
			if m == nil {
				if strings.Contains(body, "requestBody:") {
					t.Errorf("%s %s: the body has no schema of its own", surface, o)
				}
				continue
			}
			_, schema, found := strings.Cut(document, "\n    "+m[1]+":\n")
			if end := regexp.MustCompile(`(?m)^ {0,4}\S`).FindStringIndex(schema); end != nil {
				schema = schema[:end[0]]
			}
			if !found || !strings.Contains(schema, "\n      additionalProperties: false\n") {
				t.Errorf("%s %s: the schema %s accepts unknown fields", surface, o, m[1])
			}
		}
	}
}

// TestSharedPartsAreEqual keeps the parts equal that both session surfaces have in common.
func TestSharedPartsAreEqual(t *testing.T) {
	part := func(surface, from, to string) string {
		lines, err := section(surface, "components")
		if err != nil {
			t.Fatal(err)
		}
		document := strings.Join(lines, "\n") + "\n"
		_, rest, ok := strings.Cut(document, from)
		if !ok {
			t.Fatalf("%s.yaml has no %q", surface, from)
		}
		if to != "" {
			rest, _, _ = strings.Cut(rest, to)
		}
		return rest
	}
	for name, span := range map[string][2]string{
		"parameters":       {"\n  parameters:\n", "\n    OrgId:\n"},
		"headers":          {"\n  headers:\n", "\n  schemas:\n"},
		"responses":        {"\n  responses:\n", ""},
		"Reauthentication": {"\n    Reauthentication:\n", "\n    TotpEnrollment:\n"},
		"Session":          {"\n    Session:\n", "\n    SessionList:\n"},
	} {
		management, admin := part("management", span[0], span[1]), part("admin", span[0], span[1])
		if name == "parameters" { // the time range exists only in the Admin API
			admin, _, _ = strings.Cut(admin, "\n    From:\n")
		}
		if name == "headers" { // only the public catalog can be cached
			management, _, _ = strings.Cut(management, "\n    ETag:\n")
		}
		if management != admin {
			t.Errorf("%s differ between management.yaml and admin.yaml", name)
		}
	}
}

func TestReferencesResolve(t *testing.T) {
	reference := regexp.MustCompile(`"#/components/(\w+)/(\w+)"`)
	for _, surface := range []string{"inference", "management", "admin"} {
		document, err := files.ReadFile(surface + ".yaml")
		if err != nil {
			t.Fatal(err)
		}
		components, err := section(surface, "components")
		if err != nil {
			t.Fatal(err)
		}
		defined, group := map[string]bool{}, ""
		for _, line := range components {
			switch name := strings.TrimSuffix(strings.TrimSpace(line), ":"); {
			case strings.HasPrefix(line, "     "):
			case strings.HasPrefix(line, "    "):
				defined[group+"/"+name] = true
			default:
				group = name
			}
		}
		used := map[string]bool{}
		for _, m := range reference.FindAllStringSubmatch(string(document), -1) {
			used[m[1]+"/"+m[2]] = true
			if !defined[m[1]+"/"+m[2]] {
				t.Errorf("%s.yaml refers to %s, which does not exist", surface, m[0])
			}
		}
		for name := range defined {
			if !used[name] && !strings.HasPrefix(name, "securitySchemes/") && surface != "inference" {
				t.Errorf("%s.yaml defines %s, which nothing uses", surface, name)
			}
		}
	}
}
