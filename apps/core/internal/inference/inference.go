// Package inference serves the OpenAI-compatible API: it takes a request through the ten
// steps of docs/ARCHITECTURE.md section 8.2, as far as they are implemented.
package inference

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/rtlbd/bdrouter/apps/core/internal/aigateway"
	"github.com/rtlbd/bdrouter/apps/core/internal/apikeys"
	"github.com/rtlbd/bdrouter/apps/core/internal/billing"
	"github.com/rtlbd/bdrouter/apps/core/internal/catalog"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/clientip"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/httpserver"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
	"github.com/rtlbd/bdrouter/apps/core/internal/pricing"
	"github.com/rtlbd/bdrouter/apps/core/internal/ratelimit"
	"github.com/rtlbd/bdrouter/apps/core/internal/wallet"
)

const (
	// longestRequest is the largest value that the setting max_request_duration can have.
	longestRequest = 5 * time.Minute

	// leaseMargin covers what the owner of a hold does around the call to the gateway.
	leaseMargin = time.Minute

	// HoldLease is how long the owner of a hold may need from placing it to closing it.
	HoldLease = longestRequest + leaseMargin

	// A stream renews its lease this often.
	leaseRenewal = time.Minute

	// The hold outlives the call by the time in which evidence of it can still arrive.
	gatewayRetryBudget = 5 * time.Minute

	// evidenceGrace is longer than the longest call and the time that the gateway takes to
	// write its record of it.
	evidenceGrace = 10 * time.Minute

	// streamIdle is how long a stream may be silent after its first event. The gateway gives
	// up after 60 seconds and reports the billed usage then, so it has to be the first.
	streamIdle = 90 * time.Second
)

// retryAfter is what 429 and 503 answers tell the client to wait, in seconds, when no limit of
// Core knows better.
const retryAfter = "5"

// drainRetryAfter is what they tell it in drain mode, which lasts longer: a working default.
const drainRetryAfter = 30 * time.Second

// Routes returns the endpoints of the Inference API.
func (s *Service) Routes() []httpserver.Route {
	return []httpserver.Route{
		{Pattern: "POST /v1/chat/completions", Handler: http.HandlerFunc(s.chatCompletions)},
		{Pattern: "GET /v1/models", Handler: http.HandlerFunc(s.listModels)},
		{Pattern: "GET /v1/models/{model...}", Handler: http.HandlerFunc(s.getModel)}, // a slug can have a slash
	}
}

func (s *Service) chatCompletions(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	// Only to answer early, before anything is counted: billing.Reserve is what lets nothing through.
	if s.settings.Draining(ctx) {
		s.refuse(w, r, errDraining)
		return
	}
	access, err := s.authenticate(r, apikeys.ScopeInference)
	if err != nil {
		s.refuse(w, r, err)
		return
	}
	slot, err := s.takeSlot(ctx, w.Header(), access)
	if err != nil {
		s.refuse(w, r, err)
		return
	}
	// The end of this function is the end of the request, whether it was answered, refused, given up
	// by the customer or broken by a panic.
	defer slot.Release()
	body, err := io.ReadAll(r.Body)
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			s.refuse(w, r, refused(httpserver.BodyTooLarge))
			return
		}
		s.refuse(w, r, refused(*invalid("", "The request body could not be read.")))
		return
	}
	call, problem := parseChat(body, s.maxMessages)
	if problem != nil {
		s.refuse(w, r, refused(*problem))
		return
	}
	a, err := s.admit(ctx, w.Header(), access, call)
	if err != nil {
		s.refuse(w, r, err)
		return
	}
	if call.stream {
		s.stream(w, r, a, call.includeUsage, slot)
		return
	}
	answer, problem := s.run(ctx, a)
	if problem != nil {
		writeError(w, r, *problem)
		return
	}
	slot.Release() // whoever has the answer can send the next request
	httpserver.WriteJSON(w, http.StatusOK, answer)
}

// refusal is an answer to a request that Core refuses before it places a hold.
type refusal struct {
	answer httpserver.APIError
	wait   time.Duration // for a limit of Core and in drain mode
}

func (r *refusal) Error() string { return r.answer.Code }

