//go:build contract

package contract

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/rtlbd/bdrouter/tests/contract/harness"
	mockupstream "github.com/rtlbd/bdrouter/tests/mock-upstream"
)

// The tests of this group decide which shapes of apps/core/internal/catalog/shapes.go may be open.

// gProviders are the two kinds of provider. Bifrost treats a provider that it knows by its name, here
// "openai", differently from a custom one.
var gProviders = map[string]string{"custom_provider": harness.ChatModel, "built_in_provider": "openai/gpt-4o"}

// gSchema is a schema as customers write them. The keys are not in the order of the alphabet.
const gSchema = `{"type":"object","properties":{` +
	`"zone":{"type":"string","description":"Where to look: <b> & \"c\" বাংলা","enum":["north","east"],"maxLength":40},` +
	`"filters":{"type":"array","minItems":1,"items":{"type":"object","properties":{` +
	`"year":{"type":["integer","null"],"minimum":0,"default":null},` +
	`"by":{"anyOf":[{"type":"string","pattern":"^a+$"},{"type":"number","multipleOf":0.5},{"$ref":"#/properties/zone"}]}},` +
	`"required":["year","by"],"additionalProperties":false}}},` +
	`"required":["zone","filters"],"additionalProperties":false}`

const gObjectSchema = `{"type":"object","properties":{"b":{"type":"string"},"a":{"type":"string"}},"required":["b"],"additionalProperties":false}`

// gTool is a tool with these parameters and further fields of the function.
func gTool(name, parameters string, more object) object {
	return object{"type": "function", "function": bWith(object{"name": name, "parameters": json.RawMessage(parameters)}, more)}
}

func gTools(parameters string, more object) object {
	return object{"tools": []any{gTool("lookup", parameters, more)}}
}

// gRoot is gObjectSchema with one more name at the root.
func gRoot(name string) object {
	return gTools(strings.Replace(gObjectSchema, `{`, `{`+name+`,`, 1), nil)
}

// gBefore puts messages before the one with the directive.
func gBefore(messages ...any) object { return object{"messages": messages} }

func gUserImage(mediaType, detail string) object {
	image := object{"url": "data:" + mediaType + ";base64,iVBORw0KGgo="}
	if detail != "" {
		image["detail"] = detail
	}
	return gBefore(object{"role": "user", "content": []any{
		object{"type": "text", "text": "What is this?"}, object{"type": "image_url", "image_url": image},
	}})
}

func gFormat(more object) object {
	return object{"response_format": object{"type": "json_schema", "json_schema": bWith(object{
		"name": "answer", "strict": true, "schema": json.RawMessage(gSchema)}, more)}}
}

func gCall(id, name, arguments string) object {
	return object{"id": id, "type": "function", "function": object{"name": name, "arguments": arguments}}
}

