package mockupstream

import (
	"net/http"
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
	if r := chat(t, srv, d.String(), streaming); r.status != http.StatusBadRequest {
		t.Errorf("a tool call in a stream: status %d", r.status)
	}
	if r := chat(t, srv, `[[mock:{"status":500,"tool_call":{"name":"find"}}]]`, nil); r.status != http.StatusBadRequest {
		t.Errorf("a tool call in an error: status %d", r.status)
	}
}
