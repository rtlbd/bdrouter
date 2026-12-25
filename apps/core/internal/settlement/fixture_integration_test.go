//go:build integration

package settlement

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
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

const (
	hold   = 5_769_750 // 1,200 tokens of input and a cap of 4,096 at the seeded prices
	charge = 937_500   // 1,000 tokens in and 500 out
)

var (
	usage    = aigateway.Usage{InputTokens: 1000, OutputTokens: 500, TotalTokens: 1500}
	answered = billing.Result{Outcome: billing.OutcomeSuccess, HTTPStatus: 200}

	notFound    = aigateway.Evidence{State: aigateway.EvidenceNotFound}
	processing  = aigateway.Evidence{State: aigateway.EvidenceProcessing}
	reported    = finished(usage)
	estimated   = finished(aigateway.Usage{InputTokens: 1000, OutputTokens: 400, TotalTokens: 1400, Estimated: true})
	noTokens    = aigateway.Evidence{State: aigateway.EvidenceTerminal}
	aboveTheCap = finished(aigateway.Usage{InputTokens: 1000, OutputTokens: 5000, TotalTokens: 6000})
	impossible  = finished(aigateway.Usage{InputTokens: 1000, OutputTokens: -5, TotalTokens: 995})
)

func finished(u aigateway.Usage) aigateway.Evidence {
	return aigateway.Evidence{
		State: aigateway.EvidenceTerminal, Succeeded: true, Usage: &u, UpstreamStatus: 200,
		Served: aigateway.ServedRoute{Provider: "mock-upstream", Model: "mock-chat-1"},
	}
}

var (
	usageUnknown = billing.Deferral{Rule: billing.RuleEstimateAllowed, Result: answered, OutputEstimate: 100, Grace: 10 * time.Minute}
	answerLost   = billing.Deferral{
		Rule: billing.RuleProviderUsageOnly, Cause: billing.CauseConnectionLost, Grace: 10 * time.Minute,
		Result: billing.Result{Outcome: billing.OutcomeGatewayError, HTTPStatus: 502},
	}
	forReview = billing.Deferral{
		Rule: billing.RuleManualReview, Result: answered, Grace: 10 * time.Minute, Reported: aboveTheCap.Usage,
	}
)

// gateway is the evidence that the test decides on. A call without an entry is not found.
type gateway struct {
	mu       sync.Mutex
	evidence map[uuid.UUID]aigateway.Evidence
	refused  map[uuid.UUID]error // lookups that fail although the gateway answers
	away     bool
	asked    int
	slow     func() // called between the look and the answer
}

var errAway = &aigateway.Error{FaultDomain: aigateway.FaultGateway, Reason: aigateway.ReasonUnreachable}

func (g *gateway) FetchEvidence(_ context.Context, attempt uuid.UUID) (aigateway.Evidence, error) {
	g.mu.Lock()
	g.asked++
	e, ok := g.evidence[attempt]
	away, slow, refused := g.away, g.slow, g.refused[attempt]
	g.mu.Unlock()
	if slow != nil {
		slow()
	}
	switch {
	case away:
		return aigateway.Evidence{}, errAway
	case refused != nil:
		return aigateway.Evidence{}, refused
	case ok:
		return e, nil
	default:
		return notFound, nil
	}
}

func (g *gateway) record(attempt uuid.UUID, e aigateway.Evidence) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.evidence[attempt] = e
}

func (g *gateway) refuse(attempt uuid.UUID, err error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.refused[attempt] = err
}

func (g *gateway) unplug(away bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.away = away
}

