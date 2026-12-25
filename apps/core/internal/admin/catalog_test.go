//go:build integration

package admin

import (
	"encoding/json"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/rtlbd/bdrouter/apps/core/internal/catalog"
	"github.com/rtlbd/bdrouter/apps/core/internal/catalog/catalogtest"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
	"github.com/rtlbd/bdrouter/apps/core/internal/staff"
)

// requiredBy returns the fields that a schema of the contract requires, sorted.
func requiredBy(t *testing.T, schema string) []string {
	t.Helper()
	contract, err := os.ReadFile("../../api/openapi/admin.yaml")
	if err != nil {
		t.Fatal(err)
	}
	found := regexp.MustCompile(`\n    ` + schema + `:\n      type: object\n(?:      description:.*\n)?      required:((?: \[[^\]]*\]|(?:\n        - \w+)+))`).FindStringSubmatch(string(contract))
	if found == nil {
		t.Fatalf("the contract has no schema %s", schema)
	}
	fields := regexp.MustCompile(`\w+`).FindAllString(found[1], -1)
	slices.Sort(fields)
	return fields
}

// wantSchema checks that an answer has exactly the fields of the contract.
func (b *browser) wantSchema(got answered, status int, schema string, more ...string) map[string]any {
	b.Helper()
	b.want(got, status, "")
	var object map[string]any
	if err := json.Unmarshal([]byte(got.body), &object); err != nil {
		b.Fatalf("%s: %v", got.body, err)
	}
	want := append(requiredBy(b.T, schema), more...)
	slices.Sort(want)
	if fields := slices.Sorted(maps.Keys(object)); !slices.Equal(fields, want) {
		b.Errorf("%s has %v, want %v", schema, fields, want)
	}
	return object
}

