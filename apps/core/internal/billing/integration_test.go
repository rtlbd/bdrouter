//go:build integration

package billing

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/shopspring/decimal"

	"github.com/rtlbd/bdrouter/apps/core/internal/aigateway"
	"github.com/rtlbd/bdrouter/apps/core/internal/catalog"
	"github.com/rtlbd/bdrouter/apps/core/internal/devseed"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/database"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
	"github.com/rtlbd/bdrouter/apps/core/internal/pricing"
	"github.com/rtlbd/bdrouter/apps/core/internal/wallet"
	"github.com/rtlbd/bdrouter/apps/core/migrations/migrationstest"
)

// fixture is a seeded database with functions to admit and price requests in it.
type fixture struct {
	t       *testing.T
	pool    *pgxpool.Pool // role bdrouter_app
	billing *Billing      // the edge
	worker  *pgxpool.Pool // role bdrouter_worker
	jobs    *Billing      // the background jobs
	owner   *pgx.Conn
	request Request
	prices  pricing.Versions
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
	pool, worker := open(roles.App), open(roles.Worker)
	f := &fixture{t: t, pool: pool, billing: New(pool), worker: worker, jobs: New(worker), owner: migrationstest.Connect(t, roles.Owner)}

	var keyID, orgID uuid.UUID
	err1 := pool.QueryRow(t.Context(), "SELECT id, org_id FROM api_keys WHERE key_prefix = $1", key.Prefix()).Scan(&keyID, &orgID)
	route, err2 := catalog.Catalog{Pool: pool}.ChatRoute(t.Context(), "mock-chat-1")
	funds, err3 := f.billing.Wallet(t.Context(), orgID)
	var err4, err5 error
	f.prices, err4 = pricing.Book{Pool: pool}.Current(t.Context(), route.ModelID, route.ProviderModelID, funds.Currency, time.Hour)
	// 1,200 tokens of input and a cap of 4,096: the canonical example, a hold of 5,769,750.
	quote, err5 := f.prices.Quote(pricing.InputEstimate{ASCIIBytes: 1192 * 3, TextParts: 1}, 4096, 500)
	if err := errors.Join(err1, err2, err3, err4, err5); err != nil {
		t.Fatal(err)
	}
	f.request = Request{
		OrgID: orgID, APIKeyID: keyID, ModelID: route.ModelID, ProviderModelID: route.ProviderModelID,
		GatewayProfileID: route.GatewayProfileID, GatewayInstance: route.GatewayInstance, WalletID: funds.ID,
		Quote: quote, Lease: time.Minute, Expiry: time.Hour,
	}
	return f
}

// dispatched admits a request and marks it as dispatched.
func (f *fixture) dispatched() uuid.UUID {
	f.t.Helper()
	r := f.request
	r.ID, r.AttemptID = ids.New(), ids.New()
	if err := errors.Join(f.billing.Reserve(f.t.Context(), r), f.billing.Start(f.t.Context(), r.ID)); err != nil {
		f.t.Fatal(err)
	}
	return r.ID
}

// traced returns a pool like another one whose statements the tracer sees.
func (f *fixture) traced(like *pgxpool.Pool, tracer pgx.QueryTracer) *pgxpool.Pool {
	f.t.Helper()
	c := like.Config()
	c.ConnConfig.Tracer = tracer
	pool, err := pgxpool.NewWithConfig(f.t.Context(), c)
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(pool.Close)
	return pool
}

func (f *fixture) priced(input, output int64) Priced {
	f.t.Helper()
	p, err := Price(f.prices, aigateway.Usage{InputTokens: input, OutputTokens: output, TotalTokens: input + output})
	if err != nil {
		f.t.Fatal(err)
	}
	return p
}

// state describes the wallet and what the request left behind.
func (f *fixture) state(id uuid.UUID) string {
	f.t.Helper()
	var s string
	err := f.worker.QueryRow(f.t.Context(), `
		SELECT concat_ws(' ', w.balance_micros, w.reserved_micros, h.status, r.status,
		                 (SELECT count(*) FROM usage_records),
		                 (SELECT count(*) FROM ledger_transactions WHERE type = 'usage_capture'), r.updated)
		  FROM wallets w, wallet_reservations h, (SELECT id, status, completed_at AS updated FROM inference_requests) r
		 WHERE h.request_id = $1 AND r.id = $1`, id).Scan(&s)
	if err != nil {
		f.t.Fatal(err)
	}
	return s
}

var success = Result{Outcome: OutcomeSuccess, HTTPStatus: 200}

