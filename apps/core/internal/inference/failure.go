package inference

import (
	"net/http"

	"github.com/rtlbd/bdrouter/apps/core/internal/aigateway"
	"github.com/rtlbd/bdrouter/apps/core/internal/billing"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/httpserver"
)

// Answers of Core. None contains text of the gateway or the provider.
var (
	errInvalidKey     = httpserver.APIError{Status: http.StatusUnauthorized, Code: "invalid_api_key", Message: "The API key is missing or not valid."}
	errModelNotFound  = httpserver.APIError{Status: http.StatusNotFound, Code: "model_not_found", Message: "This model does not exist.", Param: "model"}
	errModelNoRoute   = httpserver.APIError{Status: http.StatusServiceUnavailable, Code: "model_unavailable", Message: "This model is not available at the moment."}
	errPricing        = httpserver.APIError{Status: http.StatusServiceUnavailable, Code: "pricing_unavailable", Message: "This model cannot be priced at the moment."}
	errWalletInactive = httpserver.APIError{Status: http.StatusForbidden, Code: "wallet_inactive", Message: "The wallet of this organization is not active."}
	errInternal       = httpserver.APIError{Status: http.StatusInternalServerError, Code: "internal_error", Message: "The request failed because of an internal error."}

	errInvalidUpstream = httpserver.APIError{Status: http.StatusBadRequest, Code: "invalid_request", Message: "The model rejected the request as invalid."}
	errContextLength   = httpserver.APIError{Status: http.StatusBadRequest, Code: "context_length_exceeded", Message: "The input is too long for this model.", Param: "messages"}
	errContentFilter   = httpserver.APIError{Status: http.StatusBadRequest, Code: "content_filter", Message: "The provider's content filter rejected the request."}
	errRateLimited     = httpserver.APIError{Status: http.StatusTooManyRequests, Code: "rate_limit_exceeded", Message: "The model is receiving too many requests. Try again later."}
	errUpstream        = httpserver.APIError{Status: http.StatusBadGateway, Code: "upstream_error", Message: "The model could not answer the request."}
	errUnavailable     = httpserver.APIError{Status: http.StatusServiceUnavailable, Code: "service_unavailable", Message: "The service is not available at the moment."}
	errTimeout         = httpserver.APIError{Status: http.StatusGatewayTimeout, Code: "upstream_timeout", Message: "The model did not answer in time."}
)

// failure is what Core does about an error of the gateway port: one row of the failure
// table in docs/ARCHITECTURE.md section 8.5.
type failure struct {
	answer  httpserver.APIError
	outcome billing.Outcome
	alert   string // the event that staff must look at, or ""
	unknown bool   // the provider may bill the request, so the hold must stay
}

func classify(e *aigateway.Error) failure {
	switch e.Reason {
	case aigateway.ReasonOutcomeUnknown:
		return failure{answer: errUpstream, unknown: true, alert: "outcome_unknown"}
	case aigateway.ReasonContextLength:
		return failure{answer: errContextLength, outcome: billing.OutcomeUpstreamError}
	case aigateway.ReasonContentFilter:
		return failure{answer: errContentFilter, outcome: billing.OutcomeUpstreamError}
	case aigateway.ReasonCredentials:
		return failure{answer: errUnavailable, outcome: billing.OutcomePlatformError, alert: "provider_refused_platform_credential"}
	case aigateway.ReasonTimeout:
		return failure{answer: errTimeout, outcome: billing.OutcomeTimeout}
	case aigateway.ReasonUnreachable:
		return failure{answer: errUnavailable, outcome: billing.OutcomeGatewayError, alert: "gateway_unreachable"}
	case aigateway.ReasonPolicyLimit:
		return failure{answer: errUnavailable, outcome: billing.OutcomeGatewayError, alert: "gateway_guard_tripped"}
	case aigateway.ReasonCapNotEnforced:
		return failure{answer: errUpstream, outcome: billing.OutcomeGatewayError, alert: "output_cap_not_enforced"}
	}
	switch e.FaultDomain {
	case aigateway.FaultCaller:
		return failure{answer: errInvalidUpstream, outcome: billing.OutcomeUpstreamError}
	case aigateway.FaultPolicy:
		return failure{answer: errUnavailable, outcome: billing.OutcomeGatewayError, alert: "gateway_misconfigured"}
	case aigateway.FaultProvider:
		if e.Reason == aigateway.ReasonRateLimited {
			return failure{answer: errRateLimited, outcome: billing.OutcomeUpstreamError}
		}
		return failure{answer: errUpstream, outcome: billing.OutcomeUpstreamError}
	default:
		return failure{answer: errUpstream, outcome: billing.OutcomeGatewayError, alert: "gateway_fault"}
	}
}
