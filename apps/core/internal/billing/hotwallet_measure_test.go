//go:build integration && measure

package billing

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"text/tabwriter"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
)

// TestMeasureHotWallet is test T16 of docs/BILLING_DESIGN.md section 13.5: what one busy wallet
// costs. It prints numbers and judges none of them, because no target scale is agreed (OD-15).
// They describe the machine that ran it. `make measure-wallet` runs it.
//
// Every worker does nothing but reserve, start and settle, without a model in between, so the
// throughput is the most that the database gives. The same load on many wallets shows how much
// of the latency is the one wallet row, and how much is the database.
func TestMeasureHotWallet(t *testing.T) {
	const each = 5 * time.Second
	f := newFixture(t)
	wallets := append([]Request{f.request}, f.moreWallets(63)...)
	standard := f.pool.Config().MaxConns

	fmt.Printf("\nHot wallet (T16): each row %s, %d connections is the default of Core on this machine\n", each, standard)
	table := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', tabwriter.AlignRight)
	defer func() { _ = table.Flush() }()
	_, _ = fmt.Fprintln(table, "wallets\tconnections\tworkers\trequests/s\treserve p50\tp95\tp99\tsettle p50\tp95\tp99\terrors\t")
	for _, connections := range []int32{standard, 48} {
		c := f.pool.Config()
		c.MaxConns = connections
		pool, err := pgxpool.NewWithConfig(t.Context(), c)
		if err != nil {
			t.Fatal(err)
		}
		b := New(pool)
		for _, workers := range []int{1, 8, 32, 128} {
			for _, among := range [][]Request{wallets[:1], wallets} {
				var (
					all             sync.WaitGroup
					mu              sync.Mutex
					reserve, settle []time.Duration
					failures        []error
				)
				began := time.Now()
				for range workers {
					all.Go(func() {
						for time.Since(began) < each {
							r := among[rand.IntN(len(among))]
							r.ID, r.AttemptID = ids.New(), ids.New()
							start := time.Now()
							err := b.Reserve(t.Context(), r)
							reserved := time.Since(start)
							if err == nil {
								err = b.Start(t.Context(), r.ID)
							}
							start = time.Now()
							if err == nil {
								_, err = b.Settle(t.Context(), r.ID, f.priced(100, 10), success)
							}
							settled := time.Since(start)
							mu.Lock()
							if err != nil {
								failures = append(failures, err)
							} else {
								reserve, settle = append(reserve, reserved), append(settle, settled)
							}
							mu.Unlock()
						}
					})
				}
				all.Wait()
				took := time.Since(began)
				if len(failures) > 0 {
					t.Logf("%d wallets, %d connections, %d workers: %d errors, the first: %v", len(among), connections, workers, len(failures), failures[0])
				}
				_, _ = fmt.Fprintf(table, "%d\t%d\t%d\t%.0f\t%s\t%s\t%d\t\n", len(among), connections, workers,
					float64(len(settle))/took.Seconds(), percentiles(reserve), percentiles(settle), len(failures))
			}
		}
		pool.Close()
	}
	// The numbers count only if the money is right.
	var wrong int64
	err := f.owner.QueryRow(t.Context(), `
		SELECT count(*) FROM wallets w
		 WHERE balance_micros <> $1 - (SELECT coalesce(sum(captured_micros), 0) FROM wallet_reservations h WHERE h.wallet_id = w.id)
		    OR reserved_micros <> (SELECT coalesce(sum(amount_micros), 0) FROM wallet_reservations h WHERE h.wallet_id = w.id AND status = 'held')`,
		measureCredit).Scan(&wrong)
	if err != nil || wrong != 0 {
		t.Errorf("%d wallets with wrong amounts, %v", wrong, err)
	}
}

// measureCredit lets no request fail for want of money.
const measureCredit = 1_000_000_000_000_000

// moreWallets gives organizations with a wallet of their own, and every wallet a balance that
// lasts. The balance has no ledger posting: this database exists for the measurement only.
func (f *fixture) moreWallets(n int) []Request {
	f.t.Helper()
	requests := make([]Request, n)
	for i := range requests {
		r := f.request
		r.OrgID, r.WalletID = uuid.New(), uuid.New()
		_, err1 := f.owner.Exec(f.t.Context(), "INSERT INTO organizations (id, name, slug) VALUES ($1, 'Measurement', $2)", r.OrgID, r.OrgID.String())
		_, err2 := f.owner.Exec(f.t.Context(), "INSERT INTO wallets (id, org_id, currency, balance_micros) VALUES ($1, $2, 'BDT', 0)", r.WalletID, r.OrgID)
		_, err3 := f.owner.Exec(f.t.Context(), `INSERT INTO ledger_accounts (id, kind, wallet_id, currency, normal_side)
			VALUES ($1, 'customer_wallet', $2, 'BDT', 'credit')`, uuid.New(), r.WalletID)
		if err := errors.Join(err1, err2, err3); err != nil {
			f.t.Fatal(err)
		}
		requests[i] = r
	}
	if _, err := f.owner.Exec(f.t.Context(), "UPDATE wallets SET balance_micros = $1, non_refundable_micros = 0", measureCredit); err != nil {
		f.t.Fatal(err)
	}
	return requests
}

func percentiles(all []time.Duration) string {
	if len(all) == 0 {
		return "-\t-\t-"
	}
	slices.Sort(all)
	var b strings.Builder
	for i, p := range []int{50, 95, 99} {
		if i > 0 {
			b.WriteByte('\t')
		}
		fmt.Fprintf(&b, "%.1f ms", float64(all[(len(all)-1)*p/100].Microseconds())/1000)
	}
	return b.String()
}
