package mockupstream

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Scenario names the behaviour of one response.
type Scenario string

const (
	// Normal is a valid response with usage. It honours the requested output cap.
	Normal Scenario = "normal"
	// MissingUsage is a successful response, or a completed stream, without usage.
	MissingUsage Scenario = "missing_usage"
	// MidstreamError sends part of a response and then fails; see ErrorMode.
	MidstreamError Scenario = "midstream_error"
	// Hang accepts the request and never answers, or stops a stream without closing it.
	Hang Scenario = "hang"
	// RateLimit answers 429.
	RateLimit Scenario = "rate_limit"
	// Slow is Normal with a delayed first byte and a slow chunk cadence.
	Slow Scenario = "slow"
	// IgnoresCap is Normal, but reports more completion tokens than the requested cap.
	IgnoresCap Scenario = "ignores_cap"
	// Error answers with Directive.Status.
	Error Scenario = "error"
)

// ErrorMode says how the midstream_error scenario fails.
type ErrorMode string

const (
	// ErrorEvent sends an SSE error event and ends the stream without [DONE].
	// It is the default for a stream and does not exist for a unary response.
	ErrorEvent ErrorMode = "event"
	// ErrorDrop closes the connection in the middle of the response body.
	ErrorDrop ErrorMode = "drop"
	// ErrorEnd ends a stream in an orderly way, but without a finish reason, usage
	// and [DONE]. It does not exist for a unary response.
	ErrorEnd ErrorMode = "end"
)

const (
	defaultChunks           = 3
	defaultPromptTokens     = 20
	defaultCompletionTokens = 10
	defaultErrorStatus      = http.StatusInternalServerError
	defaultRejectStatus     = http.StatusUnauthorized
	slowFirstByteDelayMS    = 500
	slowChunkDelayMS        = 100
	maxChunks               = 10_000
)

// Directive scripts the answer to one request. Pointer fields distinguish an
// explicit zero from an absent value.
type Directive struct {
	// ID is the key under which the request is recorded. Retries of one request
	// carry the same ID, which is how attempts are counted.
	ID string `json:"id,omitempty"`
	// Scenario defaults to Normal, or to Error when only Status is given.
	Scenario Scenario `json:"scenario,omitempty"`
	// Status is the status of the error scenario (default 500) and of a rejected
	// key (default 401).
	Status int `json:"status,omitempty"`
	// Usage overrides the reported token counts.
	Usage *Usage `json:"usage,omitempty"`
	// UsageCost adds a provider-reported usage.cost figure.
	UsageCost *float64 `json:"usage_cost,omitempty"`
	// Headers are added to the response, whatever its status.
	Headers map[string]string `json:"headers,omitempty"`
	// Chunks is the number of content chunks of a stream (default 3). In the
	// midstream_error scenario it is the number sent before the failure.
	Chunks *int `json:"chunks,omitempty"`
	// ChunkDelayMS is the pause before every stream event except the first.
	ChunkDelayMS *int `json:"chunk_delay_ms,omitempty"`
	// FirstByteDelayMS is the pause before the response status is sent.
	FirstByteDelayMS *int `json:"first_byte_delay_ms,omitempty"`
	// ErrorMode applies to the midstream_error scenario.
	ErrorMode ErrorMode `json:"error_mode,omitempty"`
	// ErrorMessage replaces the message of the scripted error. A real provider may
	// quote the request there.
	ErrorMessage string `json:"error_message,omitempty"`
	// ToolCall makes the model answer with a call of this function instead of text.
	// A stream sends the id and the name first and then the arguments in pieces. With
	// calls, text comes before them only when Chunks asks for it. In a stream of the
	// midstream_error scenario the last piece of the last call is not sent.
	ToolCall *ToolCall `json:"tool_call,omitempty"`
	// ToolCalls is ToolCall for several calls in one answer.
	ToolCalls []ToolCall `json:"tool_calls,omitempty"`
	// HangAfterChunks makes the hang scenario stop a stream after this many
	// content chunks; 0 sends only the response headers. When it is absent, or
	// the request does not stream, nothing at all is answered.
	HangAfterChunks *int `json:"hang_after_chunks,omitempty"`
	// HangAfterFinish makes that stream send its finish reason before it stops,
	// but neither usage nor [DONE].
	HangAfterFinish bool `json:"hang_after_finish,omitempty"`
	// ChunkUsage makes every content chunk of a stream report the usage so far, as
	// some OpenAI-compatible servers do: all prompt tokens, and one completion token
	// per chunk. Like the final usage, it is sent only on request.
	ChunkUsage bool `json:"chunk_usage,omitempty"`
	// FinishWithContent puts the finish reason into the last content chunk of a
	// stream, as some OpenAI-compatible servers do, and not into one of its own.
	FinishWithContent bool `json:"finish_with_content,omitempty"`
	// Refusal makes the content chunks of a stream carry their text as a refusal.
	Refusal bool `json:"refusal,omitempty"`
	// Steps override the directive for the first attempts of one ID: Steps[0] for
	// the first request, and so on. Only the fields a step names are overridden.
	// Attempts beyond the last step use the directive without override.
	Steps []Directive `json:"steps,omitempty"`
	// RejectKeys lists the bearer keys that are answered with Status instead of
	// the scenario. Every other key is accepted.
	RejectKeys []string `json:"reject_keys,omitempty"`
}

