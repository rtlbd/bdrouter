package pricebook

import (
	"encoding/json"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/rtlbd/bdrouter/apps/core/internal/approvals"
	"github.com/rtlbd/bdrouter/apps/core/internal/audit"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
)

func dec(text string) *decimal.Decimal {
	if text == "" {
		return nil
	}
	d := decimal.RequireFromString(text)
	return &d
}

// five makes amounts from up to five numbers. An empty one is missing.
func five(texts ...string) amounts {
	texts = append(texts, make([]string, 5-len(texts))...)
	return amounts{Input: dec(texts[0]), Output: dec(texts[1]), CachedRead: dec(texts[2]), CachedWrite: dec(texts[3]), PerRequest: dec(texts[4])}
}

func listed(texts ...string) modelTerms {
	return modelTerms{PricingMode: fixed, amounts: five(texts...)}
}
func markup(bps int64) modelTerms { return modelTerms{PricingMode: costPlus, MarkupBps: &bps} }
func cost(texts ...string) providerTerms {
	return providerTerms{amounts: five(texts...)}
}
func rate(mid string, spread int64) rateTerms {
	m := decimal.RequireFromString(mid)
	return rateTerms{MidRate: m, SpreadBps: spread, Rate: m.Mul(withBps(spread)).Shift(-4).Round(10)}
}

func TestCompare(t *testing.T) {
	const none = -1
	for name, c := range map[string]struct {
		old, wanted terms
		rail        int64
		reasons     string
		move        int64
	}{
		"nothing":                            {cost("2", "8"), cost("2.0", "8"), 500, "", 0},
		"up, exactly the rail":               {cost("2", "8"), cost("2.1", "8.4"), 500, "", 500},
		"down, exactly the rail":             {cost("2", "8"), cost("1.9", "7.6"), 500, "", 500},
		"one unit of the last digit above":   {cost("2", "8"), cost("2.1000000001", "8"), 500, aboveGuardRail, 501},
		"one unit of the last digit below":   {cost("2", "8"), cost("2", "7.5999999999"), 500, aboveGuardRail, 501},
		"an optional amount moves":           {cost("2", "8", "1", "1", "0.01"), cost("2", "8", "1", "1", "0.0106"), 500, aboveGuardRail, 600},
		"the largest move counts":            {cost("2", "8"), cost("2.02", "8.32"), 500, "", 400},
		"a rail of 0 lets nothing move":      {cost("2", "8"), cost("2", "8.0000000001"), 0, aboveGuardRail, 1},
		"a rail of 0 lets the same pass":     {cost("2", "8"), cost("2", "8"), 0, "", 0},
		"an amount appears":                  {cost("2", "8"), cost("2", "8", "1"), 500, amountChanged, none},
		"an amount disappears":               {cost("2", "8", "", "", "1"), cost("2", "8"), 500, amountChanged, none},
		"an amount becomes 0":                {cost("2", "8"), cost("0", "8"), 500, zeroAmount, none},
		"an amount was 0":                    {cost("0", "8"), cost("0.0000000001", "8"), 500, zeroAmount, none},
		"an amount stays 0":                  {cost("0", "8"), cost("0", "8.4"), 500, "", 500},
		"all of them":                        {cost("2", "8", "1"), cost("0", "9"), 500, amountChanged + " " + zeroAmount + " " + aboveGuardRail, none},
		"another mode":                       {listed("2", "8"), markup(0), 500, modeChanged, none},
		"another mode back":                  {markup(0), listed("2", "8"), 500, modeChanged, none},
		"a mark-up moves the factor":         {markup(2000), markup(2600), 500, "", 500},
		"a mark-up moves it too far":         {markup(2000), markup(2601), 500, aboveGuardRail, 501},
		"no mark-up any more":                {markup(500), markup(0), 500, "", 477},
		"a rate":                             {rate("100", 200), rate("105", 200), 500, "", 500},
		"a rate, one unit more":              {rate("100", 0), rate("105.0000000001", 0), 500, aboveGuardRail, 501},
		"only the spread":                    {rate("100", 0), rate("100", 501), 500, aboveGuardRail, 501},
		"the market rate up, the spread not": {rate("100", 1000), rate("110", 0), 500, aboveGuardRail, 1000}, // customers pay the same
		"more than a client can count":       {rate("0.0000000001", 0), rate("1000000", 0), 500, aboveGuardRail, largestCount},
	} {
		reasons, move := compare(c.old, c.wanted, c.rail)
		got := int64(none)
		if move != nil {
			got = *move
		}
		if strings.Join(reasons, " ") != c.reasons || got != c.move {
			t.Errorf("%s: got %v and %d, want %q and %d", name, reasons, got, c.reasons, c.move)
		}
	}
}

