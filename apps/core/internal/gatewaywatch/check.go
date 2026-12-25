package gatewaywatch

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/rtlbd/bdrouter/apps/core/internal/aigateway"
	"github.com/rtlbd/bdrouter/apps/core/internal/billing"
	"github.com/rtlbd/bdrouter/apps/core/internal/catalog"
)

// Why a probe or a check failed. The contract of the Admin API has the same words. The database knows
// two more that it writes itself: route_changed, and worker_lost for a probe whose worker is gone.
const (
	routeRefused       = "route_refused"
	refusedByProvider  = "credential_refused" // #nosec G101 -- a word, no secret
	rateLimited        = "rate_limited"
	timeout            = "timeout"
	gatewayUnreachable = "gateway_unreachable" // says nothing about the route, like workerLost
	outcomeUnknown     = "outcome_unknown"
	providerError      = "provider_error"
	gatewayError       = "gateway_error"
	usageMissing       = "usage_missing"
	otherRouteServed   = "other_route_served"
	workerLost         = "worker_lost"
	capNotEnforced     = string(catalog.CapNotEnforced)
	outputAboveCap     = string(catalog.OutputAboveCap)
)

// disprovesCap reports whether a failure shows that a hold on the provider model is no upper bound.
func disprovesCap(failure string) bool { return failure == capNotEnforced || failure == outputAboveCap }

// route is a route with the names that the gateway has for it.
type route struct {
	id, providerModelID uuid.UUID
	model               string // the slug
	upstream            aigateway.Route
}

const routeColumns = `
       pm.id, m.slug, g.name, p.gateway_provider_name, pm.upstream_model_id`

const routeTables = `
  JOIN models m           ON m.id = r.model_id
  JOIN provider_models pm ON pm.id = r.provider_model_id
  JOIN providers p        ON p.id = pm.provider_id
  JOIN gateway_profiles g ON g.id = r.gateway_profile_id`

func (r *route) columns() []any {
	return []any{&r.providerModelID, &r.model, &r.upstream.Profile, &r.upstream.Provider, &r.upstream.Model}
}

// try asks the route for one word and returns why it is not fit, or nothing. It makes one call to the
// provider and stores nothing.
func (s *Service) try(ctx context.Context, r route, attempt uuid.UUID, purpose aigateway.Purpose) string {
	call, cancel := context.WithTimeout(ctx, s.callTimeout)
	defer cancel()
	response, err := s.gateway.Chat(call, aigateway.ChatRequest{
		Purpose: purpose, AttemptID: attempt, Route: r.upstream, MaxOutputTokens: aigateway.MinOutputTokens,
		Messages: []aigateway.Message{{Role: "user", Parts: aigateway.Text("Reply with the word ok.")}},
	})
	failure := unfit(r.upstream, response)
	if err != nil {
		failure = failed(ctx, call, err)
	}
	s.log.Info("route tried", "purpose", string(purpose), "route_id", r.id.String(), "model", r.model,
		"attempt_id", attempt.String(), "failure", failure)
	return failure
}

// unfit judges an answer. An empty text is fine: a model that reasons can use up the cap before it.
func unfit(asked aigateway.Route, got aigateway.ChatResponse) string {
	switch {
	case aboveCap(got.Usage):
		return outputAboveCap // whoever served it: the hold of a customer would not have covered it
	case got.Served != aigateway.ServedRoute{} && got.Served != aigateway.ServedRoute{Provider: asked.Provider, Model: asked.Model}:
		return otherRouteServed
	case got.FinishReason == "":
		return providerError
	case billing.Unknown(got.Usage), got.Usage.Estimated, got.Usage.InputTokens <= 0, got.Usage.OutputTokens <= 0:
		return usageMissing // customers pay by it, and a count that is left out is not charged
	default:
		return ""
	}
}

// aboveCap says that the provider itself counted more output than it was allowed.
func aboveCap(u *aigateway.Usage) bool {
	return u != nil && !u.Estimated && u.OutputTokens > aigateway.MinOutputTokens
}

// failed gives the word for a call without an answer. The process has the context, and the call the one
// with its deadline.
func failed(process, call context.Context, err error) string {
	e := &aigateway.Error{Reason: aigateway.ReasonOutcomeUnknown}
	_ = errors.As(err, &e) // the port has no other error
	switch e.Reason {
	case aigateway.ReasonCapNotEnforced:
		return capNotEnforced
	case aigateway.ReasonRouteRefused:
		return routeRefused
	case aigateway.ReasonCredentials:
		return refusedByProvider
	case aigateway.ReasonRateLimited:
		return rateLimited
	case aigateway.ReasonTimeout:
		return timeout
	}
	lost := e.Reason == aigateway.ReasonUnreachable || e.Reason == aigateway.ReasonOutcomeUnknown
	switch {
	case aboveCap(e.BilledUsage):
		return outputAboveCap
	case !lost && (e.FaultDomain == aigateway.FaultProvider || e.FaultDomain == aigateway.FaultCaller):
		return providerError
	case process.Err() != nil:
		return workerLost // the call was cancelled, so its error is not about the route
	case e.Reason == aigateway.ReasonUnreachable:
		return gatewayUnreachable
	case call.Err() != nil:
		return timeout
	case e.Reason == aigateway.ReasonOutcomeUnknown:
		return outcomeUnknown
	default:
		return gatewayError // a fault of the gateway, or one of its policies
	}
}

// store calls the function of the database that stores a result, and reports the routes that it stopped.
// It returns what the function says: whether the result counts. The function gets the arguments after
// the provider model; the last one is the failure.
func (s *Service) store(ctx context.Context, function string, r route, attempt uuid.UUID, failure string, args ...any) (bool, error) {
	ctx, cancel := storing(ctx)
	defer cancel()
	var word *string // null for a result that is good
	if failure != "" {
		word = &failure
	}
	var counts, served bool
	// The statement sees the tables as they were before the function changes them.
	err := s.pool.QueryRow(ctx, "SELECT "+function+`,
		       pm.cap_verified OR EXISTS (SELECT FROM model_routes a WHERE a.provider_model_id = pm.id AND a.status = 'active')
		  FROM provider_models pm WHERE pm.id = $1`, append(append([]any{r.providerModelID}, args...), word)...).Scan(&counts, &served)
	if errors.Is(err, pgx.ErrNoRows) {
		err = errors.New("the provider model does not exist")
	}
	if !disprovesCap(failure) {
		return counts, err
	}
	about := []any{"provider_model_id", r.providerModelID.String(), "route_id", r.id.String(), "model", r.model,
		"attempt_id", attempt.String(), "finding", failure}
	switch {
	case err != nil:
		s.alerts.now(routeNotDisabled, append(about, "error", err.Error())...) // the next answer above the cap tries again
	case served:
		s.alerts.now(routeStopped, about...)
	}
	return counts, err
}
