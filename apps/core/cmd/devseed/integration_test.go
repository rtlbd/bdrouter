//go:build integration

package main

import (
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/rtlbd/bdrouter/apps/core/internal/apikeys"
	"github.com/rtlbd/bdrouter/apps/core/internal/wallet"
	"github.com/rtlbd/bdrouter/apps/core/migrations/migrationstest"
)

func TestPrintsTheKeyAloneAndOnce(t *testing.T) {
	env := map[string]string{
		"BDROUTER_ENVIRONMENT": "development",
		"MIGRATE_DATABASE_URL": migrationstest.New(t).Owner.Reveal(),
		"API_KEY_PEPPER":       "dev-only-test-pepper",
	}
	code, stdout, stderr := command(t, env, "-dev")
	key, err := apikeys.Parse(strings.TrimSuffix(stdout, "\n"))
	if code != exitOK || err != nil {
		t.Fatalf("exit code %d, error output %q, key: %v", code, stderr, err)
	}
	if strings.Contains(stderr, key.Reveal()) {
		t.Error("the key is printed twice")
	}
	if _, second, _ := command(t, env, "-dev"); second == stdout {
		t.Error("the second run printed the same key")
	}
}

func TestCreditsAnOrganization(t *testing.T) {
	roles := migrationstest.New(t)
	env := map[string]string{
		"BDROUTER_ENVIRONMENT": "development", "MIGRATE_DATABASE_URL": roles.Owner.Reveal(), "API_KEY_PEPPER": "dev-only-test-pepper",
	}
	db := migrationstest.Connect(t, roles.App)
	orgID := uuid.New()
	if _, err := db.Exec(t.Context(), "INSERT INTO organizations (id, name, slug) VALUES ($1, 'Signed up', 'p-test')", orgID); err != nil {
		t.Fatal(err)
	}
	if code, _, stderr := command(t, env, "-dev", "-credit-org", orgID.String()); code != exitFailure || !strings.Contains(stderr, "no active wallet") {
		t.Errorf("without a wallet: exit code %d, error output %q", code, stderr)
	}
	if err := pgx.BeginFunc(t.Context(), db, func(tx pgx.Tx) error { return wallet.Open(t.Context(), tx, orgID) }); err != nil {
		t.Fatal(err)
	}
	if code, stdout, stderr := command(t, env, "-dev", "-credit-org", orgID.String()); code != exitOK || stdout != "" {
		t.Errorf("exit code %d, output %q, error output %q", code, stdout, stderr)
	}
	var balance int64
	if err := db.QueryRow(t.Context(), "SELECT balance_micros FROM wallets WHERE org_id = $1", orgID).Scan(&balance); err != nil || balance != 500_000_000 {
		t.Errorf("balance %d, %v", balance, err)
	}
	for _, id := range []string{"x", uuid.Nil.String()} {
		if code, _, _ := command(t, env, "-dev", "-credit-org", id); code != exitUsage {
			t.Errorf("the id %q: exit code %d", id, code)
		}
	}
}
