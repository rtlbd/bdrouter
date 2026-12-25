//go:build integration

package gatewaywatch

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/rtlbd/bdrouter/apps/core/internal/aigateway"
	"github.com/rtlbd/bdrouter/apps/core/internal/catalog"
	"github.com/rtlbd/bdrouter/apps/core/internal/catalog/catalogtest"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/database"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
	"github.com/rtlbd/bdrouter/apps/core/migrations/migrationstest"
)

var (
	refused  = &aigateway.Error{FaultDomain: aigateway.FaultPolicy, Reason: aigateway.ReasonRouteRefused, UpstreamStatus: 403}
	away     = &aigateway.Error{FaultDomain: aigateway.FaultGateway, Reason: aigateway.ReasonUnreachable}
	uncapped = &aigateway.Error{FaultDomain: aigateway.FaultGateway, Reason: aigateway.ReasonCapNotEnforced}
)

// fakeGateway answers as the test decides. Without a decision everything is fine.
type fakeGateway struct {
	mu            sync.Mutex
	report        aigateway.HealthReport
	failures      map[string]error                       // of a call, by the model of the provider
	during        func(context.Context, aigateway.Route) // runs while a call runs
	differences   []string
	configuration error
	dropped       int64
	droppedErr    error
	records       []aigateway.PlatformCall
	recordsErr    error

	calls       []aigateway.ChatRequest
	inspections int
	listed      []aigateway.Purpose
	window      time.Duration
}

// called returns the models that were called since the last question.
func (g *fakeGateway) called() (models []string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, c := range g.calls {
		models = append(models, c.Route.Model)
	}
	g.calls = nil
	return models
}

func (g *fakeGateway) Chat(ctx context.Context, r aigateway.ChatRequest) (aigateway.ChatResponse, error) {
	g.mu.Lock()
	g.calls = append(g.calls, r)
	during, err := g.during, g.failures[r.Route.Model]
	g.mu.Unlock()
	if during != nil {
		during(ctx, r.Route)
	}
	if ctx.Err() != nil {
		err = &aigateway.Error{FaultDomain: aigateway.FaultGateway, Reason: aigateway.ReasonOutcomeUnknown}
	}
	if err != nil {
		return aigateway.ChatResponse{}, err
	}
	response := good()
	response.Served = aigateway.ServedRoute{Provider: r.Route.Provider, Model: r.Route.Model}
	return response, nil
}

func (g *fakeGateway) Inspect(ctx context.Context) aigateway.HealthReport {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.inspections++
	if ctx.Err() != nil {
		return aigateway.HealthReport{Liveness: "unreachable"}
	}
	return g.report
}

func (g *fakeGateway) CheckConfiguration(context.Context) ([]string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.differences, g.configuration
}

func (g *fakeGateway) EvidenceHealth(context.Context) (aigateway.EvidenceHealth, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return aigateway.EvidenceHealth{DroppedRecords: g.dropped}, g.droppedErr
}

func (g *fakeGateway) ListEvidence(_ context.Context, from, to time.Time, purposes []aigateway.Purpose) ([]aigateway.PlatformCall, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.listed, g.window = purposes, to.Sub(from)
	return g.records, g.recordsErr
}

// fixture is a database, the service with the role of the worker, and the gateway.
type fixture struct {
	*testing.T
	owner, edge, staff, worker *pgxpool.Pool
	gateway                    *fakeGateway
	service                    *Service
	registry                   *prometheus.Registry
	log                        *recorder
	person                     uuid.UUID // a staff user
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	roles := migrationstest.New(t)
	open := func(as config.Database) *pgxpool.Pool {
		pool, err := database.OpenPool(t.Context(), as)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(pool.Close)
		return pool
	}
	f := &fixture{
		T: t, owner: open(roles.Owner), edge: open(roles.App), staff: open(roles.Staff), worker: open(roles.Worker),
		gateway: &fakeGateway{report: aigateway.HealthReport{Canaries: map[string]string{"managed-default": ""}}, failures: map[string]error{}},
		person:  ids.New(),
	}
	f.service, f.registry, f.log = f.newService()
	f.exec("INSERT INTO staff_users (id, email, password_hash, role, status) VALUES ($1, 'dev-only-watch@example.invalid', '!', 'owner', 'active')", f.person)
	return f
}

func (f *fixture) newService() (*Service, *prometheus.Registry, *recorder) {
	registry, log := prometheus.NewRegistry(), &recorder{}
	soon := 50 * time.Millisecond
	intervals := config.Intervals{RouteProbe: soon, DriftCheck: soon, GatewayCheck: soon, SpendCheck: soon}
	return New(f.worker, f.gateway, intervals, slog.New(slog.NewJSONHandler(log, nil)), registry), registry, log
}

