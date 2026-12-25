package catalog

import "slices"

// The shapes: forms of a request that need a contract test on the pinned gateway before Core forwards
// them, beside the capability of the model. See Proven.
const (
	ShapeTools              = "tools" // with everything that has no row of its own below
	ShapeToolChoiceNone     = "tool_choice.none"
	ShapeToolChoiceRequired = "tool_choice.required"
	ShapeToolChoiceFunction = "tool_choice.function"
	ShapeParallelToolCalls  = "parallel_tool_calls.true"
	ShapeNotStrict          = "tools.strict.false"
	ShapeCallsWithoutText   = "assistant.without_content"
	ShapeToolMessageInParts = "tool.content_parts"
	ShapeRefusal            = "assistant.refusal"

	// Names at the root of the parameters of a tool.
	ShapeSchemaDescription = "parameters.description"
	ShapeSchemaTitle       = "parameters.title"
	ShapeSchemaDefs        = "parameters.$defs"
	ShapeSchemaDefinitions = "parameters.definitions"

	ShapeJSONObject            = "response_format.json_object"
	ShapeJSONSchema            = "response_format.json_schema"
	ShapeJSONSchemaDescription = "response_format.description"

	// The media type of an image, and its detail. A request may use an image when both are open.
	ShapePNG            = "image/png"
	ShapeJPEG           = "image/jpeg"
	ShapeWebP           = "image/webp"
	ShapeGIF            = "image/gif"
	ShapeDetailLow      = "detail.low"
	ShapeDetailHigh     = "detail.high"
	ShapeDetailAuto     = "detail.auto"
	ShapeDetailNotGiven = "detail.absent"
)

// ShapeEffort is the shape of a value of reasoning_effort.
func ShapeEffort(word string) string { return "reasoning_effort." + word }

// proven has the contract test that showed that a shape reaches the provider as Core wrote it and that
// the answer comes back whole, for each of the two wires. An empty name closes the shape there. The
// list in the description of ChatCompletionRequest (api/openapi/inference.yaml) names what is closed.
var proven = map[string]struct{ chat, stream string }{
	ShapeTools:              {chat: "CT-20"}, // the stream waits for CT-30: nobody has seen a call arrive in pieces
	ShapeToolChoiceNone:     {},
	ShapeToolChoiceRequired: {},
	ShapeToolChoiceFunction: {},
	ShapeParallelToolCalls:  {},
	ShapeNotStrict:          {},
	ShapeCallsWithoutText:   {},
	ShapeToolMessageInParts: {},
	ShapeRefusal:            {},

	ShapeSchemaDescription: {},
	ShapeSchemaTitle:       {},
	ShapeSchemaDefs:        {},
	ShapeSchemaDefinitions: {},

	ShapeJSONObject:            {},
	ShapeJSONSchema:            {"CT-20", "CT-20"},
	ShapeJSONSchemaDescription: {},

	ShapePNG:            {"CT-20", "CT-20"},
	ShapeJPEG:           {},
	ShapeWebP:           {},
	ShapeGIF:            {},
	ShapeDetailLow:      {"CT-20", "CT-20"},
	ShapeDetailHigh:     {},
	ShapeDetailAuto:     {},
	ShapeDetailNotGiven: {},

	ShapeEffort("none"):    {},
	ShapeEffort("minimal"): {},
	ShapeEffort("low"):     {"CT-20", "CT-20"},
	ShapeEffort("medium"):  {},
	ShapeEffort("high"):    {},
	ShapeEffort("xhigh"):   {},
	ShapeEffort("max"):     {},
}

// Proven reports whether a request may use a shape, on the wire that it uses. A shape that nobody has
// written down is not proven.
func Proven(shape string, stream bool) bool {
	test := proven[shape]
	if stream {
		return test.stream != ""
	}
	return test.chat != ""
}

// Offered returns what a request can use now: what the model can do and Core forwards, at least without
// streaming. The catalog that customers see shows this.
func (c Capabilities) Offered() Capabilities {
	open := func(shapes ...string) bool {
		return !slices.ContainsFunc(shapes, func(shape string) bool { return !Proven(shape, false) })
	}
	c.Tools = c.Tools && open(ShapeTools)
	c.ForcedToolChoice = c.ForcedToolChoice && c.Tools && open(ShapeToolChoiceRequired, ShapeToolChoiceFunction)
	c.JSONObject = c.JSONObject && open(ShapeJSONObject)
	c.JSONSchema = c.JSONSchema && open(ShapeJSONSchema)
	c.Vision = c.Vision && c.ImageInputTokens > 0 && open(ShapePNG, ShapeDetailLow)
	if !c.Vision {
		c.ImageInputTokens = 0
	}
	var efforts []string // a new list: the old one belongs to the caller
	for _, word := range c.ReasoningEfforts {
		if open(ShapeEffort(word)) {
			efforts = append(efforts, word)
		}
	}
	c.ReasoningEfforts = efforts
	return c
}
