package inference

import (
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/rtlbd/bdrouter/apps/core/internal/aigateway"
	"github.com/rtlbd/bdrouter/apps/core/internal/catalog"
	"github.com/rtlbd/bdrouter/apps/core/internal/pricing"
)

// everything is a model that can do all that Core knows.
var everything = catalog.Capabilities{
	Streaming: true, Sampling: true, Tools: true, ForcedToolChoice: true, JSONObject: true, JSONSchema: true,
	Vision: true, ImageInputTokens: 1000, ReasoningEfforts: []string{"none", "minimal", "low", "medium", "high", "xhigh", "max"},
}

const (
	oneTool  = `"tools":[{"type":"function","function":{"name":"look_up"}}]`
	hi       = `{"role":"user","content":"hi"}`
	oneCall  = `[{"id":"c1","type":"function","function":{"name":"look_up","arguments":"{\"a\":1}"}}]`
	called   = hi + `,{"role":"assistant","content":"I look.","tool_calls":` + oneCall + `}`
	png      = "iVBORw0KGgo="
	theImage = `{"type":"image_url","image_url":{"url":"data:image/png;base64,` + png + `","detail":"low"}}`
)

// chat is a request with these messages and further members.
func chat(messages string, members ...string) string {
	return `{"model":"m","messages":[` + messages + `]` + strings.Join(append([]string{""}, members...), ",") + `}`
}

func toolWith(member string) string {
	return `"tools":[{"type":"function","function":{"name":"look_up",` + member + `}}]`
}

func imageWith(messages string) string {
	return `{"role":"user","content":[{"type":"text","text":"x"},` + messages + `]}`
}

// decision is a row of the table of docs/API_SPECIFICATION.md: a form of a request, what the model has to
// be able to do, and the shapes that have to be proven, each with the field that a refusal names.
type decision struct {
	body   string
	lacks  func(*catalog.Capabilities) // takes the capability away; nil when none is needed
	field  string                      // that a refusal for the capability names
	shapes [][2]string                 // field and shape, in order
}

