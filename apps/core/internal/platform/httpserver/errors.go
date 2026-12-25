package httpserver

import (
	"encoding/json"
	"net/http"

	"github.com/google/uuid"
)

// APIError is an error answer authored by Core. Message is shown to the caller, so it
// never contains text that came from the gateway, a provider or the database.
type APIError struct {
	Status  int
	Code    string
	Message string
	Param   string // the offending request field, if there is one
}

// ErrorWriter renders an error in the format of one API surface.
type ErrorWriter func(http.ResponseWriter, *http.Request, APIError)

// WriteOpenAIError renders the error object of the Inference API.
func WriteOpenAIError(w http.ResponseWriter, _ *http.Request, e APIError) {
	writeJSON(w, "application/json", e.Status, OpenAIErrorBody(e))
}

// OpenAIErrorBody returns the error object of the Inference API, which a stream sends as an
// event of its own.
func OpenAIErrorBody(e APIError) any {
	type object struct {
		Message string  `json:"message"`
		Type    string  `json:"type"`
		Code    string  `json:"code"`
		Param   *string `json:"param"`
	}
	body := object{Message: e.Message, Type: OpenAIErrorType(e.Status), Code: e.Code}
	if e.Param != "" {
		body.Param = &e.Param
	}
	return map[string]object{"error": body}
}

// OpenAIErrorType returns the type of an error. It follows the error table of the API
// specification, in which the HTTP status determines the type.
func OpenAIErrorType(status int) string {
	switch status {
	case http.StatusBadRequest, http.StatusRequestEntityTooLarge:
		return "invalid_request_error"
	case http.StatusUnauthorized:
		return "authentication_error"
	case http.StatusPaymentRequired:
		return "insufficient_balance"
	case http.StatusForbidden:
		return "permission_error"
	case http.StatusNotFound:
		return "not_found_error"
	case http.StatusTooManyRequests:
		return "rate_limit_error"
	case http.StatusBadGateway, http.StatusGatewayTimeout:
		return "upstream_error"
	default:
		return "api_error"
	}
}

// WriteProblem renders the problem details (RFC 9457) of the Management and Admin APIs.
func WriteProblem(w http.ResponseWriter, r *http.Request, e APIError) {
	WriteProblemDetails(w, r, e, ProblemDetails{})
}

// ProblemDetails are the members of a problem that not every one has.
type ProblemDetails struct {
	Detail       string       `json:"detail,omitempty"`
	Errors       []FieldError `json:"errors,omitempty"`
	ResourceType string       `json:"resource_type,omitempty"`
	ResourceID   *uuid.UUID   `json:"resource_id,omitempty"`
	Unmet        []string     `json:"unmet,omitempty"` // conditions, as words of the contract
}

// FieldError says what is wrong with one field, query parameter or header.
type FieldError struct {
	Field   string `json:"field"`
	Message string `json:"message"`
}

// WriteProblemDetails is WriteProblem with more members.
func WriteProblemDetails(w http.ResponseWriter, r *http.Request, e APIError, details ProblemDetails) {
	writeJSON(w, "application/problem+json", e.Status, struct {
		Type      string `json:"type"`
		Title     string `json:"title"`
		Status    int    `json:"status"`
		Code      string `json:"code"`
		RequestID string `json:"request_id"`
		ProblemDetails
	}{"urn:bdrouter:problem:" + e.Code, e.Message, e.Status, e.Code, RequestID(r.Context()).String(), details})
}

// WriteJSON writes a JSON answer.
func WriteJSON(w http.ResponseWriter, status int, body any) {
	writeJSON(w, "application/json", status, body)
}

func writeJSON(w http.ResponseWriter, contentType string, status int, body any) {
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	// The status line is sent; a write error means that the caller has gone.
	_ = json.NewEncoder(w).Encode(body)
}
