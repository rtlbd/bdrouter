//go:build integration

package pricebook

import (
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/rtlbd/bdrouter/apps/core/internal/approvals"
	"github.com/rtlbd/bdrouter/apps/core/internal/catalog/catalogtest"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/problem"
)

// Exit criterion 3: one active owner moves a price by exactly the guard rail and not by one unit more.
func TestTheGuardRailOfOnePerson(t *testing.T) {
	f := setup(t)
	// Each returns a request for a subject whose price is 100, agreed by two people or the first one.
	subjects := map[string]func() func(string) any{
		"provider price": func() func(string) any {
			m := f.model("100", "1000")
			return func(n string) any { return providerPrice(m, n) }
		},
		"list price": func() func(string) any {
			m := f.model("2", "100")
			return func(n string) any { return modelPrice(m, n) }
		},
		"rate": func() func(string) any {
			f.agree(fxRate("100", 0))
			return func(n string) any { return fxRate(n, 0) }
		},
	}
	for name, subject := range subjects {
		t.Run(name, func(t *testing.T) {
			outer := f.T
			f.T = t
			defer func() { f.T = outer }()
			for _, number := range []string{"105", "95", "100"} {
				a := f.ask(subject()(number))
				if r := f.review(a); r.BeyondGuardRail || r.Obstacle != nil {
					t.Errorf("%s: %+v", number, r)
				}
				f.wantErr(f.approveAlone(a), nil, number)
				f.want("approved t", number, "SELECT concat(status, ' ', single_operator) FROM approval_requests WHERE id = $1", a.ID)
			}
			for _, number := range []string{"105.0000000001", "94.9999999999"} {
				a := f.ask(subject()(number))
				f.wantReasons(a, aboveGuardRail)
				f.wantErr(f.approveByTwo(a), nil, "the second person approves "+number)
			}
		})
	}
}

// Many small steps are measured from the last version that two people agreed on.
func TestSmallStepsDoNotAddUp(t *testing.T) {
	f := setup(t)
	m := f.model("2", "100")
	f.wantErr(f.approveAlone(f.ask(modelPrice(m, "104"))), nil, "the first step")
	second := f.ask(modelPrice(m, "108.16"))
	f.wantReasons(second, drifted)
	f.wantErr(f.approveAlone(f.ask(modelPrice(m, "104"))), nil, "a renewed price")
	f.wantErr(f.approveAlone(second), problem.GuardRail, "the second step again")

	second = f.ask(modelPrice(m, "108.16"))
	f.wantErr(f.approveByTwo(second), nil, "the second step by two")
	f.wantErr(f.approveAlone(f.ask(modelPrice(m, "112.4864"))), nil, "a step from there")
	f.wantReasons(f.ask(modelPrice(m, "116.985856")), drifted)
	f.wantErr(f.approveAlone(f.ask(modelPrice(m, "108.16"))), nil, "back")

	// Away and back: a plan that was withdrawn is no baseline.
	plan := modelPrice(m, "200")
	plan.EffectiveFrom = f.in("1 day")
	a := f.agree(plan)
	list, err := f.ModelPrices(t.Context(), Filter{ApprovalRequestID: &a.ID}, page)
	if err != nil || len(list.Data) != 1 {
		t.Fatalf("got %+v, %v", list, err)
	}
	if _, err := f.WithdrawModelPrice(t.Context(), client, f.alone, nil, list.Data[0].ID, "slipped"); err != nil {
		t.Fatal(err)
	}
	f.wantReasons(f.ask(modelPrice(m, "200")), aboveGuardRail, drifted)
	f.wantErr(f.approveAlone(f.ask(modelPrice(m, "108.16"))), nil, "the same price")
}

