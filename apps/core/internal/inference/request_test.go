package inference

import (
	"fmt"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/rtlbd/bdrouter/apps/core/internal/aigateway"
	"github.com/rtlbd/bdrouter/apps/core/internal/pricing"
)

const manyMessages = 2048

func ptr[T any](v T) *T { return &v }

func TestParseChat(t *testing.T) {
	for name, test := range map[string]struct {
		body string
		want chatCall
	}{
		"minimal": {
			`{"model":"m","messages":[{"role":"user","content":"hi"}]}`,
			chatCall{
				model: "m", estimate: pricing.InputEstimate{ASCIIBytes: 2, TextParts: 1},
				upstream: aigateway.ChatRequest{Messages: []aigateway.Message{{Role: "user", Parts: aigateway.Text("hi")}}},
			},
		},
		"every field": {
			`{"model":"m","messages":[{"role":"system","content":"a"},{"role":"developer","content":"b"},
			  {"role":"assistant","content":""},{"role":"user","content":[{"type":"text","text":"<c>"},{"text":"d","type":"text"}]}],
			  "max_tokens":20,"max_completion_tokens":10,"temperature":0,"top_p":1,"frequency_penalty":-2,"presence_penalty":1.5,
			  "seed":-7,"stop":["x","y"],"n":1,"stream":false,"user":"u","safety_identifier":"s","metadata":{"any":["thing"]}}`,
			chatCall{
				model: "m", requestedCap: 10, estimate: pricing.InputEstimate{ASCIIBytes: 6, TextParts: 5},
				upstream: aigateway.ChatRequest{
					Messages: []aigateway.Message{
						{Role: "system", Parts: aigateway.Text("a")},
						{Role: "developer", Parts: aigateway.Text("b")},
						{Role: "assistant", Parts: aigateway.Text("")},
						{Role: "user", Parts: aigateway.Text("<c>", "d")},
					},
					Temperature: ptr(0.0), TopP: ptr(1.0), FrequencyPenalty: ptr(-2.0), PresencePenalty: ptr(1.5),
					Seed: ptr(int64(-7)), Stop: []string{"x", "y"},
				},
				needs: []need{{"temperature", canSample, ""}},
			},
		},
		"null counts as absent": {
			`{"model":"m","messages":[{"role":"user","content":"hi"}],"max_tokens":null,"temperature":null,"stop":null,"n":null,"stream":null,"stream_options":null,
			  "logit_bias":null,"modalities":null,"tools":null,"tool_choice":null,"parallel_tool_calls":null,"response_format":null,"reasoning_effort":null}`,
			chatCall{
				model: "m", estimate: pricing.InputEstimate{ASCIIBytes: 2, TextParts: 1},
				upstream: aigateway.ChatRequest{Messages: []aigateway.Message{{Role: "user", Parts: aigateway.Text("hi")}}},
			},
		},
		"stream": {
			`{"model":"m","messages":[{"role":"user","content":"hi"}],"stream":true,"stream_options":{"include_usage":true}}`,
			chatCall{
				model: "m", stream: true, includeUsage: true, needs: []need{{"stream", canStream, ""}}, estimate: pricing.InputEstimate{ASCIIBytes: 2, TextParts: 1},
				upstream: aigateway.ChatRequest{Messages: []aigateway.Message{{Role: "user", Parts: aigateway.Text("hi")}}},
			},
		},
		"stream with empty options": {
			`{"model":"m","messages":[{"role":"user","content":"hi"}],"stream":true,"stream_options":{}}`,
			chatCall{
				model: "m", stream: true, needs: []need{{"stream", canStream, ""}}, estimate: pricing.InputEstimate{ASCIIBytes: 2, TextParts: 1},
				upstream: aigateway.ChatRequest{Messages: []aigateway.Message{{Role: "user", Parts: aigateway.Text("hi")}}},
			},
		},
		"one stop sequence": {
			`{"model":"m","messages":[{"role":"user","content":"hi"}],"max_tokens":3,"stop":"x"}`,
			chatCall{
				model: "m", requestedCap: 3, estimate: pricing.InputEstimate{ASCIIBytes: 2, TextParts: 1},
				upstream: aigateway.ChatRequest{
					Messages: []aigateway.Message{{Role: "user", Parts: aigateway.Text("hi")}}, Stop: []string{"x"},
				},
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			got, problem := parseChat([]byte(test.body), manyMessages)
			if problem != nil || !reflect.DeepEqual(got, test.want) {
				t.Errorf("problem %+v\ngot  %+v\nwant %+v", problem, got, test.want)
			}
		})
	}
}

