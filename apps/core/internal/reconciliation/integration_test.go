//go:build integration

package reconciliation

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/rtlbd/bdrouter/apps/core/internal/aigateway"
	"github.com/rtlbd/bdrouter/apps/core/internal/billing"
	"github.com/rtlbd/bdrouter/apps/core/internal/catalog"
	"github.com/rtlbd/bdrouter/apps/core/internal/devseed"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/database"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
	"github.com/rtlbd/bdrouter/apps/core/internal/pricing"
	"github.com/rtlbd/bdrouter/apps/core/migrations/migrationstest"
)

// gateway answers the question about lost evidence.
type gateway struct {
	dropped int64
	err     error
}

func (g *gateway) EvidenceHealth(context.Context) (aigateway.EvidenceHealth, error) {
	return aigateway.EvidenceHealth{DroppedRecords: g.dropped}, g.err
}

type syncBuffer struct {
	mu     sync.Mutex
	buffer bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buffer.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buffer.String()
}

// fixture is a seeded database with one request in each of the ordinary states: settled,
// released, released with absorbed cost, and in flight.
type fixture struct {
	t        *testing.T
	pool     *pgxpool.Pool // the role of the worker, as in production
	root     *pgx.Conn     // a superuser for whom no trigger or foreign key exists
	service  *Service
	gateway  *gateway
	registry *prometheus.Registry
	logs     *syncBuffer

	app     *pgxpool.Pool    // the role of the edge
	billing *billing.Billing // the edge
	jobs    *billing.Billing // the worker
	request billing.Request
	prices  pricing.Versions

	settled, released, absorbed, inFlight uuid.UUID
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	roles := migrationstest.New(t)
	pepper := config.NewSecret(strings.Repeat("dev-only-pepper-", 4))
	key, err := devseed.Run(t.Context(), migrationstest.Connect(t, roles.Owner), pepper)
	if err != nil {
		t.Fatal(err)
	}
	open := func(db config.Database) *pgxpool.Pool {
		pool, err := database.OpenPool(t.Context(), db)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(pool.Close)
		return pool
	}
	pool := open(roles.Worker)
	app := open(roles.App)
	f := &fixture{
		t: t, pool: pool, app: app, root: migrationstest.Connect(t, roles.Owner), gateway: &gateway{},
		registry: prometheus.NewRegistry(), logs: &syncBuffer{}, billing: billing.New(app), jobs: billing.New(pool),
	}
	// Every way to break a rule must be open, also the ways that the database closes to Core.
	f.exec("SET ROLE NONE")
	f.exec("SET session_replication_role = replica")
	f.service = New(pool, f.gateway, config.Intervals{
		Sweeper: 30 * time.Second, Outbox: 20 * time.Millisecond, Reconciliation: 50 * time.Millisecond,
	}, slog.New(slog.NewTextHandler(f.logs, nil)), f.registry)

	var keyID, orgID uuid.UUID
	err1 := pool.QueryRow(t.Context(), "SELECT id, org_id FROM api_keys WHERE key_prefix = $1", key.Prefix()).Scan(&keyID, &orgID)
	route, err2 := catalog.Catalog{Pool: pool}.ChatRoute(t.Context(), "mock-chat-1")
	funds, err3 := f.billing.Wallet(t.Context(), orgID)
	var err4, err5 error
	f.prices, err4 = pricing.Book{Pool: pool}.Current(t.Context(), route.ModelID, route.ProviderModelID, funds.Currency, time.Hour)
	quote, err5 := f.prices.Quote(pricing.InputEstimate{ASCIIBytes: 300, TextParts: 1}, 100, 500)
	if err := errors.Join(err1, err2, err3, err4, err5); err != nil {
		t.Fatal(err)
	}
	f.request = billing.Request{
		OrgID: orgID, APIKeyID: keyID, ModelID: route.ModelID, ProviderModelID: route.ProviderModelID,
		GatewayProfileID: route.GatewayProfileID, GatewayInstance: route.GatewayInstance, WalletID: funds.ID,
		Quote: quote, Lease: time.Minute,
	}
	f.settled, f.released, f.absorbed, f.inFlight = f.settle(), f.dispatch(), f.dispatch(), f.dispatch()
	used := f.priced(80, 50)
	failed := billing.Result{Outcome: billing.OutcomeUpstreamError}
	if err := errors.Join(f.billing.Release(t.Context(), f.released, failed, nil),
		f.billing.Release(t.Context(), f.absorbed, failed, &used)); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *fixture) priced(input, output int64) billing.Priced {
	p, err := billing.Price(f.prices, aigateway.Usage{InputTokens: input, OutputTokens: output, TotalTokens: input + output})
	if err != nil {
		f.t.Error(err)
	}
	return p
}

// dispatch admits a request and marks it as dispatched.
func (f *fixture) dispatch() uuid.UUID { return f.dispatchFor(time.Hour) }

func (f *fixture) dispatchFor(expiry time.Duration) uuid.UUID {
	r := f.request
	r.Lease, r.Expiry = min(r.Lease, expiry), expiry
	r.ID, r.AttemptID = ids.New(), ids.New()
	if err := errors.Join(f.billing.Reserve(f.t.Context(), r), f.billing.Start(f.t.Context(), r.ID)); err != nil {
		f.t.Error(err)
	}
	return r.ID
}

func (f *fixture) settle() uuid.UUID {
	id := f.dispatch()
	if _, err := f.billing.Settle(f.t.Context(), id, f.priced(80, 50),
		billing.Result{Outcome: billing.OutcomeSuccess, HTTPStatus: 200}); err != nil {
		f.t.Error(err)
	}
	return id
}

// exec executes statements as the superuser. The placeholders $settled and so on stand for the
// ids of the fixture.
func (f *fixture) exec(statements ...string) {
	f.t.Helper()
	for _, statement := range statements {
		if _, err := f.root.Exec(f.t.Context(), f.fill(statement)); err != nil {
			f.t.Fatalf("%v\n%s", err, statement)
		}
	}
}

func (f *fixture) fill(text string) string {
	return strings.NewReplacer("$settled", "'"+f.settled.String()+"'", "$released", "'"+f.released.String()+"'",
		"$absorbed", "'"+f.absorbed.String()+"'", "$inflight", "'"+f.inFlight.String()+"'",
		"$capture", "(SELECT ledger_transaction_id FROM usage_records WHERE request_id = '"+f.settled.String()+"')").Replace(text)
}

