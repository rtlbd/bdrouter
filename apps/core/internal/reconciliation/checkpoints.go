package reconciliation

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// checkpointEntries is how many entries an account collects before an incremental run gives it a
// new checkpoint. A full run gives one to every account that moved. It bounds what a run has to
// add up, and also the number of checkpoints, which nothing deletes.
const checkpointEntries = 1000

// checkpoint is one row of ledger_balance_checkpoints.
type checkpoint struct {
	Account  uuid.UUID
	Entry    uuid.UUID
	Balance  int64
	Currency string
}

// newCheckpoints finds the place of the next checkpoint in the accounts of the wallets. Every
// entry up to it is older than the horizon, so none can still appear in front of it. The balance
// is the sum of the entries and never the balance that the wallet claims.
//
// A place counts only where the entries before and after it are the same by id and by the order
// of the postings. There the entry carries that sum, and the balances of the entries since the
// last checkpoint form one chain up to it. The sum alone can be right by chance, when several
// charges are equal. An account whose newest candidate fails waits for the next run.
func (s *Service) newCheckpoints(ctx context.Context, snapshot pgx.Tx, full bool, horizon uuid.UUID) ([]checkpoint, error) {
	entries := s.checkpointEntries
	if full {
		entries = 1
	}
	rows, err := snapshot.Query(ctx, `
		SELECT account_id, id, balance::bigint, currency
		  FROM (SELECT DISTINCT ON (account_id) *
		          FROM (SELECT a.id AS account_id, a.currency, e.id, e.wallet_balance_after_micros AS claimed,
		                       coalesce(c.as_of_entry_id, `+noID+`) AS start_id, coalesce(c.balance_micros, 0) AS start_balance,
		                       coalesce(c.balance_micros, 0) + sum(`+ofWallet+`) OVER up_to_here AS balance,
		                       count(*) OVER up_to_here AS entries
		                  FROM ledger_accounts a`+lastCheckpoint+`
		                  JOIN ledger_entries e ON e.account_id = a.id AND e.id > coalesce(c.as_of_entry_id, `+noID+`)
		                 WHERE a.kind = 'customer_wallet'
		                WINDOW up_to_here AS (PARTITION BY a.id ORDER BY e.id)) places
		         WHERE claimed = balance AND id < @horizon AND entries >= @entries
		         ORDER BY account_id, id DESC) newest
		 WHERE NOT EXISTS (`+chainBreaks("e.account_id = newest.account_id AND e.id > newest.start_id AND e.id <= newest.id",
		"newest.start_balance", "newest.balance")+`)
		 ORDER BY account_id`,
		pgx.NamedArgs{"full": full, "horizon": horizon, "entries": entries})
	if err != nil {
		return nil, fmt.Errorf("find the checkpoints: %w", err)
	}
	found, err := pgx.CollectRows(rows, pgx.RowToStructByPos[checkpoint])
	if err != nil {
		return nil, fmt.Errorf("find the checkpoints: %w", err)
	}
	return found, nil
}

// saveCheckpoints returns how many are new.
func saveCheckpoints(ctx context.Context, tx pgx.Tx, checkpoints []checkpoint) (int, error) {
	db := inserts{Execer: tx}
	for _, c := range checkpoints {
		_, err := db.Exec(ctx, `
			INSERT INTO ledger_balance_checkpoints (account_id, as_of_entry_id, balance_micros, currency)
			VALUES ($1, $2, $3, $4) ON CONFLICT DO NOTHING`, c.Account, c.Entry, c.Balance, c.Currency)
		if err != nil {
			return 0, fmt.Errorf("save a checkpoint: %w", err)
		}
	}
	return int(db.rows), nil
}