func TestWhatAlwaysNeedsASecondPerson(t *testing.T) {
	f := setup(t)
	f.exec("UPDATE fx_rates SET effective_to = clock_timestamp()")
	first := f.ask(fxRate("125", 0))
	f.wantReasons(first, firstVersion)
	f.wantErr(f.approveByTwo(first), nil, "the first rate")
	for name, c := range map[string]struct {
		request func() any
		want    []string
	}{
		"the first provider price": {func() any { return providerPrice(f.model(), "1") }, []string{firstVersion}},
		"the first list price":     {func() any { return modelPrice(f.model(), "1") }, []string{firstVersion}},
		"a price of zero":          {func() any { return modelPrice(f.model("0", "1"), "0") }, []string{zeroAmount}},
		"a cost of zero":           {func() any { return providerPrice(f.model("1", "1"), "0") }, []string{zeroAmount}},
		"another mode":             {func() any { return markedUp(f.model("1", "1"), 0) }, []string{modeChanged}},
		"a new fee": {func() any {
			in, fee := providerPrice(f.model("1", "1"), "1"), "0.0000000001"
			in.PerRequest = &fee
			return in
		}, []string{amountChanged}},
		"a mark-up": {func() any {
			m := f.model("1", "1")
			f.agree(markedUp(m, 2000))
			return markedUp(m, 2601)
		}, []string{aboveGuardRail}},
		"a plan in the way": {func() any {
			m := f.model("1", "2")
			plan := modelPrice(m, "2")
			plan.EffectiveFrom = f.in("1 day")
			f.wantErr(f.approveAlone(f.ask(plan)), nil, "one person plans")
			return modelPrice(m, "2")
		}, []string{withdrawsPlan}},
		"below cost":       {func() any { return modelPrice(f.model("100", "101"), "99") }, []string{belowCost}},
		"lower below cost": {func() any { return modelPrice(f.model("100", "90"), "89") }, []string{belowCost}},
	} {
		t.Run(name, func(t *testing.T) {
			outer := f.T
			f.T = t
			defer func() { f.T = outer }()
			a := f.ask(c.request())
			f.wantReasons(a, c.want...)
			f.wantErr(f.approveByTwo(a), nil, "two people")
		})
	}
}

// A list price or a rate that ends below cost needs two people, a provider that asks for more does not.
// Whoever approves it, staff are told.
func TestBelowCost(t *testing.T) {
	f := setup(t)
	alerts := 0
	expect := func(what string, by func() error, more int) {
		t.Helper()
		f.wantErr(by(), nil, what)
		if alerts += more; f.alerts(belowCost) != alerts {
			t.Errorf("%s: %d alerts, want %d", what, f.alerts(belowCost), alerts)
		}
	}
	m := f.model("100", "101")
	higher := f.ask(providerPrice(m, "104"))
	if r := f.review(higher); !r.BelowCost || r.BeyondGuardRail || r.MarginBps == nil || *r.MarginBps != -298 || *r.MarginModel != m.Slug {
		t.Errorf("got %+v", r)
	}
	expect("a provider asks for more", func() error { return f.approveAlone(higher) }, 1)
	f.want("true", "the audit row", "SELECT after->>'below_cost' FROM audit_logs WHERE target_id = $1 AND action = 'approval_request.approved'", higher.ID.String())

	expect("a better price that is still below cost", func() error { return f.approveAlone(f.ask(modelPrice(m, "102"))) }, 1)
	expect("the rate is renewed all the same", func() error { return f.approveAlone(f.ask(fxRate("125.0000000003", 0))) }, 1)
	enough := f.ask(fxRate("125", 200))
	expect("the spread pays for it", func() error { return f.approveAlone(enough) }, 0)
	f.want("null", "the audit row", "SELECT after->>'below_cost' FROM audit_logs WHERE target_id = $1 AND action = 'approval_request.approved'", enough.ID.String())
	lower := f.ask(fxRate("125", 100)) // less than 1 %, and the margin of one model becomes negative
	f.wantReasons(lower, belowCost)
	expect("two people", func() error { return f.approveByTwo(lower) }, 1)

	// A route that is stopped counts as well, but only for the change that makes its loss: the same loss at
	// a renewed rate is no news.
	f.exec("UPDATE model_routes SET status = 'disabled' WHERE id = $1", m.RouteID)
	expect("no active route, the same loss", func() error { return f.approveAlone(f.ask(fxRate("125.0000000003", 100))) }, 0)
	rate, price := f.ask(fxRate("125", 0)), f.ask(modelPrice(m, "99"))
	f.wantReasons(rate, belowCost)
	f.wantReasons(price, belowCost)
	expect("no active route, two people", func() error { return f.approveByTwo(rate) }, 1)
	expect("no active route, two people, list price", func() error { return f.approveByTwo(price) }, 1)
	dearer := f.ask(providerPrice(m, "105"))
	if r := f.review(dearer); !r.BelowCost || r.BeyondGuardRail || r.MarginBps != nil || r.MarginModel != nil ||
		len(r.OtherRoutes) != 1 || !r.OtherRoutes[0].BelowCost || r.OtherRoutes[0].ModelSlug != m.Slug || *r.OtherRoutes[0].MarginBps != -607 {
		t.Errorf("got %+v, %+v", r, r.OtherRoutes)
	}
	expect("no active route, a provider asks for more", func() error { return f.approveAlone(dearer) }, 1)

	// A plan is judged with what will be in force when it begins, and with what is planned after that.
	planned := f.model("100", "101")
	costs := providerPrice(planned, "104")
	costs.EffectiveFrom = f.in("1 day")
	expect("a planned cost", func() error { return f.approveAlone(f.ask(costs)) }, 1)
	now, later, short := f.ask(modelPrice(planned, "101")), modelPrice(planned, "101"), modelPrice(planned, "103.9")
	later.EffectiveFrom = f.in("2 days")
	if !f.review(now).BelowCost || !f.review(f.ask(later)).BelowCost || !f.review(f.ask(short)).BelowCost || f.review(f.ask(modelPrice(planned, "104"))).BelowCost {
		t.Error("the planned cost does not count for a price that is in force when it begins")
	}
	expect("the same loss, not a larger one", func() error { return f.approveAlone(now) }, 1)
}