func value[T any](f *fixture, sql string) T {
	f.t.Helper()
	var v T
	if err := f.root.QueryRow(f.t.Context(), f.fill(sql)).Scan(&v); err != nil {
		f.t.Fatalf("%v\n%s", err, sql)
	}
	return v
}

// round runs both levels and fails the test when one of them does not succeed.
func (f *fixture) round() {
	f.t.Helper()
	for _, l := range levels {
		if err := f.service.run(f.t.Context(), l); err != nil {
			f.t.Fatalf("%s: %v", l.kind, err)
		}
	}
}

// forgetFullRuns makes the next round a full one.
func (f *fixture) forgetFullRuns() {
	f.exec("UPDATE reconciliation_runs SET window_end = window_end - interval '25 hours' WHERE window_start = 'epoch'")
}

// open lists the open items.
func (f *fixture) open() string {
	f.t.Helper()
	return value[string](f, `SELECT coalesce(string_agg(concat_ws(' ', code, delta_micros, currency), ', ' ORDER BY code, id), '')
	                           FROM reconciliation_items WHERE status = 'open'`)
}

func (f *fixture) metric(name, label string) float64 {
	f.t.Helper()
	families, err := f.registry.Gather()
	if err != nil {
		f.t.Fatal(err)
	}
	for _, family := range families {
		for _, m := range family.GetMetric() {
			if family.GetName() == name && (label == "" || m.GetLabel()[0].GetValue() == label) {
				return m.GetCounter().GetValue() + m.GetGauge().GetValue()
			}
		}
	}
	return 0
}

func (f *fixture) alerts(event string) float64 {
	return f.metric("bdrouter_reconciliation_alerts_total", event)
}

// post writes a ledger transaction and moves the wallet along, as a correct posting does.
const post = `
WITH amount AS (SELECT %[4]d::bigint AS n), wallet AS (
    UPDATE wallets SET balance_micros = balance_micros - n FROM amount RETURNING wallets.id, org_id, balance_micros),
header AS (
    INSERT INTO ledger_transactions (id, type, idempotency_key, org_id, reference_type, reference_id, created_by, created_xid)
    SELECT '%[1]s', '%[2]s', 'test:%[1]s', org_id, 'inference_request', %[3]s,
           %[5]s, '0' FROM wallet)
INSERT INTO ledger_entries (id, transaction_id, account_id, direction, amount_micros, currency, wallet_balance_after_micros)
SELECT '%[6]s'::uuid, '%[1]s'::uuid, a.id, 'debit', n, 'BDT', balance_micros
  FROM amount, wallet JOIN ledger_accounts a ON a.wallet_id = wallet.id
 UNION ALL
SELECT '%[7]s', '%[1]s', a.id, 'credit', n, 'BDT', NULL FROM amount, ledger_accounts a WHERE a.kind = 'revenue_usage'`

func posting(kind, reference, staff string) string {
	return fmt.Sprintf(post, ids.New(), kind, reference, 5, staff, ids.New(), ids.New())
}

// Whoever has taken over the edge can write a balance, because a request changes it. He cannot keep the
// worker from finding that: the first finding is not his, and no run is.
func TestTheEdgeCannotHideABalance(t *testing.T) {
	f := newFixture(t)
	f.round()
	for _, c := range []struct{ statement, code string }{
		{"UPDATE wallets SET balance_micros = balance_micros + 7", ""},
		{"INSERT INTO reconciliation_items (id, code, subject_type, subject_id, severity) SELECT gen_random_uuid(), 'wallet_balance_mismatch', 'wallet', id::text, 'info' FROM wallets", "23514"},
		{"UPDATE reconciliation_runs SET status = 'failed', finished_at = now()", "42501"},
		{"INSERT INTO reconciliation_runs (id, kind, window_start, window_end) VALUES (gen_random_uuid(), 'ledger_integrity', 'epoch', now() + interval '1 year')", "42501"},
		{"INSERT INTO ledger_balance_checkpoints SELECT account_id, id, 7, 'BDT' FROM ledger_entries LIMIT 1", "42501"},
		{"DELETE FROM outbox_events", "42501"},
	} {
		_, err := f.app.Exec(t.Context(), c.statement)
		code := ""
		if pgErr := (*pgconn.PgError)(nil); errors.As(err, &pgErr) {
			code = pgErr.Code
		} else if err != nil {
			t.Fatal(err)
		}
		if code != c.code {
			t.Errorf("%s: %v, want the code %q", c.statement, err, c.code)
		}
	}
	f.forgetFullRuns() // a day later
	f.round()
	if got := f.open(); got != "wallet_balance_mismatch 7 BDT" {
		t.Errorf("open: %q", got)
	}
}

