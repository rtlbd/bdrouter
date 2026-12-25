//go:build integration

package gatewaywatch

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/shopspring/decimal"

	"github.com/rtlbd/bdrouter/apps/core/internal/aigateway"
	"github.com/rtlbd/bdrouter/apps/core/internal/billing"
	"github.com/rtlbd/bdrouter/apps/core/internal/catalog"
	"github.com/rtlbd/bdrouter/apps/core/internal/catalog/catalogtest"
	"github.com/rtlbd/bdrouter/apps/core/internal/devseed"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
	"github.com/rtlbd/bdrouter/apps/core/internal/pricing"
	"github.com/rtlbd/bdrouter/apps/core/internal/settlement"
	"github.com/rtlbd/bdrouter/apps/core/migrations/migrationstest"
)

// money is a fixture with a customer and two providers. Each of their models costs 1000 USD for a
// million tokens, so 1000 tokens are 1 USD. The level is 20 USD.
type money struct {
	*fixture
	billing *billing.Billing // the edge
	request billing.Request
	a, b    catalogtest.Model
	prices  map[uuid.UUID]pricing.Versions // by provider model
}

func newMoney(t *testing.T) *money {
	t.Helper()
	f := newFixture(t)
	key, err := devseed.Run(t.Context(), migrationstest.Connect(t, config.Database{Secret: config.NewSecret(f.owner.Config().ConnString()), Role: config.RoleOwner}),
		config.NewSecret(strings.Repeat("dev-only-pepper-", 4)))
	if err != nil {
		t.Fatal(err)
	}
	m := &money{fixture: f, billing: billing.New(f.edge), a: f.model("a"), b: f.model("b"), prices: map[uuid.UUID]pricing.Versions{}}
	for _, model := range []catalogtest.Model{m.a, m.b} {
		catalogtest.Priced(t, f.owner, model, "1000", "0.01")
		m.prices[model.ProviderModelID], err = pricing.Book{Pool: f.edge}.Current(t.Context(), model.ID, model.ProviderModelID, "BDT", time.Hour)
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := f.edge.QueryRow(t.Context(), "SELECT id, org_id FROM api_keys WHERE key_prefix = $1", key.Prefix()).Scan(&m.request.APIKeyID, &m.request.OrgID); err != nil {
		t.Fatal(err)
	}
	funds, err := m.billing.Wallet(t.Context(), m.request.OrgID)
	if err != nil {
		t.Fatal(err)
	}
	route, err := catalog.Catalog{Pool: f.edge}.ChatRoute(t.Context(), "a")
	if err != nil {
		t.Fatal(err)
	}
	m.request.WalletID, m.request.GatewayProfileID, m.request.GatewayInstance = funds.ID, route.GatewayProfileID, route.GatewayInstance
	m.request.Lease, m.request.Expiry = time.Minute, time.Hour
	return m
}

// dispatched is a request that a provider has seen. Its worst case is 1000 tokens of input and the cap.
func (m *money) dispatched(model catalogtest.Model, outputCap int64) uuid.UUID {
	m.Helper()
	return m.dispatchedAt(model, outputCap, ids.New())
}

func (m *money) dispatchedAt(model catalogtest.Model, outputCap int64, id uuid.UUID) uuid.UUID {
	m.Helper()
	r := m.request
	r.ID, r.AttemptID, r.ModelID, r.ProviderModelID = id, ids.New(), model.ID, model.ProviderModelID
	input := pricing.InputEstimate{ASCIIBytes: 992 * 3, TextParts: 1}
	if input.Tokens() != 1000 {
		m.Fatalf("the input is estimated at %d tokens", input.Tokens())
	}
	var err error
	if r.Quote, err = m.prices[model.ProviderModelID].Quote(input, outputCap, 0); err != nil {
		m.Fatal(err)
	}
	if err := m.billing.Reserve(m.Context(), r); err != nil {
		m.Fatal(err)
	}
	if err := m.billing.Start(m.Context(), id); err != nil {
		m.Fatal(err)
	}
	return id
}

func (m *money) priced(model catalogtest.Model, tokens int64) billing.Priced {
	m.Helper()
	p, err := billing.Price(m.prices[model.ProviderModelID], aigateway.Usage{InputTokens: tokens - 1, OutputTokens: 1, TotalTokens: tokens})
	if err != nil {
		m.Fatal(err)
	}
	return p
}

var success = billing.Result{Outcome: billing.OutcomeSuccess, HTTPStatus: 200}

// charged and absorbed are requests that cost so many USD.
func (m *money) charged(model catalogtest.Model, usd int64) {
	m.Helper()
	if _, err := m.billing.Settle(m.Context(), m.dispatched(model, 1000), m.priced(model, usd*1000), success); err != nil {
		m.Fatal(err)
	}
}

func (m *money) absorbed(model catalogtest.Model, usd int64) {
	m.Helper()
	p := m.priced(model, usd*1000)
	if err := m.billing.Release(m.Context(), m.dispatched(model, 1000), billing.Result{Outcome: billing.OutcomeUpstreamError, HTTPStatus: 502}, &p); err != nil {
		m.Fatal(err)
	}
}

func (m *money) park(id uuid.UUID, d billing.Deferral) {
	m.Helper()
	d.Result, d.Grace = success, 10*time.Minute
	if err := m.billing.Defer(m.Context(), id, d); err != nil {
		m.Fatal(err)
	}
}

// platformCall is a record of the gateway about a call of Core.
func platformCall(purpose aigateway.Purpose, model catalogtest.Model, usd int64) aigateway.PlatformCall {
	return aigateway.PlatformCall{AttemptID: ids.New(), StartedAt: time.Now(), Purpose: purpose, Evidence: aigateway.Evidence{
		State: aigateway.EvidenceTerminal, Succeeded: true, Usage: &aigateway.Usage{InputTokens: usd*1000 - 2, OutputTokens: 2, TotalTokens: usd * 1000},
		Served: aigateway.ServedRoute{Provider: model.Provider(), Model: model.Upstream()},
	}}
}

// gauges returns the metric of the cost, by provider and part.
func (m *money) gauges() map[string]float64 {
	m.Helper()
	families, err := m.registry.Gather()
	if err != nil {
		m.Fatal(err)
	}
	found := map[string]float64{}
	for _, family := range families {
		if family.GetName() != "bdrouter_provider_spend_usd" {
			continue
		}
		for _, metric := range family.GetMetric() {
			found[metric.GetLabel()[1].GetValue()+" "+metric.GetLabel()[0].GetValue()] = metric.GetGauge().GetValue()
		}
	}
	return found
}

// spent compares the parts of a provider in USD: recorded, unsettled, platform.
func (m *money) spent(model catalogtest.Model, want ...float64) {
	m.Helper()
	gauges := m.gauges()
	for i, part := range []string{"recorded", "unsettled", "platform"} {
		if got, known := gauges[model.Provider()+" "+part]; !known || got != want[i] {
			m.Errorf("%s of %s: %v USD, want %v", part, model.Slug, got, want[i])
		}
	}
}

// Exit criterion 9.
func TestTheSpendAlarm(t *testing.T) {
	m := newMoney(t)
	m.charged(m.a, 8)
	m.absorbed(m.a, 7)
	m.charged(m.b, 9)
	m.absorbed(m.b, 9)
	m.run(m.service.checkSpend)
	m.spent(m.a, 15, 0, 0)
	m.spent(m.b, 18, 0, 0)
	m.wantAlerts() // 33 USD together, but each provider has a level of its own
	if want := []aigateway.Purpose{"probe", "canary", "drift-check"}; !slices.Equal(m.gateway.listed, want) || m.gateway.window != time.Hour {
		t.Errorf("asked for %v of %v", m.gateway.listed, m.gateway.window)
	}

	// One call of each purpose tips it over. None of them would do so without the two others.
	m.gateway.records = []aigateway.PlatformCall{
		platformCall(aigateway.PurposeProbe, m.a, 2), platformCall(aigateway.PurposeCanary, m.a, 2), platformCall(aigateway.PurposeDriftCheck, m.a, 1),
	}
	m.run(m.service.checkSpend)
	m.spent(m.a, 15, 0, 5)
	m.wantAlerts() // the level itself is not above it
	m.gateway.records[2] = platformCall(aigateway.PurposeDriftCheck, m.a, 2)
	m.run(m.service.checkSpend)
	alert := m.wantAlerts("provider_spend_rate")[0]
	if alert["provider"] != m.a.Provider() || alert["usd"] != "21" || alert["level_usd"] != "20" || alert["recorded_usd"] != "15" ||
		alert["unsettled_usd"] != "0" || alert["platform_usd"] != "6" || alert["platform_known"] != true {
		t.Errorf("alert %v", alert)
	}
	m.expect("active passed", routeState, m.a.RouteID) // it stops nothing

	m.run(m.service.checkSpend)
	m.wantAlerts() // hourly
	m.exec("UPDATE system_settings SET value = '17999999' WHERE key = 'provider_spend_alarm_usd_micros'")
	m.run(m.service.checkSpend)
	if alert := m.wantAlerts("provider_spend_rate")[0]; alert["provider"] != m.b.Provider() {
		t.Errorf("alert %v", alert)
	}
}

func TestChargedAndAbsorbedCostTogetherAreAboveTheLevel(t *testing.T) {
	m := newMoney(t)
	m.charged(m.a, 12)
	m.run(m.service.checkSpend)
	m.wantAlerts()
	m.absorbed(m.a, 12)
	m.charged(m.b, 12)
	m.run(m.service.checkSpend)
	if alert := m.wantAlerts("provider_spend_rate")[0]; alert["provider"] != m.a.Provider() || alert["usd"] != "24" {
		t.Errorf("alert %v", alert)
	}
}

// Exit criterion 9: nothing is settled, so there is no usage record. The alarm fires all the same.
func TestCostThatWaitsForSettlement(t *testing.T) {
	unknown := billing.Deferral{Rule: billing.RuleProviderUsageOnly, Cause: billing.CauseConnectionLost}
	review := billing.Deferral{Rule: billing.RuleManualReview, Reported: &aigateway.Usage{InputTokens: 1000, OutputTokens: 11_000, TotalTokens: 12_000}}
	for name, test := range map[string]struct {
		arrange func(*money)
		want    float64 // of provider a, in USD; the level is 20
	}{
		"output above the cap waits for a person": {func(m *money) {
			m.park(m.dispatched(m.a, 100), review)
			m.park(m.dispatched(m.a, 100), review)
		}, 24},
		"no evidence for lost answers": {func(m *money) {
			for range 3 {
				m.park(m.dispatched(m.a, 7000), unknown)
			}
		}, 24},
		"the edge has crashed": {func(m *money) {
			m.dispatched(m.a, 21_000)
			m.exec("UPDATE wallet_reservations SET lease_until = now() - interval '1 second'")
		}, 22},
		"the holds have expired, reviewed or not": {func(m *money) {
			m.park(m.dispatched(m.a, 100), review)
			m.park(m.dispatched(m.a, 12_000), unknown)
			m.exec("UPDATE wallet_reservations SET lease_until = NULL, expires_at = now() - interval '1 second'")
			m.expire()
		}, 25},
		"the worker found more than the edge": {func(m *money) {
			id := m.dispatched(m.a, 100)
			m.park(id, review)
			larger := aigateway.Usage{InputTokens: 1000, OutputTokens: 29_000, TotalTokens: 30_000}
			if err := billing.AddItem(m.Context(), m.worker, billing.Item{
				Code: billing.ItemUsageAboveCap, SubjectType: billing.SubjectRequest, SubjectID: id.String(), Severity: billing.SeverityCritical,
				Observed: map[string]any{"input_tokens": larger.InputTokens, "output_tokens": larger.OutputTokens},
			}); err != nil {
				m.Fatal(err)
			}
		}, 30},
		"a finding of a lost edge hides nothing": {func(m *money) {
			id := m.dispatched(m.a, 21_000)
			if err := billing.AddItem(m.Context(), m.edge, billing.Item{
				Code: billing.ItemUsageAboveCap, SubjectType: billing.SubjectRequest, SubjectID: id.String(), Severity: billing.SeverityCritical,
				Observed: map[string]any{"input_tokens": -1_000_000, "output_tokens": "none"},
			}); err != nil {
				m.Fatal(err)
			}
			m.park(id, unknown)
		}, 22},

		// What is not in this part.
		"a request still runs": {func(m *money) { m.dispatched(m.a, 21_000) }, 0},
		"no provider has seen it": {func(m *money) {
			id := m.dispatched(m.a, 21_000)
			m.exec("UPDATE inference_requests SET status = 'reserved' WHERE id = $1", id)
			m.exec("UPDATE wallet_reservations SET lease_until = NULL, expires_at = now() - interval '1 second'")
			m.expire()
		}, 0},
		"it is older than an hour": {func(m *money) {
			id := firstID(time.Now().Add(-61 * time.Minute))
			id[6], id[8], id[15] = 0x70, 0x80, 1
			m.park(m.dispatchedAt(m.a, 21_000, id), unknown)
		}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			m := newMoney(t)
			test.arrange(m)
			m.expect("0", "SELECT count(*) FROM usage_records")
			m.run(m.service.checkSpend)
			m.spent(m.a, 0, test.want, 0)
			m.spent(m.b, 0, 0, 0)
			if test.want > 20 {
				m.wantAlerts("provider_spend_rate")
			} else {
				m.wantAlerts()
			}
		})
	}
}

