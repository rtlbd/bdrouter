//go:build contract

package contract

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rtlbd/bdrouter/tests/contract/harness"
	mockupstream "github.com/rtlbd/bdrouter/tests/mock-upstream"
)

// The virtual key of the stack bTwoProviders may use the same models at a second
// provider, the built-in "openai". Both talk to the mock; the provider key tells
// which of them made an upstream request. The weights let Bifrost choose a
// provider for a request that names none.
const (
	bSecondKey     = "dev-only-second-provider"
	bSecondKeyName = "second-provider-key-name"
)

func bTwoProviders(more ...harness.PatchOp) harness.Options {
	models := []string{"mock-chat-1", "mock-embed-1", "gpt-4o", "o3"}
	patch := append(harness.BuiltInProvider("openai", models...),
		harness.Replace("/providers/openai/keys/0/value", "env.SECOND_PROVIDER_KEY"),
		harness.Replace("/providers/openai/keys/0/name", bSecondKeyName),
		harness.Add("/providers/openai/openai_config", object{"disable_store": true}),
		harness.Add("/governance/virtual_keys/0/provider_configs/0/weight", 1),
		harness.Add("/governance/virtual_keys/0/provider_configs/1/weight", 1),
	)
	return harness.Options{
		Patch: append(patch, more...),
		Env:   map[string]string{"SECOND_PROVIDER_KEY": bSecondKey},
	}
}

func bShared(t *testing.T) *harness.Stack {
	t.Helper()
	return harness.Shared(t, "b-two-providers", bTwoProviders())
}

// bAttempts counts the upstream requests of a directive id by provider.
func bAttempts(t *testing.T, s *harness.Stack, id string) map[string]int {
	t.Helper()
	attempts := map[string]int{}
	for _, record := range s.Mock.Requests(t, id) {
		switch record.Headers.Get("Authorization") {
		case "Bearer " + bSecondKey:
			attempts["openai"]++
		case "Bearer " + s.Env("MOCK_UPSTREAM_API_KEY"):
			attempts["mock-upstream"]++
		default:
			attempts["unknown"]++
		}
	}
	return attempts
}

// bUpstreamBody is the body of the one upstream request with this directive id.
func bUpstreamBody(t *testing.T, s *harness.Stack, id string) object {
	t.Helper()
	requests := s.Mock.Requests(t, id)
	if len(requests) != 1 {
		t.Fatalf("%s: %d upstream requests, want 1", id, len(requests))
	}
	return bDecode(t, []byte(requests[0].Body))
}

func bDecode(t *testing.T, data []byte) object {
	t.Helper()
	var v object
	if err := json.Unmarshal(data, &v); err != nil {
		t.Fatalf("%s: %v", data, err)
	}
	return v
}

// bWith returns a copy of a request body with some fields set.
func bWith(body, fields object) object {
	body = maps.Clone(body)
	maps.Copy(body, fields)
	return body
}

// bUsage is a usage in which every number that Core reads is another one.
func bUsage() *mockupstream.Usage {
	prompt, completion, cached, cacheWrite, reasoning := int64(120), int64(40), int64(80), int64(16), int64(24)
	return &mockupstream.Usage{Prompt: &prompt, Completion: &completion, Cached: &cached, CacheWrite: &cacheWrite, Reasoning: &reasoning}
}

// bReadUsage picks the fields that Core stores (BILLING_DESIGN section 4.1).
func bReadUsage(usage any) object {
	return object{
		"prompt_tokens":       harness.Lookup(usage, "prompt_tokens"),
		"cached_read_tokens":  harness.Lookup(usage, "prompt_tokens_details.cached_read_tokens"),
		"cached_write_tokens": harness.Lookup(usage, "prompt_tokens_details.cached_write_tokens"),
		"completion_tokens":   harness.Lookup(usage, "completion_tokens"),
		"reasoning_tokens":    harness.Lookup(usage, "completion_tokens_details.reasoning_tokens"),
		"total_tokens":        harness.Lookup(usage, "total_tokens"),
	}
}

// bWantUsage is bUsage as Core has to read it: the prompt count is gross and the
// completion count includes the reasoning tokens.
var bWantUsage = object{
	"prompt_tokens": 120, "cached_read_tokens": 80, "cached_write_tokens": 16,
	"completion_tokens": 40, "reasoning_tokens": 24, "total_tokens": 160,
}

func bZeroUsage() *mockupstream.Usage {
	zero := int64(0)
	return &mockupstream.Usage{Prompt: &zero, Completion: &zero}
}

// bUsageUnknown is Core's predicate (BILLING_DESIGN section 7.1).
func bUsageUnknown(usage any) bool {
	total := harness.Lookup(usage, "total_tokens")
	return total == nil || total == 0.0
}

func bWithout(v any, keys ...string) any {
	fields, ok := v.(object)
	if !ok {
		return v
	}
	fields = maps.Clone(fields)
	for _, key := range keys {
		delete(fields, key)
	}
	return fields
}

// bEvidence is what the log row says about the usage of a request.
func bEvidence(t *testing.T, s *harness.Stack, id string, sentAt time.Time) object {
	t.Helper()
	row := s.Admin(t).Log(t, id, sentAt)
	evidence := object{"status": row.Get("status")}
	for name, value := range row.Row {
		if strings.Contains(name, "token") || strings.Contains(name, "cost") {
			evidence[name] = value
		}
	}
	return evidence
}

