//go:build contract

package contract

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rtlbd/bdrouter/tests/contract/harness"
	mockupstream "github.com/rtlbd/bdrouter/tests/mock-upstream"
)

const (
	// dGrace is the time within which evidence must be readable once a request is
	// over: twice Bifrost's batch interval of 5 s. The design adds the interval to
	// its grace period (ARCHITECTURE 8.6); the rest is room for a busy machine.
	dGrace = 10 * time.Second
	// dPriced is a model with a price in the pinned datasheet, on a built-in provider.
	dPriced = "openai/gpt-4o"
	// dOnDisconnect is Bifrost's own policy, which the template leaves at cancel.
	dOnDisconnect = "/providers/mock-upstream/on_client_disconnect"
)

// dUsage is what the mock reports. The numbers are unlike any default or estimate.
func dUsage(prompt, completion int64) *mockupstream.Usage {
	return &mockupstream.Usage{Prompt: &prompt, Completion: &completion}
}

func dDetailedUsage() *mockupstream.Usage {
	usage := dUsage(1000, 80)
	usage.Cached, usage.Reasoning = new(int64(200)), new(int64(30))
	return usage
}

// dTokens is the usage of a response or of a log row in a form that can be
// compared: the detail fields Bifrost adds with a zero are left out.
func dTokens(usage any) any {
	fields, ok := usage.(map[string]any)
	if !ok {
		return nil
	}
	tokens := object{}
	for name, path := range map[string]string{
		"prompt": "prompt_tokens", "completion": "completion_tokens", "total": "total_tokens",
		"cached": "prompt_tokens_details.cached_tokens", "reasoning": "completion_tokens_details.reasoning_tokens",
		"estimation": "estimation",
	} {
		if v := harness.Lookup(fields, path); v != nil && v != 0.0 {
			tokens[name] = v
		}
	}
	return tokens
}

// dEvidence is the part of a log row that Core's evidence is made of.
func dEvidence(row harness.LogRow) object {
	evidence := object{"status": row.Get("status"), "tokens": dTokens(row.Get("token_usage"))}
	if row.Get("error_details") != nil {
		evidence["error_type"] = row.Get("error_details.error.type")
		evidence["error_status"] = row.Get("error_details.status_code")
	}
	return evidence
}

func dCount(tokens any, name string) int {
	n, _ := harness.Lookup(tokens, name).(float64)
	return int(n)
}

// dMoney hides the noise of floating-point addition.
func dMoney(v any) any {
	if amount, ok := v.(float64); ok {
		return math.Round(amount*1e9) / 1e9
	}
	return v
}

// dSendUntil sends a request and closes the connection after the given time. It
// says whether the response headers had arrived by then.
func dSendUntil(t *testing.T, s *harness.Stack, req harness.Request, d time.Duration) (headers bool, closedAt time.Time) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), d)
	defer cancel()
	stream, err := s.TryOpen(ctx, req)
	if err == nil {
		defer stream.Close()
		if _, err = stream.ReadAll(); err == nil {
			t.Fatalf("the response ended before the disconnect after %s", d)
		}
	}
	return stream != nil, time.Now()
}

// dLeave reads events until n of them were content and then disconnects.
func dLeave(t *testing.T, s *harness.Stack, req harness.Request, n int, wait time.Duration) (id, content string, closedAt time.Time) {
	t.Helper()
	stream := s.Open(t, req)
	for range n {
		event, err := stream.Next()
		if err != nil {
			t.Fatalf("read the stream: %v", err)
		}
		text, _ := event.JSON("choices.0.delta.content").(string)
		content += text
	}
	time.Sleep(wait)
	stream.Close()
	return stream.ID, content, time.Now()
}

// dUpstreamEnd waits until the mock knows how the request ended: cut off by its
// client, which is Bifrost, or answered completely.
func dUpstreamEnd(t *testing.T, s *harness.Stack, id string, since time.Time) (cancelled bool, after time.Duration) {
	t.Helper()
	record, ok := s.Mock.WaitRequest(t, id, 15*time.Second, func(r mockupstream.Record) bool {
		return r.ClientDisconnectedAt != nil || r.Finished
	})
	if !ok || record.ClientDisconnectedAt == nil {
		return false, 0
	}
	return true, record.ClientDisconnectedAt.Sub(since)
}

// dStatus is what a management route answers to a session.
func dStatus(t *testing.T, admin *harness.Admin, path string) int {
	t.Helper()
	return admin.Do(t, http.MethodGet, path, nil).Status
}

// dList returns the rows of a bulk query, and the answer.
func dList(t *testing.T, admin *harness.Admin, query url.Values) ([]map[string]any, *harness.Response) {
	t.Helper()
	resp := admin.Do(t, http.MethodGet, "/api/logs?"+query.Encode(), nil)
	var body struct {
		Logs []map[string]any `json:"logs"`
	}
	if err := json.Unmarshal(resp.Body, &body); err != nil {
		t.Fatalf("GET /api/logs: %v", err)
	}
	return body.Logs, resp
}

// dWindow selects the rows between two times, oldest first.
func dWindow(from, to time.Time) url.Values {
	return url.Values{
		"start_time": {from.UTC().Format(time.RFC3339Nano)}, "end_time": {to.UTC().Format(time.RFC3339Nano)},
		"order": {"asc"}, "limit": {"1000"},
	}
}

func dIDs(rows []map[string]any) []string {
	ids := []string{}
	for _, row := range rows {
		id, _ := row["id"].(string)
		ids = append(ids, id)
	}
	return ids
}