// gShapes has, for each shape of the catalog, the fields of a request that uses it, as the adapter of
// Core writes them.
func gShapes() map[string]object {
	ask := object{"role": "user", "content": "Look it up."}
	calls := func(message object) object {
		return bWith(gTools(gObjectSchema, nil), gBefore(ask,
			bWith(message, object{"role": "assistant", "tool_calls": []any{gCall("call-1", "lookup", `{"b": "<x>"`), gCall("call-2", "lookup", `{}`)}}),
			object{"role": "tool", "tool_call_id": "call-1", "content": `{"n":1.0}`},
			object{"role": "tool", "tool_call_id": "call-2", "content": "nothing"}))
	}
	choice := func(v any) object { return bWith(gTools(gObjectSchema, nil), object{"tool_choice": v}) }
	shapes := map[string]object{
		"tools": bWith(calls(object{"content": "I look it up."}), object{
			"tools":       []any{gTool("lookup", gSchema, object{"description": "Looks something up.", "strict": true}), gTool("read", `{"type":"object","properties":{}}`, nil)},
			"tool_choice": "auto", "parallel_tool_calls": false,
		}),
		"tool_choice.none":         choice("none"),
		"tool_choice.required":     choice("required"),
		"tool_choice.function":     choice(object{"type": "function", "function": object{"name": "lookup"}}),
		"parallel_tool_calls.true": bWith(gTools(gObjectSchema, nil), object{"parallel_tool_calls": true}),
		// Both places that have the field: a function, and the format of the answer.
		"tools.strict.false":        bWith(gTools(gObjectSchema, object{"strict": false}), gFormat(object{"strict": false})),
		"assistant.without_content": calls(object{}),
		"tool.content_parts": bWith(gTools(gObjectSchema, nil), gBefore(ask,
			object{"role": "assistant", "content": "I look it up.", "tool_calls": []any{gCall("call-1", "lookup", `{}`)}},
			object{"role": "tool", "tool_call_id": "call-1", "content": []any{
				object{"type": "text", "text": "One."}, object{"type": "text", "text": "Two."}}})),
		"assistant.refusal": gBefore(ask, object{"role": "assistant", "refusal": "I cannot."}),

		"parameters.description": gRoot(`"description":"What to look for"`),
		"parameters.title":       gRoot(`"title":"Lookup"`),
		"parameters.$defs":       gRoot(`"$defs":{"z":{"type":"string"},"a":{"$ref":"#/$defs/z"}}`),
		"parameters.definitions": gRoot(`"definitions":{"z":{"type":"string"},"a":{"$ref":"#/definitions/z"}}`),

		"response_format.json_object": {"response_format": object{"type": "json_object"}},
		"response_format.json_schema": gFormat(nil),
		"response_format.description": gFormat(object{"description": "The answer."}),

		"image/png":     gUserImage("image/png", "low"),
		"image/jpeg":    gUserImage("image/jpeg", "low"),
		"image/webp":    gUserImage("image/webp", "low"),
		"image/gif":     gUserImage("image/gif", "low"),
		"detail.low":    gUserImage("image/png", "low"),
		"detail.high":   gUserImage("image/png", "high"),
		"detail.auto":   gUserImage("image/png", "auto"),
		"detail.absent": gUserImage("image/png", ""),
	}
	return shapes
}

// gModels are names that Bifrost recognises, beside gpt-4o. A real model can have such a name at a
// custom provider as well.
var gModels = []string{"fable-5.1", "gpt-4o", "gpt-5", "gpt-5-mini", "gpt-5.1", "gpt-oss-120b", "o1", "o3", "o4-mini"}

// gNamed is a stack in which both providers have gModels.
func gNamed(t *testing.T) *harness.Stack {
	t.Helper()
	return harness.Shared(t, "g-named", bTwoProviders(
		harness.Replace("/providers/mock-upstream/keys/0/models", gModels),
		harness.Replace("/governance/virtual_keys/0/provider_configs/0/allowed_models", gModels),
		harness.Replace("/providers/openai/keys/0/models", gModels),
		harness.Replace("/governance/virtual_keys/0/provider_configs/1/allowed_models", gModels)))
}

var gEfforts = []string{"none", "minimal", "low", "medium", "high", "xhigh", "max"}

// gCatalogShapes reads the names of the shapes from the source of Core, which is another module.
func gCatalogShapes(t *testing.T) []string {
	t.Helper()
	source, err := os.ReadFile("../../apps/core/internal/catalog/shapes.go")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, match := range regexp.MustCompile(`(?m)^\tShape\w+\s*= "([^"]+)"`).FindAllStringSubmatch(string(source), -1) {
		names = append(names, match[1])
	}
	for _, match := range regexp.MustCompile(`(?m)^\tShapeEffort\("(\w+)"\):`).FindAllStringSubmatch(string(source), -1) {
		names = append(names, "reasoning_effort."+match[1])
	}
	slices.Sort(names)
	return names
}