// TestB_CT04_Chat: a non-streaming chat reports usage, the serving route and
// Core's request id where Core reads them.
func TestB_CT04_Chat(t *testing.T) {
	t.Parallel()
	r := harness.Record(t, "CT-04")

	t.Run("template", func(t *testing.T) {
		t.Parallel()
		s := harness.Base(t)
		resp := s.Send(t, harness.Request{Body: harness.ChatBody(mockupstream.Directive{ID: "ct04-usage", Usage: bUsage()})})
		r.Equal("answer_is_the_one_of_the_provider", object{
			"status": 200, "id": "chatcmpl-mock-ct04-usage-1", "object": "chat.completion", "model": "mock-chat-1",
			"created": 1767225600, "role": "assistant", "content": "mock-1 mock-2 mock-3 ", "finish_reason": "stop",
		}, object{
			"status": resp.Status, "id": resp.Get("id"), "object": resp.Get("object"), "model": resp.Get("model"),
			"created": resp.Get("created"), "role": resp.Get("choices.0.message.role"),
			"content": resp.Get("choices.0.message.content"), "finish_reason": resp.Get("choices.0.finish_reason"),
		})
		r.Equal("usage_has_the_fields_core_reads", bWantUsage, bReadUsage(resp.Get("usage")))
		r.Observe("usage_object", resp.Get("usage"))
		r.Equal("routing_info_names_the_serving_route",
			object{"provider": "mock-upstream", "model": "mock-chat-1", "key": "mock-upstream-key"},
			object{"provider": resp.Get("extra_fields.routing_info.provider"), "model": resp.Get("extra_fields.routing_info.model"),
				"key": resp.Get("extra_fields.routing_info.key")})
		r.Observe("routing_info_object", resp.Get("extra_fields.routing_info"))
		r.Observe("extra_fields_without_latency", bWithout(resp.Get("extra_fields"), "routing_info", "latency", "upstream_latency"))

		simple := s.Send(t, aChat("ct04-simple"))
		r.Observe("usage_object_without_cached_or_reasoning_tokens", simple.Get("usage"))

		// Core's id comes back, also with an error, which is how a failed attempt
		// is matched to its evidence.
		echo := func(req harness.Request) object {
			resp := s.Send(t, req)
			return object{"status": resp.Status, "x-bifrost-request-id": resp.Header.Values("X-Bifrost-Request-Id"),
				"is_the_sent_id": slices.Equal(resp.Header.Values("X-Bifrost-Request-Id"), []string{resp.ID})}
		}
		echoed := func(req harness.Request) object { return bWithout(echo(req), "x-bifrost-request-id").(object) }
		r.Equal("request_id_is_echoed_on_success", object{"status": 200, "is_the_sent_id": true}, echoed(aChat("ct04-echo")))
		r.Equal("request_id_is_echoed_on_a_provider_error", object{"status": 500, "is_the_sent_id": true},
			echoed(harness.Request{Body: harness.ChatBody(mockupstream.Directive{ID: "ct04-echo", Status: 500})}))
		r.Equal("request_id_is_echoed_on_a_refusal", object{"status": 403, "is_the_sent_id": true},
			echoed(harness.Request{Body: bWith(harness.ChatBody(mockupstream.Directive{}), object{"model": "mock-upstream/mock-chat-2"})}))
		own := echo(aWithHeader(aChat("ct04-echo"), map[string]string{"x-request-id": ""}))["x-bifrost-request-id"].([]string)
		r.Control("without_the_header_the_id_is_another_one", len(own) == 1 && own[0] != "",
			"one id made by Bifrost", object{"ids": len(own)})

		// Success without usage must not look like a free request.
		for name, directive := range aInOrder(map[string]mockupstream.Directive{
			"missing": {ID: "ct04-missing", Scenario: mockupstream.MissingUsage},
			"zero":    {ID: "ct04-zero", Usage: bZeroUsage()},
		}) {
			resp := s.Send(t, harness.Request{Body: harness.ChatBody(directive)})
			usage := resp.Get("usage")
			r.Expect(name+"_usage_is_recognisable", resp.Status == 200 && bUsageUnknown(usage),
				"status 200, usage absent or total_tokens 0", object{"status": resp.Status, "usage": usage})
			r.Observe("log_row_with_"+name+"_usage", bEvidence(t, s, resp.ID, resp.SentAt))
		}
		r.Control("reported_usage_is_not_unknown", !bUsageUnknown(simple.Get("usage")), "total_tokens above 0", simple.Get("usage.total_tokens"))
		r.Observe("log_row_with_usage", bEvidence(t, s, resp.ID, resp.SentAt))
	})

	t.Run("second provider", func(t *testing.T) {
		t.Parallel()
		s := bShared(t)
		resp := s.Send(t, harness.Request{Body: bWith(harness.ChatBody(mockupstream.Directive{ID: "ct04-second", Usage: bUsage()}), object{"model": "openai/gpt-4o"})})
		r.Equal("built_in_provider_reports_the_same_usage", bWantUsage, bReadUsage(resp.Get("usage")))
		// In the template the id and the name of a provider key are equal. Here they are not.
		r.Equal("routing_info_names_the_key_by_name",
			object{"provider": "openai", "model": "gpt-4o", "key": bSecondKeyName},
			object{"provider": resp.Get("extra_fields.routing_info.provider"), "model": resp.Get("extra_fields.routing_info.model"),
				"key": resp.Get("extra_fields.routing_info.key")})
	})

	t.Run("control", func(t *testing.T) {
		t.Parallel()
		s := harness.New(t, harness.Options{Patch: []harness.PatchOp{harness.Replace("/client/extra_fields_placement", "headers")}})
		resp := s.Send(t, aChat("ct04-control"))
		r.Control("placement_headers_removes_the_routing_information", resp.Status == 200 && resp.Get("extra_fields") == nil,
			"no extra_fields in the body", object{"status": resp.Status, "extra_fields": resp.Get("extra_fields"),
				"x-bifrost-routing-info-provider": resp.Header.Get("X-Bifrost-Routing-Info-Provider")})
	})
}