// TestD_CT07_LogRow: the log row of a request can be fetched by Core's attempt
// id, holds what settlement and reconciliation need, and is readable in time.
func TestD_CT07_LogRow(t *testing.T) {
	t.Parallel()
	r := harness.Record(t, "CT-07")
	priced := harness.BuiltInProvider("openai", "gpt-4o")
	s := harness.New(t, harness.Options{Patch: priced})
	admin := s.Admin(t)

	t.Run("rows", func(t *testing.T) {
		withModel := func(body map[string]any, model string) map[string]any {
			body["model"] = model
			return body
		}
		directive := mockupstream.Directive{Usage: dDetailedUsage()}
		chatTokens := object{"prompt": 1000, "completion": 80, "total": 1080, "cached": 200, "reasoning": 30}
		cases := map[string]struct {
			req      harness.Request
			provider string
			model    string
			object   string
			tokens   object
		}{
			"chat":            {harness.Request{Body: harness.ChatBody(directive)}, "mock-upstream", "mock-chat-1", "chat_completion", chatTokens},
			"stream":          {harness.Request{Body: harness.StreamBody(directive)}, "mock-upstream", "mock-chat-1", "chat_completion_stream", chatTokens},
			"built_in_chat":   {harness.Request{Body: withModel(harness.ChatBody(directive), dPriced)}, "openai", "gpt-4o", "chat_completion", chatTokens},
			"built_in_stream": {harness.Request{Body: withModel(harness.StreamBody(directive), dPriced)}, "openai", "gpt-4o", "chat_completion_stream", chatTokens},
			"embeddings": {harness.Request{Path: "/v1/embeddings", Body: harness.EmbeddingBody(mockupstream.Directive{Usage: dUsage(1000, 0)})},
				"mock-upstream", "mock-embed-1", "embedding", object{"prompt": 1000, "total": 1000}},
		}
		sent := map[string]*harness.Response{}
		for name, tc := range aInOrder(cases) {
			sent[name] = s.Send(t, tc.req)
		}
		failed := s.Send(t, harness.Request{Body: harness.ChatBody(mockupstream.Directive{Status: 400})})

		costs := object{}
		for name, tc := range aInOrder(cases) {
			row := admin.Log(t, sent[name].ID, sent[name].SentAt)
			r.Equal("row_of_"+name, object{
				"id": true, "status": "success", "provider": tc.provider, "model": tc.model, "object": tc.object,
				"retries": 0, "fallback_index": 0, "tokens": tc.tokens,
			}, object{
				"id": row.Get("id") == sent[name].ID, "status": row.Get("status"), "provider": row.Get("provider"), "model": row.Get("model"), "object": row.Get("object"),
				"retries": row.Get("number_of_retries"), "fallback_index": row.Get("fallback_index"), "tokens": dTokens(row.Get("token_usage")),
			})
			if tc.provider == "openai" {
				// 800 x 2.5, 200 x 1.25 (cached) and 80 x 10 US dollars per million tokens.
				r.Equal("cost_of_"+name, object{"cost": 0.00305, "total_cost": 0.00305},
					object{"cost": dMoney(row.Get("cost")), "total_cost": dMoney(row.Get("cost_breakdown.total_cost"))})
			} else {
				costs[name] = "absent"
				if v, ok := row.Row["cost"]; ok {
					costs[name] = v
				}
			}
		}
		// The datasheet has no price for a custom provider.
		r.Observe("cost_field_of_a_custom_provider", costs)
		r.Equal("row_of_a_failed_request", object{"status": "error", "tokens": nil, "error_type": "invalid_request_error", "error_status": 400},
			dEvidence(admin.Log(t, failed.ID, failed.SentAt)))
		unknown := admin.Do(t, http.MethodGet, "/api/logs/"+harness.NewID(), nil)
		r.Observe("answer_for_an_unknown_id", object{"status": unknown.Status, "message": unknown.Get("error.message")})
	})

	t.Run("during the request", func(t *testing.T) {
		id := harness.NewID()
		done := make(chan *harness.Response, 1)
		go func() {
			resp, err := s.TrySend(context.Background(), harness.Request{ID: id, Body: harness.ChatBody(mockupstream.Directive{FirstByteDelayMS: new(7000)})})
			if err != nil {
				t.Errorf("the slow request: %v", err)
			}
			done <- resp
		}()
		statuses := map[int]bool{}
		var resp *harness.Response
		for resp == nil {
			select {
			case resp = <-done:
				if resp == nil {
					t.FailNow()
				}
			case <-time.After(200 * time.Millisecond):
				statuses[dStatus(t, admin, "/api/logs/"+id)] = true
			}
		}
		r.Observe("status_of_the_lookup_while_the_request_runs", slices.Sorted(maps.Keys(statuses)))
		row := admin.Log(t, id, resp.SentAt)
		at, err := time.Parse(time.RFC3339Nano, fmt.Sprint(row.Get("timestamp")))
		if err != nil {
			t.Fatal(err)
		}
		r.Observe("timestamp_of_the_row_is_the_start_of_the_request", at.Sub(resp.SentAt).Abs() < 2*time.Second)
	})

	t.Run("delay", func(t *testing.T) {
		// One request every 100 ms, so that the answers meet every phase of the batch
		// interval. The bulk query sees all rows at once.
		const requests = 60
		var mu sync.Mutex
		answered := map[string]time.Time{}
		var senders sync.WaitGroup
		started := time.Now()
		for i := range requests {
			senders.Go(func() {
				time.Sleep(time.Duration(i) * 100 * time.Millisecond)
				resp, err := s.TrySend(context.Background(), harness.Request{Body: harness.ChatBody(mockupstream.Directive{})})
				if err != nil {
					t.Errorf("a request of the series: %v", err)
					return
				}
				mu.Lock()
				defer mu.Unlock()
				answered[resp.ID] = resp.SentAt.Add(resp.Took)
			})
		}
		readable := map[string]time.Time{}
		harness.Eventually(requests*100*time.Millisecond+dGrace+5*time.Second, func() bool {
			rows, _ := dList(t, admin, dWindow(started, time.Now()))
			for _, id := range dIDs(rows) {
				if _, known := readable[id]; !known {
					readable[id] = time.Now()
				}
			}
			return len(readable) == requests
		})
		senders.Wait()
		var delays []time.Duration
		inTime := 0
		for id, at := range readable {
			delay := at.Sub(answered[id])
			delays = append(delays, delay)
			if delay <= dGrace {
				inTime++
			}
		}
		r.Expect("rows_are_readable_within_10s_of_the_answer", inTime == requests,
			"every row; the batch interval is 5 s", object{"requests": requests, "in_time": inTime})
		if slices.Sort(delays); len(delays) > 0 {
			r.MeasureDuration("answer_until_readable_min", delays[0])
			r.MeasureDuration("answer_until_readable_median", delays[len(delays)/2])
			r.MeasureDuration("answer_until_readable_max", delays[len(delays)-1])
		}
	})

	t.Run("other writer settings", func(t *testing.T) {
		s.Reconfigure(t, harness.Options{Patch: append(slices.Clone(priced),
			harness.Add("/logs_store/writer", object{"batch_interval": "500ms"}))})
		resp := s.Send(t, harness.Request{Body: harness.ChatBody(mockupstream.Directive{})})
		row := s.Admin(t).Log(t, resp.ID, resp.SentAt)
		r.Observe("a_batch_interval_of_500ms_makes_the_row_readable_within_3s", row.Visible < 3*time.Second)
		r.MeasureDuration("sent_until_readable_with_a_batch_interval_of_500ms", row.Visible)

		s.Reconfigure(t, harness.Options{Patch: append(slices.Clone(priced), harness.Replace("/client/enable_logging", false))})
		resp = s.Send(t, harness.Request{Body: harness.ChatBody(mockupstream.Directive{})})
		_, found := s.Admin(t).WaitLog(t, resp.ID, resp.SentAt, dGrace, harness.LogFinished)
		r.Control("without_logging_there_is_no_row", resp.Status == http.StatusOK && !found,
			"the request succeeds and no row appears in 10 s", object{"status": resp.Status, "row": found})
	})
}

