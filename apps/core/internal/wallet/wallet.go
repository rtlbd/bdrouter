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
)

// closedBy is the actor recorded on a hold. Phase 2 adds the worker and the sweeper.
const closedBy = "inline"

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

// Closed describes a hold that this transaction has closed, and its wallet afterwards.
type Closed struct {
	WalletID           uuid.UUID
	Currency           string
	HoldMicros         int64
	ChargeMicros       int64
	BalanceAfterMicros int64
}

// OverageMicros is the part of the charge above the hold.
func (c Closed) OverageMicros() int64 { return max(0, c.ChargeMicros-c.HoldMicros) }

// The single settlement gate (ADR-17): only the transaction that gets the row back may
// touch the wallet and the ledger for this request.
const closeHold = `
UPDATE wallet_reservations
   SET status = $2, captured_micros = $3, closed_by = $4, closed_at = now()
 WHERE request_id = $1
   AND status = 'held'
RETURNING wallet_id, amount_micros`

// Capture closes the hold of a request, charges the wallet and frees the whole hold. The
// charge may exceed the hold and may make the balance negative. It returns ErrClosed when
// the hold is not open.
func Capture(ctx context.Context, tx pgx.Tx, requestID uuid.UUID, chargeMicros int64) (Closed, error) {
	return closeReservation(ctx, tx, requestID, "captured", &chargeMicros)
}

// Release closes the hold of a request without a charge. It returns ErrClosed when the
// hold is not open.
func Release(ctx context.Context, tx pgx.Tx, requestID uuid.UUID) (Closed, error) {
	return closeReservation(ctx, tx, requestID, "released", nil)
}

func closeReservation(ctx context.Context, tx pgx.Tx, requestID uuid.UUID, status string, captured *int64) (Closed, error) {
	var c Closed
	if captured != nil {
		c.ChargeMicros = *captured
	}
	err := tx.QueryRow(ctx, closeHold, requestID, status, captured, closedBy).Scan(&c.WalletID, &c.HoldMicros)
	if errors.Is(err, pgx.ErrNoRows) {
		return Closed{}, ErrClosed
	}
	if err != nil {
		return Closed{}, fmt.Errorf("close the reservation: %w", err)
	}
	// The one statement that touches the wallet. It does not look at the wallet's status:
	// freezing a wallet must not lose a valid charge.
	err = tx.QueryRow(ctx, `
		UPDATE wallets
		   SET balance_micros        = balance_micros - $2,
		       reserved_micros       = reserved_micros - $3,
		       non_refundable_micros = greatest(0, non_refundable_micros - $2),
		       updated_at            = now()
		 WHERE id = $1
		RETURNING balance_micros, currency`,
		c.WalletID, c.ChargeMicros, c.HoldMicros).Scan(&c.BalanceAfterMicros, &c.Currency)
	if err != nil {
		return Closed{}, fmt.Errorf("update the wallet: %w", err)
	}
	return c, nil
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
		return errors.New("insert the ledger entries: a ledger account is missing")
	}
	return nil
}
