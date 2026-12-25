// Package aigateway is the port through which Core uses an AI data plane (ADR-04). It is
// Core's own vocabulary; the adapter in a subpackage translates it for one product.
//
// Each operation is an interface of its own, so that a process gets only what it needs: the
// one that serves customers reads no evidence. What Core asks for itself, to check the gateway and
// its routes, is in platform.go. A later phase adds the last operation of docs/ARCHITECTURE.md
// section 6.3: Embed, one embeddings call (Phase 5).
package aigateway

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/google/uuid"
)

// Gateway is the data plane as the process that serves customers uses it.
type Gateway interface {
	Completer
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

// Completer makes chat completions with and without streaming.
type Completer interface {
	Chatter
	ChatStreamer
}

// ChatStreamer makes streaming chat completions.
type ChatStreamer interface {
	// ChatStream sends one streaming request to the gateway and never repeats it. It returns
	// when the gateway has begun to answer, which can take until the provider sends its first
	// output: Core's own limit has to cover that wait. Every failure is a *Error. The context
	// bounds the whole stream, not only the call; cancelling it ends the upstream call.
	ChatStream(context.Context, ChatRequest) (ChatStream, error)
}

// ChatStream is a running completion. It is used by one goroutine at a time.
type ChatStream interface {
	// Next waits for the next event. The events come in this order: any number of Delta and
	// Progress, at most one Finish, at most one StreamUsage. It returns io.EOF after the gateway
	// has marked the end of a complete stream, and otherwise a *Error; after either of them it
	// returns the same again. Each event means that the provider has sent something. Signs of
	// life of the gateway are not events: they are invisible here and must not reset a timer of
	// the caller.
	//
	// A *Error in the middle of a stream has the BilledUsage that the gateway sent with it. Its
	// Reason is ReasonTimeout when the gateway ended a silent stream itself, and
	// ReasonOutcomeUnknown when the connection broke or an event cannot be read.
	Next() (StreamEvent, error)

	// Close ends the call, if it still runs, and frees its connection. It may be called more
	// than once. A stream that is not read to its end loses its usage, so Core stores the
	// reason first (docs/BILLING_DESIGN.md section 6.8).
	Close() error
}

// StreamEvent is one of Delta, Progress, Finish and StreamUsage.
type StreamEvent interface{ streamEvent() }

// Delta is a piece of the answer. At least one of its fields is not empty.
type Delta struct {
	Content   string
	Refusal   string
	ToolCalls []ToolCallDelta
}

// Progress says that the provider has sent something without text for the customer. A model
// that reasons before it answers can do so for longer than a caller waits for a silent stream.
type Progress struct{}

// Finish says that the model has stopped.
type Finish struct {
	Reason string // as in ChatResponse
	Served ServedRoute
}

// StreamUsage reports the token counts. A provider that reports none gives no such event, or
// one with zero counts; neither means that the request was free.
type StreamUsage struct{ Usage Usage }

func (Delta) streamEvent()       {}
func (Progress) streamEvent()    {}
func (Finish) streamEvent()      {}
func (StreamUsage) streamEvent() {}

// EvidenceReader looks up what the gateway recorded about upstream calls. Settlement uses it
// when the usage did not reach Core.
type EvidenceReader interface {
	// FetchEvidence returns the record of one upstream call. An error, always a *Error, means
	// that the gateway could not be asked. It says nothing about the call: ask again later.
	FetchEvidence(ctx context.Context, attemptID uuid.UUID) (Evidence, error)
}

// EvidenceState says how much the gateway knows about a call.
type EvidenceState string

// The states of evidence. Only a terminal record is evidence. The other two mean "not yet"
// and never "no usage".
const (
	// EvidenceNotFound: the call still runs, its record has not been written yet or was lost,
	// or the call never arrived. The gateway cannot tell these apart.
	EvidenceNotFound EvidenceState = "not_found"
	// EvidenceProcessing: a record exists, and the call has not ended.
	EvidenceProcessing EvidenceState = "processing"
	// EvidenceTerminal: the call has ended, well or not.
	EvidenceTerminal EvidenceState = "terminal"
)

// Evidence is the gateway's record of one upstream call. The fields after State are set only
// when the record is terminal.
type Evidence struct {
	State EvidenceState

	// Succeeded reports whether the call ended with an answer of the model.
	Succeeded bool
	// Usage is nil when the record has no token counts. Usage.Estimated separates counts that
	// the gateway computed itself from counts that the provider reported.
	Usage          *Usage
	Served         ServedRoute
	Retries        int // further provider calls that the gateway made for this one
	UpstreamStatus int // 0 when the record has none
}

// EvidenceHealthReader reports on the evidence as a whole.
type EvidenceHealthReader interface {
	// EvidenceHealth returns the state of the gateway's record keeping. Its errors are those
	// of FetchEvidence.
	EvidenceHealth(context.Context) (EvidenceHealth, error)
}

// EvidenceHealth counts lost evidence since the gateway started. The counter begins at zero
// with every start, and records that a crash lost are not in it. A reader therefore keeps the
// last value: a higher one means lost records, and a lower one means a restart that may have
// lost any number of them.
type EvidenceHealth struct{ DroppedRecords int64 }

// ChatRequest is everything the gateway is told. An implementation builds the upstream
// request from these fields and adds nothing that came from the customer.
type ChatRequest struct {
	Purpose   Purpose   // empty for a customer. With one, RequestID and OrgID are not sent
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
	LogitBias        map[string]int64
	ReasoningEffort  string // empty when the customer did not set one

	Tools             []Tool
	ToolChoice        *ToolChoice
	ParallelToolCalls *bool
	ResponseFormat    *ResponseFormat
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
	Role       string     // system, developer, user, assistant or tool
	Parts      []Part     // in order; empty only with ToolCalls or Refusal
	ToolCalls  []ToolCall // of the role assistant
	ToolCallID string     // of the role tool: the call that this message answers
	Refusal    string     // of the role assistant
}

// Part is a text or an image.
type Part struct {
	Text  string
	Image *Image // instead of Text
}

// Text returns the parts of a message that has only text.
func Text(texts ...string) []Part {
	parts := make([]Part, len(texts))
	for i, text := range texts {
		parts[i].Text = text
	}
	return parts
}

// Image is an image that the request itself contains. Detail is empty when the customer did not set one.
type Image struct{ MediaType, Base64, Detail string }

// Tool is a function that the model may call.
type Tool struct {
	Name, Description string
	Parameters        json.RawMessage // a JSON schema that Core has checked, always an object
	Strict            *bool
}

// ToolChoice says whether the model has to call a tool. Mode is none, auto, required, or function
// with the Name of one.
type ToolChoice struct{ Mode, Name string }

// ToolCall is a call that the model asks for. The model wrote the arguments, so they may be no valid JSON.
type ToolCall struct{ ID, Name, Arguments string }

// ToolCallDelta is a piece of one. The first piece of an index has the ID and the Name.
type ToolCallDelta struct {
	Index               int
	ID, Name, Arguments string
}

// ResponseFormat asks for an answer in JSON. Type is json_object, or json_schema with the other fields.
type ResponseFormat struct {
	Type, Name, Description string
	Schema                  json.RawMessage
	Strict                  *bool
}

// ChatResponse is a completed call.
type ChatResponse struct {
	Content      *string // nil when the model produced none
	Refusal      *string
	ToolCalls    []ToolCall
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
	// ReasonRouteRefused: the gateway refused the route before a provider was asked. For a customer's
	// call an unknown provider looks like a request that the gateway cannot read, and has no reason.
	ReasonRouteRefused Reason = "route_refused"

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