func refused(answer httpserver.APIError) *refusal { return &refusal{answer: answer} }

var errDraining = &refusal{errUnavailable, drainRetryAfter}

// refuse answers a request that was not admitted. An error that is no refusal is a fault
// of Core.
func (s *Service) refuse(w http.ResponseWriter, r *http.Request, err error) {
	var known *refusal
	if errors.As(err, &known) {
		if known.wait > 0 {
			w.Header().Set("Retry-After", strconv.FormatInt(ratelimit.Seconds(known.wait), 10))
		}
		writeError(w, r, known.answer)
		return
	}
	if r.Context().Err() == nil { // otherwise the caller has gone, which is no fault
		s.log.Error("request failed before dispatch", "request_id", httpserver.RequestID(r.Context()).String(), "error", err.Error())
	}
	writeError(w, r, errInternal)
}

func writeError(w http.ResponseWriter, r *http.Request, e httpserver.APIError) {
	limited := e.Status == http.StatusTooManyRequests || e.Status == http.StatusServiceUnavailable
	if limited && w.Header().Get("Retry-After") == "" {
		w.Header().Set("Retry-After", retryAfter)
	}
	httpserver.WriteOpenAIError(w, r, e)
}

// authenticate returns what the key of a request may do, if it has the scope. It asks about the address first, which
// costs nothing, and counts a request without a valid key for it.
func (s *Service) authenticate(r *http.Request, scope string) (apikeys.Access, error) {
	ip := clientip.Of(r, s.trustedProxies)
	scheme, key, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	if !strings.EqualFold(scheme, "Bearer") {
		key = ""
	}
	if d := s.preAuth.Allow(ip, key); d.Refused != "" {
		s.limiter.AddressRefused()
		return apikeys.Access{}, &refusal{errAddressLimited, d.RetryAfter}
	}
	access, err := s.keys.Check(r.Context(), key, scope, ip)
	switch {
	case errors.Is(err, apikeys.ErrInvalid):
		prefix := ""
		if parsed, err := apikeys.Parse(key); err == nil {
			prefix = parsed.Prefix()
		}
		s.preAuth.Failed(ip, key)
		s.events.KeyFailed(r.Context(), ip, prefix)
		return apikeys.Access{}, refused(errInvalidKey)
	case errors.Is(err, apikeys.ErrNotPermitted):
		return apikeys.Access{}, refused(errNotPermitted)
	case errors.Is(err, apikeys.ErrSuspended):
		return apikeys.Access{}, refused(errSuspended)
	case errors.Is(err, apikeys.ErrWalletInactive):
		return apikeys.Access{}, refused(errWalletInactive)
	case errors.Is(err, apikeys.ErrNoBalance):
		return apikeys.Access{}, noBalance("Insufficient balance: nothing is available.") // the entry may be cached
	case err != nil:
		return apikeys.Access{}, err
	}
	s.preAuth.Passed(key)
	return access, nil
}

// takeSlot counts a request against the limits of its key and organization. The lease is a slot
// of the concurrency limit, and nil exactly when there is an error.
func (s *Service) takeSlot(ctx context.Context, header http.Header, access apikeys.Access) (*ratelimit.Lease, error) {
	slot, d := s.limiter.Admit(ctx, access.Caller)
	return slot, limited(header, d)
}

// limited puts a decision into the headers of the answer and returns its refusal, if it is one.
func limited(header http.Header, d ratelimit.Decision) error {
	d.SetHeaders(header)
	switch d.Refused {
	case "":
		return nil
	case ratelimit.ByConcurrency:
		return &refusal{errConcurrency, d.RetryAfter}
	case ratelimit.ByTokens:
		return &refusal{errTokenRate, d.RetryAfter}
	default:
		return &refusal{errRequestRate, d.RetryAfter}
	}
}

func noBalance(format string, amounts ...any) error {
	answer := errNoBalance
	answer.Message = fmt.Sprintf(format, amounts...)
	return refused(answer)
}

func amount(micros int64, currency string) string {
	return decimal.New(micros, -6).StringFixed(6) + " " + currency
}