func TestMargin(t *testing.T) {
	const none = -1 << 40
	offer := func(l modelTerms, c providerTerms, spread int64) sale {
		return sale{}.with(modelPrices, l).with(providerPrices, c).with(fxRates, rate("125", spread))
	}
	for name, c := range map[string]struct {
		sale  sale
		want  int64
		loses bool
	}{
		"the lowest one":                       {offer(listed("2.5", "10"), cost("2", "9"), 0), 1000, false},
		"rounded down":                         {offer(listed("3", "3"), cost("2", "2"), 0), 3333, false},
		"a loss is rounded down as well":       {offer(listed("3", "3"), cost("4", "2"), 0), -3334, true},
		"nothing is earned":                    {offer(listed("2", "8"), cost("2", "8"), 0), 0, false},
		"the spread earns too":                 {offer(listed("2", "8"), cost("2", "8"), 2500), 2000, false},
		"the spread pays for a loss":           {offer(listed("2", "8"), cost("2.5", "8"), 2500), 0, false},
		"the smallest loss":                    {offer(listed("2", "8"), cost("2.0000000001", "8"), 0), -1, true},
		"a mark-up":                            {offer(markup(2500), cost("2", "8", "1"), 0), 2000, false},
		"a free model":                         {offer(listed("0", "0"), cost("0", "0"), 0), none, false},
		"free for the customer only":           {offer(listed("0", "0"), cost("1", "0"), 0), none, true},
		"a fee of the provider":                {offer(listed("4", "8"), cost("2", "4", "", "", "0.01"), 0), none, true},
		"a fee that is too low":                {offer(listed("4", "8", "", "", "0.01"), cost("2", "4", "", "", "0.02"), 0), -10000, true},
		"free input that costs":                {offer(listed("0", "8"), cost("2", "4"), 0), none, true},
		"cached input without a list price":    {offer(listed("4", "8"), cost("2", "4", "", "5"), 0), -2500, true},
		"cached input that the provider lacks": {offer(listed("4", "8", "1"), cost("2", "4"), 0), -10000, true},
		"no rate":                              {offer(listed("1", "8"), cost("2", "8"), 0).with(fxRates, nil), none, false},
		"no provider price":                    {offer(listed("1", "8"), cost("2", "8"), 0).with(providerPrices, nil), none, false},
		"no list price":                        {offer(listed("1", "8"), cost("2", "8"), 0).with(modelPrices, nil), none, false},
	} {
		got := int64(none)
		if m := c.sale.margin(); m != nil {
			got = m.IntPart()
		}
		if got != c.want || c.sale.loses() != c.loses {
			t.Errorf("%s: got %d and %v, want %d and %v", name, got, c.sale.loses(), c.want, c.loses)
		}
	}

	good, bad, worse := offer(listed("2", "2"), cost("1", "1"), 0), offer(listed("0.9", "2"), cost("1", "1"), 0), offer(listed("0.8", "2"), cost("1", "1"), 0)
	free, nothing := offer(listed("0", "2"), cost("1", "1"), 0), offer(listed("0", "2"), cost("0", "1"), 0)
	for name, c := range map[string]struct {
		before, after sale
		want          bool
	}{
		"still good": {good, good, false}, "becomes bad": {good, bad, true}, "gets worse": {bad, worse, true}, "gets better": {worse, bad, false},
		"stays bad": {bad, bad, false}, "becomes free": {worse, free, true}, "stays free": {free, free, false}, "is no longer free": {free, worse, false},
		"free, and costs more": {free, offer(listed("0", "2"), cost("1.05", "1"), 0), true}, "free, and costs less": {free, offer(listed("0", "2"), cost("0.95", "1"), 0), false},
		"was free on both sides": {nothing, bad, true}, "the first price": {sale{}, bad, true}, "a good first price": {sale{}, good, false},
		// The market rate moves and the ten decimal places of the rate with it. That is no lower margin.
		"a renewed rate": {bad.with(fxRates, rate("125.0000000003", 333)), bad.with(fxRates, rate("125.0000000004", 333)), false},
		"a lower spread": {bad.with(fxRates, rate("125", 333)), bad.with(fxRates, rate("125", 332)), true},
	} {
		if got := c.after.losesMoreThan(c.before); got != c.want {
			t.Errorf("%s: got %v", name, got)
		}
	}
}