func TestReplayChangesNothing(t *testing.T) {
	f := newFixture(t)
	settled, released := f.dispatched(), f.dispatched()
	closed, err := f.billing.Settle(t.Context(), settled, f.priced(1000, 500), success)
	if err != nil || closed.HoldMicros != 5_769_750 || closed.ChargeMicros != 937_500 {
		t.Fatalf("got %+v, %v", closed, err)
	}
	if err := f.billing.Release(t.Context(), released, Result{Outcome: OutcomeUpstreamError}, nil); err != nil {
		t.Fatal(err)
	}
	for _, id := range []uuid.UUID{settled, released} {
		before := f.state(id)
		if _, err := f.billing.Settle(t.Context(), id, f.priced(9999, 999), success); !errors.Is(err, wallet.ErrClosed) {
			t.Errorf("second settlement: %v", err)
		}
		if err := f.billing.Release(t.Context(), id, Result{Outcome: OutcomeTimeout}, nil); !errors.Is(err, wallet.ErrClosed) {
			t.Errorf("second release: %v", err)
		}
		if err := f.billing.Defer(t.Context(), id, Deferral{Rule: RuleEstimateAllowed, Result: success, Grace: time.Minute}); !errors.Is(err, wallet.ErrClosed) {
			t.Errorf("parking a closed request: %v", err)
		}
		if after := f.state(id); after != before {
			t.Errorf("before %s\nafter  %s", before, after)
		}
	}
}

func TestOnlyOneCloserWins(t *testing.T) {
	f := newFixture(t)
	id := f.dispatched()
	var group sync.WaitGroup
	wins := make(chan string, 16)
	for i := range 16 {
		group.Go(func() {
			var err error
			name := "settled"
			if i%2 == 0 {
				_, err = f.billing.Settle(t.Context(), id, f.priced(1000, 500), success)
			} else {
				name = "released"
				err = f.billing.Release(t.Context(), id, Result{Outcome: OutcomeTimeout}, nil)
			}
			if err == nil {
				wins <- name
			} else if !errors.Is(err, wallet.ErrClosed) {
				t.Error(err)
			}
		})
	}
	group.Wait()
	close(wins)
	if len(wins) != 1 {
		t.Fatalf("%d closers won", len(wins))
	}
	want := map[string]string{"settled": "499062500 0 captured settled 1 1 ", "released": "500000000 0 released released 0 0 "}[<-wins]
	if got := f.state(id); !strings.HasPrefix(got, want) {
		t.Errorf("got %s, want %s", got, want)
	}
}

// TestSettlementAfterLostCommitAnswer covers a commit that succeeded although the
// connection broke before Core learned it.
func TestSettlementAfterLostCommitAnswer(t *testing.T) {
	f := newFixture(t)
	id := f.dispatched()
	tries := 0
	closed, err := f.billing.close(t.Context(), func(ctx context.Context, tx pgx.Tx) (wallet.Closed, error) {
		tries++
		if tries > 1 {
			return wallet.CaptureOrder(ctx, tx, wallet.Order{RequestID: id, ChargeMicros: 937_500, By: wallet.Inline})
		}
		closed, err := f.billing.Settle(ctx, id, f.priced(1000, 500), success) // on a connection of its own
		if err != nil {
			return closed, err
		}
		return closed, tx.Conn().PgConn().Conn().Close() // now the commit fails
	})
	if err != nil || closed.ChargeMicros != 937_500 || tries != 2 {
		t.Errorf("got %+v after %d tries, error %v", closed, tries, err)
	}
	if got := f.state(id); !strings.HasPrefix(got, "499062500 0 captured settled 1 1 ") {
		t.Errorf("got %s", got)
	}
}

// A cancelled context is what a customer who has gone leaves behind.
func TestSettlementIgnoresCancellation(t *testing.T) {
	f := newFixture(t)
	settled, released, parked := f.dispatched(), f.dispatched(), f.dispatched()
	gone, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := f.billing.Settle(gone, settled, f.priced(1000, 500), success)
	park := f.billing.Defer(gone, parked, Deferral{Rule: RuleEstimateAllowed, Result: success, Grace: time.Minute})
	if err := errors.Join(err, f.billing.Release(gone, released, success, nil), park); err != nil {
		t.Error(err)
	}
}

func TestFreezingAWalletKeepsTheCharge(t *testing.T) {
	f := newFixture(t)
	id := f.dispatched()
	if _, err := f.owner.Exec(t.Context(), "UPDATE wallets SET status = 'frozen'"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.billing.Settle(t.Context(), id, f.priced(1000, 500), success); err != nil {
		t.Error(err)
	}
	if err := f.billing.Reserve(t.Context(), func() Request { r := f.request; r.ID, r.AttemptID = ids.New(), ids.New(); return r }()); !errors.Is(err, wallet.ErrNotAdmitted) {
		t.Errorf("a frozen wallet admitted a hold: %v", err)
	}
}

func TestFreeUsageIsRecordedWithoutALedgerPosting(t *testing.T) {
	f := newFixture(t)
	f.prices.List = pricing.Rates{Input: decimal.Zero, Output: decimal.Zero}
	id := f.dispatched()
	if _, err := f.billing.Settle(t.Context(), id, f.priced(1000, 500), success); err != nil {
		t.Fatal(err)
	}
	if got := f.state(id); !strings.HasPrefix(got, "500000000 0 captured settled 1 0 ") {
		t.Errorf("got %s", got)
	}
	var absorbed string
	if err := f.worker.QueryRow(t.Context(), "SELECT absorbed_cost_usd::text FROM usage_records").Scan(&absorbed); err != nil || absorbed != "0.0060000000" {
		t.Errorf("absorbed cost %q, %v", absorbed, err)
	}
}