// expire closes every overdue hold as the sweeper does.
func (m *money) expire() {
	m.Helper()
	sweeper := billing.New(m.worker)
	claims, err := sweeper.Claim(m.Context(), billing.QueueOverdue, 10)
	if err != nil || len(claims) == 0 {
		m.Fatal(len(claims), err)
	}
	for _, c := range claims {
		if err := sweeper.Expire(m.Context(), c.RequestID, time.Hour); err != nil {
			m.Fatal(err)
		}
	}
	m.expect(fmt.Sprint(len(claims)), "SELECT count(*) FROM inference_requests WHERE status = 'released' AND outcome = 'abandoned'")
}

// noUsage answers for every request in the same way, and never with usage.
type noUsage aigateway.EvidenceState

func (state noUsage) FetchEvidence(context.Context, uuid.UUID) (aigateway.Evidence, error) {
	return aigateway.Evidence{State: aigateway.EvidenceState(state)}, nil
}

// release lets the worker close so many requests that have no usage.
func (m *money) release(requests int, state aigateway.EvidenceState) {
	m.Helper()
	ctx, stop := context.WithCancel(m.Context())
	defer stop()
	worker := settlement.New(m.worker, noUsage(state), config.Intervals{Settlement: 50 * time.Millisecond, Sweeper: time.Hour},
		slog.New(slog.DiscardHandler), prometheus.NewRegistry())
	ended := make(chan error, 1)
	go func() { ended <- worker.Run(ctx) }()
	eventually(m.T, func() bool {
		var released int
		err := m.owner.QueryRow(m.Context(), "SELECT count(*) FROM inference_requests WHERE status = 'released'").Scan(&released)
		return err == nil && released == requests
	})
	stop()
	if err := <-ended; err != nil {
		m.Fatal(err)
	}
}

