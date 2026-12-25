package inference

import (
	"errors"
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
	errNoBalance      = httpserver.APIError{Status: http.StatusPaymentRequired, Code: "insufficient_balance"} // Message states the amounts
	// Before the key is known, and for what a key, its organization or its address may not do.
	errNotPermitted    = httpserver.APIError{Status: http.StatusForbidden, Code: "permission_denied", Message: "This API key may not be used for this operation or from this address."}
	errSuspended       = httpserver.APIError{Status: http.StatusForbidden, Code: "account_suspended", Message: "This organization is suspended or closed."}
	errModelNotAllowed = httpserver.APIError{Status: http.StatusForbidden, Code: "model_not_allowed", Message: "This API key may not use this model.", Param: "model"}
	errAddressLimited  = httpserver.APIError{Status: http.StatusTooManyRequests, Code: "rate_limit_exceeded", Message: "Too many requests without a valid API key came from this address. Try again later."}
	errRequestRate     = httpserver.APIError{Status: http.StatusTooManyRequests, Code: "rate_limit_exceeded", Message: "The requests of this minute are used up. Try again later."}
	errTokenRate       = httpserver.APIError{Status: http.StatusTooManyRequests, Code: "rate_limit_exceeded", Message: "This request needs more tokens than are left in this minute. Try again later, or with a smaller max_tokens."}
	errConcurrency     = httpserver.APIError{Status: http.StatusTooManyRequests, Code: "concurrency_limit_exceeded", Message: "Too many requests of this organization are running at the same time."}
	errInternal        = httpserver.APIError{Status: http.StatusInternalServerError, Code: "internal_error", Message: "The request failed because of an internal error."}

	errInvalidUpstream = httpserver.APIError{Status: http.StatusBadRequest, Code: "invalid_request", Message: "The model rejected the request as invalid."}
	errContextLength   = httpserver.APIError{Status: http.StatusBadRequest, Code: "context_length_exceeded", Message: "The input is too long for this model.", Param: "messages"}
	errContentFilter   = httpserver.APIError{Status: http.StatusBadRequest, Code: "content_filter", Message: "The provider's content filter rejected the request."}
	errRateLimited     = httpserver.APIError{Status: http.StatusTooManyRequests, Code: "rate_limit_exceeded", Message: "The model is receiving too many requests. Try again later."}
	errUpstream        = httpserver.APIError{Status: http.StatusBadGateway, Code: "upstream_error", Message: "The model could not answer the request."}
	errUnavailable     = httpserver.APIError{Status: http.StatusServiceUnavailable, Code: "service_unavailable", Message: "The service is not available at the moment."}
	errTimeout         = httpserver.APIError{Status: http.StatusGatewayTimeout, Code: "upstream_timeout", Message: "The model did not answer in time."}
)

// errUnaskedCalls stands for an answer with tool calls to a request without tools. Core cannot use it, like
// one that cannot be read, and the provider bills it all the same.
var errUnaskedCalls = &aigateway.Error{FaultDomain: aigateway.FaultGateway, Reason: aigateway.ReasonOutcomeUnknown, UpstreamStatus: http.StatusOK}

// failure is what Core does about a call without a complete answer: one row of the failure
// table in docs/ARCHITECTURE.md section 8.5.
type failure struct {
	answer  httpserver.APIError
	outcome billing.Outcome
	alert   string // the event that staff must look at, or ""
	// cause is set when Core does not know how the call ended. The provider may bill the
	// request, so the hold must stay.
	cause billing.Cause

	upstream aigateway.Error // what the gateway reported
}

// explain finds the failure behind an error of the gateway port. closedByCore is not empty when
// Core ended the call itself. That explains why its outcome is unknown; an answer of the
// gateway that came first still counts.
func explain(err error, closedByCore billing.Cause) failure {
	var e *aigateway.Error
	if !errors.As(err, &e) {
		// The port promises one error type. Without it, nobody knows what was billed.
		e = &aigateway.Error{FaultDomain: aigateway.FaultGateway, Reason: aigateway.ReasonOutcomeUnknown}
	}
	f := classify(e)
	f.upstream = *e
	if f.cause == "" || closedByCore == "" {
		return f
	}
	f.cause, f.answer, f.outcome, f.upstream.FaultDomain = closedByCore, errTimeout, billing.OutcomeTimeout, aigateway.FaultGateway
	switch closedByCore {
	case billing.CauseBackstopTimeout:
		f.alert = "backstop_timeout"
	case billing.CauseIdleTimeout:
		f.alert = "core_idle_timeout"
	case billing.CauseShutdown:
		// Nobody outside Core is to blame, so there is no fault domain.
		f.alert, f.answer, f.outcome, f.upstream.FaultDomain = "core_shutdown", errUnavailable, billing.OutcomePlatformError, ""
	}
	return f
}

func classify(e *aigateway.Error) failure {
	switch e.Reason {
	case aigateway.ReasonOutcomeUnknown:
		return failure{answer: errUpstream, outcome: billing.OutcomeGatewayError, alert: "outcome_unknown", cause: billing.CauseConnectionLost}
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
