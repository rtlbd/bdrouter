//go:build integration

package catalog_test

import (
	"bytes"
	"errors"
	"log/slog"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/rtlbd/bdrouter/apps/core/internal/catalog"
	"github.com/rtlbd/bdrouter/apps/core/internal/catalog/catalogtest"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/database"
	"github.com/rtlbd/bdrouter/apps/core/migrations/migrationstest"
)

// Exit criterion 8 of Phase 4: one model for each way of not being listed, beside those that are. The
// triggers would stop the route in most cases. They are off here, so that the query itself is tested.
func TestListed(t *testing.T) {
	roles := migrationstest.New(t)
	owner := migrationstest.Connect(t, roles.Owner)
	pool, err := database.OpenPool(t.Context(), roles.App)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := owner.Exec(t.Context(), sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	const ofModel, ofRoute, ofProviderModel, ofProvider = "models WHERE id = $1", "model_routes WHERE model_id = $1",
		"provider_models WHERE id = (SELECT provider_model_id FROM model_routes WHERE model_id = $1)",
		"providers WHERE id = (SELECT provider_id FROM provider_models JOIN model_routes r ON provider_model_id = provider_models.id WHERE model_id = $1)"
	hidden := map[string]string{ // what is wrong, as "<assignments> <where>"
		"draft":                   "status = 'draft'|" + ofModel,
		"deprecated":              "status = 'deprecated'|" + ofModel,
		"disabled":                "status = 'disabled'|" + ofModel,
		"private":                 "visibility = 'private'|" + ofModel,
		"embedding":               "modality = 'embedding'|" + ofModel,
		"route-disabled":          "status = 'disabled'|" + ofRoute,
		"provider-model-disabled": "status = 'disabled'|" + ofProviderModel,
		"provider-model-modality": "modality = 'embedding'|" + ofProviderModel,
		"cap-not-verified":        "cap_verified = false|" + ofProviderModel,
		"usage-not-verified":      "usage_reliability = 'unverified'|" + ofProviderModel,
		"provider-disabled":       "status = 'disabled'|" + ofProvider,
		"unreadable":              `capabilities = '{"tools": "yes"}'|` + ofProviderModel,
	}
	slugs := []string{"no-route", "profile-disabled", "profile-byok", "z-good", "a/good", "a-z"}
	slugs = append(slugs, slices.Collect(maps.Keys(hidden))...)
	can := catalog.Capabilities{Streaming: true, ReasoningEfforts: []string{"low"}}
	made := map[string]catalogtest.Model{}
	for _, slug := range slugs {
		made[slug] = catalogtest.Servable(t, owner, slug, can)
	}
	for _, table := range []string{"providers", "provider_models", "models", "model_routes"} {
		exec("ALTER TABLE " + table + " DISABLE TRIGGER USER")
	}
	for slug, change := range hidden {
		set, where, _ := strings.Cut(change, "|")
		table, where, _ := strings.Cut(where, " ")
		exec("UPDATE "+table+" SET "+set+" "+where, made[slug].ID)
	}
	exec("DELETE FROM model_routes WHERE model_id = $1", made["no-route"].ID)
	for slug, wrong := range map[string]string{"profile-disabled": "'managed', 'disabled'", "profile-byok": "'byok', 'active'"} {
		exec(`WITH g AS (INSERT INTO gateway_profiles (id, name, purpose, status, gateway_instance, credential_ref)
		      SELECT gen_random_uuid(), '`+slug+`', `+wrong+`, gateway_instance, credential_ref FROM gateway_profiles WHERE name = 'managed-default' RETURNING id)
		      UPDATE model_routes SET gateway_profile_id = g.id FROM g WHERE model_id = $1`, made[slug].ID)
	}
	exec("UPDATE provider_models SET status = 'deprecated', capabilities = '{}', context_window = NULL WHERE id = $1", made["z-good"].ProviderModelID)
	exec("UPDATE models SET description = 'about it', family = 'letters', display_name = 'A' WHERE id = $1", made["a/good"].ID)

	log := &bytes.Buffer{}
	models, err := catalog.Listed(t.Context(), pool, slog.New(slog.NewTextHandler(log, nil)))
	if err != nil {
		t.Fatal(err)
	}
	got := []string{}
	for _, m := range models {
		got = append(got, m.Slug)
	}
	if want := []string{"a-z", "a/good", "z-good"}; !slices.Equal(got, want) {
		t.Fatalf("listed: %v, want %v", got, want)
	}
	if strings.Count(log.String(), "\n") != 1 || !strings.Contains(log.String(), "model=unreadable") {
		t.Errorf("log: %s", log)
	}
	text, window := func(s string) *string { return &s }, int64(128000)
	first, last := made["a/good"], made["z-good"]
	want := []catalog.ListedModel{{
		ID: first.ID, ProviderModelID: first.ProviderModelID, Slug: "a/good", DisplayName: "A", Description: text("about it"), Family: text("letters"),
		ProviderSlug: first.Provider(), ProviderName: first.Provider(), ContextWindow: &window, MaxOutputTokens: 4096, DefaultOutputCap: 1024,
		Capabilities: can, CreatedAt: models[1].CreatedAt,
	}, {
		ID: last.ID, ProviderModelID: last.ProviderModelID, Slug: "z-good", DisplayName: "z-good",
		ProviderSlug: last.Provider(), ProviderName: last.Provider(), MaxOutputTokens: 4096, DefaultOutputCap: 1024, CreatedAt: models[2].CreatedAt,
	}}
	if !reflect.DeepEqual(models[1:], want) || models[1].CreatedAt.IsZero() {
		t.Errorf("got  %+v\nwant %+v", models[1:], want)
	}

	// The list and the chat agree. Only a deprecated model still serves although nobody lists it.
	for slug := range made {
		_, err := catalog.Catalog{Pool: pool}.ChatRoute(t.Context(), slug)
		if served := err == nil; served != (slices.Contains(got, slug) || slug == "deprecated") {
			t.Errorf("%s: listed %t, chat %v", slug, slices.Contains(got, slug), err)
		}
	}

	// From memory, also when the database refuses.
	l := catalog.NewListing(pool, slog.New(slog.DiscardHandler))
	if again, err := l.Models(t.Context()); err != nil || !reflect.DeepEqual(again, models) {
		t.Errorf("got %+v, %v", again, err)
	}
	exec("REVOKE SELECT ON models FROM bdrouter_app")
	if again, err := l.Models(t.Context()); err != nil || len(again) != 3 {
		t.Errorf("got %+v, %v", again, err)
	}
	if again, err := catalog.NewListing(pool, slog.New(slog.DiscardHandler)).Models(t.Context()); err == nil || errors.Is(err, catalog.ErrNotFound) {
		t.Errorf("got %+v, %v from a table that cannot be read", again, err)
	}
}
