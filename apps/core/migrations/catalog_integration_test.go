//go:build integration

package migrations_test

import (
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/rtlbd/bdrouter/apps/core/internal/devseed"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/database/dbtest"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/migrate"
	"github.com/rtlbd/bdrouter/apps/core/migrations"
	"github.com/rtlbd/bdrouter/apps/core/migrations/migrationstest"
)

// The seed has one provider, one provider model, one model and one route, so these need no condition.
const (
	stopRoute  = "UPDATE model_routes SET status = 'disabled'"
	startRoute = "UPDATE model_routes SET status = 'active'"
	stopModel  = "UPDATE models SET status = 'disabled'"
	startModel = "UPDATE models SET status = 'active'"
	asStaff    = "SET LOCAL ROLE bdrouter_staff" // for the rest of the transaction
	verify     = "UPDATE provider_models SET cap_verified = true, usage_reliability = 'verified'"
	passed     = "UPDATE model_routes SET last_probe_at = now(), last_probe_status = 'passed', last_probe_error = NULL"
	failed     = "UPDATE model_routes SET last_probe_at = now(), last_probe_status = 'failed', last_probe_error = 'wrong_answer'"

	withdrawCap  = "SELECT withdraw_output_cap((SELECT id FROM provider_models), 'output_above_cap')"
	requestProbe = "INSERT INTO route_probes (id, route_id, requested_by) SELECT gen_random_uuid(), r.id, s.id FROM model_routes r, staff_users s LIMIT 1"
	claimProbe   = `UPDATE route_probes SET status = 'running', attempt_id = gen_random_uuid(), locked_until = now() + interval '1 minute'
	                 WHERE status = 'queued'`
	// The last probe that the worker has claimed.
	finishProbe = "SELECT finish_route_probe(id, attempt_id, now(), %s) FROM route_probes WHERE attempt_id IS NOT NULL ORDER BY created_at DESC LIMIT 1"
	checkRoute  = "SELECT record_route_check(id, clock_timestamp(), %s) FROM model_routes"

	catalogState = `SELECT concat_ws(' ', r.status, r.last_probe_status, r.last_probe_error, pm.cap_verified::text, pm.usage_reliability)
	                  FROM model_routes r JOIN provider_models pm ON pm.id = r.provider_model_id`
)

// blocked waits until the backend of a connection waits for a lock.
func blocked(t *testing.T, observer, conn *pgx.Conn) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if query[bool](t, observer, "SELECT EXISTS (SELECT FROM pg_locks WHERE pid = $1 AND NOT granted)", conn.PgConn().PID())[0] {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the statement does not wait")
		}
	}
}

