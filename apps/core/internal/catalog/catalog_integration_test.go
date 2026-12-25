//go:build integration

package catalog_test

import (
	"errors"
	"reflect"
	"testing"

	"github.com/rtlbd/bdrouter/apps/core/internal/aigateway"
	"github.com/rtlbd/bdrouter/apps/core/internal/catalog"
	"github.com/rtlbd/bdrouter/apps/core/internal/catalog/catalogtest"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/database"
	"github.com/rtlbd/bdrouter/apps/core/migrations/migrationstest"
)

// Everything that a model rests on is taken away in turn. The triggers would stop the route; without
// them the query itself must not serve it either.
func TestChatRoute(t *testing.T) {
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
	c := catalog.Catalog{Pool: pool}
	can := catalog.Capabilities{Streaming: true, Vision: true, ImageInputTokens: 7, ReasoningEfforts: []string{"low"}}
	m := catalogtest.Servable(t, owner, "vendor/a-model", can)
	other := catalogtest.Servable(t, owner, "other", catalog.Capabilities{})

	triggers := func(mode string) {
		t.Helper()
		for _, table := range []string{"providers", "provider_models", "gateway_profiles", "models", "model_routes"} {
			exec("ALTER TABLE " + table + " " + mode + " TRIGGER USER")
		}
	}
	served := func() error { _, err := c.ChatRoute(t.Context(), m.Slug); return err }
	got, err := c.ChatRoute(t.Context(), m.Slug)
	if err != nil {
		t.Fatal(err)
	}
	want := catalog.ChatRoute{
		RouteID: m.RouteID, ModelID: m.ID, ModelSlug: m.Slug, ProviderModelID: m.ProviderModelID, GatewayProfileID: got.GatewayProfileID,
		GatewayInstance: got.GatewayInstance, Gateway: aigateway.Route{Profile: "managed-default", Provider: m.Provider(), Model: m.Upstream()},
		MaxOutputTokens: 4096, DefaultOutputCap: 1024, Capabilities: can,
	}
	if !reflect.DeepEqual(got, want) || got.GatewayInstance == "" {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
	if got, err := c.ChatRoute(t.Context(), other.Slug); err != nil || got.RouteID != other.RouteID || !reflect.DeepEqual(got.Capabilities, catalog.Capabilities{}) {
		t.Errorf("got %+v, %v", got, err)
	}
	for _, slug := range []string{"", "nothing", "a\x00", "VENDOR/A-MODEL"} {
		if _, err := c.ChatRoute(t.Context(), slug); !errors.Is(err, catalog.ErrNotFound) {
			t.Errorf("%q: %v", slug, err)
		}
	}

	for name, test := range map[string]struct {
		away, back string
		want       error
	}{
		"route":             {"UPDATE model_routes SET status = 'disabled'", "UPDATE model_routes SET status = 'active'", catalog.ErrNoRoute},
		"provider":          {"UPDATE providers SET status = 'disabled'", "UPDATE providers SET status = 'active'", catalog.ErrNoRoute},
		"provider model":    {"UPDATE provider_models SET status = 'disabled'", "UPDATE provider_models SET status = 'active'", catalog.ErrNoRoute},
		"its use goes on":   {"UPDATE provider_models SET status = 'deprecated'", "UPDATE provider_models SET status = 'active'", nil},
		"cap":               {"UPDATE provider_models SET cap_verified = false", "UPDATE provider_models SET cap_verified = true", catalog.ErrNoRoute},
		"usage":             {"UPDATE provider_models SET usage_reliability = 'unverified'", "UPDATE provider_models SET usage_reliability = 'verified'", catalog.ErrNoRoute},
		"profile":           {"UPDATE gateway_profiles SET status = 'disabled'", "UPDATE gateway_profiles SET status = 'active'", catalog.ErrNoRoute},
		"purpose":           {"UPDATE gateway_profiles SET purpose = 'byok'", "UPDATE gateway_profiles SET purpose = 'managed'", catalog.ErrNoRoute},
		"model":             {"UPDATE models SET status = 'disabled'", "UPDATE models SET status = 'active'", catalog.ErrNotFound},
		"the model goes on": {"UPDATE models SET status = 'deprecated'", "UPDATE models SET status = 'active'", nil},
		"private":           {"UPDATE models SET visibility = 'private'", "UPDATE models SET visibility = 'public'", catalog.ErrNotFound},
	} {
		triggers("DISABLE")
		exec(test.away)
		if err := served(); !errors.Is(err, test.want) || test.want == nil && err != nil {
			t.Errorf("%s: %v, want %v", name, err, test.want)
		}
		exec(test.back)
		triggers("ENABLE")
		if err := served(); err != nil {
			t.Errorf("%s, back again: %v", name, err)
		}
	}
	exec("UPDATE providers SET status = 'disabled' WHERE id = $1", m.ProviderID)
	exec("UPDATE providers SET status = 'active' WHERE id = $1", m.ProviderID)
	if err := served(); !errors.Is(err, catalog.ErrNoRoute) {
		t.Errorf("a route came back by itself: %v", err)
	}

	// The database keeps out other names, and Core the wrong kinds of values: then nothing is served.
	exec(`UPDATE provider_models SET capabilities = '{"tools": "yes"}' WHERE id = $1`, other.ProviderModelID)
	if _, err := c.ChatRoute(t.Context(), other.Slug); err == nil || errors.Is(err, catalog.ErrNoRoute) || errors.Is(err, catalog.ErrNotFound) {
		t.Errorf("capabilities that cannot be read: %v", err)
	}
}
