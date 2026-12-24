//go:build contract

package contract

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rtlbd/bdrouter/tests/contract/harness"
	mockupstream "github.com/rtlbd/bdrouter/tests/mock-upstream"
)

// fResult is the end of a request that ran while something was done to Bifrost.
type fResult struct {
	id     string
	sentAt time.Time
	resp   *harness.Response
	err    error
	took   time.Duration
}

// seen is the reproducible part of a result. A broken connection is just that:
// whether it shows as a reset or as an unexpected end is a matter of timing.
func (f fResult) seen() object {
	if f.err != nil {
		if errors.Is(f.err, context.DeadlineExceeded) {
			return object{"error": "timeout"}
		}
		return object{"error": "connection"}
	}
	seen := f.resp.Answer()
	if strings.HasPrefix(f.resp.Header.Get("Content-Type"), "text/event-stream") {
		seen["done"] = strings.Contains(string(f.resp.Body), "data: [DONE]")
	}
	return seen
}

// fSend sends in the background. The result can be read once from the channel.
func fSend(t *testing.T, s *harness.Stack, body any, timeout time.Duration) <-chan fResult {
	t.Helper()
	out := make(chan fResult, 1)
	req := harness.Request{ID: harness.NewID(), Body: body}
	ctx, cancel := context.WithTimeout(t.Context(), timeout)
	go func() {
		defer cancel()
		sentAt := time.Now()
		resp, err := s.TrySend(ctx, req)
		out <- fResult{id: req.ID, sentAt: sentAt, resp: resp, err: err, took: time.Since(sentAt)}
	}()
	return out
}

// fSlow answers after the delay: a unary body, or the chunks of a stream spread over it.
func fSlow(id string, delay time.Duration, stream bool) object {
	d := mockupstream.Directive{ID: id}
	ms := int(delay.Milliseconds())
	if !stream {
		d.FirstByteDelayMS = &ms
		return harness.ChatBody(d)
	}
	chunks, each := 10, ms/10
	d.Chunks, d.ChunkDelayMS = &chunks, &each
	return harness.StreamBody(d)
}

func fArrived(t *testing.T, s *harness.Stack, id string) {
	t.Helper()
	if !harness.Eventually(10*time.Second, func() bool { return len(s.Mock.Requests(t, id)) > 0 }) {
		t.Fatalf("%s did not reach the upstream", id)
	}
}

// fHasRow says whether a request has a log row, after waiting long enough for the batch.
func fHasRow(t *testing.T, s *harness.Stack, id string, wait time.Duration) bool {
	t.Helper()
	_, ok := s.Admin(t).WaitLog(t, id, time.Now(), wait, func(object) bool { return true })
	return ok
}

// fConfiguration is what Bifrost stores about keys and providers, without times.
func fConfiguration(t *testing.T, s *harness.Stack) [][]string {
	t.Helper()
	return s.QueryStrings(t, `SELECT 'virtual_key', id, value_hash FROM governance_virtual_keys
		UNION ALL SELECT 'provider', name, config_hash FROM config_providers
		UNION ALL SELECT 'provider_key', key_id, config_hash FROM config_keys ORDER BY 1, 2`)
}

