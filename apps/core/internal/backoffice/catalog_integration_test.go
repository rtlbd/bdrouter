//go:build integration

package backoffice

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/problem"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/webapi"
	"github.com/rtlbd/bdrouter/apps/core/internal/staff"
	"github.com/rtlbd/bdrouter/apps/core/internal/staff/stafftest"
	"github.com/rtlbd/bdrouter/apps/core/migrations/migrationstest"
)

// catalogFixture works as the database role of staff. What the worker finds comes from its own role.
type catalogFixture struct {
	*fixture
	editor, second staff.Session
	worker         *pgx.Conn
	holder         *pgx.Conn // the owner once more: inside a transaction, the other connection would see no news
	names          []string  // pairs of an id and a name for it, for the audit rows
}

func setupCatalog(t *testing.T) *catalogFixture {
	f := &catalogFixture{fixture: setup(t)}
	f.editor, f.second = stafftest.New(t, f.owner, staff.Catalog), stafftest.New(t, f.owner, staff.Catalog)
	f.worker, f.holder = migrationstest.Connect(t, f.workerURL), migrationstest.Connect(t, f.ownerURL)
	f.startAudit()
	return f
}

// call names an id in what recorded returns.
func (f *catalogFixture) call(id uuid.UUID, name string) {
	f.names = append(f.names, id.String(), name)
}

// recorded returns the audit rows since the last time: action, target, before, after.
func (f *catalogFixture) recorded() string {
	f.Helper()
	rows := f.one(`SELECT string_agg(concat_ws(' ', action, target_type, target_id, before, '->', after), '; ' ORDER BY seq)
	                 FROM audit_logs WHERE seq > (SELECT max(seq) FROM read_so_far) AND host(ip) = '192.0.2.9' AND actor_id IN ($1, $2)`, f.editor.User.ID, f.second.User.ID)
	f.exec("INSERT INTO read_so_far SELECT coalesce(max(seq), 0) FROM audit_logs")
	return strings.NewReplacer(f.names...).Replace(rows)
}

func (f *catalogFixture) newProvider(name string) Provider {
	f.Helper()
	p, err := f.CreateProvider(f.Context(), client, f.editor, nil, NewProvider{Slug: name, DisplayName: name, GatewayProviderName: name, Kind: "custom"})
	f.wantErr(err, nil, "create a provider")
	f.call(p.ID, name)
	return p
}

func number(n int64) *int64 { return &n }

func field[T any](value T) webapi.Field[T] { return webapi.Field[T]{Set: true, Value: &value} }

func raw(text string) webapi.Field[json.RawMessage] { return field(json.RawMessage(text)) }

func null[T any]() webapi.Field[T] { return webapi.Field[T]{Set: true} }

func (f *catalogFixture) newProviderModel(p Provider, upstream string) ProviderModel {
	f.Helper()
	m, err := f.CreateProviderModel(f.Context(), client, f.editor, nil, NewProviderModel{
		ProviderID: p.ID.String(), UpstreamModelID: upstream, Modality: "chat", MaxOutputTokens: number(4096), DefaultOutputCap: number(1024),
		Capabilities: raw(`{"streaming": true, "vision": true, "image_input_tokens": 500, "reasoning_efforts": ["low"]}`),
	})
	f.wantErr(err, nil, "create a provider model")
	f.call(m.ID, upstream)
	return m
}

func (f *catalogFixture) newModel(slug string) Model {
	f.Helper()
	m, err := f.CreateModel(f.Context(), client, f.editor, nil, NewModel{Slug: slug, DisplayName: slug, Modality: "chat", Visibility: "public"})
	f.wantErr(err, nil, "create a model")
	f.call(m.ID, slug)
	return m
}

func (f *catalogFixture) newRoute(m Model, pm ProviderModel) Route {
	f.Helper()
	r, err := f.CreateRoute(f.Context(), client, f.editor, nil, NewRoute{ModelID: m.ID.String(), ProviderModelID: pm.ID.String()})
	f.wantErr(err, nil, "create a route")
	f.call(r.ID, "route of "+m.Slug+" to "+pm.UpstreamModelID)
	return r
}

const why = "The evidence is in a test."

// seen returns the time of the last change of a provider model, as somebody has it who reads the model now.
func (f *catalogFixture) seen(id uuid.UUID) webapi.Field[string] {
	f.Helper()
	m, err := f.ProviderModel(f.Context(), id)
	f.wantErr(err, nil, "read a provider model")
	return field(m.UpdatedAt.Format(time.RFC3339Nano))
}

// verify sets both flags, each with a request of its own.
func (f *catalogFixture) verify(id uuid.UUID) {
	f.Helper()
	_, err := f.UpdateProviderModel(f.Context(), client, f.editor, id, ProviderModelChange{UsageReliability: field("verified"), SeenUpdatedAt: f.seen(id), Reason: why})
	f.wantErr(err, nil, "verify the usage")
	_, err = f.UpdateProviderModel(f.Context(), client, f.editor, id, ProviderModelChange{CapVerified: field(true), SeenUpdatedAt: f.seen(id), Reason: why})
	f.wantErr(err, nil, "verify the cap")
}

// probe requests a probe and ends it as the worker does; "" is a probe that passed.
func (f *catalogFixture) probe(id uuid.UUID, failure string) {
	f.Helper()
	_, err := f.RequestProbe(f.Context(), client, f.editor, id)
	f.wantErr(err, nil, "request a probe")
	f.finish(id, failure)
}

func (f *catalogFixture) finish(id uuid.UUID, failure string) {
	f.Helper()
	attempt := ids.New()
	if _, err := f.worker.Exec(f.Context(), `UPDATE route_probes SET status = 'running', attempt_id = $2, locked_until = now() + interval '2 minutes'
	                                          WHERE route_id = $1 AND status = 'queued'`, id, attempt); err != nil {
		f.Fatal(err)
	}
	if _, err := f.worker.Exec(f.Context(), "SELECT finish_route_probe(id, attempt_id, now(), nullif($2, '')) FROM route_probes WHERE attempt_id = $1", attempt, failure); err != nil {
		f.Fatal(err)
	}
}

func (f *catalogFixture) setRoute(id uuid.UUID, status string) error {
	r, err := f.UpdateRoute(f.Context(), client, f.editor, id, RouteChange{Status: status})
	if err == nil {
		f.want(r.Status, status, "status in the answer")
	}
	return err
}

func (f *catalogFixture) routeStatus(id uuid.UUID) string {
	return f.one("SELECT status FROM model_routes WHERE id = $1", id)
}

// serving makes a model that customers can use, the way that staff take.
func (f *catalogFixture) serving(name string) (Provider, ProviderModel, Model, Route) {
	f.Helper()
	p := f.newProvider(name)
	pm, m := f.newProviderModel(p, "up-"+name), f.newModel(name)
	r := f.newRoute(m, pm)
	f.verify(pm.ID)
	f.probe(r.ID, "")
	f.wantErr(f.setRoute(r.ID, "active"), nil, "start the route")
	_, err := f.UpdateModel(f.Context(), client, f.editor, m.ID, ModelChange{Status: field("active")})
	f.wantErr(err, nil, "start the model")
	f.recorded()
	return p, pm, m, r
}

// wantUnmet checks a refusal with all its words.
func (f *catalogFixture) wantUnmet(err error, words, what string) {
	f.Helper()
	var refusal *problem.Error
	if !errors.As(err, &refusal) || refusal.Code != "activation_rule_not_met" || refusal.Status != 409 || strings.Join(refusal.Details.Unmet, " ") != words {
		f.Errorf("%s: got %v %+v, want %s", what, err, refusal, words)
	}
}

// wantFields checks a refusal by the names of its fields.
func (f *catalogFixture) wantFields(err error, fields, what string) {
	f.Helper()
	var refusal *problem.Error
	got := []string{}
	if errors.As(err, &refusal) {
		for _, e := range refusal.Details.Errors {
			got = append(got, e.Field)
		}
	}
	if refusal == nil || refusal.Code != "validation_failed" || strings.Join(got, " ") != fields {
		f.Errorf("%s: got %v with %v, want %s", what, err, got, fields)
	}
}