// after returns what a query says when the statements have run, and takes them back.
func after(t *testing.T, conn *pgx.Conn, sql string, statements ...string) string {
	t.Helper()
	tx, err := conn.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	for _, statement := range statements {
		if _, err := tx.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	var got string
	if err := tx.QueryRow(t.Context(), sql).Scan(&got); err != nil {
		t.Fatal(err)
	}
	return got
}

// The rule stands in the database: every condition alone keeps a route from serving, and the message
// names all that are not met.
func TestARouteStartsOnlyWhenItIsFit(t *testing.T) {
	owner, _, _ := seeded(t)
	for _, c := range []struct {
		unmet  string
		change []string
	}{
		{"provider_disabled", []string{"UPDATE providers SET status = 'disabled'"}},
		{"provider_model_disabled", []string{"UPDATE provider_models SET status = 'disabled'"}},
		{"provider_model_disabled", []string{"UPDATE provider_models SET status = 'deprecated'"}},
		{"profile_disabled", []string{"UPDATE gateway_profiles SET status = 'disabled'"}},
		{"profile_disabled", []string{"UPDATE gateway_profiles SET purpose = 'byok'"}},
		{"modality_differs", []string{"UPDATE provider_models SET modality = 'embedding'", verify}},
		{"usage_not_verified", []string{"UPDATE provider_models SET usage_reliability = 'unverified'"}},
		{"cap_not_verified", []string{"UPDATE provider_models SET cap_verified = false"}},
		{"price_not_confirmed", []string{"UPDATE model_routes SET created_at = now()"}},
		{"route_not_probed", []string{"UPDATE model_routes SET last_probe_at = NULL, last_probe_status = NULL"}},
		{"probe_failed", []string{failed}},
		{"probe_outdated", []string{"UPDATE model_routes SET last_probe_at = now() - interval '1 hour'"}},
		{"provider_disabled, provider_model_disabled, usage_not_verified, cap_not_verified, route_not_probed", []string{
			"UPDATE provider_models SET status = 'disabled', cap_verified = false, usage_reliability = 'unverified'",
			"UPDATE model_routes SET last_probe_at = NULL, last_probe_status = NULL", "UPDATE providers SET status = 'disabled'"}},
	} {
		message := "the route is not activated: " + c.unmet + " (SQLSTATE"
		expect(t, owner, checkViolation, message, append(append([]string{stopRoute}, c.change...), asStaff, startRoute)...)
		// A probe result that comes with the activation counts for nothing.
		if c.unmet == "route_not_probed" || c.unmet == "probe_failed" {
			expect(t, owner, checkViolation, message, append(append([]string{stopRoute}, c.change...),
				"UPDATE model_routes SET status = 'active', last_probe_at = now(), last_probe_status = 'passed', last_probe_error = NULL")...)
		}
	}
	for _, change := range []string{"UPDATE model_routes SET last_probe_at = now() - interval '59 minutes'", passed} {
		expect(t, owner, "", "", stopRoute, change, asStaff, startRoute)
	}
	// A new route starts as disabled and always leads to the same place.
	const other = "INSERT INTO model_routes (id, model_id, provider_model_id, gateway_profile_id, status, last_probe_at, last_probe_status) " +
		"SELECT gen_random_uuid(), model_id, provider_model_id, gateway_profile_id, 'active', now(), 'passed' FROM model_routes"
	expect(t, owner, checkViolation, "a new route is disabled", stopRoute, other)
	for _, column := range []string{"model_id", "provider_model_id", "gateway_profile_id"} {
		expect(t, owner, checkViolation, "the target of a route does not change", "UPDATE model_routes SET "+column+" = gen_random_uuid()")
	}
}

// What customers pay may depend on the route: a price counts for the routes that existed when it was
// requested. Without two people, the first price is the one that counts.
func TestARouteNeedsAPriceThatWasApprovedForIt(t *testing.T) {
	owner, _, _ := seeded(t)
	expect(t, owner, "", "", `INSERT INTO staff_users (id, email, password_hash, role) VALUES (gen_random_uuid(), 'second@example.invalid', '!', 'owner')`)
	price := func(single bool) []string {
		decided := "(SELECT max(id::text)::uuid FROM staff_users)"
		if single {
			decided = "(SELECT min(id::text)::uuid FROM staff_users)"
		}
		return []string{
			"UPDATE model_price_versions SET effective_to = clock_timestamp() WHERE effective_to IS NULL",
			fmt.Sprintf(`INSERT INTO approval_requests (id, kind, subject_type, payload, reason, status, requested_by, decided_by, decided_at, single_operator, created_at)
			 SELECT gen_random_uuid(), 'price_change', 'model', '{}', 'test', 'approved', min(id::text)::uuid, %s, now(), %t, clock_timestamp() FROM staff_users`, decided, single),
			`INSERT INTO model_price_versions (id, model_id, pricing_mode, markup_bps, effective_from, approval_request_id, created_by)
			 SELECT gen_random_uuid(), m.id, 'cost_plus', 0, (SELECT max(effective_to) FROM model_price_versions), a.id, a.requested_by
			   FROM models m, approval_requests a ORDER BY a.created_at DESC LIMIT 1`,
		}
	}
	const unmet = "price_not_confirmed (SQLSTATE"
	expect(t, owner, "", "", stopRoute, "UPDATE model_routes SET created_at = now()", passed)
	expect(t, owner, checkViolation, unmet, startRoute)
	expect(t, owner, "", "", price(true)...)
	expect(t, owner, checkViolation, unmet, startRoute)
	expect(t, owner, "", "", price(false)...)
	expect(t, owner, "", "", startRoute)
	// A later price of one person takes nothing back.
	expect(t, owner, "", "", price(true)...)
	expect(t, owner, "", "", stopRoute, startRoute)
	// Without a price nothing is sold, and nothing has to be confirmed.
	expect(t, owner, "", "", "ALTER TABLE model_price_versions DISABLE TRIGGER USER", "DELETE FROM model_price_versions",
		"UPDATE model_routes SET created_at = clock_timestamp()", stopRoute, startRoute)
}

// A price that was requested before the provider price came at which it loses money has to be requested
// again. Otherwise one person who starts a route could sell below cost, and nobody would have agreed.
func TestARouteThatLosesNeedsItsPriceAgain(t *testing.T) {
	owner, _, _ := seeded(t)
	expect(t, owner, "", "", "UPDATE model_routes SET created_at = now() - interval '1 day'",
		`INSERT INTO staff_users (id, email, password_hash, role) VALUES (gen_random_uuid(), 'second@example.invalid', '!', 'owner')`)
	// version ends the open version of a table when the new one begins. All times count from now.
	version := func(table, kind, columns, values, requested, begins string) []string {
		id := ids.New().String()
		return []string{
			"UPDATE " + table + " SET effective_to = now() + interval '" + begins + "' WHERE effective_to IS NULL",
			`INSERT INTO approval_requests (id, kind, subject_type, payload, reason, status, requested_by, decided_by, decided_at, created_at)
			 SELECT '` + id + "', '" + kind + "', 'x', '{}', 'test', 'approved', min(id::text)::uuid, max(id::text)::uuid, now(), now() - interval '" + requested + "' FROM staff_users",
			"INSERT INTO " + table + " (id, effective_from, approval_request_id, created_by, " + columns + `)
			 SELECT id, now() + interval '` + begins + "', id, requested_by, " + values + " FROM approval_requests WHERE id = '" + id + "'",
		}
	}
	const amounts = "input_usd_per_mtok, output_usd_per_mtok, cached_read_usd_per_mtok, cached_write_usd_per_mtok, per_request_usd"
	cost := func(values, begins string) []string {
		return version("provider_price_versions", "price_change", "provider_model_id, source, "+amounts, "(SELECT id FROM provider_models), 'test', "+values, "0", begins)
	}
	list := func(values, requested, begins string) []string {
		return version("model_price_versions", "price_change", "model_id, pricing_mode, "+amounts, "(SELECT id FROM models), 'fixed', "+values, requested, begins)
	}
	markedUp := version("model_price_versions", "price_change", "model_id, pricing_mode, markup_bps", "(SELECT id FROM models), 'cost_plus', 0", "1 hour", "0")
	spread := func(bps int, begins string) []string {
		return version("fx_rates", "fx_change", "base_currency, quote_currency, source, mid_rate, spread_bps, rate",
			fmt.Sprintf("'USD', 'BDT', 'test', 100, %d, 100 + %[1]d * 0.01", bps), "0", begins)
	}
	good := list("2.5, 10, NULL, NULL, NULL", "1 hour", "0")
	const loses, serves = "{price_not_confirmed}", "{}"
	for name, c := range map[string]struct {
		want    string
		changes [][]string
	}{
		"the seed":                        {serves, nil},
		"the same as the cost":            {serves, [][]string{good, cost("2.5, 10, NULL, NULL, NULL", "0")}},
		"input":                           {loses, [][]string{good, cost("2.5000000001, 8, NULL, NULL, NULL", "0")}},
		"output":                          {loses, [][]string{good, cost("2, 10.0000000001, NULL, NULL, NULL", "0")}},
		"cached read":                     {loses, [][]string{good, cost("2, 8, 3, NULL, NULL", "0")}},
		"cached read, which costs input":  {loses, [][]string{list("2.5, 10, 1, NULL, NULL", "1 hour", "0"), cost("2, 8, NULL, NULL, NULL", "0")}},
		"cached write":                    {loses, [][]string{good, cost("2, 8, NULL, 3, NULL", "0")}},
		"cached write, which costs input": {loses, [][]string{list("2.5, 10, NULL, 1, NULL", "1 hour", "0"), cost("2, 8, NULL, NULL, NULL", "0")}},
		"a fee for each request":          {loses, [][]string{good, cost("2, 8, NULL, NULL, 0.05", "0")}},
		"a fee that customers pay":        {serves, [][]string{list("2.5, 10, NULL, NULL, 0.05", "1 hour", "0"), cost("2, 8, NULL, NULL, 0.05", "0")}},
		"input is free for customers":     {loses, [][]string{list("0, 10, NULL, NULL, NULL", "1 hour", "0"), cost("2, 8, NULL, NULL, NULL", "0")}},
		"free on both sides":              {serves, [][]string{list("0, 10, NULL, NULL, NULL", "1 hour", "0"), cost("0, 8, NULL, NULL, NULL", "0")}},
		"the spread covers it":            {serves, [][]string{spread(2000, "0"), good, cost("3, 8, NULL, NULL, NULL", "0")}},
		"the spread is too small":         {loses, [][]string{spread(1999, "0"), good, cost("3, 8, NULL, NULL, NULL", "0")}},
		"the spread ends tomorrow":        {loses, [][]string{spread(2000, "0"), spread(0, "1 day"), good, cost("3, 8, NULL, NULL, NULL", "0")}},
		"a planned cost":                  {loses, [][]string{good, cost("3, 8, NULL, NULL, NULL", "1 day")}},
		"a cost and a price that rise together": {serves, [][]string{good, list("4, 10, NULL, NULL, NULL", "1 hour", "1 day"),
			cost("3, 8, NULL, NULL, NULL", "1 day")}},
		"a cost that rises before the price": {loses, [][]string{good, list("4, 10, NULL, NULL, NULL", "1 hour", "2 days"),
			cost("3, 8, NULL, NULL, NULL", "1 day")}},
		"a planned cost that was withdrawn": {serves, [][]string{good, cost("3, 8, NULL, NULL, NULL", "1 day"),
			{"UPDATE provider_price_versions SET effective_to = effective_from WHERE effective_from > now()"}}},
		"a mark-up":                {serves, [][]string{markedUp, cost("300, 800, NULL, NULL, NULL", "0")}},
		"no rate":                  {serves, [][]string{good, cost("3, 8, NULL, NULL, NULL", "0"), {"UPDATE fx_rates SET effective_to = now()"}}},
		"requested since the cost": {serves, [][]string{cost("3, 8, NULL, NULL, NULL", "0"), list("2.5, 10, NULL, NULL, NULL", "0", "0")}},
	} {
		statements := slices.Concat(c.changes...)
		if got := after(t, owner, "SELECT route_unmet(id, true)::text FROM model_routes", statements...); got != c.want {
			t.Errorf("%s: got %s, want %s", name, got, c.want)
		}
		// What serves already goes on.
		if got := after(t, owner, "SELECT route_unmet(id, false)::text FROM model_routes", statements...); got != serves {
			t.Errorf("%s: a route that serves: %s", name, got)
		}
	}
	expect(t, owner, checkViolation, "not activated: price_not_confirmed (SQLSTATE", slices.Concat([]string{stopRoute}, good, cost("3, 8, NULL, NULL, NULL", "0"), []string{asStaff, startRoute})...)
}

func TestAModelStartsOnlyWithAnActiveRoute(t *testing.T) {
	owner, _, _ := seeded(t)
	const refused = "the model is not activated: "
	expect(t, owner, checkViolation, refused+"no_active_route (SQLSTATE", stopModel, stopRoute, asStaff, startModel)
	expect(t, owner, checkViolation, refused+"probe_failed (SQLSTATE", stopModel, failed, asStaff, startModel)
	// A route that is unfit and active, which only somebody with other rights can bring about.
	expect(t, owner, checkViolation, refused+"cap_not_verified (SQLSTATE", stopModel, "ALTER TABLE provider_models DISABLE TRIGGER stop_routes",
		"UPDATE provider_models SET cap_verified = false", asStaff, startModel)
	// The age of the last check does not count here.
	expect(t, owner, "", "", stopModel, "UPDATE model_routes SET last_probe_at = now() - interval '1 year'", asStaff, startModel)

	status := func(to string) string { return "UPDATE models SET status = '" + to + "'" }
	for _, steps := range [][]string{{"draft", "active"}, {"deprecated", "active"}, {"deprecated", "disabled", "active"}, {"deprecated", "draft", "active"}} {
		statements := []string{asStaff}
		for _, step := range steps {
			statements = append(statements, status(step))
		}
		expect(t, owner, "", "", statements...)
	}
	for _, from := range []string{"draft", "disabled"} { // "deprecated" serves: no way around the rule
		expect(t, owner, checkViolation, "only an active model becomes deprecated", stopRoute, asStaff, status(from), status("deprecated"))
	}
	expect(t, owner, checkViolation, "the modality of a model does not change", "UPDATE models SET modality = 'embedding'")
	for _, status := range []string{"active", "deprecated"} {
		expect(t, owner, checkViolation, "a new model is a draft",
			"INSERT INTO models (id, slug, display_name, modality, status) VALUES (gen_random_uuid(), 'x', 'x', 'chat', '"+status+"')")
	}
}

// Staff may take back everything that a route rests on, and never have to stop the route first: it
// stops with it. A provider model that may do more than what was verified is not verified.
func TestARouteStopsWithWhatItRestsOn(t *testing.T) {
	owner, staff, _ := seeded(t)
	model := func(change string) []string { return []string{"UPDATE provider_models SET " + change} }
	capabilities := func(more string) []string { return model("capabilities = capabilities || '" + more + "'") }
	const (
		serves, unverified  = "active passed true verified", "disabled passed false unverified"
		disabledButVerified = "disabled passed true verified"
	)
	// A model that sees images and thinks, verified and served.
	sees := []string{capabilities(`{"vision": true, "image_input_tokens": 1000, "reasoning_efforts": ["low", "high"]}`)[0], verify, startRoute}
	for _, c := range []struct {
		want    string
		changes []string
	}{
		{disabledButVerified, []string{"UPDATE providers SET status = 'disabled'"}},
		{disabledButVerified, model("status = 'disabled'")},
		{serves, model("status = 'deprecated'")}, // no new route, but what serves goes on
		{"disabled passed false verified", model("cap_verified = false")},
		{"disabled passed true unverified", model("usage_reliability = 'unverified'")},

		{unverified, model("max_output_tokens = max_output_tokens + 1")},
		{unverified, model("max_output_tokens = max_output_tokens + 1, cap_verified = true, usage_reliability = 'verified'")},
		{unverified, capabilities(`{"tools": true}`)},
		{unverified, capabilities(`{"forced_tool_choice": true}`)},
		{unverified, capabilities(`{"json_object": true}`)},
		{unverified, capabilities(`{"json_schema": true}`)},
		{unverified, capabilities(`{"vision": true}`)},
		{unverified, capabilities(`{"reasoning_efforts": ["low"]}`)},
		{unverified, append(sees, capabilities(`{"image_input_tokens": 999}`)...)},
		{unverified, append(sees, model("capabilities = capabilities - 'image_input_tokens'")[0], capabilities(`{"image_input_tokens": 999}`)[0])},
		{unverified, append(sees, capabilities(`{"reasoning_efforts": ["low", "medium"]}`)...)},
		{unverified, model("modality = 'embedding'")},

		{serves, append(sees, capabilities(`{"image_input_tokens": 1001, "reasoning_efforts": ["high"]}`)...)},
		{serves, append(sees, model("capabilities = '{}'")...)},
		{serves, capabilities(`{"prompt_caching": true}`)},
		{serves, model("max_output_tokens = max_output_tokens - 1")},
		{serves, model("default_output_cap = default_output_cap - 1, context_window = 1000, updated_at = now()")},
		{serves, []string{"UPDATE providers SET display_name = 'x'"}},
	} {
		if got := after(t, staff, catalogState, c.changes...); got != c.want {
			t.Errorf("got %q, want %q after\n%s", got, c.want, strings.Join(c.changes, ";\n"))
		}
	}
	for _, change := range []string{"UPDATE gateway_profiles SET status = 'disabled'", "UPDATE gateway_profiles SET purpose = 'byok'"} {
		if got := after(t, owner, catalogState, change); got != disabledButVerified {
			t.Errorf("%s after %s", got, change)
		}
	}
	// Nobody needs a route that is fit in order to stop it.
	expect(t, staff, "", "", stopRoute)
	expect(t, staff, "", "", model("status = 'disabled'")...)
	expect(t, staff, "", "", stopModel)
}

// Two changes at the same time: whichever comes first, no route serves that is not fit.
func TestWithdrawalAndActivationAtTheSameTime(t *testing.T) {
	roles, owner := seededRoles(t)
	staff, other, app := migrationstest.Connect(t, roles.Staff), migrationstest.Connect(t, roles.Staff), migrationstest.Connect(t, roles.App)
	reset := []string{stopRoute, stopModel, verify, passed}
	for _, c := range []struct {
		name          string
		before        []string // on top of the reset
		first, second string
		conn          *pgx.Conn // of the second
		message, want string
	}{
		{"the flag, then the route", nil, "UPDATE provider_models SET cap_verified = false", startRoute, other,
			"cap_not_verified", "disabled disabled"},
		{"the provider, then the route", nil, "UPDATE providers SET status = 'disabled'", startRoute, other, "provider_disabled", "disabled disabled"},
		{"the route, then the flag", nil, startRoute, "UPDATE provider_models SET usage_reliability = 'unverified'", other, "", "disabled disabled"},
		{"the route, then a finding", nil, startRoute, withdrawCap, app, "", "disabled disabled"},
		{"the end of the route, then the model", []string{startRoute}, stopRoute, startModel, other, "no_active_route", "disabled disabled"},
		{"the model, then the end of the route", []string{startRoute}, startModel, stopRoute, other, "", "disabled active"},
	} {
		t.Run(c.name, func(t *testing.T) {
			expect(t, owner, "", "", append(append([]string{"UPDATE providers SET status = 'active'"}, reset...), c.before...)...)
			tx, err := staff.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(t.Context(), c.first); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() {
				_, err := c.conn.Exec(t.Context(), c.second)
				done <- err
			}()
			blocked(t, owner, c.conn)
			if err := tx.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err := <-done; (err != nil) != (c.message != "") || err != nil && !strings.Contains(err.Error(), c.message) {
				t.Errorf("the second: %v", err)
			}
			if got := query[string](t, owner, "SELECT concat_ws(' ', r.status, m.status) FROM model_routes r, models m")[0]; got != c.want {
				t.Errorf("route and model: %s", got)
			}
		})
	}
}

// The one rule for an output cap that does not hold, whoever finds it and whatever else happens: the
// routes stop, and no check that ran before or runs now can say that they are fit.
func TestAnOutputCapIsWithdrawn(t *testing.T) {
	roles, owner := seededRoles(t)
	staff, app, worker := migrationstest.Connect(t, roles.Staff), migrationstest.Connect(t, roles.App), migrationstest.Connect(t, roles.Worker)
	const (
		withdrawn = "disabled failed output_above_cap false verified"
		probes    = "SELECT concat_ws(' ', status, error) FROM route_probes ORDER BY created_at DESC LIMIT 1"
		enforced  = "'cap_not_enforced'"
	)
	call := func(conn *pgx.Conn, sql string, args ...any) bool {
		t.Helper()
		return query[bool](t, conn, fmt.Sprintf(sql, args...))[0]
	}
	is := func(want string) {
		t.Helper()
		if got := query[string](t, owner, catalogState)[0]; got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
	restore := func() {
		t.Helper()
		expect(t, owner, "", "", verify, passed, startRoute)
	}

	// During a probe that then passes. The worker cannot undo it, and neither can staff without a new probe.
	expect(t, staff, "", "", requestProbe)
	expect(t, worker, "", "", claimProbe)
	if !call(app, withdrawCap) {
		t.Error("the first finding is no news")
	}
	const lastChange = "SELECT updated_at::text FROM provider_models"
	read := query[string](t, owner, lastChange)[0]
	is(withdrawn)
	if got := query[string](t, owner, probes)[0]; got != "failed route_changed" {
		t.Errorf("the open probe: %s", got)
	}
	if call(worker, finishProbe, "NULL") {
		t.Error("the probe ended twice")
	}
	is(withdrawn)
	expect(t, staff, checkViolation, "not activated: probe_failed (SQLSTATE", verify, startRoute)
	if call(app, withdrawCap) || call(worker, withdrawCap) {
		t.Error("a finding that changes nothing is news")
	}
	// But whoever read the model before it has to read it again before he verifies the cap.
	if query[string](t, owner, lastChange)[0] == read {
		t.Error("the finding against a model that is not verified leaves no trace in updated_at")
	}

	// After staff stopped the route: its last check is void all the same.
	restore()
	expect(t, staff, "", "", stopRoute)
	if !call(worker, withdrawCap) {
		t.Error("the cap was verified, so this is news")
	}
	is(withdrawn)

	// By a probe or a check of a route that serves.
	restore()
	expect(t, staff, "", "", requestProbe)
	expect(t, worker, "", "", claimProbe)
	if !call(worker, finishProbe, enforced) {
		t.Error("the probe did not end")
	}
	is("disabled failed cap_not_enforced false verified")
	if got := query[string](t, owner, probes)[0]; got != "failed cap_not_enforced" {
		t.Errorf("the probe: %s", got)
	}
	restore()
	if call(worker, finishProbe, enforced) { // the answer comes late, and still says what it says
		t.Error("a probe that has ended ended again")
	}
	is("disabled failed cap_not_enforced false verified")
	restore()
	if !call(worker, checkRoute, enforced) {
		t.Error("the check was not stored")
	}
	is("disabled failed cap_not_enforced false verified")

	// Two models of the same provider model.
	restore()
	expect(t, owner, "", "", "INSERT INTO models (id, slug, display_name, modality) VALUES (gen_random_uuid(), 'second', 'second', 'chat')",
		`INSERT INTO model_routes (id, model_id, provider_model_id, gateway_profile_id)
		 SELECT gen_random_uuid(), m.id, r.provider_model_id, r.gateway_profile_id FROM model_routes r, models m WHERE m.slug = 'second'`,
		passed, startRoute)
	if !call(app, withdrawCap) {
		t.Error("no news")
	}
	if got := strings.Join(query[string](t, owner, catalogState), ","); got != withdrawn+","+withdrawn {
		t.Errorf("two routes: %s", got)
	}

	// Each piece of news, and nothing else, has left a row: what stopped, and which process saw it.
	const log = `
		SELECT concat_ws(' ', actor_type, action, target_type, target_id = (SELECT id::text FROM provider_models), after ->> 'finding',
		                 jsonb_array_length(after -> 'stopped_routes'), after ->> 'found_by')
		  FROM audit_logs ORDER BY seq`
	row := func(finding, found string) string {
		return "system provider_model.cap_withdrawn provider_model t " + finding + " " + found
	}
	want := []string{
		row("output_above_cap", "1 bdrouter_app"), row("output_above_cap", "0 bdrouter_worker"),
		row("cap_not_enforced", "1 bdrouter_worker"), row("cap_not_enforced", "1 bdrouter_worker"), row("cap_not_enforced", "1 bdrouter_worker"),
		row("output_above_cap", "2 bdrouter_app"),
	}
	if got := query[string](t, owner, log); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	expectChain(t, owner, len(want))

	// Whoever holds the row does not hold the caller, who has a customer waiting.
	tx, err := staff.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), "UPDATE provider_models SET updated_at = now()"); err != nil {
		t.Fatal(err)
	}
	expect(t, app, "55P03", "lock timeout", withdrawCap)
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
}