// bStream is a stream that was read to its end.
type bStream struct {
	*harness.Stream
	HeadersAt time.Duration
	Events    []harness.Event // Without the comments.
	Comments  []harness.Event
	Err       error
}

func bReadStream(t *testing.T, s *harness.Stack, body object) *bStream {
	t.Helper()
	out := &bStream{Stream: s.Open(t, harness.Request{Body: body})}
	out.HeadersAt = time.Since(out.SentAt)
	events, err := out.ReadAll()
	out.Err = err
	for _, event := range events {
		if event.Comment != "" {
			out.Comments = append(out.Comments, event)
		} else {
			out.Events = append(out.Events, event)
		}
	}
	return out
}

// content is the text of all chunks.
func (b *bStream) content() string {
	var text strings.Builder
	for _, event := range b.Events {
		delta, _ := event.JSON("choices.0.delta.content").(string)
		text.WriteString(delta)
	}
	return text.String()
}

// usage describes the chunks that carry a usage object.
func (b *bStream) usage() (chunks int, beforeDone bool, last harness.Event) {
	for i, event := range b.Events {
		if event.JSON("usage") != nil {
			chunks++
			last = event
			beforeDone = i == len(b.Events)-2 && b.Events[i+1].Data == "[DONE]"
		}
	}
	return chunks, beforeDone, last
}

// ending is how the stream ended: its last frame, and the number of [DONE] frames.
func (b *bStream) ending() object {
	last, done := "", 0
	for _, event := range b.Events {
		last = event.Raw
		if event.Data == "[DONE]" {
			done++
		}
	}
	return object{"last_frame": last, "done_frames": done, "closed_in_order": b.Err == nil}
}