// The whole way of a model through the API, from a provider to an active model with a price.
func TestStaffPutAModelIntoTheCatalog(t *testing.T) {
	s := setup(t)
	b := s.person(staff.Catalog)
	// create sends a request twice with one key: the second gets the stored answer, and nothing is made.
	create := func(path, schema string, body map[string]any) string {
		t.Helper()
		b.key = "key-of-" + schema
		first := b.do("POST", path, body)
		made := b.wantSchema(first, 201, schema)
		b.key = "key-of-" + schema
		second := b.do("POST", path, body)
		var again map[string]any
		second.into(t, &again)
		if second.status != 201 || again["id"] != made["id"] {
			t.Errorf("the repetition: %d %s", second.status, second.body)
		}
		other := maps.Clone(body)
		other["unknown"] = 1
		b.want(b.do("POST", path, other), 422, "validation_failed")
		id, _ := made["id"].(string)
		return id
	}
	providerBody := map[string]any{"slug": "example", "display_name": "Example", "gateway_provider_name": "example", "kind": "custom"}
	provider := create("/providers", "Provider", providerBody)
	b.want(b.do("POST", "/providers", providerBody), 409, "conflict")
	b.key = "key-of-Provider"
	providerBody["slug"] = "another"
	b.want(b.do("POST", "/providers", providerBody), 409, "idempotency_key_reused")
	providerModel := create("/provider-models", "ProviderModel", map[string]any{
		"provider_id": provider, "upstream_model_id": "example-1", "modality": "chat", "context_window": nil, "max_output_tokens": 4096, "default_output_cap": 1024,
		"capabilities": map[string]any{"streaming": true},
	})
	model := create("/models", "Model", map[string]any{"slug": "example/one", "display_name": "One", "modality": "chat", "visibility": "public"})
	route := create("/routes", "Route", map[string]any{"model_id": model, "provider_model_id": providerModel})

	// What never changes is no field of a change, and there is no field for a key of a provider.
	for path, field := range map[string]string{
		"/providers/" + provider: "gateway_provider_name", "/provider-models/" + providerModel: "upstream_model_id", "/models/" + model: "slug", "/routes/" + route: "provider_model_id",
	} {
		for _, name := range []string{field, "id", "last_probe_status", "api_key"} {
			b.want(b.do("PATCH", path, map[string]any{name: "x"}), 422, "validation_failed")
		}
	}

	refusal := b.do("PATCH", "/routes/"+route, map[string]any{"status": "active"})
	b.want(refusal, 409, "activation_rule_not_met")
	if !strings.Contains(refusal.body, `"unmet":["usage_not_verified","cap_not_verified","route_not_probed"]`) {
		t.Errorf("the refusal: %s", refusal.body)
	}
	const why = "The evidence is in a test."
	b.want(b.do("PATCH", "/provider-models/"+providerModel, map[string]any{"cap_verified": true}), 422, "validation_failed")
	b.want(b.do("PATCH", "/provider-models/"+providerModel, map[string]any{"cap_verified": true, "status": "active", "reason": why}), 422, "validation_failed")
	b.want(b.do("PATCH", "/provider-models/"+providerModel, map[string]any{"cap_verified": true, "reason": why}), 422, "validation_failed")
	read := b.wantSchema(b.do("GET", "/provider-models/"+providerModel, nil), 200, "ProviderModel")["updated_at"]
	verified := b.wantSchema(b.do("PATCH", "/provider-models/"+providerModel, map[string]any{"cap_verified": true, "seen_updated_at": read, "reason": why}), 200, "ProviderModel", "stopped_routes")
	b.want(b.do("PATCH", "/provider-models/"+providerModel, map[string]any{"usage_reliability": "verified", "seen_updated_at": read, "reason": why}), 409, "conflict")
	b.wantSchema(b.do("PATCH", "/provider-models/"+providerModel, map[string]any{"usage_reliability": "verified", "seen_updated_at": verified["updated_at"], "reason": why}), 200, "ProviderModel", "stopped_routes")
	probed := b.wantSchema(b.do("POST", "/routes/"+route+"/probe", nil), 202, "Route")
	probe, _ := probed["probe"].(map[string]any)
	if fields := slices.Sorted(maps.Keys(probe)); !slices.Equal(fields, requiredBy(t, "Probe")) || probe["status"] != "queued" {
		t.Errorf("the probe: %v", probe)
	}
	b.wantSchema(b.do("POST", "/routes/"+route+"/probe", nil), 202, "Route")
	s.exec("UPDATE route_probes SET status = 'running', attempt_id = id, locked_until = now()")
	s.exec("SELECT finish_route_probe(id, attempt_id, now(), NULL) FROM route_probes")
	b.want(b.do("PATCH", "/models/"+model, map[string]any{"status": "active"}), 409, "activation_rule_not_met")
	started := b.wantSchema(b.do("PATCH", "/routes/"+route, map[string]any{"status": "active"}), 200, "Route")
	if unmet, _ := started["unmet"].([]any); started["unmet"] == nil || len(unmet) != 0 {
		t.Errorf("unmet: %v", started["unmet"])
	}
	b.wantSchema(b.do("PATCH", "/models/"+model, map[string]any{"status": "active", "description": nil}), 200, "Model")
	b.wantSchema(b.do("GET", "/providers/"+provider, nil), 200, "Provider")
	b.wantSchema(b.do("GET", "/provider-models/"+providerModel, nil), 200, "ProviderModel")
	b.wantSchema(b.do("GET", "/routes/"+route, nil), 200, "Route")

	detail := b.wantSchema(b.do("GET", "/models/"+model, nil), 200, "Model", "routes", "price", "unmet")
	if routes, _ := detail["routes"].([]any); len(routes) != 1 || detail["price"] != nil || detail["unmet"] == nil {
		t.Errorf("got %v", detail)
	}
	catalogtest.Priced(t, s.owner, catalogtest.Model{ID: uuid.MustParse(model), ProviderModelID: uuid.MustParse(providerModel), Slug: "example/one"}, "0.4", "0.5")
	detail = b.wantSchema(b.do("GET", "/models/"+model, nil), 200, "Model", "routes", "price", "unmet")
	if price, _ := detail["price"].(map[string]any); price["input_usd_per_mtok"] != "0.5" || !slices.Equal(slices.Sorted(maps.Keys(price)), requiredBy(t, "ModelPrice")) {
		t.Errorf("the price: %v", detail["price"])
	}

	stopping := b.do("PATCH", "/providers/"+provider, map[string]any{"status": "disabled"})
	b.wantSchema(stopping, 200, "Provider", "stopped_routes")
	if !strings.Contains(stopping.body, `"stopped_routes":["`+route+`"]`) {
		t.Errorf("the provider: %s", stopping.body)
	}

	// Exactly one audit row for each write, none for a repetition, a refusal or a read.
	want := `{"model.created": 1, "model.updated": 1, "provider.created": 1, "provider.updated": 1, "model_route.created": 1, "model_route.updated": 1, ` +
		`"provider_model.created": 1, "provider_model.updated": 2, "model_route.probe_requested": 1}`
	if got := s.one(`SELECT jsonb_object_agg(action, n) FROM (SELECT action, count(*) AS n FROM audit_logs
		WHERE action ~ '^(provider|model)' AND actor_type = 'staff' GROUP BY action) x`); got != want {
		t.Errorf("audit rows:\n%s, want\n%s", got, want)
	}
	if got := s.one("SELECT concat((SELECT count(*) FROM providers), (SELECT count(*) FROM provider_models), (SELECT count(*) FROM models), (SELECT count(*) FROM model_routes), (SELECT count(*) FROM route_probes))"); got != "11111" {
		t.Errorf("rows: %s", got)
	}
}

