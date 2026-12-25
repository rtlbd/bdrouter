package reconciliation

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/rtlbd/bdrouter/apps/core/internal/billing"
)

// The findings of reconciliation. Settlement defines its own.
const (
	ItemUnbalanced          billing.ItemCode = "ledger_unbalanced"
	ItemBalance             billing.ItemCode = "wallet_balance_mismatch"
	ItemReserved            billing.ItemCode = "wallet_reserved_mismatch"
	ItemNonRefundable       billing.ItemCode = "non_refundable_negative"
	ItemCheckpoint          billing.ItemCode = "checkpoint_mismatch"
	ItemUsageWithoutCapture billing.ItemCode = "usage_without_capture"
	ItemCaptureWithoutUsage billing.ItemCode = "capture_without_usage"
	ItemCaptureAmount       billing.ItemCode = "capture_amount_mismatch"
	ItemUnapproved          billing.ItemCode = "posting_without_approval"
	ItemRequestWithoutUsage billing.ItemCode = "request_without_usage"
	ItemUnexpectedUsage     billing.ItemCode = "unexpected_usage"
	ItemHoldOverdue         billing.ItemCode = "hold_overdue"
	ItemRequestNeverClosed  billing.ItemCode = "request_never_closed"
	ItemHoldDisagrees       billing.ItemCode = "hold_request_mismatch"
)

const (
	// settledAfter is an age at which no row with an older id can still appear. Ids carry the
	// time of their making, which is before the commit. The longest posting, its repetitions
	// included, takes seconds.
	settledAfter = 10 * time.Minute

	// sweeperRound is what one round of the sweeper may take on top of its interval, because it
	// asks the gateway about each hold once more.
	sweeperRound = time.Minute

	// maxFindings limits what one check reports at once. A summary names the checks that
	// reached it.
	maxFindings = 1000
)

// check looks for the violations of one rule. The query returns the columns subject, expected,
// observed, delta and currency, one row for each violation. Every finding is critical: each of
// the rules holds after every committed transaction, or is what a customer's money waits for.
type check struct {
	code     billing.ItemCode
	subject  billing.SubjectType
	fullOnly bool
	// byRequest marks a check that is limited by the request id. Such an id says when the
	// request began, not when it was settled, so the outbox names the requests that a window of
	// ids misses.
	byRequest bool
	query     string
}

// scope says which rows the checks look at. Checks of current state, such as the holds of a
// wallet, ignore it.
type scope struct {
	full     bool
	from     uuid.UUID // the first id of ledger transactions and of requests
	requests []uuid.UUID
}

// firstID is the smallest version 7 id that can be made at the time.
func firstID(at time.Time) uuid.UUID {
	var id uuid.UUID
	ms := max(0, at.UnixMilli())
	for i := range 6 {
		id[i] = byte(ms >> (40 - 8*i)) // #nosec G115 -- the cast takes one byte after the other
	}
	return id
}

// ofWallet is the effect of an entry on the balance of a customer's wallet.
const ofWallet = "CASE e.direction WHEN 'credit' THEN e.amount_micros ELSE -e.amount_micros END"

// lastCheckpoint joins the newest checkpoint c of the account a. A full run does not rely on it.
const lastCheckpoint = `
  LEFT JOIN LATERAL (SELECT as_of_entry_id, balance_micros FROM ledger_balance_checkpoints
                      WHERE account_id = a.id AND NOT @full ORDER BY as_of_entry_id DESC LIMIT 1) c ON true`

// chainBreaks is a query with one row for each balance at which the chain of the entries e that
// the condition selects is broken. In a chain from the first to the last balance, every balance
// before an entry is the balance after another one, in whatever order the entries are read.
func chainBreaks(entries, first, last string) string {
	return `
              SELECT FROM (
                     SELECT v.balance, v.n FROM ledger_entries e
                      CROSS JOIN LATERAL (VALUES (e.wallet_balance_after_micros::numeric - ` + ofWallet + `, 1),
                                                 (e.wallet_balance_after_micros, -1)) v (balance, n)
                      WHERE ` + entries + `
                      UNION ALL VALUES (` + last + `, 1), (` + first + `, -1)) links
               GROUP BY balance HAVING sum(n) <> 0`
}

const noID = "'00000000-0000-0000-0000-000000000000'::uuid"

