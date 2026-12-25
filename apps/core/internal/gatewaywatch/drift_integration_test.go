//go:build integration

package gatewaywatch

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"testing"

	"github.com/rtlbd/bdrouter/apps/core/internal/aigateway"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
)

const forgetChecks = "UPDATE model_routes SET last_probe_at = now() - interval '3 hours'"

func (f *fixture) health() Health {
	f.Helper()
	h, err := ReadHealth(f.Context(), f.staff, "v1.2.3")
	if err != nil {
		f.Fatal(err)
	}
	return h
}

// Exit criterion 7: the gateway does not have a model any more. Its route stays active, the alert and
// the health view name it, and the other routes are fine.
func TestARouteThatTheGatewayLost(t *testing.T) {
	f := newFixture(t)
	fine, lost, stopped := f.model("a"), f.model("b"), f.model("c")
	f.exec("UPDATE model_routes SET status = 'disabled' WHERE id = $1", stopped.RouteID)
	f.exec(forgetChecks)
	f.gateway.failures[lost.Upstream()] = refused
	f.run(f.service.checkDrift)

	f.expect("active passed", routeState, fine.RouteID)
	f.expect("active failed route_refused", routeState, lost.RouteID)
	f.expect("true", "SELECT bool_and(last_probe_at > now() - interval '1 minute') FROM model_routes WHERE status = 'active'")
	for _, call := range f.gateway.calls {
		if call.Purpose != aigateway.PurposeDriftCheck || call.MaxOutputTokens != 16 {
			t.Errorf("call %+v", call)
		}
	}
	if calls := f.gateway.called(); !slices.Equal(calls, []string{fine.Upstream(), lost.Upstream()}) {
		t.Errorf("calls %v, want each active route once", calls)
	}
	alert := f.wantAlerts("route_failed")[0]
	if alert["route_id"] != lost.RouteID.String() || alert["model"] != "b" || alert["failure"] != "route_refused" {
		t.Errorf("alert %v", alert)
	}
	h := f.health()
	if h.Drift.ActiveRoutes != 2 || len(h.Drift.Failed) != 1 || h.Drift.Failed[0].RouteID != lost.RouteID ||
		h.Drift.Failed[0].Model != "b" || h.Drift.Failed[0].Error != "route_refused" || h.Drift.Failed[0].CheckedAt.IsZero() {
		t.Errorf("health %+v", h.Drift)
	}
	f.expect("configuration ok {\"differences\": []}", observed)
	f.expect("0", noTraces)
	f.expect("0", "SELECT count(*) FROM audit_logs")

	f.run(f.service.checkDrift) // it lasts
	f.wantAlerts()
	delete(f.gateway.failures, lost.Upstream())
	f.run(f.service.checkDrift)
	f.expect("active passed", routeState, lost.RouteID)
	f.gateway.failures[lost.Upstream()] = refused
	f.run(f.service.checkDrift) // again, after it was good
	f.wantAlerts("route_failed")
}

func TestAGatewayThatIsAwaySaysNothingAboutRoutes(t *testing.T) {
	f := newFixture(t)
	f.model("a")
	f.model("b")
	f.exec(forgetChecks)
	unchanged := "SELECT count(*) FROM model_routes WHERE last_probe_at < now() - interval '1 hour' AND last_probe_status = 'passed'"

	f.gateway.report = aigateway.HealthReport{Liveness: "unhealthy"}
	f.run(f.service.checkDrift)
	f.run(f.service.checkDrift)
	f.wantAlerts("gateway_not_alive")
	f.gateway.report = aigateway.HealthReport{Canaries: map[string]string{"managed-default": "key_refused"}}
	f.run(f.service.checkDrift)
	f.wantAlerts("canary_failed")
	if calls := f.gateway.called(); len(calls) != 0 {
		t.Errorf("calls %v", calls)
	}
	f.expect("2", unchanged)
	f.expect("configuration unknown", observed)

	// It goes away after the canary: the round ends with the first route.
	f.gateway.report = aigateway.HealthReport{Canaries: map[string]string{"managed-default": ""}}
	f.gateway.failures["upstream-a"] = away
	f.run(f.service.checkDrift)
	f.wantAlerts("gateway_not_alive")
	if calls := f.gateway.called(); len(calls) != 1 {
		t.Errorf("calls %v, want one", calls)
	}
	f.expect("2", unchanged)
	f.expect("configuration unknown", observed)
}