// admitted is a request with a hold.
type admitted struct {
	id              uuid.UUID
	providerModelID uuid.UUID
	modelSlug       string
	versions        pricing.Versions
	upstream        aigateway.ChatRequest

	maxDuration time.Duration // of the call to the gateway
	admittedAt  time.Time
}

// admit routes and prices a request and places its hold. It sets the header that tells the
// customer the output cap.
func (s *Service) admit(ctx context.Context, header http.Header, access apikeys.Access, call chatCall) (admitted, error) {
	if !access.MayUse(call.model) { // before the catalog, so that the answer does not tell whether it exists
		return admitted{}, refused(errModelNotAllowed)
	}
	route, err := s.catalog.ChatRoute(ctx, call.model)
	switch {
	case errors.Is(err, catalog.ErrNotFound):
		return admitted{}, refused(errModelNotFound)
	case errors.Is(err, catalog.ErrNoRoute):
		return admitted{}, refused(errModelNoRoute)
	case err != nil:
		return admitted{}, err
	}
	if problem := call.unmet(route.Capabilities); problem != nil {
		return admitted{}, refused(*problem)
	}
	if call.estimate.Images > 0 {
		call.estimate.TokensPerImage = route.Capabilities.ImageInputTokens
	}
	current, err := s.settings.Current(ctx)
	if err != nil {
		s.log.Error("request refused without settings", "request_id", httpserver.RequestID(ctx).String(), "error", err.Error())
		return admitted{}, refused(errUnavailable)
	}
	limit := outputCap(call.requestedCap, route.DefaultOutputCap, route.MaxOutputTokens, current.PlatformOutputCap)
	header.Set("X-Bdrouter-Max-Output-Tokens", strconv.FormatInt(limit, 10))

	versions, err := s.prices.Current(ctx, route.ModelID, route.ProviderModelID, access.Currency, current.FXMaxAge)
	if errors.Is(err, pricing.ErrUnavailable) {
		cause := "missing"
		if errors.Is(err, pricing.ErrRateTooOld) {
			cause = "rate_too_old"
		}
		s.alert("pricing_unavailable", httpserver.RequestID(ctx), "model", route.ModelSlug, "cause", cause)
		return admitted{}, refused(errPricing)
	}
	if err != nil {
		return admitted{}, err
	}
	quote, err := versions.Quote(call.estimate, limit, current.ReservationSafetyBps)
	if err != nil {
		return admitted{}, err
	}
	if s.gateway == nil {
		return admitted{}, refused(errUnavailable)
	}

	if err := limited(header, s.limiter.Tokens(ctx, access.Caller, call.estimate.Tokens()+limit)); err != nil {
		return admitted{}, err
	}

	a := admitted{
		id: httpserver.RequestID(ctx), providerModelID: route.ProviderModelID, modelSlug: route.ModelSlug, versions: versions,
		upstream: call.upstream, maxDuration: current.MaxRequestDuration,
	}
	a.upstream.AttemptID, a.upstream.RequestID, a.upstream.OrgID = ids.New(), a.id, access.OrgID
	a.upstream.Route, a.upstream.MaxOutputTokens = route.Gateway, limit
	err = s.billing.Reserve(ctx, billing.Request{
		ID: a.id, AttemptID: a.upstream.AttemptID, OrgID: access.OrgID, APIKeyID: access.KeyID,
		ModelID: route.ModelID, ProviderModelID: route.ProviderModelID,
		GatewayProfileID: route.GatewayProfileID, GatewayInstance: route.GatewayInstance,
		Stream: call.stream, WalletID: access.WalletID, Quote: quote,
		Lease:  a.maxDuration + leaseMargin,
		Expiry: a.maxDuration + gatewayRetryBudget + evidenceGrace,
	})
	a.admittedAt = time.Now()
	if errors.Is(err, billing.ErrDraining) {
		return admitted{}, errDraining
	}
	if errors.Is(err, wallet.ErrNotAdmitted) {
		return admitted{}, s.notAdmitted(ctx, access.OrgID, quote.HoldMicros)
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
		return refused(errWalletInactive)
	}
	return noBalance("Insufficient balance: this request needs a hold of %s and %s is available.",
		amount(holdMicros, funds.Currency), amount(funds.AvailableMicros, funds.Currency))
}

