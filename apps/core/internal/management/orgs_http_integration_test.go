//go:build integration

package management

import (
	"strings"
	"testing"
)

func TestOrgsThroughTheAPI(t *testing.T) {
	e := newAuthEnv(t)
	b, stranger := e.browser(), e.browser()
	b.signUp()
	stranger.signUp()
	list := b.expect("GET", "/orgs?limit=1", "", 200, "")
	data := list["data"].([]any)
	if cursor, present := list["next_cursor"]; len(data) != 1 || !present || cursor != nil {
		t.Fatalf("list: %v", list)
	}
	org := data[0].(map[string]any)
	if names(org) != "billing_email country created_at id limits name slug status type updated_at" ||
		names(org["limits"]) != "max_concurrent_requests rpm_limit tpm_limit" {
		t.Errorf("organization: %v", org)
	}
	path := "/orgs/" + org["id"].(string)

	changed := b.expect("PATCH", path, `{"name": "B", "country": "BD", "billing_email": "a@example.invalid"}`, 200, "")
	if got := b.expect("GET", path, "", 200, ""); got["name"] != "B" || got["country"] != "BD" || got["updated_at"] != changed["updated_at"] {
		t.Errorf("after the change: %v", got)
	}
	b.expect("PATCH", path, `{"name": null}`, 422, "validation_failed")
	b.expect("PATCH", path, `{"status": "active"}`, 422, "validation_failed") // not a field of the customer
	b.expect("GET", "/orgs?limit=0", "", 422, "validation_failed")

	settings := b.expect("GET", path+"/notification-settings", "", 200, "")
	if names(settings) != "billing_emails low_balance_enabled low_balance_last_sent_at" || settings["low_balance_enabled"] != true {
		t.Errorf("settings: %v", settings)
	}
	settings = b.expect("PATCH", path+"/notification-settings", `{"billing_emails": ["a@example.invalid"]}`, 200, "")
	if len(settings["billing_emails"].([]any)) != 1 {
		t.Errorf("settings: %v", settings)
	}

	// Somebody else finds nothing there and changes nothing.
	before := e.count("SELECT count(*) FROM audit_logs")
	for _, suffix := range []string{"", "/notification-settings"} {
		stranger.expect("GET", path+suffix, "", 404, "not_found")
		stranger.expect("PATCH", path+suffix, "{}", 404, "not_found")
	}
	if e.count("SELECT count(*) FROM audit_logs") != before {
		t.Error("a refused change is in the audit log")
	}
	if got := stranger.expect("GET", "/orgs", "", 200, "")["data"].([]any); len(got) != 1 || strings.Contains(got[0].(map[string]any)["id"].(string), org["id"].(string)) {
		t.Errorf("the organizations of the other user: %v", got)
	}
}
