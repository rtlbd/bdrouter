package bifrost

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"

	"github.com/rtlbd/bdrouter/apps/core/internal/aigateway"
)

// capParameter is the only output limit that is ever sent.
const capParameter = "max_completion_tokens"

// chatRequest is the complete body that Bifrost gets. It has no field for fallbacks.
type chatRequest struct {
	Model               string        `json:"model"` // provider/model, which switches Bifrost's own routing off (CT-24)
	Messages            []chatMessage `json:"messages"`
	MaxCompletionTokens int64         `json:"max_completion_tokens"`
	Temperature         *float64      `json:"temperature,omitempty"`
	TopP                *float64      `json:"top_p,omitempty"`
	FrequencyPenalty    *float64      `json:"frequency_penalty,omitempty"`
	PresencePenalty     *float64      `json:"presence_penalty,omitempty"`
	Seed                *int64        `json:"seed,omitempty"`
	Stop                []string      `json:"stop,omitempty"`
	Stream              bool          `json:"stream,omitempty"`
}

type chatMessage struct {
	Role    string `json:"role"`
	Content any    `json:"content"` // string or []textPart
}

type textPart struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

func encodeChat(r aigateway.ChatRequest, stream bool) ([]byte, error) {
	body := chatRequest{
		Model: r.Route.Provider + "/" + r.Route.Model, MaxCompletionTokens: r.MaxOutputTokens,
		Messages:    make([]chatMessage, 0, len(r.Messages)),
		Temperature: r.Temperature, TopP: r.TopP,
		FrequencyPenalty: r.FrequencyPenalty, PresencePenalty: r.PresencePenalty,
		Seed: r.Seed, Stop: r.Stop, Stream: stream,
	}
	for _, m := range r.Messages {
		message := chatMessage{Role: m.Role}
		if len(m.Parts) == 1 {
			message.Content = m.Parts[0].Text
		} else {
			parts := make([]textPart, 0, len(m.Parts))
			for _, part := range m.Parts {
				parts = append(parts, textPart{Type: "text", Text: part.Text})
			}
			message.Content = parts
		}
		body.Messages = append(body.Messages, message)
	}
	var encoded bytes.Buffer
	encoder := json.NewEncoder(&encoded)
	encoder.SetEscapeHTML(false) // six bytes for every "<" could push the body over the limit
	err := encoder.Encode(body)
	return encoded.Bytes(), err
}

// chatResponse lists the fields that Core reads. Everything else is dropped here: what
// Bifrost adds about provider, key and cost, and the headers of the provider (CT-23).
type chatResponse struct {
	Choices []struct {
		Message *struct {
			Content *string `json:"content"`
			Refusal *string `json:"refusal"`
		} `json:"message"`
		FinishReason *string `json:"finish_reason"`
	} `json:"choices"`
	Usage       *usage      `json:"usage"`
	ExtraFields extraFields `json:"extra_fields"`
}

// extraFields is Bifrost's own part of an answer. A field is absent when it has nothing to say.
type extraFields struct {
	RoutingInfo struct {
		Provider string `json:"provider"` // empty when no provider was called
		Model    string `json:"model"`
	} `json:"routing_info"`
	ConvertedRequestType string   `json:"converted_request_type"`
	DroppedParams        []string `json:"dropped_compat_plugin_params"`
	ErrorType            string   `json:"error_type"`
	BilledUsage          *usage   `json:"billed_usage"`
}

// capNotEnforced reports whether Bifrost says that it removed the output cap or turned the
// request into one of another type, whose cap is another field (CT-20).
func (e extraFields) capNotEnforced() bool {
	return e.ConvertedRequestType != "" ||
		slices.Contains(e.DroppedParams, capParameter) || slices.Contains(e.DroppedParams, "max_tokens")
}

// usage has the token counts of Bifrost. A count of zero is absent (CT-04).
type usage struct {
	PromptTokens     int64 `json:"prompt_tokens"`
	CompletionTokens int64 `json:"completion_tokens"`
	TotalTokens      int64 `json:"total_tokens"`
	PromptDetails    struct {
		// Two names for the same tokens. The first one is absent when it is zero.
		CachedReadTokens *int64 `json:"cached_read_tokens"`
		CachedTokens     int64  `json:"cached_tokens"`
		// The same.
		CachedWriteTokens *int64 `json:"cached_write_tokens"`
		CacheWriteTokens  int64  `json:"cache_write_tokens"`
	} `json:"prompt_tokens_details"`
	CompletionDetails struct {
		ReasoningTokens int64 `json:"reasoning_tokens"`
	} `json:"completion_tokens_details"`
	Estimation *struct{} `json:"estimation"` // present when Bifrost counted tokens itself (CT-08, CT-09)
}

// normalized applies the token conventions of docs/BILLING_DESIGN.md section 4.1.
func (u *usage) normalized() *aigateway.Usage {
	if u == nil {
		return nil
	}
	n := &aigateway.Usage{
		InputTokens:      u.PromptTokens, // gross already (CT-04)
		CachedReadTokens: u.PromptDetails.CachedTokens, CachedWriteTokens: u.PromptDetails.CacheWriteTokens,
		OutputTokens: u.CompletionTokens, ReasoningTokens: u.CompletionDetails.ReasoningTokens,
		TotalTokens: u.TotalTokens, Estimated: u.Estimation != nil,
	}
	if read := u.PromptDetails.CachedReadTokens; read != nil {
		n.CachedReadTokens = *read
	}
	if written := u.PromptDetails.CachedWriteTokens; written != nil {
		n.CachedWriteTokens = *written
	}
	return n
}

