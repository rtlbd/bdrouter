//go:build gateway

package bifrost

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/rtlbd/bdrouter/apps/core/internal/aigateway"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
)

// The streams and the evidence of the pinned Bifrost. Like pinned_test.go, started by
// tests/adapter.

// run makes a streaming call and reads it to the end. An error is either that of the call or
// that of the stream.
func run(t *testing.T, c *Client, call aigateway.ChatRequest) ([]aigateway.StreamEvent, error) {
	t.Helper()
	s, err := c.ChatStream(t.Context(), call)
	if err != nil {
		return nil, err
	}
	return drain(t, s)
}

// text joins the text of the events and returns the others.
func text(events []aigateway.StreamEvent) (content string, rest []aigateway.StreamEvent) {
	for _, e := range events {
		if d, ok := e.(aigateway.Delta); ok {
			content += d.Content + d.Refusal
		} else {
			rest = append(rest, e)
		}
	}
	return content, rest
}

func TestPinnedStream(t *testing.T) {
	c := pinned(t)
	served := aigateway.ServedRoute{Provider: "mock-upstream", Model: "mock-chat-1"}
	stop := aigateway.Finish{Reason: "stop", Served: served}
	usage := func(u aigateway.Usage) aigateway.StreamUsage { return aigateway.StreamUsage{Usage: u} }
	const three = "mock-1 mock-2 mock-3 "

	t.Run("complete", func(t *testing.T) {
		full := usage(aigateway.Usage{InputTokens: 1000, CachedReadTokens: 200, CachedWriteTokens: 50, OutputTokens: 500, ReasoningTokens: 30, TotalTokens: 1500})
		standard := usage(aigateway.Usage{InputTokens: 20, OutputTokens: 10, TotalTokens: 30})
		for directive, want := range map[string]struct {
			content string
			rest    []aigateway.StreamEvent
		}{
			`"usage":{"prompt":1000,"completion":500,"cached":200,"reasoning":30,"cache_write":50},"usage_cost":0.5,"headers":{"X-Custom":"` + marker + `"}`: {three, []aigateway.StreamEvent{stop, full}},
			`"chunk_usage":true`:                  {three, []aigateway.StreamEvent{stop, standard}},
			`"finish_with_content":true`:          {three, []aigateway.StreamEvent{stop, standard}},
			`"refusal":true`:                      {three, []aigateway.StreamEvent{stop, standard}},
			`"chunks":0`:                          {"", []aigateway.StreamEvent{stop, standard}},
			`"usage":{"completion":2000}`:         {three, []aigateway.StreamEvent{aigateway.Finish{Reason: "length", Served: served}, usage(aigateway.Usage{InputTokens: 20, OutputTokens: 1000, TotalTokens: 1020})}},
			`"scenario":"ignores_cap"`:            {three, []aigateway.StreamEvent{stop, usage(aigateway.Usage{InputTokens: 20, OutputTokens: 2000, TotalTokens: 2020})}},
			`"scenario":"missing_usage"`:          {three, []aigateway.StreamEvent{stop, usage(aigateway.Usage{})}},
			`"usage":{"prompt":0,"completion":0}`: {three, []aigateway.StreamEvent{stop, usage(aigateway.Usage{})}},
			// Heartbeats come in the pauses.
			`"chunks":2,"chunk_delay_ms":2500`: {"mock-1 mock-2 ", []aigateway.StreamEvent{stop, standard}},
		} {
			call := scripted(directive)
			events, err := run(t, c, call)
			content, rest := text(events)
			if !errors.Is(err, io.EOF) || content != want.content || !reflect.DeepEqual(rest, want.rest) {
				t.Errorf("%s: got %q %+v, %v\nwant %+v", directive, content, rest, err, want.rest)
			}
			if refused := events[0]; strings.Contains(directive, "refusal") && !reflect.DeepEqual(refused, aigateway.Delta{Refusal: "mock-1 "}) {
				t.Errorf("refusal: got %+v", refused)
			}
			requests := upstream(t, call.AttemptID.String())
			if len(requests) != 1 {
				t.Fatalf("%s: %d upstream requests", directive, len(requests))
			}
			var body struct {
				Stream        bool
				StreamOptions struct {
					IncludeUsage bool `json:"include_usage"`
				} `json:"stream_options"`
				Cap int64 `json:"max_completion_tokens"`
			}
			if err := json.Unmarshal([]byte(requests[0].Body), &body); err != nil || !body.Stream || !body.StreamOptions.IncludeUsage || body.Cap != 1000 {
				t.Errorf("%s: the provider got %s", directive, requests[0].Body)
			}
		}
	})

	// A negative count of a stream is lost in Bifrost: it keeps the largest count that it saw.
	t.Run("negative count", func(t *testing.T) {
		events, err := run(t, c, scripted(`"usage":{"prompt":-10,"completion":5}`))
		if _, rest := text(events); !errors.Is(err, io.EOF) || !reflect.DeepEqual(rest, []aigateway.StreamEvent{stop, usage(aigateway.Usage{OutputTokens: 5, TotalTokens: 5})}) {
			t.Errorf("got %+v, %v", rest, err)
		}
	})

	t.Run("failures", func(t *testing.T) {
		const caller, provider = aigateway.FaultCaller, aigateway.FaultProvider
		for _, test := range []struct {
			directive string
			model     string
			content   string
			want      aigateway.Error
		}{
			{directive: `"status":400`, want: aigateway.Error{FaultDomain: caller, UpstreamStatus: 400}},
			{directive: `"status":401`, want: aigateway.Error{FaultDomain: provider, Reason: aigateway.ReasonCredentials, UpstreamStatus: 502}},
			{directive: `"status":429`, want: aigateway.Error{FaultDomain: provider, Reason: aigateway.ReasonRateLimited, Retryable: true, UpstreamStatus: 429}},
			{directive: `"status":500`, want: aigateway.Error{FaultDomain: provider, Retryable: true, UpstreamStatus: 500}},
			{model: "mock-chat-2", want: aigateway.Error{FaultDomain: aigateway.FaultPolicy, Reason: aigateway.ReasonRouteRefused, UpstreamStatus: 403}},
			// Before the first output, a broken stream is an ordinary error answer.
			{directive: `"scenario":"midstream_error","error_mode":"event","chunks":0`, want: aigateway.Error{FaultDomain: provider, Retryable: true, UpstreamStatus: 502}},
			{directive: `"scenario":"midstream_error","error_mode":"drop","chunks":0`, want: aigateway.Error{FaultDomain: provider, Retryable: true, UpstreamStatus: 502}},
			{directive: `"scenario":"midstream_error","error_mode":"end","chunks":0`, want: aigateway.Error{FaultDomain: provider, Retryable: true, UpstreamStatus: 502}},
			// After it, it is an error event. Usage that the provider had reported is not in it.
			{directive: `"scenario":"midstream_error","error_mode":"event","error_message":"` + marker + `"`, content: three, want: aigateway.Error{FaultDomain: provider, Retryable: true, UpstreamStatus: 502}},
			{directive: `"scenario":"midstream_error","error_mode":"drop"`, content: three, want: aigateway.Error{FaultDomain: provider, Retryable: true, UpstreamStatus: 502}},
			{directive: `"scenario":"midstream_error","error_mode":"end"`, content: three, want: aigateway.Error{FaultDomain: provider, Retryable: true, UpstreamStatus: 502}},
			{directive: `"scenario":"midstream_error","error_mode":"end","chunk_usage":true`, content: three, want: aigateway.Error{FaultDomain: provider, Retryable: true, UpstreamStatus: 502}},
		} {
			call := scripted(test.directive)
			if test.model != "" {
				call.Route.Model = test.model
			}
			events, err := run(t, c, call)
			if content, rest := text(events); content != test.content || rest != nil || portError(err) != test.want {
				t.Errorf("%s: got %q %+v, %v, %+v\nwant %+v", test.directive, content, rest, err, portError(err), test.want)
			}
			if err != nil && strings.Contains(err.Error(), marker) {
				t.Errorf("text of the provider came through: %v", err)
			}
		}
	})

	t.Run("nothing is held back", func(t *testing.T) {
		began := time.Now()
		s, err := c.ChatStream(t.Context(), scripted(`"chunks":2,"chunk_delay_ms":1500,"first_byte_delay_ms":500`))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = s.Close() }()
		if opened := time.Since(began); opened < 500*time.Millisecond || opened > 1500*time.Millisecond {
			t.Errorf("the call returned after %s, want the first output", opened)
		}
		if e, err := s.Next(); !reflect.DeepEqual(e, aigateway.Delta{Content: "mock-1 "}) || time.Since(began) > 1500*time.Millisecond {
			t.Errorf("got %+v, %v after %s", e, err, time.Since(began))
		}
	})
}