// Amounts at the end of the range make a finding and not a run that fails every time.
func TestTheEdgeCannotStopARunWithAnAmount(t *testing.T) {
	f := newFixture(t)
	_, err := f.app.Exec(t.Context(), `
		WITH header AS (
		    INSERT INTO ledger_transactions (id, type, idempotency_key, org_id, reference_type, reference_id)
		    SELECT gen_random_uuid(), 'usage_capture', 'huge', org_id, 'inference_request', gen_random_uuid() FROM wallets RETURNING id)
		INSERT INTO ledger_entries (id, transaction_id, account_id, direction, amount_micros, currency, wallet_balance_after_micros)
		SELECT gen_random_uuid(), header.id, a.id, v.direction, 9223372036854775807, 'BDT', v.after
		  FROM header, ledger_accounts a
		  JOIN (VALUES ('customer_wallet', 'debit', 9223372036854775807), ('revenue_usage', 'credit', NULL)) v (kind, direction, after)
		    ON v.kind = a.kind`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.app.Exec(t.Context(), "UPDATE wallets SET balance_micros = 9223372036854775807"); err != nil {
		t.Fatal(err)
	}
	f.round()
	if got := f.open(); got != "capture_without_usage, wallet_balance_mismatch 9223372036854775807 BDT" {
		t.Errorf("open: %q", got)
	}
}

func TestEveryViolationIsFoundOnce(t *testing.T) {
	const (
		staff   = "(SELECT id FROM staff_users)"
		entries = "ledger_entries WHERE transaction_id = $capture"
		ofUsage = "UPDATE usage_records SET %s WHERE request_id = $settled"
	)
	for name, c := range map[string]struct {
		break_ []string
		want   string // the open items, with their deltas
		detail string // part of the observed values
	}{
		"nothing": {nil, "", ""},

		"I1: an entry with another amount": {
			[]string{"UPDATE ledger_entries SET amount_micros = amount_micros - 1 WHERE transaction_id = $capture AND direction = 'credit'"},
			"ledger_unbalanced 1 BDT", `"net_micros": 1`},
		"I1: balanced over two currencies only": {
			[]string{"UPDATE ledger_entries SET currency = 'USD' WHERE transaction_id = $capture AND direction = 'credit'"},
			"ledger_unbalanced 87500 BDT", ""},
		"I1: a header without entries": {
			[]string{"INSERT INTO ledger_transactions (id, type, idempotency_key, reference_type, created_xid) VALUES ('" +
				ids.New().String() + "', 'payout', 'empty', 'test', '0')"},
			"ledger_unbalanced", `"entries": 0`},

		"I2: the wallet has more than the ledger": {
			[]string{"UPDATE wallets SET balance_micros = balance_micros + 5"}, "wallet_balance_mismatch 5 BDT", ""},
		"I2: a posting is gone": {
			[]string{"DELETE FROM " + entries, "DELETE FROM ledger_transactions WHERE id = $capture"},
			"usage_without_capture 87500 BDT, wallet_balance_mismatch -87500 BDT", ""},
		"I2: an entry carries a wrong balance": {
			[]string{"UPDATE ledger_entries SET wallet_balance_after_micros = wallet_balance_after_micros + 1 WHERE transaction_id = $capture AND direction = 'debit'"},
			"wallet_balance_mismatch 0 BDT", `"breaks_in_entry_balances": 4`},
		"I2: an entry carries no balance": {
			[]string{"UPDATE ledger_entries SET wallet_balance_after_micros = NULL WHERE transaction_id = $capture"},
			"wallet_balance_mismatch 0 BDT", ""},
		"I2: a wallet without an account": {
			[]string{"DELETE FROM ledger_accounts WHERE kind = 'customer_wallet'"},
			"capture_amount_mismatch -87500 BDT, wallet_balance_mismatch 499912500 BDT", ""},

		"I3: the wallet reserves more than its holds": {
			[]string{"UPDATE wallets SET reserved_micros = reserved_micros + 7"}, "wallet_reserved_mismatch 7 BDT", ""},
		"I3: a hold was closed without the wallet": {
			[]string{"UPDATE wallet_reservations SET status = 'released', closed_by = 'worker', closed_at = now() WHERE request_id = $inflight",
				"UPDATE inference_requests SET status = 'released', outcome = 'timeout' WHERE id = $inflight"},
			"wallet_reserved_mismatch 166688 BDT", ""},

		"I4: settled without usage": {
			[]string{"DELETE FROM usage_records WHERE request_id = $settled"},
			"capture_without_usage, request_without_usage", ""},
		"I4: released with a charge": {
			[]string{"UPDATE inference_requests SET status = 'released' WHERE id = $settled"},
			"hold_request_mismatch 0 BDT, unexpected_usage 87500 BDT", `"status": "released"`},
		"I4: usage of an open request": {
			[]string{"UPDATE inference_requests SET status = 'in_flight' WHERE id = $settled"},
			"request_never_closed, unexpected_usage 87500 BDT", ""},
		"I4: usage of no request": {
			[]string{"DELETE FROM inference_requests WHERE id = $settled"}, "unexpected_usage 87500 BDT", `"status": null`},

		"I5: a hold past its expiry and its lease": {
			[]string{"UPDATE wallet_reservations SET expires_at = now() - interval '91 seconds', lease_until = now() - interval '91 seconds' WHERE request_id = $inflight"},
			"hold_overdue", `"request_status": "in_flight"`},
		"I5: a live lease after the expiry": {
			[]string{"UPDATE wallet_reservations SET expires_at = now() - interval '1 hour' WHERE request_id = $inflight"}, "", ""},
		"I5: the sweeper still has time": {
			[]string{"UPDATE wallet_reservations SET expires_at = now() - interval '1 hour', lease_until = now() - interval '60 seconds' WHERE request_id = $inflight"},
			"", ""},
		"stuck: in flight, and the hold is closed": {
			[]string{"UPDATE inference_requests SET status = 'in_flight' WHERE id = $released"}, "request_never_closed", `"hold": "released"`},
		"stuck: settling, and the hold is closed": {
			[]string{"UPDATE inference_requests SET status = 'settling', settle_after = now() WHERE id = $released"}, "request_never_closed", ""},
		"stuck: reserved without a hold": {
			[]string{"DELETE FROM wallet_reservations WHERE request_id = $released", "UPDATE inference_requests SET status = 'reserved' WHERE id = $released"},
			"request_never_closed", `"hold": null`},

		"hold: captured with another amount": {
			[]string{"UPDATE wallet_reservations SET captured_micros = captured_micros - 2 WHERE request_id = $settled"},
			"hold_request_mismatch -2 BDT", `"captured_micros": 87498`},
		"hold: captured, and the request is released": {
			[]string{"UPDATE wallet_reservations SET status = 'captured', captured_micros = 9, closed_by = 'worker' WHERE request_id = $released"},
			"hold_request_mismatch", `"hold": "captured"`},
		"hold: given back, and the request is settled": {
			[]string{"UPDATE wallet_reservations SET status = 'released', captured_micros = NULL WHERE request_id = $settled"},
			"hold_request_mismatch", `"hold": "released"`},
		"hold: gone": {
			[]string{"DELETE FROM wallet_reservations WHERE request_id = $released"}, "hold_request_mismatch", `"hold": null`},

		"I7: the usage names another posting": {
			[]string{fmt.Sprintf(ofUsage, "ledger_transaction_id = (SELECT id FROM ledger_transactions WHERE type = 'goodwill_credit')")},
			"capture_without_usage, usage_without_capture 87500 BDT", ""},
		"I7: a second capture": {
			[]string{posting("usage_capture", "$settled", "NULL")}, "capture_without_usage", ""},
		"I7: a capture of no request": {
			[]string{posting("usage_capture", "gen_random_uuid()", "NULL")}, "capture_without_usage", ""},
		"I7: another amount": {
			[]string{fmt.Sprintf(ofUsage, "charge_micros = charge_micros + 1")}, "capture_amount_mismatch -1 BDT, hold_request_mismatch -1 BDT", ""},
		"I7: the wallet of another organization": {
			[]string{fmt.Sprintf(ofUsage, "org_id = gen_random_uuid()")}, "capture_amount_mismatch -87500 BDT", ""},

		"I8: negative": {
			[]string{"ALTER TABLE wallets DROP CONSTRAINT wallets_non_refundable_micros_check", "UPDATE wallets SET non_refundable_micros = -3"},
			"non_refundable_negative -3 BDT", ""},

		// No constraint of the database refuses the first and the second.
		"I9: a chargeback without an approval": {[]string{posting("chargeback", "NULL", "NULL")}, "posting_without_approval", ""},
		"I9: a top-up by staff alone":          {[]string{posting("topup", "NULL", staff)}, "posting_without_approval", ""},
		"I9: a top-up after a claim":           {[]string{posting("topup", "NULL", "NULL")}, "", ""},
		"I9: every type that needs an approval": {
			append([]string{"ALTER TABLE ledger_transactions DROP CONSTRAINT ledger_transactions_approval_check",
				"ALTER TABLE ledger_transactions DROP CONSTRAINT ledger_transactions_reversal_check"},
				posting("adjustment", "NULL", staff), posting("refund", "NULL", staff), posting("writeoff", "NULL", staff),
				posting("reversal", "NULL", staff), posting("goodwill_credit", "NULL", staff)),
			strings.TrimSuffix(strings.Repeat("posting_without_approval, ", 5), ", "), ""},
		"I9: an approval that is not approved": {
			[]string{"UPDATE approval_requests SET status = 'cancelled' WHERE kind = 'goodwill_credit'"},
			"posting_without_approval", `"approval_status": "cancelled"`},
		"I9: an approval of another kind": {
			[]string{"UPDATE approval_requests SET kind = 'refund' WHERE kind = 'goodwill_credit'"}, "posting_without_approval", ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			f.round()
			if got := f.open(); got != "" {
				t.Fatalf("a clean database has the items %s", got)
			}
			f.exec(c.break_...)
			f.round() // incremental
			if got := f.open(); got != c.want {
				t.Errorf("incremental: got  %s\nwant %s", got, c.want)
			}
			before := f.alerts("item_opened")
			if want := value[float64](f, "SELECT count(*) FROM reconciliation_items WHERE severity = 'critical' AND run_id IS NOT NULL"); before != want {
				t.Errorf("%v alerts for %v items", before, want)
			}
			if observed := value[string](f, "SELECT coalesce(string_agg(observed::text, ' '), '') FROM reconciliation_items"); !strings.Contains(observed, c.detail) {
				t.Errorf("observed %s", observed)
			}
			// Further runs of both sizes see the same and open nothing.
			f.round()
			f.forgetFullRuns()
			f.round()
			if got := f.open(); got != c.want || f.alerts("item_opened") != before {
				t.Errorf("after further runs: %s, %v alerts", got, f.alerts("item_opened"))
			}
			// A full run alone finds it too, after a person has closed the items.
			f.exec("UPDATE reconciliation_items SET status = 'resolved', resolved_at = now()")
			f.forgetFullRuns()
			f.round()
			if got := f.open(); got != c.want {
				t.Errorf("full: got  %s\nwant %s", got, c.want)
			}
			if got := value[string](f, `SELECT string_agg(DISTINCT status, ',') || count(*) FILTER (WHERE window_start = 'epoch')
			                              FROM reconciliation_runs`); got != "succeeded6" {
				t.Errorf("runs: %s", got)
			}
		})
	}
}