// fixture is a seeded database, one serving process and the background jobs.
type fixture struct {
	t        *testing.T
	pool     *pgxpool.Pool // role bdrouter_app: the edge
	worker   *pgxpool.Pool // role bdrouter_worker: the service
	owner    *pgxpool.Pool
	gateway  *gateway
	billing  *billing.Billing // the serving process
	service  *Service
	registry *prometheus.Registry
	request  billing.Request
	prices   pricing.Versions
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	roles := migrationstest.New(t)
	pepper := config.NewSecret(strings.Repeat("dev-only-pepper-", 4))
	key, err := devseed.Run(t.Context(), migrationstest.Connect(t, roles.Owner), pepper)
	if err != nil {
		t.Fatal(err)
	}
	// Nobody pulls the plug of the test server, so its commits need not wait for the disk.
	var name string
	owner := migrationstest.Connect(t, roles.Owner)
	if err := owner.QueryRow(t.Context(), "SELECT current_database()").Scan(&name); err != nil {
		t.Fatal(err)
	}
	if _, err := owner.Exec(t.Context(), "ALTER DATABASE "+name+" SET synchronous_commit = off"); err != nil {
		t.Fatal(err)
	}
	open := func(url config.Database) *pgxpool.Pool {
		pool, err := database.OpenPool(t.Context(), url)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(pool.Close)
		return pool
	}
	f := &fixture{t: t, pool: open(roles.App), worker: open(roles.Worker), owner: open(roles.Owner), gateway: &gateway{
		evidence: map[uuid.UUID]aigateway.Evidence{}, refused: map[uuid.UUID]error{},
	}}
	f.billing = billing.New(f.pool)
	f.service, f.registry = f.newService(f.worker)

	var keyID, orgID uuid.UUID
	err1 := f.pool.QueryRow(t.Context(), "SELECT id, org_id FROM api_keys WHERE key_prefix = $1", key.Prefix()).Scan(&keyID, &orgID)
	route, err2 := catalog.Catalog{Pool: f.pool}.ChatRoute(t.Context(), "mock-chat-1")
	funds, err3 := f.billing.Wallet(t.Context(), orgID)
	prices, err4 := pricing.Book{Pool: f.pool}.Current(t.Context(), route.ModelID, route.ProviderModelID, funds.Currency, time.Hour)
	quote, err5 := prices.Quote(pricing.InputEstimate{ASCIIBytes: 1192 * 3, TextParts: 1}, 4096, 500)
	if err := errors.Join(err1, err2, err3, err4, err5); err != nil {
		t.Fatal(err)
	}
	f.prices = prices
	f.request = billing.Request{
		OrgID: orgID, APIKeyID: keyID, ModelID: route.ModelID, ProviderModelID: route.ProviderModelID,
		GatewayProfileID: route.GatewayProfileID, GatewayInstance: route.GatewayInstance, WalletID: funds.ID,
		Quote: quote, Lease: time.Minute, Expiry: time.Hour,
	}
	f.auditTransitions()
	return f
}

func (f *fixture) newService(pool *pgxpool.Pool) (*Service, *prometheus.Registry) {
	registry := prometheus.NewRegistry()
	intervals := config.Intervals{Settlement: 100 * time.Millisecond, Sweeper: 100 * time.Millisecond}
	return New(pool, f.gateway, intervals, slog.New(slog.NewTextHandler(io.Discard, nil)), registry), registry
}

// call names one request and its upstream call.
type call struct{ id, attempt uuid.UUID }

func (f *fixture) reserved() call {
	f.t.Helper()
	r := f.request
	r.ID, r.AttemptID = ids.New(), ids.New()
	if err := f.billing.Reserve(f.t.Context(), r); err != nil {
		f.t.Fatal(err)
	}
	return call{r.ID, r.AttemptID}
}

func (f *fixture) dispatched() call {
	f.t.Helper()
	c := f.reserved()
	if err := f.billing.Start(f.t.Context(), c.id); err != nil {
		f.t.Fatal(err)
	}
	return c
}

func (f *fixture) priced(u aigateway.Usage) billing.Priced {
	f.t.Helper()
	p, err := billing.Price(f.prices, u)
	if err != nil {
		f.t.Fatal(err)
	}
	return p
}

// exec changes the database as its owner, which only a test does.
func (f *fixture) exec(sql string, args ...any) {
	f.t.Helper()
	if _, err := f.owner.Exec(f.t.Context(), sql, args...); err != nil {
		f.t.Error(err)
	}
}

func (f *fixture) text(sql string, args ...any) string {
	f.t.Helper()
	var s string
	if err := f.owner.QueryRow(f.t.Context(), sql, args...).Scan(&s); err != nil {
		f.t.Error(err)
	}
	return s
}

func (f *fixture) expect(want, sql string, args ...any) {
	f.t.Helper()
	if got := f.text(sql, args...); got != want {
		f.t.Errorf("got  %s\nwant %s", got, want)
	}
}

// The clock of one request. Each function makes one kind of time pass.
func (f *fixture) leaseOver(id uuid.UUID) {
	f.t.Helper()
	f.exec("UPDATE wallet_reservations SET lease_until = now() - interval '1 second' WHERE request_id = $1 AND status = 'held'", id)
}

func (f *fixture) holdOver(id uuid.UUID) {
	f.t.Helper()
	f.exec(`UPDATE wallet_reservations SET lease_until = now() - interval '1 second', expires_at = now() - interval '1 second'
	         WHERE request_id = $1 AND status = 'held'`, id)
}