// Usage is the scripted token usage. Absent fields keep their defaults: 20
// prompt tokens, 10 completion tokens, no cached and no reasoning tokens.
// Except in the ignores_cap scenario, the completion count never exceeds the
// cap of the request. Reasoning tokens are a part of the completion tokens: a cap
// limits them too, and a completion count that is absent is never below them. Only
// a script that sets both counts can report more reasoning than completion tokens.
type Usage struct {
	Prompt     *int64 `json:"prompt,omitempty"`
	Completion *int64 `json:"completion,omitempty"`
	Cached     *int64 `json:"cached,omitempty"`
	Reasoning  *int64 `json:"reasoning,omitempty"`
	// CacheWrite adds prompt_tokens_details.cache_write_tokens, which is absent otherwise.
	CacheWrite *int64 `json:"cache_write,omitempty"`
}

// ToolCall is the scripted call of a function that the request declares.
type ToolCall struct {
	Name string `json:"name"`
	// Arguments is the text of the arguments, by convention a JSON object.
	Arguments string `json:"arguments"`
}

const (
	directiveOpen  = "[[mock:"
	directiveClose = "]]"
)

// String returns the inline form of the directive, ready to be placed in a message.
func (d Directive) String() string {
	b, err := json.Marshal(d)
	if err != nil { // Only a NaN or infinite UsageCost gets here.
		panic(err)
	}
	return directiveOpen + string(b) + directiveClose
}

// findDirective returns the JSON of the one directive in text, or nil.
func findDirective(text string) (json.RawMessage, error) {
	_, rest, found := strings.Cut(text, directiveOpen)
	if !found {
		return nil, nil
	}
	var raw json.RawMessage
	dec := json.NewDecoder(strings.NewReader(rest))
	if err := dec.Decode(&raw); err != nil {
		return nil, fmt.Errorf("directive is not valid JSON: %w", err)
	}
	rest = rest[dec.InputOffset():]
	if !strings.HasPrefix(rest, directiveClose) {
		return nil, fmt.Errorf("directive is not closed with %q", directiveClose)
	}
	if strings.Contains(rest, directiveOpen) {
		return nil, errors.New("more than one directive")
	}
	return raw, nil
}

// script is a parsed directive with its per-attempt overrides applied.
type script struct {
	id    string
	base  Directive
	steps []Directive
}

// parseScript validates the directive and every step of it, so that a mistake
// in a later step shows on the first attempt.
func parseScript(raw json.RawMessage) (script, error) {
	if raw == nil {
		return script{base: Directive{Scenario: Normal}}, nil
	}
	var base Directive
	err := decodeStrict(raw, &base)
	s := script{id: base.ID} // Known even for most refused scripts, so that the record can be found.
	if err != nil {
		return s, err
	}
	var rawSteps struct {
		Steps []json.RawMessage `json:"steps"`
	}
	if err := json.Unmarshal(raw, &rawSteps); err != nil {
		return s, err
	}
	if len(rawSteps.Steps) > 0 && base.ID == "" {
		return s, errors.New("steps need an id, because attempts are counted per id")
	}
	for i, rawStep := range rawSteps.Steps {
		if base.Steps[i].ID != "" || base.Steps[i].Steps != nil {
			return s, fmt.Errorf("step %d: id and steps cannot be overridden", i)
		}
		// Decoding the step over a fresh copy of the base overrides exactly the
		// fields the step names, without sharing maps or pointers between steps.
		var step Directive
		if err := errors.Join(json.Unmarshal(raw, &step), json.Unmarshal(rawStep, &step)); err != nil {
			return s, fmt.Errorf("step %d: %w", i, err)
		}
		if err := step.normalize(); err != nil {
			return s, fmt.Errorf("step %d: %w", i, err)
		}
		// A step may leave inherited fields without effect, but not its own.
		own := base.Steps[i]
		own.Scenario, own.RejectKeys = step.Scenario, step.RejectKeys
		if err := own.checkEffect(); err != nil {
			return s, fmt.Errorf("step %d: %w", i, err)
		}
		s.steps = append(s.steps, step)
	}
	if err := errors.Join(base.normalize(), base.checkEffect()); err != nil {
		return s, err
	}
	s.base = base
	return s, nil
}