// gBody is a request with the fields. Messages of the fields come before the one with the directive.
func gBody(id, model string, stream bool, fields object) object {
	body := bWith(harness.ChatBody(mockupstream.Directive{ID: id}), object{"model": model})
	own := body["messages"].([]any)
	body = bWith(body, fields)
	if before, ok := fields["messages"].([]any); ok {
		body["messages"] = append(slices.Clone(before), own...)
	}
	if stream {
		body["stream"] = true
	}
	return body
}

// gSend sends the body and returns what became of it on the way to the provider and of the answer.
func gSend(t *testing.T, s *harness.Stack, id string, body object) object {
	t.Helper()
	out := object{}
	if body["stream"] == true {
		answer := bReadStream(t, s, body)
		out["status"], out["answer"] = answer.Status, answer.content()
	} else {
		answer := s.Send(t, harness.Request{Body: body})
		out["status"], out["answer"] = answer.Status, answer.Get("choices.0.message.content")
	}
	if len(s.Mock.Requests(t, id)) != 1 {
		out["upstream_requests"] = len(s.Mock.Requests(t, id))
		return out
	}
	changed, added := bChanges(t, body, bUpstreamBody(t, s, id))
	for path := range added {
		// Known from CT-20: no storage at the provider, and the position of a call.
		if path == "store" || strings.HasSuffix(path, ".index") && strings.Contains(path, ".tool_calls.") {
			delete(added, path)
		}
	}
	out["changed"], out["added"] = changed, added
	return out
}

var gUnchanged = object{"status": 200, "answer": "mock-1 mock-2 mock-3 ", "changed": object{}, "added": object{}}

func gWire(stream bool) string {
	if stream {
		return "stream"
	}
	return "chat"
}