// The window of an incremental run is a range of ids. A request that is settled days after it
// began is outside of it; its event brings the check.
func TestTheOutboxFindsWhatTheWindowMisses(t *testing.T) {
	f := newFixture(t)
	f.round()
	old := firstID(time.Now().Add(-48 * time.Hour)).String()
	f.exec(
		"UPDATE inference_requests SET id = '"+old+"', status = 'settled', outcome = 'success' WHERE id = $released",
		"UPDATE wallet_reservations SET request_id = '"+old+"', status = 'captured', captured_micros = 0 WHERE request_id = $released")
	f.round()
	if got := f.open(); got != "" {
		t.Fatalf("the incremental run found %s", got)
	}
	f.event("request_settled", `{"request_id": "`+old+`"}`, "")
	f.service.consumeOutbox(t.Context())
	if got := f.open(); got != "request_without_usage" {
		t.Errorf("the event found %q", got)
	}
	if f.alerts("item_opened") != 1 || !strings.Contains(f.logs.String(), "subject_id="+old) {
		t.Errorf("alerts: %s", f.logs.String())
	}
	f.exec("DELETE FROM reconciliation_items")
	f.forgetFullRuns()
	f.round()
	if got := f.open(); got != "request_without_usage" {
		t.Errorf("the full run found %q", got)
	}
}