func TestParseChatRefuses(t *testing.T) {
	// with puts a field into an otherwise valid body.
	with := func(field string) string {
		return `{"model":"m","messages":[{"role":"user","content":"hi"}],` + field + `}`
	}
	message := func(m string) string { return `{"model":"m","messages":[` + m + `]}` }
	const invalid, unsupported = "invalid_request", "unsupported_parameter"
	for _, test := range []struct{ body, code, param string }{
		{with(`"stream":true,"stream_options":{"include_obfuscation":true}`), unsupported, "stream_options.include_obfuscation"},
		{with(`"n":2`), unsupported, "n"},
		{with(`"logprobs":true`), unsupported, "logprobs"},
		{with(`"top_logprobs":1`), unsupported, "top_logprobs"},
		{with(`"functions":[]`), unsupported, "functions"},
		{with(`"service_tier":"x"`), unsupported, "service_tier"},
		{with(`"fallbacks":["other/model"]`), unsupported, "fallbacks"},
		{with(`"Temperature":1`), unsupported, "Temperature"},
		{message(`{"role":"user","content":"hi","name":"x"}`), unsupported, "messages[0].name"},
		{message(`{"role":"user","content":"hi"},{"role":"user","content":[{"type":"image_url","image_url":{"url":"https://example.invalid"}}]}`), unsupported, "messages[1].content[0].image_url.url"},
		{with(`"` + strings.Repeat("x", 300) + `":1`), unsupported, ""},

		{``, invalid, ""},
		{`[]`, invalid, ""},
		{`null`, invalid, "model"},
		{`{"model":"m"`, invalid, ""},
		{with(`"seed":1`) + `{}`, invalid, ""},
		{with(`"model":"other"`), invalid, "model"},
		{"{\"model\":\"\xff\"}", invalid, ""},
		{"\ufeff" + with(`"seed":1`), invalid, ""}, // a byte order mark
		// The same name in another spelling, and tricks below the top level.
		{with(`"max_tokens":5,"max_token\u0073":6`), invalid, "max_tokens"},
		{with(`"metadata":{"a":1,"a":2}`), invalid, "metadata.a"},
		{with(`"metadata":` + strings.Repeat("[", 100_000) + strings.Repeat("]", 100_000)), invalid, ""},
		{message(`{"role":"user","role":"system","content":"hi"}`), invalid, "messages[0].role"},
		{message(`{"role":"user","Content":"hi","content":"hi"}`), unsupported, "messages[0].Content"},
		{message(`{"role":"user","content":[{"type":"text","text":"a","TEXT":"b"}]}`), unsupported, "messages[0].content[0].TEXT"},
		{message(`{"role":"user","content":[{"type":"text","text":"a","cache_control":{"type":"ephemeral"}}]}`), unsupported, "messages[0].content[0].cache_control"},
		{with(`"max_tokens":1e2`), invalid, "max_tokens"},
		{with(`"max_tokens":"5"`), invalid, "max_tokens"},
		{with(`"temperature":1e999`), invalid, "temperature"},
		{`{"messages":[{"role":"user","content":"hi"}]}`, invalid, "model"},
		{`{"model":7}`, invalid, "model"},
		{`{"model":"m"}`, invalid, "messages"},
		{message(``), invalid, "messages"},
		{message(`null`), invalid, "messages[0].role"},
		{message(`{"role":"tool","content":"hi"}`), invalid, "messages[0].tool_call_id"},
		{message(`{"role":"user"}`), invalid, "messages[0].content"},
		{message(`{"role":"user","content":null}`), invalid, "messages[0].content"},
		{message(`{"role":"user","content":[]}`), invalid, "messages[0].content"},
		{message(`{"role":"user","content":5}`), invalid, "messages[0].content"},
		{message(`{"role":"user","content":[{"type":"text"}]}`), invalid, "messages[0].content"},
		{message(`{"role":"user","content":[{"type":"image_url","text":"x"}]}`), invalid, "messages[0].content"},
		{with(`"stream":"yes"`), invalid, "stream"},
		{with(`"stream_options":{"include_usage":true}`), invalid, "stream_options"},
		{with(`"stream":false,"stream_options":{}`), invalid, "stream_options"},
		{with(`"stream":true,"stream_options":{"include_usage":1}`), invalid, "stream_options.include_usage"},
		{with(`"stream":true,"stream_options":true`), invalid, "stream_options"},
		{with(`"max_tokens":0`), invalid, "max_tokens"},
		{with(`"max_completion_tokens":-1`), invalid, "max_completion_tokens"},
		{with(`"max_tokens":1.5`), invalid, "max_tokens"},
		{with(`"max_tokens":99999999999999999999`), invalid, "max_tokens"},
		{with(`"temperature":2.1`), invalid, "temperature"},
		{with(`"top_p":-0.1`), invalid, "top_p"},
		{with(`"frequency_penalty":3`), invalid, "frequency_penalty"},
		{with(`"presence_penalty":-3`), invalid, "presence_penalty"},
		{with(`"stop":["a","b","c","d","e"]`), invalid, "stop"},
		{with(`"stop":[""]`), invalid, "stop"},
		{with(`"stop":3`), invalid, "stop"},
	} {
		_, problem := parseChat([]byte(test.body), manyMessages)
		if problem == nil {
			t.Errorf("%.90s: accepted", test.body)
			continue
		}
		if problem.Status != 400 || problem.Code != test.code || problem.Param != test.param {
			t.Errorf("%.90s: got %d %s %q, want 400 %s %q", test.body, problem.Status, problem.Code, problem.Param, test.code, test.param)
		}
	}
}

