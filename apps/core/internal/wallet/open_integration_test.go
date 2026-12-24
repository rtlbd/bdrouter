//go:build integration

package wallet_test

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
	"github.com/rtlbd/bdrouter/apps/core/internal/wallet"
	"github.com/rtlbd/bdrouter/apps/core/migrations/migrationstest"
)

func TestOpen(t *testing.T) {
	app := migrationstest.Connect(t, migrationstest.New(t).App)
	orgID := ids.New()
	if _, err := app.Exec(t.Context(), "INSERT INTO organizations (id, name, slug) VALUES ($1, 'New', 'new')", orgID); err != nil {
		t.Fatal(err)
	}
	if err := pgx.BeginFunc(t.Context(), app, func(tx pgx.Tx) error { return wallet.Open(t.Context(), tx, orgID) }); err != nil {
		t.Fatal(err)
	}
	var got string
	if err := app.QueryRow(t.Context(), `
		SELECT concat_ws(' ', w.currency, w.balance_micros, w.reserved_micros, w.status, a.kind, a.currency, a.normal_side)
		  FROM wallets w JOIN ledger_accounts a ON a.wallet_id = w.id WHERE w.org_id = $1`, orgID).Scan(&got); err != nil ||
		got != "BDT 0 0 active customer_wallet BDT credit" {
		t.Errorf("got %q, %v", got, err)
	}
}