// TestTrafficCausesNoFindings runs both levels, in both sizes and with moving checkpoints, and
// the outbox while requests are closed in every way that Core knows, as fast as the database allows.
func TestTrafficCausesNoFindings(t *testing.T) {
	f := newFixture(t)
	f.service.settledAfter, f.service.checkpointEntries = 2*time.Second, 1
	f.service.intervals.Sweeper = 0
	var (
		traffic, checks sync.WaitGroup
		stop            atomic.Bool
		closed, rounds  atomic.Int64
	)
	for range 8 {
		traffic.Go(func() {
			for !stop.Load() && closed.Load() < 4000 { // the wallet lasts for more than that
				var id uuid.UUID
				var err error
				switch rand.IntN(6) {
				case 0: // the sweeper, and later the worker with evidence
					id = f.dispatchFor(time.Millisecond)
					time.Sleep(2 * time.Millisecond)
					err = f.jobs.Expire(t.Context(), id, time.Hour)
				case 1: // the worker
					id = f.dispatch()
					err = f.billing.Defer(t.Context(), id, billing.Deferral{
						Rule: billing.RuleProviderUsageOnly, Cause: billing.CauseConnectionLost, Grace: time.Hour})
				case 2:
					id = f.dispatch()
					err = f.billing.Release(t.Context(), id, billing.Result{Outcome: billing.OutcomeTimeout}, nil)
				case 3:
					id = f.dispatch()
					p := f.priced(rand.Int64N(200), rand.Int64N(100))
					err = f.billing.Release(t.Context(), id, billing.Result{Outcome: billing.OutcomeUpstreamError}, &p)
				default: // sometimes above the hold
					id = f.dispatch()
					_, err = f.billing.Settle(t.Context(), id, f.priced(rand.Int64N(500), rand.Int64N(100)),
						billing.Result{Outcome: billing.OutcomeSuccess})
				}
				if err != nil {
					t.Error(err)
				}
				closed.Add(1)
			}
		})
	}
	recovered := map[billing.Queue]int{}
	settleLate := func() {
		if _, err := f.pool.Exec(t.Context(), "UPDATE inference_requests SET settle_after = now() WHERE settle_after > now()"); err != nil {
			t.Error(err)
		}
		for _, queue := range []billing.Queue{billing.QueueParked, billing.QueueExpired} {
			claims, err := f.jobs.Claim(t.Context(), queue, 1000)
			if err != nil {
				t.Error(err)
			}
			for _, c := range claims {
				if rand.IntN(4) == 0 && queue == billing.QueueParked {
					err = f.jobs.ReleaseClaim(t.Context(), c, billing.Result{Outcome: billing.OutcomeGatewayError}, nil)
				} else {
					_, err = f.jobs.SettleClaim(t.Context(), c, f.priced(80, 50), billing.Result{Outcome: billing.OutcomeSuccess})
				}
				if err != nil {
					t.Error(err)
				}
				recovered[queue]++
			}
		}
	}
	checks.Go(func() {
		for !stop.Load() {
			settleLate()
		}
	})
	for range 2 { // as two workers would
		checks.Go(func() {
			for !stop.Load() {
				for _, l := range levels {
					if err := f.service.run(t.Context(), l); err != nil {
						t.Error(err)
					}
				}
				if rounds.Add(1)%3 == 0 { // the next one is a full run
					if _, err := f.pool.Exec(t.Context(), "UPDATE reconciliation_runs SET status = 'failed' WHERE window_start = 'epoch' AND status = 'succeeded'"); err != nil {
						t.Error(err)
					}
				}
			}
		})
	}
	checks.Go(func() {
		for !stop.Load() {
			f.service.consumeOutbox(t.Context())
		}
	})
	time.Sleep(8 * time.Second)
	stop.Store(true)
	traffic.Wait()
	checks.Wait()
	settleLate()
	f.service.consumeOutbox(t.Context())
	f.forgetFullRuns()
	f.round()

	// The other items are those of settlement: expired holds, late captures and releases.
	if got := value[string](f, `SELECT coalesce(string_agg(concat_ws(' ', code, observed, expected), E'\n'), '')
	                              FROM reconciliation_items WHERE severity = 'critical' OR run_id IS NOT NULL`); got != "" {
		t.Errorf("false findings:\n%.2000s", got)
	}
	summary := value[string](f, `SELECT concat_ws(' ', count(*) FILTER (WHERE window_start = 'epoch') > 2, count(*) FILTER (WHERE window_start > 'epoch') > 2,
	                                              (SELECT count(*) > 2 FROM ledger_balance_checkpoints), (SELECT count(*) FROM outbox_events WHERE processed_at IS NULL))
	                               FROM reconciliation_runs`)
	if summary != "t t t 0" || closed.Load() < 100 || recovered[billing.QueueParked] == 0 || recovered[billing.QueueExpired] == 0 {
		t.Errorf("full runs, incremental runs, checkpoints, pending events: %s; %d requests", summary, closed.Load())
	}
	t.Logf("%d requests, %v of them recovered, during %d rounds, %d checkpoints", closed.Load(), recovered, rounds.Load(), value[int](f, "SELECT count(*) FROM ledger_balance_checkpoints"))
}

// The traffic above cannot tell whether two statements of a run see the same moment. This can.
func TestARunReadsOneMoment(t *testing.T) {
	f := newFixture(t)
	const books = `SELECT concat_ws(' ', (SELECT balance_micros || ' ' || reserved_micros FROM wallets),
	                                (SELECT count(*) FROM ledger_entries), (SELECT count(*) FROM usage_records))`
	err := f.service.read(t.Context(), func(ctx context.Context, snapshot pgx.Tx) error {
		var before, after string
		if err := snapshot.QueryRow(ctx, books).Scan(&before); err != nil {
			return err
		}
		f.settle()
		if err := snapshot.QueryRow(ctx, books).Scan(&after); err != nil {
			return err
		}
		if now := value[string](f, books); before != after || now == before {
			t.Errorf("the snapshot moved from %s to %s; the database is at %s", before, after, now)
		}
		_, err := snapshot.Exec(ctx, "UPDATE wallets SET balance_micros = 0")
		return err
	})
	if err == nil || !strings.Contains(err.Error(), "read-only transaction") {
		t.Errorf("a write in a snapshot: %v", err)
	}
}

// Two processes with different clocks can give ids that do not follow the order of the postings.
func TestIDsOutOfOrderAreNoFinding(t *testing.T) {
	f := newFixture(t)
	f.service.settledAfter, f.service.checkpointEntries = 0, 1
	f.settle()
	f.round()
	f.settle()
	f.settle()
	// Two charges of the same amount: exchanging their balances is exchanging their ids.
	f.exec(`UPDATE ledger_entries e SET wallet_balance_after_micros = 2 * middle.balance - e.wallet_balance_after_micros
	          FROM (SELECT avg(wallet_balance_after_micros)::bigint AS balance, array_agg(id) AS both
	                  FROM (SELECT * FROM ledger_entries WHERE direction = 'debit' AND wallet_balance_after_micros IS NOT NULL
	                         ORDER BY id DESC LIMIT 2) newest) middle
	         WHERE e.id = ANY (middle.both)`)
	const checkpoints = "SELECT string_agg(balance_micros::text, ' ' ORDER BY as_of_entry_id) FROM ledger_balance_checkpoints"
	f.round()
	if got := f.open() + value[string](f, checkpoints); got != "499825000" {
		t.Errorf("items and checkpoints: %s", got)
	}
	f.settle()
	f.round()
	f.round()
	if got := f.open() + value[string](f, checkpoints); got != "499825000 499562500" {
		t.Errorf("items and checkpoints: %s", got)
	}
}