// An error may name a field, never repeat what the customer wrote in it.
func TestErrorsDoNotQuoteContent(t *testing.T) {
	const marker = "private-text"
	for _, body := range []string{
		`{"model":"m","messages":"` + marker + `"}`,
		`{"model":"m","messages":[{"role":"` + marker + `","content":"x"}]}`,
		`{"model":"m","messages":[{"role":"user","content":[{"type":"` + marker + `","text":"` + marker + `"}]}]}`,
		`{"model":"m","messages":[{"role":"user","content":"` + marker + `\ud800"}]}`,
		`{"model":"m","temperature":"` + marker + `"}`,
	} {
		_, problem := parseChat([]byte(body), manyMessages)
		if problem == nil || strings.Contains(problem.Message+problem.Param, marker) {
			t.Errorf("%s: got %+v", body, problem)
		}
	}
}

func TestOutputCap(t *testing.T) {
	const platformOutputCap = 32_768
	for _, test := range []struct{ requested, modelDefault, modelMax, want int64 }{
		{0, 4096, 16384, 4096},                      // the default of the model
		{100, 4096, 16384, 100},                     // the customer's value
		{50_000, 4096, 16384, 16384},                // the maximum of the model
		{100_000, 4096, 200_000, platformOutputCap}, // the maximum of the platform
		{0, 100_000, 200_000, platformOutputCap},
		{1, 4096, 16384, aigateway.MinOutputTokens}, // what the data plane can enforce
		{15, 4096, 16384, aigateway.MinOutputTokens},
		{16, 4096, 16384, 16},
	} {
		if got := outputCap(test.requested, test.modelDefault, test.modelMax, platformOutputCap); got != test.want {
			t.Errorf("%+v: got %d", test, got)
		}
	}
}

