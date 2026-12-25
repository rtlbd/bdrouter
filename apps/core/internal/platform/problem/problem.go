// Package problem holds the refusals of the Management and Admin APIs as Go errors. The code
// that finds out why a request is refused returns one of them, and the HTTP layer writes it
// without knowing the case (docs/API_SPECIFICATION.md, section 4.2). Every other error is a
// fault of Core: it is logged, and the caller learns nothing but that.
package problem

import (
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/httpserver"
)

// Error is a refusal. Two of them are the same for errors.Is when their codes are.
type Error struct {
	Status  int
	Code    string
	Title   string // for humans; no secret and no text from elsewhere
	Details httpserver.ProblemDetails

	RetryAfter time.Duration // with 429 and 503
}

func (e *Error) Error() string { return e.Code }

// Is compares the codes, so that a refusal with details equals the one below without.
func (e *Error) Is(other error) bool {
	var o *Error
	return errors.As(other, &o) && o.Code == e.Code
}

func refusal(status int, code, title string) *Error {
	return &Error{Status: status, Code: code, Title: title}
}

// The refusals of both APIs. Return them as they are, or a copy with details.
var (
	Malformed          = refusal(http.StatusBadRequest, "malformed_request", "The request cannot be read.")
	Unauthenticated    = refusal(http.StatusUnauthorized, "unauthenticated", "Sign in first.")
	InvalidCredentials = refusal(http.StatusUnauthorized, "invalid_credentials", "The credentials are not valid.")
	MFARequired        = refusal(http.StatusForbidden, "mfa_required", "The login needs the second factor.")
	CSRFFailed         = refusal(http.StatusForbidden, "csrf_failed", "The request cannot be attributed to this site.")
	Forbidden          = refusal(http.StatusForbidden, "forbidden", "This action is not allowed.")
	Reauthenticate     = refusal(http.StatusForbidden, "reauthentication_required", "Confirm this with your password.")
	NotFound           = refusal(http.StatusNotFound, "not_found", "This resource does not exist.")
	Conflict           = refusal(http.StatusConflict, "conflict", "The current state does not allow this.")
	TooLarge           = refusal(httpserver.BodyTooLarge.Status, httpserver.BodyTooLarge.Code, httpserver.BodyTooLarge.Message)

	IdempotencyInProgress = refusal(http.StatusConflict, "idempotency_in_progress", "The first request with this key is still running.")
	IdempotencyKeyReused  = refusal(http.StatusConflict, "idempotency_key_reused", "This key was used for another request.")

	SelfApproval       = refusal(http.StatusForbidden, "self_approval_not_allowed", "Another staff user has to decide.")
	SingleOperatorCap  = refusal(http.StatusForbidden, "single_operator_cap_exceeded", "The amount is above what one person may still approve today.")
	GuardRail          = refusal(http.StatusForbidden, "guard_rail_exceeded", "This change is larger than one person may approve alone.")
	ApprovalNotPending = refusal(http.StatusConflict, "approval_not_pending", "The request was decided, cancelled, or has expired.")
	ApprovalNotApplied = refusal(http.StatusConflict, "approval_precondition_failed", "The change cannot be applied any more.")

	invalid     = refusal(http.StatusUnprocessableEntity, "validation_failed", "The request is not valid.")
	rateLimited = refusal(http.StatusTooManyRequests, "rate_limited", "Too many attempts. Try again later.")
	unmet       = refusal(http.StatusConflict, "activation_rule_not_met", "The conditions for this status are not met.")
	replay      = refusal(http.StatusConflict, "idempotency_replay", "This request was completed before. Its secret is not shown again.")
	unavailable = refusal(http.StatusServiceUnavailable, "service_unavailable", "The service is not available at the moment.")
	internal    = refusal(http.StatusInternalServerError, "internal_error", "An internal error occurred.")
)

// With returns a copy of the refusal with a sentence about this occurrence.
func (e *Error) With(detail string) *Error {
	c := *e
	c.Details.Detail = detail
	return &c
}

// Throttled tells the caller when the next attempt makes sense.
func Throttled(wait time.Duration) *Error {
	c := *rateLimited
	c.RetryAfter = max(wait, time.Second)
	return &c
}

// Unavailable says that something Core needs is away or overloaded. Return it inside an error that
// says what: Write logs that error.
func Unavailable(wait time.Duration) *Error {
	c := *unavailable
	c.RetryAfter = max(wait, time.Second)
	return &c
}

// Replay is the answer to the repetition of a request whose answer held a secret.
func Replay(resourceType string, id uuid.UUID) *Error {
	c := *replay
	c.Details.ResourceType, c.Details.ResourceID = resourceType, &id
	return &c
}

// Unmet refuses to start a route or a model. The words are those of route_unmet and model_unmet in
// the database, all that apply.
func Unmet(words []string) *Error {
	c := *unmet
	c.Details.Unmet = words
	return &c
}

// Invalid is the refusal of one field. Check collects several.
func Invalid(field, message string) *Error {
	c := *invalid
	c.Details.Errors = []httpserver.FieldError{{Field: field, Message: message}}
	return &c
}

// Check collects what is wrong with the fields of a request.
type Check struct{ found []httpserver.FieldError }

// That records the message unless the condition holds, and reports whether it does.
func (c *Check) That(ok bool, field, message string) bool {
	if !ok {
		c.found = append(c.found, httpserver.FieldError{Field: field, Message: message})
	}
	return ok
}

// Text checks the length in characters. It refuses control characters, which PostgreSQL or a mail
// header would not take, and bytes that are no UTF-8, which a query parameter can hold.
func (c *Check) Text(field, value string, shortest, longest int) bool {
	n := utf8.RuneCountInString(value)
	return c.That(n >= shortest && n <= longest, field, "Must have from "+strconv.Itoa(shortest)+" to "+strconv.Itoa(longest)+" characters.") &&
		c.That(utf8.ValidString(value), field, "Must be UTF-8.") &&
		c.That(!strings.ContainsFunc(value, unicode.IsControl), field, "Must not contain control characters.")
}

// Err returns the refusal, or nil when every field is valid.
func (c *Check) Err() error {
	if len(c.found) == 0 {
		return nil
	}
	e := *invalid
	e.Details.Errors = c.found
	return &e
}

// lockNotAvailable is how PostgreSQL ends a statement that waited for a lock longer than lock_timeout.
const lockNotAvailable = "55P03"

// Write answers a request with an error. A lock that somebody held for too long is no fault of Core: the
// same request can work a moment later.
func Write(w http.ResponseWriter, r *http.Request, log *slog.Logger, err error) {
	e, ofDatabase := internal, (*pgconn.PgError)(nil)
	if !errors.As(err, &e) && errors.As(err, &ofDatabase) && ofDatabase.Code == lockNotAvailable {
		e = Unavailable(time.Second)
	}
	gone := e == internal && r.Context().Err() != nil // the caller, which is no fault
	if e.Status >= http.StatusInternalServerError && !gone {
		log.Error("request failed", "request_id", httpserver.RequestID(r.Context()).String(), "error", err.Error())
	}
	if e.RetryAfter > 0 {
		w.Header().Set("Retry-After", strconv.FormatInt(int64((e.RetryAfter+time.Second-1)/time.Second), 10))
	}
	httpserver.WriteProblemDetails(w, r, httpserver.APIError{Status: e.Status, Code: e.Code, Message: e.Title}, e.Details)
}