// setRoute is what one catalog user does alone, as the role of staff.
func (f *fixture) setRoute(m catalogtest.Model, status string) error {
	f.Helper()
	if status == "active" {
		f.exec("UPDATE model_routes SET last_probe_at = now(), last_probe_status = 'passed' WHERE id = $1", m.RouteID)
	}
	_, err := f.pool.Exec(f.Context(), "UPDATE model_routes SET status = $2, updated_at = now() WHERE id = $1", m.RouteID, status)
	return err
}

// wantNoStart checks that the route is refused only because of its price.
func (f *fixture) wantNoStart(m catalogtest.Model, what string) {
	f.Helper()
	f.want("{price_not_confirmed}", what, "SELECT route_unmet($1, true)", m.RouteID)
	if f.setRoute(m, "active") == nil {
		f.Errorf("%s: the route started", what)
	}
}

// One person cannot stop a route to get around the refusal, and start it again after it.
func TestOnePersonDoesNotStopARouteToSellBelowCost(t *testing.T) {
	f := setup(t)
	m := f.model("100", "101")
	f.wantReasons(f.ask(modelPrice(m, "96")), belowCost)
	f.wantErr(f.setRoute(m, "disabled"), nil, "stop")
	f.wantReasons(f.ask(modelPrice(m, "96")), belowCost)
	f.wantErr(f.setRoute(m, "active"), nil, "with the old price it starts")
}

// Nobody agreed on a loss when the cost rose while the route was stopped. The way back is that two people
// approve the same list price again.
func TestARouteThatWouldLoseStartsOnlyWhenTwoPeopleAgree(t *testing.T) {
	f := setup(t)
	m := f.model("1", "2")
	f.wantErr(f.setRoute(m, "disabled"), nil, "stop")
	a := f.ask(providerPrice(m, "10"))
	if r := f.review(a); !r.BelowCost || r.MarginBps != nil || r.MarginModel != nil || len(r.OtherRoutes) != 1 ||
		!r.OtherRoutes[0].BelowCost || *r.OtherRoutes[0].MarginBps != -40000 {
		t.Errorf("got %+v", r)
	}
	f.wantErr(f.approveByTwo(a), nil, "two people record the cost")
	f.want("true", "the audit row", "SELECT after->>'below_cost' FROM audit_logs WHERE target_id = $1 AND action = 'approval_request.approved'", a.ID.String())
	if f.alerts(belowCost) != 1 {
		t.Errorf("%d alerts", f.alerts(belowCost))
	}
	f.wantNoStart(m, "after the cost rose")
	f.wantErr(f.approveAlone(f.ask(modelPrice(m, "2"))), nil, "one person approves the same price")
	f.wantNoStart(m, "after one person alone")
	f.agree(modelPrice(m, "2"))
	f.wantErr(f.setRoute(m, "active"), nil, "start after two people agreed")
}

