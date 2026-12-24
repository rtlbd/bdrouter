// Package inference serves the OpenAI-compatible API: it takes a request through the ten
// steps of docs/ARCHITECTURE.md section 8.1, as far as Phase 1 implements them.
package inference

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/shopspring/decimal"

	"github.com/rtlbd/bdrouter/apps/core/internal/aigateway"
	"github.com/rtlbd/bdrouter/apps/core/internal/apikeys"
	"github.com/rtlbd/bdrouter/apps/core/internal/billing"
	"github.com/rtlbd/bdrouter/apps/core/internal/catalog"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/httpserver"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
	"github.com/rtlbd/bdrouter/apps/core/internal/pricing"
	"github.com/rtlbd/bdrouter/apps/core/internal/wallet"
)

// Starting values of what become system settings in a later phase.
const (
	reservationSafetyBps = 500
	platformOutputCap    = 32_768

	// maxRequestDuration bounds the call to the gateway. It must be longer than the gateway's
	// own timeout, all its retries and back-off included, so that the gateway gives up first.
	maxRequestDuration = 5 * time.Minute

	// leaseMargin covers what the owner of a hold does around the call to the gateway.
	leaseMargin = time.Minute

	// HoldLease is how long the owner of a hold may need from placing it to closing it.
	HoldLease = maxRequestDuration + leaseMargin

	// The hold outlives the call by the time in which evidence of it can still arrive.
	gatewayRetryBudget = 5 * time.Minute
	evidenceGrace      = 10 * time.Minute
)

// retryAfter is what 429 and 503 answers tell the client to wait, in seconds.
const retryAfter = "5"

// Service serves the Inference API.
type Service struct {
	keys    apikeys.Authenticator
	catalog catalog.Catalog
	prices  pricing.Book
	billing *billing.Billing
	gateway aigateway.Chatter
	log     *slog.Logger
	alerts  *prometheus.CounterVec

	maxDuration time.Duration
}

// New returns the service. Without a gateway (nil) it refuses every request before it
// touches a wallet.
func New(pool *pgxpool.Pool, pepper config.Secret, gateway aigateway.Chatter, log *slog.Logger, registry prometheus.Registerer) *Service {
	s := &Service{
		keys:    apikeys.Authenticator{Pool: pool, Pepper: pepper},
		catalog: catalog.Catalog{Pool: pool},
		prices:  pricing.Book{Pool: pool},
		billing: billing.New(pool),
		gateway: gateway,
		log:     log,
		alerts: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "bdrouter_inference_alerts_total",
			Help: "Events of the inference path that staff must look at.",
		}, []string{"event"}),
		maxDuration: maxRequestDuration,
	}
	registry.MustRegister(s.alerts)
	return s
}

// Routes returns the endpoints of the Inference API.
func (s *Service) Routes() []httpserver.Route {
	return []httpserver.Route{{Pattern: "POST /v1/chat/completions", Handler: http.HandlerFunc(s.chatCompletions)}}
}

func (s *Service) chatCompletions(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	principal, err := s.authenticate(r)
	if err != nil {
		s.refuse(w, r, err)
		return
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			s.refuse(w, r, &refusal{httpserver.BodyTooLarge})
			return
		}
		s.refuse(w, r, &refusal{*invalid("", "The request body could not be read.")})
		return
	}
	call, problem := parseChat(body)
	if problem != nil {
		s.refuse(w, r, &refusal{*problem})
		return
	}
	a, err := s.admit(ctx, w.Header(), principal, call)
	if err != nil {
		s.refuse(w, r, err)
		return
	}
	answer, problem := s.run(ctx, a)
	if problem != nil {
		writeError(w, r, *problem)
		return
	}
	httpserver.WriteJSON(w, http.StatusOK, answer)
}

// refusal is an answer to a request that Core refuses before it places a hold.
type refusal struct{ answer httpserver.APIError }

func (r *refusal) Error() string { return r.answer.Code }