// The stream has a timer of 2 s for the whole answer until the first output, and of 2 s
// between two outputs.
func TestPinnedStreamTimeout(t *testing.T) {
	c := pinned(t)
	idle := aigateway.Error{FaultDomain: aigateway.FaultProvider, Reason: aigateway.ReasonTimeout, Retryable: true}
	silent := idle
	silent.UpstreamStatus = 504
	for directive, want := range map[string]struct {
		content string
		err     aigateway.Error
	}{
		`"scenario":"hang"`:                       {"", silent},
		`"scenario":"hang","hang_after_chunks":0`: {"", aigateway.Error{FaultDomain: aigateway.FaultGateway, Retryable: true, UpstreamStatus: 500}},
	} {
		if events, err := run(t, c, scripted(directive)); len(events) != 0 || portError(err) != want.err {
			t.Errorf("%s: got %+v, %+v", directive, events, portError(err))
		}
	}

	t.Run("estimate", func(t *testing.T) {
		call := scripted(`"scenario":"hang","hang_after_chunks":2`)
		events, err := run(t, c, call)
		got := portError(err)
		used := got.BilledUsage
		got.BilledUsage = nil
		if content, _ := text(events); content != "mock-1 mock-2 " || got != idle {
			t.Errorf("got %+v, %+v", events, got)
		}
		if used == nil || !used.Estimated || used.InputTokens == 0 || used.OutputTokens == 0 {
			t.Fatalf("billed usage %+v", used)
		}
		// The log has the same.
		if row := terminal(t, pinnedEvidence(t), call.AttemptID); row.Succeeded || !reflect.DeepEqual(row.Usage, used) {
			t.Errorf("evidence %+v %+v, want %+v", row, row.Usage, used)
		}
	})
	t.Run("reported usage", func(t *testing.T) {
		_, err := run(t, c, scripted(`"scenario":"hang","hang_after_chunks":2,"chunk_usage":true`))
		if used := portError(err).BilledUsage; used == nil || *used != (aigateway.Usage{InputTokens: 20, OutputTokens: 2, TotalTokens: 22}) {
			t.Errorf("billed usage %+v, %v", used, err)
		}
	})
	t.Run("after the finish reason", func(t *testing.T) {
		events, err := run(t, c, scripted(`"scenario":"hang","hang_after_chunks":1,"hang_after_finish":true`))
		_, rest := text(events)
		want := []aigateway.StreamEvent{
			aigateway.Finish{Reason: "stop", Served: aigateway.ServedRoute{Provider: "mock-upstream", Model: "mock-chat-1"}}, aigateway.StreamUsage{},
		}
		if !errors.Is(err, io.EOF) || !reflect.DeepEqual(rest, want) {
			t.Errorf("got %+v, %v", rest, err)
		}
	})
}