// The ordinary way to a new model is a route, the first two prices and a start. All of it is judged,
// although no route is active.
func TestTheFirstPricesOfAModel(t *testing.T) {
	f := setup(t)
	m := f.model()
	f.wantErr(f.setRoute(m, "disabled"), nil, "stop")
	f.agree(modelPrice(m, "2"))
	a := f.ask(providerPrice(m, "10"))
	if r := f.review(a); !r.BelowCost || len(r.OtherRoutes) != 1 || !r.OtherRoutes[0].BelowCost {
		t.Errorf("got %+v", r)
	}
	f.wantErr(f.approveByTwo(a), nil, "two people")
	f.want("1", "alerts", "SELECT $1::int", f.alerts(belowCost))
	f.wantNoStart(m, "with a cost above the price")

	// The provider asks a fee for each request, and the list price has none: no percentage says how bad it is.
	other, fee := f.model(), "0.05"
	f.wantErr(f.setRoute(other, "disabled"), nil, "stop")
	charged := providerPrice(other, "2")
	charged.PerRequest = &fee
	f.agree(charged)
	without := f.ask(modelPrice(other, "2.5"))
	r := f.review(without)
	if !r.BelowCost || r.MarginBps != nil || r.MarginModel != nil || len(r.OtherRoutes) != 1 ||
		!r.OtherRoutes[0].BelowCost || r.OtherRoutes[0].MarginBps != nil {
		t.Errorf("got %+v, %+v", r, r.OtherRoutes)
	}
	f.wantErr(f.setRoute(other, "active"), nil, "start") // nothing is sold without a price
	r = f.review(without)
	if !r.BelowCost || r.MarginBps != nil || r.MarginModel == nil || *r.MarginModel != other.Slug || len(r.OtherRoutes) != 0 {
		t.Errorf("on an active route: got %+v", r)
	}
}

// One person cannot lower a price below a cost that is planned, or a spread below a cost and a price that are.
func TestAPlannedLossNeedsASecondPerson(t *testing.T) {
	f := setup(t)
	m := f.model("100", "110")
	dearer := providerPrice(m, "108")
	dearer.EffectiveFrom = f.in("1 day")
	f.agree(dearer)
	a := f.ask(modelPrice(m, "104.5"))
	f.wantReasons(a, belowCost)
	if r := f.review(a); !r.BelowCost || *r.MarginBps != -335 {
		t.Errorf("got %+v", r)
	}
	f.want("0", "alerts", "SELECT $1::int", f.alerts(belowCost))
	f.wantErr(f.approveByTwo(a), nil, "two people")
	f.want("1", "alerts", "SELECT $1::int", f.alerts(belowCost))

	f.agree(fxRate("125", 400)) // it covers 104.5 against 108
	f.wantReasons(f.ask(fxRate("125", 300)), belowCost)
}

