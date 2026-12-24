package wallet

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
)

// DefaultCurrency is the currency of the wallet that a new organization gets: a working default.
const DefaultCurrency = "BDT"

// Open creates the empty wallet of a new organization and its account in the ledger, in the
// transaction that creates the organization.
func Open(ctx context.Context, tx pgx.Tx, orgID uuid.UUID) error {
	id := ids.New()
	if _, err := tx.Exec(ctx, "INSERT INTO wallets (id, org_id, currency) VALUES ($1, $2, $3)", id, orgID, DefaultCurrency); err != nil {
		return fmt.Errorf("open a wallet: %w", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO ledger_accounts (id, kind, wallet_id, currency, normal_side)
	                           VALUES ($1, 'customer_wallet', $2, $3, 'credit')`, ids.New(), id, DefaultCurrency); err != nil {
		return fmt.Errorf("open the account of a wallet: %w", err)
	}
	return nil
}
