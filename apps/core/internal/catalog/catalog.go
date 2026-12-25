// Package catalog resolves public models to the provider models that serve them.
package catalog

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/rtlbd/bdrouter/apps/core/internal/aigateway"
)

var (
	// ErrNotFound says that no such chat model is offered.
	ErrNotFound = errors.New("the model does not exist")
	// ErrNoRoute says that the model exists and cannot be served now.
	ErrNoRoute = errors.New("the model has no active route")
)

// Catalog reads the catalog tables.
type Catalog struct{ Pool *pgxpool.Pool }

// ChatRoute is a chat model with its single active route.
type ChatRoute struct {
	RouteID          uuid.UUID
	ModelID          uuid.UUID
	ModelSlug        string
	ProviderModelID  uuid.UUID
	GatewayProfileID uuid.UUID
	GatewayInstance  string
	Gateway          aigateway.Route
	MaxOutputTokens  int64
	DefaultOutputCap int64
	Capabilities     Capabilities
}

// Capabilities are what a provider model can do, as staff found it. An absent name means no.
type Capabilities struct {
	Streaming        bool     `json:"streaming,omitempty"`
	Sampling         bool     `json:"sampling,omitempty"` // temperature and top_p have an effect
	Tools            bool     `json:"tools,omitempty"`
	ForcedToolChoice bool     `json:"forced_tool_choice,omitempty"`
	JSONObject       bool     `json:"json_object,omitempty"`
	JSONSchema       bool     `json:"json_schema,omitempty"`
	Vision           bool     `json:"vision,omitempty"`
	ImageInputTokens int64    `json:"image_input_tokens,omitempty"` // the most tokens that one image counts
	ReasoningEfforts []string `json:"reasoning_efforts,omitempty"`
	PromptCaching    bool     `json:"prompt_caching,omitempty"` // only shown
}

const chatRoute = `
SELECT m.id, m.slug, r.id, pm.id, g.id, g.gateway_instance, g.name, p.gateway_provider_name, pm.upstream_model_id,
       pm.max_output_tokens, pm.default_output_cap, pm.capabilities` + servable + `
   AND m.slug = $1 AND m.status IN ('active', 'deprecated')`

// A private model is unknown to customers.
const chatModelExists = `
SELECT EXISTS (SELECT FROM models
                WHERE slug = $1 AND modality = 'chat' AND visibility = 'public' AND status IN ('active', 'deprecated'))`

// ChatRoute resolves the slug of a chat model.
func (c Catalog) ChatRoute(ctx context.Context, slug string) (ChatRoute, error) {
	if strings.Contains(slug, "\x00") {
		return ChatRoute{}, ErrNotFound // PostgreSQL would refuse the parameter, not the slug
	}
	var r ChatRoute
	err := c.Pool.QueryRow(ctx, chatRoute, slug).Scan(
		&r.ModelID, &r.ModelSlug, &r.RouteID, &r.ProviderModelID, &r.GatewayProfileID, &r.GatewayInstance,
		&r.Gateway.Profile, &r.Gateway.Provider, &r.Gateway.Model, &r.MaxOutputTokens, &r.DefaultOutputCap, &r.Capabilities)
	if errors.Is(err, pgx.ErrNoRows) {
		return ChatRoute{}, c.whyNoRoute(ctx, slug)
	}
	if err != nil {
		return ChatRoute{}, fmt.Errorf("resolve the model: %w", err)
	}
	return r, nil
}

func (c Catalog) whyNoRoute(ctx context.Context, slug string) error {
	var exists bool
	if err := c.Pool.QueryRow(ctx, chatModelExists, slug).Scan(&exists); err != nil {
		return fmt.Errorf("look for the model: %w", err)
	}
	if exists {
		return ErrNoRoute
	}
	return ErrNotFound
}

// CapFinding says how it showed that a provider model does not keep its output cap.
type CapFinding string

// The findings. The database knows the same two.
const (
	CapNotEnforced CapFinding = "cap_not_enforced" // the gateway did not send the cap to the provider
	OutputAboveCap CapFinding = "output_above_cap" // the provider counted more output than the cap
)

// WithdrawCap records that the output cap of a provider model does not hold, so that a hold on it is no
// upper bound. All its routes stop, until a person verifies the cap again and a new probe passes. True
// when routes may have stopped by it: then raise the alert route_stopped. A function of the database does
// it, with an audit row: the catalog is not for the roles of the edge and the worker.
func (c Catalog) WithdrawCap(ctx context.Context, providerModelID uuid.UUID, found CapFinding) (bool, error) {
	var stopped bool
	if err := c.Pool.QueryRow(ctx, "SELECT withdraw_output_cap($1, $2)", providerModelID, string(found)).Scan(&stopped); err != nil {
		return false, fmt.Errorf("withdraw the output cap: %w", err)
	}
	return stopped, nil
}