// The worker releases what has no usage: the customer pays nothing, but the provider may bill all of it.
// So the worst case stays in the alarm until the hour is over, less what Core absorbed by its own estimate.
func TestReleasedRequestsStayInTheAlarm(t *testing.T) {
	const graceOver = "UPDATE inference_requests SET settle_after = now(), evidence_until = now() - interval '1 second' WHERE status = 'settling'"
	const leaseOver = "UPDATE wallet_reservations SET lease_until = now() - interval '1 second' WHERE status = 'held'"
	for name, test := range map[string]struct {
		arrange             func(*money)
		recorded, unsettled float64
	}{
		"lost answers, no record of the gateway": {func(m *money) {
			for range 3 {
				m.park(m.dispatched(m.a, 10_000), billing.Deferral{Rule: billing.RuleProviderUsageOnly, Cause: billing.CauseConnectionLost})
			}
			m.run(m.service.checkSpend)
			m.spent(m.a, 0, 33, 0)
			m.wantAlerts("provider_spend_rate")
			m.exec(graceOver)
			m.release(3, aigateway.EvidenceNotFound)
			m.expect("3", "SELECT count(*) FROM usage_records WHERE usage_source = 'core_estimate' AND absorbed_cost_usd = 1")
		}, 3, 30},
		"the edge has crashed, a record without usage": {func(m *money) {
			for range 3 {
				m.dispatched(m.a, 10_000)
			}
			m.exec(leaseOver)
			m.release(3, aigateway.EvidenceTerminal)
			m.expect("0", "SELECT count(*) FROM usage_records")
		}, 0, 33},
		"the provider hung": {func(m *money) {
			for range 3 {
				m.releaseInline(billing.OutcomeTimeout)
			}
		}, 0, 33},

		// What counts nothing, or only in the other part.
		"no provider has seen it": {func(m *money) {
			m.exec("UPDATE inference_requests SET status = 'reserved' WHERE id = $1", m.dispatched(m.a, 21_000))
			m.exec(leaseOver)
			m.release(1, aigateway.EvidenceNotFound)
		}, 0, 0},
		"the provider refused it": {func(m *money) { m.releaseInline(billing.OutcomeUpstreamError) }, 0, 0},
		"an estimate was charged": {func(m *money) {
			m.park(m.dispatched(m.a, 10_000), billing.Deferral{Rule: billing.RuleEstimateAllowed, OutputEstimate: 4000})
			m.exec(graceOver)
			worker := billing.New(m.worker)
			claims, err := worker.Claim(m.Context(), billing.QueueParked, 1)
			if err != nil || len(claims) != 1 {
				m.Fatal(len(claims), err)
			}
			p, err := billing.PriceEstimate(m.prices[m.a.ProviderModelID], claims[0].Quote, 4000)
			if err != nil {
				m.Fatal(err)
			}
			if _, err := worker.SettleClaim(m.Context(), claims[0], p, success); err != nil {
				m.Fatal(err)
			}
			m.expect("core_estimate", "SELECT usage_source FROM usage_records WHERE absorbed_cost_usd IS NULL")
		}, 5, 0},
	} {
		t.Run(name, func(t *testing.T) {
			m := newMoney(t)
			test.arrange(m)
			m.run(m.service.checkSpend)
			m.spent(m.a, test.recorded, test.unsettled, 0)
			m.spent(m.b, 0, 0, 0)
		})
	}
}

