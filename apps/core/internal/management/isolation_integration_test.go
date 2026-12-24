//go:build integration

package management

import (
	"strings"
	"testing"

	"github.com/rtlbd/bdrouter/apps/core/api/openapi"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
)

// Exit criterion 1 of Phase 3: for every endpoint that takes an organization, a user of another
// organization is refused. The endpoints come from the contract, and both users have logged in. A
// new endpoint fails here until it has a request below.
func TestNoOrganizationPathServesAnotherUser(t *testing.T) {
	documented, err := openapi.Operations("management")
	if err != nil {
		t.Fatal(err)
	}
	// Requests that succeed for the owner, so that nothing but the organization refuses them.
	again := `"current_password": "` + authPassword + `"`
	bodies := map[string]string{
		"getOrganization":            "",
		"updateOrganization":         `{"name": "changed"}`,
		"getNotificationSettings":    "",
		"updateNotificationSettings": `{"low_balance_enabled": false}`,
		"listApiKeys":                "",
		"createApiKey":               `{"name": "another", ` + again + `}`,
		"getApiKey":                  "",
		"updateApiKey":               `{"name": "changed", "rpm_limit": null, ` + again + `}`,
		"revokeApiKey":               "",
		"rotateApiKey":               `{` + again + `}`,
	}

	e := newAuthEnv(t)
	victim, thief := e.browser(), e.browser()
	victim.signUp()
	thief.signUp()
	orgOf := func(b *browser) string {
		return b.expect("GET", "/orgs", "", 200, "")["data"].([]any)[0].(map[string]any)["id"].(string)
	}
	newKey := func(b *browser, org string) string {
		return b.expect("POST", "/orgs/"+org+"/api-keys", `{"name": "victims-key", "rpm_limit": 5, `+again+`}`, 201, "")["id"].(string)
	}
	victims, thiefs := orgOf(victim), orgOf(thief)
	key := newKey(victim, victims)
	victim.expect("PATCH", "/orgs/"+victims, `{"name": "victims-name", "billing_email": "victims-address@example.invalid"}`, 200, "")

	// What a request could change, or leave behind.
	state := func() string {
		var text string
		if err := e.owner.QueryRow(t.Context(), `SELECT concat_ws(E'\n',
			(SELECT string_agg(o::text, E'\n' ORDER BY id) FROM organizations o),
			(SELECT string_agg(m::text, E'\n' ORDER BY org_id) FROM organization_members m),
			(SELECT string_agg(n::text, E'\n' ORDER BY org_id) FROM org_notification_settings n),
			(SELECT string_agg(l::text, E'\n' ORDER BY org_id) FROM org_limits l),
			(SELECT string_agg(k::text, E'\n' ORDER BY id) FROM api_keys k),
			(SELECT string_agg(i::text, E'\n' ORDER BY scope, key) FROM idempotency_keys i),
			(SELECT string_agg(a::text, E'\n' ORDER BY seq) FROM audit_logs a))`).Scan(&text); err != nil {
			t.Fatal(err)
		}
		return text
	}

	scoped := 0
	for _, o := range documented {
		if !strings.Contains(o.Path, "org_id") && !o.OrgScoped {
			continue
		}
		scoped++
		body, known := bodies[o.ID]
		if !known {
			t.Errorf("%s has no request in this test", o)
			continue
		}
		path := func(org, key string) string {
			p := strings.NewReplacer("{org_id}", org, "{key_id}", key).Replace(strings.TrimPrefix(o.Path, "/api/v1"))
			if strings.Contains(p, "{") {
				t.Fatalf("%s: this test does not know every id of the path", o)
			}
			return p
		}
		t.Run(o.ID, func(t *testing.T) {
			before := state()
			targets := map[string]string{"the organization of the victim": path(victims, key)}
			if strings.Contains(o.Path, "{key_id}") {
				targets["the key of the victim in the own organization"] = path(thiefs, key)
			}
			thief.key = ""
			if o.Idempotency != "" {
				thief.key = "dev-only-" + ids.New().String()
			}
			nowhere := thief.send(o.Method, path(ids.New().String(), ids.New().String()), body)
			for name, target := range targets {
				got := thief.send(o.Method, target, body)
				if got.Code != 404 || !strings.Contains(got.Body.String(), `"code":"not_found"`) {
					t.Errorf("%s: %d %s", name, got.Code, got.Body)
				}
				// Not even that it exists.
				if got.Body.String() != nowhere.Body.String() || names(toObject(got.Header())) != names(toObject(nowhere.Header())) {
					t.Errorf("%s: %s\nand where nothing is: %s", name, got.Body, nowhere.Body)
				}
			}
			if after := state(); after != before {
				t.Errorf("the refused requests changed\n%s\nto\n%s", before, after)
			}
		})
	}
	if scoped != len(bodies) {
		t.Errorf("%d endpoints take an organization, %d have a request", scoped, len(bodies))
	}

	// The lists that take no organization show the own one alone.
	for _, list := range []string{"/orgs", "/me"} {
		if text := thief.send("GET", list, "").Body.String(); !strings.Contains(text, thiefs) || strings.Contains(text, victims) || strings.Contains(text, "victims-") {
			t.Errorf("%s: %s", list, text)
		}
	}

	// The control: with the session of the owner every one of these requests works.
	for _, o := range documented {
		if body, known := bodies[o.ID]; known {
			path := strings.NewReplacer("{org_id}", victims, "{key_id}", newKey(victim, victims)).Replace(strings.TrimPrefix(o.Path, "/api/v1"))
			if w := victim.send(o.Method, path, body); w.Code >= 300 {
				t.Errorf("%s for the owner: %d %s", o, w.Code, w.Body)
			}
		}
	}
}