// The other results of probes and checks.
func TestResultsOfProbesAndChecks(t *testing.T) {
	roles, owner := seededRoles(t)
	staff, worker := migrationstest.Connect(t, roles.Staff), migrationstest.Connect(t, roles.Worker)
	const rest = " true verified"
	expect(t, staff, "", "", stopRoute)
	for _, c := range []struct{ failure, route, probe string }{
		{"'wrong_answer'", "disabled failed wrong_answer", "failed wrong_answer"},
		{"NULL", "disabled passed", "passed"},
		{"'worker_lost'", "disabled passed", "failed worker_lost"}, // these two say nothing about the route
		{"'gateway_unreachable'", "disabled passed", "failed gateway_unreachable"},
	} {
		expect(t, staff, "", "", requestProbe)
		expect(t, staff, uniqueViolation, "route_probes_open_key", requestProbe)
		if n := len(query[bool](t, worker, fmt.Sprintf("SELECT finish_route_probe(id, gen_random_uuid(), now(), %s) AS ended FROM route_probes", c.failure))); n == 0 {
			t.Fatal("no probe")
		}
		expect(t, worker, "", "", claimProbe)
		if query[bool](t, worker, fmt.Sprintf("SELECT bool_or(finish_route_probe(id, gen_random_uuid(), now(), %s)) FROM route_probes", c.failure))[0] {
			t.Error("another attempt ended the probe")
		}
		if !query[bool](t, worker, fmt.Sprintf(finishProbe, c.failure))[0] {
			t.Errorf("%s: the probe did not end", c.failure)
		}
		if got := query[string](t, owner, catalogState)[0]; got != c.route+rest {
			t.Errorf("%s: %s", c.failure, got)
		}
		if got := query[string](t, owner, "SELECT concat_ws(' ', status, error) FROM route_probes ORDER BY created_at DESC LIMIT 1")[0]; got != c.probe {
			t.Errorf("%s: the probe is %s", c.failure, got)
		}
	}

	check := func(failure string, stored bool, want string) {
		t.Helper()
		if got := query[bool](t, worker, fmt.Sprintf(checkRoute, failure))[0]; got != stored {
			t.Errorf("check %s stored: %t", failure, got)
		}
		if got := query[string](t, owner, catalogState)[0]; got != want+rest {
			t.Errorf("check %s: %s", failure, got)
		}
	}
	check("'timeout'", false, "disabled passed") // no route that serves
	expect(t, staff, "", "", startRoute)
	check("'gateway_unreachable'", false, "active passed")
	check("'worker_lost'", false, "active passed")
	check("'timeout'", true, "active failed timeout")
	check("NULL", true, "active passed")

	// A check that began before the last result came is older than it: a probe has passed meanwhile.
	for _, begun := range []string{"last_probe_at", "last_probe_at - interval '1 minute'"} {
		if query[bool](t, worker, "SELECT record_route_check(id, "+begun+", 'timeout') FROM model_routes")[0] {
			t.Errorf("an old check that began at %s replaced a newer result", begun)
		}
		if got := query[string](t, owner, catalogState)[0]; got != "active passed"+rest {
			t.Errorf("after an old check: %s", got)
		}
	}
	// The same for a probe: it ends with its own result, and the newer one of the route stays.
	expect(t, staff, "", "", requestProbe)
	expect(t, worker, "", "", claimProbe)
	const oldProbe = "SELECT finish_route_probe(b.id, b.attempt_id, r.last_probe_at, 'timeout') FROM route_probes b JOIN model_routes r ON r.id = b.route_id WHERE b.status = 'running'"
	if query[bool](t, worker, oldProbe)[0] {
		t.Error("the result of an old probe counts")
	}
	if got := query[string](t, owner, catalogState)[0]; got != "active passed"+rest {
		t.Errorf("after an old probe: %s", got)
	}
	if got := query[string](t, owner, "SELECT concat_ws(' ', status, error) FROM route_probes ORDER BY created_at DESC LIMIT 1")[0]; got != "failed timeout" {
		t.Errorf("the old probe is %s", got)
	}
	// An output cap that did not hold does not hold now.
	if !query[bool](t, worker, "SELECT record_route_check(id, last_probe_at - interval '1 minute', 'cap_not_enforced') FROM model_routes")[0] {
		t.Error("an old check of the cap was not stored")
	}
	if got := query[string](t, owner, catalogState)[0]; got != "disabled failed cap_not_enforced false verified" {
		t.Errorf("after an old check of the cap: %s", got)
	}
}

