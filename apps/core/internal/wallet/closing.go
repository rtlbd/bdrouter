package wallet

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Actor says which part of Core closes a hold. The database fixes the list and which actor
// may take which step.
type Actor string

// The actors.
const (
	Inline  Actor = "inline"  // the process that served the request
	Worker  Actor = "worker"  // deferred settlement, recovery after a crash, late capture
	Sweeper Actor = "sweeper" // expiry, and nothing else
)

// Closed describes a hold that this transaction has closed, and its wallet afterwards.
type Closed struct {
	WalletID           uuid.UUID
	Currency           string
	HoldMicros         int64
	ChargeMicros       int64
	BalanceAfterMicros int64
	Late               bool // the hold had expired before, so its amount was not given back again
}

// OverageMicros is the part of the charge above the hold.
func (c Closed) OverageMicros() int64 { return max(0, c.ChargeMicros-c.HoldMicros) }

// Order asks for the capture of a hold.
type Order struct {
	RequestID    uuid.UUID
	ChargeMicros int64
	// CapAtHold limits the charge to the hold. It is set for every estimated usage.
	CapAtHold bool
	// By is Inline or Worker. Only the worker may also capture an expired hold.
	By Actor
}

// The single settlement gate (ADR-17): each statement changes a hold only from the one status
// that it names, and only the transaction that gets the row back may touch the wallet and the
// ledger for this request.
const (
	captureHold = `
UPDATE wallet_reservations
   SET status = 'captured', closed_by = $2, closed_at = now(),
       captured_micros = CASE WHEN $4 THEN least($3, amount_micros) ELSE $3 END
 WHERE request_id = $1
   AND status = $5
RETURNING wallet_id, amount_micros, captured_micros`

	releaseHold = `
UPDATE wallet_reservations
   SET status = 'released', closed_by = $2, closed_at = now()
 WHERE request_id = $1
   AND status = 'held'
RETURNING wallet_id, amount_micros, 0::bigint`

	expireHold = `
UPDATE wallet_reservations
   SET status = 'expired', closed_by = $2, closed_at = now()
 WHERE request_id = $1
   AND status = 'held'
   AND expires_at <= now()
   AND (lease_until IS NULL OR lease_until <= now())
RETURNING wallet_id, amount_micros, 0::bigint`
)

// CaptureOrder closes a hold with a charge. The charge may exceed the hold and may make the
// balance negative. For the worker an expired hold counts as open: its amount has gone back to
// the wallet already, so only the balance changes, and Closed.Late is set. Closed.ChargeMicros
// is what was charged after the cap. It returns ErrClosed, and has changed nothing, when the
// hold is not open for the actor.
func CaptureOrder(ctx context.Context, tx pgx.Tx, o Order) (Closed, error) {
	closed, err := win(ctx, tx, captureHold, o.RequestID, o.By, o.ChargeMicros, o.CapAtHold, "held")
	if errors.Is(err, ErrClosed) && o.By == Worker {
		// Nothing leads from expired back to held, so no state slips through between the two.
		closed, err = win(ctx, tx, captureHold, o.RequestID, o.By, o.ChargeMicros, o.CapAtHold, "expired")
		closed.Late = true
	}
	return applyToWallet(ctx, tx, closed, err)
}

// ReleaseBy closes a hold without a charge for Inline or Worker. It returns ErrClosed when the
// hold is not held.
func ReleaseBy(ctx context.Context, tx pgx.Tx, requestID uuid.UUID, by Actor) (Closed, error) {
	closed, err := win(ctx, tx, releaseHold, requestID, by)
	return applyToWallet(ctx, tx, closed, err)
}

// Expire closes a hold as the sweeper. The statement itself checks, by the database clock, that
// the hold is past expires_at and has no live lease, so a renewal that comes first wins. It
// returns ErrClosed when the hold is not held or not due.
func Expire(ctx context.Context, tx pgx.Tx, requestID uuid.UUID) (Closed, error) {
	closed, err := win(ctx, tx, expireHold, requestID, Sweeper)
	return applyToWallet(ctx, tx, closed, err)
}

// win runs one of the statements of the gate.
func win(ctx context.Context, tx pgx.Tx, gate string, args ...any) (Closed, error) {
	var c Closed
	err := tx.QueryRow(ctx, gate, args...).Scan(&c.WalletID, &c.HoldMicros, &c.ChargeMicros)
	if errors.Is(err, pgx.ErrNoRows) {
		return Closed{}, ErrClosed
	}
	if err != nil {
		return Closed{}, fmt.Errorf("close the reservation: %w", err)
	}
	return c, nil
}

// applyToWallet is the one statement that touches the wallet when a hold is closed. It does not
// look at the wallet's status: freezing a wallet must not lose a valid charge.
func applyToWallet(ctx context.Context, tx pgx.Tx, c Closed, err error) (Closed, error) {
	if err != nil {
		return Closed{}, err
	}
	encumbered := c.HoldMicros
	if c.Late {
		encumbered = 0
	}
	err = tx.QueryRow(ctx, `
		UPDATE wallets
		   SET balance_micros        = balance_micros - $2,
		       reserved_micros       = reserved_micros - $3,
		       non_refundable_micros = greatest(0, non_refundable_micros - $2),
		       updated_at            = now()
		 WHERE id = $1
		RETURNING balance_micros, currency`,
		c.WalletID, c.ChargeMicros, encumbered).Scan(&c.BalanceAfterMicros, &c.Currency)
	if err != nil {
		return Closed{}, fmt.Errorf("update the wallet: %w", err)
	}
	return c, nil
}

// Execer is a pool or a transaction.
type Execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// RenewLease extends the lease of a hold that is held and belongs to the owner, to now plus
// the length. It returns ErrClosed when there is no such hold; the owner then has lost it.
func RenewLease(ctx context.Context, db Execer, requestID uuid.UUID, owner string, length time.Duration) error {
	tag, err := db.Exec(ctx, `
		UPDATE wallet_reservations SET lease_until = now() + $3::interval
		 WHERE request_id = $1 AND status = 'held' AND lease_owner = $2`, requestID, owner, length)
	if err != nil {
		return fmt.Errorf("renew the lease: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrClosed
	}
	return nil
}
