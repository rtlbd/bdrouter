package gatewaywatch

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/rtlbd/bdrouter/apps/core/internal/aigateway"
	"github.com/rtlbd/bdrouter/apps/core/internal/pricing"
)

var asked = aigateway.Route{Profile: "managed-default", Provider: "p", Model: "m"}

func good() aigateway.ChatResponse {
	content := "ok"
	return aigateway.ChatResponse{
		Content: &content, FinishReason: "stop", Usage: &aigateway.Usage{InputTokens: 12, OutputTokens: 2, TotalTokens: 14},
		Served: aigateway.ServedRoute{Provider: "p", Model: "m"}, UpstreamStatus: 200,
	}
}

func TestWhichAnswerShowsThatARouteIsFit(t *testing.T) {
	for name, test := range map[string]struct {
		change func(*aigateway.ChatResponse)
		want   string
	}{
		"good":                          {func(*aigateway.ChatResponse) {}, ""},
		"no text":                       {func(r *aigateway.ChatResponse) { r.Content, r.FinishReason = nil, "length" }, ""},
		"exactly the cap":               {func(r *aigateway.ChatResponse) { r.Usage.OutputTokens = 16 }, ""},
		"the route is not stated":       {func(r *aigateway.ChatResponse) { r.Served = aigateway.ServedRoute{} }, ""},
		"no finish reason":              {func(r *aigateway.ChatResponse) { r.FinishReason = "" }, "provider_error"},
		"no usage":                      {func(r *aigateway.ChatResponse) { r.Usage = nil }, "usage_missing"},
		"zero usage":                    {func(r *aigateway.ChatResponse) { r.Usage = &aigateway.Usage{} }, "usage_missing"},
		"no total":                      {func(r *aigateway.ChatResponse) { r.Usage.TotalTokens = 0 }, "usage_missing"},
		"no input counted":              {func(r *aigateway.ChatResponse) { r.Usage.InputTokens = 0 }, "usage_missing"},
		"no output counted":             {func(r *aigateway.ChatResponse) { r.Usage.OutputTokens = 0 }, "usage_missing"},
		"counted by the gateway":        {func(r *aigateway.ChatResponse) { r.Usage.Estimated = true }, "usage_missing"},
		"one more than the cap":         {func(r *aigateway.ChatResponse) { r.Usage.OutputTokens = 17 }, "output_above_cap"},
		"above the cap, by the gateway": {func(r *aigateway.ChatResponse) { r.Usage.OutputTokens, r.Usage.Estimated = 17, true }, "usage_missing"},
		"above the cap and nothing else ok": {func(r *aigateway.ChatResponse) {
			*r = aigateway.ChatResponse{Usage: &aigateway.Usage{OutputTokens: 17}}
		}, "output_above_cap"},
		"another provider":                 {func(r *aigateway.ChatResponse) { r.Served.Provider = "q" }, "other_route_served"},
		"another model":                    {func(r *aigateway.ChatResponse) { r.Served.Model = "n" }, "other_route_served"},
		"a model of a provider not stated": {func(r *aigateway.ChatResponse) { r.Served.Provider = "" }, "other_route_served"},
	} {
		response := good()
		test.change(&response)
		if got := unfit(asked, response); got != test.want {
			t.Errorf("%s: %q, want %q", name, got, test.want)
		}
	}
}