// TestG_CT29_Requests: which shapes of a request reach the provider as Core wrote them. Each check is
// one shape on one wire, with both kinds of provider. A shape is proven on a wire only when its check
// passes.
func TestG_CT29_Requests(t *testing.T) {
	t.Parallel()
	r := harness.Record(t, "CT-29")
	shapes := gShapes()

	t.Run("shapes", func(t *testing.T) {
		t.Parallel()
		s := bShared(t)
		var names []string
		for shape, fields := range aInOrder(shapes) {
			names = append(names, shape)
			t.Run(shape, func(t *testing.T) {
				for _, stream := range []bool{false, true} {
					want, got := object{}, object{}
					for provider, model := range aInOrder(gProviders) {
						id := "ct29-" + shape + "-" + provider + "-" + gWire(stream)
						want[provider], got[provider] = gUnchanged, gSend(t, s, id, gBody(id, model, stream, fields))
					}
					r.Equal(shape+"_"+gWire(stream), want, got)
				}
			})
		}
		for _, word := range gEfforts { // see the next subtest
			names = append(names, "reasoning_effort."+word)
		}
		slices.Sort(names)
		r.Equal("every_shape_of_the_catalog_has_a_check", gCatalogShapes(t), names)

		null := object{}
		for provider, model := range aInOrder(gProviders) {
			id := "ct29-null-" + provider
			null[provider] = gSend(t, s, id, gBody(id, model, false, gBefore(object{"role": "assistant", "content": nil, "refusal": "I cannot."})))["changed"]
		}
		r.Observe("content_null_of_a_message", null)

		// The check above can fail: Bifrost does not know this name.
		lost := gSend(t, s, "ct29-control", gBody("ct29-control", harness.ChatModel, false, gRoot(`"$comment":"x"`)))
		r.Control("an_unknown_name_at_the_root_of_the_parameters_is_seen_to_be_lost",
			harness.Lookup(lost, "status") == 200 && len(lost["changed"].(object)) == 1, "one change", lost)
	})

	t.Run("efforts", func(t *testing.T) {
		t.Parallel()
		// Bifrost replaces a word by the nearest one of a list that it chooses by the name of the
		// model. So a word is proven only when no name changes it. The value is what arrived instead.
		s := gNamed(t)
		for _, word := range gEfforts {
			for _, stream := range []bool{false, true} {
				replaced := object{}
				for _, provider := range []string{"mock-upstream", "openai"} {
					for _, model := range gModels {
						id := strings.Join([]string{"ct29-effort", word, gWire(stream), provider, model}, "-")
						got := gSend(t, s, id, gBody(id, provider+"/"+model, stream, object{"reasoning_effort": word}))
						if !gIsUnchanged(got) {
							replaced[provider+"/"+model] = got["changed"]
						}
					}
				}
				r.Equal("reasoning_effort."+word+"_"+gWire(stream), object{}, replaced)
			}
		}
	})

	t.Run("limits", func(t *testing.T) {
		t.Parallel()
		// Its own stack: the large bodies would push the records of other tests out of the mock.
		s := harness.New(t, bTwoProviders())
		tools := make([]any, 128)
		for i := range tools {
			tools[i] = gTool(fmt.Sprintf("tool-%03d", i), gSchema, object{"description": strings.Repeat("d", 200)})
		}
		want, got := object{}, object{}
		for provider, model := range aInOrder(gProviders) {
			id := "ct29-128-" + provider
			want[provider], got[provider] = gUnchanged, gSend(t, s, id, gBody(id, model, true, object{"tools": tools}))
		}
		r.Equal("128_tools_arrive_unchanged_and_in_order", want, got)

		// Bifrost accepts 10 MiB, and Core lets a request grow up to it.
		want, got = object{}, object{}
		for provider, model := range aInOrder(gProviders) {
			for _, stream := range []bool{false, true} {
				name := provider + "_" + gWire(stream)
				id := "ct29-large-" + name
				body := gBody(id, model, stream, nil)
				small, err := json.Marshal(body)
				if err != nil {
					t.Fatal(err)
				}
				message := object{"role": "user", "content": []any{object{"type": "image_url", "image_url": object{"url": "data:image/png;base64,"}}}}
				room := 10<<20 - len(small) - 200
				message["content"].([]any)[0].(object)["image_url"].(object)["url"] = "data:image/png;base64," + strings.Repeat("iVBORw0K", room/8)
				body["messages"] = append([]any{message}, body["messages"].([]any)...)
				want[name], got[name] = gUnchanged, gSend(t, s, id, body)
			}
		}
		r.Equal("a_body_of_almost_10_MiB_with_an_image_arrives_unchanged", want, got)
	})

	t.Run("schemas", func(t *testing.T) {
		t.Parallel()
		s := bShared(t)
		// A model writes the fields in the order in which a schema names them.
		// Core has to know that the text of parameters does not arrive as it was sent, while the text of the
		// schema of an answer does: apps/core/api/openapi/inference.yaml says so.
		order, want, same, sameWanted := object{}, object{}, object{}, object{}
		for provider, model := range aInOrder(gProviders) {
			for name, fields := range aInOrder(map[string]object{
				"parameters": gTools(gSchema, nil), "response_format": gFormat(nil),
			}) {
				id := "ct29-order-" + provider + "-" + name
				gSend(t, s, id, gBody(id, model, false, fields))
				text := gSentText(t, s, id, name)
				want[provider+"_"+name], order[provider+"_"+name] = gFields(gSchema), gFields(text)
				same[provider+"_"+name], sameWanted[provider+"_"+name] = text == gCompact(t, gSchema), name == "response_format"
			}
		}
		r.Equal("the_fields_of_a_schema_keep_their_order", want, order)
		r.Equal("the_text_of_a_schema_is_the_same", sameWanted, same)

		// What gets lost or changed without a report. Core refuses each of them, or has to.
		for name, extra := range aInOrder(map[string]string{
			"anyOf": `"anyOf":[{"required":["a"]},{"required":["b"]}]`, "oneOf": `"oneOf":[{"required":["a"]}]`,
			"allOf": `"allOf":[{"required":["a"]}]`, "$schema": `"$schema":"https://json-schema.org/draft/2020-12/schema"`,
			"$id": `"$id":"x"`, "patternProperties": `"patternProperties":{"^x":{"type":"string"}}`, "examples": `"examples":[{"b":"x"}]`,
			"$ref": `"$ref":"#/$defs/z"`, "minProperties": `"minProperties":1`, "not": `"not":{"required":["a"]}`,
		}) {
			seen := object{}
			for provider, model := range aInOrder(gProviders) {
				id := "ct29-root-" + provider + "-" + name
				got := gSend(t, s, id, gBody(id, model, false, gRoot(extra)))
				seen[provider] = object{"changed": got["changed"], "added": got["added"]}
			}
			r.Observe("at_the_root_of_the_parameters_"+name, seen)
		}
		// Numbers that do not fit a float64, and the text of the others.
		const numbers = `{"type":"object","properties":{"n":{"type":"integer","enum":[12345678901234567890,1.0,1e2,9007199254740993]}},"required":["n"],"additionalProperties":false}`
		literal := object{}
		for provider, model := range aInOrder(gProviders) {
			for name, fields := range aInOrder(map[string]object{
				"parameters": gTools(numbers, nil), "response_format": gFormat(object{"schema": json.RawMessage(numbers)}),
			}) {
				id := "ct29-numbers-" + provider + "-" + name
				gSend(t, s, id, gBody(id, model, false, fields))
				_, text, _ := strings.Cut(gSentText(t, s, id, name), `"enum":`)
				text, _, _ = strings.Cut(text, "]")
				literal[provider+"_"+name] = text + "]"
			}
		}
		r.Observe("numbers_of_an_enum_12345678901234567890_1.0_1e2_9007199254740993", literal)

		// Core sends the numbers of parameters in the form in which Bifrost writes them, so that it counts
		// what arrives (parameters in apps/core/internal/inference/tools.go).
		const written = `{"type":"object","properties":{"n":{"enum":[100000000000000000000,900000000000000000000,1e+21,1e+23,0.000001,1e-7,` +
			`1e+300,5e-324,0.30000000000000004,9007199254740992,-2.5,0]}}}`
		arrives, wanted := object{}, object{}
		for provider, model := range aInOrder(gProviders) {
			for _, stream := range []bool{false, true} {
				name := provider + "_" + gWire(stream)
				id := "ct29-written-" + name
				gSend(t, s, id, gBody(id, model, stream, gTools(written, nil)))
				wanted[name], arrives[name] = written, gSentText(t, s, id, "parameters")
			}
		}
		r.Equal("numbers_of_parameters_in_the_form_of_Core_arrive_as_they_were_sent", wanted, arrives)

		// A number that no float64 can hold is refused before a provider is asked, in a way that Core reads as
		// a fault of the gateway. So Core refuses it itself (numbersInRange in the same file).
		refused, wanted := object{}, object{}
		for number, passes := range aInOrder(map[string]bool{"1e308": true, "1e-400": true, "1e309": false, "-1e400": false}) {
			schema := object{"schema": json.RawMessage(`{"type":"object","properties":{"n":{"type":"number","maximum":` + number + `}}}`)}
			for provider, model := range aInOrder(gProviders) {
				for _, stream := range []bool{false, true} {
					name := strings.Join([]string{number, provider, gWire(stream)}, "_")
					id := "ct29-range-" + name
					answer := s.Send(t, harness.Request{Body: gBody(id, model, stream, gFormat(schema))})
					refused[name] = object{"status": answer.Status, "upstream_requests": len(s.Mock.Requests(t, id))}
					wanted[name] = object{"status": 400, "upstream_requests": 0}
					if passes {
						wanted[name] = object{"status": 200, "upstream_requests": 1}
					}
				}
			}
		}
		r.Equal("a_number_out_of_range_in_the_schema_of_an_answer_is_refused_before_the_provider", wanted, refused)

		nothing := object{}
		for provider, model := range aInOrder(gProviders) {
			id := "ct29-empty-" + provider
			got := gSend(t, s, id, gBody(id, model, false, gTools(`{}`, nil)))
			nothing[provider] = object{"changed": got["changed"], "added": got["added"]}
		}
		r.Observe("empty_parameters", nothing)
	})

	t.Run("model names", func(t *testing.T) {
		t.Parallel()
		// What else depends on the name of the model. Nothing of it is reported.
		s := gNamed(t)
		lost := object{}
		for name, choice := range aInOrder(map[string]any{
			"required": "required", "function": object{"type": "function", "function": object{"name": "lookup"}},
		}) {
			for _, stream := range []bool{false, true} {
				for _, provider := range []string{"mock-upstream", "openai"} {
					for _, model := range gModels {
						id := strings.Join([]string{"ct29-choice", name, gWire(stream), provider, model}, "-")
						got := gSend(t, s, id, gBody(id, provider+"/"+model, stream, bWith(gTools(gObjectSchema, nil), object{"tool_choice": choice})))
						if !gIsUnchanged(got) {
							lost[strings.Join([]string{provider + "/" + model, name, gWire(stream)}, " ")] = got["changed"]
						}
					}
				}
			}
		}
		r.Equal("a_forced_tool_choice_is_kept_whatever_the_name_of_the_model", object{}, lost)
		all := bWith(gTools(gObjectSchema, nil), object{
			"temperature": 0.5, "top_p": 0.9, "frequency_penalty": 0.25, "presence_penalty": -0.25, "seed": 7, "stop": []string{"END"},
			"logit_bias": object{"50256": -100}, "tool_choice": "required", "parallel_tool_calls": true,
		})
		requests := map[string]object{
			"without_effort": all, "effort_none": bWith(all, object{"reasoning_effort": "none"}), "effort_low": bWith(all, object{"reasoning_effort": "low"}),
		}
		for _, provider := range []string{"mock-upstream", "openai"} {
			for _, model := range gModels {
				seen := object{}
				for name, fields := range aInOrder(requests) {
					id := strings.Join([]string{"ct29-name", provider, model, name}, "-")
					seen[name] = gSend(t, s, id, gBody(id, provider+"/"+model, false, fields))["changed"]
				}
				r.Observe("lost_with_the_model_"+provider+"/"+model, seen)
			}
		}
	})
}