// The whole input can come from the cache or go into it, and either can cost more than input.
func TestTheWorstCaseOfTheAlarm(t *testing.T) {
	usd := decimal.NewFromInt
	for name, rates := range map[string]pricing.Rates{
		"input":          {Input: usd(9), Output: usd(1)},
		"read":           {Input: usd(1), Output: usd(1), CachedRead: decimal.NewNullDecimal(usd(9)), CachedWrite: decimal.NewNullDecimal(usd(2))},
		"written":        {Input: usd(1), Output: usd(1), CachedRead: decimal.NewNullDecimal(usd(2)), CachedWrite: decimal.NewNullDecimal(usd(9))},
		"cheaper caches": {Input: usd(9), Output: usd(1), CachedRead: decimal.NewNullDecimal(usd(1)), CachedWrite: decimal.NewNullDecimal(usd(1))},
	} {
		got := costOf(pricing.Versions{Provider: rates}, pricing.Quote{EstInputTokens: 1_000_000, OutputCap: 1_000_000}, nil)
		if !got.Equal(usd(10)) {
			t.Errorf("%s: %s USD, want 10", name, got)
		}
	}
}

func (m *money) releaseInline(outcome billing.Outcome) {
	m.Helper()
	if err := m.billing.Release(m.Context(), m.dispatched(m.a, 10_000), billing.Result{Outcome: outcome, HTTPStatus: 502}, nil); err != nil {
		m.Fatal(err)
	}
}

