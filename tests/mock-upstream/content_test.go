package mockupstream

import (
	"net/http"
	"strings"
	"testing"
)

func TestErrorMessage(t *testing.T) {
	srv := start(t, Options{})
	const message = "quoted text"
	for _, d := range []Directive{
		{Status: 400, ErrorMessage: message},
		{Scenario: RateLimit, ErrorMessage: message},
	} {
		if got := decode[errorEnvelope](t, chat(t, srv, d.String(), nil).body).Error.Message; got != message {
			t.Errorf("%s: message %q", d, got)
		}
	}
	d := Directive{Scenario: MidstreamError, Chunks: ptr(0), ErrorMessage: message}
	if r := chat(t, srv, d.String(), streaming); r.body != `data: {"error":{"code":null,"message":"quoted text","param":null,"type":"server_error"}}`+"\n\n" {
		t.Errorf("stream: %q", r.body)
	}
	if r := chat(t, srv, `[[mock:{"error_message":"idle"}]]`, nil); r.status != http.StatusBadRequest {
		t.Errorf("a message without an error: status %d", r.status)
	}
}

func TestToolCall(t *testing.T) {
	srv := start(t, Options{})
	d := Directive{ToolCall: &ToolCall{Name: "find", Arguments: `{"q":"x"}`}}
	r := chat(t, srv, d.String(), nil)
	choice := decode[struct {
		Choices []struct {
			FinishReason string `json:"finish_reason"`
			Message      struct {
				Content   *string `json:"content"`
				ToolCalls []struct {
					Function ToolCall `json:"function"`
				} `json:"tool_calls"`
			} `json:"message"`
		} `json:"choices"`
	}](t, r.body).Choices[0]
	if choice.FinishReason != "tool_calls" || choice.Message.Content != nil ||
		len(choice.Message.ToolCalls) != 1 || choice.Message.ToolCalls[0].Function != *d.ToolCall {
		t.Errorf("body %s", r.body)
	}
	if r := chat(t, srv, `[[mock:{"status":500,"tool_call":{"name":"find"}}]]`, nil); r.status != http.StatusBadRequest {
		t.Errorf("a tool call in an error: status %d", r.status)
	}
}

// answerWithCalls is what the tests below read of an answer or of an event.
type answerWithCalls struct {
	Choices []struct {
		FinishReason   *string `json:"finish_reason"`
		Message, Delta struct {
			Content   *string `json:"content"`
			ToolCalls []struct {
				Index    *int     `json:"index"`
				ID       string   `json:"id"`
				Type     string   `json:"type"`
				Function ToolCall `json:"function"`
			} `json:"tool_calls"`
		}
	} `json:"choices"`
}

var twoCalls = []ToolCall{{Name: "find", Arguments: `{"q":"\u5317 é"}`}, {Name: "read", Arguments: "{}"}}

func TestSeveralToolCalls(t *testing.T) {
	srv := start(t, Options{})
	d := Directive{ToolCalls: twoCalls, Chunks: ptr(1)}
	message := decode[answerWithCalls](t, chat(t, srv, d.String(), nil).body).Choices[0].Message
	if message.Content == nil || *message.Content != "mock-1 " || len(message.ToolCalls) != 2 {
		t.Fatalf("message %+v", message)
	}
	for i, call := range message.ToolCalls {
		if call.ID != callID(i) || call.Function != twoCalls[i] {
			t.Errorf("call %d: %+v", i, call)
		}
	}
}

func TestToolCallsInAStream(t *testing.T) {
	srv := start(t, Options{})
	for name, test := range map[string]struct {
		directive Directive
		text      string
		complete  bool
	}{
		"calls only":        {Directive{ToolCalls: twoCalls}, "", true},
		"text before calls": {Directive{ToolCalls: twoCalls, Chunks: ptr(2)}, "mock-1 mock-2 ", true},
		"cut":               {Directive{ToolCalls: twoCalls, Scenario: MidstreamError, ErrorMode: ErrorEnd}, "", false},
	} {
		t.Run(name, func(t *testing.T) {
			var text, finish string
			got := make([]ToolCall, 2)
			pieces := 0
			for _, data := range events(t, chat(t, srv, test.directive.String(), streaming).body) {
				if data == "[DONE]" {
					continue
				}
				for _, choice := range decode[answerWithCalls](t, data).Choices {
					if choice.FinishReason != nil {
						finish = *choice.FinishReason
					}
					if choice.Delta.Content != nil {
						text += *choice.Delta.Content
					}
					for _, call := range choice.Delta.ToolCalls {
						i := *call.Index
						if first := got[i] == (ToolCall{}); first != (call.ID == callID(i)) || first != (call.Function.Name != "") {
							t.Errorf("piece %+v", call)
						}
						got[i].Name += call.Function.Name
						got[i].Arguments += call.Function.Arguments
						pieces++
					}
				}
			}
			if text != test.text || pieces < 5 {
				t.Errorf("text %q, %d pieces", text, pieces)
			}
			if complete := got[0] == twoCalls[0] && got[1] == twoCalls[1]; complete != test.complete {
				t.Errorf("calls %+v", got)
			}
			if (finish == "tool_calls") != test.complete {
				t.Errorf("finish reason %q", finish)
			}
		})
	}
}

func TestToolCallsThatCannotBeScripted(t *testing.T) {
	srv := start(t, Options{})
	for _, inline := range []string{
		`[[mock:{"tool_call":{"name":"a"},"tool_calls":[{"name":"b"}]}]]`,
		`[[mock:{"tool_calls":[{"name":"b"}],"refusal":true}]]`,
		`[[mock:{"tool_calls":[{"name":"b"}],"finish_with_content":true,"chunks":1}]]`,
		`[[mock:{"tool_calls":[{"name":"b"}],"scenario":"hang"}]]`,
	} {
		if r := chat(t, srv, inline, streaming); r.status != http.StatusBadRequest || !strings.Contains(r.body, "mock_script_error") {
			t.Errorf("%s: status %d", inline, r.status)
		}
	}
}
