//go:build integration

package settlement

import (
	"context"
	"errors"
	"math/rand/v2"
	"os"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/rtlbd/bdrouter/apps/core/internal/aigateway"
	"github.com/rtlbd/bdrouter/apps/core/internal/billing"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
)

// tracedPool is a pool like another one whose statements the tracer sees. The caller closes it.
func (f *fixture) tracedPool(like *pgxpool.Pool, tracer pgx.QueryTracer) *pgxpool.Pool {
	f.t.Helper()
	c := like.Config()
	c.ConnConfig.Tracer = tracer
	pool, err := pgxpool.NewWithConfig(f.t.Context(), c)
	if err != nil {
		f.t.Fatal(err)
	}
	return pool
}

// breaker cuts a connection before one statement in so many.
type breaker struct {
	mu     sync.Mutex
	random *rand.Rand
	oneIn  int
}

func (b *breaker) TraceQueryStart(ctx context.Context, conn *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.random.IntN(b.oneIn) == 0 {
		_ = conn.PgConn().Conn().Close()
	}
	return ctx
}

func (*breaker) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// killer ends the process, which is a goroutine here, before statement number at, or after it
// when after is set. The connection breaks, and nothing of the process runs any more.
type killer struct {
	at, seen int
	after    bool
}

func (k *killer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	k.seen++
	if !k.after && k.seen == k.at {
		k.kill(conn)
	}
	return ctx
}

func (k *killer) TraceQueryEnd(_ context.Context, conn *pgx.Conn, _ pgx.TraceQueryEndData) {
	if k.after && k.seen == k.at {
		k.kill(conn)
	}
}

func (*killer) kill(conn *pgx.Conn) {
	_ = conn.PgConn().Conn().Close()
	runtime.Goexit()
}

// Test T10: Core dies between any two statements of a transaction, or right after its commit.
// The next process brings every request to an end, and never charges an estimate for a request
// whose process left no permission.
func TestCrashAtEveryStatement(t *testing.T) {
	ctx := t.Context()
	timedOut := billing.Deferral{Rule: billing.RuleProviderUsageOnly, Cause: billing.CauseBackstopTimeout, Result: billing.Result{Outcome: billing.OutcomeTimeout}, Grace: time.Minute}
	for name, c := range map[string]struct {
		prepare func(*fixture) call
		act     func(*fixture, *billing.Billing, *Service, call) error
		// The charge with provider usage and with a gateway estimate in evidence, when the
		// process died before the commit and after it.
		reported, reportedAfter, estimated, estimatedAfter string
	}{
		"start": {(*fixture).reserved, func(_ *fixture, b *billing.Billing, _ *Service, r call) error {
			return b.Start(ctx, r.id)
		}, "0", "937500", "0", "0"},
		"settle": {(*fixture).dispatched, func(f *fixture, b *billing.Billing, _ *Service, r call) error {
			_, err := b.Settle(ctx, r.id, f.priced(usage), answered)
			return err
		}, "937500", "937500", "0", "937500"},
		"release": {(*fixture).dispatched, func(_ *fixture, b *billing.Billing, _ *Service, r call) error {
			return b.Release(ctx, r.id, billing.Result{Outcome: billing.OutcomeUpstreamError}, nil)
		}, "937500", "0", "0", "0"},
		"defer a success": {(*fixture).dispatched, func(_ *fixture, b *billing.Billing, _ *Service, r call) error {
			return b.Defer(ctx, r.id, usageUnknown)
		}, "937500", "937500", "0", "812500"},
		"mark and defer a timeout": {(*fixture).dispatched, func(_ *fixture, b *billing.Billing, _ *Service, r call) error {
			return errors.Join(b.MarkTermination(ctx, r.id, timedOut.Cause), b.Defer(ctx, r.id, timedOut))
		}, "937500", "937500", "0", "0"},
		"worker": {func(f *fixture) call {
			r := f.dispatched()
			f.leaseOver(r.id)
			return r
		}, func(_ *fixture, _ *billing.Billing, s *Service, r call) error {
			(&round{Service: s}).drain(ctx, billing.QueueOrphaned, (&round{Service: s}).settleOne)
			return nil
		}, "937500", "937500", "0", "0"},
		"sweeper": {func(f *fixture) call {
			r := f.dispatched()
			f.holdOver(r.id)
			return r
		}, func(f *fixture, _ *billing.Billing, s *Service, r call) error {
			f.gateway.unplug(true) // so that it expires the hold
			defer f.gateway.unplug(false)
			s.sweep(ctx)
			return nil
		}, "937500", "937500", "0", "0"},
		"late capture": {func(f *fixture) call {
			r := f.dispatched()
			f.holdOver(r.id)
			if err := billing.New(f.worker).Expire(ctx, r.id, time.Hour); err != nil {
				f.t.Fatal(err)
			}
			return r
		}, func(_ *fixture, _ *billing.Billing, s *Service, _ call) error {
			(&round{Service: s}).drain(ctx, billing.QueueExpired, (&round{Service: s}).settleOne)
			return nil
		}, "937500", "937500", "0", "0"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			for _, evidence := range []aigateway.Evidence{reported, estimated} {
				before, after := c.reported, c.reportedAfter
				if evidence.Usage.Estimated {
					before, after = c.estimated, c.estimatedAfter
				}
				// attempt runs the step until the killer strikes and returns the statements seen.
				attempt := func(k *killer, want string) int {
					r := c.prepare(f)
					f.gateway.record(r.attempt, evidence)
					edge, worker := f.tracedPool(f.pool, k), f.tracedPool(f.worker, k) // of the step only one works
					service, _ := f.newService(worker)
					done := make(chan struct{})
					go func() {
						defer close(done)
						if err := c.act(f, billing.New(edge), service, r); err != nil {
							t.Errorf("%v", err)
						}
					}()
					<-done
					go edge.Close()
					go worker.Close() // waits for ever for a connection that died with its process
					f.invariants(r.id)
					for range 2 { // the next process, after the lease and after the expiry
						f.leaseOver(r.id)
						f.pauseOver(r.id)
						f.service.settle(ctx)
						f.holdOver(r.id)
						f.service.sweep(ctx)
					}
					if want != "" {
						f.expect(want, "SELECT coalesce(captured_micros, 0)::text FROM wallet_reservations WHERE request_id = $1", r.id)
					}
					f.expect("0", "SELECT count(*)::text FROM wallet_reservations WHERE status = 'held'")
					f.invariants(r.id)
					if t.Failed() {
						t.Fatalf("killed at statement %d, after it: %v", k.at, k.after)
					}
					return k.seen
				}
				statements := attempt(&killer{at: -1}, after)
				if statements == 0 {
					t.Fatal("no statement seen")
				}
				for at := 1; at <= statements; at++ {
					attempt(&killer{at: at}, before)
				}
				attempt(&killer{at: statements, after: true}, after)
			}
			f.invariants()
			f.expect("0", "SELECT reserved_micros::text FROM wallets")
		})
	}
}