// When a request is settled late, its cost moves to the other part and counts once.
func TestSettlementMovesTheCost(t *testing.T) {
	m := newMoney(t)
	m.park(m.dispatched(m.a, 9000), billing.Deferral{Rule: billing.RuleProviderUsageOnly, Cause: billing.CauseConnectionLost})
	m.run(m.service.checkSpend)
	m.spent(m.a, 0, 10, 0)
	m.exec("UPDATE inference_requests SET settle_after = now()")
	worker := billing.New(m.worker)
	claims, err := worker.Claim(t.Context(), billing.QueueParked, 1)
	if err != nil || len(claims) != 1 {
		t.Fatal(len(claims), err)
	}
	if _, err := worker.SettleClaim(t.Context(), claims[0], m.priced(m.a, 3000), success); err != nil {
		t.Fatal(err)
	}
	m.run(m.service.checkSpend)
	m.spent(m.a, 3, 0, 0)
	// A usage record settles the question, whatever the request looks like.
	m.exec("UPDATE inference_requests SET status = 'released', outcome = 'abandoned', evidence_until = now()")
	m.run(m.service.checkSpend)
	m.spent(m.a, 3, 0, 0)
}

// A request that is settled between the two reads is in one of the parts, not in none.
func TestTheTwoReadsSeeOneMoment(t *testing.T) {
	m := newMoney(t)
	m.park(m.dispatched(m.a, 9000), billing.Deferral{Rule: billing.RuleProviderUsageOnly, Cause: billing.CauseConnectionLost})
	m.exec("UPDATE inference_requests SET settle_after = now()")
	worker := billing.New(m.worker)
	claims, err := worker.Claim(t.Context(), billing.QueueParked, 1)
	if err != nil || len(claims) != 1 {
		t.Fatal(len(claims), err)
	}
	tx, err := m.owner.Begin(t.Context()) // only the second read needs this table
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), "LOCK TABLE reconciliation_items IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	checked := make(chan error, 1)
	go func() { checked <- m.service.checkSpend(t.Context()) }()
	eventually(t, func() bool {
		var waiting bool
		err := m.owner.QueryRow(t.Context(), `SELECT EXISTS (SELECT FROM pg_locks WHERE relation = 'reconciliation_items'::regclass AND NOT granted)`).Scan(&waiting)
		return err == nil && waiting
	})
	if _, err := worker.SettleClaim(t.Context(), claims[0], m.priced(m.a, 3000), success); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(tx.Commit(t.Context()), <-checked); err != nil {
		t.Fatal(err)
	}
	m.spent(m.a, 0, 10, 0)
}

