package backoffice

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/rtlbd/bdrouter/apps/core/internal/audit"
	"github.com/rtlbd/bdrouter/apps/core/internal/idempotency"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/problem"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/webapi"
	"github.com/rtlbd/bdrouter/apps/core/internal/staff"
)

// Route serves a model with a provider model through a profile of the gateway.
type Route struct {
	ID               uuid.UUID  `json:"id"`
	ModelID          uuid.UUID  `json:"model_id"`
	ModelSlug        string     `json:"model_slug"`
	ProviderModelID  uuid.UUID  `json:"provider_model_id"`
	ProviderSlug     string     `json:"provider_slug"`
	UpstreamModelID  string     `json:"upstream_model_id"`
	GatewayProfileID uuid.UUID  `json:"gateway_profile_id"`
	GatewayProfile   string     `json:"gateway_profile"`
	Status           string     `json:"status"`
	LastProbeAt      *time.Time `json:"last_probe_at"`
	LastProbeStatus  *string    `json:"last_probe_status"`
	LastProbeError   *string    `json:"last_probe_error"`
	Unmet            []string   `json:"unmet"`
	Probe            *Probe     `json:"probe"`
	CreatedAt        time.Time  `json:"created_at"`
	UpdatedAt        time.Time  `json:"updated_at"`
}

// Probe is the last probe that somebody requested for a route.
type Probe struct {
	Status      string     `json:"status"`
	Error       *string    `json:"error"`
	RequestedAt time.Time  `json:"requested_at"`
	FinishedAt  *time.Time `json:"finished_at"`
}

// NewRoute is the body of POST /routes.
type NewRoute struct {
	ModelID          string               `json:"model_id"`
	ProviderModelID  string               `json:"provider_model_id"`
	GatewayProfileID webapi.Field[string] `json:"gateway_profile_id"`
}

// RouteChange is the body of PATCH /routes/{id}. Another target is another route.
type RouteChange struct {
	Status string `json:"status"`
}

// RouteFilter selects routes. An empty field selects all.
type RouteFilter struct {
	ModelID, ProviderModelID *uuid.UUID
	Status                   string
}

// probesPerHour bounds what staff can make the platform spend with probes: a working default.
const probesPerHour = 60

const routeQuery = `
	SELECT r.id, r.model_id, m.slug, r.provider_model_id, p.slug, pm.upstream_model_id, r.gateway_profile_id, g.name, r.status,
	       r.last_probe_at, r.last_probe_status, r.last_probe_error, route_unmet(r.id, true), r.created_at, r.updated_at,
	       b.status, b.error, b.created_at, b.finished_at
	  FROM model_routes r
	  JOIN models m ON m.id = r.model_id
	  JOIN provider_models pm ON pm.id = r.provider_model_id
	  JOIN providers p ON p.id = pm.provider_id
	  JOIN gateway_profiles g ON g.id = r.gateway_profile_id
	  LEFT JOIN LATERAL (SELECT status, error, created_at, finished_at FROM route_probes
	                      WHERE route_id = r.id ORDER BY created_at DESC, id DESC LIMIT 1) b ON true `

func scanRoute(row pgx.CollectableRow) (r Route, _ error) {
	var probe Probe
	var status *string
	var requested *time.Time
	err := row.Scan(&r.ID, &r.ModelID, &r.ModelSlug, &r.ProviderModelID, &r.ProviderSlug, &r.UpstreamModelID, &r.GatewayProfileID, &r.GatewayProfile,
		&r.Status, &r.LastProbeAt, &r.LastProbeStatus, &r.LastProbeError, &r.Unmet, &r.CreatedAt, &r.UpdatedAt,
		&status, &probe.Error, &requested, &probe.FinishedAt)
	if err == nil && status != nil {
		probe.Status, probe.RequestedAt = *status, *requested
		r.Probe = &probe
	}
	return r, err
}

func routeTarget(id uuid.UUID) target { return target{kind: "model_route", id: id.String()} }

// Routes lists the routes.
func (s *Service) Routes(ctx context.Context, f RouteFilter, page webapi.Page) (webapi.List[Route], error) {
	rows, _ := s.pool.Query(ctx, routeQuery+`
		 WHERE r.id < $1 AND ($2::uuid IS NULL OR r.model_id = $2) AND ($3::uuid IS NULL OR r.provider_model_id = $3) AND ($4 = '' OR r.status = $4)
		 ORDER BY r.id DESC LIMIT $5`, page.Before, f.ModelID, f.ProviderModelID, f.Status, page.Limit+1)
	found, err := pgx.CollectRows(rows, scanRoute)
	if err != nil {
		return webapi.List[Route]{}, fmt.Errorf("list the routes: %w", err)
	}
	return webapi.ListOf(found, page, func(r Route) uuid.UUID { return r.ID }), nil
}