// A reservation is either stored with its hold or not at all.
func TestCrashDuringReservation(t *testing.T) {
	f := newFixture(t)
	for at := 1; ; at++ {
		k := &killer{at: at}
		r := f.request
		r.ID, r.AttemptID = ids.New(), ids.New()
		pool := f.tracedPool(f.pool, k)
		done := make(chan struct{})
		go func() { defer close(done); _ = billing.New(pool).Reserve(t.Context(), r) }()
		<-done
		go pool.Close()
		f.invariants()
		if k.seen < at { // it lived to the end
			f.expect("1", "SELECT count(*)::text FROM wallet_reservations")
			break
		}
		f.expect("0", "SELECT count(*)::text FROM wallet_reservations")
	}
	f.exec("UPDATE wallet_reservations SET lease_until = now()")
	f.service.settle(t.Context())
	f.expect("released worker", "SELECT status || ' ' || closed_by FROM wallet_reservations")
	f.expect("500000000 0", money)
	f.invariants()
}

// Test T11: PostgreSQL refuses every connection for longer than the serving process tries. The
// request is charged once, from evidence.
func TestDatabaseOutageAtSettlement(t *testing.T) {
	f := newFixture(t)
	r := f.dispatched()
	f.gateway.record(r.attempt, reported)
	name := f.text("SELECT current_database()")
	server, err := pgx.Connect(t.Context(), os.Getenv("TEST_DATABASE_URL")) // its own database
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = server.Close(context.WithoutCancel(t.Context())) }()
	command := func(sql string, args ...any) {
		t.Helper()
		if _, err := server.Exec(t.Context(), sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	command("ALTER DATABASE " + name + " ALLOW_CONNECTIONS false")
	command("SELECT pg_terminate_backend(pid, 5000) FROM pg_stat_activity WHERE datname = $1", name)
	if _, err := f.billing.Settle(t.Context(), r.id, f.priced(usage), answered); err == nil {
		t.Error("settled without a database")
	}
	f.service.settle(t.Context()) // must survive
	if f.alerts("settlement_failed") == 0 {
		t.Error("no alert")
	}
	command("ALTER DATABASE " + name + " ALLOW_CONNECTIONS true")

	f.service.settle(t.Context())
	f.expect("in_flight - held - 0 -", stateOf, r.id)
	f.leaseOver(r.id)
	f.service.settle(t.Context())
	f.service.settle(t.Context())
	f.expect("settled success captured worker 937500 gateway_reported/937500", stateOf, r.id)
	f.expect("499062500 0", money)
	f.invariants()
}
