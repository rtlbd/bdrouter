//go:build integration

package pricebook

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/rtlbd/bdrouter/apps/core/internal/approvals"
	"github.com/rtlbd/bdrouter/apps/core/internal/audit"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/problem"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/webapi"
	"github.com/rtlbd/bdrouter/apps/core/internal/staff"
	"github.com/rtlbd/bdrouter/apps/core/internal/staff/stafftest"
)

// planned gives a request a beginning.
func planned(in any, at *string) any {
	switch in := in.(type) {
	case ProviderPriceRequest:
		in.EffectiveFrom = at
		return in
	case ModelPriceRequest:
		in.EffectiveFrom = at
		return in
	case FXRateRequest:
		in.EffectiveFrom = at
		return in
	default:
		panic("no request")
	}
}

// chain writes the versions of a table that did not come from the seed: the input or the market rate,
// whether each ends where the next one begins, and whether it was withdrawn.
const chain = `SELECT string_agg(CASE WHEN effective_to = effective_from THEN 'withdrawn ' ELSE '' END || n ||
	CASE WHEN effective_to IS NULL THEN ' open' WHEN effective_to = effective_from THEN '' WHEN follows THEN ' then' ELSE ' ends' END, ', ' ORDER BY id)
  FROM (SELECT v.*, EXISTS (SELECT FROM %t o WHERE o.effective_from = v.effective_to AND o.id <> v.id AND %k AND NOT isempty(tstzrange(o.effective_from, o.effective_to))) AS follows,
               trim_scale(%n)::text AS n FROM %t v WHERE %w) v`

func (f *fixture) chain(want, what string, b *book, subject *uuid.UUID) {
	f.Helper()
	number, same, where := "v.input_usd_per_mtok", "", ""
	switch b {
	case providerPrices:
		same, where = "o.provider_model_id = v.provider_model_id", "v.provider_model_id = $1"
	case modelPrices:
		same, where = "o.model_id = v.model_id", "v.model_id = $1"
	case fxRates:
		number, same, where = "v.mid_rate", "true", "$1::uuid IS NULL"
	}
	f.want(want, what, strings.NewReplacer("%t", b.table, "%k", same, "%n", number, "%w", where).Replace(chain), subject)
}

func TestVersionsFollowEachOther(t *testing.T) {
	f := setup(t)
	m := f.model("1", "2")
	for name, c := range map[string]struct {
		b       *book
		subject *uuid.UUID
		base    string
		make    func(string) any
	}{
		"provider price": {providerPrices, &m.ProviderModelID, "1", func(n string) any { return providerPrice(m, n) }},
		"list price":     {modelPrices, &m.ID, "2", func(n string) any { return modelPrice(m, n) }},
		"rate":           {fxRates, nil, "125", func(n string) any { return fxRate(n, 0) }},
	} {
		t.Run(name, func(t *testing.T) {
			outer := f.T
			f.T = t
			defer func() { f.T = outer }()
			f.agree(c.make("3"))
			f.chain(c.base+" then, 3 open", "at once", c.b, c.subject)
			f.agree(planned(c.make("4"), f.in("2 hours")))
			f.chain(c.base+" then, 3 then, 4 open", "a plan", c.b, c.subject)
			// An urgent price before the plan takes its place.
			f.agree(c.make("5"))
			f.chain(c.base+" then, 3 then, withdrawn 4, 5 open", "in place of the plan", c.b, c.subject)
			f.agree(planned(c.make("6"), f.in("2 hours")))
			f.agree(planned(c.make("7"), f.in("3 hours")))
			f.chain(c.base+" then, 3 then, withdrawn 4, 5 then, withdrawn 6, 7 open", "a later plan", c.b, c.subject)
			f.want("0", "versions without an approval of their own", "SELECT count(*) - count(DISTINCT v.approval_request_id) FILTER (WHERE a.status = 'approved' AND a.kind = $1) FROM "+
				c.b.table+" v LEFT JOIN approval_requests a ON a.id = v.approval_request_id", c.b.kind)
			f.want("0", "moments with two versions or none", "SELECT count(*) FROM "+c.b.table+` v WHERE effective_to IS NOT NULL AND NOT isempty(tstzrange(effective_from, effective_to))
				AND NOT EXISTS (SELECT FROM `+c.b.table+` o WHERE o.effective_from = v.effective_to)`)
		})
	}

	// What the approver saw, and what the audit log keeps.
	next := f.model("1", "2")
	in := modelPrice(next, "2.50")
	fee := "0.010"
	in.PerRequest, in.Reason = &fee, " a reason "
	a := f.agree(in)
	f.want("a reason", "the reason", "SELECT reason FROM approval_requests WHERE id = $1", a.ID)
	f.want(`{"fee": "0.01", "old": "2", "from": null, "mode": "fixed", "plan": null, "input": "2.5"}`, "the payload", `
		SELECT json_build_object('mode', payload->'new'->'pricing_mode', 'input', payload->'new'->'input_usd_per_mtok', 'fee', payload->'new'->'per_request_usd',
			'from', payload->'effective_from', 'old', payload->'replaces'->'values'->'input_usd_per_mtok', 'plan', payload->'withdraws')::jsonb
		  FROM approval_requests WHERE id = $1`, a.ID)
	f.want("true", "the audit row", `
		SELECT l.before->>'input_usd_per_mtok' = '2' AND l.after->>'input_usd_per_mtok' = '2.5' AND l.after->>'version_id' = n.id::text
		       AND l.after->>'ended_version_id' = o.id::text AND l.after->'withdrawn_version_id' = 'null' AND l.after ? 'effective_from'
		       AND n.created_by = r.requested_by AND n.approval_request_id = r.id
		  FROM audit_logs l JOIN approval_requests r ON r.id::text = l.target_id
		  JOIN model_price_versions n ON n.approval_request_id = r.id
		  JOIN model_price_versions o ON o.model_id = n.model_id AND o.effective_to = n.effective_from
		 WHERE l.action = 'approval_request.approved' AND r.id = $1`, a.ID)
}