func TestTheDriftCheckStopsARouteWithoutACap(t *testing.T) {
	f := newFixture(t)
	m, other := f.model("a"), f.model("b")
	// A second model on the same provider model.
	second := ids.New()
	f.exec("INSERT INTO models (id, slug, display_name, modality, visibility) VALUES ($1, 'c', 'c', 'chat', 'public')", second)
	route := ids.New()
	f.exec(`INSERT INTO model_routes (id, model_id, provider_model_id, gateway_profile_id) SELECT $1, $2, $3, id FROM gateway_profiles`, route, second, m.ProviderModelID)
	f.exec("UPDATE model_routes SET last_probe_at = now(), last_probe_status = 'passed' WHERE id = $1", route)
	f.exec("UPDATE model_routes SET status = 'active' WHERE id = $1", route)

	f.gateway.failures[m.Upstream()] = uncapped
	f.run(f.service.checkDrift)
	f.expect("disabled failed cap_not_enforced", routeState, m.RouteID)
	f.expect("disabled failed cap_not_enforced", routeState, route)
	f.expect("active passed", routeState, other.RouteID)
	f.wantAlerts("route_stopped")
	if calls := f.gateway.called(); !slices.Equal(calls, []string{m.Upstream(), other.Upstream()}) {
		t.Errorf("calls %v: a route that has stopped is not called", calls)
	}
}

func TestStaffStopARouteWhileItIsChecked(t *testing.T) {
	f := newFixture(t)
	m := f.model("a")
	f.exec(forgetChecks)
	f.gateway.failures[m.Upstream()] = refused
	f.gateway.during = func(context.Context, aigateway.Route) {
		f.exec("UPDATE model_routes SET status = 'disabled' WHERE id = $1", m.RouteID)
	}
	f.run(f.service.checkDrift)
	f.expect("disabled passed", routeState, m.RouteID)
	f.wantAlerts()
}

// A check hangs. Meanwhile staff repair the gateway and probe the route, which passes. The old answer that
// comes afterwards must not replace the new one.
func TestAnOldCheckDoesNotReplaceANewerProbe(t *testing.T) {
	f := newFixture(t)
	m := f.model("a")
	f.gateway.failures[m.Upstream()] = refused
	f.gateway.during = func(context.Context, aigateway.Route) {
		f.gateway.mu.Lock()
		f.gateway.during, f.gateway.failures = nil, map[string]error{}
		f.gateway.mu.Unlock()
		probe := f.request(m)
		f.run(f.service.probe)
		f.expect("passed", probeState, probe)
	}
	f.run(f.service.checkDrift)
	f.expect("active passed", routeState, m.RouteID)
	f.wantAlerts()
}

// The other way round: the old check passes and the newer probe fails. The condition still lasts, so
// nobody is told a second time.
func TestAnOldCheckDoesNotEndTheAlertOfARoute(t *testing.T) {
	f := newFixture(t)
	m := f.model("a")
	broken := map[string]error{m.Upstream(): refused}
	f.gateway.failures = broken
	f.run(f.service.checkDrift)
	f.wantAlerts("route_failed")

	f.gateway.failures = nil
	f.gateway.during = func(context.Context, aigateway.Route) {
		f.gateway.mu.Lock()
		f.gateway.during, f.gateway.failures = nil, broken
		f.gateway.mu.Unlock()
		f.request(m)
		f.run(f.service.probe)
	}
	f.run(f.service.checkDrift)
	f.expect("active failed route_refused", routeState, m.RouteID)
	f.run(f.service.checkDrift)
	f.wantAlerts()
}

func TestTheConfigurationOfTheGateway(t *testing.T) {
	f := newFixture(t)
	f.gateway.differences = []string{"allow_direct_keys", "pricing_url"}
	f.run(f.service.checkDrift)
	f.expect(`configuration failed {"differences": ["allow_direct_keys", "pricing_url"]}`, observed)
	f.wantAlerts("gateway_configuration_changed")
	if h := f.health().Drift.Configuration; *h.Status != "failed" || !slices.Equal(h.Differences, f.gateway.differences) || h.CheckedAt == nil {
		t.Errorf("health %+v", h)
	}

	f.gateway.configuration = away
	if err := f.service.checkDrift(t.Context()); !errors.Is(err, away) {
		t.Errorf("error %v", err)
	}
	f.expect("configuration unknown", observed)

	// The database refuses what is not a name, so no value of the gateway gets into a table.
	f.gateway.configuration, f.gateway.differences = nil, []string{"https://example.invalid/?a=b"}
	if err := f.service.checkDrift(t.Context()); err == nil {
		t.Error("a value was stored")
	}
	f.expect("configuration unknown", observed)
}