// TestB_CT05_Stream: a streamed chat has heartbeats, one final usage and [DONE]
// where Core's parser expects them, and what it says when the upstream omits usage.
func TestB_CT05_Stream(t *testing.T) {
	t.Parallel()
	r := harness.Record(t, "CT-05")
	done := object{"last_frame": "data: [DONE]\n\n", "done_frames": 1, "closed_in_order": true}

	for _, provider := range []struct{ name, model string }{
		{"custom_provider", harness.ChatModel},
		{"built_in_provider", "openai/gpt-4o"},
	} {
		t.Run(provider.name, func(t *testing.T) {
			t.Parallel()
			s := bShared(t)
			model := object{"model": provider.model}
			check := func(name string) string { return provider.name + "_" + name }
			id := func(name string) string { return "ct05-" + provider.name + "-" + name }

			normal := bReadStream(t, s, bWith(harness.StreamBody(mockupstream.Directive{ID: id("normal"), Usage: bUsage()}), model))
			chunks, beforeDone, final := normal.usage()
			r.Equal(check("final_usage"), object{"status": 200, "chunks_with_usage": 1, "right_before_done": true, "usage": bWantUsage},
				object{"status": normal.Status, "chunks_with_usage": chunks, "right_before_done": beforeDone, "usage": bReadUsage(final.JSON("usage"))})
			r.Equal(check("ends_with_done"), done, normal.ending())
			r.Equal(check("content"), "mock-1 mock-2 mock-3 ", normal.content())
			route := func(event harness.Event) object {
				info, _ := event.JSON("extra_fields.routing_info").(object)
				return object{"provider": info["provider"], "model": info["model"]}
			}
			name, upstreamModel, _ := strings.Cut(provider.model, "/")
			served := object{"provider": name, "model": upstreamModel}
			r.Equal(check("request_id_and_route_are_reported"), object{"id_is_echoed": true, "first_chunk": served, "final_chunk": served},
				object{"id_is_echoed": normal.Header.Get("X-Bifrost-Request-Id") == normal.ID, "first_chunk": route(normal.Events[0]), "final_chunk": route(final)})
			r.Observe(check("final_chunk"), bWithout(bDecode(t, []byte(final.Data)), "extra_fields"))
			r.Observe(check("first_chunk"), bWithout(bDecode(t, []byte(normal.Events[0].Data)), "extra_fields"))

			// Bifrost asks the upstream for usage whatever the caller says.
			forced := object{}
			for name, options := range aInOrder(map[string]object{
				"absent": {}, "false": {"stream_options": object{"include_usage": false}}, "true": {"stream_options": object{"include_usage": true}},
			}) {
				stream := bReadStream(t, s, bWith(bWith(harness.StreamBody(mockupstream.Directive{ID: id(name)}), model), options))
				chunks, _, last := stream.usage()
				forced[name] = object{"upstream": bUpstreamBody(t, s, id(name))["stream_options"], "chunks_with_usage": chunks, "total_tokens": last.JSON("usage.total_tokens")}
			}
			always := object{"upstream": object{"include_usage": true}, "chunks_with_usage": 1, "total_tokens": 30}
			r.Equal(check("usage_is_requested_whatever_the_caller_says"), object{"absent": always, "false": always, "true": always}, forced)

			missing := bReadStream(t, s, bWith(harness.StreamBody(mockupstream.Directive{ID: id("missing"), Scenario: mockupstream.MissingUsage}), model))
			chunks, beforeDone, final = missing.usage()
			r.Equal(check("missing_usage_gives_zero_tokens"), object{"chunks_with_usage": 1, "right_before_done": true, "usage": object{"total_tokens": 0}},
				object{"chunks_with_usage": chunks, "right_before_done": beforeDone, "usage": final.JSON("usage")})
			r.Equal(check("missing_usage_ends_with_done"), done, missing.ending())
			r.Observe(check("log_row_with_missing_usage"), bEvidence(t, s, missing.ID, missing.SentAt))

			zero := bReadStream(t, s, bWith(harness.StreamBody(mockupstream.Directive{ID: id("zero"), Usage: bZeroUsage()}), model))
			_, _, final = zero.usage()
			r.Observe(check("reported_zero_usage"), final.JSON("usage"))

			broken := bReadStream(t, s, bWith(harness.StreamBody(mockupstream.Directive{ID: id("broken"), Scenario: mockupstream.MidstreamError}), model))
			chunks, _, _ = broken.usage()
			r.Control(check("a_failed_stream_has_neither_usage_nor_done"), chunks == 0 && broken.ending()["done_frames"] == 0,
				"no usage chunk and no [DONE]", object{"chunks_with_usage": chunks, "done_frames": broken.ending()["done_frames"], "content": broken.content()})
		})
	}

	t.Run("heartbeat", func(t *testing.T) {
		t.Parallel()
		s := bShared(t)
		firstByte, pause, fast := 1500, 2500, 5
		slow := bReadStream(t, s, harness.StreamBody(mockupstream.Directive{ID: "ct05-slow", FirstByteDelayMS: &firstByte, ChunkDelayMS: &pause}))
		lines := map[string]int{}
		var intervals []time.Duration
		previous := slow.HeadersAt
		for _, comment := range slow.Comments {
			lines[comment.Raw]++
			intervals = append(intervals, comment.At-previous)
			previous = comment.At
		}
		r.Expect("heartbeat_is_a_bare_comment_line", len(lines) == 1 && lines[": heartbeat\n"] > 0,
			`": heartbeat\n" and no other comment`, slices.Sorted(maps.Keys(lines)))
		// The upstream is silent for 4 x 2.5 s after the headers.
		slices.Sort(intervals)
		regular := len(intervals) >= 5 && intervals[len(intervals)-1] < 2*time.Second
		r.Expect("heartbeats_keep_a_silent_stream_alive", regular, "a heartbeat at least every 2 s", regular)
		if len(intervals) > 0 {
			r.Measure("heartbeats_in_10_s_of_silence", float64(len(intervals)), "count")
			r.MeasureDuration("heartbeat_interval_min", intervals[0])
			r.MeasureDuration("heartbeat_interval_median", intervals[len(intervals)/2])
			r.MeasureDuration("heartbeat_interval_max", intervals[len(intervals)-1])
		}

		// The text of the frames is intact: a heartbeat never falls into an event.
		torn, named := 0, 0
		for _, event := range slow.Events {
			if event.Raw != "data: "+event.Data+"\n\n" {
				torn++
			}
			if event.Name != "" {
				named++
			}
		}
		r.Equal("heartbeats_do_not_split_events", object{"torn_events": 0, "events_with_a_name": 0, "content": "mock-1 mock-2 mock-3 ", "ending": done},
			object{"torn_events": torn, "events_with_a_name": named, "content": slow.content(), "ending": slow.ending()})

		// Before the first chunk the caller sees nothing at all, not even the status.
		silentUntilFirstChunk := slow.HeadersAt >= time.Duration(firstByte)*time.Millisecond
		r.Observe("before_the_first_chunk", object{"headers_only_with_the_first_chunk": silentUntilFirstChunk})
		r.MeasureDuration("headers_after_a_first_byte_delay_of_1500_ms", slow.HeadersAt)

		quick := bReadStream(t, s, harness.StreamBody(mockupstream.Directive{ID: "ct05-quick", ChunkDelayMS: &fast}))
		r.Control("a_quick_stream_has_no_heartbeat", len(quick.Comments) == 0, "no comment line", len(quick.Comments))
		r.Observe("response_headers", object{"content-type": quick.Header.Get("Content-Type"), "cache-control": quick.Header.Get("Cache-Control")})
	})
}

// bEnvelope is an error body without its latencies, which are absent when they are 0 ms.
func bEnvelope(t *testing.T, resp *harness.Response) object {
	t.Helper()
	body := bDecode(t, resp.Body)
	body["extra_fields"] = bWithout(body["extra_fields"], "latency", "upstream_latency")
	return body
}

