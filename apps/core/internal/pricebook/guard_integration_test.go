//go:build integration

package pricebook

import (
	"testing"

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

	// Only what customers can use counts.
	f.exec("UPDATE model_routes SET status = 'disabled' WHERE id = $1", m.RouteID)
	expect("no active route", func() error { return f.approveAlone(f.ask(fxRate("125", 0))) }, 0)
	expect("no active route, list price", func() error { return f.approveAlone(f.ask(modelPrice(m, "99"))) }, 0)

	// A plan is judged with what will be in force when it begins.
	planned := f.model("100", "101")
	costs := providerPrice(planned, "104")
	costs.EffectiveFrom = f.in("1 day")
	expect("a planned cost", func() error { return f.approveAlone(f.ask(costs)) }, 1)
	now, later := f.ask(modelPrice(planned, "101")), modelPrice(planned, "101")
	later.EffectiveFrom = f.in("2 days")
	if f.review(now).BelowCost || !f.review(f.ask(later)).BelowCost {
		t.Error("the planned cost counts before it begins, or not when it has begun")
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
		for _, r := range *other {
			found = found || r.ID == route && r.ProviderSlug == target.Provider() && r.UpstreamModelID == target.Upstream() && r.ListPrice != nil && r.MarginBps != nil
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
		*r.MarginModel != m.Slug || r.BelowCost || r.OtherRoutes == nil || len(*r.OtherRoutes) != 0 {
		t.Errorf("got %+v", r)
	}
	next := f.review(f.ask(modelPrice(m, "110")))
	if len(*next.OtherRoutes) != 1 || *(*next.OtherRoutes)[0].MarginBps != 5454 {
		t.Errorf("got %+v", next.OtherRoutes)
	}

	// Somebody was faster.
	f.agree(modelPrice(m, "105"))
	if r = f.review(a); r.Obstacle == nil || *r.Obstacle != obstacleChanged {
		t.Errorf("got %+v", r)
	}
	// A rate concerns every model that customers can use. One of them earns least.
	rate := f.review(f.ask(fxRate("125", 100)))
	if rate.OtherRoutes != nil || *rate.MarginModel != late.Slug || *rate.MarginBps != 1749 || *rate.ChangeBps != 100 {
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