// forAttempt returns the directive for the given attempt, counted from 1.
func (s script) forAttempt(attempt int) Directive {
	if attempt <= len(s.steps) {
		return s.steps[attempt-1]
	}
	return s.base
}

func decodeStrict(raw []byte, into any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(into); err != nil {
		return err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("trailing data")
	}
	return nil
}

// normalize resolves the scenario and rejects values that are out of range.
func (d *Directive) normalize() error {
	if d.Scenario == "" {
		d.Scenario = Normal
		if d.Status != 0 && len(d.RejectKeys) == 0 {
			d.Scenario = Error
		}
	}
	switch d.Scenario {
	case Normal, MissingUsage, MidstreamError, Hang, RateLimit, Slow, IgnoresCap, Error:
	default:
		return fmt.Errorf("unknown scenario %q", d.Scenario)
	}
	switch d.ErrorMode {
	case "", ErrorEvent, ErrorDrop, ErrorEnd:
	default:
		return fmt.Errorf("unknown error_mode %q", d.ErrorMode)
	}
	if d.Status != 0 && (d.Status < 400 || d.Status > 599) {
		return fmt.Errorf("status %d is not an error status", d.Status)
	}
	for _, n := range []*int{d.Chunks, d.HangAfterChunks} {
		if n != nil && (*n < 0 || *n > maxChunks) {
			return fmt.Errorf("a number of chunks must be between 0 and %d", maxChunks)
		}
	}
	for _, n := range []*int{d.ChunkDelayMS, d.FirstByteDelayMS} {
		if n != nil && *n < 0 {
			return errors.New("a delay must not be negative")
		}
	}
	for name := range d.Headers {
		switch http.CanonicalHeaderKey(name) {
		case "Content-Length", "Transfer-Encoding", "Connection":
			return fmt.Errorf("header %q belongs to the server and cannot be scripted", name)
		}
	}
	return nil
}

// checkEffect rejects fields that the scenario would silently ignore.
func (d Directive) checkEffect() error {
	switch {
	case d.Status != 0 && d.Scenario != Error && len(d.RejectKeys) == 0:
		return fmt.Errorf("status has no effect in scenario %q", d.Scenario)
	case d.ErrorMode != "" && d.Scenario != MidstreamError:
		return fmt.Errorf("error_mode has no effect in scenario %q", d.Scenario)
	case d.ErrorMessage != "" && d.Scenario != Error && d.Scenario != RateLimit && d.Scenario != MidstreamError:
		return fmt.Errorf("error_message has no effect in scenario %q", d.Scenario)
	case d.ToolCall != nil && d.ToolCalls != nil:
		return errors.New("tool_call and tool_calls exclude each other")
	case len(d.calls()) > 0 && (d.Scenario == Error || d.Scenario == RateLimit || d.Scenario == Hang):
		return fmt.Errorf("a tool call has no effect in scenario %q", d.Scenario)
	case len(d.calls()) > 0 && (d.FinishWithContent || d.Refusal):
		return errors.New("finish_with_content and refusal do not go with a tool call")
	case d.HangAfterChunks != nil && d.Scenario != Hang:
		return fmt.Errorf("hang_after_chunks has no effect in scenario %q", d.Scenario)
	case d.HangAfterFinish && d.HangAfterChunks == nil:
		return errors.New("hang_after_finish has no effect without hang_after_chunks")
	case d.FinishWithContent && (d.Scenario != Normal && d.Scenario != Slow && d.Scenario != IgnoresCap && d.Scenario != MissingUsage || d.chunks() == 0):
		return errors.New("finish_with_content needs a completed stream with content")
	}
	return nil
}

// chunks is the number of pieces of text.
func (d Directive) chunks() int {
	if len(d.calls()) > 0 {
		return valueOr(d.Chunks, 0)
	}
	return valueOr(d.Chunks, defaultChunks)
}

func (d Directive) calls() []ToolCall {
	if d.ToolCall != nil {
		return []ToolCall{*d.ToolCall}
	}
	return d.ToolCalls
}

func (d Directive) firstByteDelay() time.Duration {
	return d.delay(d.FirstByteDelayMS, slowFirstByteDelayMS)
}

func (d Directive) chunkDelay() time.Duration {
	return d.delay(d.ChunkDelayMS, slowChunkDelayMS)
}

func (d Directive) delay(ms *int, slowMS int) time.Duration {
	fallback := 0
	if d.Scenario == Slow {
		fallback = slowMS
	}
	return time.Duration(valueOr(ms, fallback)) * time.Millisecond
}

func valueOr[T any](p *T, fallback T) T {
	if p == nil {
		return fallback
	}
	return *p
}