// TestB_CT18_Embeddings: what an embeddings call reports, and how it fails.
func TestB_CT18_Embeddings(t *testing.T) {
	t.Parallel()
	r := harness.Record(t, "CT-18")
	s := harness.Base(t)
	prompt := int64(33)
	send := func(directive mockupstream.Directive, fields object) *harness.Response {
		t.Helper()
		return s.Send(t, harness.Request{Path: "/v1/embeddings", Body: bWith(harness.EmbeddingBody(directive), fields)})
	}

	resp := send(mockupstream.Directive{ID: "ct18-usage", Usage: &mockupstream.Usage{Prompt: &prompt}}, nil)
	r.Equal("usage_has_the_input_tokens", object{"status": 200, "prompt_tokens": 33, "total_tokens": 33},
		object{"status": resp.Status, "prompt_tokens": resp.Get("usage.prompt_tokens"), "total_tokens": resp.Get("usage.total_tokens")})
	r.Observe("usage_object", resp.Get("usage"))
	r.Equal("routing_info_names_the_serving_route",
		object{"provider": "mock-upstream", "model": "mock-embed-1", "key": "mock-upstream-key"},
		object{"provider": resp.Get("extra_fields.routing_info.provider"), "model": resp.Get("extra_fields.routing_info.model"),
			"key": resp.Get("extra_fields.routing_info.key")})
	r.Equal("request_id_is_echoed", true, resp.Header.Get("X-Bifrost-Request-Id") == resp.ID)
	r.Observe("log_row_with_usage", bEvidence(t, s, resp.ID, resp.SentAt))

	// The parameters that Core forwards arrive, and the vectors come back as the provider sent them.
	options := object{"input": []string{"first", mockupstream.Directive{ID: "ct18-batch"}.String()}, "encoding_format": "base64", "dimensions": 4}
	batch := send(mockupstream.Directive{}, options)
	r.Equal("request_reaches_the_provider_unchanged", bWith(options, object{"model": "mock-embed-1"}), bUpstreamBody(t, s, "ct18-batch"))
	r.Equal("answer_is_the_one_of_the_provider", object{"object": "list", "model": "mock-embed-1", "data": []any{
		object{"object": "embedding", "index": 0, "embedding": "AAAAOQAAgDkAAMA5AAAAOg=="},
		object{"object": "embedding", "index": 1, "embedding": "AACAOQAAwDkAAAA6AAAgOg=="},
	}}, object{"object": batch.Get("object"), "model": batch.Get("model"), "data": batch.Get("data")})

	zero := int64(0)
	for name, directive := range aInOrder(map[string]mockupstream.Directive{
		"missing": {ID: "ct18-missing", Scenario: mockupstream.MissingUsage},
		"zero":    {ID: "ct18-zero", Usage: &mockupstream.Usage{Prompt: &zero}},
	}) {
		resp := send(directive, nil)
		r.Expect(name+"_usage_is_recognisable", resp.Status == 200 && bUsageUnknown(resp.Get("usage")),
			"status 200, usage absent or total_tokens 0", object{"status": resp.Status, "usage": resp.Get("usage")})
	}
	r.Control("reported_usage_is_not_unknown", !bUsageUnknown(resp.Get("usage")), "total_tokens above 0", resp.Get("usage.total_tokens"))

	// Errors. The adapter maps extra_fields.error_type to a fault domain, so an
	// error of the provider has to carry one.
	passed, domains, attempts := object{}, object{}, object{}
	for _, status := range []int{400, 429, 500, 503} {
		name := fmt.Sprint(status)
		resp := send(mockupstream.Directive{ID: "ct18-error-" + name, Status: status}, nil)
		passed[name] = object{"status": resp.Status, "status_code": resp.Get("status_code"), "message": resp.Get("error.message")}
		domains[name] = resp.Get("extra_fields.error_type")
		attempts[name] = len(s.Mock.Requests(t, "ct18-error-"+name))
		r.Observe("error_envelope_"+name, bEnvelope(t, resp))
	}
	failed := func(status int) object {
		return object{"status": status, "status_code": status, "message": "The mock was scripted to fail."}
	}
	r.Equal("provider_status_and_message_are_kept", object{"400": failed(400), "429": failed(429), "500": failed(500), "503": failed(503)}, passed)
	named := !slices.ContainsFunc(slices.Collect(maps.Values(domains)), func(v any) bool { return v == nil })
	r.Expect("provider_error_names_its_fault_domain", named, "extra_fields.error_type on every error", domains)
	r.Observe("upstream_requests_per_error", attempts)

	exhausted := send(mockupstream.Directive{ID: "ct18-key", Status: 401}, nil)
	r.Observe("error_envelope_when_the_provider_refuses_the_key", bEnvelope(t, exhausted))
	refused := send(mockupstream.Directive{}, object{"model": "mock-upstream/mock-embed-2"})
	r.Observe("error_envelope_of_a_refusal", bEnvelope(t, refused))
	r.Control("a_refusal_names_its_fault_domain", refused.Get("extra_fields.error_type") == "policy_model_blocked",
		"extra_fields.error_type policy_model_blocked", refused.Answer())
	invalid := s.Send(t, harness.Request{Path: "/v1/embeddings", Body: object{"model": harness.EmbeddingModel}})
	r.Observe("error_envelope_without_input", bEnvelope(t, invalid))
}

// bParameters are the parameters that Core forwards (API_SPECIFICATION section 3.3).
func bParameters() object {
	schema := func(field string) object {
		return object{"type": "object", "properties": object{field: object{"type": "string"}}, "required": []string{field}, "additionalProperties": false}
	}
	return object{
		"temperature": 0.5, "top_p": 0.9, "stop": []string{"END"}, "seed": 7, "frequency_penalty": 0.25, "presence_penalty": -0.25,
		"logit_bias": object{"50256": -100}, "logprobs": true, "top_logprobs": 2, "n": 1, "reasoning_effort": "low",
		"response_format": object{"type": "json_schema", "json_schema": object{"name": "answer", "strict": true, "schema": schema("text")}},
		"tools": []any{object{"type": "function", "function": object{
			"name": "lookup", "description": "Looks something up.", "strict": true, "parameters": schema("query"),
		}}},
		"tool_choice": "auto", "parallel_tool_calls": false,
	}
}