// TestD_CT08_MidStreamDisconnect: closing the connection after the first chunk
// cancels the upstream call and leaves evidence of what was consumed.
func TestD_CT08_MidStreamDisconnect(t *testing.T) {
	t.Parallel()
	r := harness.Record(t, "CT-08")
	priced := harness.BuiltInProvider("openai", "gpt-4o")
	s := harness.New(t, harness.Options{Patch: priced})
	// The mock would never end the one stream, and need 40 s for the other.
	silent := func(id string) mockupstream.Directive {
		return mockupstream.Directive{ID: id, Scenario: mockupstream.Hang, HangAfterChunks: new(5)}
	}
	cadence := func(id string, ms int) mockupstream.Directive {
		return mockupstream.Directive{ID: id, Chunks: new(40_000 / ms), ChunkDelayMS: &ms}
	}
	estimated := func(tokens any) bool {
		return dCount(tokens, "prompt") > 0 && dCount(tokens, "completion") > 0 &&
			harness.Lookup(tokens, "estimation.prompt") == true && harness.Lookup(tokens, "estimation.completion") == true
	}

	t.Run("template", func(t *testing.T) {
		cases := map[string]struct {
			directive mockupstream.Directive
			model     string
			read      int           // Content chunks read before the disconnect.
			wait      time.Duration // Pause after the last of them.
		}{
			// Bifrost cannot notice the disconnect by writing to a silent stream.
			"silent":        {silent("ct08-silent"), harness.ChatModel, 5, 0},
			"silent_later":  {silent("ct08-silent-later"), harness.ChatModel, 5, 270 * time.Millisecond},
			"built_in":      {silent("ct08-built-in"), dPriced, 5, 0},
			"flowing_5ms":   {cadence("ct08-flowing-5", 5), harness.ChatModel, 5, 0},
			"flowing_50ms":  {cadence("ct08-flowing-50", 50), harness.ChatModel, 5, 0},
			"flowing_200ms": {cadence("ct08-flowing-200", 200), harness.ChatModel, 5, 0},
			// The provider has reported the usage, but not yet ended the stream: the usage
			// chunk comes 4 s after the content and [DONE] 2 s later.
			"usage_reported": {mockupstream.Directive{ID: "ct08-usage", Chunks: new(1), ChunkDelayMS: new(2000), Usage: dDetailedUsage()},
				harness.ChatModel, 1, 4500 * time.Millisecond},
		}
		for name, tc := range aInOrder(cases) {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				body := harness.StreamBody(tc.directive)
				body["model"] = tc.model
				id, content, closedAt := dLeave(t, s, harness.Request{Body: body}, tc.read, tc.wait)
				cancelled, after := dUpstreamEnd(t, s, tc.directive.ID, closedAt)
				r.Expect(name+"_upstream_call_is_cancelled", cancelled && after < 2*time.Second,
					"the upstream connection is closed within 2 s", object{"cancelled": cancelled, "within_2s": after < 2*time.Second})
				r.MeasureDuration(name+"_disconnect_until_upstream_cancelled", after)

				row, found := s.Admin(t).WaitLog(t, id, closedAt, dGrace+5*time.Second, harness.LogFinished)
				r.Expect(name+"_row_is_readable_in_time", found && row.Visible <= dGrace,
					"a finished row within 10 s of the disconnect", object{"found": found, "within_10s": row.Visible <= dGrace})
				r.MeasureDuration(name+"_disconnect_until_readable", row.Visible)
				evidence := dEvidence(row)
				tokens := evidence["tokens"]
				switch {
				case name == "usage_reported":
					r.Equal(name+"_is_kept_exactly", object{
						"status": "cancelled", "error_type": "request_cancelled", "error_status": 499,
						"tokens": object{"prompt": 1000, "completion": 80, "total": 1080, "cached": 200, "reasoning": 30},
					}, evidence)
				case strings.HasPrefix(name, "flowing"):
					// How many chunks Bifrost had received differs from run to run, but the
					// estimate must cover what it had delivered. Each chunk is three tokens.
					counted, delivered := dCount(tokens, "completion"), 3*strings.Count(content, "mock-")
					r.Expect(name+"_leaves_a_flagged_estimate", estimated(tokens) && counted >= delivered,
						"token counts marked as estimated, not less than what was delivered", object{
							"status": evidence["status"], "error_type": evidence["error_type"], "error_status": evidence["error_status"],
							"estimation": harness.Lookup(tokens, "estimation"), "covers_the_delivered_output": counted >= delivered,
						})
					r.Measure(name+"_estimated_minus_delivered", float64(counted-delivered), "tokens")
				default:
					r.Expect(name+"_leaves_a_flagged_estimate", estimated(tokens), "token counts marked as estimated", evidence)
				}
				if name == "built_in" {
					r.Observe("cost_of_an_estimate", dMoney(row.Get("cost")))
				}
			})
		}
	})

	t.Run("billed as none", func(t *testing.T) {
		// The datasheet can say that the provider does not bill a cancelled stream.
		s.Reconfigure(t, harness.Options{
			Patch: append(slices.Clone(priced), harness.Replace(parametersURL, "file:///app/variant/model-parameters.json")),
			Files: map[string][]byte{"model-parameters.json": dWithoutCancelBilling(t)},
		})
		body := harness.StreamBody(silent("ct08-none"))
		body["model"] = dPriced
		id, _, closedAt := dLeave(t, s, harness.Request{Body: body}, 5, 0)
		evidence := dEvidence(s.Admin(t).Log(t, id, closedAt))
		r.Control("without_an_estimate_when_the_datasheet_says_not_billed", evidence["status"] == "cancelled" && evidence["tokens"] == nil,
			"a cancelled row without tokens", evidence)
	})

	t.Run("completed by Bifrost", func(t *testing.T) {
		s.Reconfigure(t, harness.Options{Patch: append(slices.Clone(priced), harness.Replace(dOnDisconnect+"/stream", "complete"))})
		directive := mockupstream.Directive{ID: "ct08-complete", Chunks: new(20), ChunkDelayMS: new(100), Usage: dDetailedUsage()}
		id, _, closedAt := dLeave(t, s, harness.Request{Body: harness.StreamBody(directive)}, 5, 0)
		cancelled, _ := dUpstreamEnd(t, s, directive.ID, closedAt)
		r.Control("under_the_policy_complete_the_upstream_call_goes_on", !cancelled, "the mock finishes its answer", object{"cancelled": cancelled})
		row := s.Admin(t).Log(t, id, closedAt)
		evidence := dEvidence(row)
		evidence["metadata.client_disconnected"] = row.Get("metadata.client_disconnected")
		r.Observe("evidence_under_the_policy_complete", evidence)
	})
}

