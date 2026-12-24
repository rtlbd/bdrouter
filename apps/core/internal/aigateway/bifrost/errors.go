package bifrost

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/rtlbd/bdrouter/apps/core/internal/aigateway"
)

// failure lists the fields of an error answer that Core reads. The messages are not among
// them: they can quote the prompt or name accounts of the platform.
type failure struct {
	IsBifrostError bool `json:"is_bifrost_error"`
	Error          struct {
		Type string `json:"type"`
		Code any    `json:"code"` // a string; other types exist among providers and are ignored
	} `json:"error"`
	ExtraFields extraFields `json:"extra_fields"`
}

// classify finds out who caused a failure (CT-06, CT-09, CT-12, CT-18, CT-27).
//
// Bifrost states the domain only for refusals by its own policy and for exhausted provider
// keys. An error of the provider is passed on with its status. Bifrost's own errors look the
// same, and is_bifrost_error is false for most of them; what separates the two is that
// routing_info names a provider only when one was called.
func classify(a answer) *aigateway.Error {
	var f failure
	if json.Unmarshal(a.body, &f) != nil {
		// Not an answer of Bifrost, or a part of one. The status alone says that it failed.
		return &aigateway.Error{FaultDomain: aigateway.FaultGateway, Retryable: a.status >= 500, UpstreamStatus: a.status}
	}
	if f.ExtraFields.capNotEnforced() {
		return capNotEnforced(a.status, f.ExtraFields.BilledUsage.normalized())
	}
	e := &aigateway.Error{BilledUsage: f.ExtraFields.BilledUsage.normalized(), UpstreamStatus: a.status}
	e.FaultDomain, e.Reason, e.Retryable = f.cause(a.status)
	return e
}

func (f failure) cause(status int) (domain aigateway.FaultDomain, reason aigateway.Reason, retryable bool) {
	errorType := f.ExtraFields.ErrorType
	switch {
	case errorType == "policy_budget_exceeded", errorType == "policy_rate_limited":
		return aigateway.FaultPolicy, aigateway.ReasonPolicyLimit, true
	case strings.HasPrefix(errorType, "policy_"), strings.HasPrefix(errorType, "caller_model_"):
		// The caller that Bifrost means is Core. A profile that cannot serve a route of the
		// catalog is a wrong configuration, not a mistake of the customer.
		return aigateway.FaultPolicy, "", false
	case errorType == "provider_credentials_exhausted":
		return aigateway.FaultProvider, aigateway.ReasonCredentials, false
	case f.Error.Type == "request_dropped":
		// The queue is full. The request was not passed on.
		return aigateway.FaultGateway, aigateway.ReasonUnreachable, true
	case f.Error.Type == "request_timed_out":
		return aigateway.FaultProvider, aigateway.ReasonTimeout, true
	case f.Error.Type == "provider_connection_failed":
		return aigateway.FaultProvider, "", true
	case f.IsBifrostError, f.ExtraFields.RoutingInfo.Provider == "":
		return aigateway.FaultGateway, "", status >= 500
	}

	// From here on it is an answer of the provider.
	switch status {
	case http.StatusUnauthorized, http.StatusPaymentRequired, http.StatusForbidden:
		// Bifrost passes these on when it has no retry left or several keys were refused.
		return aigateway.FaultProvider, aigateway.ReasonCredentials, false
	case http.StatusTooManyRequests:
		return aigateway.FaultProvider, aigateway.ReasonRateLimited, true
	case http.StatusBadRequest, http.StatusConflict, http.StatusRequestEntityTooLarge, http.StatusUnprocessableEntity:
		switch f.Error.Code {
		case "context_length_exceeded":
			reason = aigateway.ReasonContextLength
		case "content_filter", "content_policy_violation":
			reason = aigateway.ReasonContentFilter
		}
		return aigateway.FaultCaller, reason, false
	default:
		// 404 is here too: Core, not the customer, chose the provider's model id.
		return aigateway.FaultProvider, "", status >= 500 || status == http.StatusRequestTimeout
	}
}