func TestReadingTheCatalog(t *testing.T) {
	s := setup(t)
	m := catalogtest.Servable(t, s.owner, "one", catalog.Capabilities{Streaming: true})
	b := s.person(staff.Readonly)
	for path, want := range map[string]int{
		"/providers": 1, "/providers?status=active": 1, "/providers?status=disabled": 0,
		"/provider-models": 1, "/provider-models?provider_id=" + m.ProviderID.String(): 1, "/provider-models?provider_id=" + m.ID.String(): 0, "/provider-models?modality=embedding": 0, "/provider-models?status=active": 1,
		"/models": 1, "/models?status=draft": 0, "/models?modality=chat&visibility=public": 1, "/models?visibility=private": 0,
		"/routes": 1, "/routes?model_id=" + m.ID.String(): 1, "/routes?provider_model_id=" + m.ID.String(): 0, "/routes?status=active": 1, "/routes?status=disabled": 0,
	} {
		var list struct {
			Data       []map[string]any `json:"data"`
			NextCursor *string          `json:"next_cursor"`
		}
		b.do("GET", path, nil).into(t, &list)
		if len(list.Data) != want || list.Data == nil || list.NextCursor != nil {
			t.Errorf("%s: %+v", path, list)
		}
	}
	for _, path := range []string{
		"/providers?status=gone", "/provider-models?provider_id=x", "/provider-models?modality=image", "/provider-models?status=draft", "/models?status=x", "/models?visibility=x",
		"/routes?model_id=x", "/routes?status=x", "/routes?limit=0", "/models?cursor=x",
	} {
		b.want(b.do("GET", path, nil), 422, "validation_failed")
	}
	for _, path := range []string{"/providers/", "/provider-models/", "/models/", "/routes/"} {
		b.want(b.do("GET", path+ids.New().String(), nil), 404, "not_found")
		b.want(b.do("GET", path+"x", nil), 404, "not_found")
	}
	editor := s.person(staff.Catalog)
	for path, body := range map[string]map[string]string{
		"/providers/": {"status": "disabled"}, "/provider-models/": {"status": "disabled", "reason": "there is no such row"}, "/models/": {"status": "disabled"}, "/routes/": {"status": "disabled"},
	} {
		b.want(b.do("PATCH", path+ids.New().String(), body), 403, "forbidden")
		editor.want(editor.do("PATCH", path+ids.New().String(), body), 404, "not_found")
		editor.want(editor.do("PATCH", path+"x", body), 404, "not_found")
	}
	editor.want(editor.do("POST", "/routes/"+ids.New().String()+"/probe", nil), 404, "not_found")
	b.want(b.do("POST", "/routes/"+m.RouteID.String()+"/probe", nil), 403, "forbidden")

	s.exec(`INSERT INTO route_probes (id, route_id, requested_by, status, finished_at)
		SELECT gen_random_uuid(), $1, (SELECT id FROM staff_users LIMIT 1), 'passed', now() FROM generate_series(1, 60)`, m.RouteID)
	editor.want(editor.do("POST", "/routes/"+m.RouteID.String()+"/probe", nil), 429, "rate_limited")
}