func TestFormatsOfTheCatalog(t *testing.T) {
	owner, _, _ := seeded(t)
	set := func(table, column string) func(string) string {
		return func(value string) string {
			return "UPDATE " + table + " SET " + column + " = '" + strings.ReplaceAll(value, "'", "''") + "'"
		}
	}
	long := strings.Repeat("a", 64)
	for _, c := range []struct {
		constraint string
		set        func(string) string
		good, bad  []string
	}{
		{"providers_slug_check", set("providers", "slug"), []string{"a", "0-a_b", long}, []string{"", "A", "-a", "a.b", "a/b", "a b", long + "a", "a\n"}},
		{"providers_gateway_provider_name_check", set("providers", "gateway_provider_name"), []string{"a", "mock-upstream"},
			[]string{"", "A", "_a", "a/b", "a b", long + "a", "a\n"}},
		{"models_slug_check", set("models", "slug"), []string{"a", "mock-chat-1.5", "maker/model_1", long + long},
			[]string{"", "A", "a/", "/a", "a/b/c", "a--b", "a..b", ".a", "a-", "../a", "a b", "a%2f", long + long + "a", "a\n"}},
		{"provider_models_upstream_model_id_check", set("provider_models", "upstream_model_id"), []string{"a", "Maker/Model:1@x", strings.Repeat("a", 200)},
			[]string{"", " ", "a b", "ä", "a\n", strings.Repeat("a", 201)}},
		{"provider_models_capabilities_check", set("provider_models", "capabilities"), []string{"{}", `{"streaming": true, "image_input_tokens": 5}`},
			[]string{`{"audio": true}`, `{"Tools": true}`}},
		{"provider_models_capabilities_check", func(value string) string {
			return "INSERT INTO provider_models (id, provider_id, upstream_model_id, modality, status, capabilities) SELECT gen_random_uuid(), id, 'x', 'embedding', 'disabled', '" + value + "' FROM providers"
		}, nil, []string{"[]", "null", "1", `"streaming"`, `{"audio": true}`}},
		{"model_routes_probe_check", func(value string) string { return "UPDATE model_routes SET " + value },
			[]string{"last_probe_status = 'failed', last_probe_error = 'timeout'", "status = 'disabled', last_probe_at = NULL, last_probe_status = NULL, last_probe_error = NULL"},
			[]string{"last_probe_at = now(), last_probe_status = NULL", "last_probe_at = now(), last_probe_status = 'other'", "last_probe_status = 'passed', last_probe_error = 'timeout'",
				"last_probe_status = 'failed', last_probe_error = NULL", "last_probe_status = 'failed', last_probe_error = 'Text of a provider.'"}},
		{"gateway_observations_", func(value string) string {
			return "INSERT INTO gateway_observations (gateway_instance, part, status, reason, detail, checked_at) VALUES ('default', " + value + ", now())"
		}, []string{"'evidence', 'ok', NULL, '{\"dropped_logs\": 5}'", "'configuration', 'failed', 'differs', '{\"differences\": [\"client_config.enable_logging\"]}'"},
			[]string{"'other', 'ok', NULL, '{}'", "'liveness', 'other', NULL, '{}'", "'liveness', 'failed', 'Text.', '{}'", "'liveness', 'ok', NULL, '[]'",
				"'liveness', 'ok', NULL, '{\"other\": 1}'", "'evidence', 'ok', NULL, '{\"dropped_logs\": \"5\"}'", "'configuration', 'failed', NULL, '{\"differences\": {}}'",
				"'configuration', 'failed', NULL, '{\"differences\": [\"key = value\"]}'", "'configuration', 'failed', NULL, '{\"differences\": [1]}'",
				"'configuration', 'failed', NULL, '{\"differences\": [[\"a\"]]}'"}},
	} {
		for _, value := range c.good {
			expect(t, owner, "", "", c.set(value))
		}
		for _, value := range c.bad {
			expect(t, owner, checkViolation, c.constraint, c.set(value))
		}
	}
	expect(t, owner, uniqueViolation, "providers_gateway_provider_name_key",
		"INSERT INTO providers (id, slug, display_name, gateway_provider_name, kind, status) SELECT gen_random_uuid(), 'other', 'x', gateway_provider_name, 'custom', 'active' FROM providers")
	for _, change := range []string{"status = 'running'", "status = 'passed'", "status = 'failed', finished_at = now()", "error = 'timeout'", "finished_at = now()"} {
		expect(t, owner, checkViolation, "route_probes_", requestProbe, "UPDATE route_probes SET "+change)
	}
}

