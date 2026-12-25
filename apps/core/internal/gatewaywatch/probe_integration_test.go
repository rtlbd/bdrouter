//go:build integration

package gatewaywatch

import (
	"context"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/rtlbd/bdrouter/apps/core/internal/aigateway"
	"github.com/rtlbd/bdrouter/apps/core/internal/catalog"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
)

// Exit criterion 10, the part of the worker: staff request a probe, the worker runs it, and staff can
// then activate the route.
func TestAProbeThatStaffRequested(t *testing.T) {
	f := newFixture(t)
	m := f.model("a")
	f.unprobed(m)
	probe := f.request(m)
	f.gateway.during = func(context.Context, aigateway.Route) {
		f.expect("running", probeState, probe)
		if n := f.worker.Stat().AcquiredConns(); n != 0 {
			t.Errorf("%d connections are in use during the call", n)
		}
		f.expect("true", "SELECT locked_until BETWEEN now() + interval '100 seconds' AND now() + interval '2 minutes' FROM route_probes WHERE id = $1", probe)
	}
	f.run(f.service.probe)
	f.run(f.service.probe) // nothing is left to do
	f.expect("passed", probeState, probe)
	f.expect("disabled passed", routeState, m.RouteID)

	if len(f.gateway.calls) != 1 {
		t.Fatalf("%d calls, want 1", len(f.gateway.calls))
	}
	call := f.gateway.calls[0]
	f.expect(call.AttemptID.String(), "SELECT attempt_id FROM route_probes WHERE id = $1", probe)
	if want := (aigateway.ChatRequest{
		Purpose: aigateway.PurposeProbe, AttemptID: call.AttemptID, MaxOutputTokens: 16,
		Route:    aigateway.Route{Profile: "managed-default", Provider: m.Provider(), Model: m.Upstream()},
		Messages: []aigateway.Message{{Role: "user", Parts: aigateway.Text("Reply with the word ok.")}},
	}); !reflect.DeepEqual(call, want) {
		t.Errorf("got  %+v\nwant %+v", call, want)
	}
	if lines := f.log.take("route tried"); len(lines) != 1 || lines[0]["attempt_id"] != call.AttemptID.String() || lines[0]["failure"] != "" {
		t.Errorf("log lines %v", lines)
	}
	f.expect("0", noTraces)
	f.expect("0", "SELECT count(*) FROM audit_logs")

	tx, err := f.staff.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	if _, err := tx.Exec(t.Context(), "SELECT FROM providers WHERE id = $1 FOR NO KEY UPDATE", m.ProviderID); err != nil { // the order of the locks
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), "UPDATE model_routes SET status = 'active' WHERE id = $1", m.RouteID); err != nil {
		t.Errorf("the route cannot start after its probe: %v", err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Error(err)
	}
}

func TestWhatAFailedProbeChanges(t *testing.T) {
	f := newFixture(t)
	m := f.model("a")
	for word, test := range map[string]struct {
		err   *aigateway.Error
		route string
	}{
		"route_refused":       {refused, "active failed route_refused"},
		"credential_refused":  {&aigateway.Error{FaultDomain: aigateway.FaultProvider, Reason: aigateway.ReasonCredentials}, "active failed credential_refused"},
		"outcome_unknown":     {&aigateway.Error{FaultDomain: aigateway.FaultGateway, Reason: aigateway.ReasonOutcomeUnknown}, "active failed outcome_unknown"},
		"gateway_unreachable": {away, "active passed"}, // it says nothing about the route
	} {
		f.exec("UPDATE model_routes SET last_probe_at = now(), last_probe_status = 'passed', last_probe_error = NULL WHERE id = $1", m.RouteID)
		probe := f.request(m)
		f.gateway.failures[m.Upstream()] = test.err
		f.run(f.service.probe)
		f.expect("failed "+word, probeState, probe)
		f.expect(test.route, routeState, m.RouteID)
	}
	if calls := f.gateway.called(); len(calls) != 4 {
		t.Errorf("%d calls for 4 probes: a probe is never repeated", len(calls))
	}
	f.wantAlerts() // staff see the result themselves
	f.expect("0", noTraces)
}

// Exit criterion 1 and the cap rule: a probe that staff requested on an active route stops it.
func TestAProbeThatDisprovesTheCap(t *testing.T) {
	f := newFixture(t)
	m := f.model("a")
	probe := f.request(m)
	f.gateway.failures[m.Upstream()] = uncapped
	f.run(f.service.probe)
	f.expect("failed cap_not_enforced", probeState, probe)
	f.expect("disabled failed cap_not_enforced", routeState, m.RouteID)
	f.expect("false", capState, m.ProviderModelID)
	if line := f.wantAlerts("route_stopped"); line[0]["finding"] != "cap_not_enforced" || line[0]["route_id"] != m.RouteID.String() {
		t.Errorf("alert %v", line[0])
	}
	f.expect("system provider_model.cap_withdrawn bdrouter_worker", "SELECT concat_ws(' ', actor_type, action, after ->> 'found_by') FROM audit_logs")

	// The same again stops nothing, so it is only a result.
	probe = f.request(m)
	f.run(f.service.probe)
	f.expect("failed cap_not_enforced", probeState, probe)
	f.wantAlerts()
	f.expect("1", "SELECT count(*) FROM audit_logs")
}