// ledgerChecks are level R1.
var ledgerChecks = []check{
	// I1. A transaction without entries is refused by the same constraint trigger.
	{code: ItemUnbalanced, subject: billing.SubjectLedgerTransaction, query: `
SELECT t.id::text, '{"net_micros": 0}'::jsonb, jsonb_build_object('entries', count(e.id), 'net_micros', sum(d.debit)),
       sum(d.debit), e.currency
  FROM ledger_transactions t
  LEFT JOIN ledger_entries e ON e.transaction_id = t.id
 CROSS JOIN LATERAL (SELECT CASE e.direction WHEN 'debit' THEN e.amount_micros ELSE -e.amount_micros END AS debit) d
 WHERE t.id >= @from
 GROUP BY t.id, e.currency
HAVING count(e.id) = 0 OR sum(d.debit) <> 0`},

	// I2, in two parts. The balance of the wallet is the sum of the entries. And the balances
	// that the entries carry form one chain from the start to the balance of the wallet: every
	// balance before an entry is the balance after another one. The second part compares sets and
	// not neighbours, because the ids of two processes need not follow the order of the postings.
	{code: ItemBalance, subject: billing.SubjectWallet, query: `
SELECT w.id::text, jsonb_build_object('balance_micros', ledger.net),
       jsonb_build_object('balance_micros', w.balance_micros, 'breaks_in_entry_balances', chain.breaks),
       w.balance_micros - ledger.net, w.currency
  FROM wallets w
  LEFT JOIN ledger_accounts a ON a.wallet_id = w.id AND a.kind = 'customer_wallet'` + lastCheckpoint + `
 CROSS JOIN LATERAL (
       SELECT coalesce(c.balance_micros, 0) + coalesce(sum(` + ofWallet + `), 0) AS net
         FROM ledger_entries e WHERE e.account_id = a.id AND e.id > coalesce(c.as_of_entry_id, ` + noID + `)) ledger
 CROSS JOIN LATERAL (
       SELECT count(*) AS breaks FROM (` + chainBreaks(
		"e.account_id = a.id AND e.id > coalesce(c.as_of_entry_id, "+noID+")",
		"coalesce(c.balance_micros, 0)", "w.balance_micros") + `) broken) chain
 WHERE w.balance_micros <> ledger.net OR chain.breaks > 0`},

	// I3.
	{code: ItemReserved, subject: billing.SubjectWallet, query: `
SELECT w.id::text, jsonb_build_object('reserved_micros', coalesce(h.micros, 0), 'holds', coalesce(h.n, 0)),
       jsonb_build_object('reserved_micros', w.reserved_micros),
       w.reserved_micros - coalesce(h.micros, 0), w.currency
  FROM wallets w
  LEFT JOIN (SELECT wallet_id, sum(amount_micros) AS micros, count(*) AS n
               FROM wallet_reservations WHERE status = 'held' GROUP BY wallet_id) h ON h.wallet_id = w.id
 WHERE w.reserved_micros <> coalesce(h.micros, 0)`},

	// I7, seen from the usage records.
	{code: ItemUsageWithoutCapture, subject: billing.SubjectRequest, byRequest: true, query: `
SELECT u.request_id::text, jsonb_build_object('ledger_transaction_type', 'usage_capture', 'reference_id', u.request_id),
       jsonb_build_object('ledger_transaction_id', u.ledger_transaction_id, 'ledger_transaction_type', t.type,
                          'reference_id', t.reference_id),
       u.charge_micros, u.currency
  FROM usage_records u
  LEFT JOIN ledger_transactions t ON t.id = u.ledger_transaction_id
 WHERE (u.request_id >= @from OR u.request_id = ANY (@requests))
   AND u.charge_micros > 0
   AND (t.type, t.reference_type, t.reference_id) IS DISTINCT FROM ('usage_capture', 'inference_request', u.request_id)`},

	// I7, seen from the ledger. A second capture for one request is found here as well: the
	// usage record names only one of them.
	{code: ItemCaptureWithoutUsage, subject: billing.SubjectLedgerTransaction, query: `
SELECT t.id::text, '{"usage_records": 1}'::jsonb,
       jsonb_build_object('usage_records', 0, 'request_id', t.reference_id), NULL::numeric, NULL::char(3)
  FROM ledger_transactions t
  LEFT JOIN usage_records u ON u.ledger_transaction_id = t.id AND u.request_id = t.reference_id
 WHERE t.id >= @from AND t.type = 'usage_capture' AND u.request_id IS NULL`},

	// I7, the amount: what left the wallet of the organization that made the request.
	{code: ItemCaptureAmount, subject: billing.SubjectLedgerTransaction, query: `
SELECT t.id::text, jsonb_build_object('charge_micros', u.charge_micros, 'request_id', u.request_id),
       jsonb_build_object('captured_micros', posted.micros), posted.micros - u.charge_micros, u.currency
  FROM ledger_transactions t
  JOIN usage_records u ON u.ledger_transaction_id = t.id AND u.request_id = t.reference_id
 CROSS JOIN LATERAL (
       SELECT coalesce(sum(-(` + ofWallet + `)), 0) AS micros
         FROM ledger_entries e
         JOIN ledger_accounts a ON a.id = e.account_id AND a.kind = 'customer_wallet'
         JOIN wallets w ON w.id = a.wallet_id AND w.org_id = u.org_id
        WHERE e.transaction_id = t.id AND e.currency = u.currency) posted
 WHERE t.id >= @from AND t.type = 'usage_capture' AND posted.micros <> u.charge_micros`},

	// I8, as far as it exists: refunds arrive in a later phase.
	{code: ItemNonRefundable, subject: billing.SubjectWallet, query: `
SELECT id::text, '{"non_refundable_micros": 0}'::jsonb, jsonb_build_object('non_refundable_micros', non_refundable_micros),
       non_refundable_micros, currency
  FROM wallets WHERE non_refundable_micros < 0`},

	// I9. A top-up without an approval is legitimate when it follows a customer's claim (I6), so
	// one counts only when it names an approval or a staff member.
	{code: ItemUnapproved, subject: billing.SubjectLedgerTransaction, query: `
SELECT t.id::text, jsonb_build_object('approval_kind', needed.kind, 'approval_status', 'approved'),
       jsonb_build_object('type', t.type, 'approval_request_id', t.approval_request_id,
                          'approval_kind', a.kind, 'approval_status', a.status),
       NULL::numeric, NULL::char(3)
  FROM ledger_transactions t
  JOIN (VALUES ('adjustment', 'wallet_adjustment'), ('goodwill_credit', 'goodwill_credit'), ('refund', 'refund'),
               ('writeoff', 'wallet_adjustment'), ('reversal', 'wallet_adjustment'), ('chargeback', 'wallet_adjustment'),
               ('topup', 'manual_topup')) needed (type, kind) ON needed.type = t.type
  LEFT JOIN approval_requests a ON a.id = t.approval_request_id
 WHERE t.id >= @from
   AND (a.kind, a.status) IS DISTINCT FROM (needed.kind, 'approved')
   AND (t.type <> 'topup' OR t.approval_request_id IS NOT NULL OR t.created_by IS NOT NULL)`},

	// A wrong checkpoint would hide a wrong balance from the incremental runs.
	{code: ItemCheckpoint, subject: billing.SubjectLedgerAccount, fullOnly: true, query: `
SELECT c.account_id::text, jsonb_build_object('balance_micros', ledger.net),
       jsonb_build_object('balance_micros', c.balance_micros, 'as_of_entry_id', c.as_of_entry_id),
       c.balance_micros - ledger.net, c.currency
  FROM (SELECT DISTINCT ON (account_id) * FROM ledger_balance_checkpoints ORDER BY account_id, as_of_entry_id DESC) c
 CROSS JOIN LATERAL (SELECT coalesce(sum(` + ofWallet + `), 0) AS net
                       FROM ledger_entries e WHERE e.account_id = c.account_id AND e.id <= c.as_of_entry_id) ledger
 WHERE c.balance_micros <> ledger.net`},
}

