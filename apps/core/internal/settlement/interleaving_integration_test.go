//go:build integration

package settlement

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/rtlbd/bdrouter/apps/core/internal/aigateway"
	"github.com/rtlbd/bdrouter/apps/core/internal/billing"
	"github.com/rtlbd/bdrouter/apps/core/internal/wallet"
)

// Test T2 of docs/BILLING_DESIGN.md section 13.5: whatever the order and the overlap of inline
// settlement, its retry, the worker, the sweeper and late evidence, one request is charged once.

// story is what really happened to a request, and what the customer may be charged for it.
type story struct {
	inline   func(context.Context, *billing.Billing, *fixture, uuid.UUID) error // nil: the process died
	evidence aigateway.Evidence                                                 // what the gateway records in the end
	parks    bool                                                               // inline is a deferral
	charges  []int64                                                            // more than one where time decides
}

func deferring(d billing.Deferral) func(context.Context, *billing.Billing, *fixture, uuid.UUID) error {
	return func(ctx context.Context, b *billing.Billing, _ *fixture, id uuid.UUID) error {
		return b.Defer(ctx, id, d)
	}
}

func settling(ctx context.Context, b *billing.Billing, f *fixture, id uuid.UUID) error {
	_, err := b.Settle(ctx, id, f.priced(usage), answered)
	return err
}

func releasing(ctx context.Context, b *billing.Billing, _ *fixture, id uuid.UUID) error {
	return b.Release(ctx, id, billing.Result{Outcome: billing.OutcomeUpstreamError, HTTPStatus: 502}, nil)
}

var stories = map[string]story{
	"usage known, record written":   {settling, reported, false, []int64{charge}},
	"usage unknown, provider usage": {deferring(usageUnknown), reported, true, []int64{charge}},
	"answer lost, provider usage":   {deferring(answerLost), reported, true, []int64{charge}},
	"crash, provider usage":         {nil, reported, false, []int64{charge}},
	"answer lost, gateway count":    {deferring(answerLost), estimated, true, []int64{0}},
	"crash, gateway count":          {nil, estimated, false, []int64{0}},
	"crash, record lost":            {nil, notFound, false, []int64{0}},
	"provider error":                {releasing, noTokens, false, []int64{0}},
	"output above the cap":          {deferring(forReview), aboveTheCap, true, []int64{0}},
	// The permission to charge an estimate, or the usage itself, exists only in the serving
	// process. When its lease lapses first, the worker sees a crash, and the customer pays nothing.
	"usage known, gateway count":   {settling, estimated, false, []int64{charge, 0}},
	"usage known, record lost":     {settling, notFound, false, []int64{charge, 0}},
	"usage unknown, gateway count": {deferring(usageUnknown), estimated, true, []int64{812_500, 0}},
	"usage unknown, record lost":   {deferring(usageUnknown), notFound, true, []int64{500_000, 0}},
}

// play is one request on its way through a story.
type play struct {
	*fixture
	story
	call
	random *rand.Rand
	claims []billing.Claim
	log    []string
}

// steps are what can happen next, each a complete transaction or a passage of time.
var steps map[string]func(p *play)

func init() {
	steps = map[string]func(p *play){
		"inline": func(p *play) {
			if p.inline == nil {
				return
			}
			if err := p.inline(p.t.Context(), p.billing, p.fixture, p.id); err != nil && !errors.Is(err, wallet.ErrClosed) {
				p.t.Errorf("inline: %v", err)
			}
		},
		"evidence": func(p *play) { p.gateway.record(p.attempt, p.evidence) },
		"worker":   func(p *play) { p.pauseOver(p.id); p.service.settle(p.t.Context()) },
		"sweeper":  func(p *play) { p.service.sweep(p.t.Context()) },
		"lease":    func(p *play) { p.leaseOver(p.id) },
		"expiry":   func(p *play) { p.evidenceInTime(); p.holdOver(p.id) },
		"grace":    func(p *play) { p.gateway.record(p.attempt, p.evidence); p.graceOver(p.id) },
		"renewal": func(p *play) {
			if err := p.billing.RenewLease(p.t.Context(), p.id, time.Minute); err != nil && !errors.Is(err, wallet.ErrClosed) {
				p.t.Errorf("renewal: %v", err)
			}
		},
		// A worker that takes a request, is slow, and acts long after the world has changed.
		"claim": func(p *play) {
			p.pauseOver(p.id)
			queues := []billing.Queue{billing.QueueParked, billing.QueueOrphaned, billing.QueueExpired, billing.QueueOverdue}
			claims, err := p.service.billing.Claim(p.t.Context(), queues[p.random.IntN(len(queues))], batchSize)
			if err != nil {
				p.t.Errorf("claim: %v", err)
			}
			p.claims = append(p.claims, claims...)
		},
		"late worker": func(p *play) {
			if len(p.claims) == 0 {
				return
			}
			c := p.claims[p.random.IntN(len(p.claims))] // kept, so the same claim may act twice
			r := &round{Service: p.service}
			act := r.settleOne
			if c.Queue == billing.QueueOverdue {
				act = r.sweepOne
			}
			if err := act(p.t.Context(), c); err != nil && !errors.Is(err, wallet.ErrClosed) {
				p.t.Errorf("late worker: %v", err)
			}
		},
	}
}