// One person may always withdraw a plan. When what goes on sells below cost, staff are told.
func TestAWithdrawalThatLeavesALoss(t *testing.T) {
	f := setup(t)
	m := f.model("100", "110")
	list, cost := modelPrice(m, "300"), providerPrice(m, "250")
	list.EffectiveFrom = f.in("1 day")
	cost.EffectiveFrom = list.EffectiveFrom
	planned := func(a approvals.Approval) uuid.UUID {
		t.Helper()
		got, err := f.ModelPrices(t.Context(), Filter{ApprovalRequestID: &a.ID}, page)
		if err != nil || len(got.Data) != 1 {
			t.Fatalf("got %+v, %v", got, err)
		}
		return got.Data[0].ID
	}
	mark := func(want string, id uuid.UUID) {
		t.Helper()
		f.want("plan_withdrawn"+want, "the audit row",
			"SELECT concat(split_part(action, '.', 2), ' ' || (after->>'below_cost')) FROM audit_logs WHERE target_id = $1", id.String())
	}

	harmless := planned(f.agree(list)) // before the cost is planned
	if _, err := f.WithdrawModelPrice(t.Context(), client, f.alone, nil, harmless, "x"); err != nil {
		t.Fatal(err)
	}
	mark("", harmless)
	f.want("0", "alerts", "SELECT $1::int", f.alerts(belowCost))

	half := planned(f.agree(list))
	f.agree(cost)
	f.want("0", "alerts", "SELECT $1::int", f.alerts(belowCost))
	if _, err := f.WithdrawModelPrice(t.Context(), client, f.alone, nil, half, "x"); err != nil {
		t.Fatal(err)
	}
	mark(" true", half)
	f.want("1", "alerts", "SELECT $1::int", f.alerts(belowCost))
	f.want("2", "withdrawals", "SELECT $1::int", f.alerts("plan_withdrawn"))
	f.wantErr(f.setRoute(m, "disabled"), nil, "stop")
	f.wantNoStart(m, "with a planned loss")

	// The same with a planned spread that a planned cost needs.
	covered := f.model("100", "110")
	rate, dearer := fxRate("125", 1000), providerPrice(covered, "115")
	rate.EffectiveFrom = f.in("12 hours")
	dearer.EffectiveFrom = rate.EffectiveFrom
	a := f.agree(rate)
	f.agree(dearer)
	f.want("1", "alerts", "SELECT $1::int", f.alerts(belowCost))
	got, err := f.FXRates(t.Context(), Filter{ApprovalRequestID: &a.ID}, page)
	if err != nil || len(got.Data) != 1 {
		t.Fatalf("got %+v, %v", got, err)
	}
	if _, err := f.WithdrawFXRate(t.Context(), client, f.alone, nil, got.Data[0].ID, "x"); err != nil {
		t.Fatal(err)
	}
	mark(" true", got.Data[0].ID)
	f.want("2", "alerts", "SELECT $1::int", f.alerts(belowCost))
}

// wantLoss checks that the approver, the audit log and staff hear of a loss, and approves by two.
func (f *fixture) wantLoss(what string, a approvals.Approval) {
	f.Helper()
	before := f.alerts(belowCost)
	if r := f.review(a); !r.BelowCost || !slices.Contains(r.Reasons, belowCost) && a.SubjectType != providerPrices.subject {
		f.Errorf("%s: the review says nothing: %+v", what, r)
	}
	f.wantErr(f.approveByTwo(a), nil, what)
	f.want("true", what, "SELECT after->>'below_cost' FROM audit_logs WHERE target_id = $1 AND action = 'approval_request.approved'", a.ID.String())
	if got := f.alerts(belowCost) - before; got != 1 {
		f.Errorf("%s: %d alerts", what, got)
	}
}

// A plan that is put off leaves the version in force for longer. When the other half of the plan begins in
// between, an active route sells below cost until the new beginning.
func TestAPlanThatIsPutOff(t *testing.T) {
	for name, c := range map[string]struct {
		cost, list string // now
		plan       func(m catalogtest.Model, at *string) (moved, other any)
	}{
		"a list price": {"90", "100", func(m catalogtest.Model, at *string) (any, any) {
			list, cost := modelPrice(m, "200"), providerPrice(m, "150")
			list.EffectiveFrom, cost.EffectiveFrom = at, at
			return list, cost
		}},
		"a price cut of the provider": {"90", "100", func(m catalogtest.Model, at *string) (any, any) {
			cost, list := providerPrice(m, "50"), modelPrice(m, "60")
			cost.EffectiveFrom, list.EffectiveFrom = at, at
			return cost, list
		}},
		"a rate": {"100", "110", func(m catalogtest.Model, at *string) (any, any) {
			rate, cost := fxRate("125", 1000), providerPrice(m, "115")
			rate.EffectiveFrom, cost.EffectiveFrom = at, at
			return rate, cost
		}},
	} {
		t.Run(name, func(t *testing.T) {
			f := setup(t)
			m := f.model(c.cost, c.list)
			moved, other := c.plan(m, f.in("1 hour"))
			f.agree(moved)
			f.agree(other)
			f.want("0", "alerts for the plan", "SELECT $1::int", f.alerts(belowCost))
			later, _ := c.plan(m, f.in("23 hours"))
			f.wantLoss("put off", f.ask(later))
		})
	}
}

