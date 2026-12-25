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
}

// A route is usable only when everything behind it is. cap_verified is part of that,
// because the hold is only an upper bound when the provider honours the output cap.
const chatRoute = `
SELECT m.id, m.slug, r.id IS NOT NULL,
       coalesce(r.id, m.id), coalesce(r.provider_model_id, m.id), coalesce(r.gateway_profile_id, m.id),
       coalesce(r.gateway_instance, ''), coalesce(r.profile, ''), coalesce(r.provider, ''),
       coalesce(r.upstream_model_id, ''), coalesce(r.max_output_tokens, 0), coalesce(r.default_output_cap, 0)
  FROM models m
  LEFT JOIN (
       SELECT mr.id, mr.model_id, mr.provider_model_id, mr.gateway_profile_id,
              g.gateway_instance, g.name AS profile, p.gateway_provider_name AS provider,
              pm.upstream_model_id, pm.max_output_tokens, pm.default_output_cap
         FROM model_routes mr
         JOIN provider_models pm  ON pm.id = mr.provider_model_id AND pm.modality = 'chat'
                                 AND pm.status IN ('active', 'deprecated') AND pm.cap_verified
         JOIN providers p         ON p.id = pm.provider_id AND p.status = 'active'
         JOIN gateway_profiles g  ON g.id = mr.gateway_profile_id AND g.status = 'active' AND g.purpose = 'managed'
        WHERE mr.status = 'active'
  ) r ON r.model_id = m.id
 WHERE m.slug = $1 AND m.modality = 'chat' AND m.status IN ('active', 'deprecated')`

// ChatRoute resolves the slug of a chat model.
func (c Catalog) ChatRoute(ctx context.Context, slug string) (ChatRoute, error) {
	if strings.Contains(slug, "\x00") {
		return ChatRoute{}, ErrNotFound // PostgreSQL would refuse the parameter, not the slug
	}
	var r ChatRoute
	var routed bool
	err := c.Pool.QueryRow(ctx, chatRoute, slug).Scan(
		&r.ModelID, &r.ModelSlug, &routed, &r.RouteID, &r.ProviderModelID, &r.GatewayProfileID, &r.GatewayInstance,
		&r.Gateway.Profile, &r.Gateway.Provider, &r.Gateway.Model, &r.MaxOutputTokens, &r.DefaultOutputCap)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return ChatRoute{}, ErrNotFound
	case err != nil:
		return ChatRoute{}, fmt.Errorf("resolve the model: %w", err)
	case !routed:
		return ChatRoute{}, ErrNoRoute
	}
	return r, nil
}

// DisableRoute takes a route out of service. Its model is unavailable until staff enable
// the route again. A function of the database does it: the catalog is not for the role of the edge,
// which can disable a route in this way and do nothing else to it.
func (c Catalog) DisableRoute(ctx context.Context, routeID uuid.UUID) error {
	_, err := c.Pool.Exec(ctx, "SELECT disable_model_route($1)", routeID)
	if err != nil {
		return fmt.Errorf("disable the route: %w", err)
	}
	return nil
}