func decisions() map[string]decision {
	noTools := func(c *catalog.Capabilities) { c.Tools = false }
	notForced := func(c *catalog.Capabilities) { c.ForcedToolChoice = false }
	blind := func(c *catalog.Capabilities) { c.Vision = false }
	noSchema := func(c *catalog.Capabilities) { c.JSONSchema = false }
	tools := [2]string{"tools", catalog.ShapeTools}
	image := func(url, detail string) string {
		return chat(imageWith(`{"type":"image_url","image_url":{"url":"data:` + url + `;base64,` + png + `"` + detail + `}}`))
	}
	const at, function = "messages[0].content[1].image_url.", "tools[0].function"
	const low = `,"detail":"low"`
	rows := map[string]decision{
		"temperature":         {chat(hi, `"temperature":0.5`), func(c *catalog.Capabilities) { c.Sampling = false }, "temperature", nil},
		"top_p":               {chat(hi, `"top_p":0.5`), func(c *catalog.Capabilities) { c.Sampling = false }, "top_p", nil},
		"logit_bias":          {chat(hi, `"logit_bias":{"50256":-100}`), nil, "", nil},
		"modalities":          {chat(hi, `"modalities":["text"]`), nil, "", nil},
		"text format":         {chat(hi, `"response_format":{"type":"text"}`), nil, "", nil},
		"tools":               {chat(hi, oneTool), noTools, "tools", [][2]string{tools}},
		"strict":              {chat(hi, toolWith(`"strict":true`)), noTools, "tools", [][2]string{tools}},
		"not strict":          {chat(hi, toolWith(`"strict":false`)), noTools, "tools", [][2]string{tools, {function + ".strict", catalog.ShapeNotStrict}}},
		"root description":    {chat(hi, toolWith(`"parameters":{"description":"d"}`)), noTools, "tools", [][2]string{tools, {function + ".parameters.description", catalog.ShapeSchemaDescription}}},
		"root title":          {chat(hi, toolWith(`"parameters":{"title":"t"}`)), noTools, "tools", [][2]string{tools, {function + ".parameters.title", catalog.ShapeSchemaTitle}}},
		"root $defs":          {chat(hi, toolWith(`"parameters":{"$defs":{}}`)), noTools, "tools", [][2]string{tools, {function + ".parameters.$defs", catalog.ShapeSchemaDefs}}},
		"root definitions":    {chat(hi, toolWith(`"parameters":{"definitions":{}}`)), noTools, "tools", [][2]string{tools, {function + ".parameters.definitions", catalog.ShapeSchemaDefinitions}}},
		"choice auto":         {chat(hi, oneTool, `"tool_choice":"auto"`), noTools, "tools", [][2]string{tools}},
		"choice none":         {chat(hi, oneTool, `"tool_choice":"none"`), noTools, "tools", [][2]string{tools, {"tool_choice", catalog.ShapeToolChoiceNone}}},
		"choice required":     {chat(hi, oneTool, `"tool_choice":"required"`), notForced, "tool_choice", [][2]string{tools, {"tool_choice", catalog.ShapeToolChoiceRequired}}},
		"choice named":        {chat(hi, oneTool, `"tool_choice":{"type":"function","function":{"name":"look_up"}}`), notForced, "tool_choice", [][2]string{tools, {"tool_choice", catalog.ShapeToolChoiceFunction}}},
		"one call at a time":  {chat(hi, oneTool, `"parallel_tool_calls":false`), noTools, "tools", [][2]string{tools}},
		"parallel calls":      {chat(hi, oneTool, `"parallel_tool_calls":true`), noTools, "tools", [][2]string{tools, {"parallel_tool_calls", catalog.ShapeParallelToolCalls}}},
		"calls with text":     {chat(called), noTools, "messages[1].tool_calls", [][2]string{{"messages[1].tool_calls", catalog.ShapeTools}}},
		"calls without text":  {chat(strings.Replace(called, `"I look."`, "null", 1)), noTools, "messages[1].tool_calls", [][2]string{{"messages[1].tool_calls", catalog.ShapeTools}, {"messages[1].content", catalog.ShapeCallsWithoutText}}},
		"calls, no content":   {chat(strings.Replace(called, `"content":"I look.",`, "", 1)), noTools, "messages[1].tool_calls", [][2]string{{"messages[1].tool_calls", catalog.ShapeTools}, {"messages[1].content", catalog.ShapeCallsWithoutText}}},
		"tool result":         {chat(called + `,{"role":"tool","tool_call_id":"c1","content":"7"}`), noTools, "messages[1].tool_calls", [][2]string{{"messages[1].tool_calls", catalog.ShapeTools}}},
		"tool result, parts":  {chat(called + `,{"role":"tool","tool_call_id":"c1","content":[{"type":"text","text":"7"}]}`), noTools, "messages[1].tool_calls", [][2]string{{"messages[1].tool_calls", catalog.ShapeTools}, {"messages[2].content", catalog.ShapeToolMessageInParts}}},
		"refusal":             {chat(hi + `,{"role":"assistant","content":null,"refusal":"no"},` + hi), nil, "", [][2]string{{"messages[1].refusal", catalog.ShapeRefusal}}},
		"json_object":         {chat(hi, `"response_format":{"type":"json_object"}`), func(c *catalog.Capabilities) { c.JSONObject = false }, "response_format", [][2]string{{"response_format", catalog.ShapeJSONObject}}},
		"json_schema":         {chat(hi, `"response_format":{"type":"json_schema","json_schema":{"name":"a","strict":true,"schema":{}}}`), noSchema, "response_format", [][2]string{{"response_format", catalog.ShapeJSONSchema}}},
		"json_schema, text":   {chat(hi, `"response_format":{"type":"json_schema","json_schema":{"name":"a","description":"d","schema":{}}}`), noSchema, "response_format", [][2]string{{"response_format", catalog.ShapeJSONSchema}, {"response_format.json_schema.description", catalog.ShapeJSONSchemaDescription}}},
		"json_schema, loose":  {chat(hi, `"response_format":{"type":"json_schema","json_schema":{"name":"a","strict":false,"schema":{}}}`), noSchema, "response_format", [][2]string{{"response_format", catalog.ShapeJSONSchema}, {"response_format.json_schema.strict", catalog.ShapeNotStrict}}},
		"png":                 {image("image/png", low), blind, at + "url", [][2]string{{at + "url", catalog.ShapePNG}, {at + "detail", catalog.ShapeDetailLow}}},
		"jpeg":                {image("image/jpeg", low), blind, at + "url", [][2]string{{at + "url", catalog.ShapeJPEG}}},
		"webp":                {image("image/webp", low), blind, at + "url", [][2]string{{at + "url", catalog.ShapeWebP}}},
		"gif":                 {image("image/gif", low), blind, at + "url", [][2]string{{at + "url", catalog.ShapeGIF}}},
		"png, high":           {image("image/png", `,"detail":"high"`), blind, at + "url", [][2]string{{at + "url", catalog.ShapePNG}, {at + "detail", catalog.ShapeDetailHigh}}},
		"png, auto":           {image("image/png", `,"detail":"auto"`), blind, at + "url", [][2]string{{at + "url", catalog.ShapePNG}, {at + "detail", catalog.ShapeDetailAuto}}},
		"png, no detail":      {image("image/png", ""), blind, at + "url", [][2]string{{at + "url", catalog.ShapePNG}, {at + "detail", catalog.ShapeDetailNotGiven}}},
		"size of image known": {image("image/png", low), func(c *catalog.Capabilities) { c.ImageInputTokens = 0 }, at + "url", [][2]string{{at + "url", catalog.ShapePNG}, {at + "detail", catalog.ShapeDetailLow}}},
	}
	for _, word := range everything.ReasoningEfforts {
		rows["effort "+word] = decision{
			chat(hi, `"reasoning_effort":"`+word+`"`),
			func(c *catalog.Capabilities) {
				c.ReasoningEfforts = slices.DeleteFunc(slices.Clone(c.ReasoningEfforts), func(w string) bool { return w == word })
			},
			"reasoning_effort", [][2]string{{"reasoning_effort", catalog.ShapeEffort(word)}},
		}
	}
	return rows
}