func TestProviders(t *testing.T) {
	f := setupCatalog(t)
	good := NewProvider{Slug: "example-one", DisplayName: " Example One ", GatewayProviderName: "example_1", Kind: "builtin"}
	for what, c := range map[string]struct {
		change func(*NewProvider)
		fields string
	}{
		"nothing":           {func(p *NewProvider) { *p = NewProvider{} }, "slug display_name gateway_provider_name kind"},
		"a slash":           {func(p *NewProvider) { p.Slug = "a/b" }, "slug"},
		"a long slug":       {func(p *NewProvider) { p.Slug = strings.Repeat("a", 65) }, "slug"},
		"a slash at the gw": {func(p *NewProvider) { p.GatewayProviderName = "a/b" }, "gateway_provider_name"},
		"another line":      {func(p *NewProvider) { p.GatewayProviderName = "a\nb" }, "gateway_provider_name"},
		"the end of a line": {func(p *NewProvider) { p.GatewayProviderName = "a\n" }, "gateway_provider_name"},
		"spaces":            {func(p *NewProvider) { p.DisplayName = "  " }, "display_name"},
		"a long name":       {func(p *NewProvider) { p.DisplayName = strings.Repeat("n", 101) }, "display_name"},
		"another kind":      {func(p *NewProvider) { p.Kind = "other" }, "kind"},
	} {
		in := good
		c.change(&in)
		_, err := f.CreateProvider(t.Context(), client, f.editor, nil, in)
		f.wantFields(err, c.fields, what)
	}
	p, err := f.CreateProvider(t.Context(), client, f.editor, nil, good)
	f.wantErr(err, nil, "create")
	f.call(p.ID, "ID")
	if p.Slug != "example-one" || p.DisplayName != "Example One" || p.GatewayProviderName != "example_1" || p.Kind != "builtin" || p.Status != "active" || p.CreatedAt.IsZero() {
		t.Errorf("got %+v", p)
	}
	f.want(f.recorded(), `provider.created provider ID -> {"kind": "builtin", "slug": "example-one", "status": "active", "display_name": "Example One", "gateway_provider_name": "example_1"}`, "audit")
	for _, taken := range []NewProvider{
		{Slug: "example-one", DisplayName: "x", GatewayProviderName: "other", Kind: "custom"}, {Slug: "other", DisplayName: "x", GatewayProviderName: "example_1", Kind: "custom"},
	} {
		_, err := f.CreateProvider(t.Context(), client, f.editor, nil, taken)
		f.wantErr(err, problem.Conflict, "a taken name")
	}

	change := func(in ProviderChange) error {
		_, err := f.UpdateProvider(t.Context(), client, f.editor, p.ID, in)
		return err
	}
	f.wantFields(change(ProviderChange{DisplayName: null[string](), Status: null[string]()}), "display_name status", "null")
	f.wantFields(change(ProviderChange{DisplayName: field(""), Status: field("gone")}), "display_name status", "wrong values")
	f.wantErr(change(ProviderChange{}), nil, "no field")
	f.wantErr(change(ProviderChange{DisplayName: field(" Example One"), Status: field("active")}), nil, "the same values")
	f.want(f.recorded(), "null", "audit of refusals and of no change")
	f.wantErr(change(ProviderChange{DisplayName: field(" Renamed ")}), nil, "rename")
	f.want(f.recorded(), `provider.updated provider ID {"display_name": "Example One"} -> {"display_name": "Renamed"}`, "audit of a name")
	f.wantErr(change(ProviderChange{DisplayName: field("Again"), Status: field("disabled")}), nil, "both")
	f.want(f.recorded(), `provider.updated provider ID {"status": "active", "display_name": "Renamed"} -> {"status": "disabled", "display_name": "Again"}`, "audit of both")

	got, err := f.Provider(t.Context(), p.ID)
	f.wantErr(err, nil, "one")
	f.want(got.DisplayName+got.Status, "Againdisabled", "stored")
	_, err = f.Provider(t.Context(), ids.New())
	f.wantErr(err, problem.NotFound, "an unknown id")
	_, err = f.UpdateProvider(t.Context(), client, f.editor, ids.New(), ProviderChange{Status: field("active")})
	f.wantErr(err, problem.NotFound, "change an unknown id")
	last := f.newProvider("last")
	first, err := f.Providers(t.Context(), "", webapi.Page{Limit: 1, Before: uuid.Max})
	f.wantErr(err, nil, "first page")
	f.want(len(first.Data) == 1 && first.Data[0].ID == last.ID && first.NextCursor != nil, true, "the newest first, and another page")
	second, err := f.Providers(t.Context(), "", webapi.Page{Limit: 1, Before: last.ID})
	f.wantErr(err, nil, "second page")
	f.want(second.Data[0].ID, p.ID, "second page")
	disabled, err := f.Providers(t.Context(), "disabled", all)
	f.wantErr(err, nil, "filter")
	f.want(len(disabled.Data) == 1 && disabled.Data[0].ID == p.ID, true, "disabled providers")
	if got := f.one("SELECT count(*) FROM audit_logs WHERE action LIKE '%viewed' OR action LIKE '%listed'"); got != "0" {
		t.Errorf("reading the catalog wrote %s audit rows", got)
	}
}

// Disabling a provider stops the routes of all its models, and no other one. Enabling it starts none.
func TestDisablingAProviderStopsItsRoutes(t *testing.T) {
	f := setupCatalog(t)
	p, _, _, one := f.serving("one")
	_, _, _, other := f.serving("other")
	pm, m := f.newProviderModel(p, "up-two"), f.newModel("two")
	two := f.newRoute(m, pm)
	never := f.newRoute(f.newModel("never"), pm)
	f.verify(pm.ID)
	f.probe(two.ID, "")
	f.wantErr(f.setRoute(two.ID, "active"), nil, "the second route")
	f.recorded()

	u, err := f.UpdateProvider(t.Context(), client, f.editor, p.ID, ProviderChange{Status: field("disabled")})
	f.wantErr(err, nil, "disable")
	f.want(u.Status, "disabled", "answer")
	want := []uuid.UUID{one.ID, two.ID}
	if !slices.Equal(u.StoppedRoutes, want) {
		t.Errorf("stopped %v, want %v", u.StoppedRoutes, want)
	}
	f.want(f.recorded(), `provider.updated provider one {"status": "active"} -> {"status": "disabled", "stopped_routes": ["route of one to up-one", "route of two to up-two"]}`, "audit")
	f.want(f.routeStatus(one.ID)+f.routeStatus(two.ID)+f.routeStatus(never.ID)+f.routeStatus(other.ID), "disableddisableddisabledactive", "routes")

	u, err = f.UpdateProvider(t.Context(), client, f.editor, p.ID, ProviderChange{Status: field("active")})
	f.wantErr(err, nil, "enable")
	f.want(len(u.StoppedRoutes), 0, "nothing stops")
	f.want(f.routeStatus(one.ID), "disabled", "nothing starts")
	text, _ := json.Marshal(u)
	f.want(strings.Contains(string(text), `"stopped_routes":[]`), true, "an empty list, not null")
	f.wantErr(f.setRoute(one.ID, "active"), nil, "a person starts it, while the probe is young enough")
}