// bConversation has every kind of message that Core forwards. The last one holds the directive.
func bConversation(id string) []any {
	return []any{
		object{"role": "system", "content": "Be brief."},
		object{"role": "user", "content": []any{
			object{"type": "text", "text": "What is this?"},
			object{"type": "image_url", "image_url": object{"url": "data:image/png;base64,iVBORw0KGgo=", "detail": "low"}},
		}},
		object{"role": "assistant", "content": "I look it up.", "tool_calls": []any{
			object{"id": "call-1", "type": "function", "function": object{"name": "lookup", "arguments": `{"query":"it"}`}},
		}},
		object{"role": "tool", "tool_call_id": "call-1", "content": "A square."},
		object{"role": "user", "content": "Go on. " + mockupstream.Directive{ID: id}.String()},
	}
}

// bChanges compares a request with what the provider got. changed holds the path
// of every value that is missing there or is another one, added the paths that
// were not sent.
func bChanges(t *testing.T, sent, received object) (changed, added object) {
	t.Helper()
	data, err := json.Marshal(sent)
	if err != nil {
		t.Fatal(err)
	}
	sent = bDecode(t, data)
	_, sent["model"], _ = strings.Cut(sent["model"].(string), "/")
	if sent["stream"] == true {
		sent["stream_options"] = object{"include_usage": true} // CT-05.
	}
	changed, added = object{}, object{}
	var compare func(path string, sent, got any)
	compare = func(path string, sent, got any) {
		sentFields, isObject := sent.(object)
		gotFields, gotObject := got.(object)
		sentList, isList := sent.([]any)
		gotList, gotIsList := got.([]any)
		switch {
		case isObject && gotObject:
			for name, value := range sentFields {
				if other, ok := gotFields[name]; ok {
					compare(path+"."+name, value, other)
				} else {
					changed[(path + "." + name)[1:]] = "absent"
				}
			}
			for name, value := range gotFields {
				if _, ok := sentFields[name]; !ok {
					added[(path + "." + name)[1:]] = value
				}
			}
		case isList && gotIsList && len(sentList) == len(gotList):
			for i := range sentList {
				compare(fmt.Sprintf("%s.%d", path, i), sentList[i], gotList[i])
			}
		case !reflect.DeepEqual(sent, got):
			changed[path[1:]] = got
		}
	}
	compare("", sent, received)
	return changed, added
}

// bReports are the fields with which Bifrost reports that it changed a request.
func bReports(v any) object {
	return object{
		"dropped_compat_plugin_params": harness.Lookup(v, "extra_fields.dropped_compat_plugin_params"),
		"converted_request_type":       harness.Lookup(v, "extra_fields.converted_request_type"),
	}
}