// TestF_CT13_RestartAndCrash stops Bifrost with SIGTERM and with SIGKILL while
// requests are running.
func TestF_CT13_RestartAndCrash(t *testing.T) {
	t.Parallel()
	r := harness.Record(t, "CT-13")

	t.Run("graceful stop", func(t *testing.T) {
		t.Parallel()
		s := harness.New(t, harness.Options{})
		before := fConfiguration(t, s)
		done := s.Send(t, eChat("ct13-before-stop", nil)) // Its row is still in the batch.
		unary := fSend(t, s, fSlow("ct13-stop-unary", 4*time.Second, false), time.Minute)
		stream := fSend(t, s, fSlow("ct13-stop-stream", 12*time.Second, true), time.Minute)
		fArrived(t, s, "ct13-stop-unary")
		fArrived(t, s, "ct13-stop-stream")
		late := make(chan fResult, 1)
		go func() {
			time.Sleep(2 * time.Second) // Bifrost is shutting down by then, and the two requests still run.
			late <- <-fSend(t, s, harness.ChatBody(mockupstream.Directive{ID: "ct13-stop-late"}), 10*time.Second)
		}()
		started := time.Now()
		s.Bifrost.Stop(t)
		r.MeasureDuration("sigterm_until_exit_with_a_12_s_stream_in_flight", time.Since(started))
		u, st := <-unary, <-stream
		r.Equal("sigterm_lets_requests_in_flight_finish", object{"unary": object{"status": 200}, "stream": object{"status": 200, "done": true}}, object{"unary": u.seen(), "stream": st.seen()})
		r.Observe("new_request_during_the_shutdown", (<-late).seen())
		r.MeasureDuration("start_after_sigterm", s.Bifrost.Start(t).Took)
		r.Equal("sigterm_loses_no_log_row", object{"finished_before": true, "unary": true, "stream": true},
			object{"finished_before": fHasRow(t, s, done.ID, 8*time.Second), "unary": fHasRow(t, s, u.id, time.Second), "stream": fHasRow(t, s, st.id, time.Second)})
		r.Equal("configuration_survives_sigterm", object{"same": true, "chat": 200}, object{"same": fmt.Sprint(before) == fmt.Sprint(fConfiguration(t, s)), "chat": s.Send(t, eChat("ct13-after-stop", nil)).Status})
	})

	t.Run("idle connection", func(t *testing.T) {
		t.Parallel()
		// Core keeps idle connections for its next requests. They must not hold up a
		// stop: Docker kills a container 10 s after SIGTERM by default.
		s := harness.New(t, harness.Options{})
		idle := s.Open(t, eChat("ct13-idle", nil))
		if _, err := idle.ReadAll(); err != nil {
			t.Fatal(err)
		}
		started := time.Now()
		s.Bifrost.Stop(t)
		took := time.Since(started)
		idle.Close()
		r.Equal("idle_connection_does_not_hold_up_a_stop", true, took < 5*time.Second)
		r.MeasureDuration("sigterm_until_exit_with_an_idle_connection", took)
	})

	t.Run("crash", func(t *testing.T) {
		t.Parallel()
		s := harness.New(t, harness.Options{})
		before := fConfiguration(t, s)
		old := s.Send(t, eChat("ct13-old", nil))
		s.Admin(t).Log(t, old.ID, old.SentAt) // Written.
		unary := fSend(t, s, fSlow("ct13-kill-unary", time.Minute, false), time.Minute)
		stream := fSend(t, s, fSlow("ct13-kill-stream", time.Minute, true), time.Minute)
		fArrived(t, s, "ct13-kill-unary")
		fArrived(t, s, "ct13-kill-stream")

		// One request every 250 ms until a batch has been written, and for 3 s more,
		// which is less than the interval of the batches.
		var steady []*harness.Response
		written := func() bool {
			return len(s.QueryStrings(t, "SELECT id FROM logs WHERE id = $1", steady[0].ID)) > 0
		}
		var end time.Time
		for ; end.IsZero() || time.Now().Before(end); time.Sleep(250 * time.Millisecond) {
			steady = append(steady, s.Send(t, eChat("ct13-steady", nil)))
			if end.IsZero() && written() {
				end = time.Now().Add(3 * time.Second)
			}
		}
		last := s.Send(t, eChat("ct13-last", nil))
		killed := time.Now()
		s.Bifrost.Kill(t)
		u, st := <-unary, <-stream
		r.Equal("sigkill_breaks_the_connections_in_flight", object{"unary": object{"error": "connection"}, "stream": object{"error": "connection"}}, object{"unary": u.seen(), "stream": st.seen()})
		_, unaryLeft := s.Mock.WaitRequest(t, "ct13-kill-unary", 5*time.Second, func(m mockupstream.Record) bool { return m.ClientDisconnectedAt != nil })
		_, streamLeft := s.Mock.WaitRequest(t, "ct13-kill-stream", 5*time.Second, func(m mockupstream.Record) bool { return m.ClientDisconnectedAt != nil })
		r.Equal("sigkill_ends_the_upstream_requests", object{"unary": true, "stream": true}, object{"unary": unaryLeft, "stream": streamLeft})
		r.MeasureDuration("start_after_sigkill", s.Bifrost.Start(t).Took)

		r.Equal("written_row_survives_sigkill", true, fHasRow(t, s, old.ID, 8*time.Second))
		r.Observe("rows_after_sigkill", object{"unary_in_flight": fHasRow(t, s, u.id, time.Second), "stream_in_flight": fHasRow(t, s, st.id, time.Second), "finished_just_before": fHasRow(t, s, last.ID, time.Second)})
		var newestKept, oldestLost time.Duration
		lost, kept := 0, 0
		for _, resp := range steady {
			age := killed.Sub(resp.SentAt)
			if len(s.QueryStrings(t, "SELECT id FROM logs WHERE id = $1", resp.ID)) > 0 {
				kept, newestKept = kept+1, age
			} else {
				lost++
				oldestLost = max(oldestLost, age)
			}
		}
		r.Measure("steady_requests_lost", float64(lost), "of 4 per second")
		r.MeasureDuration("age_of_the_newest_row_kept_at_sigkill", newestKept)
		r.MeasureDuration("age_of_the_oldest_row_lost_at_sigkill", oldestLost)
		r.Equal("sigkill_loses_only_the_last_10_s_of_rows", object{"some_lost": true, "some_kept": true, "within": true},
			object{"some_lost": lost > 0, "some_kept": kept > 0, "within": oldestLost < 10*time.Second})
		r.Observe("dropped_counter_after_the_crash", s.Admin(t).Get(t, "/api/logs/dropped"))
		r.Equal("configuration_survives_sigkill", object{"same": true, "chat": 200}, object{"same": fmt.Sprint(before) == fmt.Sprint(fConfiguration(t, s)), "chat": s.Send(t, eChat("ct13-after-kill", nil)).Status})
		// The control for "loses no row" and "survives": the same look at a request that never was.
		unknown := fHasRow(t, s, harness.NewID(), time.Second)
		r.Control("an_unknown_request_has_no_row", !unknown, "no row", unknown)
	})

	t.Run("negative token count", func(t *testing.T) {
		t.Parallel()
		fNegativeTokenCount(t, r)
	})
}