func pinnedEvidence(t *testing.T) *Evidence {
	t.Helper()
	base, err := url.Parse(os.Getenv("TEST_GATEWAY_URL"))
	if err != nil {
		t.Fatal(err)
	}
	e, err := NewEvidence(config.GatewayEvidence{
		BaseURL:  base,
		Username: config.NewSecret(os.Getenv("TEST_ADMIN_USERNAME")), Password: config.NewSecret(os.Getenv("TEST_ADMIN_PASSWORD")),
	})
	if err != nil {
		t.Fatal(err)
	}
	return e
}

// terminal waits for the terminal record of a call that has ended.
func terminal(t *testing.T, e *Evidence, attempt uuid.UUID) aigateway.Evidence {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		found, err := e.FetchEvidence(t.Context(), attempt)
		if err != nil {
			t.Fatal(err)
		}
		if found.State == aigateway.EvidenceTerminal {
			return found
		}
		if time.Now().After(deadline) {
			t.Fatalf("no terminal record of %s after 20 s: %+v", attempt, found)
		}
	}
}

func TestPinnedEvidence(t *testing.T) {
	c, e := pinned(t), pinnedEvidence(t)
	served := aigateway.ServedRoute{Provider: "mock-upstream", Model: "mock-chat-1"}
	full := &aigateway.Usage{InputTokens: 1000, CachedReadTokens: 200, CachedWriteTokens: 50, OutputTokens: 500, ReasoningTokens: 30, TotalTokens: 1500}
	const reported = `"usage":{"prompt":1000,"completion":500,"cached":200,"reasoning":30,"cache_write":50}`

	want := map[uuid.UUID]aigateway.Evidence{}
	chat := func(directive string, row aigateway.Evidence) {
		call := scripted(directive)
		_, _ = c.Chat(t.Context(), call)
		row.State, row.Served = aigateway.EvidenceTerminal, served
		want[call.AttemptID] = row
	}
	stream := func(directive string, row aigateway.Evidence) {
		call := scripted(directive)
		_, _ = run(t, c, call)
		row.State, row.Served = aigateway.EvidenceTerminal, served
		want[call.AttemptID] = row
	}
	chat(reported, aigateway.Evidence{Succeeded: true, Usage: full})
	stream(reported, aigateway.Evidence{Succeeded: true, Usage: full})
	chat(`"scenario":"missing_usage"`, aigateway.Evidence{Succeeded: true})
	stream(`"scenario":"missing_usage"`, aigateway.Evidence{Succeeded: true})
	chat(`"status":400`, aigateway.Evidence{UpstreamStatus: 400})
	chat(`"status":500`, aigateway.Evidence{UpstreamStatus: 500, Retries: 1})
	chat(`"steps":[{"status":500}]`, aigateway.Evidence{Succeeded: true, Retries: 1, Usage: &aigateway.Usage{InputTokens: 20, OutputTokens: 10, TotalTokens: 30}})
	stream(`"scenario":"midstream_error"`, aigateway.Evidence{UpstreamStatus: 502})

	// Core leaves in the middle of a stream.
	left := scripted(`"chunks":50,"chunk_delay_ms":100`)
	s, err := c.ChatStream(t.Context(), left)
	if err != nil {
		t.Fatal(err)
	}
	for range 5 {
		if _, err := s.Next(); err != nil {
			t.Fatal(err)
		}
	}
	_ = s.Close()

	for attempt, row := range want {
		if got := terminal(t, e, attempt); !reflect.DeepEqual(got, row) {
			t.Errorf("got  %+v %+v\nwant %+v %+v", got, got.Usage, row, row.Usage)
		}
	}
	row := terminal(t, e, left.AttemptID)
	if row.Succeeded || row.UpstreamStatus != 499 || row.Usage == nil || !row.Usage.Estimated || row.Usage.OutputTokens < 5 {
		t.Errorf("cancelled: got %+v %+v", row, row.Usage)
	}

	t.Run("not yet", func(t *testing.T) {
		if found, err := e.FetchEvidence(t.Context(), ids.New()); err != nil || found != (aigateway.Evidence{State: aigateway.EvidenceNotFound}) {
			t.Errorf("a call that never was: %+v, %v", found, err)
		}
		call := scripted(`"first_byte_delay_ms":2000`)
		done := make(chan error, 1)
		go func() {
			_, err := c.Chat(context.Background(), call)
			done <- err
		}()
		time.Sleep(time.Second)
		if found, err := e.FetchEvidence(t.Context(), call.AttemptID); err != nil || found.State == aigateway.EvidenceTerminal {
			t.Errorf("a call that runs: %+v, %v", found, err)
		}
		if err := <-done; err != nil {
			t.Error(err)
		}
		// Bifrost writes a row some time after the answer. The next check stops PostgreSQL.
		terminal(t, e, call.AttemptID)
	})
	if health, err := e.EvidenceHealth(t.Context()); err != nil || health.DroppedRecords != 0 {
		t.Errorf("health: %+v, %v", health, err)
	}
	if e.failures != 0 || e.session.Reveal() == "" {
		t.Error("the session was refused")
	}

	wrong := pinnedEvidence(t)
	wrong.password = config.NewSecret("dev-only-another")
	for range 2 {
		if _, err := wrong.FetchEvidence(t.Context(), left.AttemptID); portError(err) != asked(401) {
			t.Errorf("wrong password: %v", err)
		}
	}
	if wrong.failures != 1 {
		t.Errorf("%d logins with a wrong password", wrong.failures)
	}
}