func TestCreateProviderModel(t *testing.T) {
	f := setupCatalog(t)
	p := f.newProvider("p")
	f.recorded()
	good := func() NewProviderModel {
		return NewProviderModel{ProviderID: p.ID.String(), UpstreamModelID: "Example/Model:1", Modality: "chat", MaxOutputTokens: number(16), DefaultOutputCap: number(16)}
	}
	for what, c := range map[string]struct {
		change func(*NewProviderModel)
		fields string
	}{
		"nothing":               {func(m *NewProviderModel) { *m = NewProviderModel{} }, "provider_id upstream_model_id modality"},
		"no id":                 {func(m *NewProviderModel) { m.ProviderID = strings.ReplaceAll(p.ID.String(), "-", "") }, "provider_id"},
		"an unknown provider":   {func(m *NewProviderModel) { m.ProviderID = ids.New().String() }, "provider_id"},
		"a space":               {func(m *NewProviderModel) { m.UpstreamModelID = "a b" }, "upstream_model_id"},
		"too long":              {func(m *NewProviderModel) { m.UpstreamModelID = strings.Repeat("a", 201) }, "upstream_model_id"},
		"another modality":      {func(m *NewProviderModel) { m.Modality = "image" }, "modality"},
		"no window":             {func(m *NewProviderModel) { m.ContextWindow = number(0) }, "context_window"},
		"too large":             {func(m *NewProviderModel) { m.ContextWindow = number(1 << 31) }, "context_window"},
		"below the lowest cap":  {func(m *NewProviderModel) { m.MaxOutputTokens, m.DefaultOutputCap = number(15), number(15) }, "max_output_tokens default_output_cap"},
		"no limits":             {func(m *NewProviderModel) { m.MaxOutputTokens, m.DefaultOutputCap = nil, nil }, "max_output_tokens default_output_cap"},
		"above the largest":     {func(m *NewProviderModel) { m.DefaultOutputCap = number(17) }, "default_output_cap"},
		"an embedding with cap": {func(m *NewProviderModel) { m.Modality = "embedding" }, "max_output_tokens default_output_cap"},
		"capabilities null":     {func(m *NewProviderModel) { m.Capabilities = null[json.RawMessage]() }, "capabilities"},
	} {
		in := good()
		c.change(&in)
		_, err := f.CreateProviderModel(t.Context(), client, f.editor, nil, in)
		f.wantFields(err, c.fields, what)
	}
	for text, fields := range map[string]string{
		`[]`: "capabilities", `"tools"`: "capabilities", `{"tools": null}`: "capabilities", `{"batch": true}`: "capabilities", `{"logprobs": false}`: "capabilities",
		`{"tools": "yes"}`: "capabilities.tools", `{"vision": true}`: "capabilities.vision", `{"forced_tool_choice": true}`: "capabilities.forced_tool_choice",
		`{"image_input_tokens": 0}`: "capabilities.image_input_tokens", `{"image_input_tokens": 100001}`: "capabilities.image_input_tokens",
		`{"image_input_tokens": 1.5}`: "capabilities.image_input_tokens", `{"reasoning_efforts": ["lots"]}`: "capabilities.reasoning_efforts",
		`{"reasoning_efforts": ["low", "low"]}`: "capabilities.reasoning_efforts", `{"reasoning_efforts": "low"}`: "capabilities.reasoning_efforts",
	} {
		in := good()
		in.Capabilities = raw(text)
		_, err := f.CreateProviderModel(t.Context(), client, f.editor, nil, in)
		f.wantFields(err, fields, text)
	}
	f.want(f.recorded(), "null", "audit of refusals")

	in := good()
	in.Capabilities = raw(`{"tools": true, "streaming": false, "reasoning_efforts": ["high", "low"], "prompt_caching": true, "vision": true, "image_input_tokens": 100000, "forced_tool_choice": true}`)
	m, err := f.CreateProviderModel(t.Context(), client, f.editor, nil, in)
	f.wantErr(err, nil, "create")
	f.call(m.ID, "ID")
	f.call(p.ID, "P")
	if m.ProviderSlug != "p" || m.UpstreamModelID != "Example/Model:1" || m.ContextWindow != nil || m.Status != "active" || m.CapVerified || m.UsageReliability != "unverified" {
		t.Errorf("got %+v", m)
	}
	f.want(string(m.Capabilities), `{"tools": true, "vision": true, "prompt_caching": true, "reasoning_efforts": ["low", "high"], "forced_tool_choice": true, "image_input_tokens": 100000}`, "stored")
	f.want(strings.HasPrefix(f.recorded(), `provider_model.created provider_model ID -> {"status": "active", "modality": "chat", "provider_id": "p", "cap_verified": false, `), true, "audit")
	_, err = f.CreateProviderModel(t.Context(), client, f.editor, nil, in)
	f.wantErr(err, problem.Conflict, "the same model again")
	embedding, err := f.CreateProviderModel(t.Context(), client, f.editor, nil, NewProviderModel{ProviderID: p.ID.String(), UpstreamModelID: "e", Modality: "embedding", ContextWindow: number(8192)})
	f.wantErr(err, nil, "an embedding model")
	f.want(string(embedding.Capabilities), "{}", "no capabilities")

	for _, c := range []struct {
		filter ProviderModelFilter
		want   []uuid.UUID
	}{
		{ProviderModelFilter{ProviderID: &p.ID}, []uuid.UUID{embedding.ID, m.ID}},
		{ProviderModelFilter{Modality: "embedding"}, []uuid.UUID{embedding.ID}},
		{ProviderModelFilter{ProviderID: &p.ID, Modality: "chat", Status: "active"}, []uuid.UUID{m.ID}},
		{ProviderModelFilter{ProviderID: &p.ID, Status: "disabled"}, nil},
	} {
		list, err := f.ProviderModels(t.Context(), c.filter, all)
		f.wantErr(err, nil, "list")
		got := []uuid.UUID{}
		for _, m := range list.Data {
			got = append(got, m.ID)
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%+v: got %v, want %v", c.filter, got, c.want)
		}
	}
	_, err = f.ProviderModel(t.Context(), ids.New())
	f.wantErr(err, problem.NotFound, "an unknown id")
}

func TestUpdateProviderModelRefusals(t *testing.T) {
	f := setupCatalog(t)
	pm := f.newProviderModel(f.newProvider("p"), "m")
	f.recorded()
	for what, c := range map[string]struct {
		in     ProviderModelChange
		fields string
	}{
		"no reason":                     {ProviderModelChange{Status: field("disabled")}, "reason"},
		"a short reason":                {ProviderModelChange{Status: field("disabled"), Reason: " too short  "}, "reason"},
		"a long reason":                 {ProviderModelChange{Status: field("disabled"), Reason: strings.Repeat("r", 1001)}, "reason"},
		"null":                          {ProviderModelChange{Modality: null[string](), Capabilities: null[json.RawMessage](), UsageReliability: null[string](), CapVerified: null[bool](), Status: null[string](), Reason: why}, "modality capabilities usage_reliability cap_verified status"},
		"wrong values":                  {ProviderModelChange{Modality: field("x"), ContextWindow: field(int64(0)), UsageReliability: field("yes"), Status: field("x"), Reason: why}, "modality context_window usage_reliability status"},
		"no limit for chat":             {ProviderModelChange{MaxOutputTokens: null[int64](), Reason: why}, "max_output_tokens"},
		"a limit below the default":     {ProviderModelChange{MaxOutputTokens: field(int64(100)), Reason: why}, "default_output_cap"},
		"a default above the limit":     {ProviderModelChange{DefaultOutputCap: field(int64(4097)), Reason: why}, "default_output_cap"},
		"an embedding with its limits":  {ProviderModelChange{Modality: field("embedding"), Reason: why}, "max_output_tokens default_output_cap"},
		"both flags":                    {ProviderModelChange{UsageReliability: field("verified"), CapVerified: field(true), SeenUpdatedAt: f.seen(pm.ID), Reason: why}, "cap_verified"},
		"the cap and a flag taken back": {ProviderModelChange{UsageReliability: field("unverified"), CapVerified: field(true), SeenUpdatedAt: f.seen(pm.ID), Reason: why}, "usage_reliability"},
		"the cap, as nobody read it":    {ProviderModelChange{CapVerified: field(true), Reason: why}, "seen_updated_at"},
		"the usage, as nobody read it":  {ProviderModelChange{UsageReliability: field("verified"), Reason: why}, "seen_updated_at"},
		"read at no time":               {ProviderModelChange{Status: field("disabled"), SeenUpdatedAt: field("yesterday"), Reason: why}, "seen_updated_at"},
		"read at null":                  {ProviderModelChange{CapVerified: field(true), SeenUpdatedAt: null[string](), Reason: why}, "seen_updated_at"},
		"the usage with other fields": {ProviderModelChange{UsageReliability: field("verified"), ContextWindow: null[int64](), MaxOutputTokens: field(int64(4096)),
			DefaultOutputCap: field(int64(16)), Capabilities: raw("{}"), Status: field("active"), Modality: field("chat"), SeenUpdatedAt: f.seen(pm.ID), Reason: why},
			"modality context_window max_output_tokens default_output_cap capabilities status"},
	} {
		_, err := f.UpdateProviderModel(t.Context(), client, f.editor, pm.ID, c.in)
		f.wantFields(err, c.fields, what)
	}
	_, err := f.UpdateProviderModel(t.Context(), client, f.editor, ids.New(), ProviderModelChange{CapVerified: field(true), SeenUpdatedAt: f.seen(pm.ID), Reason: why})
	f.wantErr(err, problem.NotFound, "an unknown id")
	same, err := f.UpdateProviderModel(t.Context(), client, f.editor, pm.ID, ProviderModelChange{
		Modality: field("chat"), ContextWindow: null[int64](), CapVerified: field(false), Reason: why,
		Capabilities: raw(`{"image_input_tokens": 500, "tools": false, "vision": true, "streaming": true, "reasoning_efforts": ["low"]}`),
	})
	f.wantErr(err, nil, "the same values")
	f.want(same.UpdatedAt, pm.UpdatedAt, "nothing is written")
	f.want(f.recorded(), "null", "audit of refusals and of no change")
	f.want(f.one("SELECT concat(cap_verified, usage_reliability, status, max_output_tokens) FROM provider_models WHERE id = $1", pm.ID), "funverifiedactive4096", "stored")
}