func gIsUnchanged(got object) bool {
	changed, _ := got["changed"].(object)
	added, _ := got["added"].(object)
	return got["status"] == 200 && changed != nil && len(changed)+len(added) == 0
}

// gCalls are the calls that the mock makes: text that is no valid JSON, text beyond ASCII, a second call
// of the same function, and one without arguments.
var gCalls = []mockupstream.ToolCall{
	{Name: "lookup", Arguments: `{"b": "<x> & \"y\" বাংলা \u4e2d", "n": 1.0}`},
	{Name: "lookup", Arguments: `{"b": "not finished`},
	{Name: "read", Arguments: ""},
}

// gAnswer describes calls as a client reads them out of a stream, in their order.
func gAnswer(calls ...mockupstream.ToolCall) []any {
	list := []any{}
	for i, call := range calls {
		list = append(list, object{"index": i, "id": fmt.Sprintf("call-mock-%d", i+1), "type": "function", "name": call.Name, "arguments": call.Arguments})
	}
	return list
}

// gCallStream is what a client puts together from a stream with calls.
type gCallStream struct {
	*bStream
	calls   []any
	text    string
	summary object
}

// gReadCalls follows the rule of the OpenAI format: the index says to which call a piece belongs, and
// only the first piece of a call has the id, the type and the name.
func gReadCalls(t *testing.T, s *harness.Stack, body object) gCallStream {
	t.Helper()
	out := gCallStream{bStream: bReadStream(t, s, body), text: ""}
	pieces, wellFormed, inOrder := 0, true, true
	finish, finishAt, usageAt, last := any(nil), -1, -1, -1
	calls := []any{}
	for i, event := range out.Events {
		if reason := event.JSON("choices.0.finish_reason"); reason != nil {
			finish, finishAt = reason, i
		}
		if event.JSON("usage.total_tokens") != nil {
			usageAt = i
		}
		list, _ := event.JSON("choices.0.delta.tool_calls").([]any)
		for _, item := range list {
			pieces++
			last = i
			number, ok := harness.Lookup(item, "index").(float64)
			index := int(number)
			name, id, kind := harness.Lookup(item, "function.name"), harness.Lookup(item, "id"), harness.Lookup(item, "type")
			arguments, _ := harness.Lookup(item, "function.arguments").(string)
			switch {
			case !ok || index > len(calls):
				wellFormed = false
			case index == len(calls):
				calls = append(calls, object{"index": index, "id": id, "type": kind, "name": name, "arguments": arguments})
			default:
				wellFormed = wellFormed && name == nil && id == nil
				call := calls[index].(object)
				call["arguments"] = call["arguments"].(string) + arguments
				inOrder = inOrder && index == len(calls)-1
			}
		}
	}
	out.calls, out.text = calls, out.content()
	out.summary = object{
		"calls": calls, "text": out.text, "pieces": pieces, "names_only_in_the_first_piece": wellFormed, "one_call_after_the_other": inOrder,
		"finish_reason": finish, "finish_after_the_calls": finishAt > last, "usage_with_or_after_the_finish": usageAt >= finishAt && usageAt >= 0,
		"done": strings.HasSuffix(out.ending()["last_frame"].(string), "[DONE]\n\n"),
	}
	return out
}

