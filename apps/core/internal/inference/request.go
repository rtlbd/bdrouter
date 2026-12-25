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
	maxStops       = 4   // the limit of messages and parts is configuration
	maxParamLength = 200 // of a field name that an error repeats

	// maxNames bounds one object of the body, metadata and what is in it included: a working default.
	// The gateway states no limit for metadata, and the API of OpenAI allows 16 names there. No other
	// object that this API knows has as many as 64.
	maxNames = 64
)

// chatBody is the allow-list of the request body: a member that is not here is refused.
// Nothing else of the customer's JSON reaches the gateway (ADR-13).
type chatBody struct {
	Model    *string     `json:"model"`
	Messages messageList `json:"messages"`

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

type messageList []chatMessage

// textContent is a string or a list of text parts.
type textContent []string

type textPart struct {
	Type string  `json:"type"`
	Text *string `json:"text"`
}

// stopList is a string or a list of strings.
type stopList []string

var (
	errPart     = errors.New("not a text part")
	errMessages = errors.New("too many messages")
	errParts    = errors.New("too many content parts")
	errStops    = errors.New("too many stop sequences")
)

// bounded returns the decoders of the lists. They count while they read and stop at the first
// element too many: a body of an allowed size has room for millions, each of which takes a
// multiple of its size in memory. The content parts of all messages count together, so the
// decoders are for one body only.
func bounded(maxMessages int64) *json.Unmarshalers {
	parts := int64(0)
	return json.JoinUnmarshalers(
		json.UnmarshalFromFunc(func(d *jsontext.Decoder, list *messageList) error {
			if d.PeekKind() != '[' {
				return json.UnmarshalDecode(d, (*[]chatMessage)(list))
			}
			return decodeList(d, func() error {
				if int64(len(*list)) == maxMessages {
					return errMessages
				}
				var m chatMessage
				err := json.UnmarshalDecode(d, &m)
				*list = append(*list, m)
				return err
			})
		}),
		json.UnmarshalFromFunc(func(d *jsontext.Decoder, list *textContent) error {
			if d.PeekKind() != '[' {
				return decodeString(d, (*[]string)(list))
			}
			strange := false
			err := decodeList(d, func() error {
				if parts++; parts > maxMessages {
					return errParts
				}
				var part textPart
				if err := json.UnmarshalDecode(d, &part); err != nil {
					return err
				}
				if part.Type != "text" || part.Text == nil {
					strange = true
				} else {
					*list = append(*list, *part.Text)
				}
				return nil
			})
			if err == nil && strange {
				return errPart // after the list, so that the error names the field and not its end
			}
			return err
		}),
		json.UnmarshalFromFunc(func(d *jsontext.Decoder, list *stopList) error {
			if d.PeekKind() != '[' {
				return decodeString(d, (*[]string)(list))
			}
			return decodeList(d, func() error {
				if len(*list) == maxStops {
					return errStops
				}
				var stop string
				err := json.UnmarshalDecode(d, &stop)
				*list = append(*list, stop)
				return err
			})
		}),
	)
}

// decodeList calls element at each element of a list.
func decodeList(d *jsontext.Decoder, element func() error) error {
	if _, err := d.ReadToken(); err != nil {
		return err
	}
	for d.PeekKind() != ']' { // at a fault of the text, element finds it
		if err := element(); err != nil {
			return err
		}
	}
	_, err := d.ReadToken()
	return err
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

// parseChat reads a request body with at most so many messages, and so many content parts in all
// of them. Its errors name fields and never quote values.
func parseChat(body []byte, maxMessages int64) (chatCall, *httpserver.APIError) {
	if crowded(body) { // before the decoder, which has to remember the names of an object
		return chatCall{}, invalid("", fmt.Sprintf("An object of the request body has more than %d names.", maxNames))
	}
	var b chatBody
	// Unlike the older decoder, this one refuses duplicate names, names in another case,
	// invalid UTF-8 and trailing data by itself.
	if err := json.Unmarshal(body, &b, json.RejectUnknownMembers(true), json.WithUnmarshalers(bounded(maxMessages))); err != nil {
		return chatCall{}, decodeError(err, maxMessages)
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
		call.upstream.Messages = append(call.upstream.Messages, aigateway.Message{Role: m.Role, Parts: aigateway.Text(m.Content...)})
	}
	return call, nil
}

// crowded reports whether an object has too many names. The decoder keeps every name of an object to
// refuse a second one, in whatever field the object is, so a body of an allowed size could take a
// hundred times the memory of an ordinary one. This pass keeps one number for each open object or
// list. It is exact up to the first fault of the text, where the decoder stops as well.
func crowded(text []byte) bool {
	const deepest = 10_000 // the decoder refuses more
	var names []uint8
	for i := 0; i < len(text); i++ {
		last := len(names) - 1
		switch text[i] {
		case '"':
			for i++; i < len(text) && text[i] != '"'; i++ {
				if text[i] == '\\' {
					i++
				}
			}
		case '{', '[':
			if len(names) == deepest {
				return false
			}
			names = append(names, 0)
		case '}', ']':
			if last < 0 {
				return false
			}
			names = names[:last]
		case ':': // outside a string it follows a name
			if last < 0 {
				return false
			}
			if names[last]++; names[last] > maxNames {
				return true
			}
		}
	}
	return false
}

// decodeError turns an error of the decoder into an answer. Only the position is used: the
// text of the error can quote the body.
func decodeError(err error, maxMessages int64) *httpserver.APIError {
	var semantic *json.SemanticError
	var syntactic *jsontext.SyntacticError
	switch {
	case errors.Is(err, errMessages):
		return invalid("messages", fmt.Sprintf("At most %d messages are allowed.", maxMessages))
	case errors.Is(err, errParts):
		return invalid("messages", fmt.Sprintf("At most %d content parts are allowed in all messages together.", maxMessages))
	case errors.Is(err, errStops):
		return invalid("stop", fmt.Sprintf("At most %d stop sequences are allowed.", maxStops))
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