// A verification says something about the values that the person has read. What came since is not verified,
// not even when it does not take the flags back.
func TestAVerificationHoldsForWhatWasRead(t *testing.T) {
	f := setupCatalog(t)
	pm := f.newProviderModel(f.newProvider("p"), "m")
	change := func(in ProviderModelChange) (ProviderModel, error) {
		t.Helper()
		in.Reason = why
		u, err := f.UpdateProviderModel(t.Context(), client, f.editor, pm.ID, in)
		return u.ProviderModel, err
	}
	at := func(m ProviderModel) webapi.Field[string] { return field(m.UpdatedAt.Format(time.RFC3339Nano)) }
	flags := func(want, what string) {
		t.Helper()
		f.want(f.one("SELECT concat(cap_verified, ' ', usage_reliability) FROM provider_models WHERE id = $1", pm.ID), want, what)
	}

	lower, err := change(ProviderModelChange{MaxOutputTokens: field(int64(2048))})
	f.wantErr(err, nil, "somebody lowers a limit meanwhile")
	f.recorded()
	_, err = change(ProviderModelChange{CapVerified: field(true), SeenUpdatedAt: at(pm)})
	f.wantErr(err, problem.Conflict, "the cap of the old values")
	_, err = change(ProviderModelChange{UsageReliability: field("verified"), SeenUpdatedAt: at(pm)})
	f.wantErr(err, problem.Conflict, "the usage of the old values")
	_, err = change(ProviderModelChange{ContextWindow: field(int64(9000)), SeenUpdatedAt: at(pm)})
	f.wantErr(err, problem.Conflict, "another change of the old values")
	_, err = change(ProviderModelChange{MaxOutputTokens: field(int64(2048)), SeenUpdatedAt: at(pm)})
	f.wantErr(err, problem.Conflict, "a change that would change nothing")
	flags("f unverified", "after the refusals")
	f.want(f.recorded(), "null", "audit of the refusals")

	// Another way to write the same time. One verification after the other, each as the one before left it.
	dhaka := field(lower.UpdatedAt.In(time.FixedZone("", 6*60*60)).Format(time.RFC3339Nano))
	usage, err := change(ProviderModelChange{UsageReliability: field("verified"), SeenUpdatedAt: dhaka})
	f.wantErr(err, nil, "verify the usage")
	f.want(strings.Contains(f.recorded(), "seen"), false, "the audit row names the time that was read")
	_, err = change(ProviderModelChange{CapVerified: field(true), SeenUpdatedAt: at(usage)})
	f.wantErr(err, nil, "verify the cap")
	flags("t verified", "both")

	// The platform found that the cap does not hold, between the reading and the verification: also when the
	// cap was not verified then, so that nothing else tells.
	read, err := change(ProviderModelChange{CapVerified: field(false)})
	f.wantErr(err, nil, "take the cap back")
	if _, err := f.worker.Exec(t.Context(), "SELECT withdraw_output_cap($1, 'output_above_cap')", pm.ID); err != nil {
		t.Fatal(err)
	}
	_, err = change(ProviderModelChange{CapVerified: field(true), SeenUpdatedAt: at(read)})
	f.wantErr(err, problem.Conflict, "verify the cap after the finding")
	flags("f verified", "after the finding")
	_, err = change(ProviderModelChange{Status: field("disabled")})
	f.wantErr(err, nil, "stopping needs no time")
}

// Each kind of widening takes the verification back and stops the active route; what allows less does
// not. The answer and the audit row show it.
func TestWhatIsVerifiedHoldsForItsValues(t *testing.T) {
	f := setupCatalog(t)
	_, pm, _, r := f.serving("m")
	for _, c := range []struct {
		what  string
		in    ProviderModelChange
		stops bool
	}{
		{"another window", ProviderModelChange{ContextWindow: field(int64(9000))}, false},
		{"a lower limit", ProviderModelChange{MaxOutputTokens: field(int64(2048))}, false},
		{"a higher limit", ProviderModelChange{MaxOutputTokens: field(int64(2049))}, true},
		{"another default", ProviderModelChange{DefaultOutputCap: field(int64(2049))}, false},
		{"fewer capabilities", ProviderModelChange{Capabilities: raw(`{"vision": true, "image_input_tokens": 500, "reasoning_efforts": ["low"]}`)}, false},
		{"a new capability", ProviderModelChange{Capabilities: raw(`{"tools": true, "vision": true, "image_input_tokens": 500, "reasoning_efforts": ["low"]}`)}, true},
		{"caching is only shown", ProviderModelChange{Capabilities: raw(`{"tools": true, "vision": true, "image_input_tokens": 500, "reasoning_efforts": ["low"], "prompt_caching": true}`)}, false},
		{"images count more", ProviderModelChange{Capabilities: raw(`{"tools": true, "vision": true, "image_input_tokens": 501, "reasoning_efforts": ["low"]}`)}, false},
		{"images count less", ProviderModelChange{Capabilities: raw(`{"tools": true, "vision": true, "image_input_tokens": 500, "reasoning_efforts": ["low"]}`)}, true},
		{"another effort", ProviderModelChange{Capabilities: raw(`{"tools": true, "vision": true, "image_input_tokens": 500, "reasoning_efforts": ["low", "high"]}`)}, true},
		{"nothing at all", ProviderModelChange{Capabilities: raw(`{}`)}, false},
		{"a count again", ProviderModelChange{Capabilities: raw(`{"image_input_tokens": 9}`)}, true},
		{"the usage is not reliable", ProviderModelChange{UsageReliability: field("unverified")}, true},
		{"the cap does not hold", ProviderModelChange{CapVerified: field(false)}, true},
		{"deprecated", ProviderModelChange{Status: field("deprecated")}, false},
		{"active again", ProviderModelChange{Status: field("active")}, false},
		{"disabled", ProviderModelChange{Status: field("disabled")}, true},
		{"enabled", ProviderModelChange{Status: field("active")}, false},
		{"another modality", ProviderModelChange{Modality: field("embedding"), MaxOutputTokens: null[int64](), DefaultOutputCap: null[int64]()}, true},
	} {
		c.in.Reason = why
		wasActive := f.routeStatus(r.ID) == "active"
		u, err := f.UpdateProviderModel(t.Context(), client, f.editor, pm.ID, c.in)
		f.wantErr(err, nil, c.what)
		row := f.recorded()
		f.want(len(u.StoppedRoutes) == 1, c.stops && wasActive, c.what+": stopped routes in the answer")
		f.want(strings.Contains(row, `"stopped_routes": ["route of m to up-m"]`), c.stops, c.what+": in the audit row "+row)
		f.want(strings.HasPrefix(row, "provider_model.updated provider_model up-m {") && strings.Contains(row, `"reason": "`+why+`"`), true, c.what+": audit row "+row)
		f.want(f.routeStatus(r.ID) == "active", wasActive && !c.stops, c.what+": the route")
		if c.stops && c.what != "another modality" {
			if !u.CapVerified || u.UsageReliability != "verified" {
				f.wantErr(f.setRoute(r.ID, "active"), problem.Unmet([]string{"x"}), c.what+": start it again")
				if !u.CapVerified {
					_, err := f.UpdateProviderModel(t.Context(), client, f.editor, pm.ID, ProviderModelChange{CapVerified: field(true), SeenUpdatedAt: f.seen(pm.ID), Reason: why})
					f.wantErr(err, nil, "verify the cap")
				}
				if u.UsageReliability != "verified" {
					_, err := f.UpdateProviderModel(t.Context(), client, f.editor, pm.ID, ProviderModelChange{UsageReliability: field("verified"), SeenUpdatedAt: f.seen(pm.ID), Reason: why})
					f.wantErr(err, nil, "verify the usage")
				}
			}
			if u.Status == "active" {
				f.want(f.routeStatus(r.ID), "disabled", c.what+": verifying starts nothing")
				f.wantErr(f.setRoute(r.ID, "active"), nil, c.what+": start it")
			}
		}
		if c.what == "enabled" {
			f.wantErr(f.setRoute(r.ID, "active"), nil, "start it")
		}
		f.recorded()
	}
	// What the audit row says about a widening: both flags as they were and as they are.
	f.wantErr(func() error {
		_, err := f.UpdateProviderModel(t.Context(), client, f.editor, pm.ID, ProviderModelChange{Modality: field("chat"), MaxOutputTokens: field(int64(100)), DefaultOutputCap: field(int64(50)), Reason: why})
		return err
	}(), nil, "a chat model again")
	f.verify(pm.ID)
	f.recorded()
	_, err := f.UpdateProviderModel(t.Context(), client, f.editor, pm.ID, ProviderModelChange{MaxOutputTokens: field(int64(200)), Reason: why})
	f.wantErr(err, nil, "a higher limit")
	f.want(f.recorded(), `provider_model.updated provider_model up-m {"cap_verified": true, "max_output_tokens": 100, "usage_reliability": "verified"} -> {"reason": "`+why+
		`", "cap_verified": false, "max_output_tokens": 200, "usage_reliability": "unverified"}`, "audit")
}

