package gatewaywatch

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/settings"
)

// Querier is a pool or a transaction.
type Querier = settings.Querier

// Health is what the last checks found. A check that nobody made is nil, never good.
type Health struct {
	Gateway  GatewayHealth   `json:"gateway"`
	Profiles []ProfileHealth `json:"profiles"`
	Drift    Drift           `json:"drift"`
	Evidence EvidenceHealth  `json:"evidence"`
}

// GatewayHealth says whether the gateway answers.
type GatewayHealth struct {
	Instance      string     `json:"instance"`
	PinnedVersion string     `json:"pinned_version"` // what BDRouter expects, not what runs
	Live          *bool      `json:"live"`
	Reason        *string    `json:"reason"`
	CheckedAt     *time.Time `json:"checked_at"`
}

// ProfileHealth says whether the gateway checks the credential of a profile.
type ProfileHealth struct {
	Name            string     `json:"name"`
	CanaryStatus    *string    `json:"canary_status"`
	CanaryError     *string    `json:"canary_error"`
	CanaryCheckedAt *time.Time `json:"canary_checked_at"`
}

// Drift compares the gateway with the catalog.
type Drift struct {
	CheckedAt     *time.Time          `json:"checked_at"` // the oldest check of an active route
	ActiveRoutes  int64               `json:"active_routes"`
	Failed        []FailedRoute       `json:"failed"`
	Configuration ConfigurationHealth `json:"configuration"`
}

// FailedRoute is an active route whose last check failed.
type FailedRoute struct {
	RouteID   uuid.UUID `json:"route_id"`
	Model     string    `json:"model"`
	Error     string    `json:"error"`
	CheckedAt time.Time `json:"checked_at"`
}

// ConfigurationHealth has the names of the settings of the gateway that differ, never a value.
type ConfigurationHealth struct {
	Status      *string    `json:"status"`
	Differences []string   `json:"differences"`
	CheckedAt   *time.Time `json:"checked_at"`
}

// EvidenceHealth says how many records of calls the gateway has lost since it started.
type EvidenceHealth struct {
	DroppedLogs *int64     `json:"dropped_logs"`
	CheckedAt   *time.Time `json:"checked_at"`
}

// instance is the one gateway that Core uses, as gateway_profiles names it.
const instance = "default"

// Every profile and every part that nobody has checked is there with null.
const readHealth = `
SELECT alive.status, alive.reason, alive.checked_at,
       (SELECT coalesce(jsonb_agg(jsonb_build_object('name', g.name, 'canary_status', o.status, 'canary_error', o.reason,
                                                     'canary_checked_at', o.checked_at) ORDER BY g.name), '[]')
          FROM gateway_profiles g
          LEFT JOIN gateway_observations o ON (o.gateway_instance, o.part, o.subject) = (g.gateway_instance, 'canary', g.name)
         WHERE g.gateway_instance = $1 AND g.status = 'active'),
       active.oldest, active.routes, active.failed,
       runs.status, coalesce(runs.detail -> 'differences', '[]'), runs.checked_at,
       (records.detail ->> 'dropped_logs')::bigint, records.checked_at
  FROM (SELECT min(r.last_probe_at) AS oldest, count(*) AS routes,
               coalesce(jsonb_agg(jsonb_build_object('route_id', r.id, 'model', m.slug, 'error', r.last_probe_error,
                                                     'checked_at', r.last_probe_at) ORDER BY m.slug)
                        FILTER (WHERE r.last_probe_status = 'failed'), '[]') AS failed
          FROM model_routes r JOIN models m ON m.id = r.model_id WHERE r.status = 'active') active
  LEFT JOIN gateway_observations alive   ON (alive.gateway_instance, alive.part) = ($1, 'liveness')
  LEFT JOIN gateway_observations runs    ON (runs.gateway_instance, runs.part) = ($1, 'configuration')
  LEFT JOIN gateway_observations records ON (records.gateway_instance, records.part) = ($1, 'evidence')`

// ReadHealth reads the results from the tables. It never asks the gateway.
func ReadHealth(ctx context.Context, db Querier, pinnedVersion string) (Health, error) {
	h := Health{Gateway: GatewayHealth{Instance: instance, PinnedVersion: pinnedVersion}}
	var alive *string
	err := db.QueryRow(ctx, readHealth, instance).Scan(&alive, &h.Gateway.Reason, &h.Gateway.CheckedAt, &h.Profiles,
		&h.Drift.CheckedAt, &h.Drift.ActiveRoutes, &h.Drift.Failed,
		&h.Drift.Configuration.Status, &h.Drift.Configuration.Differences, &h.Drift.Configuration.CheckedAt,
		&h.Evidence.DroppedLogs, &h.Evidence.CheckedAt)
	if err != nil {
		return Health{}, fmt.Errorf("read the health of the gateway: %w", err)
	}
	if alive != nil && *alive != "unknown" {
		live := *alive == "ok"
		h.Gateway.Live = &live
	}
	return h, nil
}