// refuse answers a request that was not admitted. An error that is no refusal is a fault
// of Core.
func (s *Service) refuse(w http.ResponseWriter, r *http.Request, err error) {
	var known *refusal
	if errors.As(err, &known) {
		writeError(w, r, known.answer)
		return
	}
	if r.Context().Err() == nil { // otherwise the caller has gone, which is no fault
		s.log.Error("request failed before dispatch", "request_id", httpserver.RequestID(r.Context()).String(), "error", err.Error())
	}
	writeError(w, r, errInternal)
}

func writeError(w http.ResponseWriter, r *http.Request, e httpserver.APIError) {
	if e.Status == http.StatusTooManyRequests || e.Status == http.StatusServiceUnavailable {
		w.Header().Set("Retry-After", retryAfter)
	}
	httpserver.WriteOpenAIError(w, r, e)
}

func (s *Service) authenticate(r *http.Request) (apikeys.Principal, error) {
	scheme, key, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	if !strings.EqualFold(scheme, "Bearer") {
		return apikeys.Principal{}, &refusal{errInvalidKey}
	}
	principal, err := s.keys.Authenticate(r.Context(), key)
	if errors.Is(err, apikeys.ErrInvalid) {
		return apikeys.Principal{}, &refusal{errInvalidKey}
	}
	return principal, err
}

// admitted is a request with a hold.
type admitted struct {
	id        uuid.UUID
	routeID   uuid.UUID
	modelSlug string
	versions  pricing.Versions
	upstream  aigateway.ChatRequest
}

// admit routes and prices a request and places its hold. It sets the header that tells the
// customer the output cap.
func (s *Service) admit(ctx context.Context, header http.Header, p apikeys.Principal, call chatCall) (admitted, error) {
	route, err := s.catalog.ChatRoute(ctx, call.model)
	switch {
	case errors.Is(err, catalog.ErrNotFound):
		return admitted{}, &refusal{errModelNotFound}
	case errors.Is(err, catalog.ErrNoRoute):
		return admitted{}, &refusal{errModelNoRoute}
	case err != nil:
		return admitted{}, err
	}
	limit := outputCap(call.requestedCap, route.DefaultOutputCap, route.MaxOutputTokens)
	header.Set("X-Bdrouter-Max-Output-Tokens", strconv.FormatInt(limit, 10))

	funds, err := s.billing.Wallet(ctx, p.OrgID)
	if err != nil {
		return admitted{}, err
	}
	versions, err := s.prices.Current(ctx, route.ModelID, route.ProviderModelID, funds.Currency)
	if errors.Is(err, pricing.ErrUnavailable) {
		s.alert("pricing_unavailable", httpserver.RequestID(ctx), "model", route.ModelSlug)
		return admitted{}, &refusal{errPricing}
	}
	if err != nil {
		return admitted{}, err
	}
	quote, err := versions.Quote(call.estimate, limit, reservationSafetyBps)
	if err != nil {
		return admitted{}, err
	}
	if s.gateway == nil {
		return admitted{}, &refusal{errUnavailable}
	}

	a := admitted{
		id: httpserver.RequestID(ctx), routeID: route.RouteID, modelSlug: route.ModelSlug, versions: versions,
		upstream: call.upstream,
	}
	a.upstream.AttemptID, a.upstream.RequestID, a.upstream.OrgID = ids.New(), a.id, p.OrgID
	a.upstream.Route, a.upstream.MaxOutputTokens = route.Gateway, limit
	err = s.billing.Reserve(ctx, billing.Request{
		ID: a.id, AttemptID: a.upstream.AttemptID, OrgID: p.OrgID, APIKeyID: p.KeyID,
		ModelID: route.ModelID, ProviderModelID: route.ProviderModelID,
		GatewayProfileID: route.GatewayProfileID, GatewayInstance: route.GatewayInstance,
		WalletID: funds.ID, Quote: quote,
		Lease:  s.maxDuration + leaseMargin,
		Expiry: s.maxDuration + gatewayRetryBudget + evidenceGrace,
	})
	if errors.Is(err, wallet.ErrNotAdmitted) {
		return admitted{}, s.notAdmitted(ctx, p.OrgID, quote.HoldMicros)
	}
	return a, err
}