// start marks the request as dispatched. If that fails, it gives the hold back and returns
// the answer for the customer.
func (s *Service) start(ctx context.Context, a admitted) *httpserver.APIError {
	err := s.billing.Start(ctx, a.id)
	if err == nil {
		return nil
	}
	s.log.Error("request not dispatched", "request_id", a.id.String(), "error", err.Error())
	s.release(ctx, a, answered(ctx, billing.Result{Outcome: billing.OutcomePlatformError}, errInternal, progress{}), nil)
	return &errInternal
}

// run takes an admitted request to its end. From here on nothing depends on the customer
// staying connected: the upstream call is always drained (ADR-16), and the hold is always
// closed or knowingly left open. Exactly one of the results is set.
func (s *Service) run(ctx context.Context, a admitted) (*chatCompletion, *httpserver.APIError) {
	if answer := s.start(ctx, a); answer != nil {
		return nil, answer
	}
	response, closedByCore, err := dispatch(ctx, s.gateway, a.upstream, s.limits(ctx, a))
	if err == nil && len(response.ToolCalls) > 0 && len(a.upstream.Tools) == 0 {
		err = errUnaskedCalls
	}
	if err != nil {
		f := explain(err, closedByCore)
		s.fail(ctx, a, f, progress{})
		return nil, &f.answer
	}
	got := progress{
		finishReason: response.FinishReason, served: response.Served, usage: response.Usage, upstreamStatus: response.UpstreamStatus,
		left: ctx.Err() != nil,
	}
	for _, text := range []*string{response.Content, response.Refusal} {
		if text != nil {
			got.receive(*text)
		}
	}
	for _, call := range response.ToolCalls {
		got.receiveCall(call.Name, call.Arguments)
	}
	usage := readUsage(a, response.Usage)
	s.succeed(ctx, a, usage, got)
	var shown *aigateway.Usage
	if usage.known() {
		shown = response.Usage
	}
	answer := encodeChat(a.id, a.modelSlug, time.Now(), response, shown)
	return &answer, nil
}

// limits returns when Core gives up the call of a request.
func (s *Service) limits(ctx context.Context, a admitted) limits {
	return limits{
		total: a.maxDuration, idle: s.streamIdle, graceOver: httpserver.GraceOver(ctx),
		beforeClose: func(cause billing.Cause) {
			if err := s.billing.MarkTermination(ctx, a.id, cause); err != nil {
				s.log.Error("termination cause not stored", "request_id", a.id.String(), "error", err.Error())
			}
		},
	}
}

// dispatch makes the upstream call and waits for its end, also when the customer has gone.
// The cause is not empty when Core closed the call itself.
func dispatch(ctx context.Context, gateway aigateway.Chatter, r aigateway.ChatRequest, l limits) (aigateway.ChatResponse, billing.Cause, error) {
	call, watch := newWatch(ctx, l)
	defer watch.stop()
	response, err := gateway.Chat(call, r)
	return response, watch.stop(), err
}

// progress is what Core has received from the gateway and sent to the customer when a call ends.
type progress struct {
	finishReason   string
	served         aigateway.ServedRoute
	usage          *aigateway.Usage
	upstreamStatus int
	text           pricing.InputEstimate // counts of the text received
	left           bool                  // the customer had gone when the call ended

	// The rest is set for streams only.
	begun      bool          // an event has arrived
	firstByte  time.Duration // from admission to the first output
	sentStatus int           // the status that the customer has got already, or 0
}

func (p *progress) receive(texts ...string) {
	for _, text := range texts {
		p.text.Add(text)
	}
	p.text.TextParts = 1 // one answer, in however many pieces it came
}

// receiveCall counts a tool call or a piece of one. The model wrote it, so it is output like the text.
func (p *progress) receiveCall(name, arguments string) {
	p.text.AddDense(name)
	p.text.AddDense(arguments)
	p.text.TextParts = 1
}

// outputEstimate returns an upper bound of the output tokens that Core has received.
func (p *progress) outputEstimate(a admitted) int64 {
	return min(p.text.Tokens(), a.upstream.MaxOutputTokens)
}

