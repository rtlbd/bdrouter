package inference

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/rtlbd/bdrouter/apps/core/internal/aigateway"
	"github.com/rtlbd/bdrouter/apps/core/internal/catalog"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/httpserver"
	"github.com/rtlbd/bdrouter/apps/core/internal/pricing"
)

// Working defaults, but for the stops, whose number is that of the API of OpenAI. The limit of messages
// and content parts is configuration.
const (
	maxStops       = 4
	maxTools       = 128
	maxCalls       = 128  // of one message
	maxImages      = 16   // in all messages
	maxDescription = 4096 // in characters
	maxLevels      = 32   // of a schema
	maxBias        = 100  // of a token, up or down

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

	LogitBias         map[string]*int64 `json:"logit_bias"`
	Modalities        modalities        `json:"modalities"`
	Tools             toolList          `json:"tools"`
	ToolChoice        toolChoice        `json:"tool_choice"`
	ParallelToolCalls *bool             `json:"parallel_tool_calls"`
	ResponseFormat    *responseFormat   `json:"response_format"`
	ReasoningEffort   *string           `json:"reasoning_effort"`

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

// stopList is a string or a list of strings.
type stopList []string

// modalities is a list with the one word that is supported.
type modalities []string

// fault is an answer that a decoder has found. It names the field itself.
type fault httpserver.APIError

func (f *fault) Error() string { return f.Code }

func tooMany(param, format string, limit int64) error {
	return (*fault)(invalid(param, fmt.Sprintf(format, limit)))
}

// errPart is no fault, because the decoder adds the field, which is the whole content.
var errPart = errors.New("not a content part")

// bounded returns the decoders of the lists. They count while they read and stop at the first
// element too many: a body of an allowed size has room for millions, each of which takes a
// multiple of its size in memory. The content parts and the images of all messages count together, so
// the decoders are for one body only.
func bounded(maxMessages int64) *json.Unmarshalers {
	parts, images := int64(0), 0
	return json.JoinUnmarshalers(
		json.UnmarshalFromFunc(func(d *jsontext.Decoder, list *messageList) error {
			if d.PeekKind() != '[' {
				return json.UnmarshalDecode(d, (*[]chatMessage)(list))
			}
			return decodeList(d, func() error {
				if int64(len(*list)) == maxMessages {
					return tooMany("messages", "At most %d messages are allowed.", maxMessages)
				}
				var m chatMessage
				err := json.UnmarshalDecode(d, &m)
				*list = append(*list, m)
				return err
			})
		}),
		json.UnmarshalFromFunc(func(d *jsontext.Decoder, c *content) error {
			if d.PeekKind() != '[' {
				var text *string
				if err := json.UnmarshalDecode(d, &text); err != nil || text == nil {
					return err
				}
				*c = content{given: true, parts: aigateway.Text(*text)}
				return nil
			}
			c.given, c.list = true, true
			strange := false
			err := decodeList(d, func() error {
				if parts++; parts > maxMessages {
					return tooMany("messages", "At most %d content parts are allowed in all messages together.", maxMessages)
				}
				var body contentPart
				if err := json.UnmarshalDecode(d, &body); err != nil {
					return err
				}
				part, ok, problem := body.decode(fieldPath(d.StackPointer()))
				if problem != nil {
					return (*fault)(problem)
				}
				if part.Image != nil {
					if images++; images > maxImages {
						return tooMany("messages", "At most %d images are allowed in all messages together.", maxImages)
					}
				}
				strange = strange || !ok
				c.parts = append(c.parts, part)
				return nil
			})
			if err == nil && strange {
				return errPart // after the list, so that the error names the field and not its end
			}
			return err
		}),
		json.UnmarshalFromFunc(func(d *jsontext.Decoder, list *callList) error {
			return decodeSome(d, (*[]aigateway.ToolCall)(list), func() error {
				if len(*list) == maxCalls {
					return tooMany("messages", "At most %d tool calls are allowed in a message.", maxCalls)
				}
				var body callBody
				if err := json.UnmarshalDecode(d, &body); err != nil {
					return err
				}
				// Checked here and not later: calls that say nothing would take far more room than their text.
				call, problem := body.decode(fieldPath(d.StackPointer()))
				if problem != nil {
					return (*fault)(problem)
				}
				*list = append(*list, call)
				return nil
			})
		}),
		json.UnmarshalFromFunc(func(d *jsontext.Decoder, list *toolList) error {
			return decodeSome(d, (*[]toolBody)(list), func() error {
				if len(*list) == maxTools {
					return tooMany("tools", "At most %d tools are allowed.", maxTools)
				}
				var tool toolBody
				err := json.UnmarshalDecode(d, &tool)
				*list = append(*list, tool)
				return err
			})
		}),
		json.UnmarshalFromFunc(func(d *jsontext.Decoder, choice *toolChoice) error { return choice.decode(d) }),
		json.UnmarshalFromFunc(func(d *jsontext.Decoder, list *modalities) error {
			return decodeSome(d, (*[]string)(list), func() error {
				if len(*list) == 1 {
					return (*fault)(wrongModalities)
				}
				var word string
				err := json.UnmarshalDecode(d, &word)
				*list = append(*list, word)
				return err
			})
		}),
		json.UnmarshalFromFunc(func(d *jsontext.Decoder, list *stopList) error {
			if d.PeekKind() != '[' {
				var stop *string
				if err := json.UnmarshalDecode(d, &stop); err != nil || stop == nil {
					return err
				}
				*list = stopList{*stop}
				return nil
			}
			return decodeList(d, func() error {
				if len(*list) == maxStops {
					return tooMany("stop", "At most %d stop sequences are allowed.", maxStops)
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

// decodeSome is decodeList for a list that can be null. An empty list is not nil afterwards, null is.
func decodeSome[T any](d *jsontext.Decoder, list *[]T, element func() error) error {
	if d.PeekKind() != '[' {
		return json.UnmarshalDecode(d, list) // null, or an error
	}
	*list = []T{}
	return decodeList(d, element)
}

// chatCall is a valid request, not yet resolved against the catalog.
type chatCall struct {
	model        string
	requestedCap int64                 // 0 when the customer set none
	upstream     aigateway.ChatRequest // all but the ids, the route and the cap
	estimate     pricing.InputEstimate // but for the tokens of an image, which the model says
	needs        []need                // in the order in which they are checked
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
		Temperature: b.Temperature, TopP: b.TopP,
		FrequencyPenalty: b.FrequencyPenalty, PresencePenalty: b.PresencePenalty,
		Seed: b.Seed, Stop: b.Stop,
	}
	if streaming {
		call.need("stream", canStream, "")
	}
	if b.Temperature != nil {
		call.need("temperature", canSample, "")
	}
	if b.TopP != nil {
		call.need("top_p", canSample, "")
	}
	if problem := call.addOptions(b); problem != nil {
		return chatCall{}, problem
	}
	if problem := call.addTools(b.Tools, b.ToolChoice, b.ParallelToolCalls); problem != nil {
		return chatCall{}, problem
	}
	if problem := call.addMessages(b.Messages); problem != nil {
		return chatCall{}, problem
	}
	if problem := call.addFormat(b.ResponseFormat); problem != nil {
		return chatCall{}, problem
	}
	return call, nil
}

// addOptions checks the fields that are a word or a number each.
func (c *chatCall) addOptions(b chatBody) *httpserver.APIError {
	if b.Modalities != nil && !slices.Equal(b.Modalities, modalities{"text"}) {
		return wrongModalities
	}
	if len(b.LogitBias) > 0 {
		c.upstream.LogitBias = make(map[string]int64, len(b.LogitBias))
	}
	for token, bias := range b.LogitBias {
		if token == "" || strings.Trim(token, "0123456789") != "" || bias == nil || *bias < -maxBias || *bias > maxBias {
			return invalid("logit_bias", fmt.Sprintf("The field logit_bias needs ids of tokens in digits, each with a whole number from -%d to %[1]d.", maxBias))
		}
		c.upstream.LogitBias[token] = *bias
	}
	if b.ReasoningEffort != nil {
		word := *b.ReasoningEffort
		if !slices.Contains(efforts, word) {
			return invalid("reasoning_effort", "The field reasoning_effort must be none, minimal, low, medium, high, xhigh or max.")
		}
		c.need("reasoning_effort", canReason, catalog.ShapeEffort(word))
		c.upstream.ReasoningEffort = word
	}
	return nil
}

var wrongModalities = unsupported("modalities", "Only text is supported.")

var efforts = []string{"none", "minimal", "low", "medium", "high", "xhigh", "max"}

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
func decodeError(err error) *httpserver.APIError {
	var found *fault
	var semantic *json.SemanticError
	var syntactic *jsontext.SyntacticError
	switch {
	case errors.As(err, &found):
		return (*httpserver.APIError)(found)
	case errors.Is(err, json.ErrUnknownName) && errors.As(err, &semantic):
		return unsupported(fieldPath(semantic.JSONPointer), "The request has a field that is not supported.")
	case errors.Is(err, jsontext.ErrDuplicateName) && errors.As(err, &syntactic):
		return invalid(fieldPath(syntactic.JSONPointer), "The request has the same field twice.")
	case errors.Is(err, errPart) && errors.As(err, &semantic):
		return invalid(fieldPath(semantic.JSONPointer), "Content must be a string or a list of text and image parts.")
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