// A request that no longer fits is refused and stays pending.
func TestApplyRefuses(t *testing.T) {
	f := setup(t)
	refused := func(what string, a approvals.Approval, detail string) {
		t.Helper()
		err := f.approveByTwo(a)
		f.wantErr(err, problem.ApprovalNotApplied, what)
		if refusal := (*problem.Error)(nil); errors.As(err, &refusal) && refusal.Details.Detail != detail {
			t.Errorf("%s: got %q", what, refusal.Details.Detail)
		}
		f.want("pending", what, "SELECT status FROM approval_requests WHERE id = $1", a.ID)
	}
	m := f.model("1", "2")
	first, second := f.ask(modelPrice(m, "3")), f.ask(modelPrice(m, "4"))
	f.wantErr(f.approveByTwo(first), nil, "the faster one")
	refused("the slower one", second, obstacleChanged)
	f.chain("2 then, 3 open", "after the refusal", modelPrices, &m.ID)

	late := f.ask(planned(modelPrice(m, "4"), f.in("1 hour")))
	f.rewrite("approval_requests", `SET payload = jsonb_set(payload, '{effective_from}', to_jsonb(clock_timestamp())) WHERE id = $1`, late.ID)
	refused("the planned time has passed", late, obstaclePassed)

	plan := f.version(f.agree(planned(modelPrice(m, "5"), f.in("1 hour"))))
	urgent := f.ask(modelPrice(m, "6"))
	f.move(plan, "59 seconds")
	refused("the plan begins in a moment", urgent, obstacleImminent)
	if _, err := f.send(modelPrice(m, "7")); !errors.Is(err, problem.Conflict) {
		t.Errorf("a request in the last minute: %v", err)
	}
	f.move(plan, "2 minutes")
	f.wantErr(f.approveByTwo(urgent), nil, "two minutes before the plan")

	rate := f.ask(fxRate("126", 0))
	f.rewrite("approval_requests", "SET created_at = now() - interval '24 hours 1 second' WHERE id = $1", rate.ID)
	f.exec("UPDATE system_settings SET value = '720' WHERE key = 'approval_lifetime_hours'")
	refused("the rate was looked up yesterday", rate, obstacleRateOld)
	later := f.ask(planned(fxRate("126", 0), f.in("23 hours")))
	f.rewrite("approval_requests", "SET created_at = now() - interval '2 hours' WHERE id = $1", later.ID)
	refused("the rate will be too old when it begins", later, obstacleRateOld)

	f.want("0", "alerts", "SELECT count(*) FROM audit_logs WHERE after ? 'below_cost'")
}

