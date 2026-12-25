//go:build integration

package control

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/rtlbd/bdrouter/apps/core/internal/billing"
	"github.com/rtlbd/bdrouter/apps/core/internal/catalog"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/problem"
	"github.com/rtlbd/bdrouter/apps/core/internal/pricing"
)

// owner2 returns another connection of the owner role.
func (f *fixture) owner2() *pgx.Conn {
	f.Helper()
	conn, err := pgx.ConnectConfig(f.Context(), f.owner.Config())
	if err != nil {
		f.Fatal(err)
	}
	f.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

// customer returns what the edge does with a request of the seed's key up to its hold.
func (f *fixture) customer() (reserve func() error, hold int64) {
	f.Helper()
	edge := billing.New(f.app)
	var r billing.Request
	err := f.app.QueryRow(f.Context(), "SELECT id, org_id FROM api_keys").Scan(&r.APIKeyID, &r.OrgID)
	route, err1 := catalog.Catalog{Pool: f.app}.ChatRoute(f.Context(), "mock-chat-1")
	funds, err2 := edge.Wallet(f.Context(), r.OrgID)
	prices, err3 := pricing.Book{Pool: f.app}.Current(f.Context(), route.ModelID, route.ProviderModelID, funds.Currency, time.Hour)
	if err := errors.Join(err, err1, err2, err3); err != nil {
		f.Fatal(err)
	}
	if r.Quote, err = prices.Quote(pricing.InputEstimate{ASCIIBytes: 30, TextParts: 1}, 16, 0); err != nil {
		f.Fatal(err)
	}
	r.ModelID, r.ProviderModelID, r.GatewayProfileID, r.GatewayInstance = route.ModelID, route.ProviderModelID, route.GatewayProfileID, route.GatewayInstance
	r.WalletID, r.Lease, r.Expiry = funds.ID, time.Minute, time.Hour
	return func() error {
		one := r
		one.ID, one.AttemptID = ids.New(), ids.New()
		return edge.Reserve(f.Context(), one)
	}, r.Quote.HoldMicros
}

func (f *fixture) drain() Drain {
	f.Helper()
	d, err := ReadDrain(f.Context(), f.pool)
	if err != nil {
		f.Fatal(err)
	}
	return d
}

// Exit criterion 6 of Phase 4: 40 requests at once around the switch. Nobody who comes after the answer
// of the PUT gets a hold, and whoever got one is counted.
func TestRequestsAroundTheSwitch(t *testing.T) {
	const callers = 40
	f := setUp(t)
	reserve, hold := f.customer()
	var on atomic.Bool
	var admitted, refused, late atomic.Int64
	var all sync.WaitGroup
	for range callers {
		all.Go(func() {
			for { // each comes again until it is refused
				after := on.Load()
				err := reserve()
				if errors.Is(err, billing.ErrDraining) {
					refused.Add(1)
					return
				}
				if err != nil {
					t.Error(err)
					return
				}
				admitted.Add(1)
				if after {
					late.Add(1)
				}
			}
		})
	}
	waitFor(t, func() bool { return admitted.Load() >= callers })
	if _, _, err := f.put(f.editor, drainKey, "true"); err != nil {
		t.Error(err)
		f.exec("UPDATE system_settings SET value = 'true' WHERE key = 'inference_drain'") // or nobody would stop
	}
	on.Store(true)
	all.Wait()
	if refused.Load() != callers || late.Load() != 0 {
		t.Errorf("%d refused, %d admitted after the answer", refused.Load(), late.Load())
	}
	if d := f.drain(); !d.On || d.Quiet || d.OpenRequests != admitted.Load() {
		t.Errorf("%d admitted, got %+v", admitted.Load(), d)
	}
	if got := f.one("SELECT reserved_micros = $1 FROM wallets", admitted.Load()*hold); got != "true" {
		t.Error("the wallet holds another sum")
	}
	if got := f.one(`SELECT (SELECT count(*) FROM inference_requests) = $1 AND (SELECT count(*) FROM wallet_reservations WHERE status = 'held') = $1`, admitted.Load()); got != "true" {
		t.Error("a refused request left a row")
	}
	if _, _, err := f.put(f.editor, drainKey, "false"); err != nil {
		t.Fatal(err)
	}
	if err := reserve(); err != nil {
		t.Errorf("after the drain: %v", err)
	}
}

// holdChain keeps the end of the audit log, as a slow writer does.
func (f *fixture) holdChain() (release func()) {
	f.Helper()
	tx, err := f.owner2().Begin(f.Context())
	if err != nil {
		f.Fatal(err)
	}
	if _, err := tx.Exec(f.Context(), "SELECT FROM audit_chain FOR UPDATE"); err != nil {
		f.Fatal(err)
	}
	return func() { _ = tx.Rollback(f.Context()) }
}

// waiting reports whether somebody in this database waits for a lock.
func (f *fixture) waiting() bool {
	return f.one("SELECT EXISTS (SELECT FROM pg_stat_activity WHERE datname = current_database() AND cardinality(pg_blocking_pids(pid)) > 0)") == "true"
}

// While the PUT waits for the audit log, drain mode is off for everybody. What was admitted meanwhile
// is counted from the first moment, and "since" is not the time of the commit: quietAfter allows for it.
func TestAPutThatWaitsForTheAuditLog(t *testing.T) {
	f := setUp(t)
	reserve, _ := f.customer()
	release := f.holdChain()
	asked := time.Now()
	done := make(chan error, 1)
	go func() {
		_, _, err := f.put(f.editor, drainKey, "true")
		done <- err
	}()
	waitFor(t, f.waiting)
	for range 5 {
		if err := reserve(); err != nil {
			t.Errorf("before the commit: %v", err)
		}
	}
	if d := f.drain(); d.On || d.OpenRequests != 5 {
		t.Errorf("before the commit: %+v", d)
	}
	time.Sleep(time.Second)
	release()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	waited := time.Since(asked)
	if err := reserve(); !errors.Is(err, billing.ErrDraining) {
		t.Errorf("after the commit: %v", err)
	}
	d := f.drain()
	if !d.On || d.Quiet || d.OpenRequests != 5 || d.Since == nil {
		t.Fatalf("after the commit: %+v", d)
	}
	if age := f.one("SELECT clock_timestamp() - updated_at >= interval '1 second' FROM system_settings WHERE key = 'inference_drain'"); age != "true" || waited < time.Second {
		t.Errorf("since %s although the change waited %s: the margin of quiet would hide a wait", d.Since, waited)
	}
}

// After audit.LockTimeout the PUT gives up, and nothing has changed.
func TestAPutThatGivesUp(t *testing.T) {
	f := setUp(t)
	reserve, _ := f.customer()
	before := f.stored(drainKey)
	release := f.holdChain()
	_, _, err := f.put(f.editor, drainKey, "true")
	release()
	var refusal *problem.Error
	if !errors.As(err, &refusal) || refusal.Status != 503 {
		t.Errorf("got %v", err)
	}
	if f.stored(drainKey) != before || f.audits() != "0" || f.alerted() != "" || f.drain().On {
		t.Errorf("the change is there: %s", f.stored(drainKey))
	}
	if err := reserve(); err != nil {
		t.Error(err)
	}
}

// A reservation that read "off" can commit after the switch. Until then nobody sees it, so "nothing is
// open" alone does not mean that the gateway may stop.
func TestAReservationThatIsNotCommittedYet(t *testing.T) {
	f := setUp(t)
	reserve, _ := f.customer()
	wallet, err := f.owner2().Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := wallet.Exec(t.Context(), "SELECT FROM wallets FOR UPDATE"); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- reserve() }()
	waitFor(t, f.waiting) // behind the row of the request, before the hold
	if _, _, err := f.put(f.editor, drainKey, "true"); err != nil {
		t.Fatal(err)
	}
	if d := f.drain(); !d.On || d.OpenRequests != 0 || d.Quiet {
		t.Errorf("while the reservation is under way: %+v", d)
	}
	if err := wallet.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Errorf("the reservation: %v", err)
	}
	if d := f.drain(); d.OpenRequests != 1 || d.Quiet {
		t.Errorf("after its commit: %+v", d)
	}
}