// Whoever takes over the edge or the Management API has the rights of bdrouter_app. With them he can
// harm customers, but he cannot say that a route is fit, silence reconciliation or see the audit log.
func TestTheRoleOfCustomersCannotHideWhatTheJobsFind(t *testing.T) {
	roles, owner := seededRoles(t)
	staff, app, worker := migrationstest.Connect(t, roles.Staff), migrationstest.Connect(t, roles.App), migrationstest.Connect(t, roles.Worker)
	expect(t, staff, "", "", requestProbe)
	expect(t, worker, "", "", claimProbe,
		"INSERT INTO reconciliation_runs (id, kind, window_start, window_end) VALUES (gen_random_uuid(), 'ledger_integrity', now() - interval '1 hour', now())",
		"INSERT INTO reconciliation_items (id, code, subject_type, subject_id, severity) VALUES (gen_random_uuid(), 'wallet_balance_mismatch', 'wallet', 'w', 'critical')",
		"INSERT INTO gateway_observations (gateway_instance, part, status, reason, checked_at) VALUES ('default', 'liveness', 'failed', 'timeout', now())")
	expect(t, app, "", "", "INSERT INTO outbox_events (id, topic, payload) VALUES (gen_random_uuid(), 'request_settled', '{}')",
		fmt.Sprintf(auditRow, "'user', gen_random_uuid(), NULL, 'a', 'b', NULL, NULL, NULL, NULL, NULL"))
	const state = `SELECT concat_ws(' ', (SELECT string_agg(r::text, ',') FROM model_routes r), (SELECT string_agg(pm::text, ',') FROM provider_models pm),
		(SELECT string_agg(b::text, ',') FROM route_probes b), (SELECT string_agg(o::text, ',') FROM gateway_observations o),
		(SELECT string_agg(i::text, ',') FROM reconciliation_items i), (SELECT string_agg(r::text, ',') FROM reconciliation_runs r),
		(SELECT string_agg(e::text, ',') FROM outbox_events e), (SELECT count(*) FROM ledger_balance_checkpoints),
		(SELECT count(*) FROM audit_head_exports), (SELECT string_agg(l::text, ',') FROM audit_logs l))`
	before := query[string](t, owner, state)[0]

	route := "'" + query[string](t, owner, "SELECT id::text FROM model_routes")[0] + "'"
	probe := "'" + query[string](t, owner, "SELECT id::text FROM route_probes")[0] + "', '" + query[string](t, owner, "SELECT attempt_id::text FROM route_probes")[0] + "'"
	const item = "INSERT INTO reconciliation_items (id, code, subject_type, subject_id, severity%s) VALUES (gen_random_uuid(), %s)"
	for name, c := range map[string]struct{ code, statement string }{
		"say that a probe passed":   {noPrivilege, "SELECT finish_route_probe(" + probe + ", now(), NULL)"},
		"say that a check passed":   {noPrivilege, "SELECT record_route_check(" + route + ", now(), NULL)"},
		"write the last probe":      {noPrivilege, "UPDATE model_routes SET last_probe_at = now(), last_probe_status = 'passed'"},
		"start a route":             {noPrivilege, startRoute},
		"verify the cap":            {noPrivilege, "UPDATE provider_models SET cap_verified = true"},
		"verify the usage":          {noPrivilege, "UPDATE provider_models SET usage_reliability = 'verified'"},
		"request a probe":           {noPrivilege, "INSERT INTO route_probes (id, route_id, requested_by) VALUES (gen_random_uuid(), " + route + ", gen_random_uuid())"},
		"change a probe":            {noPrivilege, "UPDATE route_probes SET status = 'passed', finished_at = now()"},
		"claim a probe":             {noPrivilege, claimProbe},
		"read the probes":           {noPrivilege, "SELECT attempt_id FROM route_probes"},
		"observe the gateway":       {noPrivilege, "INSERT INTO gateway_observations (gateway_instance, part, status, checked_at) VALUES ('default', 'canary', 'ok', now())"},
		"correct an observation":    {noPrivilege, "UPDATE gateway_observations SET status = 'ok', reason = NULL"},
		"ask what a route lacks":    {noPrivilege, "SELECT route_unmet(" + route + ", true)"},
		"read the findings":         {noPrivilege, "SELECT code FROM reconciliation_items"},
		"close a finding":           {noPrivilege, "UPDATE reconciliation_items SET status = 'resolved', resolved_at = now()"},
		"remove a finding":          {noPrivilege, "DELETE FROM reconciliation_items"},
		"open one first":            {checkViolation, fmt.Sprintf(item, "", "'wallet_reserved_mismatch', 'wallet', 'w', 'info'")},
		"open one for another":      {checkViolation, fmt.Sprintf(item, "", "'usage_above_cap', 'wallet', 'w', 'info'")},
		"open one in a run":         {checkViolation, fmt.Sprintf(item, ", run_id", "'usage_above_cap', 'inference_request', 'r', 'info', gen_random_uuid()")},
		"open one as the worker":    {noPrivilege, fmt.Sprintf(item, ", opened_by", "'wallet_reserved_mismatch', 'wallet', 'w', 'info', 'bdrouter_worker'")},
		"see the runs":              {noPrivilege, "SELECT kind FROM reconciliation_runs"},
		"pretend a run":             {noPrivilege, "INSERT INTO reconciliation_runs (id, kind, window_start, window_end) VALUES (gen_random_uuid(), 'ledger_integrity', now(), now() + interval '1 year')"},
		"finish a run":              {noPrivilege, "UPDATE reconciliation_runs SET status = 'succeeded', finished_at = now()"},
		"move a checkpoint":         {noPrivilege, "INSERT INTO ledger_balance_checkpoints SELECT account_id, id, 1, 'BDT' FROM ledger_entries LIMIT 1"},
		"read the checkpoints":      {noPrivilege, "SELECT balance_micros FROM ledger_balance_checkpoints"},
		"export a head":             {noPrivilege, "INSERT INTO audit_head_exports (seq, row_hash) VALUES (1, sha256('a'))"},
		"read the heads":            {noPrivilege, "SELECT seq FROM audit_head_exports"},
		"read the audit log":        {noPrivilege, "SELECT action FROM audit_logs"},
		"count the audit log":       {noPrivilege, "SELECT count(*) FROM audit_logs"},
		"see what it wrote":         {noPrivilege, fmt.Sprintf(auditRow, "'user', gen_random_uuid(), NULL, 'a', 'b', NULL, NULL, NULL, NULL, NULL") + " RETURNING seq"},
		"clean the audit log":       {noPrivilege, "DELETE FROM audit_logs"},
		"read the end of the chain": {noPrivilege, "SELECT seq FROM audit_chain"},
		"read the events":           {noPrivilege, "SELECT payload FROM outbox_events"},
		"take an event away":        {noPrivilege, "DELETE FROM outbox_events"},
		"mark an event":             {noPrivilege, "UPDATE outbox_events SET processed_at = now()"},
		"delete security events":    {noPrivilege, "SELECT delete_expired_security_events()"},
		"expire what staff ask":     {noPrivilege, "SELECT expire_approval_requests()"},
		"delete sessions of staff":  {noPrivilege, "SELECT delete_expired_staff_sessions()"},
		"delete idempotency keys":   {noPrivilege, "SELECT delete_expired_idempotency_keys()"},
		"switch a guard off":        {noPrivilege, "ALTER TABLE model_routes DISABLE TRIGGER activation"},
	} {
		t.Run(name, func(t *testing.T) { expect(t, app, c.code, "", c.statement) })
	}
	if got := query[string](t, owner, state)[0]; got != before {
		t.Errorf("before %s\nafter  %s", before, got)
	}
}