// usageReading is what Core makes of the usage that came with an answer.
type usageReading struct {
	priced   billing.Priced
	unusable string // why it cannot be charged, as the name of an alert, or ""
	err      error  // the detail, if there is one
	aboveCap bool   // it is known, and reports more output than Core allowed
}

// known reports whether the provider said what the request used. The customer is shown it.
func (u usageReading) known() bool { return u.unusable == "" }

// readUsage prices usage. Only usage that the provider reported may be charged at once. For
// everything else evidence has to be looked up first.
func readUsage(a admitted, u *aigateway.Usage) usageReading {
	if billing.Unknown(u) || u.Estimated {
		return usageReading{unusable: "usage_unknown"}
	}
	priced, err := billing.Price(a.versions, *u)
	if err != nil {
		return usageReading{unusable: "usage_invalid", err: err}
	}
	return usageReading{priced: priced, aboveCap: u.OutputTokens > a.upstream.MaxOutputTokens}
}

// succeed settles an answered request, or hands it over to the worker when its usage is not
// known.
func (s *Service) succeed(ctx context.Context, a admitted, usage usageReading, got progress) {
	result := billing.Result{
		Outcome: billing.OutcomeSuccess, HTTPStatus: got.sentStatus,
		UpstreamStatus: got.upstreamStatus, Served: got.served, FirstByte: got.firstByte,
	}
	switch {
	case got.left:
		result.Outcome = billing.OutcomeClientCancelled
	case got.finishReason == aigateway.FinishContentFilter:
		result.Outcome = billing.OutcomeContentFiltered
	}
	if !got.left {
		result.HTTPStatus = http.StatusOK
	}
	if want := (aigateway.ServedRoute{Provider: a.upstream.Route.Provider, Model: a.upstream.Route.Model}); got.served != want && got.served != (aigateway.ServedRoute{}) {
		s.alert("served_by_another_route", a.id)
	}
	if usage.known() {
		s.settle(ctx, a, usage, result, got)
		return
	}
	if usage.err != nil {
		s.log.Error("usage not priced", "request_id", a.id.String(), "error", usage.err.Error())
	}
	s.alert(usage.unusable, a.id, "model", a.modelSlug)
	s.deferTo(ctx, a, billing.Deferral{Rule: billing.RuleEstimateAllowed, Result: result, OutputEstimate: got.outputEstimate(a)})
}

// settle captures known usage. The one exception is output above the cap that Core sent: the
// hold is no upper bound then, so a person has to look at it first, and no further request may use the
// provider model.
func (s *Service) settle(ctx context.Context, a admitted, usage usageReading, r billing.Result, got progress) {
	u := usage.priced.Usage
	if anomaly := a.versions.Anomaly(u); anomaly != "" {
		s.alert("usage_anomaly", a.id, "anomaly", anomaly)
	}
	if usage.aboveCap {
		s.alert("output_above_cap", a.id, "output_tokens", u.OutputTokens, "output_cap", a.upstream.MaxOutputTokens)
		s.deferTo(ctx, a, billing.Deferral{
			Rule: billing.RuleManualReview, Result: r, OutputEstimate: got.outputEstimate(a), Reported: &u,
		})
		s.withdrawCap(ctx, a, catalog.OutputAboveCap)
		return
	}
	closed, err := s.billing.Settle(ctx, a.id, usage.priced, r)
	s.settled(a, closed, err)
}

// settled reports what is remarkable about a settlement.
func (s *Service) settled(a admitted, closed wallet.Closed, err error) {
	switch {
	case errors.Is(err, wallet.ErrClosed):
		s.alert("hold_already_closed", a.id)
	case err != nil:
		// The hold stays, and the worker finds it. The customer still gets the answer.
		s.alert("settlement_failed", a.id, "error", err.Error())
	case closed.OverageMicros() > 0:
		s.alert("overage", a.id, "hold_micros", closed.HoldMicros, "charge_micros", closed.ChargeMicros,
			"overage_micros", closed.OverageMicros(), "balance_after_micros", closed.BalanceAfterMicros)
	}
}