// requestChecks are level R2.
var requestChecks = []check{
	// I4, seen from the requests.
	{code: ItemRequestWithoutUsage, subject: billing.SubjectRequest, byRequest: true, query: `
SELECT r.id::text, '{"usage_records": 1}'::jsonb, '{"usage_records": 0}'::jsonb, NULL::numeric, NULL::char(3)
  FROM inference_requests r
  LEFT JOIN usage_records u ON u.request_id = r.id
 WHERE (r.id >= @from OR r.id = ANY (@requests)) AND r.status = 'settled' AND u.request_id IS NULL`},

	// I4, seen from the usage records. The status is null when the request is missing.
	{code: ItemUnexpectedUsage, subject: billing.SubjectRequest, byRequest: true, query: `
SELECT u.request_id::text, jsonb_build_object('status', 'settled'),
       jsonb_build_object('status', r.status, 'charge_micros', u.charge_micros), u.charge_micros, u.currency
  FROM usage_records u
  LEFT JOIN inference_requests r ON r.id = u.request_id
 WHERE (u.request_id >= @from OR u.request_id = ANY (@requests))
   AND r.status IS DISTINCT FROM 'settled'
   AND (r.status IS DISTINCT FROM 'released' OR u.charge_micros > 0)`},

	// I5.
	{code: ItemHoldOverdue, subject: billing.SubjectRequest, query: `
SELECT h.request_id::text, '{"hold": "closed"}'::jsonb,
       jsonb_build_object('hold', h.status, 'amount_micros', h.amount_micros, 'expires_at', h.expires_at,
                          'lease_until', h.lease_until, 'request_status', r.status),
       NULL::numeric, NULL::char(3)
  FROM wallet_reservations h
  LEFT JOIN inference_requests r ON r.id = h.request_id
 WHERE h.status = 'held' AND h.expires_at < now() - @sweeper::interval
   AND coalesce(h.lease_until, h.expires_at) < now() - @sweeper::interval`},

	// Holds and requests close together. A request that is open without an open hold is out of
	// the reach of every closer: the worker and the sweeper both look for held holds.
	{code: ItemRequestNeverClosed, subject: billing.SubjectRequest, query: `
SELECT r.id::text, '{"request_status": "closed"}'::jsonb,
       jsonb_build_object('request_status', r.status, 'hold', h.status), NULL::numeric, NULL::char(3)
  FROM (SELECT id, status FROM inference_requests WHERE status IN ('reserved', 'in_flight')
         UNION ALL
        SELECT id, status FROM inference_requests WHERE status = 'settling' AND settle_after IS NOT NULL) r
  LEFT JOIN wallet_reservations h ON h.request_id = r.id
 WHERE h.status IS DISTINCT FROM 'held'`},

	// A hold ends the way its request did: captured with the charge of the usage record, or
	// given back. A settled request without a usage record is I4 and not repeated here.
	{code: ItemHoldDisagrees, subject: billing.SubjectRequest, byRequest: true, query: `
SELECT r.id::text, jsonb_build_object('request_status', r.status, 'captured_micros', u.charge_micros),
       jsonb_build_object('hold', h.status, 'captured_micros', h.captured_micros),
       h.captured_micros - u.charge_micros, CASE WHEN h.captured_micros IS NOT NULL THEN u.currency END
  FROM inference_requests r
  LEFT JOIN wallet_reservations h ON h.request_id = r.id
  LEFT JOIN usage_records u ON u.request_id = r.id
 WHERE (r.id >= @from OR r.id = ANY (@requests))
   AND CASE r.status
           WHEN 'settled'  THEN h.status IS DISTINCT FROM 'captured' OR h.captured_micros <> u.charge_micros
           WHEN 'released' THEN h.status IS NULL OR h.status NOT IN ('released', 'expired')
       END`},
}

