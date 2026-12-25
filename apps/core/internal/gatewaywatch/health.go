package gatewaywatch

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/settings"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/unbuilt"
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

// ReadHealth reads the results from the tables. It never asks the gateway.
func ReadHealth(context.Context, Querier, string) (Health, error) { return Health{}, unbuilt.Err }