// Chat implements aigateway.Chatter.
func (c *Client) Chat(ctx context.Context, r aigateway.ChatRequest) (aigateway.ChatResponse, error) {
	p, refused := c.prepare(r, false)
	if refused != nil {
		return aigateway.ChatResponse{}, refused
	}
	a, err := c.send(ctx, p)
	if failure := failureOf(a, err); failure != nil {
		return aigateway.ChatResponse{}, failure
	}
	return decodeChat(a)
}

// prepare builds the request to Bifrost, or refuses one that must not be sent.
func (c *Client) prepare(r aigateway.ChatRequest, stream bool) (post, *aigateway.Error) {
	p, known := c.profiles[r.Route.Profile]
	if !known || r.MaxOutputTokens < aigateway.MinOutputTokens || unsent(r) {
		// A fault of Core or of its catalog.
		return post{}, &aigateway.Error{FaultDomain: aigateway.FaultGateway}
	}
	body, err := encodeChat(r, stream)
	if err != nil {
		return post{}, &aigateway.Error{FaultDomain: aigateway.FaultGateway}
	}
	if len(body) > maxRequestBytes {
		return post{}, &aigateway.Error{FaultDomain: aigateway.FaultCaller}
	}
	return post{
		key: p.key, id: r.AttemptID, traceID: r.RequestID, body: body,
		labels: map[string]string{"Org": r.OrgID.String(), "Request": r.RequestID.String()},
	}, nil
}

// unsent reports whether the request has a field that encodeChat or header does not know yet. Such a
// request is refused, because a field must not be lost without a word.
func unsent(r aigateway.ChatRequest) bool {
	return r.Purpose != "" || r.LogitBias != nil || r.ReasoningEffort != "" ||
		r.Tools != nil || r.ToolChoice != nil || r.ParallelToolCalls != nil || r.ResponseFormat != nil ||
		slices.ContainsFunc(r.Messages, func(m aigateway.Message) bool {
			return len(m.Parts) == 0 || m.ToolCalls != nil || m.ToolCallID != "" || m.Refusal != "" ||
				slices.ContainsFunc(m.Parts, func(p aigateway.Part) bool { return p.Image != nil })
		})
}

// failureOf returns the error of a request that has no successful answer, or nil.
func failureOf(a answer, err error) *aigateway.Error {
	switch {
	case errors.Is(err, errNotSent):
		return &aigateway.Error{FaultDomain: aigateway.FaultGateway, Reason: aigateway.ReasonUnreachable, Retryable: true}
	case a.status >= 300:
		// A failure, even if its text is lost or not JSON.
		return classify(a)
	case err != nil:
		return outcomeUnknown(a.status)
	}
	return nil
}

func decodeChat(a answer) (aigateway.ChatResponse, error) {
	var b chatResponse
	if json.Unmarshal(a.body, &b) != nil || a.status != 200 {
		return aigateway.ChatResponse{}, outcomeUnknown(a.status)
	}
	used := b.Usage.normalized()
	if b.ExtraFields.capNotEnforced() {
		return aigateway.ChatResponse{}, capNotEnforced(a.status, used)
	}
	if len(b.Choices) == 0 || b.Choices[0].Message == nil {
		return aigateway.ChatResponse{}, outcomeUnknown(a.status)
	}
	choice := b.Choices[0]
	response := aigateway.ChatResponse{
		Content: choice.Message.Content, Refusal: choice.Message.Refusal, Usage: used,
		Served:         aigateway.ServedRoute(b.ExtraFields.RoutingInfo),
		UpstreamStatus: a.status,
	}
	if choice.FinishReason != nil {
		response.FinishReason = *choice.FinishReason
	}
	return response, nil
}

// outcomeUnknown is the error of a request that was sent and whose result is not known. The
// provider may bill it.
func outcomeUnknown(status int) *aigateway.Error {
	return &aigateway.Error{
		FaultDomain: aigateway.FaultGateway, Reason: aigateway.ReasonOutcomeUnknown, UpstreamStatus: status,
	}
}

// capNotEnforced is the error of a request without an effective output cap. When a model
// has answered all the same, its provider bills the reported usage.
func capNotEnforced(status int, used *aigateway.Usage) *aigateway.Error {
	return &aigateway.Error{
		FaultDomain: aigateway.FaultGateway, Reason: aigateway.ReasonCapNotEnforced,
		BilledUsage: billed(used), UpstreamStatus: status,
	}
}

// billed returns the usage of a failure. All counts zero means that nothing is known, not
// that the provider bills nothing.
func billed(u *aigateway.Usage) *aigateway.Usage {
	if u == nil || u.InputTokens == 0 && u.OutputTokens == 0 && u.TotalTokens == 0 {
		return nil
	}
	return u
}