// dWithoutCancelBilling is the pinned datasheet with an entry for gpt-4o that
// says cancelled streams are not billed.
func dWithoutCancelBilling(t *testing.T) []byte {
	t.Helper()
	data, err := os.ReadFile("../../deploy/bifrost/datasheets/model-parameters.json")
	if err != nil {
		t.Fatal(err)
	}
	var models map[string]object
	if err := json.Unmarshal(data, &models); err != nil {
		t.Fatal(err)
	}
	models["gpt-4o"]["cancel_billing"] = object{"default": object{"stream": "none"}}
	if data, err = json.Marshal(models); err != nil {
		t.Fatal(err)
	}
	return data
}

// TestD_CT10_DuplicateID: what a second request with the same x-request-id does
// to the evidence of the first.
func TestD_CT10_DuplicateID(t *testing.T) {
	t.Parallel()
	r := harness.Record(t, "CT-10")
	s := harness.New(t, harness.Options{})
	admin := s.Admin(t)
	first, second := dUsage(100, 10), dUsage(200, 20)
	tokens := func(usage *mockupstream.Usage) object {
		return object{"prompt": *usage.Prompt, "completion": *usage.Completion, "total": *usage.Prompt + *usage.Completion}
	}
	send := func(id, label string, d mockupstream.Directive) (*harness.Response, error) {
		return s.TrySend(context.Background(), harness.Request{ID: id, Body: harness.ChatBody(d), Header: map[string]string{"x-bf-lh-request": label}})
	}
	mustSend := func(t *testing.T, id, label string, d mockupstream.Directive) *harness.Response {
		t.Helper()
		resp, err := send(id, label, d)
		if err != nil {
			t.Fatalf("request to Bifrost: %v", err)
		}
		return resp
	}
	answer := func(resp *harness.Response) object {
		return object{"status": resp.Status, "tokens": dTokens(resp.Get("usage"))}
	}
	// flushed waits until everything that was logged before is in the database.
	flushed := func(t *testing.T) {
		t.Helper()
		time.Sleep(500 * time.Millisecond) // A row is queued a moment after the answer.
		last := mustSend(t, "", "flush", mockupstream.Directive{})
		admin.Log(t, last.ID, last.SentAt)
	}

	t.Run("after the row", func(t *testing.T) {
		t.Parallel()
		id := harness.NewID()
		one := mustSend(t, id, "first", mockupstream.Directive{Usage: first})
		before := dEvidence(admin.Log(t, id, one.SentAt))
		two := mustSend(t, id, "second", mockupstream.Directive{Usage: second})
		flushed(t)
		r.Equal("each_request_gets_its_own_answer", []object{{"status": 200, "tokens": tokens(first)}, {"status": 200, "tokens": tokens(second)}},
			[]object{answer(one), answer(two)})
		row := admin.Log(t, id, time.Now())
		r.Equal("a_later_duplicate_is_dropped", object{"before": tokens(first), "after": tokens(first), "request": "first"},
			object{"before": before["tokens"], "after": dTokens(row.Get("token_usage")), "request": row.Get("metadata.request")})
	})

	t.Run("overlapping", func(t *testing.T) {
		t.Parallel()
		// The first request is still running when the row of the second is written.
		id := harness.NewID()
		done := make(chan error, 1)
		go func() {
			_, err := send(id, "first", mockupstream.Directive{Usage: first, FirstByteDelayMS: new(14_000)})
			done <- err
		}()
		time.Sleep(300 * time.Millisecond)
		two := mustSend(t, id, "second", mockupstream.Directive{Usage: second})
		before := admin.Log(t, id, two.SentAt)
		if err := <-done; err != nil {
			t.Fatalf("the first request: %v", err)
		}
		flushed(t)
		after := admin.Log(t, id, time.Now())
		state := func(row harness.LogRow) object {
			return object{"tokens": dTokens(row.Get("token_usage")), "request": row.Get("metadata.request")}
		}
		r.Equal("a_finished_row_is_not_changed_by_a_duplicate", object{
			"before": object{"tokens": tokens(second), "request": "second"}, "after": object{"tokens": tokens(second), "request": "second"},
		}, object{"before": state(before), "after": state(after)})
	})

	t.Run("in one batch", func(t *testing.T) {
		t.Parallel()
		// Both rows wait in the same batch. Which one is written depends on timing.
		const pairs = 20
		ids := make([]string, pairs)
		for i := range ids {
			ids[i] = harness.NewID()
			mustSend(t, ids[i], "first", mockupstream.Directive{Usage: first})
			mustSend(t, ids[i], "second", mockupstream.Directive{Usage: second})
		}
		flushed(t)
		rows, _ := dList(t, admin, url.Values{"limit": {"1000"}})
		found, whole, ofSecond := 0, 0, 0
		for _, row := range rows {
			if id, _ := row["id"].(string); !slices.Contains(ids, id) {
				continue
			}
			found++
			label, prompt := harness.Lookup(row, "metadata.request"), dCount(dTokens(row["token_usage"]), "prompt")
			if (label == "first" && prompt == 100) || (label == "second" && prompt == 200) {
				whole++
			}
			if prompt == 200 {
				ofSecond++
			}
		}
		r.Equal("of_two_rows_in_one_batch_one_is_kept", object{"pairs": pairs, "rows": pairs, "unmixed": pairs},
			object{"pairs": pairs, "rows": found, "unmixed": whole})
		r.Measure("pairs_in_one_batch_of_which_the_second_row_was_kept", float64(ofSecond), "of 20")
	})

	t.Run("streams at once", func(t *testing.T) {
		t.Parallel()
		id := harness.NewID()
		streams := []mockupstream.Directive{
			{Usage: first, Chunks: new(4), ChunkDelayMS: new(150)}, {Usage: second, Chunks: new(8), ChunkDelayMS: new(100)},
		}
		got := make([]object, len(streams))
		var all sync.WaitGroup
		for i, d := range streams {
			all.Go(func() {
				resp, err := s.TrySend(context.Background(), harness.Request{ID: id, Body: harness.StreamBody(d)})
				if err != nil {
					t.Errorf("stream %d: %v", i, err)
					return
				}
				got[i] = dStreamEnd(resp.Body)
			})
		}
		all.Wait()
		r.Equal("two_streams_with_one_id_are_not_mixed", []object{
			{"content_chunks": 4, "tokens": tokens(first), "done": true}, {"content_chunks": 8, "tokens": tokens(second), "done": true},
		}, got)
		// Which of the two the row describes is a matter of timing.
		row := admin.Log(t, id, time.Now())
		evidence := dTokens(row.Get("token_usage"))
		prompt, completion := dCount(evidence, "prompt"), dCount(evidence, "completion")
		r.Observe("row_of_two_streams_with_one_id", object{"status": row.Get("status"),
			"tokens_are_those_of_one_of_them": (prompt == 100 && completion == 10) || (prompt == 200 && completion == 20)})
	})

	t.Run("control", func(t *testing.T) {
		t.Parallel()
		one := mustSend(t, "", "first", mockupstream.Directive{Usage: first})
		two := mustSend(t, "", "second", mockupstream.Directive{Usage: second})
		got := []any{dEvidence(admin.Log(t, one.ID, one.SentAt))["tokens"], dEvidence(admin.Log(t, two.ID, two.SentAt))["tokens"]}
		r.Control("with_two_ids_both_rows_exist", dCount(got[0], "prompt") == 100 && dCount(got[1], "prompt") == 200, "a row of each request", got)
	})
	t.Cleanup(func() { // After the parallel parts.
		dropped := admin.Do(t, http.MethodGet, "/api/logs/dropped", nil)
		r.Observe("dropped_requests_after_the_duplicates", dropped.Get("dropped_requests"))
	})
}

