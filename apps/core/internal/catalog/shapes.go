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
	ShapeTools:          {"CT-20", "CT-30"}, // CT-29 showed the request on both wires, CT-30 the calls in a stream
	ShapeToolChoiceNone: {"CT-29", "CT-29"},
	// CT-29: the gateway takes a forced choice away for some names of models and reports nothing. Closed
	// until the owner agrees that such a model never gets the capability (tests/contract/dispositions.json).
	ShapeToolChoiceRequired: {},
	ShapeToolChoiceFunction: {},
	ShapeParallelToolCalls:  {"CT-29", "CT-29"},
	ShapeNotStrict:          {"CT-29", "CT-29"},
	ShapeCallsWithoutText:   {"CT-29", "CT-29"},
	ShapeToolMessageInParts: {"CT-29", "CT-29"},
	ShapeRefusal:            {"CT-29", "CT-29"},

	ShapeSchemaDescription: {"CT-29", "CT-29"},
	ShapeSchemaTitle:       {"CT-29", "CT-29"},
	ShapeSchemaDefs:        {"CT-29", "CT-29"},
	ShapeSchemaDefinitions: {"CT-29", "CT-29"},

	ShapeJSONObject:            {"CT-29", "CT-29"},
	ShapeJSONSchema:            {"CT-20", "CT-20"},
	ShapeJSONSchemaDescription: {"CT-29", "CT-29"},

	ShapePNG:            {"CT-20", "CT-20"},
	ShapeJPEG:           {"CT-29", "CT-29"},
	ShapeWebP:           {"CT-29", "CT-29"},
	ShapeGIF:            {"CT-29", "CT-29"},
	ShapeDetailLow:      {"CT-20", "CT-20"},
	ShapeDetailHigh:     {"CT-29", "CT-29"},
	ShapeDetailAuto:     {"CT-29", "CT-29"},
	ShapeDetailNotGiven: {"CT-29", "CT-29"},

	// CT-29: the gateway replaces the four closed words by others, depending on the provider and on the
	// name of the model, and reports nothing.
	ShapeEffort("none"):    {},
	ShapeEffort("minimal"): {},
	ShapeEffort("low"):     {"CT-20", "CT-20"},
	ShapeEffort("medium"):  {"CT-29", "CT-29"},
	ShapeEffort("high"):    {"CT-29", "CT-29"},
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
