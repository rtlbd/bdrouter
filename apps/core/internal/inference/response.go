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
	choice := chatChoice{Message: answerMessage{Role: "assistant", Content: r.Content, Refusal: r.Refusal}}
	if r.FinishReason != "" {
		choice.FinishReason = &r.FinishReason
	}
	c := chatCompletion{
		ID: "chatcmpl-" + requestID.String(), Object: "chat.completion", Created: now.Unix(), Model: model,
		Choices: []chatChoice{choice},
	}
	if usage == nil {
		return c
	}
	c.Usage = &chatUsage{
		PromptTokens: usage.InputTokens, CompletionTokens: usage.OutputTokens, TotalTokens: usage.TotalTokens,
	}
	if usage.CachedReadTokens > 0 {
		c.Usage.PromptDetails = &promptDetails{usage.CachedReadTokens}
	}
	if usage.ReasoningTokens > 0 {
		c.Usage.CompletionDetails = &completionDetails{usage.ReasoningTokens}
	}
	return c
}