// The price that the approver sees is the one that he agrees to, not the one that goes on until then.
func TestThePriceOfAStoppedRouteWhenAPlanIsPutOff(t *testing.T) {
	f := setup(t)
	m := f.model("90", "100")
	f.wantErr(f.setRoute(m, "disabled"), nil, "stop")
	plan := modelPrice(m, "101")
	plan.EffectiveFrom = f.in("1 hour")
	f.agree(plan)
	plan = modelPrice(m, "102")
	plan.EffectiveFrom = f.in("2 hours")
	if r := f.review(f.ask(plan)); r.BelowCost || len(r.OtherRoutes) != 1 || r.OtherRoutes[0].ListPrice.Input.String() != "102" || !r.OtherRoutes[0].PriceConfirmed {
		t.Errorf("got %+v", r)
	}
}

// A change from now on takes away a planned spread that a stopped route needs. The loss is one of this
// change: with the plan there was none.
func TestAChangeThatReplacesThePlanOfAStoppedRoute(t *testing.T) {
	f := setup(t)
	m := f.model("100", "110")
	f.wantErr(f.setRoute(m, "disabled"), nil, "stop")
	rate, dearer := fxRate("125", 1000), providerPrice(m, "115")
	rate.EffectiveFrom = f.in("1 hour")
	dearer.EffectiveFrom = rate.EffectiveFrom
	f.agree(rate)
	f.agree(dearer)
	f.want("0", "alerts", "SELECT $1::int", f.alerts(belowCost))
	f.wantLoss("the plan is replaced", f.ask(fxRate("125", 0)))
}

// Without the two plans together a planned cost is not covered. Each withdrawal alone is harmless, so the
// second one has to see the first.
func TestTwoWithdrawalsAtOnce(t *testing.T) {
	f := setup(t)
	m := f.model("100", "110")
	rate, list, cost := fxRate("125", 1000), modelPrice(m, "120"), providerPrice(m, "115")
	rate.EffectiveFrom = f.in("1 hour")
	list.EffectiveFrom, cost.EffectiveFrom = rate.EffectiveFrom, rate.EffectiveFrom
	ofRate, ofList := f.agree(rate), f.agree(list)
	f.agree(cost)
	rates, err := f.FXRates(t.Context(), Filter{ApprovalRequestID: &ofRate.ID}, page)
	if err != nil {
		t.Fatal(err)
	}
	lists, err := f.ModelPrices(t.Context(), Filter{ApprovalRequestID: &ofList.ID}, page)
	if err != nil {
		t.Fatal(err)
	}
	f.exec("UPDATE staff_users SET status = 'active' WHERE id = $1", f.colleague.User.ID)
	// Somebody else writes the audit log for a moment, so that both are under way at the same time.
	other, err := f.owner.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := other.Exec(t.Context(), "INSERT INTO audit_logs (id, actor_type, action, target_type, target_id) VALUES ($1, 'system', 'x.y', 'x', 'x')", ids.New()); err != nil {
		t.Fatal(err)
	}
	var both sync.WaitGroup
	both.Go(func() {
		_, err := f.WithdrawFXRate(t.Context(), client, f.alone, nil, rates.Data[0].ID, "x")
		f.wantErr(err, nil, "the rate")
	})
	both.Go(func() {
		_, err := f.WithdrawModelPrice(t.Context(), client, f.colleague, nil, lists.Data[0].ID, "x")
		f.wantErr(err, nil, "the list price")
	})
	time.Sleep(500 * time.Millisecond)
	if err := other.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	both.Wait()
	f.want("2 1", "withdrawals, and marks of a loss", "SELECT concat(count(*), ' ', count(after->>'below_cost')) FROM audit_logs WHERE action LIKE '%plan_withdrawn'")
	f.want("1", "alerts", "SELECT $1::int", f.alerts(belowCost))
}