// Each row is refused without its capability, and with it as long as no test has opened its shape, on each
// wire of its own. Opening a row in catalog/shapes.go changes nothing here.
func TestDecisions(t *testing.T) {
	open := 0
	for name, row := range decisions() {
		for _, stream := range []bool{false, true} {
			body := row.body
			if stream {
				body = strings.Replace(body, `{`, `{"stream":true,`, 1)
			}
			call, problem := parseChat([]byte(body), manyMessages)
			if problem != nil {
				t.Errorf("%s: %+v", name, problem)
				continue
			}
			want := ""
			for _, s := range row.shapes {
				if want == "" && !catalog.Proven(s[1], stream) {
					want = s[0]
				}
			}
			if want == "" {
				open++
			}
			expect := func(when string, model catalog.Capabilities, want string) {
				t.Helper()
				got, problem := "", call.unmet(model)
				if problem != nil {
					got = problem.Param
					if problem.Status != 400 || problem.Code != "unsupported_parameter" {
						t.Errorf("%s, stream %t, %s: %+v", name, stream, when, problem)
					}
				}
				if got != want || (problem == nil) != (want == "") {
					t.Errorf("%s, stream %t, %s: refused %q, want %q", name, stream, when, got, want)
				}
			}
			expect("able", everything, want)
			if row.lacks != nil {
				less := everything
				row.lacks(&less)
				if row.field == "tool_choice" && want == "tools" { // the choice comes after the tools
					expect("not able", less, "tools")
				} else {
					expect("not able", less, row.field)
				}
			}
			if stream {
				mute := everything
				mute.Streaming = false
				expect("not able to stream", mute, "stream")
			}
		}
	}
	if open < 20 {
		t.Errorf("only %d forms are open", open)
	}
	// The forms that no contract test has opened, so that a mistake in the list of shapes shows here too.
	closed := []string{"choice named", "choice required", "effort max", "effort minimal", "effort none", "effort xhigh"}
	for name, row := range decisions() {
		for _, stream := range []bool{false, true} {
			call, _ := parseChat([]byte(row.body), manyMessages)
			call.stream = stream
			if refused := call.unmet(everything) != nil; refused != slices.Contains(closed, name) {
				t.Errorf("%s, stream %t: refused %t", name, stream, refused)
			}
		}
	}
	if (need{"x", "no such capability", ""}).met(everything) {
		t.Error("a capability that nobody knows is met")
	}
}

// The gateway writes the numbers of parameters again after reading them as float64 (CT-29).
func TestNumbersOfParameters(t *testing.T) {
	for number, passes := range map[string]bool{
		"0": true, "-0.0": true, "0e999": true, "1.0": true, "1e2": true, "0.1": true, "-2.50": true, "9007199254740992": true, "1e22": true,
		"1.7976931348623157e308": true, "5e-324": true, "100000000000000000000000": true, "0.30000000000000004": true,
		"9007199254740993": false, "12345678901234567890": false, "0.1000000000000000000001": false, "1e400": false, "1e-400": false,
		"1e99999999999999999999": false, "1e-99999999999999999999": false,
	} {
		_, problem := parseChat([]byte(chat(hi, toolWith(`"parameters":{"properties":{"a":{"enum":["x",{"b":`+number+`}]}}}`))), manyMessages)
		if (problem == nil) != passes || problem != nil && (problem.Code != "unsupported_parameter" || problem.Param != "tools[0].function.parameters.properties") {
			t.Errorf("%s: %+v", number, problem)
		}
	}
}

// parametersWith returns the parameters of a tool as Core sends them, for an enum of this value.
func parametersWith(t *testing.T, enum string) string {
	t.Helper()
	call, problem := parseChat([]byte(chat(hi, toolWith(`"parameters":{"properties":{"n":{"enum":`+enum+`}}}`))), manyMessages)
	if problem != nil {
		t.Fatalf("%+v", problem)
	}
	return string(call.upstream.Tools[0].Parameters)
}

// Core writes the numbers of parameters as the gateway does (CT-29), and changes nothing else.
func TestTheFormOfNumbersInParameters(t *testing.T) {
	for _, test := range [][2]string{
		{`[1e20,9E+20,1e21,1e-6,1e-7,1e300]`, `[100000000000000000000,900000000000000000000,1e+21,0.000001,1e-7,1e+300]`},
		{`[0,-0.0,1.0,1.50,-2.50,1e2,100000000000000000000000]`, `[0,0,1,1.5,-2.5,100,1e+23]`},
		{`["1e20","\u00e9<b>",{"z":1e2,"a":[1.0]}]`, `["1e20","\u00e9<b>",{"z":100,"a":[1]}]`},
	} {
		if got, want := parametersWith(t, test[0]), `{"type":"object","properties":{"n":{"enum":`+test[1]+`}}}`; got != want {
			t.Errorf("got  %s\nwant %s", got, want)
		}
	}
}

// The gateway reads the parameters into float64 and writes them again, so 9e20 arrives with 21 digits. The
// hold covers one token for each byte that arrives.
func TestTheHoldCoversTheNumbersThatTheGatewayWrites(t *testing.T) {
	const count = 20_000
	call, problem := parseChat([]byte(chat(hi, toolWith(`"parameters":{"properties":{"n":{"enum":`+list("9e20", count)+`}}}`))), manyMessages)
	if problem != nil {
		t.Fatalf("%+v", problem)
	}
	var tree any
	if err := json.Unmarshal(call.upstream.Tools[0].Parameters, &tree); err != nil {
		t.Fatal(err)
	}
	arrives := int64(len(dump(tree)))
	if arrives < 22*count {
		t.Fatalf("only %d bytes arrive", arrives)
	}
	one := pricing.Rates{Input: decimal.NewFromInt(1), Output: decimal.NewFromInt(1)}
	versions := pricing.Versions{Provider: one, List: one, FXRate: decimal.NewFromInt(125)}
	quote, err := versions.Quote(call.estimate, 16, 0)
	if err != nil {
		t.Fatal(err)
	}
	charge, err := versions.Charge(aigateway.Usage{InputTokens: arrives, OutputTokens: 16, TotalTokens: arrives + 16})
	if err != nil {
		t.Fatal(err)
	}
	if charge.Micros > quote.HoldMicros {
		t.Errorf("%d tokens are counted and %d bytes arrive: the charge of %d is above the hold of %d", call.estimate.Tokens(), arrives, charge.Micros, quote.HoldMicros)
	}
}