// fNegativeTokenCount is the part of CT-13 about a crash that a provider causes: an
// answer with a negative number of tokens.
func fNegativeTokenCount(t *testing.T, r *harness.Recorder) {
	const running, panicked = "running", "panic: counter cannot decrease in value"
	negative := int64(-10)
	counts := map[string]mockupstream.Usage{
		"prompt": {Prompt: &negative}, "completion": {Completion: &negative}, "cached": {Cached: &negative}, "reasoning": {Reasoning: &negative},
	}
	s := harness.New(t, harness.Options{})
	request := func(kind, id string, usage mockupstream.Usage) harness.Request {
		d := mockupstream.Directive{ID: id, Usage: &usage}
		switch kind {
		case "stream":
			return harness.Request{Body: harness.StreamBody(d)}
		case "embedding":
			return harness.Request{Path: "/v1/embeddings", Body: harness.EmbeddingBody(d)}
		}
		return harness.Request{Body: harness.ChatBody(d)}
	}
	// send does not look at the answer: whether one arrives before the process stops is
	// a matter of timing. It returns the id for the log.
	send := func(req harness.Request) string {
		req.ID = harness.NewID()
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		_, _ = s.TrySend(ctx, req)
		return req.ID
	}
	// after says what became of the process, and starts it again if it is gone. The
	// logs of a container go on after a new start.
	panics := 0
	after := func() string {
		t.Helper()
		code, exited := 0, false
		if !harness.Eventually(2*time.Second, func() bool { code, exited = s.Bifrost.Exited(t); return exited }) {
			return running
		}
		outcome := fmt.Sprintf("exit code %d", code)
		if n := strings.Count(s.Bifrost.Logs(t), panicked); n > panics {
			outcome, panics = outcome+", "+panicked, n
		}
		s.Bifrost.Start(t)
		return outcome
	}

	zero := int64(0)
	normal := s.Send(t, request("unary", "ct13-zero", mockupstream.Usage{Prompt: &zero, Completion: &zero}))
	r.Control("the_process_goes_on_after_counts_of_zero", normal.Status == http.StatusOK && after() == running, "200, and the process runs", normal.Answer())

	// One request with a bad count, and another one of somebody else beside it.
	pair := func(id string) object {
		t.Helper()
		other := fSend(t, s, fSlow(id+"-other", 10*time.Second, false), time.Minute)
		fArrived(t, s, id+"-other")
		bad := send(request("unary", id, counts["prompt"]))
		seen := object{"process": after(), "row_of_the_request": fHasRow(t, s, bad, 8*time.Second)}
		seen["other_request_in_flight"] = (<-other).seen()
		return seen
	}
	r.Equal("a_negative_token_count_does_not_stop_the_process",
		object{"process": running, "other_request_in_flight": object{"status": 200}, "row_of_the_request": true}, pair("ct13-negative"))

	// Every kind of request and every count.
	matrix, want := object{}, object{}
	for _, kind := range []string{"unary", "stream", "embedding"} {
		for _, count := range slices.Sorted(maps.Keys(counts)) {
			if kind == "embedding" && count != "prompt" {
				continue
			}
			id := "ct13-negative-" + kind + "-" + count
			send(request(kind, id, counts[count]))
			fArrived(t, s, id)
			matrix[kind+"_"+count], want[kind+"_"+count] = after(), running
		}
	}
	r.Equal("no_negative_count_stops_the_process", want, matrix)

	// The count itself is passed on, so Core has to refuse it.
	passed := s.Send(t, request("unary", "ct13-negative-passed", counts["prompt"]))
	r.Observe("negative_prompt_count_as_core_sees_it", object{"status": passed.Status, "usage.prompt_tokens": passed.Get("usage.prompt_tokens"),
		"log_status": s.Admin(t).Log(t, passed.ID, passed.SentAt).Get("status")})

	// The template switches the built-in telemetry plugin off, because its counter fails on
	// such a count. The day this control fails, the defect is gone and the plugin is harmless.
	s.Reconfigure(t, harness.Options{Patch: []harness.PatchOp{harness.Replace("/plugins", []any{})}})
	seen := pair("ct13-telemetry")
	r.Control("with_the_telemetry_plugin_the_process_ends", seen["process"] == "exit code 2, "+panicked, "exit code 2, "+panicked, seen)
	r.Equal("the_gateway_works_again_after_a_new_start", http.StatusOK, s.Send(t, eChat("ct13-negative-after", nil)).Status)
}

