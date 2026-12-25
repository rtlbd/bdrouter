package inference

import (
	"time"

	"github.com/google/uuid"

	"github.com/rtlbd/bdrouter/apps/core/internal/aigateway"
)

type chatCompletion struct {
	ID      string       `json:"id"`
	Object  string       `json:"object"`
	Created int64        `json:"created"`
	Model   string       `json:"model"`
	Choices []chatChoice `json:"choices"`
	Usage   *chatUsage   `json:"usage,omitempty"`
}

type chatChoice struct {
	Index        int           `json:"index"`
	Message      answerMessage `json:"message"`
	FinishReason *string       `json:"finish_reason"`
}

type answerMessage struct {
	Role    string  `json:"role"`
	Content *string `json:"content"`
	Refusal *string `json:"refusal,omitempty"`

	ToolCalls []answerCall `json:"tool_calls,omitempty"`
}

type answerCall struct {
	ID       string       `json:"id"`
	Type     string       `json:"type"`
	Function answerCallOf `json:"function"`
}

// answerCallOf is the function of a call, or of a piece of one. Clients put the arguments together, so they
// are there also when they are empty.
type answerCallOf struct {
	Name      string `json:"name,omitempty"`
	Arguments string `json:"arguments"`
}

type chatUsage struct {
	PromptTokens      int64              `json:"prompt_tokens"`
	CompletionTokens  int64              `json:"completion_tokens"`
	TotalTokens       int64              `json:"total_tokens"`
	PromptDetails     *promptDetails     `json:"prompt_tokens_details,omitempty"`
	CompletionDetails *completionDetails `json:"completion_tokens_details,omitempty"`
}

type promptDetails struct {
	CachedTokens int64 `json:"cached_tokens"`
}

type completionDetails struct {
	ReasoningTokens int64 `json:"reasoning_tokens"`
}

// encodeChat builds the answer from Core's own fields. Whatever else the gateway sent
// cannot appear in it. Usage is nil when it is not known.
func encodeChat(requestID uuid.UUID, model string, now time.Time, r aigateway.ChatResponse, usage *aigateway.Usage) chatCompletion {
	choice := chatChoice{Message: answerMessage{Role: "assistant", Content: r.Content}}
	if r.Refusal != nil && *r.Refusal != "" {
		choice.Message.Refusal = r.Refusal
	}
	for _, call := range r.ToolCalls {
		choice.Message.ToolCalls = append(choice.Message.ToolCalls,
			answerCall{call.ID, "function", answerCallOf{call.Name, call.Arguments}})
	}
	if r.FinishReason != "" {
		choice.FinishReason = &r.FinishReason
	}
	c := chatCompletion{
		ID: "chatcmpl-" + requestID.String(), Object: "chat.completion", Created: now.Unix(), Model: model,
		Choices: []chatChoice{choice},
	}
	if usage != nil {
		c.Usage = encodeUsage(*usage)
	}
	return c
}

func encodeUsage(usage aigateway.Usage) *chatUsage {
	u := chatUsage{
		PromptTokens: usage.InputTokens, CompletionTokens: usage.OutputTokens, TotalTokens: usage.TotalTokens,
	}
	if usage.CachedReadTokens > 0 {
		u.PromptDetails = &promptDetails{usage.CachedReadTokens}
	}
	if usage.ReasoningTokens > 0 {
		u.CompletionDetails = &completionDetails{usage.ReasoningTokens}
	}
	return &u
}

// chatChunk is one event of a streamed answer.
type chatChunk struct {
	ID      string        `json:"id"`
	Object  string        `json:"object"`
	Created int64         `json:"created"`
	Model   string        `json:"model"`
	Choices []chunkChoice `json:"choices"`
	Usage   *chatUsage    `json:"usage,omitempty"`
}

type chunkChoice struct {
	Index        int          `json:"index"`
	Delta        messageDelta `json:"delta"`
	FinishReason *string      `json:"finish_reason"`
}

type messageDelta struct {
	Role    string `json:"role,omitempty"`
	Content string `json:"content,omitempty"`
	Refusal string `json:"refusal,omitempty"`

	ToolCalls []callDelta `json:"tool_calls,omitempty"`
}

// callDelta is a piece of a call. Only the first one of an index has the id, the type and the name.
type callDelta struct {
	Index    int          `json:"index"`
	ID       string       `json:"id,omitempty"`
	Type     string       `json:"type,omitempty"`
	Function answerCallOf `json:"function"`
}

// chunks builds the events of one answer from Core's own fields, like encodeChat.
type chunks struct {
	head chatChunk
	role string // of the next choice: only the first one names it
}

func newChunks(requestID uuid.UUID, model string, now time.Time) chunks {
	return chunks{
		head: chatChunk{ID: "chatcmpl-" + requestID.String(), Object: "chat.completion.chunk", Created: now.Unix(), Model: model},
		role: "assistant",
	}
}

func (c *chunks) choice(delta messageDelta, finishReason *string) chatChunk {
	delta.Role, c.role = c.role, ""
	chunk := c.head
	chunk.Choices = []chunkChoice{{Delta: delta, FinishReason: finishReason}}
	return chunk
}

func (c *chunks) delta(d aigateway.Delta) chatChunk {
	delta := messageDelta{Content: d.Content, Refusal: d.Refusal}
	for _, piece := range d.ToolCalls {
		call := callDelta{Index: piece.Index, ID: piece.ID, Function: answerCallOf{piece.Name, piece.Arguments}}
		if piece.ID != "" {
			call.Type = "function"
		}
		delta.ToolCalls = append(delta.ToolCalls, call)
	}
	return c.choice(delta, nil)
}

func (c *chunks) finish(reason string) chatChunk { return c.choice(messageDelta{}, &reason) }

// usage is the last event, for a customer who asked for it. It has no choice.
func (c *chunks) usage(u aigateway.Usage) chatChunk {
	chunk := c.head
	chunk.Choices, chunk.Usage = []chunkChoice{}, encodeUsage(u)
	return chunk
}