// evidenceInTime keeps the promise that a deferral relies on: the gateway writes its record
// before the time for evidence is over. Otherwise time decides about the charge. A process that
// died or that knows the usage promises nothing; late capture has to make up for it.
func (p *play) evidenceInTime() {
	if p.parks {
		p.gateway.record(p.attempt, p.evidence)
	}
}

func (p *play) step(name string) {
	p.log = append(p.log, name)
	steps[name](p)
}

// finish lets all the time pass that the jobs may need, and checks how the request ended.
func (p *play) finish() bool {
	p.t.Helper()
	p.log = append(p.log, "|")
	for _, name := range []string{"evidence", "worker", "expiry", "sweeper", "worker", "grace", "worker"} {
		p.step(name)
	}
	return p.ended()
}

func (p *play) ended() bool {
	p.t.Helper()
	var status string
	var charged int64
	var looking bool
	err := p.owner.QueryRow(p.t.Context(), `
		SELECT h.status, coalesce(h.captured_micros, 0), r.settle_after IS NOT NULL
		  FROM wallet_reservations h JOIN inference_requests r ON r.id = h.request_id WHERE h.request_id = $1`, p.id).
		Scan(&status, &charged, &looking)
	if err != nil {
		p.t.Fatal(err)
	}
	ok := p.invariants(p.id)
	if status == "held" || looking {
		p.t.Errorf("not finished: %s, looking for evidence: %v", status, looking)
		ok = false
	}
	if !slices.Contains(p.charges, charged) {
		p.t.Errorf("charged %d, want one of %v", charged, p.charges)
		ok = false
	}
	if !ok {
		p.t.Logf("steps: %s", strings.Join(p.log, ", "))
	}
	return ok
}

// permutations calls f with every order of the names.
func permutations(names []string, f func([]string)) {
	if len(names) == 0 {
		f(nil)
	}
	for i, first := range names {
		rest := slices.Delete(slices.Clone(names), i, i+1)
		permutations(rest, func(order []string) { f(append([]string{first}, order...)) })
	}
}

// TestEveryOrder plays all orders of the actors for the stories whose charge no order may change.
func TestEveryOrder(t *testing.T) {
	for _, title := range []string{"usage known, record written", "usage unknown, provider usage", "crash, provider usage"} {
		names := []string{"inline", "evidence", "worker", "sweeper", "lease", "expiry"}
		if stories[title].inline == nil {
			names = names[1:]
		}
		for i, first := range names {
			t.Run(title+", first "+first, func(t *testing.T) {
				t.Parallel()
				f := newFixture(t)
				permutations(slices.Delete(slices.Clone(names), i, i+1), func(rest []string) {
					p := &play{fixture: f, story: stories[title], call: f.dispatched()}
					for _, step := range append([]string{first}, rest...) {
						p.step(step)
					}
					if !p.finish() {
						t.FailNow()
					}
				})
				f.invariants()
			})
		}
	}
}

// TestRandomOrders plays longer sequences, with repeated steps and workers that act late.
func TestRandomOrders(t *testing.T) {
	const runsPerStory, parts = 40, 3
	names := make([]string, 0, len(steps))
	for name := range steps {
		names = append(names, name)
	}
	slices.Sort(names)
	titles := make([]string, 0, len(stories))
	for title := range stories {
		titles = append(titles, title)
	}
	slices.Sort(titles)
	for part := range parts {
		t.Run(fmt.Sprintf("part %d", part), func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			for i, title := range titles {
				if i%parts != part {
					continue
				}
				for seed := range uint64(runsPerStory) {
					p := &play{fixture: f, story: stories[title], call: f.dispatched(), random: rand.New(rand.NewPCG(seed, uint64(i)))}
					for range 4 + p.random.IntN(12) {
						p.step(names[p.random.IntN(len(names))])
						if !f.invariants(p.id) {
							break
						}
					}
					if !p.finish() {
						t.Fatalf("%s, seed %d", title, seed)
					}
				}
			}
			f.invariants()
			if n := f.alerts("settlement_failed"); n != 0 {
				t.Errorf("%v failures", n)
			}
		})
	}
}