// The schema of an answer arrives as it was written (CT-29). The gateway refuses only a number that no
// float64 can hold, and Core does so before it: the customer has to hear about it, and no hold is needed.
func TestNumbersInTheSchemaOfAnAnswer(t *testing.T) {
	for number, passes := range map[string]bool{
		"1.0": true, "1e2": true, "12345678901234567890": true, "0.1000000000000000000001": true, "1e308": true, "1e-400": true,
		"1e309": false, "-1e400": false, "1e99999999999999999999": false,
	} {
		schema := `{"properties":{"n":{"type":"number","maximum":` + number + `}}}`
		call, problem := parseChat([]byte(chat(hi, `"response_format":{"type":"json_schema","json_schema":{"name":"a","schema":`+schema+`}}`)), manyMessages)
		switch {
		case passes && problem != nil:
			t.Errorf("%s: %+v", number, problem)
		case passes && string(call.upstream.ResponseFormat.Schema) != schema:
			t.Errorf("%s: sent as %s", number, call.upstream.ResponseFormat.Schema)
		case !passes && (problem == nil || problem.Status != 400 || problem.Code != "invalid_request" || problem.Param != "response_format.json_schema.schema"):
			t.Errorf("%s: %+v", number, problem)
		}
	}
}

func TestParseTools(t *testing.T) {
	const schema = `{ "$schema": "https://example.invalid/s", "properties": {"b": {"enum": [1.0, 2e3]}, "a": {"$ref": "#/x", "type": ["string", "null"]}, "$ref": {}},
		"$id": "x", "required": ["b"], "additionalProperties": false, "type": "object" }`
	const compact = `{"properties":{"b":{"enum":[1,2000]},"a":{"$ref":"#/x","type":["string","null"]},"$ref":{}},"required":["b"],"additionalProperties":false,"type":"object"}`
	got, problem := parseChat([]byte(chat(called+`,{"role":"tool","tool_call_id":"c1","content":"[1,2]"},{"role":"user","content":[{"type":"text","text":"abc"},`+theImage+`]}`,
		`"tools":[{"type":"function","function":{"name":"look_up","description":"আমি","strict":true,"parameters":`+schema+`}},{"type":"function","function":{"name":"b","parameters":null}}]`,
		`"tool_choice":{"type":"function","function":{"name":"b"}}`, `"parallel_tool_calls":false`, `"reasoning_effort":"low"`, `"logit_bias":{"5":-1,"6":100}`,
		`"response_format":{"type":"json_schema","json_schema":{"name":"n","description":"dd","strict":true,"schema":{ "anyOf" : [ {} ] , "$schema":"s"}}}`)), manyMessages)
	if problem != nil {
		t.Fatalf("%+v", problem)
	}
	const format = `{"anyOf":[{}],"$schema":"s"}`
	want := aigateway.ChatRequest{
		Messages: []aigateway.Message{
			{Role: "user", Parts: aigateway.Text("hi")},
			{Role: "assistant", Parts: aigateway.Text("I look."), ToolCalls: []aigateway.ToolCall{{ID: "c1", Name: "look_up", Arguments: `{"a":1}`}}},
			{Role: "tool", Parts: aigateway.Text("[1,2]"), ToolCallID: "c1"},
			{Role: "user", Parts: []aigateway.Part{{Text: "abc"}, {Image: &aigateway.Image{MediaType: "image/png", Base64: png, Detail: "low"}}}},
		},
		Tools: []aigateway.Tool{
			{Name: "look_up", Description: "আমি", Strict: ptr(true), Parameters: []byte(compact)},
			{Name: "b", Parameters: []byte(`{"type":"object","properties":{}}`)},
		},
		ToolChoice: &aigateway.ToolChoice{Mode: "function", Name: "b"}, ParallelToolCalls: ptr(false), ReasoningEffort: "low",
		LogitBias:      map[string]int64{"5": -1, "6": 100},
		ResponseFormat: &aigateway.ResponseFormat{Type: "json_schema", Name: "n", Description: "dd", Strict: ptr(true), Schema: []byte(format)},
	}
	if !reflect.DeepEqual(got.upstream, want) {
		t.Errorf("got  %s\nwant %s", dump(got.upstream), dump(want))
	}
	dense := len("look_up"+"আমি"+compact) + len("b"+`{"type":"object","properties":{}}`) + len("b") + // definitions and the choice
		len("c1"+"look_up"+`{"a":1}`) + len("c1"+"[1,2]") + len("n"+"dd"+format)
	if want := (pricing.InputEstimate{ASCIIBytes: 2 + 7 + 3, TextParts: 4, DenseBytes: int64(dense), Tools: 3, Instructions: 1, Images: 1}); got.estimate != want {
		t.Errorf("got  %+v\nwant %+v", got.estimate, want)
	}
}

func dump(v any) string {
	text, _ := json.Marshal(v)
	return string(text)
}

// The forms of messages that no text accompanies count as messages all the same.
func TestMessagesWithoutTextCount(t *testing.T) {
	for name, test := range map[string]struct {
		message string
		want    pricing.InputEstimate
	}{
		"only an image": {`{"role":"user","content":[` + theImage + `]}`, pricing.InputEstimate{ASCIIBytes: 2, TextParts: 2, Images: 1}},
		"only calls":    {`{"role":"assistant","tool_calls":` + oneCall + `}`, pricing.InputEstimate{ASCIIBytes: 2, TextParts: 2, Tools: 1, DenseBytes: 2 + 7 + 7}},
		"only refusal":  {`{"role":"assistant","refusal":"no"}`, pricing.InputEstimate{ASCIIBytes: 4, TextParts: 2}},
	} {
		if call, problem := parseChat([]byte(chat(hi+","+test.message)), manyMessages); problem != nil || call.estimate != test.want {
			t.Errorf("%s: %+v, %+v", name, call.estimate, problem)
		}
	}
	call, problem := parseChat([]byte(chat(hi, `"response_format":{"type":"json_object"}`)), manyMessages)
	if problem != nil || call.estimate != (pricing.InputEstimate{ASCIIBytes: 2, TextParts: 1, Instructions: 1}) ||
		!reflect.DeepEqual(call.upstream.ResponseFormat, &aigateway.ResponseFormat{Type: "json_object"}) {
		t.Errorf("json_object: %+v, %+v", call, problem)
	}
	call, problem = parseChat([]byte(chat(hi, `"response_format":{"type":"text"},"modalities":["text"],"logit_bias":{}`)), manyMessages)
	if problem != nil || call.needs != nil || !reflect.DeepEqual(call.upstream, aigateway.ChatRequest{Messages: call.upstream.Messages}) {
		t.Errorf("what says nothing was forwarded: %+v, %+v", call, problem)
	}
}