// list repeats an element.
func list(element string, n int) string {
	return "[" + strings.TrimSuffix(strings.Repeat(element+",", n), ",") + "]"
}

// names returns an object with so many members.
func names(n int) string {
	var text strings.Builder
	for i := range n {
		_, _ = fmt.Fprintf(&text, `,"%x":1`, i)
	}
	return "{" + strings.TrimPrefix(text.String(), ",") + "}"
}

func TestNamesOfAnObjectAreLimited(t *testing.T) {
	with := func(member string) string {
		return `{"model":"m","messages":[{"role":"user","content":"x"}],` + member + `}`
	}
	for name, test := range map[string]struct {
		body string
		ok   bool
	}{
		"as many as allowed":            {with(`"metadata":` + names(maxNames)), true},
		"one more":                      {with(`"metadata":` + names(maxNames+1)), false},
		"one more inside":               {with(`"metadata":{"a":[1,{"b":` + names(maxNames+1) + `}]}`), false},
		"many small objects":            {with(`"metadata":{"a":` + list(names(maxNames), 50) + `}`), true},
		"after an object that ended":    {with(`"metadata":{"a":` + names(maxNames) + `,"b":` + names(maxNames-1) + `}`), true},
		"another field":                 {with(`"user":` + names(maxNames+1)), false},
		"colons and brackets in a text": {with(`"metadata":{"a":"` + strings.Repeat(`:{[\"\\`, 1000) + `"}`), true},
		"in a name":                     {with(`"metadata":{"` + strings.Repeat(`:`, 1000) + `":"\\"}`), true},
		"in the prompt":                 {`{"model":"m","messages":[{"role":"user","content":"` + strings.Repeat(`{\"a\":1}`, 1000) + `"}]}`, true},
	} {
		_, problem := parseChat([]byte(test.body), manyMessages)
		if test.ok != (problem == nil) {
			t.Errorf("%s: %+v", name, problem)
		}
		if !test.ok && problem != nil && (problem.Status != 400 || problem.Code != "invalid_request" || !strings.Contains(problem.Message, "64 names")) {
			t.Errorf("%s: %+v", name, problem)
		}
	}
	// What is not JSON gets the answer that says so, and does not disturb the count.
	for _, body := range []string{"", "}", "]", ":", `"`, `"\`, "{]}", strings.Repeat("[", 20_000), strings.Repeat(`{"a":`, 20_000)} {
		if _, problem := parseChat([]byte(body), manyMessages); problem == nil {
			t.Errorf("%.20s: accepted", body)
		}
	}
}

func TestListsAreLimited(t *testing.T) {
	const text, part = `{"role":"user","content":"x"}`, `{"type":"text","text":"x"}`
	inTwo := func(first, second int) string {
		return `[{"role":"user","content":` + list(part, first) + `},{"role":"user","content":` + list(part, second) + `}]`
	}
	for name, test := range map[string]struct{ messages, more, param, message string }{
		"as many messages as allowed": {list(text, 5), "", "", ""},
		"one message more":            {list(text, 6), "", "messages", "At most 5 messages are allowed."},
		"empty messages":              {list("{}", 6), "", "messages", "At most 5 messages are allowed."},
		"no messages at all":          {list("null", 6), "", "messages", "At most 5 messages are allowed."},
		"as many parts as allowed":    {inTwo(2, 3), "", "", ""},
		"one part more":               {inTwo(3, 3), "", "messages", "At most 5 content parts are allowed in all messages together."},
		"parts that are none":         {`[{"content":` + list("{}", 6) + `}]`, "", "messages", "At most 5 content parts are allowed in all messages together."},
		"messages without parts":      {strings.Replace(inTwo(2, 3), "]}]", "]},"+text+"]", 1), "", "", ""},
		"as many stops as allowed":    {list(text, 1), `,"stop":` + list(`"x"`, 4), "", ""},
		"one stop more":               {list(text, 1), `,"stop":` + list(`"x"`, 5), "stop", "At most 4 stop sequences are allowed."},
		"stops that are none":         {list(text, 1), `,"stop":` + list(`null`, 5), "stop", "At most 4 stop sequences are allowed."},
		"the text ends in a list":     {`[` + text, "", "", "The request body is not a valid JSON object in UTF-8."},
	} {
		body := `{"model":"m","messages":` + test.messages + test.more + `}`
		if name == "the text ends in a list" {
			body = strings.TrimSuffix(body, "}")
		}
		_, problem := parseChat([]byte(body), 5)
		if test.message == "" {
			if problem != nil {
				t.Errorf("%s: %+v", name, problem)
			}
			continue
		}
		if problem == nil || problem.Status != 400 || problem.Code != "invalid_request" || problem.Param != test.param || problem.Message != test.message {
			t.Errorf("%s: %+v", name, problem)
		}
	}
}

// A body within the size limit must not take many times its size in memory.
func TestALargeBodyTakesLittleMemory(t *testing.T) {
	const size = 9_000_000
	fill := func(begin, element, end string) []byte {
		return []byte(`{"model":"m",` + begin + strings.TrimSuffix(strings.Repeat(element+",", size/(len(element)+1)), ",") + end)
	}
	for name, body := range map[string][]byte{
		"messages":            fill(`"messages":[`, `{}`, `]}`),
		"nulls":               fill(`"messages":[`, `null`, `]}`),
		"parts":               fill(`"messages":[{"role":"user","content":[`, `{}`, `]}]}`),
		"text parts":          fill(`"messages":[{"role":"user","content":[`, `{"type":"text","text":""}`, `]}]}`),
		"messages with parts": fill(`"messages":[`, `{"role":"user","content":[{"type":"text","text":""},{"type":"text","text":""}]}`, `]}`),
		"stops":               fill(`"stop":[`, `""`, `]}`),
		"tools":               fill(`"tools":[`, `{}`, `]}`),
		"calls":               fill(`"messages":[{"role":"assistant","tool_calls":[`, `{}`, `]}]}`),
		"calls of messages":   fill(`"messages":[`, `{"role":"assistant","tool_calls":[{},{},{},{},{},{},{},{}]}`, `]}`),
		"many calls":          fill(`"messages":[{"role":"assistant","tool_calls":[`, `{"id":"a","type":"function","function":{"name":"a","arguments":""}}`, `]}]}`),
		"modalities":          fill(`"modalities":[`, `"text"`, `]}`),
		"names of a bias":     []byte(`{"logit_bias":` + names(700_000) + `}`),
		// The decoder remembers the names of an object to refuse a second one, whatever the field is.
		"names of metadata":         []byte(`{"metadata":` + names(700_000) + `}`),
		"names deep in metadata":    []byte(`{"metadata":{"a":[` + names(700_000) + `]}}`),
		"names of a dropped field":  []byte(`{"user":` + names(700_000) + `}`),
		"names of a wrong type":     []byte(`{"model":` + names(700_000) + `}`),
		"names of a wrong role":     []byte(`{"messages":[{"role":` + names(700_000) + `}]}`),
		"names of a stop":           []byte(`{"stop":[` + names(700_000) + `]}`),
		"names after broken syntax": []byte(`{"model"::` + names(700_000) + `}`),
	} {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		_, problem := parseChat(body, manyMessages)
		runtime.ReadMemStats(&after)
		if problem == nil {
			t.Errorf("%s: accepted", name)
		}
		if used := after.TotalAlloc - before.TotalAlloc; used > 2_000_000 {
			t.Errorf("%s: %d bytes were allocated", name, used)
		}
	}
}
