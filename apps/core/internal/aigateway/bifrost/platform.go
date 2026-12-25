package bifrost

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"time"

	"github.com/google/uuid"

	"github.com/rtlbd/bdrouter/apps/core/internal/aigateway"
)

// Version is the release that this adapter was tested with. A test compares it with
// deploy/bifrost/VERSION.
const Version = "v2.9.2"

var (
	_ aigateway.HealthInspector      = (*Client)(nil)
	_ aigateway.ConfigurationChecker = (*Evidence)(nil)
	_ aigateway.EvidenceLister       = (*Evidence)(nil)
)

const (
	// evidencePage is the number of rows in one answer. Bifrost refuses more than 1,000 (CT-25).
	evidencePage = 500
	// evidenceReadings is how often a listing begins again because calls came in while it was read.
	evidenceReadings = 1 + 3
)

// listedRow is a row of the bulk route.
type listedRow struct {
	logRow
	Timestamp time.Time `json:"timestamp"` // the start of the call
	Metadata  struct {
		Purpose aigateway.Purpose `json:"purpose"`
	} `json:"metadata"`
}

// ListEvidence implements aigateway.EvidenceLister. Both ends belong to the window.
func (e *Evidence) ListEvidence(ctx context.Context, from, to time.Time, purposes []aigateway.Purpose) ([]aigateway.PlatformCall, error) {
	if len(purposes) == 0 || slices.Contains(purposes, "") {
		return nil, &aigateway.Error{FaultDomain: aigateway.FaultGateway} // it would mean every call of every customer
	}
	// The database of Bifrost has microseconds.
	from, to = from.UTC().Truncate(time.Microsecond), to.UTC().Truncate(time.Microsecond)
	for range evidenceReadings {
		calls, complete, failure := e.listOnce(ctx, from, to, purposes)
		if failure != nil {
			return nil, failure
		}
		if complete {
			return calls, nil
		}
	}
	return nil, notAsked(http.StatusOK)
}

// listOnce reads all pages. It is not complete when the rows changed between two of them.
func (e *Evidence) listOnce(ctx context.Context, from, to time.Time, purposes []aigateway.Purpose) ([]aigateway.PlatformCall, bool, *aigateway.Error) {
	purpose, err := json.Marshal(purposes)
	if err != nil {
		return nil, false, notAsked(0)
	}
	query := url.Values{
		"start_time": {from.Format(time.RFC3339Nano)}, "end_time": {to.Format(time.RFC3339Nano)},
		"metadata_purpose": {string(purpose)}, // one of these values
		"sort_by":          {"timestamp"}, "order": {"asc"}, "limit": {strconv.Itoa(evidencePage)},
	}
	calls := []aigateway.PlatformCall{}
	seen := map[uuid.UUID]bool{}
	var total int64
	for first := true; first || int64(len(calls)) < total; first = false {
		query.Set("offset", strconv.Itoa(len(calls)))
		a, failure := e.get(ctx, "/api/logs?"+query.Encode())
		if failure != nil {
			return nil, false, failure
		}
		var page struct {
			Logs       []listedRow `json:"logs"`
			Pagination struct {
				Total *int64 `json:"total_count"`
			} `json:"pagination"`
		}
		if a.status != http.StatusOK || json.Unmarshal(a.body, &page) != nil || page.Pagination.Total == nil {
			return nil, false, notAsked(a.status)
		}
		if first {
			total = *page.Pagination.Total
		}
		if *page.Pagination.Total != total || len(page.Logs) == 0 && int64(len(calls)) < total {
			return nil, false, nil
		}
		for _, row := range page.Logs {
			// Bifrost ignores a filter that it cannot read (CT-25). A row that does not fit
			// shows that, and then the listing says nothing.
			id, err := uuid.Parse(row.ID)
			evidence, ok := row.evidence()
			if err != nil || !ok || row.Timestamp.Before(from) || row.Timestamp.After(to) || !slices.Contains(purposes, row.Metadata.Purpose) {
				return nil, false, notAsked(a.status)
			}
			if seen[id] {
				return nil, false, nil // the rows moved between two pages
			}
			seen[id] = true
			evidence.UpstreamStatus = 0 // the bulk route leaves it out
			calls = append(calls, aigateway.PlatformCall{
				AttemptID: id, StartedAt: row.Timestamp, Purpose: row.Metadata.Purpose, Evidence: evidence,
			})
		}
	}
	return calls, int64(len(calls)) == total, nil
}

// What Core relies on. A test compares the values with deploy/bifrost/config.json.
const (
	wantPricingURL            = "file:///app/datasheets/pricing.json"
	wantModelParametersURL    = "file:///app/datasheets/model-parameters.json"
	wantEnforceAuth           = true
	wantAllowDirectKeys       = false
	wantDisableContentLogging = true
)

// CheckConfiguration implements aigateway.ConfigurationChecker. The management API can change each of
// these settings, and some of them stay in force after a restart (CT-21). The answers of Bifrost hold
// more, a part of its login among it, and nothing of that is read.
func (e *Evidence) CheckConfiguration(ctx context.Context) ([]string, error) {
	var config struct {
		Framework struct {
			PricingURL         *string `json:"pricing_url"`
			ModelParametersURL *string `json:"model_parameters_url"`
		} `json:"framework_config"`
		Client struct {
			EnforceAuth           *bool             `json:"enforce_auth_on_inference"`
			AllowDirectKeys       *bool             `json:"allow_direct_keys"`
			DisableContentLogging *bool             `json:"disable_content_logging"`
			HiddenRequestTypes    []json.RawMessage `json:"hidden_request_types"` // absent when there are none
		} `json:"client_config"`
	}
	var skills struct {
		Total *int64 `json:"total"`
	}
	var prompts struct {
		Folders *[]json.RawMessage `json:"folders"`
	}
	for _, resource := range []struct {
		path string
		into any
	}{{"/api/config", &config}, {"/api/skills?limit=1", &skills}, {"/api/prompt-repo/folders", &prompts}} {
		a, failure := e.get(ctx, resource.path)
		if failure != nil {
			return nil, failure
		}
		if a.status != http.StatusOK || json.Unmarshal(a.body, resource.into) != nil {
			return nil, notAsked(a.status)
		}
	}
	if skills.Total == nil || prompts.Folders == nil {
		return nil, notAsked(http.StatusOK) // no count is not zero
	}
	var differences []string
	check := func(name string, asExpected bool) {
		if !asExpected {
			differences = append(differences, name)
		}
	}
	check("pricing_url", is(config.Framework.PricingURL, wantPricingURL))
	check("model_parameters_url", is(config.Framework.ModelParametersURL, wantModelParametersURL))
	check("enforce_auth_on_inference", is(config.Client.EnforceAuth, wantEnforceAuth))
	check("allow_direct_keys", is(config.Client.AllowDirectKeys, wantAllowDirectKeys))
	check("disable_content_logging", is(config.Client.DisableContentLogging, wantDisableContentLogging))
	check("hidden_request_types", len(config.Client.HiddenRequestTypes) == 0)
	check("skills", *skills.Total == 0)
	check("prompt_folders", len(*prompts.Folders) == 0)
	return differences, nil
}

// is reports whether the setting has the value. An absent one has none.
func is[T comparable](setting *T, value T) bool { return setting != nil && *setting == value }