// A probe hangs. Meanwhile the drift check asks the route, later, and stores its result: that one counts.
func TestAnOldProbeDoesNotReplaceANewerCheck(t *testing.T) {
	timedOut := &aigateway.Error{FaultDomain: aigateway.FaultProvider, Reason: aigateway.ReasonTimeout}
	for name, test := range map[string]struct {
		ofProbe, ofCheck map[string]error
		probe, route     string
		alerts           []string
	}{
		"the gateway was repaired": {map[string]error{"upstream-a": timedOut}, nil, "failed timeout", "active passed", nil},
		"the route broke":          {nil, map[string]error{"upstream-a": refused}, "passed", "active failed route_refused", []string{"route_failed"}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			m := f.model("a")
			probe := f.request(m)
			f.gateway.failures = test.ofProbe
			f.gateway.during = func(context.Context, aigateway.Route) {
				f.gateway.mu.Lock()
				f.gateway.during, f.gateway.failures = nil, test.ofCheck
				f.gateway.mu.Unlock()
				f.run(f.service.checkDrift)
			}
			f.run(f.service.probe)
			f.expect(test.probe, probeState, probe)
			f.expect(test.route, routeState, m.RouteID)
			f.wantAlerts(test.alerts...)
			f.run(f.service.checkDrift) // the old probe has not cleared the condition, so nothing is said twice
			f.wantAlerts()
		})
	}
}

// Exit criterion 1: an answer to a customer disproves the cap while a probe runs that then passes.
func TestTheCapIsDisprovedDuringAProbe(t *testing.T) {
	f := newFixture(t)
	m := f.model("a")
	probe := f.request(m)
	f.gateway.during = func(ctx context.Context, _ aigateway.Route) {
		if stopped, err := (catalog.Catalog{Pool: f.edge}).WithdrawCap(ctx, m.ProviderModelID, catalog.OutputAboveCap); err != nil || !stopped {
			t.Error(stopped, err)
		}
	}
	f.run(f.service.probe)
	f.expect("failed route_changed", probeState, probe)
	f.expect("disabled failed output_above_cap", routeState, m.RouteID)
	f.expect("false", capState, m.ProviderModelID)
}

// The finding holds although the probe itself has ended meanwhile.
func TestAFindingOutlivesItsProbe(t *testing.T) {
	f := newFixture(t)
	m := f.model("a")
	probe := f.request(m)
	f.gateway.failures[m.Upstream()] = uncapped
	f.gateway.during = func(context.Context, aigateway.Route) {
		f.exec("UPDATE route_probes SET locked_until = now() - interval '1 second' WHERE id = $1", probe)
		other, _, _ := f.newService()
		f.run(other.endLostProbes)
	}
	f.run(f.service.probe)
	f.expect("failed worker_lost", probeState, probe)
	f.expect("disabled failed cap_not_enforced", routeState, m.RouteID)
	f.wantAlerts("route_stopped")
}

func TestProbesOfALostWorker(t *testing.T) {
	f := newFixture(t)
	lost, alive := f.model("a"), f.model("b")
	claim := "UPDATE route_probes SET status = 'running', attempt_id = $2, locked_until = now() + $3::interval WHERE id = $1"
	first, second := f.request(lost), f.request(alive)
	f.exec(claim, first, ids.New(), -time.Second)
	f.exec(claim, second, ids.New(), time.Minute)
	f.run(f.service.probe)
	f.expect("failed worker_lost", probeState, first)
	f.expect("running", probeState, second)
	f.expect("active passed", routeState, lost.RouteID) // it says nothing about the route
	if calls := f.gateway.called(); len(calls) != 0 {
		t.Errorf("a lost probe was repeated: %v", calls)
	}
	f.request(lost) // staff can ask again
	f.run(f.service.probe)
	if calls := f.gateway.called(); len(calls) != 1 {
		t.Errorf("calls %v, want one", calls)
	}
}

func TestAProbeWithoutAnAnswerEnds(t *testing.T) {
	f := newFixture(t)
	m := f.model("a")
	f.gateway.during = func(ctx context.Context, _ aigateway.Route) { <-ctx.Done() }

	f.service.callTimeout = 50 * time.Millisecond
	probe := f.request(m)
	f.run(f.service.probe)
	f.expect("failed timeout", probeState, probe)
	f.expect("active failed timeout", routeState, m.RouteID)

	// The process stops during a call.
	f.gateway.called()
	f.exec("UPDATE model_routes SET last_probe_at = now(), last_probe_status = 'passed', last_probe_error = NULL")
	f.service.callTimeout = time.Minute
	probe, next := f.request(m), f.request(f.model("b"))
	f.gateway.report.Liveness = "unreachable" // so that the drift check makes no call
	stop := start(t, f.service)
	eventually(t, func() bool { return len(f.gateway.called()) == 1 })
	stop()
	f.expect("failed worker_lost", probeState, probe)
	f.expect("queued", probeState, next)
	f.expect("active passed", routeState, m.RouteID)
}

func TestTwoWorkersRunAProbeOnce(t *testing.T) {
	f := newFixture(t)
	const probes = 12
	for i := range probes {
		f.request(f.model(string(rune('a' + i))))
	}
	f.gateway.during = func(context.Context, aigateway.Route) { time.Sleep(5 * time.Millisecond) }
	var workers sync.WaitGroup
	for range 3 {
		service, _, _ := f.newService()
		workers.Go(func() { f.run(service.probe) })
	}
	workers.Wait()
	seen := map[string]bool{}
	for _, model := range f.gateway.called() {
		if seen[model] {
			t.Errorf("%s was called twice", model)
		}
		seen[model] = true
	}
	if len(seen) != probes {
		t.Errorf("%d routes were called, want %d", len(seen), probes)
	}
	f.expect("12", "SELECT count(*) FROM route_probes WHERE status = 'passed'")
}