// A row that an administrator of the database damaged can be seen, stopped and corrected.
func TestARowThatCoreCannotReadCanBeCorrected(t *testing.T) {
	f := setupCatalog(t)
	_, pm, _, r := f.serving("m")
	f.exec("ALTER TABLE provider_models DISABLE TRIGGER USER")
	f.exec(`UPDATE provider_models SET capabilities = '{"tools": "yes"}' WHERE id = $1`, pm.ID)
	f.exec("ALTER TABLE provider_models ENABLE TRIGGER USER")
	got, err := f.ProviderModel(t.Context(), pm.ID)
	f.wantErr(err, nil, "read")
	f.want(string(got.Capabilities), `{"tools": "yes"}`, "as it is stored")
	u, err := f.UpdateProviderModel(t.Context(), client, f.editor, pm.ID, ProviderModelChange{Status: field("disabled"), Reason: why})
	f.wantErr(err, nil, "stop")
	f.want(len(u.StoppedRoutes), 1, "stopped routes")
	f.want(f.routeStatus(r.ID), "disabled", "the route")
	u, err = f.UpdateProviderModel(t.Context(), client, f.editor, pm.ID, ProviderModelChange{Capabilities: raw("{}"), Reason: why})
	f.wantErr(err, nil, "correct")
	f.want(string(u.Capabilities), "{}", "corrected")
}

func TestModels(t *testing.T) {
	f := setupCatalog(t)
	good := NewModel{Slug: "example/model-1.5", DisplayName: " Example ", Modality: "chat", Visibility: "public"}
	for _, slug := range []string{"", "A", "a b", "/a", "a/", "a/b/c", "a//b", "a--b", "a.-b", "-a", "a_", "a\n", "ä", "a:b", strings.Repeat("a", 129)} {
		in := good
		in.Slug = slug
		_, err := f.CreateModel(t.Context(), client, f.editor, nil, in)
		f.wantFields(err, "slug", fmt.Sprintf("%q", slug))
	}
	long := strings.Repeat("d", 2001)
	_, err := f.CreateModel(t.Context(), client, f.editor, nil, NewModel{Slug: "a", Description: &long, Family: &long})
	f.wantFields(err, "display_name description family modality visibility", "wrong values")
	f.want(f.recorded(), "null", "audit of refusals")
	text, empty := " About it ", " "
	good.Description, good.Family = &text, &empty
	m, err := f.CreateModel(t.Context(), client, f.editor, nil, good)
	f.wantErr(err, nil, "create")
	f.call(m.ID, "ID")
	if m.Status != "draft" || m.DisplayName != "Example" || *m.Description != "About it" || m.Family != nil {
		t.Errorf("got %+v", m)
	}
	f.want(f.recorded(), `model.created model ID -> {"slug": "example/model-1.5", "family": null, "status": "draft", "modality": "chat", "visibility": "public", "description": "About it", "display_name": "Example"}`, "audit")
	_, err = f.CreateModel(t.Context(), client, f.editor, nil, good)
	f.wantErr(err, problem.Conflict, "a taken slug")
	longest := good
	longest.Slug = strings.Repeat("a", 128)
	_, err = f.CreateModel(t.Context(), client, f.editor, nil, longest)
	f.wantErr(err, nil, "the longest slug")
	f.recorded()

	change := func(in ModelChange) error {
		_, err := f.UpdateModel(t.Context(), client, f.editor, m.ID, in)
		return err
	}
	f.wantFields(change(ModelChange{DisplayName: null[string](), Visibility: null[string](), Status: null[string]()}), "display_name visibility status", "null")
	f.wantFields(change(ModelChange{DisplayName: field(""), Description: field(long), Visibility: field("x"), Status: field("x")}), "display_name description visibility status", "wrong values")
	f.wantUnmet(change(ModelChange{Status: field("active"), DisplayName: field("not stored")}), "no_active_route", "start without a route")
	f.wantErr(change(ModelChange{Status: field("deprecated")}), problem.Conflict, "a draft becomes deprecated")
	f.wantErr(change(ModelChange{}), nil, "no field")
	f.wantErr(change(ModelChange{Description: field("About it "), Family: field("")}), nil, "the same values")
	f.want(f.recorded(), "null", "audit of refusals and of no change")
	f.wantErr(change(ModelChange{Description: null[string](), Family: field("Fam"), Visibility: field("private"), Status: field("disabled")}), nil, "change")
	f.want(f.recorded(), `model.updated model ID {"family": null, "status": "draft", "visibility": "public", "description": "About it"} -> {"family": "Fam", "status": "disabled", "visibility": "private", "description": null}`, "audit")
	_, err = f.UpdateModel(t.Context(), client, f.editor, ids.New(), ModelChange{Status: field("disabled")})
	f.wantErr(err, problem.NotFound, "an unknown id")
	_, err = f.Model(t.Context(), ids.New())
	f.wantErr(err, problem.NotFound, "an unknown id")

	list, err := f.Models(t.Context(), ModelFilter{Status: "disabled", Modality: "chat", Visibility: "private"}, all)
	f.wantErr(err, nil, "list")
	f.want(len(list.Data) == 1 && list.Data[0].ID == m.ID, true, "filters")
	for _, none := range []ModelFilter{{Modality: "embedding"}, {Status: "deprecated"}, {Status: "disabled", Visibility: "public"}} {
		list, err := f.Models(t.Context(), none, all)
		f.wantErr(err, nil, "list")
		f.want(len(list.Data), 0, fmt.Sprint(none))
	}
}

// From a draft to deprecated and back, with the routes and the reasons that staff see.
func TestTheLifeOfAModel(t *testing.T) {
	f := setupCatalog(t)
	_, pm, m, r := f.serving("m")
	status := func(want string) error {
		_, err := f.UpdateModel(t.Context(), client, f.editor, m.ID, ModelChange{Status: field(want)})
		return err
	}
	unmet := func() string {
		d, err := f.Model(t.Context(), m.ID)
		f.wantErr(err, nil, "one")
		if len(d.Routes) == 0 || d.Unmet == nil {
			t.Errorf("got %+v", d)
		}
		return strings.Join(d.Unmet, " ")
	}
	f.want(unmet(), "", "an active model")
	for _, step := range []string{"deprecated", "active", "disabled", "active", "draft", "active", "deprecated"} {
		f.wantErr(status(step), nil, step)
	}
	f.recorded()
	f.probe(r.ID, "timeout")
	f.want(unmet(), "probe_failed", "the last check failed, and the model is still served")
	f.want(f.routeStatus(r.ID), "active", "the route")
	f.wantUnmet(status("active"), "probe_failed", "back to active")
	other := f.newRoute(m, f.newProviderModel(f.newProvider("p2"), "up2"))
	f.wantErr(f.setRoute(r.ID, "disabled"), nil, "stop the route")
	f.want(unmet(), "no_active_route", "without a route")
	d, err := f.Model(t.Context(), m.ID)
	f.wantErr(err, nil, "one")
	f.want(len(d.Routes) == 2 && d.Routes[0].ID == other.ID && d.Routes[1].ID == r.ID, true, "both routes, newest first")
	f.want(strings.Join(d.Routes[0].Unmet, " "), "usage_not_verified cap_not_verified route_not_probed", "what the new route needs")
	f.wantErr(status("disabled"), nil, "stopping is always possible")
	f.wantUnmet(status("active"), "no_active_route", "start")

	// A withdrawal while the model starts: the words come from the trigger then, and they are the same.
	f.probe(r.ID, "")
	f.wantErr(f.setRoute(r.ID, "active"), nil, "start the route")
	f.exec("ALTER TABLE provider_models DISABLE TRIGGER USER")
	f.exec("UPDATE provider_models SET cap_verified = false, usage_reliability = 'unverified' WHERE id = $1", pm.ID)
	f.exec("ALTER TABLE provider_models ENABLE TRIGGER USER")
	_, err = f.pool.Exec(t.Context(), "UPDATE models SET status = 'active' WHERE id = $1", m.ID)
	f.wantUnmet(refused("start", err), "usage_not_verified cap_not_verified", "the refusal of the trigger")
	f.exec("UPDATE model_routes SET status = 'disabled' WHERE id = $1", r.ID)
	_, err = f.pool.Exec(t.Context(), "UPDATE model_routes SET status = 'active' WHERE id = $1", r.ID)
	f.wantUnmet(refused("start", err), "usage_not_verified cap_not_verified", "the refusal of the trigger for a route")
}

