package bifrost

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"

	"github.com/rtlbd/bdrouter/apps/core/internal/aigateway"
)

// endMarker is the data of the last event of a complete stream. Bifrost leaves it out after
// an error (CT-05, CT-06).
const endMarker = "[DONE]"

// ChatStream implements aigateway.ChatStreamer.
//
// Bifrost answers when the provider has sent its first output (CT-05). A failure before that
// is an ordinary error answer: 504 when the provider did not answer at all, and 500 when it
// sent headers and then nothing (CT-09).
func (c *Client) ChatStream(ctx context.Context, r aigateway.ChatRequest) (aigateway.ChatStream, error) {
	p, refused := c.prepare(r, true)
	if refused != nil {
		return nil, refused
	}
	ctx, cancel := context.WithCancel(ctx)
	response, err := c.open(ctx, http.MethodPost, chatPath, p.header(), p.body) //nolint:bodyclose // stream.Close closes it
	if err != nil {
		cancel()
		return nil, failureOf(answer{}, err, r.Purpose)
	}
	s := &stream{body: response.Body, cancel: cancel, events: newEventReader(response.Body, c.maxResponseBytes)}
	mediaType, _, _ := mime.ParseMediaType(response.Header.Get("Content-Type"))
	if response.StatusCode == http.StatusOK && mediaType == "text/event-stream" {
		return s, nil
	}
	defer func() { _ = s.Close() }()
	a, err := c.read(response)
	if failure := failureOf(a, err, r.Purpose); failure != nil {
		return nil, failure
	}
	return nil, outcomeUnknown(response.StatusCode) // a success, but not a stream
}

// stream implements aigateway.ChatStream. Every chunk is decoded, and only the fields of
// streamChunk go on from here: no byte of Bifrost reaches the caller.
type stream struct {
	body   io.ReadCloser
	cancel context.CancelFunc
	events *eventReader

	// The finish reason and the usage are kept until the end is known, because a provider may
	// report usage early and more than once, and Bifrost may give the reason before the usage.
	served   aigateway.ServedRoute
	finished bool
	reason   string
	usage    *aigateway.Usage

	ready []aigateway.StreamEvent // what Next returns before err
	err   error                   // how the stream ended
}

// streamChunk lists the fields of a chunk that Core reads, as chatResponse does.
type streamChunk struct {
	Error   json.RawMessage `json:"error"` // only in an error event
	Choices []struct {
		Index int64 `json:"index"`
		Delta struct {
			Content string `json:"content"`
			Refusal string `json:"refusal"`
			// Only the first piece of a call has the id, the type and the name (CT-30).
			ToolCalls []struct {
				Index int `json:"index"`
				toolCall
			} `json:"tool_calls"`
		} `json:"delta"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Usage       *usage      `json:"usage"`
	ExtraFields extraFields `json:"extra_fields"`
}

// Next implements aigateway.ChatStream.
func (s *stream) Next() (aigateway.StreamEvent, error) {
	for {
		if len(s.ready) > 0 {
			next := s.ready[0]
			s.ready = s.ready[1:]
			return next, nil
		}
		if s.err != nil {
			return nil, s.err
		}
		s.advance()
	}
}

// Close implements aigateway.ChatStream. It cancels first, so that closing the body does not
// wait for anything.
func (s *stream) Close() error {
	s.cancel()
	_ = s.body.Close()
	return nil
}

// advance handles one event of Bifrost.
func (s *stream) advance() {
	e, err := s.events.next()
	switch {
	case err != nil:
		// The connection broke, or it ended in order but without the end marker, which
		// Bifrost never does.
		s.fail(outcomeUnknown(http.StatusOK))
	case string(e.data) == endMarker:
		s.finished = true
		s.report()
		s.err = io.EOF
	default:
		s.decode(e)
	}
}

func (s *stream) decode(e event) {
	var chunk streamChunk
	err := json.Unmarshal(e.data, &chunk)
	var syntax *json.SyntaxError
	if errors.As(err, &syntax) {
		s.fail(outcomeUnknown(http.StatusOK))
		return
	}
	// An error comes with or without the event name, depending on where in Bifrost it began.
	if e.name == "error" || len(chunk.Error) > 0 && !bytes.Equal(chunk.Error, []byte("null")) {
		s.fail(classifyEvent(e.data))
		return
	}
	if err != nil {
		s.fail(outcomeUnknown(http.StatusOK))
		return
	}
	used := chunk.Usage.normalized()
	if chunk.ExtraFields.capNotEnforced() {
		s.err = capNotEnforced(http.StatusOK, used)
		return
	}
	if served := aigateway.ServedRoute(chunk.ExtraFields.RoutingInfo); served.Provider != "" {
		s.served = served
	}
	if used != nil {
		s.usage = used
	}
	for _, choice := range chunk.Choices {
		if choice.Index != 0 {
			continue // Core asks for one choice
		}
		delta := aigateway.Delta{Content: choice.Delta.Content, Refusal: choice.Delta.Refusal}
		for _, call := range choice.Delta.ToolCalls {
			if call.Type != "" && call.Type != function {
				s.fail(outcomeUnknown(http.StatusOK)) // as decodeCalls
				return
			}
			delta.ToolCalls = append(delta.ToolCalls, aigateway.ToolCallDelta{
				Index: call.Index, ID: call.ID, Name: call.Function.Name, Arguments: call.Function.Arguments})
		}
		if delta.Content != "" || delta.Refusal != "" || delta.ToolCalls != nil {
			s.ready = append(s.ready, delta)
		}
		if choice.FinishReason != "" {
			s.finished, s.reason = true, choice.FinishReason
		}
	}
	if len(s.ready) == 0 {
		s.ready = append(s.ready, aigateway.Progress{})
	}
}

// fail ends the stream with an error. When the model had finished before, its usage is
// complete and must not get lost with the rest; the billed usage of the error replaces it.
func (s *stream) fail(err *aigateway.Error) {
	if s.finished && s.usage != nil && err.BilledUsage == nil && err.Reason != aigateway.ReasonCapNotEnforced {
		s.report()
	}
	s.err = err
}

// report makes the finish reason and the usage the next events. A provider that gave no
// reason leaves it empty, as in an answer that is not streamed.
func (s *stream) report() {
	s.ready = append(s.ready, aigateway.Finish{Reason: s.reason, Served: s.served})
	if s.usage != nil {
		s.ready = append(s.ready, aigateway.StreamUsage{Usage: *s.usage})
	}
}