// dStreamEnd is what a client learns from a complete stream.
func dStreamEnd(body []byte) object {
	end := object{"content_chunks": 0, "tokens": nil, "done": false}
	for line := range bytes.Lines(body) {
		data, isData := bytes.CutPrefix(bytes.TrimSpace(line), []byte("data: "))
		if !isData {
			continue
		}
		if string(data) == "[DONE]" {
			end["done"] = true
			continue
		}
		var chunk any
		if json.Unmarshal(data, &chunk) != nil {
			continue
		}
		if text, _ := harness.Lookup(chunk, "choices.0.delta.content").(string); text != "" {
			end["content_chunks"] = end["content_chunks"].(int) + 1
		}
		if tokens := dTokens(harness.Lookup(chunk, "usage")); tokens != nil {
			end["tokens"] = tokens
		}
	}
	return end
}

// TestD_CT19_Draining: a disconnect before any output leaves no usage, so Core
// drains; draining gives the exact usage in the answer.
func TestD_CT19_Draining(t *testing.T) {
	t.Parallel()
	r := harness.Record(t, "CT-19")
	s := harness.New(t, harness.Options{})
	exact := object{"prompt": 1000, "completion": 80, "total": 1080, "cached": 200, "reasoning": 30}

	t.Run("early disconnect", func(t *testing.T) {
		slow := func(id string) mockupstream.Directive {
			return mockupstream.Directive{ID: id, FirstByteDelayMS: new(8000), Usage: dDetailedUsage()}
		}
		cases := map[string]struct {
			id   string
			body map[string]any
		}{
			"unary":                          {"ct19-unary", harness.ChatBody(slow("ct19-unary"))},
			"stream_before_upstream_headers": {"ct19-stream", harness.StreamBody(slow("ct19-stream"))},
			"stream_before_first_chunk": {"ct19-headers", harness.StreamBody(
				mockupstream.Directive{ID: "ct19-headers", Scenario: mockupstream.Hang, HangAfterChunks: new(0)})},
		}
		var mu sync.Mutex
		rows := object{}
		t.Run("cases", func(t *testing.T) {
			for name, tc := range aInOrder(cases) {
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					id := harness.NewID()
					headers, closedAt := dSendUntil(t, s, harness.Request{ID: id, Body: tc.body}, 1200*time.Millisecond)
					cancelled, after := dUpstreamEnd(t, s, tc.id, closedAt)
					row := s.Admin(t).Log(t, id, closedAt)
					evidence := dEvidence(row)
					evidence["upstream_cancelled"], evidence["response_headers_received"] = cancelled, headers
					r.Observe(name+"_disconnect", evidence)
					r.MeasureDuration(name+"_disconnect_until_upstream_cancelled", after)
					r.MeasureDuration(name+"_disconnect_until_readable", row.Visible)
					mu.Lock()
					defer mu.Unlock()
					rows[name] = object{"status": evidence["status"], "tokens": evidence["tokens"]}
				})
			}
		})
		// Core reads "a finished row without tokens" as "nothing known to be billable"
		// (BILLING_DESIGN 6.6). A zero in its place would look like reported usage.
		none := object{"status": "cancelled", "tokens": nil}
		r.Equal("an_early_disconnect_leaves_a_row_without_tokens", object{
			"unary": none, "stream_before_upstream_headers": none, "stream_before_first_chunk": none,
		}, rows)
		r.Control("without_draining_the_usage_is_lost", rows["unary"] != nil && rows["unary"].(object)["tokens"] == nil,
			"the request that is drained below leaves no usage when it is cut off", rows["unary"])
	})

	t.Run("draining", func(t *testing.T) {
		// Core keeps reading at its own pace. Bifrost sees no difference between that
		// and a client that is still there: this is what the drain rule rests on.
		t.Run("unary", func(t *testing.T) {
			t.Parallel()
			resp := s.Send(t, harness.Request{Body: harness.ChatBody(mockupstream.Directive{FirstByteDelayMS: new(3000), Usage: dDetailedUsage()})})
			row := s.Admin(t).Log(t, resp.ID, resp.SentAt)
			r.Equal("draining_a_unary_request_gives_exact_usage", object{"status": 200, "tokens": exact, "row": object{"status": "success", "tokens": exact}},
				object{"status": resp.Status, "tokens": dTokens(resp.Get("usage")), "row": dEvidence(row)})
		})
		t.Run("stream", func(t *testing.T) {
			t.Parallel()
			resp := s.Send(t, harness.Request{Body: harness.StreamBody(mockupstream.Directive{
				FirstByteDelayMS: new(2000), Chunks: new(30), ChunkDelayMS: new(100), Usage: dDetailedUsage(),
			})})
			row := s.Admin(t).Log(t, resp.ID, resp.SentAt)
			r.Equal("draining_a_stream_gives_exact_usage", object{
				"end": object{"content_chunks": 30, "tokens": exact, "done": true}, "row": object{"status": "success", "tokens": exact},
			}, object{"end": dStreamEnd(resp.Body), "row": dEvidence(row)})
		})
	})

	t.Run("completed by Bifrost", func(t *testing.T) {
		s.Reconfigure(t, harness.Options{Patch: []harness.PatchOp{harness.Replace(dOnDisconnect, object{"unary": "complete", "stream": "complete"})}})
		evidence := object{}
		for name, body := range aInOrder(map[string]map[string]any{
			"unary":  harness.ChatBody(mockupstream.Directive{FirstByteDelayMS: new(2000), Usage: dDetailedUsage()}),
			"stream": harness.StreamBody(mockupstream.Directive{FirstByteDelayMS: new(2000), Usage: dDetailedUsage()}),
		}) {
			id := harness.NewID()
			_, closedAt := dSendUntil(t, s, harness.Request{ID: id, Body: body}, 700*time.Millisecond)
			evidence[name] = dEvidence(s.Admin(t).Log(t, id, closedAt))
		}
		r.Observe("early_disconnect_under_the_policy_complete", evidence)
	})
}