// TestB_CT20_OutputCap: the cap and everything else Core sends reach the provider
// unchanged, and a forced drop is visible.
func TestB_CT20_OutputCap(t *testing.T) {
	t.Parallel()
	r := harness.Record(t, "CT-20")
	providers := map[string]string{"custom_provider": harness.ChatModel, "built_in_provider": "openai/gpt-4o"}
	bodies := map[string]func(mockupstream.Directive) map[string]any{"chat": harness.ChatBody, "stream": harness.StreamBody}
	nothing := object{"dropped_compat_plugin_params": nil, "converted_request_type": nil}

	t.Run("flags off", func(t *testing.T) {
		t.Parallel()
		s := bShared(t)
		// received sends one request per cap and returns the caps the provider got.
		received := func(caps ...int) object {
			out := object{}
			for provider, model := range providers {
				for mode, body := range bodies {
					got := object{}
					for _, limit := range caps {
						id := fmt.Sprintf("ct20-%s-%s-%d", provider, mode, limit)
						s.Send(t, harness.Request{Body: bWith(body(mockupstream.Directive{ID: id}), object{"model": model, "max_completion_tokens": limit})})
						upstream := bUpstreamBody(t, s, id)
						got[fmt.Sprint(limit)] = upstream["max_completion_tokens"]
						if other, ok := upstream["max_tokens"]; ok {
							got["max_tokens"] = other
						}
					}
					out[provider+"_"+mode] = got
				}
			}
			return out
		}
		unchanged := func(caps ...int) object {
			same, out := object{}, object{}
			for _, limit := range caps {
				same[fmt.Sprint(limit)] = limit
			}
			for provider := range providers {
				for mode := range bodies {
					out[provider+"_"+mode] = same
				}
			}
			return out
		}
		r.Equal("cap_of_16_or_more_reaches_the_provider_unchanged", unchanged(16, 17, 100, 4096, 1000000), received(16, 17, 100, 4096, 1000000))
		r.Equal("cap_below_16_reaches_the_provider_unchanged", unchanged(1, 15), received(1, 15))

		small := s.Send(t, harness.Request{Body: bWith(harness.ChatBody(mockupstream.Directive{ID: "ct20-small", Scenario: mockupstream.IgnoresCap}), object{"max_completion_tokens": 1})})
		r.Observe("report_when_the_cap_is_raised", object{"extra_fields": bReports(bDecode(t, small.Body)),
			"x-bifrost-dropped-compat-params": small.Header.Get("X-Bifrost-Dropped-Compat-Params")})

		// Everything else that Core forwards.
		sent := func(id, model string, stream bool) (request, upstream, report object) {
			body := bWith(bParameters(), object{"model": model, "messages": bConversation(id), "max_completion_tokens": 100})
			if stream {
				body["stream"] = true
				answer := bReadStream(t, s, body)
				_, _, final := answer.usage()
				report = bReports(bDecode(t, []byte(final.Data)))
			} else {
				report = bReports(bDecode(t, s.Send(t, harness.Request{Body: body}).Body))
			}
			return body, bUpstreamBody(t, s, id), report
		}
		for provider, model := range aInOrder(providers) {
			for mode := range aInOrder(bodies) {
				id := "ct20-all-" + provider + "-" + mode
				body, upstream, report := sent(id, model, mode == "stream")
				changed, added := bChanges(t, body, upstream)
				r.Equal(provider+"_"+mode+"_nothing_is_dropped_or_converted", object{"changed": object{}, "report": nothing},
					object{"changed": changed, "report": report})
				// Both providers have disable_store, whose effect would be "store": false.
				r.Observe(provider+"_"+mode+"_fields_added_by_bifrost", added)
			}
		}
		// Bifrost knows the reasoning models of OpenAI by name, without a flag or a datasheet.
		body, upstream, report := sent("ct20-reasoning", "openai/o3", false)
		changed, _ := bChanges(t, body, upstream)
		r.Equal("reasoning_model_nothing_is_dropped_or_converted", object{"changed": object{}, "report": nothing},
			object{"changed": changed, "report": report})
	})

	t.Run("forced", func(t *testing.T) {
		t.Parallel()
		// A datasheet that lists temperature as the only parameter of the models.
		sheet := func(row string) map[string][]byte {
			return map[string][]byte{"model-parameters.json": []byte(`{"mock-chat-1":` + row + `,"gpt-4o":` + row + `}`)}
		}
		variant := func(row string, flags ...string) harness.Options {
			options := bTwoProviders(harness.Replace(parametersURL, "file:///app/variant/model-parameters.json"))
			for _, flag := range flags {
				options.Patch = append(options.Patch, harness.Replace("/client/compat/"+flag, true))
			}
			options.Files = sheet(row)
			return options
		}
		const onlyTemperature = `{"provider":"openai","mode":"chat","max_output_tokens":50,"model_parameters":[{"id":"temperature"}]}`
		s := harness.New(t, variant(onlyTemperature, "should_drop_params"))
		// result sends a chat to every provider in both modes and returns the cap
		// that arrived with what the answer reports about it.
		result := func(prefix string, header map[string]string) object {
			out := object{}
			for provider, model := range providers {
				for mode, body := range bodies {
					id := "ct20-" + prefix + "-" + provider + "-" + mode
					req := harness.Request{Header: header, Body: bWith(body(mockupstream.Directive{ID: id}), object{"model": model})}
					var report object
					if mode == "stream" {
						stream := s.Open(t, req)
						events, err := stream.ReadAll()
						if err != nil || len(events) < 2 {
							t.Fatalf("%s: %d events, %v", id, len(events), err)
						}
						report = bReports(bDecode(t, []byte(events[len(events)-2].Data)))
					} else {
						report = bReports(bDecode(t, s.Send(t, req).Body))
					}
					out[provider+"_"+mode] = object{"cap": bUpstreamBody(t, s, id)["max_completion_tokens"], "report": report}
				}
			}
			return out
		}
		all := func(limit any, report object) object {
			one := object{"cap": limit, "report": report}
			return object{"custom_provider_chat": one, "custom_provider_stream": one, "built_in_provider_chat": one, "built_in_provider_stream": one}
		}
		dropped := object{"dropped_compat_plugin_params": []string{"max_completion_tokens"}, "converted_request_type": nil}
		drop := result("drop", nil)
		capGone := true
		for _, one := range drop {
			capGone = capGone && one.(object)["cap"] == nil
		}
		r.Control("should_drop_params_removes_the_cap", capGone, "no cap reaches the provider", drop)
		r.Equal("a_forced_drop_is_visible", all(nil, dropped), drop)
		failed := s.Send(t, harness.Request{Body: harness.ChatBody(mockupstream.Directive{ID: "ct20-drop-error", Status: 400})})
		r.Observe("a_forced_drop_on_a_provider_error", object{"status": failed.Status, "report": bReports(bDecode(t, failed.Body))})

		// The same datasheet, with every flag false.
		s.Reconfigure(t, variant(onlyTemperature))
		r.Equal("with_the_flags_off_the_datasheet_changes_nothing", all(100, nothing), result("off", nil))
		// The flags are only a default: a request header switches them on.
		r.Observe("header_x_bf_compat_true_with_the_flags_off", result("header", map[string]string{"x-bf-compat": "true"}))

		s.Reconfigure(t, variant(onlyTemperature, "should_convert_params"))
		r.Observe("should_convert_params_with_max_output_tokens_50", result("fit", nil))

		// Conversion of the request type. The mock has no /v1/responses, so the
		// built-in provider fails with its 404.
		s.Reconfigure(t, variant(`{"provider":"openai","mode":"responses","supported_endpoints":["/v1/responses"]}`, "convert_chat_to_responses"))
		converted := object{}
		for provider, model := range providers {
			id := "ct20-convert-" + provider
			resp := s.Send(t, harness.Request{Body: bWith(harness.ChatBody(mockupstream.Directive{ID: id}), object{"model": model})})
			converted[provider] = object{"status": resp.Status, "report": bReports(bDecode(t, resp.Body))["converted_request_type"]}
		}
		paths := map[string]int{}
		for _, record := range s.Mock.Requests(t, "") {
			if record.Method == http.MethodPost && strings.Contains(record.Body, "ct20-convert-") {
				paths[record.Path]++
			}
		}
		r.Expect("a_forced_conversion_is_visible", harness.Lookup(converted, "custom_provider.report") == "responses" &&
			harness.Lookup(converted, "built_in_provider.report") == "responses", "converted_request_type responses for both", converted)
		r.Observe("upstream_paths_of_converted_requests", paths)
	})
}

