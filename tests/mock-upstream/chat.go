package mockupstream

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
)

// created is a fixed timestamp: responses must not depend on the clock.
const created = 1_767_225_600 // 2026-01-01T00:00:00Z

// Model names listed by GET /v1/models. Any other model name is accepted too.
const (
	ChatModel      = "mock-chat-1"
	EmbeddingModel = "mock-embed-1"
)

func modelList() object {
	var data []object
	for _, id := range []string{ChatModel, EmbeddingModel} {
		data = append(data, object{"id": id, "object": "model", "created": created, "owned_by": "mock-upstream"})
	}
	return object{"object": "list", "data": data}
}

// chatCall holds the fields of a chat completion request that the mock reads.
type chatCall struct {
	Model    string `json:"model"`
	Messages []struct {
		Role    string      `json:"role"`
		Content textContent `json:"content"`
	} `json:"messages"`
	Stream        bool `json:"stream"`
	StreamOptions struct {
		IncludeUsage bool `json:"include_usage"`
	} `json:"stream_options"`
	MaxTokens           *int64 `json:"max_tokens"`
	MaxCompletionTokens *int64 `json:"max_completion_tokens"`
}

// textContent is message content: a string, or a list of parts of which only
// the text parts matter here.
type textContent string

func (c *textContent) UnmarshalJSON(b []byte) error {
	var parts []struct {
		Text string `json:"text"`
	}
	if json.Unmarshal(b, &parts) == nil {
		var all strings.Builder
		for _, p := range parts {
			all.WriteString(p.Text)
			all.WriteByte('\n')
		}
		*c = textContent(all.String())
		return nil
	}
	return json.Unmarshal(b, (*string)(c))
}

// script looks at the last user message only, so that a directive in the
// history of a conversation is not executed again.
func (c *chatCall) script() (json.RawMessage, error) {
	for i := len(c.Messages) - 1; i >= 0; i-- {
		if c.Messages[i].Role == "user" {
			return findDirective(string(c.Messages[i].Content))
		}
	}
	return nil, nil
}

func (c *chatCall) answer(w http.ResponseWriter, r *http.Request, d Directive, attempt int) error {
	id := fmt.Sprintf("chatcmpl-mock-%s-%d", d.ID, attempt)
	if c.Stream {
		return c.stream(w, r, d, id)
	}
	if d.FinishWithContent || d.Refusal {
		return writeJSON(w, http.StatusBadRequest,
			errorBody("mock_script_error", "", "finish_with_content and refusal need a streaming request"))
	}
	usage, finishReason := c.usage(d)
	message := object{"role": "assistant", "content": content(d.chunks()), "refusal": nil}
	if calls := d.calls(); len(calls) > 0 {
		finishReason = "tool_calls"
		if d.chunks() == 0 {
			message["content"] = nil
		}
		var list []object
		for i, call := range calls {
			list = append(list, object{"id": callID(i), "type": "function",
				"function": object{"name": call.Name, "arguments": call.Arguments}})
		}
		message["tool_calls"] = list
	}
	body := object{
		"id": id, "object": "chat.completion", "created": created, "model": c.Model,
		"choices": []object{{
			"index":         0,
			"message":       message,
			"logprobs":      nil,
			"finish_reason": finishReason,
		}},
	}
	if d.Scenario != MissingUsage {
		body["usage"] = usage
	}
	return answerUnary(w, r, d, body)
}

// usage returns the usage object and the finish reason that goes with it.
func (c *chatCall) usage(d Directive) (object, string) {
	u := Usage{}
	if d.Usage != nil {
		u = *d.Usage
	}
	limit := c.MaxCompletionTokens
	if limit == nil {
		limit = c.MaxTokens
	}
	prompt, completion := valueOr(u.Prompt, defaultPromptTokens), valueOr(u.Completion, defaultCompletionTokens)
	// Reasoning tokens are a part of the completion tokens. Only a script that sets
	// both numbers itself can report more of them.
	reasoning := valueOr(u.Reasoning, 0)
	if u.Completion == nil {
		completion = max(completion, reasoning)
	}
	finishReason := "stop"
	switch {
	case limit == nil:
	case d.Scenario == IgnoresCap:
		if u.Completion == nil {
			completion = max(2**limit, reasoning)
		}
	case completion > *limit:
		completion, finishReason = *limit, "length"
		reasoning = min(reasoning, completion)
	}
	promptDetails := object{"cached_tokens": valueOr(u.Cached, 0), "audio_tokens": 0}
	if u.CacheWrite != nil {
		promptDetails["cache_write_tokens"] = *u.CacheWrite
	}
	usage := object{
		"prompt_tokens":             prompt,
		"completion_tokens":         completion,
		"total_tokens":              prompt + completion,
		"prompt_tokens_details":     promptDetails,
		"completion_tokens_details": object{"reasoning_tokens": reasoning, "audio_tokens": 0},
	}
	if d.UsageCost != nil {
		usage["cost"] = *d.UsageCost
	}
	return usage, finishReason
}