func TestCreateRoute(t *testing.T) {
	f := setupCatalog(t)
	pm, m := f.newProviderModel(f.newProvider("p"), "up"), f.newModel("m")
	f.recorded()
	create := func(in NewRoute) (Route, error) { return f.CreateRoute(t.Context(), client, f.editor, nil, in) }
	good := NewRoute{ModelID: m.ID.String(), ProviderModelID: pm.ID.String()}
	unknown := ids.New().String()
	for what, c := range map[string]struct {
		in     NewRoute
		fields string
	}{
		"nothing":      {NewRoute{}, "model_id provider_model_id"},
		"no ids":       {NewRoute{ModelID: "x", ProviderModelID: "y", GatewayProfileID: field("z")}, "model_id provider_model_id gateway_profile_id"},
		"unknown ids":  {NewRoute{ModelID: unknown, ProviderModelID: unknown, GatewayProfileID: field(unknown)}, "model_id provider_model_id gateway_profile_id"},
		"null profile": {NewRoute{ModelID: good.ModelID, ProviderModelID: good.ProviderModelID, GatewayProfileID: null[string]()}, "gateway_profile_id"},
	} {
		_, err := create(c.in)
		f.wantFields(err, c.fields, what)
	}
	embedding, err := f.CreateModel(t.Context(), client, f.editor, nil, NewModel{Slug: "e", DisplayName: "e", Modality: "embedding", Visibility: "public"})
	f.wantErr(err, nil, "an embedding model")
	f.recorded()
	_, err = create(NewRoute{ModelID: embedding.ID.String(), ProviderModelID: good.ProviderModelID})
	f.wantErr(err, problem.Conflict, "another modality")
	f.want(f.recorded(), "null", "audit of refusals")

	r, err := create(good)
	f.wantErr(err, nil, "create")
	profile := f.one("SELECT id FROM gateway_profiles WHERE name = 'managed-default'")
	f.call(r.ID, "ID")
	f.names = append(f.names, profile, "PROFILE")
	if r.ModelSlug != "m" || r.ProviderSlug != "p" || r.UpstreamModelID != "up" || r.GatewayProfile != "managed-default" || r.GatewayProfileID.String() != profile ||
		r.Status != "disabled" || r.Probe != nil || r.LastProbeAt != nil || strings.Join(r.Unmet, " ") != "usage_not_verified cap_not_verified route_not_probed" {
		t.Errorf("got %+v", r)
	}
	f.want(f.recorded(), `model_route.created model_route ID -> {"status": "disabled", "model_id": "m", "provider_model_id": "up", "gateway_profile_id": "PROFILE"}`, "audit")
	good.GatewayProfileID = field(profile)
	again, err := create(good)
	f.wantErr(err, nil, "the same target again")

	for _, c := range []struct {
		filter RouteFilter
		want   []uuid.UUID
	}{
		{RouteFilter{ModelID: &m.ID}, []uuid.UUID{again.ID, r.ID}}, {RouteFilter{ProviderModelID: &pm.ID, Status: "disabled"}, []uuid.UUID{again.ID, r.ID}},
		{RouteFilter{ModelID: &pm.ID}, nil}, {RouteFilter{ModelID: &m.ID, Status: "active"}, nil},
	} {
		list, err := f.Routes(t.Context(), c.filter, all)
		f.wantErr(err, nil, "list")
		got := []uuid.UUID{}
		for _, r := range list.Data {
			got = append(got, r.ID)
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%+v: got %v, want %v", c.filter, got, c.want)
		}
	}
	_, err = f.Route(t.Context(), ids.New())
	f.wantErr(err, problem.NotFound, "an unknown id")
	f.exec("UPDATE gateway_profiles SET status = 'disabled'")
	good.GatewayProfileID = webapi.Field[string]{}
	_, err = create(good)
	f.wantFields(err, "gateway_profile_id", "no managed profile to choose")
}

// Exit criterion 1: a route starts only when every condition holds, and the answer names all that do not.
func TestARouteStartsOnlyWhenItIsFit(t *testing.T) {
	f := setupCatalog(t)
	p, pm, m, r := f.serving("m")
	stop := func() { f.Helper(); f.wantErr(f.setRoute(r.ID, "disabled"), nil, "stop") }
	stop()
	f.want(f.recorded(), `model_route.updated model_route route of m to up-m {"status": "active"} -> {"status": "disabled"}`, "audit of a stop")
	stop()
	f.want(f.recorded(), "null", "audit of no change")
	for _, c := range []struct{ what, away, back, words string }{
		{"provider", "UPDATE providers SET status = 'disabled' WHERE id = $1", "UPDATE providers SET status = 'active' WHERE id = $1", "provider_disabled"},
		{"provider model", "UPDATE provider_models SET status = 'disabled' WHERE provider_id = $1", "UPDATE provider_models SET status = 'active' WHERE provider_id = $1", "provider_model_disabled"},
		{"a deprecated one", "UPDATE provider_models SET status = 'deprecated' WHERE provider_id = $1", "UPDATE provider_models SET status = 'active' WHERE provider_id = $1", "provider_model_disabled"},
		{"profile", "UPDATE gateway_profiles SET status = CASE WHEN $1::uuid IS NULL THEN status ELSE 'disabled' END", "UPDATE gateway_profiles SET status = CASE WHEN $1::uuid IS NULL THEN status ELSE 'active' END", "profile_disabled"},
		{"modality", "UPDATE provider_models SET modality = 'embedding' WHERE provider_id = $1", "UPDATE provider_models SET modality = 'chat' WHERE provider_id = $1", "modality_differs usage_not_verified cap_not_verified"},
		{"usage", "UPDATE provider_models SET usage_reliability = 'unverified' WHERE provider_id = $1", "SELECT $1::uuid", "usage_not_verified"},
		{"cap", "UPDATE provider_models SET cap_verified = false WHERE provider_id = $1", "SELECT $1::uuid", "cap_not_verified"},
		{"no check", "UPDATE model_routes SET last_probe_at = NULL, last_probe_status = NULL WHERE provider_model_id IN (SELECT id FROM provider_models WHERE provider_id = $1)", "SELECT $1::uuid", "route_not_probed"},
		{"an old check", "UPDATE model_routes SET last_probe_at = now() - interval '1 hour' WHERE provider_model_id IN (SELECT id FROM provider_models WHERE provider_id = $1)", "SELECT $1::uuid", "probe_outdated"},
		{"a failed check", "UPDATE model_routes SET last_probe_status = 'failed', last_probe_error = 'timeout' WHERE provider_model_id IN (SELECT id FROM provider_models WHERE provider_id = $1)", "SELECT $1::uuid", "probe_failed"},
		{"several", "UPDATE provider_models SET cap_verified = false, usage_reliability = 'unverified', status = 'disabled' WHERE provider_id = $1", "UPDATE provider_models SET status = 'active' WHERE provider_id = $1", "provider_model_disabled usage_not_verified cap_not_verified"},
	} {
		f.exec(c.away, p.ID)
		f.wantUnmet(f.setRoute(r.ID, "active"), c.words, c.what)
		f.want(f.routeStatus(r.ID), "disabled", c.what+": stored")
		seen, err := f.Route(t.Context(), r.ID)
		f.wantErr(err, nil, "one")
		f.want(strings.Join(seen.Unmet, " "), c.words, c.what+": shown before anybody tries")
		f.want(f.recorded(), "null", c.what+": audit of a refusal")
		f.exec(c.back, p.ID)
		f.exec("UPDATE provider_models SET cap_verified = true, usage_reliability = 'verified' WHERE provider_id = $1", p.ID)
		f.exec("UPDATE model_routes SET last_probe_at = now(), last_probe_status = 'passed', last_probe_error = NULL WHERE id = $1", r.ID)
		f.wantErr(f.setRoute(r.ID, "active"), nil, c.what+": back again")
		f.want(f.recorded(), `model_route.updated model_route route of m to up-m {"status": "disabled"} -> {"status": "active"}`, "audit of a start")
		stop()
		f.recorded()
	}

	// One active route for a model.
	f.wantErr(f.setRoute(r.ID, "active"), nil, "start")
	beside := f.newRoute(m, pm)
	f.wantUnmet(f.setRoute(beside.ID, "active"), "route_not_probed", "beside the active one, unfit")
	f.probe(beside.ID, "")
	err := f.setRoute(beside.ID, "active")
	f.wantErr(err, problem.Conflict, "beside the active one")
	f.want(f.routeStatus(r.ID)+f.routeStatus(beside.ID), "activedisabled", "routes")
	f.wantFields(f.setRoute(r.ID, "draft"), "status", "another status")
	f.wantErr(f.setRoute(ids.New(), "active"), problem.NotFound, "an unknown id")
}

