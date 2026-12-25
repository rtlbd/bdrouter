//go:build e2e

package e2e

import (
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"strings"
	"testing"
	"time"

	mockupstream "github.com/rtlbd/bdrouter/tests/mock-upstream"
)

// Exit criteria 5, 6, 7 and 10 of Phase 4 (docs/DEVELOPMENT_ROADMAP.md section 5.3): what only the whole
// stack can show, with the real gateway and with the split processes.

// theSecond returns a second staff user, whose role may request and approve prices.
func theSecond(t *testing.T) *visitor {
	t.Helper()
	theStaff(t)
	if env.second == nil {
		env.second = newStaff(t, "finance", "finance")
	}
	return env.second
}

// read decodes the answer of a GET request.
func read[T any](t *testing.T, v *visitor, path string) T {
	t.Helper()
	var out T
	if err := json.Unmarshal([]byte(v.must(t, "GET", path, nil, http.StatusOK, "").text), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// idOf returns the id of the only row that the query finds.
func idOf(t *testing.T, sql string, args ...any) string {
	t.Helper()
	return one[string](t, env.db, "SELECT id::text FROM "+sql, args...)
}

// slowStream begins a stream that lasts for about the given number of seconds, and reads it in the
// background. The first event has come when it returns.
func slowStream(t *testing.T, id string, seconds int) (s *reading, done <-chan struct{}) {
	t.Helper()
	pause := 1000
	d := mockupstream.Directive{ID: id, Usage: usage(1000, 500), Chunks: &seconds, ChunkDelayMS: &pause}
	s = stream(t, t.Context(), chat(d, object{"max_tokens": 600}))
	if s.response.StatusCode != http.StatusOK || !s.next() {
		t.Fatalf("the stream did not begin: %d %s", s.response.StatusCode, s.raw.String())
	}
	finished := make(chan struct{})
	go func() { defer close(finished); s.rest() }()
	return s, finished
}

// complete checks that a slow stream came whole.
func (s *reading) complete(seconds int) {
	s.t.Helper()
	if got := s.transcript(); s.err != nil || !strings.HasSuffix(got, fmt.Sprintf("mock-%d <stop>[DONE]", seconds)) {
		s.t.Errorf("got %q, %v", got, s.err)
	}
}

// priceList is one version of everything that a charge depends on.
type priceList struct {
	costIn, costOut, listIn, listOut, mid string
	spreadBPS                             int64
}

func rat(text string) *big.Rat { r, _ := new(big.Rat).SetString(text); return r }

// ofTokens is the price of the tokens in USD, by prices for a million.
func ofTokens(input, output int64, inPrice, outPrice string) *big.Rat {
	usd := new(big.Rat).Add(new(big.Rat).Mul(big.NewRat(input, 1_000_000), rat(inPrice)), new(big.Rat).Mul(big.NewRat(output, 1_000_000), rat(outPrice)))
	return usd
}

// charge is the amount in micros of BDT, rounded up, and the cost at the provider in USD.
func (p priceList) charge(input, output int64) (micros int64, cost string) {
	micro := ofTokens(input, output, p.listIn, p.listOut)
	for _, factor := range []*big.Rat{rat(p.mid), big.NewRat(10_000+p.spreadBPS, 10_000), big.NewRat(1_000_000, 1)} {
		micro.Mul(micro, factor)
	}
	up := new(big.Int).Add(micro.Num(), new(big.Int).Sub(micro.Denom(), big.NewInt(1)))
	return up.Div(up, micro.Denom()).Int64(), ofTokens(input, output, p.costIn, p.costOut).FloatString(10)
}

// apply lets two people change all three versions, effective at once.
func (p priceList) apply(t *testing.T) {
	t.Helper()
	requester, approver := theSecond(t), theStaff(t)
	model := idOf(t, "models WHERE slug = 'mock-chat-1'")
	providerModel := idOf(t, "provider_models WHERE upstream_model_id = 'mock-chat-1'")
	for _, r := range []struct {
		path string
		body object
	}{
		{"/provider-prices", object{"provider_model_id": providerModel, "input_usd_per_mtok": p.costIn, "output_usd_per_mtok": p.costOut, "source": "ILLUSTRATIVE e2e"}},
		{"/model-prices", object{"model_id": model, "pricing_mode": "fixed", "input_usd_per_mtok": p.listIn, "output_usd_per_mtok": p.listOut}},
		{"/fx-rates", object{"base_currency": "USD", "quote_currency": "BDT", "mid_rate": p.mid, "spread_bps": p.spreadBPS, "source": "ILLUSTRATIVE e2e"}},
	} {
		r.body["reason"] = "e2e"
		approval := requester.must(t, "POST", r.path, r.body, http.StatusAccepted, "")
		decided := approver.must(t, "POST", "/approvals/"+approval.field("id")+"/approve", object{}, http.StatusOK, "")
		if alone, known := decided.body["single_operator"].(bool); alone || !known || decided.field("status") != "approved" {
			t.Fatalf("%s: decided %s", r.path, decided.text)
		}
		versions := read[struct {
			Data []struct {
				Status   string
				Approval string `json:"approval_request_id"`
			}
		}](t, approver, r.path+"?approval_request_id="+approval.field("id"))
		if len(versions.Data) != 1 || versions.Data[0].Status != "in_force" || versions.Data[0].Approval != approval.field("id") {
			t.Fatalf("%s: the version of the approval: %+v", r.path, versions)
		}
	}
}

// Exit criterion 5: a request is priced with the versions of its reservation. Two people change the
// provider price, the list price and the exchange rate while a stream runs.
func TestPricesChangeDuringAStream(t *testing.T) {
	seeded := priceList{"2.00", "8.00", "2.50", "10.00", "125.0000", 0}
	changed := priceList{"3.00", "9.00", "5.00", "20.00", "130", 200}
	oldCharge, oldCost := seeded.charge(1000, 500)
	newCharge, newCost := changed.charge(1000, 500)
	equal(t, "the charge at the old versions", oldCharge, expectedCharge(1000, 500))
	defer func() { // the other tests compute with the seeded prices
		seeded.apply(t)
		before := theWallet(t)
		settled(t, post(t, chat(mockupstream.Directive{Usage: usage(1000, 500)}, nil), http.StatusOK), before, 1000, 500)
	}()
	theSecond(t) // the login takes a while

	const versions = `SELECT concat_ws(' ', provider_cost_usd, (SELECT count(*) FROM provider_price_versions v WHERE v.id = u.provider_price_version_id AND v.effective_to IS NULL),
		(SELECT count(*) FROM model_price_versions v WHERE v.id = u.model_price_version_id AND v.effective_to IS NULL),
		(SELECT count(*) FROM fx_rates v WHERE v.id = u.fx_rate_id AND v.effective_to IS NULL)) FROM usage_records u WHERE request_id = $1`
	before := theWallet(t)
	const seconds = 12
	s, done := slowStream(t, "prices-stream", seconds)
	changed.apply(t)
	equal(t, "the stream after the last approval", one[string](t, env.db, "SELECT status FROM inference_requests WHERE id = $1", s.id()), "in_flight")

	next := post(t, chat(mockupstream.Directive{ID: "prices-next", Usage: usage(1000, 500)}, nil), http.StatusOK)
	equal(t, "charge at the new versions", ended(t, next.id(), inline), newCharge)
	equal(t, "cost and versions still in force", one[string](t, env.db, versions, next.id()), newCost+" 1 1 1")
	<-done
	s.complete(seconds)
	equal(t, "charge of the stream", ended(t, s.id(), inline), oldCharge)
	equal(t, "cost and versions still in force, of the stream", one[string](t, env.db, versions, s.id()), oldCost+" 0 0 0")
	equal(t, "wallet", theWallet(t), wallet{before.Balance - oldCharge - newCharge, before.Reserved})
	reconciled(t)
	observe(t, object{"stream_micros": oldCharge, "next_request_micros": newCharge})
}

// health is the part of GET /admin/v1/gateway/health that the tests look at.
type health struct {
	Gateway struct {
		Live      *bool
		CheckedAt *time.Time `json:"checked_at"`
	}
	Profiles []struct {
		Status    string     `json:"canary_status"`
		CheckedAt *time.Time `json:"canary_checked_at"`
	}
	Drift struct {
		ActiveRoutes int64 `json:"active_routes"`
		Failed       []struct {
			RouteID   string `json:"route_id"`
			Model     string
			Error     string
			CheckedAt time.Time `json:"checked_at"`
		}
		Configuration struct{ Status string }
	}
	Drain struct {
		On           bool
		Since        *time.Time
		OpenRequests int64 `json:"open_requests"`
		Quiet        bool
	}
}

func gatewayHealth(t *testing.T) health {
	t.Helper()
	return read[health](t, theStaff(t), "/gateway/health")
}

// goodSince reports whether the gateway is alive and has passed its canary after the moment.
func (h health) goodSince(moment time.Time) bool {
	return h.Gateway.Live != nil && *h.Gateway.Live && h.Gateway.CheckedAt.After(moment) &&
		len(h.Profiles) == 1 && h.Profiles[0].Status == "ok" && h.Profiles[0].CheckedAt.After(moment)
}

// failures names the active routes whose last check failed.
func (h health) failures() string {
	var list []string
	for _, f := range h.Drift.Failed {
		list = append(list, f.Model+" "+f.Error+" "+f.RouteID)
	}
	return strings.Join(list, ", ")
}

// secondRoute makes the route of mock-chat-2, verified, probed and started as staff do it. It has no price, so
// customers get a 503, and nobody can use up the wallet with it.
func secondRoute(t *testing.T) string {
	t.Helper()
	staff := theStaff(t)
	const why = "The mock upstream answers any name."
	made := staff.must(t, "POST", "/provider-models", object{
		"provider_id": idOf(t, "providers WHERE slug = 'mock-upstream'"), "upstream_model_id": secondModel, "modality": "chat",
		"max_output_tokens": 4096, "default_output_cap": 1024, "capabilities": object{"streaming": true},
	}, http.StatusCreated, "")
	providerModel := made.field("id")
	model := staff.must(t, "POST", "/models", object{"slug": secondModel, "display_name": "Mock chat 2", "modality": "chat", "visibility": "public"}, http.StatusCreated, "").field("id")
	route := staff.must(t, "POST", "/routes", object{"model_id": model, "provider_model_id": providerModel}, http.StatusCreated, "").field("id")
	start := func(status int, code string) {
		t.Helper()
		staff.must(t, "PATCH", "/routes/"+route, object{"status": "active"}, status, code)
	}
	start(http.StatusConflict, "activation_rule_not_met")
	// A verification is about the values that the person has read, and each one changes the time of the last change.
	seen := made.field("updated_at")
	seen = staff.must(t, "PATCH", "/provider-models/"+providerModel,
		object{"usage_reliability": "verified", "seen_updated_at": seen, "reason": why}, http.StatusOK, "").field("updated_at")
	staff.must(t, "PATCH", "/provider-models/"+providerModel,
		object{"cap_verified": true, "seen_updated_at": seen, "reason": why}, http.StatusOK, "")
	start(http.StatusConflict, "activation_rule_not_met") // nobody has probed it
	equal(t, "the first probe", probe(t, route), "passed")
	start(http.StatusOK, "")
	staff.must(t, "PATCH", "/models/"+model, object{"status": "active"}, http.StatusOK, "")
	return route
}

// probe requests one through the Admin API, reads the route until it has ended, and returns how.
func probe(t *testing.T, route string) string {
	t.Helper()
	type view struct {
		Probe struct{ Status, Error string }
	}
	staff := theStaff(t)
	staff.must(t, "POST", "/routes/"+route+"/probe", nil, http.StatusAccepted, "")
	var state string
	waitFor(t, "the end of the probe", 90*time.Second, func() bool {
		p := read[view](t, staff, "/routes/"+route).Probe
		state = strings.TrimSpace(p.Status + " " + p.Error)
		return p.Status != "queued" && p.Status != "running"
	})
	return state
}

func drain(t *testing.T, on bool) {
	t.Helper()
	theStaff(t).must(t, "PUT", "/system-settings/inference_drain", object{"value": on, "reason": "e2e"}, http.StatusOK, "")
}

// restartGateway makes a new container of the gateway with this configuration.
func restartGateway(t *testing.T, models ...any) {
	t.Helper()
	if err := env.configureGateway(models...); err != nil {
		t.Fatal(err)
	}
	if _, err := env.compose("up", "--detach", "--no-deps", "--force-recreate", "--wait", "bifrost"); err != nil {
		t.Fatal(err)
	}
}

// Exit criteria 6 and 7: drain mode, a stream that runs meanwhile, and a restart of the gateway with
// another configuration. First staff wait until nothing runs; the new configuration lacks a model, and the
// drift check finds the route that needs it. Then they do not wait, and the gateway lets the stream end.
func TestDrainRehearsal(t *testing.T) {
	route := secondRoute(t)
	first := idOf(t, "model_routes WHERE model_id = (SELECT id FROM models WHERE slug = 'mock-chat-1')")
	waitFor(t, "a good drift check", 20*time.Second, func() bool {
		h := gatewayHealth(t)
		return h.Drift.ActiveRoutes == 2 && h.failures() == "" && h.Drift.Configuration.Status == "ok"
	})
	began := one[time.Time](t, env.db, "SELECT now()")
	normal, seen := expectedCharge(1000, 500), object{}
	t.Cleanup(func() {
		if t.Failed() { // what is left of a broken rehearsal must not stop the other tests
			heal(t)
			drain(t, false)
		}
	})

	// round is one rehearsal. The change happens while drain mode is on.
	round := func(name string, seconds int, change func(t *testing.T, s *reading, done <-chan struct{})) {
		t.Run(name, func(t *testing.T) {
			before := theWallet(t)
			s, done := slowStream(t, "drain-"+strings.ReplaceAll(name, " ", "-"), seconds)
			drain(t, true)
			refusals := 0
			refuse := func() {
				t.Helper()
				r := chatWith(t, env.apiKey)
				if r.status != http.StatusServiceUnavailable || r.errorCode() != "service_unavailable" || r.header.Get("Retry-After") != "30" {
					t.Errorf("a new request: %d %v %s", r.status, r.header, r.body)
				}
				noTrace(t, r.id())
				refusals++
			}
			refuse()
			change(t, s, done)
			refuse()

			restarted := one[time.Time](t, env.db, "SELECT now()")
			waitFor(t, "a good canary after the restart", 30*time.Second, func() bool { return gatewayHealth(t).goodSince(restarted) })
			equal(t, "the probe of mock-chat-1", probe(t, first), "passed")
			refuse()
			if h := gatewayHealth(t); !h.Drain.On || h.Drain.Since == nil {
				t.Errorf("drain mode ended by itself: %+v", h.Drain)
			}
			drain(t, false)
			var next reply
			waitFor(t, "the end of drain mode", 3*time.Second, func() bool { // the edge remembers the setting for a second
				var err error
				if next, err = send(chat(mockupstream.Directive{Usage: usage(1000, 500)}, nil)); err != nil {
					t.Fatal(err)
				}
				return next.status != http.StatusServiceUnavailable
			})
			equal(t, "charge of the first request afterwards", ended(t, next.id(), inline), normal)

			s.complete(seconds)
			equal(t, "charge of the stream", ended(t, s.id(), inline), normal)
			equal(t, "wallet", theWallet(t), wallet{before.Balance - 2*normal, before.Reserved})
			equal(t, "requests that failed", one[string](t, env.db, `SELECT coalesce(string_agg(concat_ws(' ', id, status, outcome), ', '), '')
				FROM inference_requests WHERE started_at >= $1 AND (status, outcome) IS DISTINCT FROM ('settled', 'success')`, began), "")
			seen[name] = object{"refused_requests": refusals, "stream_micros": normal}
		})
	}

	round("wait for quiet", 22, func(t *testing.T, s *reading, done <-chan struct{}) {
		since := gatewayHealth(t).Drain.Since
		if since == nil {
			t.Fatal("drain mode is not on")
		}
		// Quiet needs 15 seconds after the change, and the end of the stream, which comes later.
		late := false
		waitFor(t, "quiet", 60*time.Second, func() bool {
			h := gatewayHealth(t).Drain
			if time.Since(*since) > 16*time.Second && h.OpenRequests == 1 && !h.Quiet {
				late = true
			}
			return h.Quiet
		})
		equal(t, "the request when all is quiet", one[string](t, env.db, "SELECT status FROM inference_requests WHERE id = $1", s.id()), "settled")
		if !late {
			t.Error("the stream did not outlast the time that quiet needs, so the case shows nothing")
		}
		<-done
		restartGateway(t) // the tracked configuration, without mock-chat-2
	})
	t.Run("the drift check", func(t *testing.T) {
		want := secondModel + " route_refused " + route
		waitFor(t, "the failed check", 20*time.Second, func() bool { return gatewayHealth(t).failures() == want })
		equal(t, "the route", one[string](t, env.db, "SELECT concat_ws(' ', status, last_probe_status, last_probe_error) FROM model_routes WHERE id = $1", route), "active failed route_refused")
		waitFor(t, "the alert", 20*time.Second, func() bool {
			logs, err := env.compose("logs", "--no-color", "--no-log-prefix", "core")
			if err != nil {
				t.Fatal(err)
			}
			for line := range strings.Lines(logs) {
				if strings.Contains(line, `"event":"route_failed"`) && strings.Contains(line, route) && strings.Contains(line, `"failure":"route_refused"`) {
					return true
				}
			}
			return false
		})
		equal(t, "a probe of the same route", probe(t, route), "failed route_refused")
	})
	round("stop during the stream", 20, func(t *testing.T, s *reading, done <-chan struct{}) {
		equal(t, "the stream before the restart", one[string](t, env.db, "SELECT status FROM inference_requests WHERE id = $1", s.id()), "in_flight")
		restartGateway(t, secondModel) // the configuration before the change comes back
		<-done
	})
	equal(t, "the probe of mock-chat-2", probe(t, route), "passed")
	waitFor(t, "a good drift check", 20*time.Second, func() bool { return gatewayHealth(t).failures() == "" })

	theStaff(t).must(t, "PATCH", "/routes/"+route, object{"status": "disabled"}, http.StatusOK, "") // the other tests need only one
	reconciled(t)
	observe(t, seen)
}

// Exit criterion 10: core-admin, which has no way to the gateway, takes the request for a probe, and
// core-worker makes the call. scripts/check-dev-stack.sh shows which of the two can reach the gateway.
func TestProbeInTheSplitProcesses(t *testing.T) {
	staff := theStaff(t)
	route := idOf(t, "model_routes WHERE model_id = (SELECT id FROM models WHERE slug = 'mock-chat-1')")
	split := func(args ...string) string {
		t.Helper()
		out, err := env.compose(append([]string{"--profile", "split"}, args...)...)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	t.Cleanup(func() {
		docker(t, "rm", "--force", env.adminRelay())
		split("stop", "core-admin", "core-worker")
		start(t, "core")
	})
	docker(t, "stop", env.container("core"))
	split("up", "--detach", "--no-deps", "--wait", "core-admin", "core-worker")
	docker(t, "create", "--name", env.adminRelay(), "--publish", "127.0.0.1::8082", env.project+"-mock-upstream", "forward", ":8082=core-admin:8082")
	docker(t, "network", "connect", env.project+"_app-net", env.adminRelay())
	docker(t, "start", env.adminRelay())
	staff.base = "http://" + docker(t, "port", env.adminRelay(), "8082") + "/admin/v1"
	waitFor(t, "core-admin behind the relay", 20*time.Second, func() bool {
		a, err := staff.ask("GET", "/routes/"+route, nil)
		return err == nil && a.status == http.StatusOK
	})

	began := one[time.Time](t, env.db, "SELECT now()")
	equal(t, "the probe", probe(t, route), "passed")
	attempt := one[string](t, env.db, "SELECT string_agg(attempt_id::text, ' ') FROM route_probes WHERE route_id = $1 AND created_at > $2", route, began)
	tried := func(service string) (lines int) {
		for line := range strings.Lines(split("logs", "--no-color", "--no-log-prefix", service)) {
			if strings.Contains(line, `"msg":"route tried"`) && strings.Contains(line, `"attempt_id":"`+attempt+`"`) && strings.Contains(line, `"purpose":"probe"`) {
				lines++
			}
		}
		return lines
	}
	equal(t, "calls of core-worker", tried("core-worker"), 1)
	equal(t, "calls of core-admin", tried("core-admin"), 0)
	// The record of the gateway carries the mark, and Core has neither a request nor a charge for it.
	waitFor(t, "the record of the gateway", 20*time.Second, func() bool {
		return one[int64](t, env.gateway, `SELECT count(*) FROM logs WHERE id = $1 AND status = 'success' AND metadata ~ '"purpose": ?"probe"'`, attempt) == 1
	})
	equal(t, "requests of Core", one[int64](t, env.db, "SELECT count(*) FROM inference_requests WHERE attempt_id = $1 OR started_at > $2", attempt, began), 0)
	equal(t, "who asked", one[string](t, env.db, `SELECT string_agg(actor_type, ' ') FROM audit_logs WHERE action = 'model_route.probe_requested' AND target_id = $1 AND created_at > $2`, route, began), "staff")
	observe(t, object{"attempt_id": attempt})
}