// fail closes a request without a complete answer, or hands it over to the worker when nobody
// knows how it ended.
func (s *Service) fail(ctx context.Context, a admitted, f failure, got progress) {
	e := f.upstream
	result := answered(ctx, billing.Result{
		Outcome: f.outcome, FaultDomain: e.FaultDomain, UpstreamStatus: e.UpstreamStatus,
		Served: got.served, FirstByte: got.firstByte,
	}, f.answer, got)
	if f.alert != "" {
		s.alert(f.alert, a.id, "model", a.modelSlug, "fault_domain", string(e.FaultDomain), "upstream_status", e.UpstreamStatus)
	}
	if f.cause != "" {
		s.deferTo(ctx, a, billing.Deferral{
			Rule: billing.RuleProviderUsageOnly, Cause: f.cause, Result: result, OutputEstimate: got.outputEstimate(a),
		})
		return
	}
	if e.Reason == aigateway.ReasonCapNotEnforced {
		s.withdrawCap(ctx, a, catalog.CapNotEnforced)
	}
	if billing.Unknown(e.BilledUsage) {
		s.release(ctx, a, result, nil)
		return
	}
	priced, err := billing.Price(a.versions, *e.BilledUsage)
	switch {
	case err != nil:
		s.alert("usage_invalid", a.id, "error", err.Error())
		s.release(ctx, a, result, nil)
	case e.Reason != aigateway.ReasonTimeout || !got.begun:
		s.release(ctx, a, result, &priced)
		if !e.BilledUsage.Estimated && e.BilledUsage.OutputTokens > a.upstream.MaxOutputTokens && e.Reason != aigateway.ReasonCapNotEnforced {
			s.alert("output_above_cap", a.id, "output_tokens", e.BilledUsage.OutputTokens, "output_cap", a.upstream.MaxOutputTokens)
			s.withdrawCap(ctx, a, catalog.OutputAboveCap)
		}
	case e.BilledUsage.Estimated:
		// The gateway ended a stream that had fallen silent. This is the only estimate that is
		// charged without a look at the evidence, and never above the hold.
		closed, err := s.billing.SettleEstimate(ctx, a.id, priced, result)
		s.settled(a, closed, err)
	default:
		s.settle(ctx, a, readUsage(a, e.BilledUsage), result, got)
	}
}

// withdrawCap stops every route of the provider model. Without the cap, a hold is no upper bound, so no
// further request may use them.
func (s *Service) withdrawCap(ctx context.Context, a admitted, found catalog.CapFinding) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	stopped, err := s.catalog.WithdrawCap(ctx, a.providerModelID, found)
	switch {
	case err != nil:
		s.alert("route_not_disabled", a.id, "error", err.Error())
	case stopped:
		s.alert("route_stopped", a.id, "model", a.modelSlug, "provider_model_id", a.providerModelID.String(), "finding", string(found))
	}
}

func (s *Service) release(ctx context.Context, a admitted, r billing.Result, absorbed *billing.Priced) {
	if err := s.billing.Release(ctx, a.id, r, absorbed); err != nil {
		s.alert("release_failed", a.id, "error", err.Error())
	}
}

// deferTo leaves the hold in place and hands the request over to the worker.
func (s *Service) deferTo(ctx context.Context, a admitted, d billing.Deferral) {
	d.Grace = evidenceGrace
	switch err := s.billing.Defer(ctx, a.id, d); {
	case errors.Is(err, wallet.ErrClosed):
		s.alert("hold_already_closed", a.id)
	case err != nil:
		// The hold stays, and the worker finds it by its lease.
		s.alert("park_failed", a.id, "error", err.Error())
	}
}

// answered adds the error that the customer gets, if the customer is still there. A stream has
// sent its status before.
func answered(ctx context.Context, r billing.Result, e httpserver.APIError, got progress) billing.Result {
	r.ErrorType, r.ErrorCode, r.HTTPStatus = httpserver.OpenAIErrorType(e.Status), e.Code, got.sentStatus
	if ctx.Err() == nil && got.sentStatus == 0 {
		r.HTTPStatus = e.Status
	}
	return r
}

// alert logs and counts an event that staff must look at.
func (s *Service) alert(event string, requestID uuid.UUID, attrs ...any) {
	s.alerts.WithLabelValues(event).Inc()
	s.log.Error("inference alert", append([]any{"event", event, "request_id", requestID.String()}, attrs...)...)
}