// Bifrost runs without its log. The answer to a lookup is a 404 then too.
func TestPinnedEvidenceWithoutLog(t *testing.T) {
	c, e := pinned(t), pinnedEvidence(t)
	call := scripted("")
	if _, err := c.Chat(t.Context(), call); err != nil {
		t.Fatal(err)
	}
	found, err := e.FetchEvidence(t.Context(), call.AttemptID)
	if portError(err) != asked(404) {
		t.Errorf("evidence: got %+v, %v", found, err)
	}
	if health, err := e.EvidenceHealth(t.Context()); portError(err) != asked(404) {
		t.Errorf("health: got %+v, %v", health, err)
	}
}

// PostgreSQL goes away under a running worker and comes back, and then Bifrost restarts.
// tests/adapter does each step when it finds the file with its name.
func TestPinnedEvidenceOutage(t *testing.T) {
	c, e := pinned(t), pinnedEvidence(t)
	step := func(name string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(os.Getenv("TEST_STEPS"), name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// until asks until the answer is an error, or until it is none.
	until := func(failing bool) error {
		t.Helper()
		for deadline := time.Now().Add(time.Minute); ; time.Sleep(50 * time.Millisecond) {
			found, err := e.FetchEvidence(t.Context(), ids.New())
			if err == nil && found.State != aigateway.EvidenceNotFound {
				t.Fatalf("evidence of a call that never was: %+v", found)
			}
			if (err != nil) == failing {
				return err
			}
			if time.Now().After(deadline) {
				t.Fatalf("no change within a minute, last %v", err)
			}
		}
	}
	_ = until(false)
	session := e.session.Reveal()
	if health, err := e.EvidenceHealth(t.Context()); err != nil || health.DroppedRecords != 0 {
		t.Fatalf("health before the outage: %+v, %v", health, err)
	}

	step("stop")
	err := until(true)
	var known *aigateway.Error
	if !errors.As(err, &known) || known.UpstreamStatus != 503 && known.UpstreamStatus != 0 {
		t.Errorf("without PostgreSQL: %v", err)
	}
	call := scripted("")
	if _, err := c.Chat(t.Context(), call); err != nil {
		t.Errorf("Bifrost does not serve without PostgreSQL: %v", err)
	}
	if _, err := e.EvidenceHealth(t.Context()); err == nil {
		t.Error("the counter can be read without PostgreSQL")
	}

	step("start")
	_ = until(false)
	if e.session.Reveal() != session {
		t.Error("the session was replaced although it was valid")
	}
	health, err := e.EvidenceHealth(t.Context())
	if err != nil || health.DroppedRecords != 1 {
		t.Errorf("health after the loss of one row: %+v, %v", health, err)
	}
	if found, err := e.FetchEvidence(t.Context(), call.AttemptID); err != nil || found.State != aigateway.EvidenceNotFound {
		t.Errorf("the lost row: %+v, %v", found, err)
	}

	step("restart")
	_ = until(true)
	_ = until(false)
	if health, err := e.EvidenceHealth(t.Context()); err != nil || health.DroppedRecords != 0 {
		t.Errorf("health after a restart: %+v, %v", health, err)
	}
}
