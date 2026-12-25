//go:build e2e

package e2e

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	mockupstream "github.com/rtlbd/bdrouter/tests/mock-upstream"
)

// Exit criterion 3 of Phase 2 (docs/DEVELOPMENT_ROADMAP.md section 5.1): a part of the platform
// fails at a known moment of a request, and the request still ends in exactly one of capture,
// release and deferred settlement.

// gates makes Core stop at a step when a test closes the gate of that step: a trigger waits
// for a lock that the test holds. An open gate costs nothing. The gates exist on the
// throwaway database only.
const gates = `
CREATE FUNCTION e2e_gate() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE step text;
BEGIN
    IF TG_TABLE_NAME = 'outbox_events' THEN
        step := 'last statement';
    ELSIF TG_OP = 'INSERT' THEN
        step := 'reserve';
    ELSIF NEW.status = OLD.status THEN
        RETURN NEW;
    ELSIF TG_TABLE_NAME = 'wallet_reservations' THEN
        step := NEW.closed_by || ' ' || NEW.status;
    ELSE
        step := NEW.status;
    END IF;
    PERFORM pg_advisory_xact_lock_shared(4242, hashtext(step));
    RETURN NEW;
END $$;
CREATE TRIGGER e2e_gate BEFORE INSERT OR UPDATE ON wallet_reservations FOR EACH ROW EXECUTE FUNCTION e2e_gate();
CREATE TRIGGER e2e_gate BEFORE UPDATE ON inference_requests FOR EACH ROW EXECUTE FUNCTION e2e_gate();
CREATE TRIGGER e2e_gate BEFORE INSERT ON outbox_events FOR EACH ROW EXECUTE FUNCTION e2e_gate();`

// The steps with a gate.
const (
	atReserve       = "reserve"   // the hold is not stored yet
	atStart         = "in_flight" // the hold is stored, the call has not begun
	atCapture       = "inline captured"
	atRelease       = "inline released"
	atDefer         = "settling"
	atLastStatement = "last statement" // of a transaction that closes a request; only its commit follows
	atWorkerCapture = "worker captured"
	atExpiry        = "sweeper expired"
)

// gate is a closed gate.
type gate struct {
	t    *testing.T
	conn *pgx.Conn
}