// The other two parts are judged without the records of the gateway, and their absence is no zero.
func TestTheSpendAlarmWithoutTheGateway(t *testing.T) {
	m := newMoney(t)
	m.run(m.service.checkSpend)
	m.gateway.records, m.gateway.recordsErr = []aigateway.PlatformCall{platformCall(aigateway.PurposeProbe, m.a, 50)}, away
	m.charged(m.a, 21)
	m.run(m.service.checkSpend)
	for _, alert := range m.wantAlerts("provider_spend_rate", "spend_evidence_unavailable") {
		if alert["event"] == "provider_spend_rate" && (alert["platform_known"] != false || alert["usd"] != "21") {
			t.Errorf("alert %v", alert)
		}
	}
	gauges := m.gauges()
	if _, known := gauges[m.a.Provider()+" platform"]; known || gauges[m.a.Provider()+" recorded"] != 21 {
		t.Errorf("the metrics call the platform part known: %v", gauges)
	}
	m.gateway.recordsErr = nil
	m.run(m.service.checkSpend)
	m.wantAlerts()
	m.gateway.recordsErr = away
	m.run(m.service.checkSpend)
	m.wantAlerts("spend_evidence_unavailable")
}

func TestPlatformCallsWithoutAPrice(t *testing.T) {
	m := newMoney(t)
	unpriced := func(change func(*aigateway.PlatformCall)) aigateway.PlatformCall {
		c := platformCall(aigateway.PurposeProbe, m.a, 30)
		change(&c)
		return c
	}
	m.gateway.records = []aigateway.PlatformCall{
		// Without tokens there is no cost: the gateway refused it, or it still runs.
		unpriced(func(c *aigateway.PlatformCall) { c.Evidence.Usage = nil }),
		unpriced(func(c *aigateway.PlatformCall) {
			c.Evidence = aigateway.Evidence{State: aigateway.EvidenceTerminal, Usage: &aigateway.Usage{}}
		}),
		unpriced(func(c *aigateway.PlatformCall) {
			c.Evidence = aigateway.Evidence{State: aigateway.EvidenceProcessing}
		}),
		platformCall(aigateway.PurposeDriftCheck, m.b, 3),
	}
	m.run(m.service.checkSpend)
	m.wantAlerts()
	m.spent(m.a, 0, 0, 0)
	m.spent(m.b, 0, 0, 3)

	for name, change := range map[string]func(*aigateway.PlatformCall){
		"no served route":     func(c *aigateway.PlatformCall) { c.Evidence.Served = aigateway.ServedRoute{} },
		"an unknown provider": func(c *aigateway.PlatformCall) { c.Evidence.Served.Provider = "nobody" },
		"an unknown model":    func(c *aigateway.PlatformCall) { c.Evidence.Served.Model = "nothing" },
		"before any price":    func(c *aigateway.PlatformCall) { c.StartedAt = time.Now().Add(-59 * time.Minute) },
		"a negative count":    func(c *aigateway.PlatformCall) { c.Evidence.Usage.InputTokens = -30_000_000 },
		"only a total":        func(c *aigateway.PlatformCall) { *c.Evidence.Usage = aigateway.Usage{TotalTokens: 30_000} },
	} {
		bad := unpriced(change)
		m.gateway.records = []aigateway.PlatformCall{bad, platformCall(aigateway.PurposeDriftCheck, m.a, 4)}
		m.run(m.service.checkSpend)
		if alert := m.wantAlerts("platform_call_unpriced")[0]; alert["calls"] != 1.0 || alert["attempt_id"] != bad.AttemptID.String() {
			t.Errorf("%s: alert %v", name, alert)
		}
		m.spent(m.a, 0, 0, 4)
		m.service.alerts.clear(callUnpriced, "")
	}
}