// In a schema, a letter that is not ASCII counts at least as much as in a message.
func TestDenseTextIsNoCheaperThanText(t *testing.T) {
	const text = "আমি তোমাকে ভালোবাসি 12345"
	var plain, dense pricing.InputEstimate
	plain.Add(text)
	plain.TextParts = 0
	dense.AddDense(text)
	if dense.Tokens() < plain.Tokens() {
		t.Errorf("%d tokens in a schema, %d in a message", dense.Tokens(), plain.Tokens())
	}
}

func TestParseToolsRefuses(t *testing.T) {
	const invalid, unsupported = "invalid_request", "unsupported_parameter"
	deep := func(levels int) string { // with the root
		return strings.Repeat(`{"properties":`, levels-1) + "{}" + strings.Repeat("}", levels-1)
	}
	parameters := func(schema string) string { return chat(hi, toolWith(`"parameters":`+schema)) }
	format := func(member string) string { return chat(hi, `"response_format":`+member) }
	schema := func(schema string) string {
		return format(`{"type":"json_schema","json_schema":{"name":"a","schema":` + schema + `}}`)
	}
	image := func(url string) string {
		return chat(imageWith(`{"type":"image_url","image_url":{"url":"` + url + `"}}`))
	}
	const root, atURL = "tools[0].function.parameters", "messages[0].content[1].image_url.url"
	answered := func(member string) string { return chat(called + `,{"role":"tool",` + member + `}`) }
	call := func(member string) string {
		return chat(`{"role":"assistant","content":"x","tool_calls":[{` + member + `}]}`)
	}
	for _, test := range []struct{ body, code, param string }{
		{chat(hi, `"tools":[]`), invalid, "tools"},
		{chat(hi, `"tools":{}`), invalid, "tools"},
		{chat(hi, `"tools":[null]`), invalid, "tools[0].type"},
		{chat(hi, `"tools":[{"type":"web_search"}]`), unsupported, "tools[0].type"},
		{chat(hi, `"tools":[{"type":"custom","custom":{}}]`), unsupported, "tools[0].custom"},
		{chat(hi, `"tools":[{"type":"function"}]`), invalid, "tools[0].function"},
		{chat(hi, `"tools":[{"type":"function","function":{}}]`), invalid, "tools[0].function.name"},
		{chat(hi, `"tools":[{"type":"function","function":{"name":"a b"}}]`), invalid, "tools[0].function.name"},
		{chat(hi, `"tools":[{"type":"function","function":{"name":"`+strings.Repeat("a", 65)+`"}}]`), invalid, "tools[0].function.name"},
		{chat(hi, `"tools":[{"type":"function","function":{"name":"a\n"}}]`), invalid, "tools[0].function.name"},
		{chat(hi, `"tools":[{"type":"function","function":{"name":"a"}},{"type":"function","function":{"name":"a"}}]`), invalid, "tools[1].function.name"},
		{chat(hi, toolWith(`"cache_control":{}`)), unsupported, "tools[0].function.cache_control"},
		{chat(hi, toolWith(`"description":"`+strings.Repeat("আ", maxDescription+1)+`"`)), invalid, "tools[0].function.description"},
		{chat(hi, toolWith(`"strict":"yes"`)), invalid, "tools[0].function.strict"},
		{chat(hi, `"tools":`+list(`{"type":"function","function":{"name":"a"}}`, maxTools+1)), invalid, "tools"},

		{parameters(`[]`), invalid, root},
		{parameters(`true`), invalid, root},
		{parameters(`{"anyOf":[]}`), unsupported, root + ".anyOf"},
		{parameters(`{"$ref":"#/a"}`), unsupported, root + ".$ref"},
		{parameters(`{"enum":[]}`), unsupported, root + ".enum"},
		{parameters(`{"` + strings.Repeat("x", 300) + `":1}`), unsupported, ""},
		{parameters(`{"type":"array"}`), invalid, root + ".type"},
		{parameters(`{"type":["object","null"]}`), invalid, root + ".type"},
		{parameters(`{"properties":[]}`), invalid, root + ".properties"},
		{parameters(`{"properties":null}`), invalid, root + ".properties"},
		{parameters(`{"required":"a"}`), invalid, root + ".required"},
		{parameters(`{"required":["a",1]}`), invalid, root + ".required"},
		{parameters(`{"additionalProperties":1}`), invalid, root + ".additionalProperties"},
		{parameters(`{"title":1}`), invalid, root + ".title"},
		{parameters(`{"description":{}}`), invalid, root + ".description"},
		{parameters(`{"$defs":[]}`), invalid, root + ".$defs"},
		{parameters(`{"definitions":[]}`), invalid, root + ".definitions"},
		{parameters(`{"properties":{"a":{"$ref":"https://example.invalid/s"}}}`), unsupported, root},
		{parameters(`{"properties":{"a":{"\u0024ref":"other.json#/a"}}}`), unsupported, root},
		{parameters(`{"properties":{"a":{"anyOf":[{"type":"null"},{"$ref":""}]}}}`), unsupported, root},
		{parameters(`{"properties":{"a":1,"a":2}}`), invalid, root + ".properties.a"},
		{parameters(deep(maxLevels + 1)), invalid, root},
		{parameters(`{"properties":` + names(maxNames+1) + `}`), invalid, ""},

		{chat(hi, `"tool_choice":"auto"`), invalid, "tool_choice"},
		{chat(hi, `"parallel_tool_calls":false`), invalid, "parallel_tool_calls"},
		{chat(hi, oneTool, `"tool_choice":""`), invalid, "tool_choice"},
		{chat(hi, oneTool, `"tool_choice":"function"`), invalid, "tool_choice"},
		{chat(hi, oneTool, `"tool_choice":7`), invalid, "tool_choice"},
		{chat(hi, oneTool, `"tool_choice":{}`), invalid, "tool_choice.type"},
		{chat(hi, oneTool, `"tool_choice":{"type":"function"}`), invalid, "tool_choice.function.name"},
		{chat(hi, oneTool, `"tool_choice":{"type":"function","name":"look_up"}`), unsupported, "tool_choice.name"},
		{chat(hi, oneTool, `"tool_choice":{"type":"function","function":{"name":"other"}}`), invalid, "tool_choice.function.name"},

		{format(`{}`), invalid, "response_format.type"},
		{format(`{"type":"yaml"}`), invalid, "response_format.type"},
		{format(`{"type":"text","json_schema":{}}`), invalid, "response_format.json_schema"},
		{format(`{"type":"json_schema"}`), invalid, "response_format.json_schema"},
		{format(`{"type":"json_schema","schema":{}}`), unsupported, "response_format.schema"},
		{format(`{"type":"json_schema","json_schema":{"name":"","schema":{}}}`), invalid, "response_format.json_schema.name"},
		{format(`{"type":"json_schema","json_schema":{"name":"a"}}`), invalid, "response_format.json_schema.schema"},
		{format(`{"type":"json_schema","json_schema":{"name":"a","schema":{},"description":"` + strings.Repeat("x", maxDescription+1) + `"}}`), invalid, "response_format.json_schema.description"},
		{schema(`null`), invalid, "response_format.json_schema.schema"},
		{schema(`{"items":{"$ref":"http://example.invalid"}}`), unsupported, "response_format.json_schema.schema"},
		{schema(deep(maxLevels + 1)), invalid, "response_format.json_schema.schema"},

		{chat(hi, `"reasoning_effort":"ultra"`), invalid, "reasoning_effort"},
		{chat(hi, `"reasoning_effort":""`), invalid, "reasoning_effort"},
		{chat(hi, `"modalities":[]`), unsupported, "modalities"},
		{chat(hi, `"modalities":["audio"]`), unsupported, "modalities"},
		{chat(hi, `"modalities":["text","text"]`), unsupported, "modalities"},
		{chat(hi, `"modalities":"text"`), invalid, "modalities"},
		{chat(hi, `"logit_bias":{"a":1}`), invalid, "logit_bias"},
		{chat(hi, `"logit_bias":{"":1}`), invalid, "logit_bias"},
		{chat(hi, `"logit_bias":{"-1":1}`), invalid, "logit_bias"},
		{chat(hi, `"logit_bias":{"1":101}`), invalid, "logit_bias"},
		{chat(hi, `"logit_bias":{"1":-101}`), invalid, "logit_bias"},
		{chat(hi, `"logit_bias":{"1":null}`), invalid, "logit_bias"},
		{chat(hi, `"logit_bias":{"1":0.5}`), invalid, "logit_bias[1]"},
		{chat(hi, `"logit_bias":`+names(maxNames+1)), invalid, ""},

		{image("https://example.invalid/a.png"), unsupported, atURL},
		{image("file:///etc/passwd"), unsupported, atURL},
		{image("data:image/png,abcd"), unsupported, atURL},
		{image("DATA:image/png;base64," + png), unsupported, atURL},
		{image("data:image/svg+xml;base64," + png), unsupported, atURL},
		{image("data:image/png;charset=x;base64," + png), unsupported, atURL},
		{image("data:image/png;base64,"), invalid, atURL},
		{image("data:image/png;base64,abc"), invalid, atURL},
		{image("data:image/png;base64,ab c"), invalid, atURL},
		{image("data:image/png;base64,a==="), invalid, atURL},
		{image("data:image/png;base64,ab=="), "", ""},
		{image("data:image/png;base64," + png + "\u0022 onload"), "invalid_request", ""},
		{chat(imageWith(strings.Replace(theImage, "low", "original", 1))), invalid, "messages[0].content[1].image_url.detail"},
		{chat(imageWith(`{"type":"image_url","image_url":{"detail":"low"}}`)), invalid, "messages[0].content"},
		{chat(imageWith(`{"type":"image_url","text":"x","image_url":{"url":"data:image/png;base64,` + png + `"}}`)), invalid, "messages[0].content"},
		{chat(imageWith(`{"type":"file","file":{"file_id":"x"}}`)), unsupported, "messages[0].content[1].file"},
		{chat(`{"role":"user","content":` + list(theImage, maxImages) + `},{"role":"user","content":[` + theImage + `]}`), invalid, "messages"},
		{chat(`{"role":"system","content":[` + theImage + `]}`), unsupported, "messages[0].content[0]"},
		{chat(`{"role":"assistant","content":[` + theImage + `]}`), unsupported, "messages[0].content[0]"},
		{answered(`"tool_call_id":"c1","content":[` + theImage + `]`), unsupported, "messages[2].content[0]"},

		{answered(`"tool_call_id":"c2","content":"x"`), invalid, "messages[2].tool_call_id"},
		{answered(`"tool_call_id":"c1"`), invalid, "messages[2].content"},
		{answered(`"tool_call_id":"c1","content":[]`), invalid, "messages[2].content"},
		{chat(`{"role":"tool","tool_call_id":"c1","content":"x"},` + called), invalid, "messages[0].tool_call_id"},
		{chat(`{"role":"user","content":"x","tool_call_id":"c1"}`), unsupported, "messages[0].tool_call_id"},
		{chat(`{"role":"user","content":"x","tool_calls":[]}`), unsupported, "messages[0].tool_calls"},
		{chat(`{"role":"system","content":"x","refusal":"no"}`), unsupported, "messages[0].refusal"},
		{chat(`{"role":"function","name":"x","content":"x"}`), unsupported, "messages[0].name"},
		{chat(`{"role":"assistant"}`), invalid, "messages[0].content"},
		{chat(`{"role":"assistant","refusal":""}`), invalid, "messages[0].content"},
		{chat(`{"role":"assistant","content":"x","tool_calls":[]}`), invalid, "messages[0].tool_calls"},
		{chat(`{"role":"assistant","content":[],"tool_calls":` + oneCall + `}`), invalid, "messages[0].content"},
		{chat(`{"role":"assistant","content":"x","tool_calls":` + list(strings.Trim(oneCall, "[]"), maxCalls+1) + `}`), invalid, "messages"},
		{call(``), invalid, "messages[0].tool_calls[0].id"},
		{call(`"id":"` + strings.Repeat("x", 65) + `"`), invalid, "messages[0].tool_calls[0].id"},
		{call(`"id":"আ"`), invalid, "messages[0].tool_calls[0].id"},
		{call(`"id":"a"`), invalid, "messages[0].tool_calls[0].type"},
		{call(`"id":"a","type":"custom"`), unsupported, "messages[0].tool_calls[0].type"},
		{call(`"id":"a","type":"function"`), invalid, "messages[0].tool_calls[0].function.name"},
		{call(`"id":"a","type":"function","function":{"name":"a"}`), invalid, "messages[0].tool_calls[0].function.arguments"},
		{call(`"id":"a","type":"function","function":{"name":"a","arguments":{}}`), invalid, "messages[0].tool_calls[0].function.arguments"},
		{call(`"id":"a","type":"function","index":0,"function":{"name":"a","arguments":""}`), unsupported, "messages[0].tool_calls[0].index"},
	} {
		_, problem := parseChat([]byte(test.body), manyMessages)
		switch {
		case problem == nil && test.code != "":
			t.Errorf("%.200s: accepted", test.body)
		case problem != nil && (problem.Status != 400 || problem.Code != test.code || problem.Param != test.param):
			t.Errorf("%.200s: got %d %s %q, want %s %q", test.body, problem.Status, problem.Code, problem.Param, test.code, test.param)
		}
	}
	for name, body := range map[string]string{
		"as many tools as allowed":   chat(hi, `"tools":[`+strings.TrimSuffix(manyTools(maxTools), ",")+`]`),
		"as many levels as allowed":  parameters(deep(maxLevels)),
		"as many calls as allowed":   chat(`{"role":"assistant","content":"x","tool_calls":` + list(strings.Trim(oneCall, "[]"), maxCalls) + `}`),
		"as many images as allowed":  chat(`{"role":"user","content":` + list(theImage, maxImages) + `}`),
		"as long a text as allowed":  chat(hi, toolWith(`"description":"`+strings.Repeat("আ", maxDescription)+`"`)),
		"arguments that are no JSON": call(`"id":"a b","type":"function","function":{"name":"a","arguments":"{\"a\":"}`),
	} {
		if _, problem := parseChat([]byte(body), manyMessages); problem != nil {
			t.Errorf("%s: %+v", name, problem)
		}
	}
}