// TestF_CT27_Overload establishes how Bifrost sheds load, and what /health says
// while PostgreSQL is away.
func TestF_CT27_Overload(t *testing.T) {
	t.Parallel()
	r := harness.Record(t, "CT-27")

	t.Run("queue", func(t *testing.T) {
		t.Parallel()
		// The switch is the one of the template. Only the queue is shorter, so that a test can fill it.
		short := harness.Replace("/providers/mock-upstream/concurrency_and_buffer_size", object{"concurrency": 1, "buffer_size": 1})
		// fill occupies the only worker and the only place in the queue.
		fill := func(s *harness.Stack, id string, hold time.Duration) (running, queued <-chan fResult) {
			running = fSend(t, s, fSlow(id+"-running", hold, false), time.Minute)
			fArrived(t, s, id+"-running")
			queued = fSend(t, s, fSlow(id+"-queued", 0, false), time.Minute)
			time.Sleep(500 * time.Millisecond) // Nothing outside shows that it is in the queue.
			return running, queued
		}
		s := harness.New(t, harness.Options{Patch: []harness.PatchOp{short}})
		running, queued := fill(s, "ct27-drop", 4*time.Second)
		shed := s.Send(t, eChat("ct27-drop-unary", nil))
		body := harness.StreamBody(mockupstream.Directive{ID: "ct27-drop-stream"})
		shedStream := s.Send(t, harness.Request{Body: body})
		health := s.Send(t, harness.Request{Method: http.MethodGet, Path: "/health", Bare: true})
		// Core has to tell this from a 503 of the provider, and to know that nothing was spent.
		want := object{"status": 503, "error.type": "request_dropped", "is_bifrost_error": true, "upstream": 0}
		look := func(resp *harness.Response, id string) object {
			return object{"status": resp.Status, "error.type": resp.Get("error.type"), "is_bifrost_error": resp.Get("is_bifrost_error"), "upstream": len(s.Mock.Requests(t, id))}
		}
		r.Equal("shed_request_can_be_recognised", want, look(shed, "ct27-drop-unary"))
		r.Equal("shed_stream_can_be_recognised", want, look(shedStream, "ct27-drop-stream"))
		r.Observe("other_fields_of_a_shed_request", object{"type": shed.Get("type"), "extra_fields.error_type": shed.Get("extra_fields.error_type"),
			"error.message": shed.Get("error.message"), "error.code": shed.Get("error.code"), "retry-after": shed.Header.Get("Retry-After"), "content-type_of_the_stream": shedStream.Header.Get("Content-Type")})
		r.MeasureDuration("shed_request_answered_after", shed.Took)
		r.Observe("health_while_the_queue_is_full", health.Status)
		r.Equal("accepted_requests_finish", []object{{"status": 200}, {"status": 200}}, []object{(<-running).seen(), (<-queued).seen()})
		upstream503 := s.Send(t, harness.Request{Body: harness.ChatBody(mockupstream.Directive{Status: 503})})
		r.Control("a_503_of_the_provider_looks_different", upstream503.Status == 503 && upstream503.Get("error.type") != "request_dropped" && upstream503.Get("is_bifrost_error") == false,
			"503 without request_dropped, is_bifrost_error false", object{"status": upstream503.Status, "error.type": upstream503.Get("error.type"), "is_bifrost_error": upstream503.Get("is_bifrost_error")})
		row := s.Admin(t).Log(t, shed.ID, shed.SentAt)
		r.Observe("log_row_of_a_shed_request", object{"status": row.Get("status"), "error": row.Get("error_details.error.type"), "status_code": row.Get("error_details.status_code"), "tokens": row.Get("token_usage")})
		room := s.Send(t, eChat("ct27-room", nil))
		r.Control("no_request_is_shed_when_there_is_room", room.Status == 200, "200", room.Answer())

		// Without the switch nothing is shed: a request waits for a place, and nothing says so.
		s.Reconfigure(t, harness.Options{Patch: []harness.PatchOp{short, harness.Replace("/client/drop_excess_requests", false)}})
		running, queued = fill(s, "ct27-wait", 4*time.Second)
		waiting := <-fSend(t, s, harness.ChatBody(mockupstream.Directive{ID: "ct27-wait-gone"}), time.Second)
		patient := <-fSend(t, s, harness.ChatBody(mockupstream.Directive{ID: "ct27-wait-patient"}), time.Minute)
		<-running
		<-queued
		r.Observe("full_queue_without_drop_excess_requests", object{"client_that_waits_1_s": waiting.seen(), "patient_client": patient.seen()})
		r.MeasureDuration("wait_for_a_place_in_the_queue", patient.took)
		time.Sleep(time.Second)
		r.Observe("upstream_requests_for_a_client_that_left_the_queue", len(s.Mock.Requests(t, "ct27-wait-gone")))
	})

	t.Run("postgresql", func(t *testing.T) {
		t.Parallel()
		s := harness.New(t, harness.Options{})
		admin := s.Admin(t)
		health := func(timeout time.Duration) (object, time.Duration) {
			ctx, cancel := context.WithTimeout(t.Context(), timeout)
			defer cancel()
			resp, err := s.TrySend(ctx, harness.Request{Method: http.MethodGet, Path: "/health", Bare: true})
			if err != nil {
				return object{"error": "timeout"}, timeout
			}
			seen := object{"status": resp.Status}
			if message, ok := resp.Get("error.message").(string); ok {
				// Which of the two stores is named first varies.
				seen["names_a_store"] = slices.Contains([]string{"config store not available", "log store not available"}, message)
			}
			return seen, resp.Took
		}
		chat := func(id string) *harness.Response { return s.Send(t, eChat(id, nil)) }

		seen, took := health(20 * time.Second)
		r.Control("healthy_with_postgresql", seen["status"] == 200, "200", seen)
		r.MeasureDuration("health_with_postgresql", took)

		s.Postgres.Stop(t)
		seen, took = health(20 * time.Second)
		r.Equal("health_with_postgresql_stopped", object{"status": 503, "names_a_store": true}, seen)
		r.MeasureDuration("health_with_postgresql_stopped", took)
		lost := chat("ct27-stopped")
		r.Observe("inference_with_postgresql_stopped", lost.Answer())
		r.MeasureDuration("inference_with_postgresql_stopped", lost.Took)
		r.Observe("management_api_with_postgresql_stopped", admin.Do(t, http.MethodGet, "/api/logs/"+lost.ID, nil).Status)
		_, login := s.Login(t, s.Env("BIFROST_ADMIN_USERNAME"), s.Env("BIFROST_ADMIN_PASSWORD"))
		r.Observe("admin_login_with_postgresql_stopped", login.Status)
		time.Sleep(12 * time.Second) // The batch interval and its retries.
		s.Postgres.Start(t)
		started := time.Now()
		recovered := harness.Eventually(30*time.Second, func() bool { seen, _ := health(5 * time.Second); return seen["status"] == 200 })
		r.Equal("healthy_again_without_a_restart", true, recovered)
		r.MeasureDuration("health_after_postgresql_is_back", time.Since(started))
		after := chat("ct27-recovered")
		r.Equal("rows_are_written_again", true, fHasRow(t, s, after.ID, 20*time.Second))
		dropped, _ := harness.Lookup(admin.Get(t, "/api/logs/dropped"), "dropped_requests").(float64)
		r.Observe("row_of_a_request_during_a_12_s_outage", object{"row": fHasRow(t, s, lost.ID, time.Second), "counted_as_dropped": dropped > 0})

		s.Postgres.Pause(t)
		seen, took = health(30 * time.Second)
		r.Equal("health_with_postgresql_hanging", object{"status": 503, "names_a_store": true}, seen)
		r.MeasureDuration("health_with_postgresql_hanging", took)
		r.Observe("health_probe_of_5_s_with_postgresql_hanging", func() object { seen, _ := health(5 * time.Second); return seen }())
		hanging := chat("ct27-hanging")
		r.Observe("inference_with_postgresql_hanging", hanging.Answer())
		s.Postgres.Unpause(t)
		r.Equal("healthy_again_after_the_hang", true, harness.Eventually(30*time.Second, func() bool { seen, _ := health(5 * time.Second); return seen["status"] == 200 }))
	})
}
