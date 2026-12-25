package inference

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/rtlbd/bdrouter/apps/core/internal/aigateway"
	"github.com/rtlbd/bdrouter/apps/core/internal/catalog"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/httpserver"
)

// chatMessage has the fields of all roles. addMessage knows which role has which.
type chatMessage struct {
	Role       string   `json:"role"`
	Content    content  `json:"content"`
	Refusal    *string  `json:"refusal"`
	ToolCalls  callList `json:"tool_calls"`
	ToolCallID *string  `json:"tool_call_id"`
}

type messageList []chatMessage

// content is a string or a list of parts.
type content struct {
	given bool // neither absent nor null
	list  bool
	parts []aigateway.Part
}

type contentPart struct {
	Type     string  `json:"type"`
	Text     *string `json:"text"`
	ImageURL *struct {
		URL    *string `json:"url"`
		Detail *string `json:"detail"`
	} `json:"image_url"`
}

// decode returns the part, or false for one that is neither a text nor an image.
func (p contentPart) decode(path string) (part aigateway.Part, ok bool, problem *httpserver.APIError) {
	switch {
	case p.Type == "text" && p.Text != nil && p.ImageURL == nil:
		return aigateway.Part{Text: *p.Text}, true, nil
	case p.Type != "image_url" || p.ImageURL == nil || p.ImageURL.URL == nil || p.Text != nil:
		return aigateway.Part{}, false, nil
	}
	image, problem := decodeImage(*p.ImageURL.URL, path+".image_url.url")
	if problem != nil {
		return aigateway.Part{}, false, problem
	}
	if detail := p.ImageURL.Detail; detail != nil {
		switch *detail {
		case "auto", "low", "high":
			image.Detail = *detail
		default:
			return aigateway.Part{}, false, invalid(path+".image_url.detail", "The detail of an image must be auto, low or high.")
		}
	}
	return aigateway.Part{Image: image}, true, nil
}

// decodeImage reads an image that the address itself contains. No other address is accepted: the gateway
// would fetch it from its own place in the network, for the customer who wrote it.
func decodeImage(address, param string) (*aigateway.Image, *httpserver.APIError) {
	mediaType, data, found := strings.Cut(address, ";base64,")
	mediaType, inline := strings.CutPrefix(mediaType, "data:")
	switch {
	case !found || !inline:
		return nil, unsupported(param, "An image must be a data: URL in base64. No other address is supported.")
	case shapesOfImages[mediaType] == "":
		return nil, unsupported(param, "An image must be a PNG, JPEG, WebP or GIF.")
	case !isBase64(data):
		return nil, invalid(param, "The data of the image is not valid base64.")
	}
	return &aigateway.Image{MediaType: mediaType, Base64: data}, nil
}

var shapesOfImages = map[string]string{
	"image/png": catalog.ShapePNG, "image/jpeg": catalog.ShapeJPEG, "image/webp": catalog.ShapeWebP, "image/gif": catalog.ShapeGIF,
}

// The empty word is no detail.
var shapesOfDetails = map[string]string{
	"": catalog.ShapeDetailNotGiven, "low": catalog.ShapeDetailLow, "high": catalog.ShapeDetailHigh, "auto": catalog.ShapeDetailAuto,
}

// isBase64 needs no second copy of a large image, as a decoder does.
func isBase64(data string) bool {
	if data == "" || len(data)%4 != 0 {
		return false
	}
	data = strings.TrimSuffix(strings.TrimSuffix(data, "="), "=")
	for i := range len(data) {
		switch c := data[i]; {
		case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', '0' <= c && c <= '9', c == '+', c == '/':
		default:
			return false
		}
	}
	return true
}

// callList are the calls of an assistant message. It is empty and not nil when the message has an empty list.
type callList []aigateway.ToolCall

type callBody struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string  `json:"name"`
		Arguments *string `json:"arguments"`
	} `json:"function"`
}

var (
	functionName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	callID       = regexp.MustCompile(`^[ -~]{1,64}$`)
)

const (
	wrongName   = "A name needs 1 to 64 letters, digits, underscores or hyphens."
	wrongCallID = "The id of a tool call needs 1 to 64 printable ASCII characters."
)

func (c callBody) decode(path string) (aigateway.ToolCall, *httpserver.APIError) {
	switch {
	case !callID.MatchString(c.ID):
		return aigateway.ToolCall{}, invalid(path+".id", wrongCallID)
	case c.Type == "":
		return aigateway.ToolCall{}, invalid(path+".type", "A tool call needs a type.")
	case c.Type != "function":
		return aigateway.ToolCall{}, unsupported(path+".type", "Only calls of functions are supported.")
	case !functionName.MatchString(c.Function.Name):
		return aigateway.ToolCall{}, invalid(path+".function.name", wrongName)
	case c.Function.Arguments == nil:
		return aigateway.ToolCall{}, invalid(path+".function.arguments", "A tool call needs its arguments as a string.")
	}
	return aigateway.ToolCall{ID: c.ID, Name: c.Function.Name, Arguments: *c.Function.Arguments}, nil
}