func (f *fixture) exec(sql string, args ...any) {
	f.Helper()
	if _, err := f.owner.Exec(f.Context(), sql, args...); err != nil {
		f.Fatal(err)
	}
}

func (f *fixture) expect(want, sql string, args ...any) {
	f.Helper()
	var got string
	if err := f.owner.QueryRow(f.Context(), "SELECT coalesce(("+sql+")::text, 'null')", args...).Scan(&got); err != nil {
		f.Fatal(err)
	}
	if got != want {
		f.Errorf("got  %s\nwant %s\nfor  %s", got, want, sql)
	}
}

func (f *fixture) model(slug string) catalogtest.Model {
	f.Helper()
	return catalogtest.Servable(f, f.owner, slug, catalog.Capabilities{Streaming: true})
}

// request asks for a probe as the Admin API does.
func (f *fixture) request(m catalogtest.Model) uuid.UUID {
	f.Helper()
	id := ids.New()
	if _, err := f.staff.Exec(f.Context(), "INSERT INTO route_probes (id, route_id, requested_by) VALUES ($1, $2, $3)", id, m.RouteID, f.person); err != nil {
		f.Fatal(err)
	}
	return id
}

// unprobed forgets when the route was probed, so that a new result can be told from an old one.
func (f *fixture) unprobed(m catalogtest.Model) {
	f.Helper()
	f.exec("UPDATE model_routes SET status = 'disabled' WHERE id = $1", m.RouteID)
	f.exec("UPDATE model_routes SET last_probe_at = NULL, last_probe_status = NULL, last_probe_error = NULL WHERE id = $1", m.RouteID)
}

func (f *fixture) run(round func(context.Context) error) {
	f.Helper()
	if err := round(f.Context()); err != nil {
		f.Error(err)
	}
}

// wantAlerts compares the events since the last call, and returns their lines.
func (f *fixture) wantAlerts(want ...string) []map[string]any {
	f.Helper()
	lines := f.log.take("gateway alert")
	var got []string
	for _, line := range lines {
		got = append(got, line["event"].(string))
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		f.Errorf("alerts %q, want %q", got, want)
	}
	return lines
}

func (f *fixture) drain(on bool) {
	f.Helper()
	f.exec("UPDATE system_settings SET value = to_jsonb($1::boolean) WHERE key = 'inference_drain'", on)
	time.Sleep(1100 * time.Millisecond) // the service remembers the setting for a second
}

const (
	routeState = "SELECT concat_ws(' ', status, coalesce(last_probe_status, 'never'), last_probe_error) FROM model_routes WHERE id = $1"
	probeState = "SELECT concat_ws(' ', status, error) FROM route_probes WHERE id = $1"
	capState   = "SELECT cap_verified FROM provider_models WHERE id = $1"
	noTraces   = `SELECT (SELECT count(*) FROM inference_requests) + (SELECT count(*) FROM usage_records) +
	                     (SELECT count(*) FROM wallet_reservations) + (SELECT count(*) FROM outbox_events)`
	observed = "SELECT string_agg(concat_ws(' ', part, nullif(subject, ''), status, reason, nullif(detail, '{}')), ', ' ORDER BY part) FROM gateway_observations"
)

// The four jobs of a stopped database report it, go on and end with the process.
func TestTheJobsOutliveTheDatabase(t *testing.T) {
	f := newFixture(t)
	broken, err := pgxpool.New(t.Context(), "postgres://nobody@127.0.0.1:1/none?connect_timeout=1")
	if err != nil {
		t.Fatal(err)
	}
	defer broken.Close()
	log := &recorder{}
	service := New(broken, f.gateway, f.service.intervals, slog.New(slog.NewJSONHandler(log, nil)), prometheus.NewRegistry())
	stop := start(t, service)
	eventually(t, func() bool { return strings.Count(log.all(), "check_failed") == 4 })
	time.Sleep(200 * time.Millisecond) // more rounds
	stop()
	failed := map[any]int{}
	for _, line := range log.take("gateway alert") {
		failed[line["job"]]++
	}
	if len(failed) != 4 || failed["probes"] != 1 || failed["drift"] != 1 || failed["health"] != 1 || failed["spend"] != 1 {
		t.Errorf("got %v, want one alert for each job", failed)
	}
}

// start runs the service. The returned function stops it as the process does and waits for the end.
func start(t *testing.T, s *Service) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	ended := make(chan error, 1)
	go func() { ended <- s.Run(ctx) }()
	t.Cleanup(cancel)
	return func() {
		t.Helper()
		cancel()
		select {
		case err := <-ended:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(10 * time.Second): // jobGrace is 15 s
			t.Fatal("the jobs did not stop")
		}
	}
}

func eventually(t *testing.T, done func() bool) {
	t.Helper()
	for range 500 {
		if done() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal(errors.New("it did not happen within 10 s"))
}
