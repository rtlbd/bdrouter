package bifrost

import (
	"context"
	"time"

	"github.com/rtlbd/bdrouter/apps/core/internal/aigateway"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/unbuilt"
)

// Version is the release that this adapter was tested with. A test compares it with
// deploy/bifrost/VERSION.
const Version = "v2.9.2"

var (
	_ aigateway.HealthInspector      = (*Client)(nil)
	_ aigateway.ConfigurationChecker = (*Evidence)(nil)
	_ aigateway.EvidenceLister       = (*Evidence)(nil)
)

// Inspect implements aigateway.HealthInspector. Not built yet: it never says that something is good.
func (c *Client) Inspect(context.Context) aigateway.HealthReport {
	return aigateway.HealthReport{Liveness: unbuilt.Err.Code}
}

// CheckConfiguration implements aigateway.ConfigurationChecker.
func (e *Evidence) CheckConfiguration(context.Context) ([]string, error) { return nil, unbuilt.Err }

// ListEvidence implements aigateway.EvidenceLister.
func (e *Evidence) ListEvidence(context.Context, time.Time, time.Time, []aigateway.Purpose) ([]aigateway.PlatformCall, error) {
	return nil, unbuilt.Err
}
