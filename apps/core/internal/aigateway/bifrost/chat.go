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

	LogitBias         map[string]int64 `json:"logit_bias,omitempty"`
	ReasoningEffort   string           `json:"reasoning_effort,omitempty"`
	Tools             []tool           `json:"tools,omitempty"`
	ToolChoice        any              `json:"tool_choice,omitempty"` // a string or a namedChoice
	ParallelToolCalls *bool            `json:"parallel_tool_calls,omitempty"`
	ResponseFormat    *responseFormat  `json:"response_format,omitempty"`
}

type chatMessage struct {
	Role string `json:"role"`
	// Content is a string or a list of textPart and imagePart. It is left out when the message has
	// none: Bifrost would remove a null (CT-29).
	Content    any        `json:"content,omitempty"`
	Refusal    string     `json:"refusal,omitempty"`
	ToolCalls  []toolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
}

type textPart struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type imagePart struct {
	Type     string   `json:"type"`
	ImageURL imageURL `json:"image_url"`
}

type imageURL struct {
	URL    string `json:"url"`
	Detail string `json:"detail,omitempty"`
}

// function is the type of every tool and of every call: the port knows no other.
const function = "function"

type tool struct {
	Type     string       `json:"type"`
	Function toolFunction `json:"function"`
}

type toolFunction struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters"`
	Strict      *bool           `json:"strict,omitempty"`
}

type namedChoice struct {
	Type     string       `json:"type"`
	Function functionName `json:"function"`
}

type functionName struct {
	Name string `json:"name"`
}

// toolCall is a call in a message and, without the index, in an answer.
type toolCall struct {
	ID       string       `json:"id"`
	Type     string       `json:"type"`
	Function calledByName `json:"function"`
}

type calledByName struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type responseFormat struct {
	Type       string      `json:"type"`
	JSONSchema *jsonSchema `json:"json_schema,omitempty"`
}

type jsonSchema struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Strict      *bool           `json:"strict,omitempty"`
	Schema      json.RawMessage `json:"schema"`
}

// errNotEncoded says that a request has something that the body cannot express. It is refused, because
// a field must not be lost without a word.
var errNotEncoded = errors.New("the request cannot be expressed")

func encodeChat(r aigateway.ChatRequest, stream bool) ([]byte, error) {
	body := chatRequest{
		Model: r.Route.Provider + "/" + r.Route.Model, MaxCompletionTokens: r.MaxOutputTokens,
		Messages:    make([]chatMessage, 0, len(r.Messages)),
		Temperature: r.Temperature, TopP: r.TopP,
		FrequencyPenalty: r.FrequencyPenalty, PresencePenalty: r.PresencePenalty,
		Seed: r.Seed, Stop: r.Stop, Stream: stream,
		LogitBias: r.LogitBias, ReasoningEffort: r.ReasoningEffort, ParallelToolCalls: r.ParallelToolCalls,
	}
	for _, m := range r.Messages {
		message, err := encodeMessage(m)
		if err != nil {
			return nil, err
		}
		body.Messages = append(body.Messages, message)
	}
	for _, t := range r.Tools {
		if len(t.Parameters) == 0 {
			return nil, errNotEncoded
		}
		body.Tools = append(body.Tools, tool{function, toolFunction(t)})
	}
	if choice := r.ToolChoice; choice != nil {
		switch {
		case choice.Mode == function && choice.Name != "":
			body.ToolChoice = namedChoice{function, functionName{choice.Name}}
		case (choice.Mode == "none" || choice.Mode == "auto" || choice.Mode == "required") && choice.Name == "":
			body.ToolChoice = choice.Mode
		default:
			return nil, errNotEncoded
		}
	}
	if format := r.ResponseFormat; format != nil {
		body.ResponseFormat = &responseFormat{Type: format.Type}
		switch {
		case format.Type == "json_schema" && len(format.Schema) > 0:
			body.ResponseFormat.JSONSchema = &jsonSchema{format.Name, format.Description, format.Strict, format.Schema}
		case format.Type == "json_object" && format.Name+format.Description == "" && format.Schema == nil && format.Strict == nil:
		default:
			return nil, errNotEncoded
		}
	}
	var encoded bytes.Buffer
	encoder := json.NewEncoder(&encoded)
	encoder.SetEscapeHTML(false) // six bytes for every "<" could push the body over the limit
	err := encoder.Encode(body)
	return encoded.Bytes(), err
}