func (f *fixture) pauseOver(id uuid.UUID) {
	f.t.Helper()
	f.exec("UPDATE inference_requests SET settle_after = now() WHERE id = $1 AND settle_after IS NOT NULL", id)
}

func (f *fixture) graceOver(id uuid.UUID) {
	f.t.Helper()
	f.exec("UPDATE inference_requests SET evidence_until = now() WHERE id = $1 AND evidence_until IS NOT NULL", id)
}

const (
	stateOf = `SELECT concat_ws(' ', r.status, coalesce(r.outcome, '-'), h.status, coalesce(h.closed_by, '-'), coalesce(h.captured_micros, 0),
		coalesce((SELECT concat_ws('/', usage_source, charge_micros) FROM usage_records WHERE request_id = r.id), '-'))
		FROM inference_requests r JOIN wallet_reservations h ON h.request_id = r.id WHERE r.id = $1`
	itemsOf = `SELECT coalesce(string_agg(code, ' ' ORDER BY code), '-') FROM reconciliation_items WHERE subject_id = $1::uuid::text`
	money   = "SELECT concat_ws(' ', balance_micros, reserved_micros) FROM wallets"
)

// auditTransitions records every change of a status, also those between two looks of a test.
func (f *fixture) auditTransitions() {
	f.t.Helper()
	f.exec(`
		CREATE TABLE audit (request_id uuid, subject text, step text, closer text, transaction xid8);
		CREATE INDEX ON audit (request_id);
		CREATE INDEX ON outbox_events (payload);
		CREATE FUNCTION audit_request() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER AS $$ BEGIN
			INSERT INTO public.audit (request_id, subject, step, transaction)
			VALUES (NEW.id, 'request', OLD.status || ' ' || NEW.status, pg_current_xact_id());
			RETURN NULL;
		END $$;
		CREATE FUNCTION audit_hold() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER AS $$ BEGIN
			INSERT INTO public.audit (request_id, subject, step, closer, transaction)
			VALUES (NEW.request_id, 'hold', OLD.status || ' ' || NEW.status, NEW.closed_by, pg_current_xact_id());
			RETURN NULL;
		END $$;
		CREATE TRIGGER audit AFTER UPDATE ON inference_requests FOR EACH ROW
			WHEN (OLD.status <> NEW.status) EXECUTE FUNCTION audit_request();
		CREATE TRIGGER audit AFTER UPDATE ON wallet_reservations FOR EACH ROW
			WHEN (OLD.status <> NEW.status) EXECUTE FUNCTION audit_hold();`)
}