// An edge that somebody has taken over writes the snapshots. One that cannot be read is reported and
// hides no other request.
func TestARequestWithoutAPriceHidesNothing(t *testing.T) {
	m := newMoney(t)
	lost := billing.Deferral{Rule: billing.RuleProviderUsageOnly, Cause: billing.CauseConnectionLost}
	for _, snapshot := range []string{`[]`, `{"provider_price_version_id": "x"}`, `{}`} {
		id := m.dispatched(m.a, 1000)
		m.park(id, lost)
		m.exec("ALTER TABLE wallet_reservations DISABLE TRIGGER USER")
		m.exec("UPDATE wallet_reservations SET price_snapshot = $2 WHERE request_id = $1", id, snapshot)
		m.exec("ALTER TABLE wallet_reservations ENABLE TRIGGER USER")
	}
	m.park(m.dispatched(m.a, 21_000), lost)
	if err := m.service.checkSpend(t.Context()); err == nil || !strings.Contains(err.Error(), "3 requests") {
		t.Errorf("error %v", err)
	}
	m.spent(m.a, 0, 22, 0)
	m.wantAlerts("provider_spend_rate")
}

// A gateway that hangs delays only the jobs that ask it.
func TestAHangingGatewayDelaysNothingElse(t *testing.T) {
	m := newMoney(t)
	m.charged(m.a, 21)
	m.service.gateway = &hangingGateway{fakeGateway: m.gateway}
	probe := m.askFor(m.b)
	stop := start(t, m.service)
	eventually(t, func() bool { return strings.Contains(m.log.all(), "provider_spend_rate") })
	eventually(t, func() bool { return strings.Contains(m.log.all(), "route tried") })
	stop()
	m.expect("passed", probeState, probe)
	m.expect("0", "SELECT count(*) FROM gateway_observations")
}

// askFor is fixture.request, which the field hides.
func (m *money) askFor(model catalogtest.Model) uuid.UUID { return m.fixture.request(model) }

type hangingGateway struct{ *fakeGateway }

func (g *hangingGateway) Inspect(ctx context.Context) aigateway.HealthReport {
	<-ctx.Done()
	return aigateway.HealthReport{Liveness: "unreachable"}
}
