package backoffice

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/rtlbd/bdrouter/apps/core/internal/audit"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/problem"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/webapi"
	"github.com/rtlbd/bdrouter/apps/core/internal/staff"
)

const walletColumns = `w.id, w.org_id, w.currency, w.balance_micros, w.reserved_micros, w.balance_micros - w.reserved_micros AS available_micros,
	w.non_refundable_micros, w.low_balance_threshold_micros, w.status, w.created_at, w.updated_at`

const walletQuery = "SELECT " + walletColumns + " FROM wallets w "

// ListWallets returns wallets. With OrgID it shows what Wallet shows, and is audited as a view of the
// organization.
func (s *Service) ListWallets(ctx context.Context, c webapi.Client, session staff.Session, f WalletFilter, page webapi.Page) (webapi.List[Wallet], error) {
	return within(ctx, s, func(tx pgx.Tx) (list webapi.List[Wallet], _ error) {
		rows, _ := tx.Query(ctx, walletQuery+`
			 WHERE w.id < $1 AND ($2::uuid IS NULL OR w.org_id = $2) AND ($3 = '' OR w.status = $3)
			   AND ($4::boolean IS NULL OR (w.balance_micros < 0) = $4)
			 ORDER BY w.id DESC LIMIT $5`, page.Before, f.OrgID, f.Status, f.Negative, page.Limit+1)
		found, err := pgx.CollectRows(rows, pgx.RowToStructByName[Wallet])
		if err != nil {
			return list, fmt.Errorf("list the wallets: %w", err)
		}
		list = webapi.ListOf(found, page, func(w Wallet) uuid.UUID { return w.ID })
		return list, organizationsViewed(ctx, tx, c, session, f.OrgID, nil, nil,
			filters(map[string]bool{"org_id": f.OrgID != nil, "status": f.Status != "", "negative": f.Negative != nil}))
	})
}

// organizationsViewed writes a row for the organization that a filter of a list names: by its id, by
// one of its API keys, or by the attempt of one of its requests. Without such a filter, and for ids
// that do not exist, there is no row. Filters of two organizations give a row for each: an empty
// answer still tells that the two do not belong together.
func organizationsViewed(ctx context.Context, tx pgx.Tx, c webapi.Client, session staff.Session, orgID, keyID, attemptID *uuid.UUID, after map[string]any) error {
	if orgID == nil && keyID == nil && attemptID == nil {
		return nil
	}
	rows, _ := tx.Query(ctx, `
		SELECT id FROM organizations WHERE id = $1
		 UNION SELECT org_id FROM api_keys WHERE id = $2
		 UNION SELECT org_id FROM inference_requests WHERE attempt_id = $3 AND $3::uuid IS NOT NULL ORDER BY 1`, orgID, keyID, attemptID)
	concerned, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return fmt.Errorf("find the organization of a filter: %w", err)
	}
	for _, id := range concerned {
		if err := write(ctx, tx, c, session, audit.OrgViewed, organizationTarget(id), nil, after); err != nil {
			return err
		}
	}
	return nil
}

func walletTarget(id, orgID uuid.UUID) target {
	return target{kind: "wallet", id: id.String(), orgID: &orgID}
}

// Wallet returns one wallet.
func (s *Service) Wallet(ctx context.Context, c webapi.Client, session staff.Session, id uuid.UUID) (WalletDetail, error) {
	return within(ctx, s, func(tx pgx.Tx) (WalletDetail, error) {
		// One statement, so that the wallet and its holds are of the same moment.
		rows, _ := tx.Query(ctx, "SELECT "+walletColumns+`, h.open_holds_count, h.open_holds_micros
			  FROM wallets w CROSS JOIN LATERAL (
			       SELECT count(*) AS open_holds_count, coalesce(sum(r.amount_micros), 0)::bigint AS open_holds_micros
			         FROM wallet_reservations r WHERE r.wallet_id = w.id AND r.status = 'held') h
			 WHERE w.id = $1`, id)
		w, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByName[WalletDetail])
		if errors.Is(err, pgx.ErrNoRows) {
			return w, problem.NotFound
		}
		if err != nil {
			return w, fmt.Errorf("read a wallet: %w", err)
		}
		return w, write(ctx, tx, c, session, audit.WalletViewed, walletTarget(id, w.OrgID), nil, nil)
	})
}

// Ledger returns the entries of a wallet.
func (s *Service) Ledger(ctx context.Context, c webapi.Client, session staff.Session, id uuid.UUID, f LedgerFilter, page webapi.Page) (webapi.List[LedgerEntry], error) {
	return within(ctx, s, func(tx pgx.Tx) (list webapi.List[LedgerEntry], _ error) {
		var orgID uuid.UUID
		err := tx.QueryRow(ctx, "SELECT org_id FROM wallets WHERE id = $1", id).Scan(&orgID)
		if errors.Is(err, pgx.ErrNoRows) {
			return list, problem.NotFound
		}
		if err != nil {
			return list, fmt.Errorf("find a wallet: %w", err)
		}
		rows, _ := tx.Query(ctx, `
			SELECT e.id, e.transaction_id, t.type, e.direction, e.amount_micros, e.currency, e.wallet_balance_after_micros,
			       t.idempotency_key, t.reference_type, t.reference_id, t.reverses_transaction_id, t.approval_request_id, t.created_by, t.posted_at
			  FROM ledger_accounts a
			  JOIN ledger_entries e ON e.account_id = a.id
			  JOIN ledger_transactions t ON t.id = e.transaction_id
			 WHERE a.kind = 'customer_wallet' AND a.wallet_id = $1 AND e.id < $2 AND ($3 = '' OR t.type = $3)
			   AND ($4::timestamptz IS NULL OR t.posted_at >= $4) AND ($5::timestamptz IS NULL OR t.posted_at < $5)
			 ORDER BY e.id DESC LIMIT $6`, id, page.Before, f.Type, f.From, f.To, page.Limit+1)
		found, err := pgx.CollectRows(rows, pgx.RowToStructByName[LedgerEntry])
		if err != nil {
			return list, fmt.Errorf("list the entries of a wallet: %w", err)
		}
		list = webapi.ListOf(found, page, func(e LedgerEntry) uuid.UUID { return e.ID })
		return list, write(ctx, tx, c, session, audit.LedgerViewed, walletTarget(id, orgID), nil,
			filters(map[string]bool{"type": f.Type != "", "from": f.From != nil, "to": f.To != nil}))
	})
}