// Route returns one route.
func (s *Service) Route(ctx context.Context, id uuid.UUID) (Route, error) {
	return within(ctx, s, func(tx pgx.Tx) (Route, error) { return route(ctx, tx, id) })
}

func route(ctx context.Context, tx pgx.Tx, id uuid.UUID) (Route, error) {
	return exactlyOne(ctx, tx, "a route", scanRoute, routeQuery+"WHERE r.id = $1", id)
}

// CreateRoute stores a route. It is disabled until a probe has passed and somebody starts it.
func (s *Service) CreateRoute(ctx context.Context, c webapi.Client, session staff.Session, claim *idempotency.Claim, in NewRoute) (Route, error) {
	var check problem.Check
	modelID, providerModelID := checkID(&check, "model_id", in.ModelID), checkID(&check, "provider_model_id", in.ProviderModelID)
	var profileID *uuid.UUID
	given(&check, "gateway_profile_id", in.GatewayProfileID, func(text string) {
		id := checkID(&check, "gateway_profile_id", text)
		profileID = &id
	})
	if err := check.Err(); err != nil {
		return Route{}, err
	}
	return within(ctx, s, func(tx pgx.Tx) (r Route, _ error) {
		if err := session.Hold(ctx, tx); err != nil {
			return r, err
		}
		// The provider model may get another modality meanwhile. Then the route never starts.
		var ofModel, ofProviderModel *string
		var profile *uuid.UUID
		if err := tx.QueryRow(ctx, `
			SELECT (SELECT modality FROM models WHERE id = $1), (SELECT modality FROM provider_models WHERE id = $2),
			       (SELECT id FROM gateway_profiles WHERE CASE WHEN $3::uuid IS NULL THEN purpose = 'managed' AND status = 'active' ELSE id = $3 END
			         ORDER BY created_at, id LIMIT 1)`, modelID, providerModelID, profileID).Scan(&ofModel, &ofProviderModel, &profile); err != nil {
			return r, fmt.Errorf("read what a route joins: %w", err)
		}
		var found problem.Check
		found.That(ofModel != nil, "model_id", "There is no such model.")
		found.That(ofProviderModel != nil, "provider_model_id", "There is no such provider model.")
		found.That(profile != nil, "gateway_profile_id", "There is no such profile.")
		if err := found.Err(); err != nil {
			return r, err
		}
		if *ofModel != *ofProviderModel {
			return r, problem.Conflict.With("The model and the provider model differ in their modality.")
		}
		id := ids.New()
		if _, err := tx.Exec(ctx, "INSERT INTO model_routes (id, model_id, provider_model_id, gateway_profile_id) VALUES ($1, $2, $3, $4)",
			id, modelID, providerModelID, profile); err != nil {
			return r, refused("store a route", err)
		}
		r, err := route(ctx, tx, id)
		if err != nil {
			return r, err
		}
		return r, created(ctx, tx, c, session, claim, audit.RouteCreated, routeTarget(id), r, map[string]any{
			"model_id": r.ModelID, "provider_model_id": r.ProviderModelID, "gateway_profile_id": r.GatewayProfileID, "status": r.Status,
		})
	})
}

// lockRoute locks a route after everything that it rests on, and returns its status. The trigger that
// checks an activation reads the provider as well, so without this order a change of the provider at the
// same time would be a deadlock.
func lockRoute(ctx context.Context, tx pgx.Tx, id uuid.UUID) (status string, _ error) {
	var providerID, providerModelID, modelID uuid.UUID // they never change
	err := tx.QueryRow(ctx, `SELECT pm.provider_id, pm.id, r.model_id FROM model_routes r JOIN provider_models pm ON pm.id = r.provider_model_id
	                          WHERE r.id = $1`, id).Scan(&providerID, &providerModelID, &modelID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", problem.NotFound
	}
	if err != nil {
		return "", fmt.Errorf("read a route: %w", err)
	}
	for _, row := range []struct {
		table string
		id    uuid.UUID
	}{{"providers", providerID}, {"provider_models", providerModelID}, {"models", modelID}, {"model_routes", id}} {
		if err := tx.QueryRow(ctx, "SELECT status FROM "+row.table+" WHERE id = $1 FOR NO KEY UPDATE", row.id).Scan(&status); err != nil {
			return "", fmt.Errorf("lock a route: %w", err)
		}
	}
	return status, nil
}