// closingChecks are the checks of one closed request, for the events of the outbox.
var closingChecks = func() []check {
	var found []check
	for _, c := range append(append([]check{}, requestChecks...), ledgerChecks...) {
		if c.byRequest {
			found = append(found, c)
		}
	}
	return found
}()

// inspect runs the checks in the given snapshot and returns the findings as items without a run,
// at most one for each check and subject, and the codes of the checks that reached maxFindings.
func (s *Service) inspect(ctx context.Context, snapshot pgx.Tx, checks []check, in scope) ([]billing.Item, []billing.ItemCode, error) {
	requests := in.requests
	if requests == nil {
		requests = []uuid.UUID{}
	}
	args := pgx.NamedArgs{
		"full": in.full, "from": in.from, "requests": requests, "sweeper": s.intervals.Sweeper + sweeperRound,
	}
	var (
		items     []billing.Item
		truncated []billing.ItemCode
	)
	for _, c := range checks {
		if c.fullOnly && !in.full {
			continue
		}
		rows, err := snapshot.Query(ctx, fmt.Sprintf(`
			SELECT DISTINCT ON (subject) subject, expected, observed,
			       -- What does not fit is cut to the range: a run must not fail because an amount is absurd.
			       CASE WHEN delta IS NOT NULL
			            THEN greatest(least(delta, 9223372036854775807), -9223372036854775808)::bigint END, currency
			  FROM (%s) f (subject, expected, observed, delta, currency)
			 ORDER BY subject, currency LIMIT %d`, c.query, maxFindings), args)
		if err != nil {
			return nil, nil, fmt.Errorf("check %s: %w", c.code, err)
		}
		found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (billing.Item, error) {
			i := billing.Item{Code: c.code, SubjectType: c.subject, Severity: billing.SeverityCritical}
			var expected, observed json.RawMessage // a number in it may be too long for a float64
			var currency *string
			err := row.Scan(&i.SubjectID, &expected, &observed, &i.DeltaMicros, &currency)
			i.Expected, i.Observed = expected, observed
			if i.DeltaMicros != nil && currency != nil {
				i.Currency = *currency
			}
			return i, err
		})
		if err != nil {
			return nil, nil, fmt.Errorf("check %s: %w", c.code, err)
		}
		items = append(items, found...)
		if len(found) == maxFindings {
			truncated = append(truncated, c.code)
		}
	}
	return items, truncated, nil
}
