// Package wallet moves customer money: holds, captures and the ledger. Its functions run
// inside a transaction of the caller and take locks in the order that every transaction
// of Core follows: reservation, wallet, ledger, request row (docs/BILLING_DESIGN.md 13.2).
package wallet

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
	"github.com/rtlbd/bdrouter/apps/core/internal/pricing"
)

var (
	// ErrNotAdmitted says that the wallet is short of funds or not active. The caller
	// rolls the transaction back.
	ErrNotAdmitted = errors.New("the wallet does not admit the hold")
	// ErrClosed says that no open hold exists for the request: another actor has closed it,
	// or it was never placed. The caller changes nothing.
	ErrClosed = errors.New("the hold is not open")
	// ErrNoAccount says that the wallet or the revenue of its currency has no ledger account.
	// Nothing can be posted until somebody creates it.
	ErrNoAccount = errors.New("a ledger account is missing")
)

// Wallet is the state of a wallet at one moment. It never decides whether a request is
// admitted; only Reserve does.
type Wallet struct {
	ID              uuid.UUID
	Currency        string
	Active          bool
	AvailableMicros int64 // balance minus holds; may be negative
}

// Querier is a pool or a transaction.
type Querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// OfOrg reads the wallet of an organization, which has exactly one in v1.
func OfOrg(ctx context.Context, db Querier, orgID uuid.UUID) (Wallet, error) {
	var w Wallet
	err := db.QueryRow(ctx, `SELECT id, currency, status = 'active', balance_micros - reserved_micros
	                           FROM wallets WHERE org_id = $1`, orgID).
		Scan(&w.ID, &w.Currency, &w.Active, &w.AvailableMicros)
	if err != nil {
		return Wallet{}, fmt.Errorf("read the wallet: %w", err)
	}
	return w, nil
}

// Hold is the encumbrance of a wallet for one request.
type Hold struct {
	RequestID  uuid.UUID
	WalletID   uuid.UUID
	Quote      pricing.Quote
	LeaseOwner string
	Lease      time.Duration
	Expiry     time.Duration
}

// The only admission gate of the system. There is no read before it: under concurrency,
// PostgreSQL lets a second update wait and then evaluates the condition on the new row.
const admit = `
UPDATE wallets
   SET reserved_micros = reserved_micros + $2,
       updated_at      = now()
 WHERE id = $1
   AND status = 'active'
   AND balance_micros - reserved_micros >= $2`

// Reserve places a hold or returns ErrNotAdmitted.
func Reserve(ctx context.Context, tx pgx.Tx, h Hold) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO wallet_reservations (id, wallet_id, request_id, original_amount_micros, amount_micros, status,
		                                 price_snapshot, lease_owner, lease_until, expires_at)
		VALUES ($1, $2, $3, $4, $4, 'held', $5, $6, now() + $7::interval, now() + $8::interval)`,
		ids.New(), h.WalletID, h.RequestID, h.Quote.HoldMicros, h.Quote, h.LeaseOwner, h.Lease, h.Expiry)
	if err != nil {
		return fmt.Errorf("insert the reservation: %w", err)
	}
	tag, err := tx.Exec(ctx, admit, h.WalletID, h.Quote.HoldMicros)
	if err != nil {
		return fmt.Errorf("encumber the wallet: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotAdmitted
	}
	return nil
}

// PostUsage records a capture in the ledger as transaction id: a debit of the customer's
// account and a credit of usage revenue. The charge must be above zero.
func PostUsage(ctx context.Context, tx pgx.Tx, id, requestID uuid.UUID, c Closed) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO ledger_transactions (id, type, idempotency_key, org_id, reference_type, reference_id)
		SELECT $1, 'usage_capture', $2, org_id, 'inference_request', $3 FROM wallets WHERE id = $4`,
		id, "usage:"+requestID.String(), requestID, c.WalletID)
	if err != nil {
		return fmt.Errorf("insert the ledger transaction: %w", err)
	}
	tag, err := tx.Exec(ctx, `
		INSERT INTO ledger_entries (id, transaction_id, account_id, direction, amount_micros, currency,
		                            wallet_balance_after_micros)
		SELECT $1::uuid, $3::uuid, id, 'debit', $4::bigint, currency, $5::bigint
		  FROM ledger_accounts WHERE kind = 'customer_wallet' AND wallet_id = $6
		UNION ALL
		SELECT $2::uuid, $3::uuid, id, 'credit', $4::bigint, currency, NULL
		  FROM ledger_accounts WHERE kind = 'revenue_usage' AND ref IS NULL AND currency = $7`,
		ids.New(), ids.New(), id, c.ChargeMicros, c.BalanceAfterMicros, c.WalletID, c.Currency)
	if err != nil {
		return fmt.Errorf("insert the ledger entries: %w", err)
	}
	if tag.RowsAffected() != 2 {
		return fmt.Errorf("insert the ledger entries: %w", ErrNoAccount)
	}
	return nil
}