// In drain mode staff restart the gateway: its results are stored, and nobody is woken up. What still
// lasts afterwards is reported. A cap that does not hold is reported at any time.
func TestDrainModeIsQuiet(t *testing.T) {
	f := newFixture(t)
	lost, uncappedModel := f.model("a"), f.model("b")
	f.drain(true)
	f.gateway.failures[lost.Upstream()], f.gateway.failures[uncappedModel.Upstream()] = refused, uncapped
	f.gateway.differences, f.gateway.recordsErr = []string{"pricing_url"}, away
	f.run(f.service.checkDrift)
	f.run(f.service.checkSpend)
	f.wantAlerts("route_stopped")
	f.expect("active failed route_refused", routeState, lost.RouteID)
	f.expect(`configuration failed {"differences": ["pricing_url"]}`, observed)
	f.gateway.report.Canaries["managed-default"] = "not_refused"
	f.run(f.service.checkHealth)
	f.gateway.report = aigateway.HealthReport{Liveness: "unreachable"}
	f.run(f.service.checkHealth)
	f.wantAlerts()
	if live := f.health().Gateway.Live; live == nil || *live {
		t.Error("the gateway is not reported as away")
	}

	f.drain(false)
	f.run(f.service.checkHealth)
	f.run(f.service.checkSpend)
	f.gateway.report = aigateway.HealthReport{Canaries: map[string]string{"managed-default": ""}}
	f.run(f.service.checkDrift)
	f.wantAlerts("gateway_not_alive", "spend_evidence_unavailable", "route_failed", "gateway_configuration_changed")
}

// The jobs begin together, so two of them find at the same moment that the gateway is away. Neither may take
// the answer that the setting had before drain mode.
func TestDrainModeIsQuietForJobsAtOnce(t *testing.T) {
	f := newFixture(t)
	f.exec("UPDATE system_settings SET value = 'true' WHERE key = 'inference_drain'")
	f.gateway.report = aigateway.HealthReport{Liveness: "unreachable"}
	for range 20 {
		service, _, log := f.newService() // a process that has just started
		var jobs sync.WaitGroup
		jobs.Go(func() { f.run(service.checkDrift) })
		jobs.Go(func() { f.run(service.checkHealth) })
		jobs.Wait()
		if lines := log.take("gateway alert"); len(lines) > 0 {
			t.Fatalf("alerts %v", lines)
		}
	}
}

func TestHealth(t *testing.T) {
	f := newFixture(t)
	asJSON := func(h Health) string {
		text, err := json.Marshal(h)
		if err != nil {
			t.Fatal(err)
		}
		return string(text)
	}
	// Nobody has looked yet. Nothing is called good.
	if got, want := asJSON(f.health()), `{"gateway":{"instance":"default","pinned_version":"v1.2.3","live":null,"reason":null,"checked_at":null},`+
		`"profiles":[{"name":"managed-default","canary_status":null,"canary_error":null,"canary_checked_at":null}],`+
		`"drift":{"checked_at":null,"active_routes":0,"failed":[],"configuration":{"status":null,"differences":[],"checked_at":null}},`+
		`"evidence":{"dropped_logs":null,"checked_at":null}}`; got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}

	f.gateway.dropped = 7
	f.run(f.service.checkHealth)
	f.expect(`canary managed-default ok, evidence ok {"dropped_logs": 7}, liveness ok`, observed)
	h := f.health()
	if !*h.Gateway.Live || h.Gateway.Reason != nil || h.Gateway.CheckedAt == nil || *h.Profiles[0].CanaryStatus != "ok" ||
		h.Profiles[0].CanaryError != nil || h.Profiles[0].CanaryCheckedAt == nil || *h.Evidence.DroppedLogs != 7 || h.Evidence.CheckedAt == nil {
		t.Errorf("health %s", asJSON(h))
	}

	f.gateway.report, f.gateway.droppedErr = aigateway.HealthReport{Canaries: map[string]string{"managed-default": "key_refused"}}, away
	f.run(f.service.checkHealth)
	f.expect("canary managed-default failed key_refused, evidence unknown, liveness ok", observed)
	if h := f.health(); *h.Profiles[0].CanaryStatus != "failed" || *h.Profiles[0].CanaryError != "key_refused" || h.Evidence.DroppedLogs != nil {
		t.Errorf("health %s", asJSON(h))
	}
	f.gateway.report.Canaries = map[string]string{} // the gateway was not asked about this profile
	f.run(f.service.checkHealth)
	f.expect("canary managed-default unknown, evidence unknown, liveness ok", observed)

	f.gateway.report = aigateway.HealthReport{Liveness: "unreachable"}
	f.run(f.service.checkHealth)
	f.expect("canary managed-default unknown, evidence unknown, liveness failed unreachable", observed)
	if h := f.health(); *h.Gateway.Live || *h.Gateway.Reason != "unreachable" {
		t.Errorf("health %s", asJSON(h))
	}
	f.wantAlerts("canary_failed", "gateway_not_alive")

	f.exec("UPDATE gateway_observations SET status = 'unknown', reason = NULL WHERE part = 'liveness'")
	if h := f.health(); h.Gateway.Live != nil || h.Gateway.CheckedAt == nil {
		t.Errorf("health %s", asJSON(h))
	}
}