// UpdateRoute starts or stops a route. The present status again changes and records nothing.
func (s *Service) UpdateRoute(ctx context.Context, c webapi.Client, session staff.Session, id uuid.UUID, in RouteChange) (Route, error) {
	var check problem.Check
	checkOne(&check, "status", in.Status, "active", "disabled")
	if err := check.Err(); err != nil {
		return Route{}, err
	}
	return within(ctx, s, func(tx pgx.Tx) (r Route, _ error) {
		if err := session.Hold(ctx, tx); err != nil {
			return r, err
		}
		old, err := lockRoute(ctx, tx, id)
		if err != nil {
			return r, err
		}
		if old == in.Status {
			return route(ctx, tx, id)
		}
		if in.Status == "active" {
			words, err := unmet(ctx, tx, "SELECT route_unmet($1, true)", id)
			if err != nil {
				return r, err
			}
			if len(words) > 0 {
				return r, problem.Unmet(words)
			}
		}
		if _, err := tx.Exec(ctx, "UPDATE model_routes SET status = $2, updated_at = now() WHERE id = $1", id, in.Status); err != nil {
			return r, refused("set the status of a route", err)
		}
		if r, err = route(ctx, tx, id); err != nil {
			return r, err
		}
		return r, write(ctx, tx, c, session, audit.RouteUpdated, routeTarget(id), map[string]any{"status": old}, map[string]any{"status": in.Status})
	})
}

// RequestProbe asks the worker for a probe of a route. While one is open this changes and records nothing.
func (s *Service) RequestProbe(ctx context.Context, c webapi.Client, session staff.Session, id uuid.UUID) (Route, error) {
	return within(ctx, s, func(tx pgx.Tx) (r Route, _ error) {
		if err := session.Hold(ctx, tx); err != nil {
			return r, err
		}
		var embedding, open bool
		err := tx.QueryRow(ctx, `
			SELECT 'embedding' IN (m.modality, pm.modality)
			  FROM model_routes r JOIN models m ON m.id = r.model_id JOIN provider_models pm ON pm.id = r.provider_model_id
			 WHERE r.id = $1 FOR NO KEY UPDATE OF r`, id).Scan(&embedding)
		if errors.Is(err, pgx.ErrNoRows) {
			return r, problem.NotFound
		}
		if err != nil {
			return r, fmt.Errorf("lock a route: %w", err)
		}
		if embedding {
			return r, problem.Conflict.With("A route of an embedding model cannot be probed.")
		}
		// A statement of its own: it must see the probe of a request that held the lock before.
		if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT FROM route_probes WHERE route_id = $1 AND status IN ('queued', 'running'))", id).Scan(&open); err != nil {
			return r, fmt.Errorf("look for an open probe: %w", err)
		}
		if open {
			return route(ctx, tx, id)
		}
		// One at a time, so that nobody passes the limit between the count and the row. The lock is the row of
		// the other limit on what providers are paid, and no advisory lock: every role may take one of those,
		// the read-only one included, and would hold up all probes. Only staff may lock a setting.
		if _, err := tx.Exec(ctx, "SELECT FROM system_settings WHERE key = 'provider_spend_alarm_usd_micros' FOR NO KEY UPDATE"); err != nil {
			return r, fmt.Errorf("lock the requests of probes: %w", err)
		}
		var wait time.Duration // until the oldest of the last ones is an hour ago
		err = tx.QueryRow(ctx, `
			SELECT created_at + interval '1 hour' - now() FROM route_probes WHERE created_at > now() - interval '1 hour'
			 ORDER BY created_at DESC OFFSET $1 LIMIT 1`, probesPerHour-1).Scan(&wait)
		if err == nil {
			return r, problem.Throttled(wait)
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return r, fmt.Errorf("count the probes: %w", err)
		}
		probe := ids.New()
		tag, err := tx.Exec(ctx, "INSERT INTO route_probes (id, route_id, requested_by) VALUES ($1, $2, $3) ON CONFLICT DO NOTHING", probe, id, session.User.ID)
		if err != nil {
			return r, fmt.Errorf("request a probe: %w", err)
		}
		if r, err = route(ctx, tx, id); err != nil || tag.RowsAffected() == 0 { // somebody else was first
			return r, err
		}
		return r, write(ctx, tx, c, session, audit.RouteProbeRequested, routeTarget(id), nil, map[string]any{"probe_id": probe})
	})
}