// Charges of the same amount can hide that ids are out of order: with the order of three of them
// reversed, the middle one carries the right sum, but not the sum of the entries before it.
func TestNoCheckpointBetweenIDsOutOfOrder(t *testing.T) {
	f := newFixture(t)
	f.service.settledAfter, f.service.checkpointEntries = 0, 1
	f.settle()
	f.round()
	for range 3 {
		f.settle()
	}
	f.exec(`UPDATE ledger_entries e SET wallet_balance_after_micros = 2 * middle.balance - e.wallet_balance_after_micros
	          FROM (SELECT avg(wallet_balance_after_micros)::bigint AS balance, array_agg(id) AS all_three
	                  FROM (SELECT * FROM ledger_entries WHERE direction = 'debit' AND wallet_balance_after_micros IS NOT NULL
	                         ORDER BY id DESC LIMIT 3) newest) middle
	         WHERE e.id = ANY (middle.all_three)`)
	for range 3 {
		f.round()
	}
	if got := f.open(); got != "" {
		t.Errorf("false findings: %s", got)
	}
	f.settle() // here the entries before and after are the same again
	f.round()
	f.round()
	f.forgetFullRuns()
	f.round()
	const newest = "SELECT balance_micros::text FROM ledger_balance_checkpoints ORDER BY as_of_entry_id DESC LIMIT 1"
	if got := f.open() + value[string](f, newest); got != "499475000" {
		t.Errorf("items and the last checkpoint: %s", got)
	}
}

func TestCheckpoints(t *testing.T) {
	f := newFixture(t)
	latest := func() string {
		return value[string](f, "SELECT coalesce((SELECT balance_micros::text FROM ledger_balance_checkpoints ORDER BY as_of_entry_id DESC LIMIT 1), 'none')")
	}
	f.round()
	if got := latest(); got != "none" {
		t.Errorf("a checkpoint at an entry that is younger than its horizon: %s", got)
	}
	f.service.settledAfter = 0
	f.forgetFullRuns()
	f.round()
	if got := latest(); got != "499912500" {
		t.Errorf("full run: %s", got)
	}
	f.settle()
	f.round()
	if got := latest(); got != "499912500" {
		t.Errorf("one entry is no reason for a checkpoint: %s", got)
	}
	f.service.checkpointEntries = 1
	f.round()
	if got := latest(); got != "499825000" {
		t.Errorf("incremental run: %s", got)
	}

	// The incremental run starts at the checkpoint, so a change behind it is for the full run.
	const last = "(SELECT max(as_of_entry_id::text)::uuid FROM ledger_balance_checkpoints)"
	f.exec("UPDATE ledger_entries SET amount_micros = amount_micros + 1 WHERE id = (SELECT id FROM ledger_entries WHERE wallet_balance_after_micros IS NOT NULL ORDER BY id LIMIT 1)")
	f.round()
	if got := f.open(); got != "" {
		t.Errorf("incremental: %s", got)
	}
	f.exec("DELETE FROM reconciliation_items")
	f.forgetFullRuns()
	f.round()
	if got := f.open(); got != "checkpoint_mismatch -1 BDT, ledger_unbalanced -1 BDT, wallet_balance_mismatch -1 BDT" {
		t.Errorf("full: %s", got)
	}
	f.exec("UPDATE ledger_entries SET amount_micros = amount_micros - 1 WHERE id = (SELECT id FROM ledger_entries WHERE wallet_balance_after_micros IS NOT NULL ORDER BY id LIMIT 1)",
		"DELETE FROM reconciliation_items")

	// A wrong checkpoint breaks the incremental check, and the full run names the cause.
	f.exec("UPDATE ledger_balance_checkpoints SET balance_micros = balance_micros + 9 WHERE as_of_entry_id = " + last)
	f.round()
	if got := f.open(); got != "wallet_balance_mismatch -9 BDT" {
		t.Errorf("incremental with a wrong checkpoint: %s", got)
	}
	f.forgetFullRuns()
	f.round()
	if got := f.open(); got != "checkpoint_mismatch 9 BDT, wallet_balance_mismatch -9 BDT" {
		t.Errorf("full with a wrong checkpoint: %s", got)
	}
}

func TestWindowsLeaveNoGap(t *testing.T) {
	f := newFixture(t)
	windows := func() string {
		return value[string](f, `
			SELECT string_agg(concat_ws(' ', CASE WHEN window_start = 'epoch' THEN 'full' WHEN window_start = before THEN 'next' ELSE 'gap' END, status), ', ' ORDER BY id)
			  FROM (SELECT *, (SELECT max(b.window_end) FROM reconciliation_runs b WHERE b.kind = r.kind AND b.status = 'succeeded' AND b.id < r.id) AS before
			          FROM reconciliation_runs r WHERE kind = 'ledger_integrity') r`)
	}
	ledger := levels[0]
	f.round()
	f.round()
	f.exec("ALTER TABLE ledger_accounts RENAME TO away")
	if err := f.service.run(t.Context(), ledger); err == nil {
		t.Error("the run succeeded")
	}
	f.service.reconcile(t.Context())
	f.exec("ALTER TABLE away RENAME TO ledger_accounts")
	if f.alerts("run_failed") != 1 || !strings.Contains(f.logs.String(), "job=ledger_integrity") {
		t.Errorf("alerts: %s", f.logs.String())
	}
	f.round()
	if got := windows(); got != "full succeeded, next succeeded, next failed, next failed, next succeeded" {
		t.Error(got)
	}
	f.forgetFullRuns()
	f.exec("UPDATE reconciliation_runs SET status = 'running', finished_at = NULL, started_at = now() - interval '2 hours' WHERE status = 'failed'")
	f.round()
	if got := windows(); !strings.HasSuffix(got, "next succeeded, full succeeded") || strings.Contains(got, "running") {
		t.Error(got)
	}
	// A run that the end of the process cuts off is no alert.
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	f.service.reconcile(ended)
	if f.alerts("run_failed") != 1 {
		t.Errorf("alerts: %s", f.logs.String())
	}
}

// A defect that breaks everything must not fill the table and the log without a limit, and the
// limit must not be silent.
func TestFindingsAreLimited(t *testing.T) {
	f := newFixture(t)
	f.exec(fmt.Sprintf(`INSERT INTO ledger_transactions (id, type, idempotency_key, reference_type, created_xid)
	                    SELECT gen_random_uuid(), 'payout', n, 'test', '0' FROM generate_series(1, %d) n`, maxFindings+1))
	f.round()
	got := value[string](f, "SELECT concat_ws(' ', summary ->> 'opened', summary -> 'found', summary -> 'truncated') FROM reconciliation_runs WHERE kind = 'ledger_integrity'")
	if got != `1000 {"ledger_unbalanced": 1000} ["ledger_unbalanced"]` || !strings.Contains(f.logs.String(), "more than it reports") {
		t.Error(got)
	}
}