// TestG_CT30_ToolCalls: the calls that a model makes come back whole, with and without a stream.
func TestG_CT30_ToolCalls(t *testing.T) {
	t.Parallel()
	r := harness.Record(t, "CT-30")
	s := bShared(t)
	body := func(d mockupstream.Directive, model string, stream bool) object {
		body := bWith(harness.ChatBody(d), bWith(gTools(gObjectSchema, nil), object{"model": model}))
		if stream {
			body["stream"] = true
		}
		return body
	}
	answers := map[string]mockupstream.Directive{
		"one_call":          {ToolCalls: gCalls[:1], Usage: bUsage()},
		"several_calls":     {ToolCalls: gCalls, Usage: bUsage()},
		"text_before_calls": {ToolCalls: gCalls[:2], Chunks: new(3), Usage: bUsage()},
	}
	text := map[string]any{"text_before_calls": "mock-1 mock-2 mock-3 "}
	added := object{}

	for name, directive := range aInOrder(answers) {
		t.Run(name, func(t *testing.T) {
			wantChat, gotChat, wantStream, gotStream := object{}, object{}, object{}, object{}
			for provider, model := range aInOrder(gProviders) {
				directive.ID = "ct30-" + name + "-" + provider
				resp := s.Send(t, harness.Request{Body: body(directive, model, false)})
				calls, indices := []any{}, []any{}
				list, _ := resp.Get("choices.0.message.tool_calls").([]any)
				for i, item := range list {
					indices = append(indices, harness.Lookup(item, "index"))
					// The place in the list is the order. Bifrost adds an index, which means nothing.
					calls = append(calls, object{"index": i, "id": harness.Lookup(item, "id"), "type": harness.Lookup(item, "type"),
						"name": harness.Lookup(item, "function.name"), "arguments": harness.Lookup(item, "function.arguments")})
				}
				gotChat[provider] = object{"status": resp.Status, "calls": calls, "text": resp.Get("choices.0.message.content"),
					"finish_reason": resp.Get("choices.0.finish_reason"), "usage": bReadUsage(resp.Get("usage"))}
				wantChat[provider] = object{"status": 200, "calls": gAnswer(directive.ToolCalls...), "text": text[name],
					"finish_reason": "tool_calls", "usage": bWantUsage}

				added[provider+"_"+name] = indices

				directive.ID += "-stream"
				stream := gReadCalls(t, s, body(directive, model, true))
				_, _, final := stream.usage()
				stream.summary["usage"] = bReadUsage(final.JSON("usage"))
				gotStream[provider] = stream.summary
				content, _ := text[name].(string)
				pieces := 0
				for _, call := range directive.ToolCalls {
					pieces += 1 + (len([]rune(call.Arguments))+4)/5 // as the mock cuts them
				}
				wantStream[provider] = object{"calls": gAnswer(directive.ToolCalls...), "text": content, "pieces": pieces,
					"names_only_in_the_first_piece": true, "one_call_after_the_other": true, "finish_reason": "tool_calls",
					"finish_after_the_calls": true, "usage_with_or_after_the_finish": true, "done": true, "usage": bWantUsage}
			}
			r.Equal(name+"_chat", wantChat, gotChat)
			r.Equal(name+"_stream", wantStream, gotStream)
		})
	}

	r.Observe("index_that_bifrost_adds_to_the_calls_of_a_message", added)

	t.Run("cut", func(t *testing.T) {
		// The last piece of the last call does not come. A client must see that the call is not whole.
		want, got, billed := object{}, object{}, object{}
		for provider, model := range aInOrder(gProviders) {
			for _, mode := range []mockupstream.ErrorMode{mockupstream.ErrorEvent, mockupstream.ErrorDrop, mockupstream.ErrorEnd} {
				name := provider + "_" + string(mode)
				stream := gReadCalls(t, s, body(mockupstream.Directive{ID: "ct30-cut-" + name, ToolCalls: gCalls[:2],
					Scenario: mockupstream.MidstreamError, ErrorMode: mode}, model, true))
				arrived := gAnswer(gCalls[:2]...)
				second := arrived[1].(object)
				arguments := second["arguments"].(string)
				second["arguments"] = arguments[:len(arguments)-(len(arguments)+4)%5-1]
				want[name] = object{"calls": arrived, "finish_reason": nil, "complete": false}
				last := stream.Events[len(stream.Events)-1]
				failed := last.JSON("error") != nil
				got[name] = object{"calls": stream.calls, "finish_reason": stream.summary["finish_reason"],
					"complete": !failed && stream.summary["done"] == true}
				billed[name] = object{"error_event": failed, "done": stream.summary["done"], "billed_usage": last.JSON("extra_fields.billed_usage")}
			}
		}
		r.Equal("a_cut_in_the_middle_of_a_call_is_no_complete_answer", want, got)
		r.Observe("end_of_a_cut_stream", billed)
	})

	plain := gReadCalls(t, s, body(mockupstream.Directive{ID: "ct30-plain"}, harness.ChatModel, true))
	r.Control("an_answer_in_text_has_no_calls", len(plain.calls) == 0 && plain.summary["finish_reason"] == "stop", "no calls, stop", plain.summary)
}