func manyTools(n int) string {
	var text strings.Builder
	for i := range n {
		fmt.Fprintf(&text, `{"type":"function","function":{"name":"f%d"}},`, i)
	}
	return text.String()
}

func TestErrorsDoNotQuoteTools(t *testing.T) {
	const marker = "private-text!"
	for _, body := range []string{
		chat(hi, `"tools":[{"type":"function","function":{"name":"`+marker+`"}}]`),
		chat(hi, `"tools":[{"type":"`+marker+`"}]`),
		chat(hi, oneTool, `"tool_choice":"`+marker+`"`),
		chat(hi, toolWith(`"parameters":{"properties":{"a":{"$ref":"`+marker+`"}}}`)),
		chat(hi, `"reasoning_effort":"`+marker+`"`),
		chat(hi, `"logit_bias":{"`+marker+`":1}`),
		chat(imageWith(`{"type":"image_url","image_url":{"url":"` + marker + `"}}`)),
		chat(`{"role":"tool","tool_call_id":"` + marker + `","content":"x"}`),
	} {
		_, problem := parseChat([]byte(body), manyMessages)
		if problem == nil || strings.Contains(problem.Message+problem.Param, marker) {
			t.Errorf("%s: got %+v", body, problem)
		}
	}
}

// What Core answers, a customer can send back with the next request.
func TestAnswersAreAccepted(t *testing.T) {
	call := []aigateway.ToolCall{{ID: "c1", Name: "look_up", Arguments: `{"a":`}, {ID: "c2", Name: "b"}}
	for name, response := range map[string]aigateway.ChatResponse{
		"text":               {Content: ptr("hello")},
		"empty text":         {Content: ptr("")},
		"text with an empty": {Content: ptr("hello"), Refusal: ptr("")},
		"refusal":            {Refusal: ptr("no")},
		"calls":              {ToolCalls: call},
		"text and calls":     {Content: ptr("I look."), ToolCalls: call},
	} {
		answer := encodeChat(uuid.Nil, "m", time.Now(), response, nil)
		message := dump(answer.Choices[0].Message)
		got, problem := parseChat([]byte(chat(hi+","+message)), manyMessages)
		if problem != nil {
			t.Errorf("%s: %s: %+v", name, message, problem)
			continue
		}
		sent := got.upstream.Messages[1]
		if !reflect.DeepEqual(sent.ToolCalls, response.ToolCalls) || response.Refusal != nil && sent.Refusal != *response.Refusal {
			t.Errorf("%s: got %+v", name, sent)
		}
	}
}