// A model that has a price does not move to another provider model by the hand of one person.
func TestAPriceCountsForTheRoutesThatExisted(t *testing.T) {
	f := setupCatalog(t)
	pm, m := f.newProviderModel(f.newProvider("p"), "up"), f.newModel("m")
	f.verify(pm.ID)
	approved := func() {
		f.exec(`WITH a AS (INSERT INTO approval_requests (id, kind, subject_type, subject_id, payload, reason, status, requested_by, decided_by, decided_at)
			VALUES (gen_random_uuid(), 'price_change', 'model', $1, '{}', 'test', 'approved', $2, $3, now()) RETURNING id)
			SELECT 1 FROM a`, m.ID, f.editor.User.ID, f.supervisor.User.ID)
		f.exec("UPDATE model_price_versions SET effective_to = clock_timestamp() WHERE model_id = $1 AND effective_to IS NULL", m.ID)
		f.exec(`INSERT INTO model_price_versions (id, model_id, pricing_mode, markup_bps, effective_from, approval_request_id, created_by)
			SELECT gen_random_uuid(), $1, 'cost_plus', 2000, clock_timestamp(), id, requested_by FROM approval_requests WHERE subject_id = $1 ORDER BY created_at DESC LIMIT 1`, m.ID)
	}
	approved()
	r := f.newRoute(m, pm)
	f.probe(r.ID, "")
	f.wantUnmet(f.setRoute(r.ID, "active"), "price_not_confirmed", "a price from before the route")
	approved()
	f.wantErr(f.setRoute(r.ID, "active"), nil, "the price was requested again")
	other := f.newRoute(m, f.newProviderModel(f.newProvider("cheap"), "up2"))
	f.want(slices.Contains(other.Unmet, "price_not_confirmed"), true, "another provider model")
}

func TestRequestProbe(t *testing.T) {
	f := setupCatalog(t)
	pm, m := f.newProviderModel(f.newProvider("p"), "up"), f.newModel("m")
	r := f.newRoute(m, pm)
	f.recorded()
	request := func(id uuid.UUID) (Route, error) { return f.RequestProbe(t.Context(), client, f.editor, id) }
	queued, err := request(r.ID)
	f.wantErr(err, nil, "request")
	if queued.Probe == nil || queued.Probe.Status != "queued" || queued.Probe.Error != nil || queued.Probe.FinishedAt != nil || queued.Probe.RequestedAt.IsZero() || queued.LastProbeAt != nil {
		t.Errorf("got %+v, %+v", queued, queued.Probe)
	}
	f.want(f.recorded(), `model_route.probe_requested model_route route of m to up -> {"probe_id": "`+f.one("SELECT id FROM route_probes")+`"}`, "audit")
	f.want(f.one("SELECT requested_by FROM route_probes"), f.editor.User.ID.String(), "who")
	again, err := f.RequestProbe(t.Context(), client, f.second, r.ID)
	f.wantErr(err, nil, "while one is queued")
	f.want(again.Probe.RequestedAt, queued.Probe.RequestedAt, "the same probe")
	f.exec("UPDATE route_probes SET status = 'running', attempt_id = id, locked_until = now()")
	again, err = request(r.ID)
	f.wantErr(err, nil, "while one runs")
	f.want(again.Probe.Status, "running", "the same probe")
	f.want(f.one("SELECT count(*) FROM route_probes"), "1", "probes")
	f.want(f.recorded(), "null", "audit of nothing")

	f.exec("SELECT finish_route_probe(id, attempt_id, now(), 'timeout') FROM route_probes")
	seen, err := f.Route(t.Context(), r.ID)
	f.wantErr(err, nil, "one")
	f.want(seen.Probe.Status+" "+*seen.Probe.Error+" "+*seen.LastProbeStatus+" "+*seen.LastProbeError, "failed timeout failed timeout", "the result")
	f.want(seen.Probe.FinishedAt != nil, true, "its end")
	f.probe(r.ID, "")
	seen, err = f.Route(t.Context(), r.ID)
	f.wantErr(err, nil, "one")
	f.want(seen.Probe.Status+" "+*seen.LastProbeStatus, "passed passed", "the last probe is shown")

	_, err = request(ids.New())
	f.wantErr(err, problem.NotFound, "an unknown id")
	f.exec("UPDATE provider_models SET modality = 'embedding' WHERE id = $1", pm.ID)
	_, err = request(r.ID)
	f.wantErr(err, problem.Conflict, "an embedding model")
}

// Not more than 60 in an hour, whoever asks and at the same time.
func TestTheLimitOfProbes(t *testing.T) {
	f := setupCatalog(t)
	pm, m := f.newProviderModel(f.newProvider("p"), "up"), f.newModel("m")
	routes := []Route{f.newRoute(m, pm), f.newRoute(m, pm), f.newRoute(m, pm)}
	past := func(count int, ago string) {
		f.exec(`INSERT INTO route_probes (id, route_id, requested_by, status, error, created_at, finished_at)
			SELECT gen_random_uuid(), $1, $2, 'failed', 'timeout', now() - $4::text::interval + n * interval '1 millisecond', now() FROM generate_series(1, $3) n`,
			routes[0].ID, f.editor.User.ID, count, ago)
	}
	past(500, "61 minutes")
	past(59, "50 minutes")
	// Two people at once, on two routes, for the one that is left.
	request := func(session staff.Session, r Route) func() error {
		return func() error { _, err := f.RequestProbe(t.Context(), client, session, r.ID); return err }
	}
	first, second := f.overlap(request(f.editor, routes[0]), request(f.second, routes[1]))
	f.wantErr(first, nil, "the last one of the hour")
	var limited *problem.Error
	if !errors.As(second, &limited) || limited.Status != 429 || limited.RetryAfter < 9*time.Minute || limited.RetryAfter > 10*time.Minute {
		t.Errorf("above the limit: %v %+v", second, limited)
	}
	_, err := f.RequestProbe(t.Context(), client, f.editor, routes[2].ID)
	f.want(errors.As(err, &limited), true, "above the limit")
	open, err := f.RequestProbe(t.Context(), client, f.editor, routes[0].ID)
	f.wantErr(err, nil, "an open probe is no new one")
	f.want(open.Probe.Status, "queued", "probe")
	f.want(f.one("SELECT count(*) FROM route_probes WHERE created_at > now() - interval '1 hour'"), "60", "probes of the hour")
	f.want(strings.Count(f.recorded(), "probe_requested"), 1, "audit rows")
}

// Many people ask for the same route at once: one probe, one audit row, and everybody gets it.
func TestRequestsForOneProbeAtOnce(t *testing.T) {
	f := setupCatalog(t)
	r := f.newRoute(f.newModel("m"), f.newProviderModel(f.newProvider("p"), "up"))
	f.recorded()
	var wait sync.WaitGroup
	for i := range 6 {
		session := f.editor
		if i%2 == 1 {
			session = f.second
		}
		wait.Go(func() {
			got, err := f.RequestProbe(t.Context(), client, session, r.ID)
			if err != nil || got.Probe == nil || got.Probe.Status != "queued" {
				t.Errorf("got %+v, %v", got.Probe, err)
			}
		})
	}
	wait.Wait()
	f.want(f.one("SELECT count(*) FROM route_probes"), "1", "probes")
	f.want(strings.Count(f.recorded(), "probe_requested"), 1, "audit rows")
}

// A proven case of a cap that does not hold: only a person who verifies it again, and then a new probe,
// bring the route back.
func TestTheWayBackAfterAWithdrawnCap(t *testing.T) {
	f := setupCatalog(t)
	_, pm, _, r := f.serving("m")
	verify := func() {
		f.Helper()
		_, err := f.UpdateProviderModel(t.Context(), client, f.editor, pm.ID, ProviderModelChange{CapVerified: field(true), SeenUpdatedAt: f.seen(pm.ID), Reason: why})
		f.wantErr(err, nil, "verify the cap")
	}
	withdraw := func() {
		f.Helper()
		if _, err := f.worker.Exec(t.Context(), "SELECT withdraw_output_cap($1, 'output_above_cap')", pm.ID); err != nil {
			t.Fatal(err)
		}
	}
	for name, order := range map[string]func(){
		"on an active route": withdraw,
		"by a probe":         func() { f.probe(r.ID, "output_above_cap") },
		"during a probe that then passes": func() {
			_, err := f.RequestProbe(t.Context(), client, f.editor, r.ID)
			f.wantErr(err, nil, "request")
			f.exec("UPDATE route_probes SET status = 'running', attempt_id = id, locked_until = now() + interval '1 minute' WHERE status = 'queued'")
			withdraw()
			f.exec("SELECT finish_route_probe(id, attempt_id, now(), NULL) FROM route_probes ORDER BY created_at DESC LIMIT 1")
		},
		"after staff stopped the route": func() { f.wantErr(f.setRoute(r.ID, "disabled"), nil, "stop"); withdraw() },
	} {
		f.want(f.routeStatus(r.ID), "active", name+": before")
		order()
		f.want(f.routeStatus(r.ID), "disabled", name)
		f.wantUnmet(f.setRoute(r.ID, "active"), "cap_not_verified probe_failed", name+": start")
		if name != "by a probe" { // a probe that passes alone proves nothing
			f.probe(r.ID, "")
			f.wantUnmet(f.setRoute(r.ID, "active"), "cap_not_verified", name+": after a probe")
			withdraw()
		}
		verify()
		f.wantUnmet(f.setRoute(r.ID, "active"), "probe_failed", name+": after the verification")
		f.probe(r.ID, "")
		f.wantErr(f.setRoute(r.ID, "active"), nil, name+": after both")
	}
}