func encodeMessage(m aigateway.Message) (chatMessage, error) {
	message := chatMessage{Role: m.Role, Refusal: m.Refusal, ToolCallID: m.ToolCallID}
	for _, call := range m.ToolCalls {
		message.ToolCalls = append(message.ToolCalls, toolCall{call.ID, function, calledByName{call.Name, call.Arguments}})
	}
	switch {
	case len(m.Parts) == 0:
		if len(m.ToolCalls) == 0 && m.Refusal == "" {
			return message, errNotEncoded
		}
	case len(m.Parts) == 1 && m.Parts[0].Image == nil:
		message.Content = m.Parts[0].Text
	default:
		parts := make([]any, 0, len(m.Parts))
		for _, part := range m.Parts {
			switch image := part.Image; {
			case image == nil:
				parts = append(parts, textPart{Type: "text", Text: part.Text})
			case part.Text != "":
				return message, errNotEncoded // a part is one or the other
			default:
				parts = append(parts, imagePart{"image_url",
					imageURL{"data:" + image.MediaType + ";base64," + image.Base64, image.Detail}})
			}
		}
		message.Content = parts
	}
	return message, nil
}

// chatResponse lists the fields that Core reads. Everything else is dropped here: what
// Bifrost adds about provider, key and cost, and the headers of the provider (CT-23).
type chatResponse struct {
	Choices []struct {
		Message *struct {
			Content   *string    `json:"content"`
			Refusal   *string    `json:"refusal"`
			ToolCalls []toolCall `json:"tool_calls"`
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
	if failure := failureOf(a, err, r.Purpose); failure != nil {
		return aigateway.ChatResponse{}, failure
	}
	return decodeChat(a)
}

// prepare builds the request to Bifrost, or refuses one that must not be sent.
func (c *Client) prepare(r aigateway.ChatRequest, stream bool) (post, *aigateway.Error) {
	p, known := c.profiles[r.Route.Profile]
	if !known || r.MaxOutputTokens < aigateway.MinOutputTokens {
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
	built := post{key: p.key, id: r.AttemptID, traceID: r.AttemptID, body: body}
	if r.Purpose != "" {
		built.labels = map[string]string{"Purpose": string(r.Purpose)}
	} else {
		built.traceID = r.RequestID
		built.labels = map[string]string{"Org": r.OrgID.String(), "Request": r.RequestID.String()}
	}
	return built, nil
}

// failureOf returns the error of a request that has no successful answer, or nil.
func failureOf(a answer, err error, purpose aigateway.Purpose) *aigateway.Error {
	switch {
	case errors.Is(err, errNotSent):
		return &aigateway.Error{FaultDomain: aigateway.FaultGateway, Reason: aigateway.ReasonUnreachable, Retryable: true}
	case a.status >= 300:
		// A failure, even if its text is lost or not JSON.
		return classify(a, purpose)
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
	calls, ok := decodeCalls(choice.Message.ToolCalls)
	if !ok {
		return aigateway.ChatResponse{}, outcomeUnknown(a.status)
	}
	response := aigateway.ChatResponse{
		Content: choice.Message.Content, Refusal: choice.Message.Refusal, ToolCalls: calls, Usage: used,
		Served:         aigateway.ServedRoute(b.ExtraFields.RoutingInfo),
		UpstreamStatus: a.status,
	}
	if choice.FinishReason != nil {
		response.FinishReason = *choice.FinishReason
	}
	return response, nil
}

// decodeCalls returns the calls in their order. It fails for a call of something that is no function:
// Core never offers that, and it has no form in the port.
func decodeCalls(calls []toolCall) ([]aigateway.ToolCall, bool) {
	var decoded []aigateway.ToolCall
	for _, call := range calls {
		if call.Type != "" && call.Type != function {
			return nil, false
		}
		decoded = append(decoded, aigateway.ToolCall{ID: call.ID, Name: call.Function.Name, Arguments: call.Function.Arguments})
	}
	return decoded, true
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