// The mark "below cost" is never without a row that says where the loss is.
func TestTheReviewNamesTheRouteThatLoses(t *testing.T) {
	f := setup(t)
	m, dear := f.model("2", "100"), f.model("150", "160")
	list := f.ask(modelPrice(m, "96")) // no loss, and within the guard rail
	younger := ids.New()
	f.exec("INSERT INTO model_routes (id, model_id, provider_model_id, gateway_profile_id) SELECT $1, $2, $3, id FROM gateway_profiles WHERE name = 'managed-default'",
		younger, m.ID, dear.ProviderModelID)
	if r := f.review(list); !r.BelowCost || len(r.OtherRoutes) != 1 || r.OtherRoutes[0].ID != younger || !r.OtherRoutes[0].BelowCost || r.OtherRoutes[0].PriceConfirmed {
		t.Errorf("a list price: got %+v", r)
	}

	// A stopped route whose cost became too high after the request is not confirmed either.
	late := f.model("100", "110")
	f.wantErr(f.setRoute(late, "disabled"), nil, "stop")
	again := f.ask(modelPrice(late, "110"))
	if r := f.review(again); r.BelowCost || len(r.OtherRoutes) != 1 || !r.OtherRoutes[0].PriceConfirmed {
		t.Errorf("before the cost: got %+v", r)
	}
	f.agree(providerPrice(late, "120"))
	if r := f.review(again); len(r.OtherRoutes) != 1 || !r.OtherRoutes[0].BelowCost || r.OtherRoutes[0].PriceConfirmed {
		t.Errorf("after the cost: got %+v", r)
	}
	f.wantErr(f.approveByTwo(again), nil, "two people")
	f.wantNoStart(late, "with a cost that they did not know")

	// A rate concerns every route. Only those that lose because of the change are named.
	f.agree(fxRate("125", 700))
	stopped, fine := f.model("100", "95"), f.model("1", "2")
	f.wantErr(f.setRoute(stopped, "disabled"), nil, "stop")
	f.wantErr(f.setRoute(fine, "disabled"), nil, "stop")
	r := f.review(f.ask(fxRate("125", 100)))
	named := map[string]bool{}
	for _, o := range r.OtherRoutes {
		named[o.ModelSlug] = o.BelowCost && !o.PriceConfirmed && o.ListPrice != nil
	}
	if !r.BelowCost || !named[m.Slug] || !named[late.Slug] || !named[stopped.Slug] || len(named) != 3 {
		t.Errorf("a rate: got %+v", r)
	}
	if r := f.review(f.ask(fxRate("125.01", 700))); len(r.OtherRoutes) != 0 {
		t.Errorf("a renewed rate: got %+v", r)
	}
}

// What the provider charges for can be free for customers. A higher cost is a larger loss all the same.
func TestAFreeAmountThatCostsMore(t *testing.T) {
	f := setup(t)
	m := f.model("2", "3")
	f.wantErr(f.setRoute(m, "disabled"), nil, "stop")
	fee, higher := "0.05", "0.0525"
	in := providerPrice(m, "2")
	in.PerRequest = &fee
	f.agree(in)
	in.PerRequest = &higher
	f.wantLoss("a higher fee", f.ask(in))
	in.Source = "the same again"
	if r := f.review(f.ask(in)); r.BelowCost {
		t.Errorf("the same fee: got %+v", r)
	}
}

// The limit of the guard rail is the one of the setting, at the time of the decision.
func TestTheGuardRailIsASetting(t *testing.T) {
	f := setup(t)
	a := f.ask(modelPrice(f.model("2", "100"), "110"))
	f.wantReasons(a, aboveGuardRail)
	f.exec("UPDATE system_settings SET value = '1000' WHERE key = 'price_guard_rail_bps'")
	f.wantErr(f.approveAlone(a), nil, "with a wider rail")
	f.exec("DELETE FROM system_settings WHERE key = 'price_guard_rail_bps'")
	if err := f.approveAlone(f.ask(modelPrice(f.model("2", "100"), "100"))); err == nil {
		t.Error("approved without knowing the limit")
	}
}