// notAdmitted explains why the wallet refused a hold. It reads the wallet again only to
// select the answer.
func (s *Service) notAdmitted(ctx context.Context, orgID uuid.UUID, holdMicros int64) error {
	funds, err := s.billing.Wallet(ctx, orgID)
	if err != nil {
		return err
	}
	if !funds.Active {
		return &refusal{errWalletInactive}
	}
	units := func(micros int64) string { return decimal.New(micros, -6).StringFixed(6) }
	return &refusal{httpserver.APIError{
		Status: http.StatusPaymentRequired, Code: "insufficient_balance",
		Message: fmt.Sprintf("Insufficient balance: this request needs a hold of %[1]s %[3]s and %[2]s %[3]s is available.",
			units(holdMicros), units(funds.AvailableMicros), funds.Currency),
	}}
}

// run takes an admitted request to its end. From here on nothing depends on the customer
// staying connected: the upstream call is always drained (ADR-16), and the hold is always
// closed or knowingly left open. Exactly one of the results is set.
func (s *Service) run(ctx context.Context, a admitted) (*chatCompletion, *httpserver.APIError) {
	if err := s.billing.Start(ctx, a.id); err != nil {
		s.log.Error("request not dispatched", "request_id", a.id.String(), "error", err.Error())
		s.release(ctx, a, errInternal, billing.Result{Outcome: billing.OutcomePlatformError}, nil)
		return nil, &errInternal
	}
	response, timedOut, err := dispatch(ctx, s.gateway, a.upstream, s.maxDuration, func() {
		if err := s.billing.MarkTermination(ctx, a.id, billing.CauseBackstopTimeout); err != nil {
			s.log.Error("termination cause not stored", "request_id", a.id.String(), "error", err.Error())
		}
	})
	if err != nil {
		answer := s.fail(ctx, a, err, timedOut)
		return nil, &answer
	}
	usage := s.succeed(ctx, a, response)
	answer := encodeChat(a.id, a.modelSlug, time.Now(), response, usage)
	return &answer, nil
}

// dispatch makes the upstream call and waits for its end, also when the customer has gone.
// After the limit, Core gives up: it calls beforeClose, which stores the reason, and only
// then closes the connection. timedOut reports whether it did.
func dispatch(ctx context.Context, gateway aigateway.Chatter, r aigateway.ChatRequest, limit time.Duration, beforeClose func()) (response aigateway.ChatResponse, timedOut bool, err error) {
	call, cancel := context.WithCancelCause(context.WithoutCancel(ctx))
	defer cancel(nil)
	timer := time.AfterFunc(limit, func() {
		beforeClose()
		cancel(errBackstop)
	})
	defer timer.Stop()
	response, err = gateway.Chat(call, r)
	return response, errors.Is(context.Cause(call), errBackstop), err
}

var errBackstop = errors.New("the maximum request duration is over")

// succeed settles an answered request. It returns the usage, or nil when it is not known.
func (s *Service) succeed(ctx context.Context, a admitted, r aigateway.ChatResponse) *aigateway.Usage {
	result := billing.Result{Outcome: billing.OutcomeSuccess, UpstreamStatus: r.UpstreamStatus, Served: r.Served}
	switch {
	case ctx.Err() != nil:
		result.Outcome = billing.OutcomeClientCancelled
	case r.FinishReason == aigateway.FinishContentFilter:
		result.Outcome = billing.OutcomeContentFiltered
	}
	if ctx.Err() == nil {
		result.HTTPStatus = http.StatusOK
	}
	if want := (aigateway.ServedRoute{Provider: a.upstream.Route.Provider, Model: a.upstream.Route.Model}); r.Served != want && r.Served != (aigateway.ServedRoute{}) {
		s.alert("served_by_another_route", a.id)
	}

	// Only usage that the provider reported may be charged here. For everything else,
	// evidence has to be looked up first, which Phase 2 adds.
	u := r.Usage
	if u == nil || u.TotalTokens == 0 || u.InputTokens == 0 && u.OutputTokens == 0 || u.Estimated {
		s.park(ctx, a, "usage_unknown", "", result)
		return nil
	}
	priced, err := billing.Price(a.versions, *u)
	if err != nil {
		s.log.Error("usage not priced", "request_id", a.id.String(), "error", err.Error())
		s.park(ctx, a, "usage_invalid", "", result)
		return nil
	}
	if anomaly := a.versions.Anomaly(*u); anomaly != "" {
		s.alert("usage_anomaly", a.id, "anomaly", anomaly)
	}
	if u.OutputTokens > a.upstream.MaxOutputTokens {
		s.alert("output_above_cap", a.id, "output_tokens", u.OutputTokens, "output_cap", a.upstream.MaxOutputTokens)
	}
	closed, err := s.billing.Settle(ctx, a.id, priced, result)
	switch {
	case errors.Is(err, wallet.ErrClosed):
		s.alert("hold_already_closed", a.id)
	case err != nil:
		// The hold stays. The customer still gets the answer.
		s.alert("settlement_failed", a.id, "error", err.Error())
	case closed.OverageMicros() > 0:
		s.alert("overage", a.id, "hold_micros", closed.HoldMicros, "charge_micros", closed.ChargeMicros,
			"overage_micros", closed.OverageMicros(), "balance_after_micros", closed.BalanceAfterMicros)
	}
	return u
}