func TestObstacle(t *testing.T) {
	now := time.Now()
	at := func(d time.Duration) *time.Time { v := now.Add(d); return &v }
	one, other := ids.New(), ids.New()
	v := func(id uuid.UUID, from time.Duration) *version { return &version{ID: id, From: *at(from)} }
	for name, c := range map[string]struct {
		b    *book
		s    state
		p    payload
		age  time.Duration
		want string
	}{
		"nothing before":              {modelPrices, state{}, payload{}, 0, ""},
		"the same version":            {modelPrices, state{inForce: v(one, -1)}, payload{Replaces: v(one, -1)}, 1000 * time.Hour, ""},
		"another version":             {modelPrices, state{inForce: v(one, -1)}, payload{Replaces: v(other, -1)}, 0, obstacleChanged},
		"a version came":              {modelPrices, state{inForce: v(one, -1)}, payload{}, 0, obstacleChanged},
		"the version has ended":       {modelPrices, state{}, payload{Replaces: v(one, -1)}, 0, obstacleChanged},
		"the same plan":               {modelPrices, state{planned: v(one, time.Hour)}, payload{Withdraws: v(one, time.Hour)}, 0, ""},
		"another plan":                {modelPrices, state{planned: v(one, time.Hour)}, payload{Withdraws: v(other, time.Hour)}, 0, obstacleChanged},
		"a plan came":                 {modelPrices, state{planned: v(one, time.Hour)}, payload{}, 0, obstacleChanged},
		"the plan was withdrawn":      {modelPrices, state{}, payload{Withdraws: v(one, time.Hour)}, 0, obstacleChanged},
		"the plan begins in a minute": {modelPrices, state{planned: v(one, time.Minute)}, payload{Withdraws: v(one, time.Minute)}, 0, ""},
		"it begins before that":       {modelPrices, state{planned: v(one, time.Minute-1)}, payload{Withdraws: v(one, time.Minute-1)}, 0, obstacleImminent},
		"a time to come":              {modelPrices, state{}, payload{From: at(1)}, 0, ""},
		"a time that is now":          {modelPrices, state{}, payload{From: at(0)}, 0, obstaclePassed},
		"a rate of a day ago":         {fxRates, state{}, payload{}, 24 * time.Hour, ""},
		"an older rate":               {fxRates, state{}, payload{}, 24*time.Hour + 1, obstacleRateOld},
		"a rate that begins too late": {fxRates, state{}, payload{From: at(time.Hour)}, 23*time.Hour + 1, obstacleRateOld},
		"a rate that begins in time":  {fxRates, state{}, payload{From: at(time.Hour)}, 23 * time.Hour, ""},
	} {
		c.s.now = now
		p := proposal{book: c.b, Approval: approvals.Approval{CreatedAt: now.Add(-c.age)}, payload: c.p, state: c.s, start: now}
		if c.p.From != nil {
			p.start = *c.p.From
		}
		if got := p.obstacle(); got != c.want {
			t.Errorf("%s: got %q, want %q", name, got, c.want)
		}
	}
	if lastMinute < 10*audit.LockTimeout {
		t.Error("the wait for the audit log is no longer far below the last minute")
	}
}

// names returns the items of the list "key" in a schema of the contract, sorted.
func names(t *testing.T, contract, schema, key string) []string {
	t.Helper()
	_, text, found := strings.Cut(contract, "\n    "+schema+":\n")
	if !found {
		t.Fatalf("no schema %s", schema)
	}
	_, text, found = strings.Cut(text, "\n      "+key+":")
	if !found {
		t.Fatalf("no list %s in %s", key, schema)
	}
	first, rest, _ := strings.Cut(text, "\n")
	if inline := strings.Trim(first, " []"); inline != "" {
		items := strings.Split(inline, ", ")
		slices.Sort(items)
		return items
	}
	var items []string
	for line := range strings.Lines(rest) {
		item, is := strings.CutPrefix(line, "        - ")
		if !is {
			break
		}
		items = append(items, strings.TrimSpace(item))
	}
	slices.Sort(items)
	return items
}

func TestTheNamesAreThoseOfTheContract(t *testing.T) {
	raw, err := os.ReadFile("../../api/openapi/admin.yaml")
	if err != nil {
		t.Fatal(err)
	}
	contract := string(raw)
	reasons := []string{firstVersion, modeChanged, amountChanged, zeroAmount, aboveGuardRail, drifted, withdrawsPlan, belowCost}
	slices.Sort(reasons)
	if want := names(t, contract, "GuardRailReason", "enum"); !slices.Equal(reasons, want) {
		t.Errorf("reasons: got %v, want %v", reasons, want)
	}
	for schema, value := range map[string]any{
		"ProviderPrice": ProviderPrice{}, "ModelPrice": ModelPrice{}, "FxRate": FXRate{}, "PriceReview": Review{}, "ReviewedRoute": ReviewedRoute{},
		"ReplacedVersion": version{Values: json.RawMessage("{}")}, "ListPrice": amounts{},
	} {
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]any
		if err := json.Unmarshal(raw, &fields); err != nil {
			t.Fatal(err)
		}
		if got, want := slices.Sorted(maps.Keys(fields)), names(t, contract, schema, "required"); !slices.Equal(got, want) {
			t.Errorf("%s: got %v, want %v", schema, got, want)
		}
	}
}

func TestAnUnknownFieldIsNoTerm(t *testing.T) {
	for name, c := range map[string]struct {
		read func([]byte) (terms, error)
		raw  string
	}{
		"provider": {decode[providerTerms], `{"input_usd_per_mtok": "1", "output_usd_per_mtok": "1", "source": "x", "discount": "1"}`},
		"model":    {decode[modelTerms], `{"pricing_mode": "fixed", "tier": 1}`},
		"rate":     {decode[rateTerms], `{"mid_rate": "1", "fee": 1}`},
	} {
		if _, err := c.read([]byte(c.raw)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	raw, err := json.Marshal(markup(5))
	if err != nil || string(raw) != `{"pricing_mode":"cost_plus","markup_bps":5,"input_usd_per_mtok":null,"output_usd_per_mtok":null,"cached_read_usd_per_mtok":null,"cached_write_usd_per_mtok":null,"per_request_usd":null}` {
		t.Errorf("got %s, %v", raw, err)
	}
}