// waitForLock waits until this many statements wait for a lock.
func (f *catalogFixture) waitForLock(count int) {
	f.Helper()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if f.one(`SELECT count(DISTINCT l.pid) FROM pg_locks l JOIN pg_stat_activity a USING (pid) WHERE a.datname = current_database() AND NOT l.granted`) == fmt.Sprint(count) {
			return
		}
		if time.Now().After(deadline) {
			f.Fatalf("%d statements do not wait", count)
		}
	}
}

// overlap runs two changes that meet: the first one is held at the end of the audit log, so that it has
// all its locks and has not committed, until the second one waits as well.
func (f *catalogFixture) overlap(first, second func() error) (one, two error) {
	f.Helper()
	chain, err := f.holder.Begin(f.Context())
	if err != nil {
		f.Fatal(err)
	}
	if _, err := chain.Exec(f.Context(), "SELECT FROM audit_chain FOR UPDATE"); err != nil {
		f.Fatal(err)
	}
	ended := [2]chan error{make(chan error, 1), make(chan error, 1)}
	go func() { ended[0] <- first() }()
	f.waitForLock(1)
	go func() { ended[1] <- second() }()
	f.waitForLock(2)
	if err := chain.Rollback(f.Context()); err != nil {
		f.Fatal(err)
	}
	return <-ended[0], <-ended[1]
}

// Two people at once, each order: whoever comes second waits, and then sees what the first one did.
func TestWithdrawalAndActivationAtOnce(t *testing.T) {
	f := setupCatalog(t)
	p, pm, _, r := f.serving("m")
	start := func() error { return f.setRoute(r.ID, "active") }
	withdrawals := map[string]struct {
		run, undo func() error
		words     string
	}{
		"the cap": {
			func() error {
				_, err := f.UpdateProviderModel(t.Context(), client, f.second, pm.ID, ProviderModelChange{CapVerified: field(false), Reason: why})
				return err
			}, func() error {
				_, err := f.UpdateProviderModel(t.Context(), client, f.second, pm.ID, ProviderModelChange{CapVerified: field(true), SeenUpdatedAt: f.seen(pm.ID), Reason: why})
				return err
			}, "cap_not_verified",
		},
		"the provider": {
			func() error {
				_, err := f.UpdateProvider(t.Context(), client, f.second, p.ID, ProviderChange{Status: field("disabled")})
				return err
			}, func() error {
				_, err := f.UpdateProvider(t.Context(), client, f.second, p.ID, ProviderChange{Status: field("active")})
				return err
			}, "provider_disabled",
		},
	}
	for name, withdrawal := range withdrawals {
		for _, withdrawFirst := range []bool{true, false} {
			f.wantErr(f.setRoute(r.ID, "disabled"), nil, "stop")
			f.probe(r.ID, "")
			first, second := start, withdrawal.run
			if withdrawFirst {
				first, second = withdrawal.run, start
			}
			one, two := f.overlap(first, second)
			f.wantErr(one, nil, name+": the first")
			if withdrawFirst {
				f.wantUnmet(two, withdrawal.words, name+": the second")
			} else {
				f.wantErr(two, nil, name+": the second")
			}
			f.want(f.routeStatus(r.ID), "disabled", name+": the route in the end")
			f.wantErr(withdrawal.undo(), nil, "undo")
		}
	}
}

// All changes that share rows, by many people at once: refusals are fine, a deadlock is a fault.
func TestChangesAtOnceMakeNoDeadlock(t *testing.T) {
	f := setupCatalog(t)
	p, pm, m, r := f.serving("m")
	ctx := t.Context()
	changes := []func(staff.Session, string) error{
		func(s staff.Session, _ string) error {
			_, err := f.UpdateRoute(ctx, client, s, r.ID, RouteChange{Status: "active"})
			return err
		},
		func(s staff.Session, _ string) error {
			_, err := f.UpdateRoute(ctx, client, s, r.ID, RouteChange{Status: "disabled"})
			return err
		},
		func(s staff.Session, status string) error {
			_, err := f.UpdateProvider(ctx, client, s, p.ID, ProviderChange{Status: field(status)})
			return err
		},
		func(s staff.Session, status string) error {
			_, err := f.UpdateProviderModel(ctx, client, s, pm.ID, ProviderModelChange{Status: field(status), Reason: why})
			return err
		},
		func(s staff.Session, status string) error {
			_, err := f.UpdateModel(ctx, client, s, m.ID, ModelChange{Status: field(status)})
			return err
		},
		func(s staff.Session, _ string) error { _, err := f.RequestProbe(ctx, client, s, r.ID); return err },
	}
	var wait sync.WaitGroup
	for i, change := range changes {
		session := stafftest.New(t, f.owner, staff.Catalog)
		wait.Go(func() {
			for n := range 40 {
				var refusal *problem.Error
				// 503 is the answer to whoever waits too long for the end of the audit log, on a slow machine.
				if err := change(session, []string{"active", "disabled"}[n%2]); err != nil && (!errors.As(err, &refusal) || refusal.Status != 409 && refusal.Status != 503) {
					t.Errorf("change %d: %v", i, err)
				}
			}
		})
	}
	wait.Wait()
	f.want(f.one("SELECT count(*) FROM model_routes r WHERE status = 'active' AND cardinality(route_unmet(id, false)) > 0"), "0", "unfit routes that serve")
}

// A session that has ended changes nothing, and a change without its audit row is none.
func TestEveryChangeOfTheCatalogNeedsItsSessionAndItsAuditRow(t *testing.T) {
	f := setupCatalog(t)
	p, pm, m, r := f.serving("m")
	state := func() string {
		return f.one(`SELECT md5(concat((SELECT string_agg(x::text, ',' ORDER BY id) FROM providers x), (SELECT string_agg(x::text, ',' ORDER BY id) FROM provider_models x),
			(SELECT string_agg(x::text, ',' ORDER BY id) FROM models x), (SELECT string_agg(x::text, ',' ORDER BY id) FROM model_routes x), (SELECT string_agg(x::text, ',' ORDER BY id) FROM route_probes x)))`)
	}
	attempts := map[string]func() error{
		"create a provider": func() error {
			_, err := f.CreateProvider(t.Context(), client, f.editor, nil, NewProvider{Slug: "n", DisplayName: "n", GatewayProviderName: "n", Kind: "custom"})
			return err
		},
		"change a provider": func() error {
			_, err := f.UpdateProvider(t.Context(), client, f.editor, p.ID, ProviderChange{Status: field("disabled")})
			return err
		},
		"create a provider model": func() error {
			_, err := f.CreateProviderModel(t.Context(), client, f.editor, nil, NewProviderModel{ProviderID: p.ID.String(), UpstreamModelID: "n", Modality: "embedding"})
			return err
		},
		"change a provider model": func() error {
			_, err := f.UpdateProviderModel(t.Context(), client, f.editor, pm.ID, ProviderModelChange{CapVerified: field(false), Reason: why})
			return err
		},
		"create a model": func() error {
			_, err := f.CreateModel(t.Context(), client, f.editor, nil, NewModel{Slug: "n", DisplayName: "n", Modality: "chat", Visibility: "public"})
			return err
		},
		"change a model": func() error {
			_, err := f.UpdateModel(t.Context(), client, f.editor, m.ID, ModelChange{Status: field("disabled")})
			return err
		},
		"create a route": func() error {
			_, err := f.CreateRoute(t.Context(), client, f.editor, nil, NewRoute{ModelID: m.ID.String(), ProviderModelID: pm.ID.String()})
			return err
		},
		"change a route": func() error { return f.setRoute(r.ID, "disabled") },
		"request a probe": func() error {
			_, err := f.RequestProbe(t.Context(), client, f.editor, r.ID)
			return err
		},
	}
	before := state()
	f.exec("CREATE FUNCTION refuse_for_test() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'refused for a test'; END $$")
	f.exec("CREATE TRIGGER refuse_for_test BEFORE INSERT ON audit_logs FOR EACH ROW EXECUTE FUNCTION refuse_for_test()")
	for what, attempt := range attempts {
		if err := attempt(); err == nil || !strings.Contains(err.Error(), "refused for a test") {
			t.Errorf("%s without an audit row: %v", what, err)
		}
	}
	f.want(state(), before, "the catalog after changes without an audit row")
	f.exec("DROP TRIGGER refuse_for_test ON audit_logs")
	f.exec("UPDATE staff_sessions SET revoked_at = now()")
	for what, attempt := range attempts {
		f.wantErr(attempt(), problem.Unauthenticated, what+" with a session that has ended")
	}
	f.want(state(), before, "the catalog after changes without a session")
	f.want(f.recorded(), "null", "audit rows")
}