// violations is one statement, so it sees one state of the database, also while others write.
// The money is always checked as a whole; $1 limits the rest to one request.
const violations = `
WITH holds AS (
    SELECT h.request_id, h.wallet_id, h.status, h.amount_micros, h.captured_micros, r.status AS request, r.outcome,
           u.request_id IS NOT NULL AS used, u.charge_micros, u.estimated, u.hold_micros, r.settle_rule, r.settle_after,
           (SELECT count(*) FROM outbox_events e WHERE e.payload = jsonb_build_object('request_id', r.id) AND e.topic = 'request_settled') AS settled_events,
           (SELECT count(*) FROM outbox_events e WHERE e.payload = jsonb_build_object('request_id', r.id) AND e.topic = 'request_released') AS released_events
      FROM wallet_reservations h
      LEFT JOIN inference_requests r ON r.id = h.request_id
      LEFT JOIN usage_records u ON u.request_id = h.request_id
     WHERE $1::uuid IS NULL OR h.request_id = $1
), steps AS (
    SELECT request_id, transaction, max(step) FILTER (WHERE subject = 'hold') AS hold, max(closer) AS closer,
           max(step) FILTER (WHERE subject = 'request') AS request
      FROM audit WHERE $1::uuid IS NULL OR request_id = $1 GROUP BY request_id, transaction
), captures AS (
    SELECT t.id, t.reference_id, e.amount_micros
      FROM ledger_transactions t JOIN ledger_entries e ON e.transaction_id = t.id AND e.direction = 'debit'
     WHERE t.type = 'usage_capture'
)
SELECT coalesce(string_agg(DISTINCT v, '; '), '') FROM (
    SELECT 'I1: unbalanced ' || transaction_id AS v FROM ledger_entries GROUP BY transaction_id, currency
    HAVING sum(CASE direction WHEN 'debit' THEN amount_micros ELSE -amount_micros END) <> 0
    UNION ALL
    SELECT 'I2: balance ' || balance_micros FROM wallets w WHERE balance_micros <> (
        SELECT coalesce(sum(CASE e.direction WHEN 'credit' THEN amount_micros ELSE -amount_micros END), 0)
          FROM ledger_entries e JOIN ledger_accounts a ON a.id = e.account_id
         WHERE a.kind = 'customer_wallet' AND a.wallet_id = w.id)
    UNION ALL
    SELECT 'I3: reserved ' || reserved_micros FROM wallets w WHERE reserved_micros <> (
        SELECT coalesce(sum(amount_micros), 0) FROM wallet_reservations h WHERE h.wallet_id = w.id AND h.status = 'held')
    UNION ALL
    SELECT 'I4: ' || request_id || ' ' || request FROM holds
     WHERE request = 'settled' AND NOT used OR request = 'released' AND charge_micros > 0
        OR request IN ('reserved', 'in_flight', 'settling') AND used
    UNION ALL
    SELECT 'I7: ' || coalesce(u.request_id, l.reference_id)
      FROM (SELECT * FROM usage_records WHERE charge_micros > 0) u
      FULL JOIN captures l ON l.id = u.ledger_transaction_id AND l.amount_micros = u.charge_micros AND l.reference_id = u.request_id
     WHERE u.request_id IS NULL OR l.id IS NULL
    UNION ALL
    SELECT 'two captures of ' || reference_id FROM captures GROUP BY reference_id HAVING count(*) > 1
    UNION ALL
    SELECT 'hold and request differ: ' || concat_ws(' ', request_id, status, request, outcome) FROM holds WHERE NOT coalesce(CASE status
        WHEN 'held' THEN request IN ('reserved', 'in_flight', 'settling')
        WHEN 'captured' THEN request = 'settled' AND captured_micros = charge_micros AND settle_after IS NULL
        WHEN 'released' THEN request = 'released' AND settle_after IS NULL
        WHEN 'expired' THEN request = 'released' AND outcome = 'abandoned' END, false)
    UNION ALL
    SELECT 'estimate charged: ' || request_id FROM holds WHERE estimated AND charge_micros > 0
       AND (settle_rule IS DISTINCT FROM 'estimate_allowed' OR charge_micros > hold_micros)
    UNION ALL
    SELECT 'step not allowed: ' || concat_ws(', ', request_id, hold, closer, request) FROM steps
     WHERE (coalesce(hold, '-'), coalesce(closer, '-'), coalesce(request, '-')) NOT IN (
        ('-', '-', 'reserved in_flight'), ('-', '-', 'in_flight settling'),
        ('held captured', 'inline', 'in_flight settled'), ('held captured', 'worker', 'in_flight settled'),
        ('held captured', 'worker', 'settling settled'),
        ('held released', 'inline', 'reserved released'), ('held released', 'inline', 'in_flight released'),
        ('held released', 'worker', 'reserved released'), ('held released', 'worker', 'in_flight released'),
        ('held released', 'worker', 'settling released'),
        ('held expired', 'sweeper', 'reserved released'), ('held expired', 'sweeper', 'in_flight released'),
        ('held expired', 'sweeper', 'settling released'),
        ('expired captured', 'worker', 'released settled'))
    UNION ALL
    SELECT 'events: ' || request_id FROM holds WHERE settled_events <> (request = 'settled')::int
        OR released_events <> (SELECT count(*) FROM steps s WHERE s.request_id = holds.request_id AND s.request LIKE '% released')
    UNION ALL
    SELECT 'items: ' || h.request_id FROM holds h
     WHERE (SELECT count(*) FROM steps s WHERE s.request_id = h.request_id AND s.hold = 'held expired')
           <> (SELECT count(*) FROM reconciliation_items WHERE code = 'hold_expired' AND subject_id = h.request_id::text)
        OR (SELECT count(*) FROM steps s WHERE s.request_id = h.request_id AND s.hold = 'expired captured')
           <> (SELECT count(*) FROM reconciliation_items WHERE code = 'late_capture' AND subject_id = h.request_id::text)
) all_of_them (v)`

// invariants checks the whole database: I1 to I4 and I7 of docs/BILLING_DESIGN.md section 14.1,
// the allowed steps of sections 6.2 and 6.3, and that events and items came with their cause.
func (f *fixture) invariants(only ...uuid.UUID) bool {
	f.t.Helper()
	var id *uuid.UUID
	if len(only) > 0 {
		id = &only[0]
	}
	if v := f.text(violations, id); v != "" {
		f.t.Errorf("violated: %s", v)
		return false
	}
	return true
}