// The stated exception: some models write calls that no request may have. The next request is refused.
func TestCallsThatCannotBeSentBack(t *testing.T) {
	const call = "messages[1].tool_calls[0]"
	for name, test := range map[string]struct {
		call  aigateway.ToolCall
		param string
	}{
		"no id":                 {aigateway.ToolCall{Name: "look_up", Arguments: "{}"}, call + ".id"},
		"a long id":             {aigateway.ToolCall{ID: strings.Repeat("c", 65), Name: "look_up", Arguments: "{}"}, call + ".id"},
		"an id outside ASCII":   {aigateway.ToolCall{ID: "আ", Name: "look_up", Arguments: "{}"}, call + ".id"},
		"no name of a function": {aigateway.ToolCall{ID: "c1", Name: "look.up", Arguments: "{}"}, call + ".function.name"},
	} {
		answer := encodeChat(uuid.Nil, "m", time.Now(), aigateway.ChatResponse{ToolCalls: []aigateway.ToolCall{test.call}}, nil)
		_, problem := parseChat([]byte(chat(hi+","+dump(answer.Choices[0].Message))), manyMessages)
		if problem == nil || problem.Status != 400 || problem.Code != "invalid_request" || problem.Param != test.param {
			t.Errorf("%s: %+v", name, problem)
		}
	}
}