// fail closes a request that got no answer from the model and returns the customer's error.
func (s *Service) fail(ctx context.Context, a admitted, err error, timedOut bool) httpserver.APIError {
	var e *aigateway.Error
	if !errors.As(err, &e) {
		// The port promises one error type. Without it, nobody knows what was billed.
		e = &aigateway.Error{FaultDomain: aigateway.FaultGateway, Reason: aigateway.ReasonOutcomeUnknown}
	}
	result := billing.Result{FaultDomain: e.FaultDomain, UpstreamStatus: e.UpstreamStatus}
	if timedOut {
		result.FaultDomain = aigateway.FaultGateway
		s.park(ctx, a, "backstop_timeout", billing.CauseBackstopTimeout, answered(ctx, result, errTimeout))
		return errTimeout
	}
	f := classify(e)
	if f.unknown {
		s.park(ctx, a, f.alert, billing.CauseConnectionLost, answered(ctx, result, f.answer))
		return f.answer
	}
	if f.alert != "" {
		s.alert(f.alert, a.id, "fault_domain", string(e.FaultDomain), "upstream_status", e.UpstreamStatus)
	}
	if e.Reason == aigateway.ReasonCapNotEnforced {
		// Without the cap, a hold is no upper bound. No further request may use the route.
		disable, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if err := s.catalog.DisableRoute(disable, a.routeID); err != nil {
			s.alert("route_not_disabled", a.id, "error", err.Error())
		}
	}
	var absorbed *billing.Priced
	if e.BilledUsage != nil {
		if priced, err := billing.Price(a.versions, *e.BilledUsage); err != nil {
			s.alert("usage_invalid", a.id, "error", err.Error())
		} else {
			absorbed = &priced
		}
	}
	result.Outcome = f.outcome
	s.release(ctx, a, f.answer, result, absorbed)
	return f.answer
}

func (s *Service) release(ctx context.Context, a admitted, answer httpserver.APIError, r billing.Result, absorbed *billing.Priced) {
	if err := s.billing.Release(ctx, a.id, answered(ctx, r, answer), absorbed); err != nil {
		s.alert("release_failed", a.id, "error", err.Error())
	}
}

// park leaves the hold in place for deferred settlement, which Phase 2 adds.
func (s *Service) park(ctx context.Context, a admitted, event string, cause billing.Cause, r billing.Result) {
	s.alert(event, a.id, "model", a.modelSlug)
	if err := s.billing.Park(ctx, a.id, cause, r); err != nil {
		s.alert("park_failed", a.id, "error", err.Error())
	}
}

// answered adds the error that the customer gets, if the customer is still there.
func answered(ctx context.Context, r billing.Result, e httpserver.APIError) billing.Result {
	r.ErrorType, r.ErrorCode = httpserver.OpenAIErrorType(e.Status), e.Code
	if ctx.Err() == nil {
		r.HTTPStatus = e.Status
	}
	return r
}

// alert logs and counts an event that staff must look at.
func (s *Service) alert(event string, requestID uuid.UUID, attrs ...any) {
	s.alerts.WithLabelValues(event).Inc()
	s.log.Error("inference alert", append([]any{"event", event, "request_id", requestID.String()}, attrs...)...)
}