func TestTheWordOfAFailure(t *testing.T) {
	running := t.Context()
	over, cancel := context.WithCancel(running)
	cancel()
	of := func(domain aigateway.FaultDomain, reason aigateway.Reason) *aigateway.Error {
		return &aigateway.Error{FaultDomain: domain, Reason: reason}
	}
	billed := of(aigateway.FaultProvider, "")
	billed.BilledUsage = &aigateway.Usage{InputTokens: 1, OutputTokens: 17, TotalTokens: 18}
	estimated := of(aigateway.FaultProvider, "")
	estimated.BilledUsage = &aigateway.Usage{OutputTokens: 17, Estimated: true}
	for _, test := range []struct {
		err                error
		want               string
		late, whenStopping string // when the deadline is over; when the process stops
	}{
		{of(aigateway.FaultGateway, aigateway.ReasonCapNotEnforced), "cap_not_enforced", "cap_not_enforced", "cap_not_enforced"},
		{billed, "output_above_cap", "output_above_cap", "output_above_cap"},
		{estimated, "provider_error", "provider_error", "provider_error"},
		{of(aigateway.FaultPolicy, aigateway.ReasonRouteRefused), "route_refused", "route_refused", "route_refused"},
		{of(aigateway.FaultProvider, aigateway.ReasonCredentials), "credential_refused", "credential_refused", "credential_refused"},
		{of(aigateway.FaultProvider, aigateway.ReasonRateLimited), "rate_limited", "rate_limited", "rate_limited"},
		{of(aigateway.FaultProvider, aigateway.ReasonTimeout), "timeout", "timeout", "timeout"},
		{of(aigateway.FaultGateway, aigateway.ReasonUnreachable), "gateway_unreachable", "gateway_unreachable", "worker_lost"},
		{of(aigateway.FaultProvider, aigateway.ReasonUnreachable), "gateway_unreachable", "gateway_unreachable", "worker_lost"},
		{of(aigateway.FaultGateway, aigateway.ReasonOutcomeUnknown), "outcome_unknown", "timeout", "worker_lost"},
		{of(aigateway.FaultProvider, aigateway.ReasonOutcomeUnknown), "outcome_unknown", "timeout", "worker_lost"},
		{errors.New("not of the port"), "outcome_unknown", "timeout", "worker_lost"},
		{of(aigateway.FaultProvider, ""), "provider_error", "provider_error", "provider_error"},
		{of(aigateway.FaultProvider, aigateway.ReasonContentFilter), "provider_error", "provider_error", "provider_error"},
		{of(aigateway.FaultCaller, aigateway.ReasonContextLength), "provider_error", "provider_error", "provider_error"},
		{of(aigateway.FaultPolicy, aigateway.ReasonPolicyLimit), "gateway_error", "timeout", "worker_lost"},
		{of(aigateway.FaultGateway, ""), "gateway_error", "timeout", "worker_lost"},
	} {
		for state, c := range map[string]struct {
			process, call context.Context
			want          string
		}{"running": {running, running, test.want}, "late": {running, over, test.late}, "stopping": {over, over, test.whenStopping}} {
			if got := failed(c.process, c.call, test.err); got != c.want {
				t.Errorf("%s, %v: %q, want %q", state, test.err, got, c.want)
			}
		}
	}
}

func TestAnAlertRepeatsWhileItLasts(t *testing.T) {
	s, lines := &Service{}, &recorder{}
	s.alerts = newAlerts(slog.New(slog.NewTextHandler(lines, nil)))
	raise := func(subject string, want int) {
		t.Helper()
		s.raise(t.Context(), spendRate, subject)
		if got := lines.count(); got != want {
			t.Errorf("%d lines, want %d", got, want)
		}
	}
	raise("a", 1)
	raise("a", 1)
	raise("b", 2) // another provider is another condition
	s.alerts.clear(spendRate, "a")
	raise("b", 2)
	raise("a", 3) // it was over, and began again
	s.alerts.last[condition{spendRate, "a"}] = time.Now().Add(-59 * time.Minute)
	raise("a", 3)
	s.alerts.last[condition{spendRate, "a"}] = time.Now().Add(-time.Hour)
	raise("a", 4)
}

func TestTheCostOfAnUnsettledRequest(t *testing.T) {
	d := decimal.RequireFromString
	v := pricing.Versions{Provider: pricing.Rates{Input: d("2"), Output: d("10")}, FXRate: d("1")}
	dear := v
	dear.Provider.CachedWrite = decimal.NewNullDecimal(d("3"))
	q := pricing.Quote{EstInputTokens: 1_000_000, OutputCap: 100_000}
	const above = `{"input_tokens": 500000, "output_tokens": 900000, "cached_read_tokens": 0, "cached_write_tokens": 0}`
	for name, test := range map[string]struct {
		prices   pricing.Versions
		findings []string
		want     string
	}{
		"worst case":                    {v, nil, "3"},
		"the input written to a cache":  {dear, nil, "4"},
		"what the provider counted":     {v, []string{above}, "10"},
		"the larger of two findings":    {v, []string{`{"input_tokens": 1, "output_tokens": 0}`, above}, "10"},
		"in the other order":            {v, []string{above, `{"input_tokens": 1, "output_tokens": 0}`}, "10"},
		"a negative count":              {v, []string{`{"input_tokens": -900000000, "output_tokens": 1}`}, "3"},
		"a finding without counts":      {v, []string{`{}`}, "3"},
		"a finding that is no usage":    {v, []string{`"x"`, `{"output_tokens": "many"}`, `null`}, "3"},
		"an odd one beside a right one": {v, []string{`"x"`, above}, "10"},
	} {
		if got := costOf(test.prices, q, test.findings); !got.Equal(d(test.want)) {
			t.Errorf("%s: %s, want %s", name, got, test.want)
		}
	}
}

func TestTheFirstIDOfATime(t *testing.T) {
	at := time.UnixMilli(1_800_000_000_123)
	id := firstID(at)
	if s, ns := (uuid.UUID(append(append([]byte{}, id[:6]...), 0x70, 0, 0x80, 0, 0, 0, 0, 0, 0, 0))).Time().UnixTime(); s != 1_800_000_000 || ns != 123_000_000 {
		t.Errorf("%s is from %d.%d", id, s, ns)
	}
}