// addMessages checks the messages and counts them.
func (c *chatCall) addMessages(messages messageList) *httpserver.APIError {
	c.upstream.Messages = make([]aigateway.Message, 0, len(messages))
	called := map[string]bool{} // the ids of all calls so far
	for i, m := range messages {
		path := fmt.Sprintf("messages[%d]", i)
		if problem := m.check(path); problem != nil {
			return problem
		}
		message := aigateway.Message{Role: m.Role, Parts: m.Content.parts}
		if len(m.ToolCalls) > 0 {
			message.ToolCalls = m.ToolCalls
		}
		if m.Refusal != nil {
			message.Refusal = *m.Refusal
		}
		if m.ToolCallID != nil {
			message.ToolCallID = *m.ToolCallID
			if !called[message.ToolCallID] {
				return invalid(path+".tool_call_id", "The id must be that of a tool call in an earlier message of the assistant.")
			}
		}
		for _, call := range m.ToolCalls {
			called[call.ID] = true
		}
		if problem := c.needForMessage(path, m); problem != nil {
			return problem
		}
		c.count(message)
		c.upstream.Messages = append(c.upstream.Messages, message)
	}
	return nil
}

// check finds what a message of its role lacks or may not have.
func (m *chatMessage) check(path string) *httpserver.APIError {
	switch m.Role {
	case "system", "developer", "user", "assistant", "tool":
	default:
		return invalid(path+".role", "The role must be system, developer, user, assistant or tool.")
	}
	if m.Refusal != nil && *m.Refusal == "" {
		m.Refusal = nil // some libraries write it into every message, and it says nothing
	}
	assistant, tool := m.Role == "assistant", m.Role == "tool"
	switch {
	case m.Refusal != nil && !assistant:
		return unsupported(path+".refusal", "Only a message of the assistant can have a refusal.")
	case m.ToolCalls != nil && !assistant:
		return unsupported(path+".tool_calls", "Only a message of the assistant can have tool calls.")
	case m.ToolCallID != nil && !tool:
		return unsupported(path+".tool_call_id", "Only a message with the role tool can have a tool_call_id.")
	case m.ToolCalls != nil && len(m.ToolCalls) == 0:
		return invalid(path+".tool_calls", "The list of tool calls must not be empty.")
	case tool && m.ToolCallID == nil:
		return invalid(path+".tool_call_id", "A message with the role tool needs a tool_call_id.")
	case m.Content.given && len(m.Content.parts) == 0,
		!m.Content.given && len(m.ToolCalls) == 0 && m.Refusal == nil:
		return invalid(path+".content", "Every message needs content, except one of the assistant with tool calls or a refusal.")
	}
	return nil
}

// needForMessage notes the capabilities and shapes that a message needs.
func (c *chatCall) needForMessage(path string, m chatMessage) *httpserver.APIError {
	tool := m.Role == "tool"
	if tool {
		c.need(path+".role", canCallTools, catalog.ShapeTools)
		if m.Content.list {
			c.need(path+".content", canCallTools, catalog.ShapeToolMessageInParts)
		}
	}
	if len(m.ToolCalls) > 0 {
		c.need(path+".tool_calls", canCallTools, catalog.ShapeTools)
		if !m.Content.given {
			c.need(path+".content", canCallTools, catalog.ShapeCallsWithoutText)
		}
	}
	if m.Refusal != nil {
		c.need(path+".refusal", "", catalog.ShapeRefusal)
	}
	for i, part := range m.Content.parts {
		if part.Image == nil {
			continue
		}
		at := fmt.Sprintf("%s.content[%d]", path, i)
		if m.Role != "user" {
			return unsupported(at, "Only a message of the user can have an image.")
		}
		c.need(at+".image_url.url", canSee, shapesOfImages[part.Image.MediaType])
		c.need(at+".image_url.detail", canSee, shapesOfDetails[part.Image.Detail])
	}
	return nil
}

// count adds a message to the estimate of the input. The results of tools count like the definitions of
// tools: they are JSON more often than not. So do the ids of the calls, which some models read as text.
func (c *chatCall) count(m aigateway.Message) {
	e := &c.estimate
	before := e.TextParts
	for _, part := range m.Parts {
		switch {
		case part.Image != nil:
			e.Images++
		case m.Role == "tool":
			e.AddDense(part.Text)
			e.TextParts++
		default:
			e.Add(part.Text)
		}
	}
	if m.Refusal != "" {
		e.Add(m.Refusal)
	}
	for _, call := range m.ToolCalls {
		e.Tools++
		e.AddDense(call.ID)
		e.AddDense(call.Name)
		e.AddDense(call.Arguments)
	}
	e.AddDense(m.ToolCallID)
	if e.TextParts == before {
		e.TextParts++ // a message without text has a role as well
	}
}