func TestRequestsAreChecked(t *testing.T) {
	f := setup(t)
	m := f.model("1", "2")
	id := m.ID.String()
	text := func(s string) *string { return &s }
	whole := func(n int64) *int64 { return &n }
	for name, c := range map[string]struct {
		in    any
		field string // empty when it is accepted
	}{
		"all amounts at their limit": {ProviderPriceRequest{ProviderModelID: m.ProviderModelID.String(), Source: "x", Reason: "x",
			Amounts: Amounts{Input: text("10000.0000000000"), Output: text("0"), CachedRead: text("0.0000000001"), CachedWrite: text("10000"), PerRequest: text("100")}}, ""},
		"above the limit":           {providerPrice(m, "10000.0000000001"), "input_usd_per_mtok output_usd_per_mtok"},
		"a fee above the limit":     {ProviderPriceRequest{ProviderModelID: m.ProviderModelID.String(), Source: "x", Reason: "x", Amounts: Amounts{Input: text("1"), Output: text("1"), PerRequest: text("100.01")}}, "per_request_usd"},
		"too many digits":           {providerPrice(m, "0.00000000001"), "input_usd_per_mtok output_usd_per_mtok"},
		"too many digits before":    {providerPrice(m, "00000000001"), "input_usd_per_mtok output_usd_per_mtok"},
		"a negative price":          {providerPrice(m, "-1"), "input_usd_per_mtok output_usd_per_mtok"},
		"an exponent":               {providerPrice(m, "1e3"), "input_usd_per_mtok output_usd_per_mtok"},
		"no number":                 {providerPrice(m, "NaN"), "input_usd_per_mtok output_usd_per_mtok"},
		"a line after the number":   {providerPrice(m, "1\n"), "input_usd_per_mtok output_usd_per_mtok"},
		"nothing":                   {ProviderPriceRequest{}, "provider_model_id input_usd_per_mtok output_usd_per_mtok source reason"},
		"an unknown model":          {ModelPriceRequest{ModelID: ids.New().String(), PricingMode: fixed, Amounts: both("1"), Reason: "x"}, "model_id"},
		"an unknown provider model": {ProviderPriceRequest{ProviderModelID: id, Amounts: both("1"), Source: "x", Reason: "x"}, "provider_model_id"},
		"no mode":                   {ModelPriceRequest{ModelID: id, Amounts: both("1"), Reason: "x"}, "pricing_mode"},
		"fixed with a mark-up":      {ModelPriceRequest{ModelID: id, PricingMode: fixed, MarkupBps: whole(0), Amounts: both("1"), Reason: "x"}, "markup_bps"},
		"fixed without amounts":     {ModelPriceRequest{ModelID: id, PricingMode: fixed, Reason: "x"}, "input_usd_per_mtok output_usd_per_mtok"},
		"a mark-up":                 {markedUp(m, 100_000), ""},
		"a mark-up above the limit": {markedUp(m, 100_001), "markup_bps"},
		"a negative mark-up":        {markedUp(m, -1), "markup_bps"},
		"cost_plus without mark-up": {ModelPriceRequest{ModelID: id, PricingMode: costPlus, Reason: "x"}, "markup_bps"},
		"cost_plus with an amount":  {ModelPriceRequest{ModelID: id, PricingMode: costPlus, MarkupBps: whole(1), Amounts: Amounts{PerRequest: text("1")}, Reason: "x"}, "per_request_usd"},
		"a rate at its limit":       {fxRate("1000000", 5000), ""},
		"a rate above the limit":    {fxRate("1000000.1", 0), "mid_rate"},
		"no rate at all":            {fxRate("0.0", 0), "mid_rate"},
		"a spread above the limit":  {fxRate("125", 5001), "spread_bps"},
		"a negative spread":         {fxRate("125", -1), "spread_bps"},
		"no field of a rate":        {FXRateRequest{}, "base_currency quote_currency mid_rate spread_bps source reason"},
		"other currencies":          {FXRateRequest{Base: "BDT", Quote: "USD", MidRate: text("1"), SpreadBps: whole(0), Source: "x", Reason: "x"}, "base_currency quote_currency"},
		"a time that has passed":    {planned(modelPrice(m, "2"), f.in("-1 second")), "effective_from"},
		"a time that is none":       {planned(modelPrice(m, "2"), text("tomorrow")), "effective_from"},
		"a price in 90 days":        {planned(modelPrice(m, "2"), f.in("89 days 23 hours")), ""},
		"a price after that":        {planned(modelPrice(m, "2"), f.in("90 days 1 minute")), "effective_from"},
		"a rate for tomorrow":       {planned(fxRate("125", 0), f.in("23 hours 59 minutes")), ""},
		"a rate after that":         {planned(fxRate("125", 0), f.in("24 hours 1 minute")), "effective_from"},
		"a long source":             {FXRateRequest{Base: "USD", Quote: "BDT", MidRate: text("1"), SpreadBps: whole(0), Source: strings.Repeat("x", 201), Reason: "x"}, "source"},
	} {
		_, err := f.send(c.in)
		got := []string{}
		if refusal := (*problem.Error)(nil); errors.As(err, &refusal) && errors.Is(err, problem.Invalid("", "")) {
			for _, e := range refusal.Details.Errors {
				got = append(got, e.Field)
			}
		} else if err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if strings.Join(got, " ") != c.field {
			t.Errorf("%s: got %v, want %q", name, got, c.field)
		}
	}

	// The rate that customers pay is computed once, half up, and the database computes the same.
	a := f.agree(fxRate("122.3456789015", 150))
	f.want("124.1808640850", "the rate", "SELECT rate FROM fx_rates WHERE approval_request_id = $1", a.ID)
	f.want("124.180864085", "the rate that the approver saw", "SELECT payload->'new'->>'rate' FROM approval_requests WHERE id = $1", a.ID)
}