// The edge opens the one finding that it sees itself. The same finding of the worker is another item.
func TestAFindingOfTheEdgeStopsNoFindingOfTheWorker(t *testing.T) {
	roles, owner := seededRoles(t)
	app, worker := migrationstest.Connect(t, roles.App), migrationstest.Connect(t, roles.Worker)
	const item = `INSERT INTO reconciliation_items (id, code, subject_type, subject_id, severity, observed)
		VALUES (gen_random_uuid(), 'usage_above_cap', 'inference_request', 'r', '%s', '%d') ON CONFLICT DO NOTHING`
	expect(t, app, "", "", fmt.Sprintf(item, "info", 1), fmt.Sprintf(item, "info", 2))
	expect(t, worker, "", "", fmt.Sprintf(item, "critical", 3), fmt.Sprintf(item, "critical", 4))
	const items = "SELECT string_agg(concat_ws(' ', opened_by, severity, observed), ', ' ORDER BY opened_by) FROM reconciliation_items"
	if got := query[string](t, owner, items)[0]; got != "bdrouter_app info 1, bdrouter_worker critical 3" {
		t.Error(got)
	}
}

// Migrations 0018 and 0019 on a database that Phase 3 filled: no route serves on a probe that nobody made,
// and every other row stays as it was.
func TestTheCatalogComesToADatabaseWithRows(t *testing.T) {
	const lastOfPhase3 = 17
	roles := dbtest.NewWithRoles(t)
	owner := migrationstest.Connect(t, roles.Owner)
	expect(t, owner, "", "", "ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT SELECT, INSERT ON TABLES TO bdrouter_app",
		"ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT SELECT ON TABLES TO bdrouter_ro")
	all, err := migrate.Load(migrations.FS)
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	if _, err := migrate.Run(t.Context(), owner, all[:lastOfPhase3], log); err != nil {
		t.Fatal(err)
	}
	seed := func() {
		t.Helper()
		if _, err := devseed.Run(t.Context(), owner, config.NewSecret("dev-only-test-pepper")); err != nil {
			t.Fatal(err)
		}
	}
	seed()
	app, worker := migrationstest.Connect(t, roles.App), migrationstest.Connect(t, roles.Worker)
	const cleanUp = "SELECT expire_approval_requests()"
	expect(t, app, "", "", cleanUp, // what the jobs did as this role until now
		"INSERT INTO reconciliation_runs (id, kind, window_start, window_end) VALUES (gen_random_uuid(), 'ledger_integrity', now() - interval '1 hour', now())",
		`INSERT INTO reconciliation_items (id, code, subject_type, subject_id, severity) VALUES
		 (gen_random_uuid(), 'usage_above_cap', 'inference_request', 'r', 'info'), (gen_random_uuid(), 'wallet_balance_mismatch', 'wallet', 'w', 'critical')`,
		"INSERT INTO outbox_events (id, topic, payload) VALUES (gen_random_uuid(), 'request_settled', '{}')",
		fmt.Sprintf(auditRow, "'user', gen_random_uuid(), NULL, 'a', 'b', NULL, NULL, NULL, NULL, NULL"))
	// A version that has ended, one that is planned, and a second route without a probe.
	expect(t, owner, "", "", "UPDATE fx_rates SET effective_to = now() + interval '1 day'",
		`INSERT INTO model_routes (id, model_id, provider_model_id, gateway_profile_id)
		 SELECT gen_random_uuid(), model_id, provider_model_id, gateway_profile_id FROM model_routes`)

	const (
		rows = `SELECT concat_ws('|', (SELECT string_agg(x::text, ',') FROM models x), (SELECT string_agg(x::text, ',') FROM provider_models x),
			(SELECT string_agg(x::text, ',') FROM providers x), (SELECT string_agg(x::text, ',') FROM gateway_profiles x),
			(SELECT string_agg(x::text, ',') FROM model_price_versions x), (SELECT string_agg(x::text, ',') FROM provider_price_versions x),
			(SELECT string_agg(x::text, ',') FROM fx_rates x), (SELECT string_agg(x::text, ',' ORDER BY id) FROM approval_requests x),
			(SELECT string_agg((to_jsonb(x) - 'opened_by')::text, ',' ORDER BY code) FROM reconciliation_items x),
			(SELECT string_agg(x::text, ',') FROM reconciliation_runs x), (SELECT string_agg(x::text, ',') FROM outbox_events x),
			(SELECT string_agg(x::text, ',' ORDER BY seq) FROM audit_logs x), (SELECT string_agg(x::text, ',') FROM wallets x),
			(SELECT string_agg(x::text, ',' ORDER BY key) FROM system_settings x
			  WHERE key NOT IN ('inference_drain', 'fx_max_age', 'price_guard_rail_bps', 'provider_spend_alarm_usd_micros')))`
		routes = "SELECT string_agg(concat_ws(' ', status, last_probe_at, last_probe_status, last_probe_error), ',') FROM model_routes"
	)
	before, routesBefore := query[string](t, owner, rows)[0], query[string](t, owner, routes)[0]

	// Without the role, and with a role that is no member of bdrouter_app, nothing happens.
	for _, role := range []string{"bdrouter_absent", "bdrouter_ro"} {
		broken := append([]migrate.Migration(nil), all...)
		broken[lastOfPhase3].SQL = strings.ReplaceAll(broken[lastOfPhase3].SQL, "bdrouter_worker", role)
		n, err := migrate.Run(t.Context(), owner, broken, log)
		if want := "the role " + role + " does not exist or is no member of bdrouter_app: the administrator of the server must first run the script"; n != 0 ||
			err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("with %s: %d migrations, %v", role, n, err)
		}
	}
	expect(t, app, "", "", cleanUp)
	if got := query[string](t, owner, routes)[0]; got != routesBefore {
		t.Errorf("before %s\nafter  %s", routesBefore, got)
	}

	if n, err := migrate.Run(t.Context(), owner, all, log); err != nil || n != len(all)-lastOfPhase3 {
		t.Fatalf("%d migrations, %v", n, err)
	}
	if got := query[string](t, owner, rows)[0]; got != before {
		t.Errorf("before %s\nafter  %s", before, got)
	}
	if got := query[string](t, owner, routes)[0]; got != "disabled,disabled" {
		t.Errorf("routes: %s", got)
	}
	const openedBy = "SELECT string_agg(code || ' ' || opened_by, ', ' ORDER BY code) FROM reconciliation_items"
	if got := query[string](t, owner, openedBy)[0]; got != "usage_above_cap bdrouter_app, wallet_balance_mismatch bdrouter_worker" {
		t.Errorf("findings: %s", got)
	}
	expect(t, app, noPrivilege, "expire_approval_requests", cleanUp)
	expect(t, worker, "", "", cleanUp)

	// The seed makes the development stack serve again.
	seed()
	if got := query[string](t, owner, "SELECT concat_ws(' ', count(*) FILTER (WHERE status = 'active' AND last_probe_status = 'passed'), count(*)) FROM model_routes")[0]; got != "1 2" {
		t.Errorf("active and all routes after the seed: %s", got)
	}
}

// Staff write versions, but only for a request that was approved, and one version for each request.
func TestStaffPriceOnlyWhatWasApproved(t *testing.T) {
	_, staff, _ := seeded(t)
	for table, insert := range oldVersions {
		expect(t, staff, checkViolation, "approved request", fmt.Sprintf(insert, "gen_random_uuid()"))
		// The request of the present version again.
		expect(t, staff, uniqueViolation, table+"_approval_request_id_key", fmt.Sprintf(insert, "approval_request_id"))
	}
}