func TestLostEvidence(t *testing.T) {
	f := newFixture(t)
	level := levels[1]
	for i, c := range []struct {
		dropped int64
		err     error
		want    string // dropped_records, evidence_incomplete, evidence_unknown
	}{
		{0, nil, "0 false"},
		{3, nil, "3 true"},
		{3, nil, "3 false"},
		{0, errors.New("away"), "3 false true"},
		{5, nil, "5 true"},
		{1, nil, "1 true"}, // the gateway has restarted
		{1, nil, "1 false"},
	} {
		f.gateway.dropped, f.gateway.err = c.dropped, c.err
		if i == 3 {
			f.forgetFullRuns() // the value passes from one kind of window to the other
		}
		if err := f.service.run(t.Context(), level); err != nil {
			t.Fatal(err)
		}
		got := value[string](f, `SELECT concat_ws(' ', summary ->> 'dropped_records', summary ->> 'evidence_incomplete', summary ->> 'evidence_unknown')
		                           FROM reconciliation_runs ORDER BY id DESC LIMIT 1`)
		if got != c.want {
			t.Errorf("step %d: got %s, want %s", i, got, c.want)
		}
	}
	if n := f.alerts("evidence_incomplete"); n != 3 {
		t.Errorf("%v alerts", n)
	}
	if err := f.service.run(t.Context(), levels[0]); err != nil {
		t.Fatal(err)
	}
	if got := value[string](f, "SELECT summary::text FROM reconciliation_runs WHERE kind = 'ledger_integrity'"); strings.Contains(got, "evidence") {
		t.Errorf("a ledger run speaks of evidence: %s", got)
	}
}

// event inserts an outbox event that is as old as the given interval.
func (f *fixture) event(topic, payload, age string) uuid.UUID {
	f.t.Helper()
	id := ids.New()
	if age == "" {
		age = "0"
	}
	f.exec(fmt.Sprintf(`INSERT INTO outbox_events (id, topic, payload, created_at) VALUES ('%s', '%s', '%s', now() - interval '%s')`, id, topic, payload, age))
	return id
}

func TestOutbox(t *testing.T) {
	f := newFixture(t)
	f.exec("DELETE FROM outbox_events") // of the fixture
	state := func(id uuid.UUID) string {
		return value[string](f, fmt.Sprintf(`SELECT concat_ws(' ', attempts, processed_at IS NOT NULL, round(extract(epoch FROM available_at - now()) / 60))
		                                       FROM outbox_events WHERE id = '%s'`, id))
	}
	const keyTime = "SELECT coalesce((SELECT last_used_at = started_at FROM api_keys, inference_requests WHERE inference_requests.id = %s), false)"
	usedBy := func(request string) bool { return value[bool](f, fmt.Sprintf(keyTime, request)) }

	released := f.event("request_released", f.payload(f.released), "")
	f.service.consumeOutbox(t.Context())
	if got := state(released); got != "1 t 1" || !usedBy("$released") {
		t.Errorf("event %s, key used by the request: %v", got, usedBy("$released"))
	}
	// The events of older requests arrive later, and one is delivered again.
	f.event("request_settled", f.payload(f.settled), "")
	f.exec("UPDATE outbox_events SET processed_at = NULL, available_at = now()")
	f.service.consumeOutbox(t.Context())
	if got := state(released); got != "2 t 2" || !usedBy("$released") || f.open() != "" {
		t.Errorf("event %s, key used by the request: %v, items %s", got, usedBy("$released"), f.open())
	}

	// An event that nobody can process waits longer each time, holds up no other one, and is seen.
	broken := f.event("request_settled", `{"request_id": 5}`, "14 minutes")
	newer := f.event("request_released", f.payload(f.absorbed), "")
	f.service.consumeOutbox(t.Context())
	if got := state(broken) + ", " + state(newer); got != "1 f 1, 1 t 1" {
		t.Errorf("events: %s", got)
	}
	if f.alerts("outbox_stuck") != 0 || f.metric("bdrouter_outbox_pending", "") != 1 || f.metric("bdrouter_outbox_oldest_seconds", "") < 840 {
		t.Errorf("%v alerts, %v pending", f.alerts("outbox_stuck"), f.metric("bdrouter_outbox_pending", ""))
	}
	f.exec("UPDATE outbox_events SET created_at = created_at - interval '2 minutes', available_at = now(), attempts = 9 WHERE processed_at IS NULL")
	f.service.consumeOutbox(t.Context())
	f.service.consumeOutbox(t.Context())
	if got := state(broken); got != "10 f 64" || f.alerts("outbox_stuck") != 1 || !strings.Contains(f.logs.String(), "event_id="+broken.String()) {
		t.Errorf("event %s, %v alerts", got, f.alerts("outbox_stuck"))
	}

	// Without the database part of the work, the events stay.
	failing := f.event("request_settled", f.payload(f.settled), "")
	f.exec("ALTER TABLE usage_records RENAME TO away")
	f.service.consumeOutbox(t.Context())
	f.exec("ALTER TABLE away RENAME TO usage_records")
	if got := state(failing); got != "1 f 1" || f.alerts("run_failed") != 1 {
		t.Errorf("event %s, %v alerts", got, f.alerts("run_failed"))
	}

	// A full run deletes what was delivered long ago and nothing else.
	f.exec("UPDATE outbox_events SET processed_at = processed_at - interval '8 days' WHERE id = '"+released.String()+"'",
		"UPDATE outbox_events SET created_at = created_at - interval '30 days' WHERE processed_at IS NULL")
	f.round()
	if got := value[int](f, "SELECT count(*) FROM outbox_events"); got != 4 {
		t.Errorf("%d events are left", got)
	}
}

func (f *fixture) payload(request uuid.UUID) string {
	return `{"request_id": "` + request.String() + `"}`
}