// Exit criterion 3: one person withdraws a plan, not in the last minute, and the version before goes on.
func TestOnePersonWithdrawsAPlan(t *testing.T) {
	f := setup(t)
	m := f.model("1", "2")
	first := f.agree(modelPrice(m, "3"))
	plan := f.agree(planned(modelPrice(m, "30"), f.in("1 hour")))
	id := f.version(plan)
	pending := f.ask(modelPrice(m, "4")) // it would replace the plan

	_, err := f.WithdrawModelPrice(t.Context(), client, f.alone, nil, id, "  ")
	f.wantErr(err, problem.Invalid("", ""), "without a reason")
	_, err = f.WithdrawModelPrice(t.Context(), client, f.alone, nil, ids.New(), "x")
	f.wantErr(err, problem.NotFound, "no version")
	_, err = f.WithdrawProviderPrice(t.Context(), client, f.alone, nil, id, "x")
	f.wantErr(err, problem.NotFound, "a version of another table")
	_, err = f.WithdrawModelPrice(t.Context(), client, f.colleague, nil, id, "x")
	f.wantErr(err, problem.Unauthenticated, "a session that has ended")
	_, err = f.WithdrawModelPrice(t.Context(), client, f.alone, nil, f.version(first), "x")
	f.wantErr(err, problem.Conflict, "the version in force")

	// Somebody writes to the audit log and does not come to an end. The change is not kept without its row.
	tx := f.begin()
	if err := audit.Write(t.Context(), tx, audit.Entry{Actor: audit.Staff(f.alone.User.ID), Action: audit.SettingUpdated, TargetType: "x"}); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	_, err = f.WithdrawModelPrice(t.Context(), client, f.alone, nil, id, "x")
	f.wantErr(err, problem.Unavailable(0), "the audit log is held")
	if waited := time.Since(started); waited < audit.LockTimeout || waited > lastMinute/2 {
		t.Errorf("waited %s", waited)
	}
	_ = tx.Rollback(t.Context())
	f.chain("2 then, 3 then, 30 open", "nothing was withdrawn", modelPrices, &m.ID)
	if f.alerts("plan_withdrawn") != 0 {
		t.Error("an alert without a withdrawal")
	}

	// The minute is far above that wait, so nobody is charged at a version that is then called withdrawn.
	f.move(id, "59 seconds")
	_, err = f.WithdrawModelPrice(t.Context(), client, f.alone, nil, id, "x")
	f.wantErr(err, problem.Conflict, "in the last minute")
	f.move(id, "70 seconds")
	withdrawn, err := f.WithdrawModelPrice(t.Context(), client, f.alone, nil, id, " slipped ")
	f.wantErr(err, nil, "withdraw")
	if withdrawn.ID != id || withdrawn.Status != "withdrawn" || withdrawn.EffectiveTo == nil || !withdrawn.EffectiveTo.Equal(withdrawn.EffectiveFrom) {
		t.Errorf("got %+v", withdrawn)
	}
	f.chain("2 then, 3 open, withdrawn 30", "the version before goes on", modelPrices, &m.ID)
	f.want("true", "the audit row", `SELECT count(*) = 1 AND bool_and(before IS NULL AND after = jsonb_build_object('reason', 'slipped', 'version_id', $1::text, 'reopened_version_id', $2::text)
		AND actor_id = $3 AND target_type = 'model_price' AND target_id = $1) FROM audit_logs WHERE action = 'model_price.plan_withdrawn'`, id.String(), f.version(first).String(), f.alone.User.ID)
	if f.alerts("plan_withdrawn") != 1 {
		t.Error("no alert")
	}
	_, err = f.WithdrawModelPrice(t.Context(), client, f.alone, nil, id, "x")
	f.wantErr(err, problem.Conflict, "twice")
	f.wantErr(f.approveByTwo(pending), problem.ApprovalNotApplied, "a request that names the plan")

	// The others, and a first version that never began.
	rate, err := f.WithdrawFXRate(t.Context(), client, f.alone, nil, f.version(f.agree(planned(fxRate("130", 0), f.in("1 hour")))), "x")
	if err != nil || rate.Status != "withdrawn" || rate.MidRate != "130" {
		t.Errorf("got %+v, %v", rate, err)
	}
	f.chain("125 open, withdrawn 130", "the rate", fxRates, nil)
	fresh := f.model()
	cost, err := f.WithdrawProviderPrice(t.Context(), client, f.alone, nil, f.version(f.agree(planned(providerPrice(fresh, "9"), f.in("1 hour")))), "x")
	if err != nil || cost.Status != "withdrawn" || cost.Source != "price list" {
		t.Errorf("got %+v, %v", cost, err)
	}
	f.want("fx_rate.plan_withdrawn provider_price.plan_withdrawn", "audit", "SELECT string_agg(action, ' ' ORDER BY seq) FROM audit_logs WHERE action LIKE '%.plan_withdrawn' AND target_type <> 'model_price'")
}