// TestB_CT24_OneProvider: a request that names its provider is never served or
// tried by another one.
func TestB_CT24_OneProvider(t *testing.T) {
	t.Parallel()
	r := harness.Record(t, "CT-24")
	s := bShared(t)
	modes := map[string]func(mockupstream.Directive) harness.Request{
		"chat":   func(d mockupstream.Directive) harness.Request { return harness.Request{Body: harness.ChatBody(d)} },
		"stream": func(d mockupstream.Directive) harness.Request { return harness.Request{Body: harness.StreamBody(d)} },
		"embeddings": func(d mockupstream.Directive) harness.Request {
			return harness.Request{Path: "/v1/embeddings", Body: harness.EmbeddingBody(d)}
		},
	}
	// Every failure for which Bifrost might look for another provider.
	directives := map[string]mockupstream.Directive{
		"200": {}, "400": {Status: 400}, "401": {Status: 401}, "404": {Status: 404}, "429": {Status: 429}, "500": {Status: 500}, "503": {Status: 503},
	}
	for _, provider := range []string{"mock-upstream", "openai"} {
		attempts, wrong, statuses := object{}, object{}, object{}
		var ids []string
		for mode, build := range modes {
			for name, directive := range directives {
				id := "ct24-" + provider + "-" + mode + "-" + name
				directive.ID = id
				req := build(directive)
				body := req.Body.(object)
				_, model, _ := strings.Cut(body["model"].(string), "/")
				body["model"] = provider + "/" + model
				resp := s.Send(t, req)
				ids = append(ids, resp.ID)
				tried := bAttempts(t, s, id)
				if mode == "chat" {
					attempts[name], statuses[name] = tried[provider], resp.Status
				}
				extra := resp.Get("extra_fields")
				if mode == "stream" && resp.Status == http.StatusOK {
					first, _, _ := strings.Cut(strings.TrimPrefix(string(resp.Body), "data: "), "\n")
					extra = bDecode(t, []byte(first))["extra_fields"]
				}
				if len(tried) != 1 || tried[provider] == 0 || harness.Lookup(extra, "routing_info.provider") != provider ||
					harness.Lookup(extra, "routing_info.is_fallback") != nil || harness.Lookup(extra, "fallback_attempts") != nil {
					wrong[mode+"_"+name] = object{"attempts": tried, "routing_info": harness.Lookup(extra, "routing_info"),
						"fallback_attempts": harness.Lookup(extra, "fallback_attempts")}
				}
			}
		}
		r.Expect("only_"+provider+"_is_attempted", len(wrong) == 0, "upstream requests of the named provider only, and no fallback in the answer",
			object{"requests": len(ids), "deviations": wrong})
		r.Observe("upstream_requests_per_chat_to_"+provider, attempts)
		r.Observe("status_per_chat_to_"+provider, statuses)

		// The log agrees: no row of another provider and no row of a fallback.
		s.Admin(t).Log(t, ids[len(ids)-1], time.Now())
		rows := func() [][]string {
			return s.QueryStrings(t, "SELECT DISTINCT provider, coalesce(fallback_index, 0) FROM logs WHERE id = ANY($1) OR parent_request_id = ANY($1)", ids)
		}
		complete := harness.Eventually(20*time.Second, func() bool {
			return s.QueryStrings(t, "SELECT count(*) FROM logs WHERE id = ANY($1)", ids)[0][0] == fmt.Sprint(len(ids))
		})
		r.Equal("the_log_has_only_"+provider, object{"complete": true, "rows": [][]string{{provider, "0"}}}, object{"complete": complete, "rows": rows()})
	}

	// The same failure, when Bifrost may choose or is told to fall back.
	both := func(id string, fields object) object {
		resp := s.Send(t, harness.Request{Body: bWith(harness.ChatBody(mockupstream.Directive{ID: id, Status: 500}), fields)})
		fallbacks, _ := resp.Get("extra_fields.fallback_attempts").([]any)
		return object{"status": resp.Status, "attempts": bAttempts(t, s, id), "fallback_attempts": len(fallbacks)}
	}
	for name, fields := range aInOrder(map[string]object{
		"a_model_without_provider": {"model": "mock-chat-1"},
		"the_field_fallbacks":      {"fallbacks": []string{"openai/mock-chat-1"}},
	}) {
		observed := both("ct24-control-"+name, fields)
		r.Control(name+"_attempts_two_providers", len(observed["attempts"].(map[string]int)) == 2, "upstream requests of both providers", observed)
	}
}