func closeGate(t *testing.T, step string) *gate {
	t.Helper()
	conn, err := pgx.ConnectConfig(t.Context(), env.owner.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	g := &gate{t, conn}
	t.Cleanup(g.open)
	if _, err := conn.Exec(t.Context(), "SELECT pg_advisory_lock(4242, hashtext($1))", step); err != nil {
		t.Fatal(err)
	}
	return g
}

const atTheGate = "FROM pg_locks WHERE locktype = 'advisory' AND classid = 4242 AND NOT granted"

// reached waits until Core stands at the gate.
func (g *gate) reached() {
	g.t.Helper()
	waitFor(g.t, "Core at the gate", 20*time.Second, func() bool { return one[int64](g.t, env.db, "SELECT count(*) "+atTheGate) > 0 })
}

// open lets everybody pass.
func (g *gate) open() { _ = g.conn.Close(context.Background()) }

// killCore kills Core with SIGKILL while it stands at the gate, and with it the statement that
// waits there. PostgreSQL notices a lost client only when a statement ends.
func (g *gate) killCore() {
	g.t.Helper()
	g.reached()
	docker(g.t, "kill", env.container("core"))
	if _, err := env.worker.Exec(g.t.Context(), "SELECT pg_terminate_backend(pid) "+atTheGate); err != nil {
		g.t.Fatal(err)
	}
	waitFor(g.t, "the end of the statement", 10*time.Second, func() bool { return one[int64](g.t, env.db, "SELECT count(*) "+atTheGate) == 0 })
	g.open()
}

func (s *stack) container(service string) string { return s.project + "-" + service + "-1" }

func docker(t *testing.T, args ...string) string {
	t.Helper()
	out, err := env.run("docker", args...)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// start starts a stopped service and waits until it is healthy.
func start(t *testing.T, service string) {
	t.Helper()
	name := env.container(service)
	docker(t, "start", name)
	waitFor(t, service, 90*time.Second, func() bool { return docker(t, "inspect", "--format", "{{.State.Health.Status}}", name) == "healthy" })
	switch service {
	case "core":
		if err := env.findCore(); err != nil {
			t.Fatal(err)
		}
	case "postgres":
		waitFor(t, "connections to PostgreSQL", 20*time.Second, func() bool {
			return errors.Join(env.db.Ping(t.Context()), env.owner.Ping(t.Context()), env.worker.Ping(t.Context()), env.gateway.Ping(t.Context())) == nil
		})
	}
}

// heal starts what a failed test has left stopped, so that the next one has a complete stack.
func heal(t *testing.T) {
	t.Helper()
	for _, service := range []string{"postgres", "valkey", "bifrost", "core"} {
		if docker(t, "inspect", "--format", "{{.State.Running}}", env.container(service)) != "true" {
			start(t, service)
		}
	}
}

// going is a request that runs in the background.
type going struct {
	t    *testing.T
	id   string // the request row, once it is known
	done chan struct{}
	r    reply
	err  error
}

func begin(t *testing.T, body object) *going {
	g := &going{t: t, done: make(chan struct{})}
	go func() {
		defer close(g.done)
		g.r, g.err = send(body)
	}()
	return g
}

// open waits for the row of the request, which is the only open one, in the given status.
func (g *going) open(status string) *going {
	g.t.Helper()
	waitFor(g.t, "a request that is "+status, 20*time.Second, func() bool {
		g.id = one[string](g.t, env.db, "SELECT coalesce(max(id::text), '') FROM inference_requests WHERE status = $1", status)
		return g.id != ""
	})
	return g
}

// answer waits for the answer.
func (g *going) answer(status int, code string) reply {
	g.t.Helper()
	<-g.done
	if g.err != nil || g.r.status != status || g.r.errorCode() != code {
		g.t.Errorf("got %d %s %v, want %d %s", g.r.status, g.r.body, g.err, status, code)
	}
	return g.r
}

// cut waits for the end of the connection, which came without an answer.
func (g *going) cut() {
	g.t.Helper()
	<-g.done
	if g.err == nil {
		g.t.Errorf("got an answer from a killed process: %d %s", g.r.status, g.r.body)
	}
}

func atProvider(t *testing.T, id string) {
	t.Helper()
	waitFor(t, "the request at the provider", 20*time.Second, func() bool { return upstream(t, id) == 1 })
}

// Time passes for one request. The lease belongs to a process that is dead, or cut off.
func lapse(t *testing.T, id string) {
	t.Helper()
	act(t, "UPDATE wallet_reservations SET lease_until = now() WHERE request_id = $1 AND status = 'held'", id)
}

func graceOver(t *testing.T, id string) {
	t.Helper()
	act(t, "UPDATE inference_requests SET evidence_until = now() WHERE id = $1", id)
}

// expire lets the hold end in two seconds.
func expire(t *testing.T, id string) {
	t.Helper()
	act(t, "UPDATE wallet_reservations SET lease_until = now(), expires_at = now() + interval '2 seconds' WHERE request_id = $1 AND status = 'held'", id)
}

// expiredInTime checks invariant I5 by the clock: one interval of the sweeper, and two seconds
// for its last look at the evidence.
func expiredInTime(t *testing.T, id string) {
	t.Helper()
	late := one[float64](t, env.db, "SELECT extract(epoch FROM closed_at - expires_at)::float8 FROM wallet_reservations WHERE request_id = $1", id)
	if limit := (jobInterval + 2*time.Second).Seconds(); late < 0 || late > limit {
		t.Errorf("the hold ended %.1f s after its expiry, want at most %.1f s", late, limit)
	}
}

// requestLimit sets the longest call and restarts Core, which would read it 30 s later.
func requestLimit(t *testing.T, seconds int) {
	t.Helper()
	act(t, "UPDATE system_settings SET value = to_jsonb($1::int) WHERE key = 'max_request_duration'", seconds)
	docker(t, "stop", env.container("core"))
	start(t, "core")
}

// The ends of a request, as stateOf gives them.
const (
	inline        = "settled success captured inline provider_reported"
	fromEvidence  = "settled success captured worker gateway_reported"
	uncharged     = "released_after_platform_fault"
	expired       = "released abandoned expired sweeper hold_expired"
	neverSent     = "released platform_error released worker"
	providerFault = "released upstream_error released worker " + uncharged
)

func delayed(id string, first time.Duration) mockupstream.Directive {
	ms := int(first.Milliseconds())
	return mockupstream.Directive{ID: id, Usage: usage(1000, 500), FirstByteDelayMS: &ms}
}

func TestFaults(t *testing.T) {
	act(t, gates)
	small := object{"max_tokens": 600}
	normal := expectedCharge(1000, 500)
	seen := map[string]string{}

	// scenario runs one fault. It gets an id for its directive and returns its request, or "" when
	// none may exist. The money must have moved by exactly the charge.
	scenario := func(name string, charge int64, run func(t *testing.T, mock string) string) {
		t.Run(name, func(t *testing.T) {
			t.Cleanup(func() { heal(t) })
			before := theWallet(t)
			began := time.Now()
			id := run(t, "fault-"+strings.ReplaceAll(name, " ", "-"))
			equal(t, "wallet", theWallet(t), wallet{before.Balance - charge, before.Reserved})
			reconciled(t)
			state := "no trace"
			if id != "" {
				state = one[string](t, env.db, stateOf, id)
			}
			seen[name] = fmt.Sprintf("%s, charge %d, %.1f s", state, charge, time.Since(began).Seconds())
		})
	}
	// lost leaves a request that is marked as dispatched and that no provider has seen.
	lost := func(t *testing.T, mock string) string {
		t.Helper()
		g := closeGate(t, atStart)
		r := begin(t, chat(delayed(mock, 0), small)).open("reserved")
		g.reached()
		docker(t, "kill", env.container("core"))
		g.open() // the statement was sent before the process died, and PostgreSQL completes it
		r.cut()
		r.open("in_flight")
		start(t, "core")
		return r.id
	}

	// --- Core is killed ---------------------------------------------------------

	scenario("Core killed before the hold is stored", 0, func(t *testing.T, mock string) string {
		requests := one[int64](t, env.db, "SELECT count(*) FROM inference_requests")
		g := closeGate(t, atReserve)
		r := begin(t, chat(delayed(mock, 0), small))
		g.killCore()
		r.cut()
		start(t, "core")
		equal(t, "requests", one[int64](t, env.db, "SELECT count(*) FROM inference_requests"), requests)
		equal(t, "upstream requests", upstream(t, mock), 0)
		return ""
	})
	scenario("Core killed before the call begins", 0, func(t *testing.T, mock string) string {
		g := closeGate(t, atStart)
		r := begin(t, chat(delayed(mock, 0), small)).open("reserved")
		g.killCore()
		r.cut()
		start(t, "core")
		equal(t, "a live lease", one[string](t, env.db, "SELECT status FROM wallet_reservations WHERE request_id = $1", r.id), "held")
		lapse(t, r.id)
		ended(t, r.id, neverSent)
		equal(t, "upstream requests", upstream(t, mock), 0)
		return r.id
	})
	scenario("Core killed between the mark and the call", 0, func(t *testing.T, mock string) string {
		id := lost(t, mock)
		lapse(t, id)
		time.Sleep(3 * jobInterval) // the worker finds no evidence, and that says nothing
		equal(t, "request", one[string](t, env.db, "SELECT status FROM inference_requests WHERE id = $1", id), "in_flight")
		expire(t, id)
		ended(t, id, expired)
		expiredInTime(t, id)
		equal(t, "upstream requests", upstream(t, mock), 0)
		return id
	})
	scenario("Core killed while the model works", 0, func(t *testing.T, mock string) string {
		r := begin(t, chat(delayed(mock, 5*time.Second), small)).open("in_flight")
		atProvider(t, mock)
		docker(t, "kill", env.container("core"))
		r.cut()
		start(t, "core")
		lapse(t, r.id)
		ended(t, r.id, providerFault)
		return r.id
	})
	scenario("Core killed in the middle of a stream", 0, func(t *testing.T, mock string) string {
		delay := 1000
		s := stream(t, t.Context(), chat(mockupstream.Directive{ID: mock, ChunkDelayMS: &delay}, small))
		s.next() // the answer has begun
		docker(t, "kill", env.container("core"))
		s.rest()
		start(t, "core")
		lapse(t, s.id())
		// The gateway estimates what the provider bills. An estimate is never charged after a crash.
		ended(t, s.id(), "released upstream_error released worker gateway_estimated "+uncharged)
		return s.id()
	})
	scenario("Core killed before the capture", normal, func(t *testing.T, mock string) string {
		g := closeGate(t, atCapture)
		r := begin(t, chat(delayed(mock, 0), small)).open("in_flight")
		g.killCore()
		r.cut()
		start(t, "core")
		lapse(t, r.id)
		ended(t, r.id, fromEvidence)
		return r.id
	})
	scenario("Core killed before the commit of the capture", normal, func(t *testing.T, mock string) string {
		g := closeGate(t, atLastStatement)
		r := begin(t, chat(delayed(mock, 0), small)).open("in_flight")
		g.killCore()
		r.cut()
		start(t, "core")
		lapse(t, r.id)
		ended(t, r.id, fromEvidence)
		return r.id
	})
	scenario("Core killed after the capture", normal, func(t *testing.T, mock string) string {
		r := post(t, chat(delayed(mock, 0), small), http.StatusOK)
		docker(t, "kill", env.container("core"))
		start(t, "core")
		time.Sleep(3 * jobInterval)
		ended(t, r.id(), inline)
		return r.id()
	})
	scenario("Core killed before the release", 0, func(t *testing.T, mock string) string {
		g := closeGate(t, atRelease)
		r := begin(t, chat(mockupstream.Directive{ID: mock, Status: http.StatusBadRequest}, small)).open("in_flight")
		g.killCore()
		r.cut()
		start(t, "core")
		lapse(t, r.id)
		ended(t, r.id, providerFault)
		return r.id
	})
	scenario("Core killed before a request is parked", 0, func(t *testing.T, mock string) string {
		g := closeGate(t, atDefer)
		r := begin(t, chat(mockupstream.Directive{ID: mock, Scenario: mockupstream.MissingUsage}, small)).open("in_flight")
		g.killCore()
		r.cut()
		start(t, "core")
		lapse(t, r.id)
		// The same answer is charged by an estimate when Core survives. The crash has left no
		// permission for that.
		ended(t, r.id, "released success released worker "+uncharged)
		return r.id
	})
	t.Run("the worker killed while it captures", func(t *testing.T) {
		t.Cleanup(func() { heal(t) })
		before := theWallet(t)
		g := closeGate(t, atWorkerCapture)
		r := post(t, chat(mockupstream.Directive{ID: "fault-worker", Scenario: mockupstream.MissingUsage}, small), http.StatusOK)
		g.killCore()
		equal(t, "request", one[string](t, env.db, "SELECT status FROM inference_requests WHERE id = $1", r.id()), "settling")
		start(t, "core")
		charge := ended(t, r.id(), "settled success captured worker core_estimate")
		if hold := heldFor(t, r.id()); charge <= 0 || charge > hold {
			t.Errorf("charged %d of a hold of %d", charge, hold)
		}
		equal(t, "wallet", theWallet(t), wallet{before.Balance - charge, before.Reserved})
		reconciled(t)
		seen["the worker killed while it captures"] = fmt.Sprintf("charge %d", charge)
	})
	scenario("the sweeper killed while it expires a hold", 0, func(t *testing.T, mock string) string {
		id := lost(t, mock)
		g := closeGate(t, atExpiry)
		expire(t, id)
		g.killCore()
		equal(t, "hold", one[string](t, env.db, "SELECT status FROM wallet_reservations WHERE request_id = $1", id), "held")
		start(t, "core")
		ended(t, id, expired)
		return id
	})
	scenario("Core stopped in order", normal, func(t *testing.T, mock string) string {
		r := begin(t, chat(delayed(mock, 3*time.Second), small)).open("in_flight")
		atProvider(t, mock)
		docker(t, "stop", env.container("core"))
		equal(t, "exit code", docker(t, "inspect", "--format", "{{.State.ExitCode}}", env.container("core")), "0")
		r.answer(http.StatusOK, "")
		ended(t, r.id, inline)
		start(t, "core")
		return r.id
	})
	scenario("the hold ends while the model works", normal, func(t *testing.T, mock string) string {
		r := begin(t, chat(delayed(mock, 7*time.Second), small)).open("in_flight")
		atProvider(t, mock)
		expire(t, r.id)
		ended(t, r.id, expired)
		expiredInTime(t, r.id)
		r.answer(http.StatusOK, "")
		// The serving process finds its hold gone. The evidence brings the charge back.
		ended(t, r.id, fromEvidence+" hold_expired late_capture")
		return r.id
	})

	// --- PostgreSQL is away -----------------------------------------------------

	scenario("PostgreSQL away for a moment", normal, func(t *testing.T, mock string) string {
		r := begin(t, chat(delayed(mock, 1500*time.Millisecond), small)).open("in_flight")
		atProvider(t, mock)
		docker(t, "kill", env.container("postgres"))
		time.Sleep(3 * time.Second) // the answer arrives meanwhile
		start(t, "postgres")
		r.answer(http.StatusOK, "")
		ended(t, r.id, inline)
		return r.id
	})
	scenario("PostgreSQL away for longer than Core tries", normal, func(t *testing.T, mock string) string {
		// Only Core loses it, so the gateway keeps its record of the call.
		r := begin(t, chat(delayed(mock, 1500*time.Millisecond), small)).open("in_flight")
		atProvider(t, mock)
		docker(t, "network", "disconnect", env.project+"_db-net", env.container("core"))
		r.answer(http.StatusOK, "") // the customer gets what the model said
		docker(t, "network", "connect", env.project+"_db-net", env.container("core"))
		equal(t, "request", one[string](t, env.db, "SELECT status FROM inference_requests WHERE id = $1", r.id), "in_flight")
		lapse(t, r.id)
		ended(t, r.id, fromEvidence)
		return r.id
	})
	t.Run("PostgreSQL away for Core and the gateway", func(t *testing.T) {
		t.Cleanup(func() { heal(t) })
		before := theWallet(t)
		r := begin(t, chat(delayed("fault-postgres-both", 1500*time.Millisecond), small)).open("in_flight")
		atProvider(t, "fault-postgres-both")
		docker(t, "kill", env.container("postgres"))
		r.answer(http.StatusOK, "")
		start(t, "postgres")
		// Whether the gateway still has its record is its affair: with it the usage is charged,
		// and without it the hold ends.
		expire(t, r.id)
		charge := ended(t, r.id, fromEvidence, expired)
		if charge != 0 && charge != normal {
			t.Errorf("charged %d", charge)
		}
		equal(t, "wallet", theWallet(t), wallet{before.Balance - charge, before.Reserved})
		reconciled(t)
		seen["PostgreSQL away for Core and the gateway"] = one[string](t, env.db, stateOf, r.id) + fmt.Sprintf(", charge %d", charge)
	})

	// --- The gateway is away ----------------------------------------------------

	gatewayLost := func(t *testing.T, id string) {
		t.Helper()
		equal(t, "request", one[string](t, env.db, "SELECT concat_ws(' ', status, termination_cause, settle_rule) FROM inference_requests WHERE id = $1", id),
			"settling gateway_connection_lost provider_usage_only")
		start(t, "bifrost")
		time.Sleep(2 * jobInterval)
		equal(t, "hold", one[string](t, env.db, "SELECT status FROM wallet_reservations WHERE request_id = $1", id), "held") // no evidence yet
		graceOver(t, id)
		// What Core estimates is stored as a cost of the platform.
		ended(t, id, "released gateway_error released worker core_estimate "+uncharged)
	}
	scenario("the gateway killed while the model works", 0, func(t *testing.T, mock string) string {
		r := begin(t, chat(delayed(mock, 5*time.Second), small)).open("in_flight")
		atProvider(t, mock)
		docker(t, "kill", env.container("bifrost"))
		r.answer(http.StatusBadGateway, "upstream_error")
		gatewayLost(t, r.id)
		return r.id
	})
	scenario("the gateway killed in the middle of a stream", 0, func(t *testing.T, mock string) string {
		delay := 1000
		s := stream(t, t.Context(), chat(mockupstream.Directive{ID: mock, ChunkDelayMS: &delay}, small))
		s.next()
		docker(t, "kill", env.container("bifrost"))
		s.rest()
		s.failed("upstream_error")
		waitFor(t, "the parked request", 10*time.Second, func() bool {
			return one[string](t, env.db, "SELECT status FROM inference_requests WHERE id = $1", s.id()) == "settling"
		})
		gatewayLost(t, s.id())
		return s.id()
	})
	scenario("the gateway stopped in order", normal, func(t *testing.T, mock string) string {
		r := begin(t, chat(delayed(mock, 3*time.Second), small)).open("in_flight")
		atProvider(t, mock)
		docker(t, "stop", env.container("bifrost"))
		r.answer(http.StatusOK, "")
		ended(t, r.id, inline)
		start(t, "bifrost")
		return r.id
	})
	scenario("the gateway away before the call", 0, func(t *testing.T, mock string) string {
		docker(t, "stop", env.container("bifrost"))
		r := post(t, chat(delayed(mock, 0), small), http.StatusServiceUnavailable)
		ended(t, r.id(), "released gateway_error released inline")
		start(t, "bifrost")
		equal(t, "upstream requests", upstream(t, mock), 0)
		return r.id()
	})

	// --- Valkey is absent -------------------------------------------------------

	scenario("Valkey absent", 2*normal, func(t *testing.T, mock string) string {
		docker(t, "stop", env.container("valkey"))
		docker(t, "kill", env.container("core"))
		start(t, "core") // it becomes ready without Valkey as well
		s := stream(t, t.Context(), chat(delayed(mock+"-stream", 0), small))
		s.rest()
		ended(t, s.id(), inline)
		r := post(t, chat(delayed(mock, 0), small), http.StatusOK)
		ended(t, r.id(), inline)
		return r.id()
	})

	// --- Core's own limit -------------------------------------------------------

	t.Run("with a short request limit", func(t *testing.T) {
		requestLimit(t, 2)
		defer requestLimit(t, 300)
		slow := 1500
		scenario := func(name string, run func(t *testing.T) string) {
			t.Run(name, func(t *testing.T) {
				before := theWallet(t)
				id := run(t)
				equal(t, "cause", one[string](t, env.db, "SELECT coalesce(termination_cause, '') FROM inference_requests WHERE id = $1", id), "core_backstop_timeout")
				equal(t, "wallet", theWallet(t), before)
				reconciled(t)
				seen[name] = one[string](t, env.db, stateOf, id)
			})
		}
		scenario("no answer in time", func(t *testing.T) string {
			r := begin(t, chat(delayed("fault-limit", 6*time.Second), small)).open("in_flight")
			r.answer(http.StatusGatewayTimeout, "upstream_timeout")
			ended(t, r.id, "released timeout released worker core_estimate "+uncharged)
			return r.id
		})
		scenario("a stream without end", func(t *testing.T) string {
			s := stream(t, t.Context(), chat(mockupstream.Directive{ID: "fault-limit-stream", ChunkDelayMS: &slow}, small))
			s.rest()
			s.failed("upstream_timeout")
			ended(t, s.id(), "released timeout released worker gateway_estimated "+uncharged)
			return s.id()
		})
		// Here nobody helps the clock: the lease of the dead process ends by itself, one minute
		// after the limit, and the worker finds the request.
		t.Run("a lease that lapses by itself", func(t *testing.T) {
			before := theWallet(t)
			g := closeGate(t, atCapture)
			r := begin(t, chat(delayed("fault-lease", 0), small)).open("in_flight")
			g.killCore()
			r.cut()
			start(t, "core")
			waitFor(t, "the end of the lease", 80*time.Second, func() bool {
				return one[bool](t, env.db, "SELECT lease_until < now() FROM wallet_reservations WHERE request_id = $1", r.id)
			})
			ended(t, r.id, fromEvidence)
			after := one[float64](t, env.db, `SELECT extract(epoch FROM h.closed_at - r.started_at)::float8
				FROM wallet_reservations h JOIN inference_requests r ON r.id = h.request_id WHERE r.id = $1`, r.id)
			if after < 62 || after > 75 {
				t.Errorf("closed after %.1f s, want the 62 s of the lease and a round of the worker", after)
			}
			equal(t, "wallet", theWallet(t), wallet{before.Balance - normal, before.Reserved})
			reconciled(t)
			seen["a lease that lapses by itself"] = fmt.Sprintf("%s after %.1f s", one[string](t, env.db, stateOf, r.id), after)
		})
	})

	nothingOpen(t)
	act(t, "DROP FUNCTION e2e_gate CASCADE")
	observe(t, seen)
}