// Several workers share a backlog that is larger than one batch: each event is taken once.
func TestWorkersShareTheOutbox(t *testing.T) {
	f := newFixture(t)
	f.exec("DELETE FROM outbox_events", `
		INSERT INTO outbox_events (id, topic, payload)
		SELECT gen_random_uuid(), 'request_settled', jsonb_build_object('request_id', $settled) FROM generate_series(1, 350)`)
	var workers sync.WaitGroup
	for range 4 {
		other := New(f.pool, f.gateway, f.service.intervals, f.service.log, prometheus.NewRegistry())
		workers.Go(func() { other.consumeOutbox(t.Context()) })
	}
	workers.Wait()
	f.service.consumeOutbox(t.Context()) // a worker stops when others hold what is left
	if got := value[string](f, "SELECT concat_ws(' ', count(*) FILTER (WHERE processed_at IS NOT NULL), max(attempts)) FROM outbox_events"); got != "350 1" {
		t.Error(got)
	}
}

// Two workers whose events name the same keys must lock them in the same order, or they end in a
// deadlock. While somebody holds one key, a worker holds exactly those that come before it.
func TestKeysAreLockedInOrder(t *testing.T) {
	f := newFixture(t)
	f.exec(`INSERT INTO api_keys SELECT (jsonb_populate_record(k, jsonb_build_object(
	            'id', gen_random_uuid(), 'key_prefix', 'test' || lpad(n::text, 8, '0')))).* FROM api_keys k, generate_series(1, 50) n`,
		`INSERT INTO inference_requests (id, org_id, api_key_id, model_id, provider_model_id, gateway_profile_id, endpoint,
		                                 stream, status, outcome, attempt_id)
		 SELECT gen_random_uuid(), r.org_id, k.id, r.model_id, r.provider_model_id, r.gateway_profile_id, r.endpoint,
		        false, 'released', 'timeout', gen_random_uuid()
		   FROM inference_requests r, api_keys k WHERE r.id = $released`)
	requests := value[[]uuid.UUID](f, "SELECT array_agg(id) FROM inference_requests WHERE outcome = 'timeout'")
	middle := value[uuid.UUID](f, "SELECT id FROM api_keys ORDER BY id OFFSET 25 LIMIT 1")
	other, err := f.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := other.Exec(t.Context(), "SELECT FROM api_keys WHERE id = $1 FOR UPDATE", middle); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- f.service.markKeys(t.Context(), requests) }()
	const waiting = "SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'"
	for deadline := time.Now().Add(10 * time.Second); value[int](f, waiting) == 0; {
		if time.Now().After(deadline) {
			t.Fatal("nobody waits for the key")
		}
		time.Sleep(10 * time.Millisecond)
	}
	free := value[string](f, `SELECT concat_ws(' ', count(*), bool_and(id > '`+middle.String()+`'))
	                            FROM (SELECT id FROM api_keys FOR UPDATE SKIP LOCKED) free`)
	if free != "25 t" {
		t.Errorf("keys that are not locked, and whether all of them come later: %s", free)
	}
	if err := errors.Join(other.Rollback(t.Context()), <-done); err != nil {
		t.Error(err)
	}
	if n := value[int](f, "SELECT count(*) FROM api_keys WHERE last_used_at IS NULL"); n != 0 {
		t.Errorf("%d keys were not marked", n)
	}
}

func TestRunWorksUntilItsContextEnds(t *testing.T) {
	f := newFixture(t)
	f.exec("DELETE FROM outbox_events", "UPDATE wallets SET reserved_micros = reserved_micros + 1", `
		INSERT INTO reconciliation_items (id, code, subject_type, subject_id, severity)
		SELECT gen_random_uuid(), 'hold_expired', 'inference_request', n, 'warning' FROM generate_series(1, 2) n`)
	f.event("request_settled", f.payload(f.settled), "")
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- f.service.Run(ctx) }()
	deadline := time.Now().Add(20 * time.Second)
	working := func() bool {
		return f.metric("bdrouter_reconciliation_open_items", "critical") == 1 && f.metric("bdrouter_reconciliation_open_items", "warning") == 2 &&
			value[int](f, "SELECT count(*) FROM outbox_events WHERE processed_at IS NULL") == 0 &&
			value[int](f, "SELECT count(*) FROM reconciliation_runs WHERE window_start > 'epoch' AND status = 'succeeded'") > 1
	}
	for !working() && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if !working() {
		t.Errorf("open items: %s\n%s", f.open(), f.logs.String())
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Run does not end")
	}
	if n := value[int](f, "SELECT count(*) FROM reconciliation_runs WHERE status = 'running'"); n != 0 {
		t.Errorf("%d runs were left open", n)
	}
	if f.alerts("run_failed") != 0 {
		t.Errorf("alerts: %s", f.logs.String())
	}
}

// The queries of the incremental runs and of the outbox repeat all the time.
// The process stops while the database stores the new run. The row may exist without an answer,
// and it must not look as if the run still worked.
func TestStopWhileARunBegins(t *testing.T) {
	f := newFixture(t)
	f.exec(`CREATE FUNCTION slow() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
		PERFORM pg_sleep(1);
		RETURN NEW;
	EXCEPTION WHEN query_canceled THEN RETURN NEW; -- too late to stop it
	END $$`, "CREATE TRIGGER slow BEFORE INSERT ON reconciliation_runs FOR EACH ROW EXECUTE FUNCTION slow()")
	ctx, stop := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer stop()
	if err := f.service.run(ctx, levels[0]); err == nil {
		t.Error("the run succeeded although the process had stopped")
	}
	time.Sleep(time.Second) // for a statement that nobody waited for
	if got := value[string](f, "SELECT string_agg(status, ' ') FROM reconciliation_runs"); got != "failed" {
		t.Errorf("runs: %s", got)
	}
}

func TestIncrementalQueriesUseIndexes(t *testing.T) {
	f := newFixture(t)
	f.exec("SET enable_seqscan = off")
	args := pgx.NamedArgs{"full": false, "from": firstID(time.Now()), "requests": []uuid.UUID{f.settled}, "sweeper": time.Minute}
	for _, c := range slices.Concat(ledgerChecks, requestChecks) {
		rows, err := f.root.Query(t.Context(), "EXPLAIN "+c.query, args)
		if err != nil {
			t.Fatalf("%s: %v", c.code, err)
		}
		plan, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("%s: %v", c.code, err)
		}
		for _, line := range plan {
			for _, table := range []string{"ledger_entries", "ledger_transactions", "usage_records", "inference_requests", "wallet_reservations"} {
				if strings.Contains(line, "Seq Scan on "+table) {
					t.Errorf("%s reads all of %s:\n%s", c.code, table, strings.Join(plan, "\n"))
				}
			}
		}
	}
}
