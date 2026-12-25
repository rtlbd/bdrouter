package inference

import (
	"slices"

	"github.com/rtlbd/bdrouter/apps/core/internal/catalog"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/httpserver"
)

// capability is something that a model has to be able to do. Empty means nothing.
type capability string

const (
	canStream     capability = "streaming"
	canSample     capability = "sampling"
	canCallTools  capability = "tools"
	canBeForced   capability = "forced_tool_choice"
	canJSONObject capability = "json_object"
	canJSONSchema capability = "json_schema"
	canSee        capability = "vision"
	canReason     capability = "reasoning_efforts" // the shape says which one
)

// need is what a field of a request takes: a capability of the model, a shape that a test has shown to
// reach the provider, or both. The model is not known yet when the body is read.
type need struct {
	param      string
	capability capability
	shape      string // of package catalog, or empty
}

// need notes a need once, with the first field that has it.
func (c *chatCall) need(param string, can capability, shape string) {
	if !slices.ContainsFunc(c.needs, func(n need) bool { return n.capability == can && n.shape == shape }) {
		c.needs = append(c.needs, need{param, can, shape})
	}
}

// unmet returns the refusal of the first field that the model or the gateway cannot serve, or nil.
// Nothing is dropped in silence, so there is no other way than to refuse.
func (c *chatCall) unmet(model catalog.Capabilities) *httpserver.APIError {
	for _, n := range c.needs {
		switch {
		case !n.met(model):
			return unsupported(n.param, "This model does not support the field, or not with this value.")
		case n.shape != "" && !catalog.Proven(n.shape, c.stream):
			return unsupported(n.param, "This form of the request is not supported.")
		}
	}
	return nil
}

func (n need) met(model catalog.Capabilities) bool {
	switch n.capability {
	case "":
		return true
	case canStream:
		return model.Streaming
	case canSample:
		return model.Sampling
	case canCallTools:
		return model.Tools
	case canBeForced:
		return model.Tools && model.ForcedToolChoice
	case canJSONObject:
		return model.JSONObject
	case canJSONSchema:
		return model.JSONSchema
	case canSee:
		return model.Vision && model.ImageInputTokens > 0 // the hold rests on the number
	case canReason:
		return slices.ContainsFunc(model.ReasoningEfforts, func(word string) bool { return catalog.ShapeEffort(word) == n.shape })
	default:
		return false
	}
}
