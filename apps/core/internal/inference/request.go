package inference

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"strings"

	"github.com/rtlbd/bdrouter/apps/core/internal/aigateway"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/httpserver"
	"github.com/rtlbd/bdrouter/apps/core/internal/pricing"
)

const (
	maxStops       = 4
	maxParamLength = 200 // of a field name that an error repeats
)

// chatBody is the allow-list of the request body: a member that is not here is refused.
// Nothing else of the customer's JSON reaches the gateway (ADR-13).
type chatBody struct {
	Model    *string       `json:"model"`
	Messages []chatMessage `json:"messages"`

	MaxTokens           *int64 `json:"max_tokens"`
	MaxCompletionTokens *int64 `json:"max_completion_tokens"`

	Temperature      *float64 `json:"temperature"`
	TopP             *float64 `json:"top_p"`
	FrequencyPenalty *float64 `json:"frequency_penalty"`
	PresencePenalty  *float64 `json:"presence_penalty"`
	Seed             *int64   `json:"seed"`
	Stop             stopList `json:"stop"`

	N             *int64 `json:"n"`
	Stream        *bool  `json:"stream"`
	StreamOptions *struct {
		IncludeUsage *bool `json:"include_usage"`
	} `json:"stream_options"`

	// Accepted for the sake of existing clients, neither forwarded nor stored.
	User             jsontext.Value `json:"user"`
	SafetyIdentifier jsontext.Value `json:"safety_identifier"`
	Metadata         jsontext.Value `json:"metadata"`
}

type chatMessage struct {
	Role    string      `json:"role"`
	Content textContent `json:"content"`
}

// textContent is a string or a list of text parts.
type textContent []string

func (c *textContent) UnmarshalJSONFrom(d *jsontext.Decoder) error {
	if d.PeekKind() != '[' {
		return decodeString(d, (*[]string)(c))
	}
	var parts []struct {
		Type string  `json:"type"`
		Text *string `json:"text"`
	}
	if err := json.UnmarshalDecode(d, &parts); err != nil {
		return err
	}
	*c = make([]string, 0, len(parts))
	for _, part := range parts {
		if part.Type != "text" || part.Text == nil {
			return errPart
		}
		*c = append(*c, *part.Text)
	}
	return nil
}

var errPart = errors.New("not a text part")

// stopList is a string or a list of strings.
type stopList []string

func (l *stopList) UnmarshalJSONFrom(d *jsontext.Decoder) error {
	if d.PeekKind() == '[' {
		return json.UnmarshalDecode(d, (*[]string)(l))
	}
	return decodeString(d, (*[]string)(l))
}

// decodeString reads a string or null.
func decodeString(d *jsontext.Decoder, list *[]string) error {
	var s *string
	if err := json.UnmarshalDecode(d, &s); err != nil || s == nil {
		return err
	}
	*list = []string{*s}
	return nil
}

// chatCall is a valid request, not yet resolved against the catalog.
type chatCall struct {
	model        string
	requestedCap int64                 // 0 when the customer set none
	upstream     aigateway.ChatRequest // the messages and the sampling parameters
	estimate     pricing.InputEstimate
	stream       bool
	includeUsage bool // the customer wants the usage as the last event of the stream
}

