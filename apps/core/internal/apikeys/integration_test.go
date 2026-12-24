//go:build integration

package apikeys_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/rtlbd/bdrouter/apps/core/internal/apikeys"
	"github.com/rtlbd/bdrouter/apps/core/internal/devseed"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/database"
	"github.com/rtlbd/bdrouter/apps/core/migrations/migrationstest"
)

func TestAuthenticate(t *testing.T) {
	roles := migrationstest.New(t)
	owner := migrationstest.Connect(t, roles.Owner)
	pepper := config.NewSecret(strings.Repeat("dev-only-pepper-", 4))
	key, err := devseed.Run(t.Context(), migrationstest.Connect(t, roles.App), pepper)
	if err != nil {
		t.Fatal(err)
	}
	pool, err := database.OpenPool(t.Context(), roles.App)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	keys := apikeys.Authenticator{Pool: pool, Pepper: pepper}

	p, err := keys.Authenticate(t.Context(), key.Reveal())
	var want apikeys.Principal
	if scan := owner.QueryRow(t.Context(), "SELECT id, org_id FROM api_keys").Scan(&want.KeyID, &want.OrgID); scan != nil || err != nil || p != want {
		t.Fatalf("got %+v, %v; want %+v, %v", p, err, want, scan)
	}

	refused := func(name string, keys apikeys.Authenticator, presented string) {
		t.Helper()
		p, err := keys.Authenticate(t.Context(), presented)
		// The very same error, so that nothing about the cause can reach the caller.
		if err != apikeys.ErrInvalid || p != (apikeys.Principal{}) { //nolint:errorlint // identity is the point
			t.Errorf("%s: got %+v, %v", name, p, err)
		}
	}
	refused("empty", keys, "")
	refused("malformed", keys, key.Reveal()+"x")
	refused("unknown prefix", keys, apikeys.Generate().Reveal())
	refused("wrong pepper", apikeys.Authenticator{Pool: pool, Pepper: config.NewSecret(strings.Repeat("dev-only-another", 4))}, key.Reveal())

	other := apikeys.Generate()
	if _, err := owner.Exec(t.Context(), "UPDATE api_keys SET key_prefix = $1", other.Prefix()); err != nil {
		t.Fatal(err)
	}
	refused("wrong secret", keys, other.Reveal())
	if _, err := owner.Exec(t.Context(), "UPDATE api_keys SET key_prefix = $1", key.Prefix()); err != nil {
		t.Fatal(err)
	}

	for name, change := range map[string][2]string{
		"revoked":              {"UPDATE api_keys SET status = 'revoked', revoked_at = now()", "UPDATE api_keys SET status = 'active'"},
		"expired":              {"UPDATE api_keys SET expires_at = now() - interval '1 second'", "UPDATE api_keys SET expires_at = NULL"},
		"other pepper version": {"UPDATE api_keys SET pepper_version = 2", "UPDATE api_keys SET pepper_version = 1"},
		"no inference scope":   {"UPDATE api_keys SET scopes = '{models.read}'", "UPDATE api_keys SET scopes = '{inference}'"},
		"model restriction":    {"UPDATE api_keys SET allowed_models = '{a}'", "UPDATE api_keys SET allowed_models = NULL"},
		"address restriction":  {"UPDATE api_keys SET allowed_ips = '{192.0.2.0/24}'", "UPDATE api_keys SET allowed_ips = NULL"},
		"organization":         {"UPDATE organizations SET status = 'suspended'", "UPDATE organizations SET status = 'active'"},
	} {
		if _, err := owner.Exec(t.Context(), change[0]); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		refused(name, keys, key.Reveal())
		if _, err := owner.Exec(t.Context(), change[1]); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if _, err := keys.Authenticate(t.Context(), key.Reveal()); err != nil {
		t.Errorf("after every change was undone: %v", err)
	}

	pool.Close()
	if _, err := keys.Authenticate(t.Context(), key.Reveal()); err == nil || errors.Is(err, apikeys.ErrInvalid) {
		t.Errorf("a failing database must not look like an invalid key: %v", err)
	}
}