// The oldest check of an active route is the age of the drift check.
func TestTheAgeOfTheDriftCheck(t *testing.T) {
	f := newFixture(t)
	old, stopped := f.model("a"), f.model("b")
	f.model("c")
	f.exec("UPDATE model_routes SET last_probe_at = '2026-01-02T00:00:00Z' WHERE id = $1", old.RouteID)
	f.exec("UPDATE model_routes SET last_probe_at = '2026-01-01T00:00:00Z', status = 'disabled' WHERE id = $1", stopped.RouteID)
	if at := f.health().Drift.CheckedAt; at == nil || at.UTC().Format("2006-01-02") != "2026-01-02" {
		t.Errorf("checked at %v", at)
	}
}

// A check has the time at which it began, and does not replace the result of a later one.
func TestASlowHealthCheck(t *testing.T) {
	f := newFixture(t)
	begun, _, err := f.service.profiles(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	f.run(f.service.checkHealth)
	if err := f.service.observe(t.Context(), begun, judged("liveness", "", "unreachable")); err != nil {
		t.Error(err)
	}
	f.expect("ok", "SELECT status FROM gateway_observations WHERE part = 'liveness'")
	f.expect("true", "SELECT checked_at > $1 FROM gateway_observations WHERE part = 'liveness'", begun)
}

// Questions that were cut off by the end of the process say nothing about the gateway.
func TestStoppingIsNoFinding(t *testing.T) {
	f := newFixture(t)
	f.model("a")
	f.run(f.service.checkHealth)
	f.run(f.service.checkDrift)
	before := f.health()
	f.gateway.called()
	ctx, cancel := context.WithCancel(t.Context())
	f.gateway.during = func(context.Context, aigateway.Route) { cancel() }
	if err := f.service.checkDrift(ctx); err != nil {
		t.Error(err)
	}
	if len(f.gateway.called()) != 1 {
		t.Fatal("the call did not begin")
	}
	stopping := &stoppingGateway{fakeGateway: f.gateway}
	for _, round := range []func(context.Context) error{f.service.checkHealth, f.service.checkDrift, f.service.checkSpend} {
		ctx, stopping.cancel = context.WithCancel(t.Context())
		f.service.gateway = stopping
		if err := round(ctx); err != nil {
			t.Error(err)
		}
	}
	f.wantAlerts()
	after := f.health()
	if one, two := before.Drift.CheckedAt, after.Drift.CheckedAt; !one.Equal(*two) || !before.Gateway.CheckedAt.Equal(*after.Gateway.CheckedAt) ||
		!before.Drift.Configuration.CheckedAt.Equal(*after.Drift.Configuration.CheckedAt) {
		t.Errorf("before %+v\nafter  %+v", before, after)
	}
}

// stoppingGateway is asked while the process stops.
type stoppingGateway struct {
	*fakeGateway
	cancel func()
}

func (g *stoppingGateway) Inspect(context.Context) aigateway.HealthReport {
	g.cancel()
	return aigateway.HealthReport{Liveness: "unreachable"}
}
