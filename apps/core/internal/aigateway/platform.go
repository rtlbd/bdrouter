package aigateway

import (
	"context"
	"time"

	"github.com/google/uuid"
)

// Purpose says why Core itself made a call. The gateway stores it with its record of the call.
type Purpose string

// The purposes.
const (
	PurposeProbe      Purpose = "probe"       // a route that staff asked about
	PurposeCanary     Purpose = "canary"      // the credential of a profile
	PurposeDriftCheck Purpose = "drift-check" // an active route, from time to time
)

// PlatformCall is the record of a call that Core made for itself.
type PlatformCall struct {
	AttemptID uuid.UUID
	StartedAt time.Time
	Purpose   Purpose
	Evidence  Evidence // UpstreamStatus is unknown here
}

// EvidenceLister reads the records of many calls.
type EvidenceLister interface {
	// ListEvidence returns every call with one of the purposes, at least one, that started in the
	// window, or an error. It never returns a part of them.
	ListEvidence(ctx context.Context, from, to time.Time, purposes []Purpose) ([]PlatformCall, error)
}

// HealthInspector looks at the gateway in more detail than Gateway.Health.
type HealthInspector interface {
	Inspect(context.Context) HealthReport
}

// HealthReport has a word for each part of the gateway. An empty one is good.
type HealthReport struct {
	Liveness string            // unreachable or unhealthy
	Canaries map[string]string // by profile: key_refused, not_refused or unexpected_answer; nil when the gateway is not alive
}

// ConfigurationChecker compares what the gateway runs with what Core relies on.
type ConfigurationChecker interface {
	// CheckConfiguration returns the names of the settings that differ, never a value.
	CheckConfiguration(context.Context) ([]string, error)
}