// gFields are the fields that gSchema describes, in the order of the text.
func gFields(schema string) []string {
	return regexp.MustCompile(`"(zone|filters|year|by)":\{`).FindAllString(schema, -1)
}

// gSentText is the text of the schema that arrived at the provider.
func gSentText(t *testing.T, s *harness.Stack, id, field string) string {
	t.Helper()
	requests := s.Mock.Requests(t, id)
	if len(requests) != 1 {
		t.Fatalf("%s: %d upstream requests", id, len(requests))
	}
	var body struct {
		Tools []struct {
			Function struct {
				Parameters json.RawMessage `json:"parameters"`
			} `json:"function"`
		} `json:"tools"`
		ResponseFormat struct {
			JSONSchema struct {
				Schema json.RawMessage `json:"schema"`
			} `json:"json_schema"`
		} `json:"response_format"`
	}
	if err := json.Unmarshal([]byte(requests[0].Body), &body); err != nil {
		t.Fatal(err)
	}
	if field == "parameters" && len(body.Tools) == 1 {
		return gCompact(t, string(body.Tools[0].Function.Parameters))
	}
	return gCompact(t, string(body.ResponseFormat.JSONSchema.Schema))
}

// gCompact brings a JSON text into one form that keeps the order of the keys and the text of numbers.
func gCompact(t *testing.T, text string) string {
	t.Helper()
	data, err := json.Marshal(json.RawMessage(text))
	if err != nil {
		t.Fatalf("%q: %v", text, err)
	}
	return string(data)
}
