// Package catalogtest gives a test of any package a model that customers can use.
package catalogtest

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/rtlbd/bdrouter/apps/core/internal/catalog"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
)

// Execer is a pool or a connection with the role bdrouter_owner.
type Execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// Model has the ids of a servable model and of everything that it rests on.
type Model struct {
	ID, ProviderID, ProviderModelID, RouteID uuid.UUID
	Slug                                     string
}

// Upstream is what the provider and the gateway call the model.
func (m Model) Upstream() string { return "upstream-" + m.Slug }

// Provider is the slug of the provider, and its name in the gateway: one for each model.
func (m Model) Provider() string {
	return "provider-" + strings.NewReplacer("/", "-", ".", "-").Replace(m.Slug)
}

// Servable makes an active public chat model with an active route, and a provider and a provider model
// of its own. It takes the same way as staff, so the rules of the database hold for it. At most 4096
// output tokens, 1024 when the customer names no number. It has no price: a chat with it is answered
// with 503 until the test calls Priced.
func Servable(t testing.TB, owner Execer, slug string, can catalog.Capabilities) Model {
	t.Helper()
	m := Model{ID: ids.New(), ProviderID: ids.New(), ProviderModelID: ids.New(), RouteID: ids.New(), Slug: slug}
	for _, step := range []struct {
		sql  string
		args []any
	}{
		{"INSERT INTO providers (id, slug, display_name, gateway_provider_name, kind, status) VALUES ($1, $2, $2, $2, 'custom', 'active')",
			[]any{m.ProviderID, m.Provider()}},
		{`INSERT INTO provider_models (id, provider_id, upstream_model_id, modality, context_window, max_output_tokens, default_output_cap, capabilities, status)
		  VALUES ($1, $2, $3, 'chat', 128000, 4096, 1024, $4, 'active')`, []any{m.ProviderModelID, m.ProviderID, m.Upstream(), can}},
		{"INSERT INTO models (id, slug, display_name, modality, visibility) VALUES ($1, $2, $2, 'chat', 'public')", []any{m.ID, slug}},
		{`INSERT INTO model_routes (id, model_id, provider_model_id, gateway_profile_id)
		  SELECT $1, $2, $3, id FROM gateway_profiles WHERE name = 'managed-default'`, []any{m.RouteID, m.ID, m.ProviderModelID}},
		// Each a statement of its own: the rule looks at the stored row.
		{"UPDATE provider_models SET usage_reliability = 'verified', cap_verified = true WHERE id = $1", []any{m.ProviderModelID}},
		{"UPDATE model_routes SET last_probe_at = now(), last_probe_status = 'passed' WHERE id = $1", []any{m.RouteID}},
		{"UPDATE model_routes SET status = 'active' WHERE id = $1", []any{m.RouteID}},
		{"UPDATE models SET status = 'active' WHERE id = $1", []any{m.ID}},
	} {
		tag, err := owner.Exec(t.Context(), step.sql, step.args...)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("make the model %s: %d rows, %v\n%s", slug, tag.RowsAffected(), err, step.sql)
		}
	}
	return m
}

// Priced gives the model a provider price and a fixed list price from now on, each with an approved request
// of its own. The numbers are USD for a million tokens, the same for input and output. It is for a model
// without a price. The exchange rate, which all models share, is not among them: devseed.Run makes one.
func Priced(t testing.TB, owner Execer, m Model, cost, list string) {
	t.Helper()
	by := ids.New() // disabled, so that nobody counts it as a person who could decide
	providerPrice, listPrice := ids.New(), ids.New()
	for _, step := range []struct {
		sql  string
		args []any
	}{
		{"INSERT INTO staff_users (id, email, password_hash, role, status) VALUES ($1, $2, '!', 'owner', 'disabled')",
			[]any{by, by.String() + "@prices.invalid"}},
		{`INSERT INTO approval_requests (id, kind, subject_type, subject_id, payload, reason, status, requested_by, decided_by, decided_at, single_operator)
		  VALUES ($1, 'price_change', 'provider_model', $2, '{}', 'test', 'approved', $3, $3, now(), true)`, []any{providerPrice, m.ProviderModelID, by}},
		{`INSERT INTO approval_requests (id, kind, subject_type, subject_id, payload, reason, status, requested_by, decided_by, decided_at, single_operator)
		  VALUES ($1, 'price_change', 'model', $2, '{}', 'test', 'approved', $3, $3, now(), true)`, []any{listPrice, m.ID, by}},
		{`INSERT INTO provider_price_versions (id, provider_model_id, input_usd_per_mtok, output_usd_per_mtok, effective_from, source, approval_request_id, created_by)
		  VALUES ($1, $2, $3::text::numeric, $3::text::numeric, now(), 'ILLUSTRATIVE', $1, $4)`, []any{providerPrice, m.ProviderModelID, cost, by}},
		{`INSERT INTO model_price_versions (id, model_id, pricing_mode, input_usd_per_mtok, output_usd_per_mtok, effective_from, approval_request_id, created_by)
		  VALUES ($1, $2, 'fixed', $3::text::numeric, $3::text::numeric, now(), $1, $4)`, []any{listPrice, m.ID, list, by}},
	} {
		tag, err := owner.Exec(t.Context(), step.sql, step.args...)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("price the model %s: %d rows, %v\n%s", m.Slug, tag.RowsAffected(), err, step.sql)
		}
	}
}