// move lets a planned list price begin at another time from now, with the end of the one before it.
func (f *fixture) move(plan uuid.UUID, in string) {
	f.Helper()
	const before = " WHERE model_id = (SELECT model_id FROM model_price_versions WHERE id = $1) AND effective_from <= now() AND (effective_to IS NULL OR effective_to > now())"
	f.rewrite("model_price_versions", "SET effective_to = clock_timestamp() + interval '1 second'"+before, plan)
	f.rewrite("model_price_versions", "SET effective_from = clock_timestamp() + $2::text::interval WHERE id = $1", plan, in)
	f.rewrite("model_price_versions", "SET effective_to = (SELECT effective_from FROM model_price_versions WHERE id = $1)"+before, plan)
}

// version returns the id of the version that a request made.
func (f *fixture) version(a approvals.Approval) (id uuid.UUID) {
	f.Helper()
	b, err := bookOf(a)
	if err != nil {
		f.Fatal(err)
	}
	if err := f.owner.QueryRow(f.Context(), "SELECT id FROM "+b.table+" WHERE approval_request_id = $1", a.ID).Scan(&id); err != nil {
		f.Fatal(err)
	}
	return id
}

// Exit criterion 2: two approvals for one key at the same time make one version, whether they wait for
// each other at the staff users, at the versions or at the constraint.
func TestTwoApprovalsAtOnce(t *testing.T) {
	f := setup(t)
	m, priced := f.model(), f.model("1", "2")
	f.exec("UPDATE staff_users SET status = 'active' WHERE id = $1", f.colleague.User.ID)
	for name, in := range map[string]func(string) any{
		"the first provider price": func(n string) any { return providerPrice(m, n) },
		"the first list price":     func(n string) any { return modelPrice(m, n) },
		"a provider price":         func(n string) any { return providerPrice(priced, n) },
		"a list price":             func(n string) any { return modelPrice(priced, n) },
		"a rate":                   func(n string) any { return fxRate(n, 0) },
	} {
		requests := []approvals.Approval{f.ask(in("3")), f.ask(in("4")), f.ask(in("5"))}
		results := make([]error, len(requests))
		var all sync.WaitGroup
		for i, a := range requests {
			all.Go(func() { _, results[i] = f.requests.Approve(t.Context(), client, f.colleague, a.ID, "") })
		}
		all.Wait()
		won := 0
		for _, err := range results {
			if err == nil {
				won++
			} else {
				f.wantErr(err, problem.ApprovalNotApplied, name)
			}
		}
		if won != 1 {
			t.Errorf("%s: %d approvals applied: %v", name, won, results)
		}
	}

	// Without the locks on the staff users, as a second code path could do it.
	empty := f.model()
	for name, c := range map[string]struct {
		b       *book
		subject *uuid.UUID
		terms   func(string) terms
	}{
		"the first provider price": {providerPrices, &empty.ProviderModelID, func(n string) terms { return cost(n, n) }},
		"the first list price":     {modelPrices, &empty.ID, func(n string) terms { return listed(n, n) }},
		"a provider price":         {providerPrices, &priced.ProviderModelID, func(n string) terms { return cost(n, n) }},
		"a list price":             {modelPrices, &priced.ID, func(n string) terms { return listed(n, n) }},
		"a rate": {fxRates, nil, func(n string) terms {
			r := rate(n, 0)
			r.Base, r.Quote, r.Source = usd, bdt, "x"
			return r
		}},
	} {
		one, other := f.approved(c.b, c.subject, c.terms("6")), f.approved(c.b, c.subject, c.terms("7"))
		first, second := f.begin(), f.begin()
		if _, _, err := apply(t.Context(), first, one); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		done := make(chan error, 1)
		go func() { _, _, err := apply(t.Context(), second, other); done <- err }()
		f.waiting()
		if err := first.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
		f.wantErr(<-done, problem.ApprovalNotApplied, name+", without the staff locks")
		_ = second.Rollback(t.Context())
	}
}