// everyWayWasTaken guards the tests themselves: they prove little if one actor always wins.
func (f *fixture) everyWayWasTaken() {
	f.t.Helper()
	f.expect("expired captured worker, held captured inline, held captured worker, held expired sweeper, held released inline, held released worker",
		"SELECT string_agg(DISTINCT step || ' ' || closer, ', ' ORDER BY step || ' ' || closer) FROM audit WHERE subject = 'hold'")
}

// TestRealConcurrency runs all actors at once, on several requests of one wallet, with two
// worker processes and a serving process whose connections break now and then. A reader checks
// the invariants all the while.
func TestRealConcurrency(t *testing.T) {
	const rounds, perRound = 30, 6
	f := newFixture(t)
	second, _ := f.newService(f.worker)
	flakyPool := f.tracedPool(f.pool, &breaker{random: rand.New(rand.NewPCG(1, 2)), oneIn: 40})
	defer flakyPool.Close()
	flaky := billing.New(flakyPool)
	pause := func(random *rand.Rand, most time.Duration) { time.Sleep(time.Duration(random.Int64N(int64(most)))) }
	slow, slowly := rand.New(rand.NewPCG(3, 4)), sync.Mutex{}
	f.gateway.slow = func() {
		slowly.Lock()
		d := time.Duration(slow.Int64N(int64(3 * time.Millisecond)))
		slowly.Unlock()
		time.Sleep(d)
	}
	titles := make([]string, 0, len(stories))
	for title := range stories {
		titles = append(titles, title)
	}
	slices.Sort(titles)

	for seed := range uint64(rounds) {
		random := rand.New(rand.NewPCG(seed, 99))
		plays := make([]*play, 0, perRound)
		for range perRound {
			title := titles[random.IntN(len(titles))]
			plays = append(plays, &play{fixture: f, story: stories[title], call: f.dispatched(), log: []string{title}})
		}
		var group sync.WaitGroup
		go2 := func(times int, act func(random *rand.Rand)) {
			own := rand.New(rand.NewPCG(random.Uint64(), 0))
			group.Go(func() {
				for range times {
					pause(own, 8*time.Millisecond)
					act(own)
				}
			})
		}
		for _, p := range plays {
			for _, b := range []*billing.Billing{f.billing, flaky} { // the settlement and its retry
				go2(1, func(*rand.Rand) {
					if p.inline == nil {
						return
					}
					if err := p.inline(t.Context(), b, f, p.id); err != nil && !errors.Is(err, wallet.ErrClosed) {
						t.Errorf("inline: %v", err)
					}
				})
			}
			go2(1, func(own *rand.Rand) {
				if own.IntN(2) == 0 {
					f.leaseOver(p.id)
					pause(own, 5*time.Millisecond)
				}
				p.evidenceInTime()
				f.holdOver(p.id)
			})
			go2(1, func(*rand.Rand) { f.gateway.record(p.attempt, p.evidence) })
			go2(2, func(*rand.Rand) { _ = f.billing.RenewLease(t.Context(), p.id, time.Millisecond) })
			go2(3, func(*rand.Rand) { f.pauseOver(p.id) })
		}
		for _, s := range []*Service{f.service, second} {
			go2(4, func(*rand.Rand) { s.settle(t.Context()) })
			go2(3, func(*rand.Rand) { s.sweep(t.Context()) })
		}
		go2(4, func(*rand.Rand) { f.invariants() })
		group.Wait()

		for _, p := range plays {
			if !p.finish() {
				t.Fatalf("round %d, %s", seed, p.log[0])
			}
		}
	}
	f.invariants()
	var total int64
	if err := f.owner.QueryRow(t.Context(), "SELECT sum(captured_micros) FROM wallet_reservations").Scan(&total); err != nil {
		t.Fatal(err)
	}
	f.expect(fmt.Sprintf("%d 0", 500_000_000-total), money)
	f.everyWayWasTaken()
	// One lock order for everybody means that nobody ever waits in a circle.
	f.expect("0", "SELECT deadlocks::text FROM pg_stat_database WHERE datname = current_database()")
}