// stream sends the completion as server-sent events. The first content chunk
// also carries the role. As with OpenAI, usage is sent only on request, in a
// chunk of its own without choices, and is null in every chunk before it.
func (c *chatCall) stream(w http.ResponseWriter, r *http.Request, d Directive, id string) error {
	if d.Scenario == Hang && d.HangAfterChunks == nil {
		return hang(r.Context())
	}
	if w.Header().Get("Content-Type") == "" {
		w.Header().Set("Content-Type", "text/event-stream")
	}
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	flusher := http.NewResponseController(w)
	if err := flusher.Flush(); err != nil {
		return err
	}

	first := true
	send := func(event any) error {
		if !first {
			if err := wait(r.Context(), d.chunkDelay()); err != nil {
				return err
			}
		}
		first = false
		data, isText := event.(string)
		if !isText {
			b, err := json.Marshal(event)
			if err != nil {
				return err
			}
			data = string(b)
		}
		if _, err := fmt.Fprintf(w, "data: %s\n\n", data); err != nil {
			return err
		}
		return flusher.Flush()
	}
	chunk := func(choices ...object) object {
		if choices == nil {
			choices = []object{} // The usage chunk has an empty list, not null.
		}
		o := object{
			"id": id, "object": "chat.completion.chunk", "created": created, "model": c.Model,
			"choices": choices,
		}
		if c.StreamOptions.IncludeUsage && d.Scenario != MissingUsage {
			o["usage"] = nil
		}
		return o
	}

	usage, finishReason := c.usage(d)
	finish := chunk(object{"index": 0, "delta": object{}, "finish_reason": finishReason})
	contentChunks := d.chunks()
	if d.Scenario == Hang {
		contentChunks = *d.HangAfterChunks
	}
	field := "content"
	if d.Refusal {
		field = "refusal"
	}
	var deltas []object
	for i := range contentChunks {
		deltas = append(deltas, object{field: word(i)})
	}
	if calls := d.calls(); len(calls) > 0 {
		finish = chunk(object{"index": 0, "delta": object{}, "finish_reason": "tool_calls"})
		deltas = append(deltas, callDeltas(calls)...)
		if d.Scenario == MidstreamError {
			deltas = deltas[:len(deltas)-1]
		}
	}
	for i, delta := range deltas {
		if i == 0 {
			delta["role"] = "assistant"
		}
		choice := object{"index": 0, "delta": delta, "finish_reason": nil}
		if d.FinishWithContent && i == len(deltas)-1 {
			choice["finish_reason"] = finishReason
		}
		event := chunk(choice)
		if d.ChunkUsage && c.StreamOptions.IncludeUsage {
			prompt, completion := usage["prompt_tokens"].(int64), int64(i+1)
			event["usage"] = object{"prompt_tokens": prompt, "completion_tokens": completion, "total_tokens": prompt + completion}
		}
		if err := send(event); err != nil {
			return err
		}
	}
	switch {
	case d.Scenario == Hang:
		if d.HangAfterFinish {
			if err := send(finish); err != nil {
				return err
			}
		}
		return hang(r.Context())
	case d.Scenario == MidstreamError && d.ErrorMode == ErrorDrop:
		return errDrop
	case d.Scenario == MidstreamError && d.ErrorMode == ErrorEnd:
		return nil
	case d.Scenario == MidstreamError:
		return send(errorBody("server_error", "", cmp.Or(d.ErrorMessage, "The mock was scripted to fail in mid-stream.")))
	}

	if !d.FinishWithContent {
		if err := send(finish); err != nil {
			return err
		}
	}
	if c.StreamOptions.IncludeUsage && d.Scenario != MissingUsage {
		last := chunk()
		last["usage"] = usage
		if err := send(last); err != nil {
			return err
		}
	}
	return send("[DONE]")
}

func callID(i int) string { return fmt.Sprintf("call-mock-%d", i+1) }

// pieceOfArguments is the number of characters in one streamed piece of arguments.
const pieceOfArguments = 5

// callDeltas are the deltas of a stream that calls functions: for each call one with
// its id and its name, and then the arguments in pieces, which only the index names.
func callDeltas(calls []ToolCall) []object {
	var deltas []object
	add := func(call object) { deltas = append(deltas, object{"tool_calls": []object{call}}) }
	for i, call := range calls {
		add(object{"index": i, "id": callID(i), "type": "function",
			"function": object{"name": call.Name, "arguments": ""}})
		for piece := range slices.Chunk([]rune(call.Arguments), pieceOfArguments) {
			add(object{"index": i, "function": object{"arguments": string(piece)}})
		}
	}
	return deltas
}

func word(i int) string { return fmt.Sprintf("mock-%d ", i+1) }

// content is the text that a stream of n content chunks adds up to.
func content(n int) string {
	var b strings.Builder
	for i := range n {
		b.WriteString(word(i))
	}
	return b.String()
}