// waiting returns when a connection of the service waits for a lock.
func (f *fixture) waiting() {
	f.Helper()
	for range 200 {
		var n int
		if err := f.owner.QueryRow(f.Context(), `
			SELECT count(*) FROM pg_locks l JOIN pg_stat_activity a USING (pid) WHERE NOT l.granted AND a.datname = current_database()`).Scan(&n); err != nil {
			f.Fatal(err)
		}
		if n > 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	f.Fatal("nobody waits")
}

// The foreign keys of usage_records lock the versions FOR KEY SHARE. An approval that waits for the
// audit log must not stop the settlement of every request at these prices.
func TestAnApprovalStopsNoSettlement(t *testing.T) {
	f := setup(t)
	m := f.model("1", "2")
	f.exec("SET lock_timeout = '200ms'")
	for b, subject := range map[*book]*uuid.UUID{providerPrices: &m.ProviderModelID, modelPrices: &m.ID, fxRates: nil} {
		wanted := map[*book]terms{providerPrices: cost("1", "1"), modelPrices: listed("2", "2"),
			fxRates: rateTerms{Base: usd, Quote: bdt, MidRate: *dec("125"), Rate: *dec("125"), Source: "x"}}[b]
		tx := f.begin()
		if _, _, err := apply(t.Context(), tx, f.approved(b, subject, wanted)); err != nil {
			t.Fatal(err)
		}
		settle := "SELECT count(*) FROM (SELECT FROM " + b.table + " WHERE effective_to IS NULL AND " + b.key + " FOR KEY SHARE) v"
		f.want("1", b.table, settle, subject)
		if _, err := f.owner.Exec(t.Context(), "SELECT FROM "+b.table+" WHERE effective_to IS NULL AND "+b.key+" FOR UPDATE", subject); err == nil {
			t.Errorf("%s: nothing is locked, so this test proves nothing", b.table)
		}
		_ = tx.Rollback(t.Context())
	}
}

// Whoever may request may not decide, and the kind says who may.
func TestWhoDecidesAPrice(t *testing.T) {
	f := setup(t)
	m := f.model("1", "2")
	catalog, support, finance := stafftest.New(t, f.owner, staff.Catalog), stafftest.New(t, f.owner, staff.Support), stafftest.New(t, f.owner, staff.Finance)
	a, err := f.RequestModelPrice(t.Context(), client, catalog, nil, modelPrice(m, "2"))
	f.wantErr(err, nil, "catalog requests")
	_, err = f.RequestModelPrice(t.Context(), client, support, nil, modelPrice(m, "2"))
	f.wantErr(err, problem.Forbidden, "support requests")
	for _, s := range []staff.Session{catalog, support} {
		_, err = f.requests.Approve(t.Context(), client, s, a.ID, "")
		f.wantErr(err, problem.Forbidden, string(s.User.Role)+" approves")
	}
	own, err := f.RequestFXRate(t.Context(), client, finance, nil, fxRate("125", 0))
	f.wantErr(err, nil, "finance requests")
	_, err = f.requests.Approve(t.Context(), client, finance, own.ID, "")
	f.wantErr(err, problem.SelfApproval, "within the guard rail, but there are other people")
	_, err = f.requests.Approve(t.Context(), client, finance, a.ID, "")
	f.wantErr(err, nil, "finance approves")
}

func TestLists(t *testing.T) {
	f := setup(t)
	m := f.model("1", "2")
	f.agree(modelPrice(m, "3"))
	f.agree(planned(modelPrice(m, "4"), f.in("1 hour")))
	f.agree(planned(modelPrice(m, "5"), f.in("2 hours")))
	status := func(filter Filter) string {
		t.Helper()
		list, err := f.ModelPrices(t.Context(), filter, page)
		if err != nil {
			t.Fatal(err)
		}
		texts := []string{}
		for _, v := range list.Data {
			texts = append(texts, *v.InputUSDPerMTok+" "+v.Status)
		}
		return strings.Join(texts, ", ")
	}
	now := time.Now()
	soon, later := now.Add(90*time.Minute), now.Add(3*time.Hour)
	for name, c := range map[string]struct {
		filter Filter
		want   string
	}{
		"all of a model":     {Filter{Subject: &m.ID}, "5 planned, 4 withdrawn, 3 in_force, 2 ended"},
		"now":                {Filter{Subject: &m.ID, At: &now}, "3 in_force"},
		"when 4 was planned": {Filter{Subject: &m.ID, At: &soon}, "3 in_force"},
		"later":              {Filter{Subject: &m.ID, At: &later}, "5 planned"},
		"another subject":    {Filter{Subject: &m.ProviderModelID}, ""},
	} {
		if got := status(c.filter); got != c.want {
			t.Errorf("%s: got %q, want %q", name, got, c.want)
		}
	}
	if in, err := f.InForce(t.Context(), m.ID); err != nil || *in.InputUSDPerMTok != "3" || in.Status != "in_force" {
		t.Errorf("in force while another one is planned: %+v, %v", in, err)
	}
	one := webapi.Page{Limit: 1, Before: uuid.Max}
	list, err := f.ProviderPrices(t.Context(), Filter{}, one)
	if err != nil || len(list.Data) != 1 || list.NextCursor == nil || list.Data[0].ProviderModelID != m.ProviderModelID || list.Data[0].InputUSDPerMTok != "1" {
		t.Errorf("got %+v, %v", list, err)
	}
	rates, err := f.FXRates(t.Context(), Filter{Base: "USD", Quote: "BDT"}, page)
	if err != nil || len(rates.Data) != 1 || rates.Data[0].Rate != "125" || rates.Data[0].Status != "in_force" {
		t.Errorf("got %+v, %v", rates, err)
	}
	if rates, err = f.FXRates(t.Context(), Filter{Quote: "EUR"}, page); err != nil || len(rates.Data) != 0 {
		t.Errorf("got %+v, %v", rates, err)
	}
}

func TestARateOfAnotherPairIsNotApplied(t *testing.T) {
	f := setup(t)
	r := rate("1", 0)
	r.Base, r.Quote, r.Source = usd, "EUR", "x"
	tx := f.begin()
	if _, _, err := apply(t.Context(), tx, f.approved(fxRates, nil, r)); err == nil {
		t.Error("applied")
	}
	if _, err := bookOf(approvals.Approval{Kind: approvals.FXChange, SubjectType: "model"}); err == nil {
		t.Error("a subject of another kind")
	}
}
