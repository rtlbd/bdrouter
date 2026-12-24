// Package aigateway is the port through which Core uses an AI data plane (ADR-04). It is
// Core's own vocabulary; the adapter in a subpackage translates it for one product.
//
// Phase 1 implements Chat and Health. Later phases add these operations of
// docs/ARCHITECTURE.md section 6.3, each as an interface of its own:
//
//   - ChatStream: one streaming chat completion (Phase 2)
//   - FetchEvidence: what the gateway recorded for one attempt (Phase 2)
//   - EvidenceHealth: whether the gateway has dropped evidence (Phase 2)
//   - Probe: whether one catalog route can be served (Phase 4)
//   - Embed: one embeddings call (Phase 5)
//   - ListEvidence: evidence in bulk for a time window (Phase 6)
package aigateway

import (
	"context"
	"fmt"

	"github.com/google/uuid"
)

// Gateway is the data plane as Core uses it in Phase 1.
type Gateway interface {
	Chatter
	// Health returns nil when the data plane can serve: it is alive and an authenticated
	// canary passed for every gateway profile.
	Health(context.Context) error
}

// Chatter makes chat completions.
type Chatter interface {
	// Chat sends one request to the gateway, without streaming, and never repeats it. Every
	// failure is a *Error. Core bounds the call by cancelling the context, so an
	// implementation needs no deadline of its own.
	Chat(context.Context, ChatRequest) (ChatResponse, error)
}

// ChatRequest is everything the gateway is told. An implementation builds the upstream
// request from these fields and adds nothing that came from the customer.
type ChatRequest struct {
	AttemptID uuid.UUID // the id of the upstream call (ADR-12)
	RequestID uuid.UUID // opaque metadata for the gateway's evidence, like OrgID
	OrgID     uuid.UUID
	Route     Route
	Messages  []Message

	// MaxOutputTokens is the one output cap (ADR-08). It is always set and always sent.
	// The money that Core has reserved depends on it. It is at least MinOutputTokens.
	MaxOutputTokens int64

	// Sampling parameters; nil means that the customer did not set one.
	Temperature      *float64
	TopP             *float64
	FrequencyPenalty *float64
	PresencePenalty  *float64
	Seed             *int64
	Stop             []string
}

// MinOutputTokens is the smallest output cap that reaches a provider unchanged. A data plane
// may raise a smaller one without saying so (contract test CT-20), and the money reserved
// for it would then be too little.
const MinOutputTokens = 16

// Route names the one provider model that must serve the call (ADR-14).
type Route struct {
	Profile  string // name of the gateway profile, which selects the credential
	Provider string // name of the provider in the gateway's configuration
	Model    string // the provider's own model id
}

// Message is one message of the conversation.
type Message struct {
	Role  string   // system, developer, user or assistant
	Parts []string // text parts in order, at least one
}

// ChatResponse is a completed call.
type ChatResponse struct {
	Content      *string // nil when the model produced none
	Refusal      *string
	FinishReason string // as the provider gave it: stop, length, content_filter, ...

	// Usage is nil when the answer carried no usage.
	Usage          *Usage
	Served         ServedRoute
	UpstreamStatus int // HTTP status received from the gateway
}

// FinishContentFilter is the finish reason of an answer that a content filter stopped.
const FinishContentFilter = "content_filter"

// ServedRoute is the provider and model to which the gateway says it sent the call, in the
// names of Route. It is empty when the gateway did not say.
type ServedRoute struct{ Provider, Model string }

// Usage holds token counts under the conventions of docs/BILLING_DESIGN.md section 4.1.
type Usage struct {
	InputTokens       int64 // gross: includes both kinds of cached tokens
	CachedReadTokens  int64
	CachedWriteTokens int64
	OutputTokens      int64 // includes reasoning tokens
	ReasoningTokens   int64
	TotalTokens       int64 // as reported, not computed

	// Estimated is true when the gateway, not the provider, produced any of the counts.
	Estimated bool
}

// FaultDomain says who caused a failure.
type FaultDomain string

// The fault domains. The database stores the same values.
const (
	FaultCaller   FaultDomain = "caller"   // the request itself
	FaultPolicy   FaultDomain = "policy"   // a rule of the gateway
	FaultProvider FaultDomain = "provider" // the AI provider
	FaultGateway  FaultDomain = "gateway"  // the gateway or the way to it
)

// Reason refines the fault domain where Core treats a failure differently.
type Reason string

// The reasons. The zero value, or a reason that Core does not know, means the general case
// of the fault domain.
const (
	ReasonContextLength  Reason = "context_length"   // the input is too long for the model
	ReasonContentFilter  Reason = "content_filter"   // the provider refused the content
	ReasonRateLimited    Reason = "rate_limited"     // the provider limits the request rate
	ReasonCredentials    Reason = "credentials"      // the provider refused the platform's key or quota
	ReasonPolicyLimit    Reason = "policy_limit"     // a budget or rate limit of the gateway tripped
	ReasonTimeout        Reason = "timeout"          // the gateway gave up waiting for the provider
	ReasonUnreachable    Reason = "unreachable"      // the gateway did not accept the request
	ReasonCapNotEnforced Reason = "cap_not_enforced" // the output cap was dropped or the request type converted

	// ReasonOutcomeUnknown: the request was sent, and its result was lost or cannot be read.
	// The provider may bill it, so Core keeps the hold. Use it whenever in doubt.
	ReasonOutcomeUnknown Reason = "outcome_unknown"
)

// Error is the only error type of the port. It holds no text from the gateway or the
// provider, because such text can quote the prompt or name platform accounts.
type Error struct {
	FaultDomain FaultDomain
	Reason      Reason
	// Retryable says whether the same request could succeed if it were sent again.
	Retryable bool
	// BilledUsage is what the provider bills despite the failure, when the gateway knows.
	BilledUsage    *Usage
	UpstreamStatus int // HTTP status received from the gateway, 0 when there was none
}

func (e *Error) Error() string {
	reason := e.Reason
	if reason == "" {
		reason = "unspecified"
	}
	return fmt.Sprintf("gateway call failed: %s fault, %s, status %d", e.FaultDomain, reason, e.UpstreamStatus)
}