// parseChat reads a request body. Its errors name fields and never quote values.
func parseChat(body []byte) (chatCall, *httpserver.APIError) {
	var b chatBody
	// Unlike the older decoder, this one refuses duplicate names, names in another case,
	// invalid UTF-8 and trailing data by itself.
	if err := json.Unmarshal(body, &b, json.RejectUnknownMembers(true)); err != nil {
		return chatCall{}, decodeError(err)
	}

	streaming := b.Stream != nil && *b.Stream
	switch {
	case b.StreamOptions != nil && !streaming:
		return chatCall{}, invalid("stream_options", "The field stream_options needs stream to be true.")
	case b.N != nil && *b.N != 1:
		return chatCall{}, unsupported("n", "Only one choice per request is supported.")
	case b.Model == nil || *b.Model == "":
		return chatCall{}, invalid("model", "The field model is required.")
	case len(b.Messages) == 0:
		return chatCall{}, invalid("messages", "The field messages needs at least one message.")
	case len(b.Stop) > maxStops:
		return chatCall{}, invalid("stop", fmt.Sprintf("At most %d stop sequences are allowed.", maxStops))
	}
	for _, stop := range b.Stop {
		if stop == "" {
			return chatCall{}, invalid("stop", "A stop sequence must not be empty.")
		}
	}
	for _, f := range []struct {
		name     string
		value    *float64
		min, max float64
	}{
		{"temperature", b.Temperature, 0, 2},
		{"top_p", b.TopP, 0, 1},
		{"frequency_penalty", b.FrequencyPenalty, -2, 2},
		{"presence_penalty", b.PresencePenalty, -2, 2},
	} {
		if f.value != nil && (*f.value < f.min || *f.value > f.max) {
			return chatCall{}, invalid(f.name, fmt.Sprintf("The field %s must be between %g and %g.", f.name, f.min, f.max))
		}
	}

	call := chatCall{model: *b.Model, stream: streaming}
	if o := b.StreamOptions; o != nil && o.IncludeUsage != nil {
		call.includeUsage = *o.IncludeUsage
	}
	for _, limit := range []struct {
		name  string
		value *int64
	}{{"max_tokens", b.MaxTokens}, {"max_completion_tokens", b.MaxCompletionTokens}} {
		if limit.value == nil {
			continue
		}
		if *limit.value < 1 {
			return chatCall{}, invalid(limit.name, fmt.Sprintf("The field %s must be at least 1.", limit.name))
		}
		if call.requestedCap == 0 || *limit.value < call.requestedCap {
			call.requestedCap = *limit.value
		}
	}

	call.upstream = aigateway.ChatRequest{
		Messages:    make([]aigateway.Message, 0, len(b.Messages)),
		Temperature: b.Temperature, TopP: b.TopP,
		FrequencyPenalty: b.FrequencyPenalty, PresencePenalty: b.PresencePenalty,
		Seed: b.Seed, Stop: b.Stop,
	}
	for i, m := range b.Messages {
		switch m.Role {
		case "system", "developer", "user", "assistant":
		default:
			return chatCall{}, invalid(fmt.Sprintf("messages[%d].role", i), "The role must be system, developer, user or assistant.")
		}
		if len(m.Content) == 0 {
			return chatCall{}, invalid(fmt.Sprintf("messages[%d].content", i), "Every message needs text content.")
		}
		for _, text := range m.Content {
			call.estimate.Add(text)
		}
		call.upstream.Messages = append(call.upstream.Messages, aigateway.Message{Role: m.Role, Parts: m.Content})
	}
	return call, nil
}

// decodeError turns an error of the decoder into an answer. Only the position is used: the
// text of the error can quote the body.
func decodeError(err error) *httpserver.APIError {
	var semantic *json.SemanticError
	var syntactic *jsontext.SyntacticError
	switch {
	case errors.Is(err, json.ErrUnknownName) && errors.As(err, &semantic):
		return unsupported(fieldPath(semantic.JSONPointer), "The request has a field that is not supported.")
	case errors.Is(err, jsontext.ErrDuplicateName) && errors.As(err, &syntactic):
		return invalid(fieldPath(syntactic.JSONPointer), "The request has the same field twice.")
	case errors.Is(err, errPart) && errors.As(err, &semantic):
		return invalid(fieldPath(semantic.JSONPointer), "Content must be a string or a list of text parts.")
	case errors.As(err, &semantic):
		return invalid(fieldPath(semantic.JSONPointer), "A field has a value of the wrong type or out of range.")
	default:
		return invalid("", "The request body is not a valid JSON object in UTF-8.")
	}
}

// fieldPath renders a JSON pointer in the notation that clients of this API know, for
// example messages[0].content. The names in it come from the caller.
func fieldPath(pointer jsontext.Pointer) string {
	var path strings.Builder
	for token := range pointer.Tokens() {
		switch {
		case token != "" && strings.Trim(token, "0123456789") == "":
			path.WriteString("[" + token + "]")
		case path.Len() > 0:
			path.WriteString("." + token)
		default:
			path.WriteString(token)
		}
	}
	if path.Len() > maxParamLength {
		return ""
	}
	return path.String()
}

func invalid(param, message string) *httpserver.APIError {
	return &httpserver.APIError{Status: 400, Code: "invalid_request", Message: message, Param: param}
}

func unsupported(param, message string) *httpserver.APIError {
	return &httpserver.APIError{Status: 400, Code: "unsupported_parameter", Message: message, Param: param}
}

// outputCap returns the one output cap of a request (docs/BILLING_DESIGN.md section 5.2). A
// smaller value than the data plane can enforce is raised, so that the hold covers it.
func outputCap(requested, modelDefault, modelMax, platformMax int64) int64 {
	if requested == 0 {
		requested = modelDefault
	}
	return max(min(requested, modelMax, platformMax), aigateway.MinOutputTokens)
}
