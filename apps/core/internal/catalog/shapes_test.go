package catalog

import (
	"reflect"
	"testing"
)

func TestAShapeIsClosedUntilATestOpensIt(t *testing.T) {
	for _, test := range []struct {
		shape        string
		chat, stream bool
	}{
		{ShapeTools, true, true},
		{ShapeJSONSchema, true, true},
		{ShapeToolChoiceRequired, false, false},
		{ShapeEffort("low"), true, true},
		{ShapeToolChoiceFunction, false, false},
		{ShapeEffort("high"), true, true},
		{ShapeEffort("none"), false, false},
		{ShapeEffort("minimal"), false, false},
		{ShapeEffort("xhigh"), false, false},
		{ShapeEffort("max"), false, false},
		{ShapeEffort("invented"), false, false},
		{"", false, false},
	} {
		if chat, stream := Proven(test.shape, false), Proven(test.shape, true); chat != test.chat || stream != test.stream {
			t.Errorf("%q: %t %t", test.shape, chat, stream)
		}
	}
}

func TestOfferedIsTheFlagAndAnOpenShape(t *testing.T) {
	everything := Capabilities{
		Streaming: true, Sampling: true, Tools: true, ForcedToolChoice: true, JSONObject: true, JSONSchema: true, Vision: true,
		PromptCaching: true, ImageInputTokens: 1000, ReasoningEfforts: []string{"none", "low", "high"},
	}
	want := Capabilities{
		Streaming: true, Sampling: true, Tools: true, JSONObject: true, JSONSchema: true, Vision: true, PromptCaching: true, ImageInputTokens: 1000,
		ReasoningEfforts: []string{"low", "high"},
	}
	// A row that a later contract test opens changes this list.
	if got := everything.Offered(); !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
	if len(everything.ReasoningEfforts) != 3 {
		t.Error("the list of the caller was changed")
	}
	if got := (Capabilities{ImageInputTokens: 1000, ForcedToolChoice: true}).Offered(); !reflect.DeepEqual(got, Capabilities{}) {
		t.Errorf("nothing is offered without its flag: %+v", got)
	}
	if got := (Capabilities{Vision: true}).Offered(); got.Vision {
		t.Error("images without a bound of their tokens")
	}
}