// Exit criterion 3: a model with a price moves to another provider model only after two people approved
// the price again.
func TestAModelMovesOnlyWithAPriceThatTwoPeopleApprovedAgain(t *testing.T) {
	f := setup(t)
	for name, price := range map[string]func(m modelOf) any{
		"fixed":     func(m modelOf) any { return modelPrice(m.Model, "100") },
		"cost_plus": func(m modelOf) any { return markedUp(m.Model, 2000) },
	} {
		m, target := modelOf{f.model("2", "100")}, f.model("3", "100")
		f.agree(price(m))
		// The second route, as staff make it. Its provider model is fit and probed.
		route := ids.New()
		f.exec("INSERT INTO model_routes (id, model_id, provider_model_id, gateway_profile_id) SELECT $1, $2, $3, id FROM gateway_profiles WHERE name = 'managed-default'",
			route, m.ID, target.ProviderModelID)
		f.exec("UPDATE model_routes SET last_probe_at = now(), last_probe_status = 'passed' WHERE id = $1", route)
		f.exec("UPDATE model_routes SET status = 'disabled' WHERE id = $1", m.RouteID)
		activate := func() error {
			tx := f.begin()
			defer func() { _ = tx.Rollback(t.Context()) }()
			// The provider first, as everybody who activates a route.
			if _, err := tx.Exec(t.Context(), "SELECT FROM providers WHERE id = $1 FOR NO KEY UPDATE", target.ProviderID); err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(t.Context(), "UPDATE model_routes SET status = 'active', updated_at = now() WHERE id = $1", route); err != nil {
				return err
			}
			return tx.Commit(t.Context())
		}
		refused := func(when string) {
			t.Helper()
			f.want("{price_not_confirmed}", name+" "+when, "SELECT route_unmet($1, true)", route)
			if err := activate(); err == nil {
				t.Errorf("%s: active %s", name, when)
			}
		}
		refused("with the price of the old route")

		again := f.ask(price(m))
		other := f.review(again).OtherRoutes
		found := false
		for _, r := range other {
			found = found || r.ID == route && r.PriceConfirmed && r.ProviderSlug == target.Provider() && r.UpstreamModelID == target.Upstream() && r.ListPrice != nil && r.MarginBps != nil
		}
		if !found {
			t.Errorf("%s: the approver does not see the new route: %+v", name, other)
		}
		f.wantErr(f.approveAlone(again), nil, "one person approves the same price")
		refused("after one person alone")

		f.agree(price(m))
		f.want("{}", name, "SELECT route_unmet($1, true)", route)
		if err := activate(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestReview(t *testing.T) {
	f := setup(t)
	m := f.model("2", "100")
	a := f.ask(modelPrice(m, "110"))
	// A route that was made after the request is not confirmed by it.
	late := f.model("50", "60")
	f.exec("INSERT INTO model_routes (id, model_id, provider_model_id, gateway_profile_id) SELECT $1, $2, $3, id FROM gateway_profiles WHERE name = 'managed-default'",
		ids.New(), m.ID, late.ProviderModelID)
	r := f.review(a)
	if r.Replaces == nil || r.ChangeBps == nil || *r.ChangeBps != 1000 || r.Obstacle != nil || r.MarginBps == nil || *r.MarginBps != 9818 ||
		*r.MarginModel != m.Slug || r.BelowCost || len(r.OtherRoutes) != 1 || r.OtherRoutes[0].PriceConfirmed {
		t.Errorf("got %+v", r)
	}
	next := f.review(f.ask(modelPrice(m, "110")))
	if len(next.OtherRoutes) != 1 || *next.OtherRoutes[0].MarginBps != 5454 || !next.OtherRoutes[0].PriceConfirmed {
		t.Errorf("got %+v", next.OtherRoutes)
	}

	// Somebody was faster.
	f.agree(modelPrice(m, "105"))
	if r = f.review(a); r.Obstacle == nil || *r.Obstacle != obstacleChanged {
		t.Errorf("got %+v", r)
	}
	// A rate concerns every model that customers can use. One of them earns least.
	rate := f.review(f.ask(fxRate("125", 100)))
	if len(rate.OtherRoutes) != 0 || *rate.MarginModel != late.Slug || *rate.MarginBps != 1749 || *rate.ChangeBps != 100 {
		t.Errorf("got %+v", rate)
	}
	first := f.review(f.ask(modelPrice(f.model(), "1")))
	if first.Replaces != nil || first.ChangeBps != nil || first.MarginBps != nil || first.MarginModel != nil {
		t.Errorf("a model without a provider price: %+v", first)
	}

	// The review waits for no approval that is under way, and stops none.
	tx := f.begin()
	if _, err := modelPrices.read(t.Context(), tx, &m.ID, true); err != nil {
		t.Fatal(err)
	}
	f.review(a)

	_ = tx.Rollback(t.Context())
}