// TestD_CT25_WorkerAccess: the management API as Core's worker uses it: one
// login, then the session cookie on the three log routes.
func TestD_CT25_WorkerAccess(t *testing.T) {
	t.Parallel()
	r := harness.Record(t, "CT-25")
	s := harness.New(t, harness.Options{})
	user, password := s.Env("BIFROST_ADMIN_USERNAME"), s.Env("BIFROST_ADMIN_PASSWORD")
	admin, login := s.Login(t, user, password)
	if admin == nil {
		t.Fatalf("login: status %d: %s", login.Status, login.Body)
	}
	cookies := (&http.Response{Header: login.Header}).Cookies()
	r.Observe("session_cookie", object{
		"cookies": len(cookies), "name": cookies[0].Name, "http_only": cookies[0].HttpOnly, "secure": cookies[0].Secure,
		"lifetime_days": math.Round(time.Until(cookies[0].Expires).Hours() / 24),
	})

	// Rows before, in and after a window. The window has a success, an estimate, a
	// failure and a platform-initiated call.
	chat := func(d mockupstream.Directive) harness.Request { return harness.Request{Body: harness.ChatBody(d)} }
	before := s.Send(t, chat(mockupstream.Directive{}))
	time.Sleep(20 * time.Millisecond)
	from := time.Now()
	var ids []string
	succeeded := s.Send(t, chat(mockupstream.Directive{Usage: dDetailedUsage()}))
	cancelled, _, _ := dLeave(t, s, harness.Request{Body: harness.StreamBody(
		mockupstream.Directive{Scenario: mockupstream.Hang, HangAfterChunks: new(5)})}, 5, 0)
	failed := s.Send(t, chat(mockupstream.Directive{Status: 400}))
	probe := s.Send(t, harness.Request{Purpose: "probe", Body: harness.ChatBody(mockupstream.Directive{})})
	ids = append(ids, succeeded.ID, cancelled, failed.ID, probe.ID)
	to := time.Now()
	time.Sleep(20 * time.Millisecond)
	after := s.Send(t, chat(mockupstream.Directive{}))
	single := map[string]harness.LogRow{}
	for _, id := range append([]string{before.ID, after.ID}, ids...) {
		single[id] = admin.Log(t, id, time.Now())
	}

	t.Run("routes", func(t *testing.T) {
		routes := map[string]string{
			"one row": "/api/logs/" + succeeded.ID, "rows by time window": "/api/logs?" + dWindow(from, to).Encode(), "dropped counter": "/api/logs/dropped",
		}
		statuses := func(admin *harness.Admin) object {
			out := object{}
			for name, path := range routes {
				out[name] = dStatus(t, admin, path)
			}
			return out
		}
		r.Equal("session_opens_the_log_routes", object{"one row": 200, "rows by time window": 200, "dropped counter": 200}, statuses(admin))
		other, _ := s.Login(t, user, password)
		open := statuses(other)
		logout := other.Do(t, http.MethodPost, "/api/session/logout", nil).Status
		closed := statuses(other)
		ok := true
		for name := range routes {
			ok = ok && open[name] == 200 && closed[name] == 401
		}
		r.Control("the_same_cookie_after_logout_is_refused", ok && logout == 200, "401 on every route", closed)
		r.Equal("one_logout_leaves_other_sessions_open", 200, dStatus(t, admin, "/api/logs/dropped"))
	})

	t.Run("window", func(t *testing.T) {
		rows, _ := dList(t, admin, dWindow(from, to))
		r.Equal("window_returns_exactly_its_rows_in_order", object{"rows": 4, "as_sent": true},
			object{"rows": len(rows), "as_sent": slices.Equal(dIDs(rows), ids)})
		all, _ := dList(t, admin, dWindow(from.Add(-time.Hour), time.Now()))
		r.Control("a_wider_window_returns_more", len(all) == 6 && slices.Contains(dIDs(all), before.ID) && slices.Contains(dIDs(all), after.ID),
			"also the rows before and after", object{"rows": len(all)})

		// Reconciliation reads the rows in bulk and must see the same evidence as
		// deferred settlement, which reads them one by one.
		names := []string{"success", "cancelled", "error", "probe"}
		same, evidence, missing := object{}, object{}, object{}
		for i, row := range rows {
			if i >= len(names) {
				break
			}
			id := dIDs(rows)[i]
			equal := true
			for _, field := range []string{"id", "status", "provider", "model", "object", "timestamp", "token_usage", "cost", "metadata", "number_of_retries", "fallback_index"} {
				if fmt.Sprint(row[field]) != fmt.Sprint(single[id].Row[field]) {
					equal = false
				}
			}
			same[names[i]] = equal
			evidence[names[i]] = object{"status": row["status"], "tokens": dTokens(row["token_usage"])}
			lost := []string{}
			for field := range aInOrder(single[id].Row) {
				if _, ok := row[field]; !ok {
					lost = append(lost, field)
				}
			}
			missing[names[i]] = lost
		}
		r.Equal("bulk_rows_carry_the_same_evidence", object{"success": true, "cancelled": true, "error": true, "probe": true}, same)
		r.Observe("evidence_in_bulk_rows", evidence)
		r.Observe("fields_missing_in_bulk_rows", missing)

		page := func(limit, offset string) ([]map[string]any, *harness.Response) {
			query := dWindow(from, to)
			query.Set("limit", limit)
			query.Set("offset", offset)
			return dList(t, admin, query)
		}
		one, first := page("3", "0")
		two, _ := page("3", "3")
		r.Equal("pages_are_complete_and_disjoint", object{"pages": []int{3, 1}, "as_sent": true, "total_count": 4}, object{
			"pages": []int{len(one), len(two)}, "as_sent": slices.Equal(append(dIDs(one), dIDs(two)...), ids),
			"total_count": first.Get("pagination.total_count"),
		})
		_, tooMany := page("1001", "0")
		r.Observe("limit_above_1000", object{"status": tooMany.Status, "message": tooMany.Get("error.message")})

		at := fmt.Sprint(single[probe.ID].Get("timestamp"))
		edge, _ := dList(t, admin, url.Values{"start_time": {at}, "end_time": {at}})
		r.Observe("both_bounds_are_inclusive", slices.Equal(dIDs(edge), []string{probe.ID}))
		bad := dWindow(from, to)
		bad.Set("start_time", "yesterday")
		ignored, resp := dList(t, admin, bad)
		r.Observe("a_malformed_start_time", object{"status": resp.Status, "is_ignored": slices.Contains(dIDs(ignored), before.ID)})
	})

	t.Run("purpose", func(t *testing.T) {
		// Core lists the calls that it made for itself by their label, one value or several of them.
		from := time.Now()
		sent := map[string]string{}
		for _, purpose := range []string{"probe", "canary", "drift-check", "", "probe-2"} {
			sent[purpose] = s.Send(t, harness.Request{Purpose: purpose, Body: harness.ChatBody(mockupstream.Directive{})}).ID
		}
		to := time.Now()
		for _, id := range sent {
			admin.Log(t, id, from)
		}
		list := func(name string, values ...string) (found []string, total any) {
			query := dWindow(from, to)
			query[name] = values
			rows, resp := dList(t, admin, query)
			return dIDs(rows), resp.Get("pagination.total_count")
		}
		one, oneTotal := list("metadata_purpose", "probe")
		r.Equal("filter_by_one_purpose", object{"exactly_its_rows": true, "total_count": 1},
			object{"exactly_its_rows": slices.Equal(one, []string{sent["probe"]}), "total_count": oneTotal})
		three, threeTotal := list("metadata_purpose", `["probe","canary","drift-check"]`)
		r.Equal("filter_by_three_purposes", object{"exactly_their_rows": true, "total_count": 3},
			object{"exactly_their_rows": slices.Equal(three, []string{sent["probe"], sent["canary"], sent["drift-check"]}), "total_count": threeTotal})
		misspelled, _ := list("metadata.purpose", "probe")
		r.Control("another_name_of_the_filter_is_ignored", len(misspelled) == len(sent), "every row of the window", len(misspelled))
	})

	t.Run("late row", func(t *testing.T) {
		// The time of a row is the start of its request, so a window can gain rows
		// long after its end.
		from := time.Now()
		id := harness.NewID()
		done := make(chan error, 1)
		go func() {
			_, err := s.TrySend(context.Background(), harness.Request{ID: id, Body: harness.ChatBody(mockupstream.Directive{FirstByteDelayMS: new(3000)})})
			done <- err
		}()
		time.Sleep(time.Second)
		to := time.Now()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		early, _ := dList(t, admin, dWindow(from, to))
		admin.Log(t, id, from)
		late, _ := dList(t, admin, dWindow(from, to))
		r.Observe("a_window_gains_a_request_that_ended_after_it", object{"when_the_request_ended": len(early), "later": len(late)})
	})

	t.Run("lost rows", func(t *testing.T) {
		counter := func() any { return json.RawMessage(admin.Do(t, http.MethodGet, "/api/logs/dropped", nil).Body) }
		r.Equal("dropped_counter_starts_at_zero", object{"dropped_requests": 0, "dropped_during_maintenance": 0}, counter())
		s.Postgres.Stop(t)
		var lost []string
		served := 0
		for range 3 {
			resp := s.Send(t, chat(mockupstream.Directive{}))
			lost = append(lost, resp.ID)
			if resp.Status == http.StatusOK {
				served++
			}
		}
		r.Observe("requests_served_without_postgresql", served)
		_, refused := s.Login(t, user, password)
		r.Observe("management_api_without_postgresql", object{
			"valid_session": dStatus(t, admin, "/api/logs/dropped"),
			"login":         object{"status": refused.Status, "message": refused.Get("error.message")},
		})
		gaveUp := harness.Eventually(30*time.Second, func() bool {
			return strings.Contains(s.Bifrost.Logs(t), "dropped after transient store failure")
		})
		s.Postgres.Start(t)
		if !gaveUp {
			t.Fatal("Bifrost did not report the loss of the rows within 30 s")
		}
		r.Equal("session_works_again_after_the_outage", true, harness.Eventually(20*time.Second, func() bool {
			return dStatus(t, admin, "/api/logs/dropped") == http.StatusOK
		}))
		r.Equal("lost_rows_are_counted", object{"dropped_requests": 3, "dropped_during_maintenance": 0}, counter())
		next := s.Send(t, chat(mockupstream.Directive{}))
		admin.Log(t, next.ID, next.SentAt)
		statuses := []int{}
		for _, id := range lost {
			statuses = append(statuses, dStatus(t, admin, "/api/logs/"+id))
		}
		r.Observe("lookup_of_the_lost_rows", statuses)

		s.Bifrost.Restart(t)
		r.Equal("session_survives_a_restart", 200, dStatus(t, admin, "/api/logs/dropped"))
		r.Observe("dropped_counter_after_a_restart", counter())
	})
}
