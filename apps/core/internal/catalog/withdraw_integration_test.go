//go:build integration

package catalog_test

import (
	"errors"
	"testing"

	"github.com/rtlbd/bdrouter/apps/core/internal/catalog"
	"github.com/rtlbd/bdrouter/apps/core/internal/catalog/catalogtest"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/database"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
	"github.com/rtlbd/bdrouter/apps/core/migrations/migrationstest"
)

// The edge and the worker find that a cap does not hold, each with its own role: the model is served no
// more, others are, and the answer says once that something stopped.
func TestWithdrawCap(t *testing.T) {
	roles := migrationstest.New(t)
	owner := migrationstest.Connect(t, roles.Owner)
	other := catalogtest.Servable(t, owner, "other", catalog.Capabilities{})
	for name, c := range map[string]struct {
		role    config.Database
		finding catalog.CapFinding
	}{"edge": {roles.App, catalog.CapNotEnforced}, "worker": {roles.Worker, catalog.OutputAboveCap}} {
		pool, err := database.OpenPool(t.Context(), c.role)
		if err != nil {
			t.Fatal(err)
		}
		defer pool.Close()
		m, served := catalogtest.Servable(t, owner, name, catalog.Capabilities{}), catalog.Catalog{Pool: pool}
		if stopped, err := served.WithdrawCap(t.Context(), m.ProviderModelID, "something else"); err == nil || stopped {
			t.Errorf("%s, another finding: %t, %v", name, stopped, err)
		}
		if _, err := served.ChatRoute(t.Context(), m.Slug); err != nil {
			t.Errorf("%s, before: %v", name, err)
		}
		for _, want := range []bool{true, false} {
			if stopped, err := served.WithdrawCap(t.Context(), m.ProviderModelID, c.finding); err != nil || stopped != want {
				t.Errorf("%s: %t, %v, want %t", name, stopped, err, want)
			}
		}
		if _, err := served.ChatRoute(t.Context(), m.Slug); !errors.Is(err, catalog.ErrNoRoute) {
			t.Errorf("%s, after: %v", name, err)
		}
		if _, err := served.ChatRoute(t.Context(), other.Slug); err != nil {
			t.Errorf("%s, another model: %v", name, err)
		}
		if stopped, err := served.WithdrawCap(t.Context(), ids.New(), c.finding); err != nil || stopped {
			t.Errorf("%s, an unknown provider model: %t, %v", name, stopped, err)
		}
		var found string
		if err := owner.QueryRow(t.Context(), "SELECT string_agg(after ->> 'finding', ',') FROM audit_logs WHERE target_id = $1", m.ProviderModelID.String()).Scan(&found); err != nil || found != string(c.finding) {
			t.Errorf("%s: audit rows with %q, %v", name, found, err)
		}
	}
}