func TestToolCallsInAnswers(t *testing.T) {
	answer := encodeChat(uuid.Nil, "m", time.Now(), aigateway.ChatResponse{
		FinishReason: "tool_calls", ToolCalls: []aigateway.ToolCall{{ID: "c1", Name: "f", Arguments: "{}"}, {ID: "c2", Name: "g"}},
	}, nil)
	if got, want := dump(answer.Choices[0]), `{"index":0,"message":{"role":"assistant","content":null,"tool_calls":[`+
		`{"id":"c1","type":"function","function":{"name":"f","arguments":"{}"}},{"id":"c2","type":"function","function":{"name":"g","arguments":""}}]},`+
		`"finish_reason":"tool_calls"}`; got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	events := newChunks(uuid.Nil, "m", time.Now())
	for _, test := range []struct {
		delta aigateway.Delta
		want  string
	}{
		{aigateway.Delta{ToolCalls: []aigateway.ToolCallDelta{{Index: 1, ID: "c1", Name: "f"}}},
			`{"role":"assistant","tool_calls":[{"index":1,"id":"c1","type":"function","function":{"name":"f","arguments":""}}]}`},
		{aigateway.Delta{ToolCalls: []aigateway.ToolCallDelta{{Index: 1, Arguments: `{"a`}, {Index: 0, Arguments: "x"}}},
			`{"tool_calls":[{"index":1,"function":{"arguments":"{\"a"}},{"index":0,"function":{"arguments":"x"}}]}`},
	} {
		if got := dump(events.delta(test.delta).Choices[0].Delta); got != test.want {
			t.Errorf("got  %s\nwant %s", got, test.want)
		}
	}
}

func TestReceivedCallsCountAsOutput(t *testing.T) {
	a := admitted{upstream: aigateway.ChatRequest{MaxOutputTokens: 1000}}
	var got progress
	got.receive("abc", "")
	got.receiveCall("look_up", `{"a`)
	got.receiveCall("", `":1}`)
	if tokens := got.outputEstimate(a); tokens != 1+8+7+7 {
		t.Errorf("got %d tokens", tokens)
	}
	got.receiveCall("", strings.Repeat("1", 5000))
	if tokens := got.outputEstimate(a); tokens != 1000 {
		t.Errorf("got %d tokens above the cap", tokens)
	}
}

// The contract and the code have the same fields.
func TestTheContractHasTheFieldsOfARequest(t *testing.T) {
	document, err := os.ReadFile("../../api/openapi/inference.yaml")
	if err != nil {
		t.Fatal(err)
	}
	_, schema, _ := strings.Cut(string(document), "\n    ChatCompletionRequest:\n")
	schema, _, _ = strings.Cut(schema, "\n    ChatMessage:\n")
	_, schema, _ = strings.Cut(schema, "\n      properties:\n")
	var documented []string
	for _, match := range regexp.MustCompile(`(?m)^        ([a-z_]+):$`).FindAllStringSubmatch(schema, -1) {
		documented = append(documented, match[1])
	}
	var accepted []string
	for field := range reflect.TypeFor[chatBody]().Fields() {
		accepted = append(accepted, field.Tag.Get("json"))
	}
	slices.Sort(documented)
	slices.Sort(accepted)
	if !slices.Equal(documented, accepted) {
		t.Errorf("documented %q\naccepted   %q", documented, accepted)
	}
}
