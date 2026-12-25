//go:build integration

package inference

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rtlbd/bdrouter/apps/core/internal/aigateway"
	"github.com/rtlbd/bdrouter/apps/core/internal/apikeys"
	"github.com/rtlbd/bdrouter/apps/core/internal/catalog"
	"github.com/rtlbd/bdrouter/apps/core/internal/catalog/catalogtest"
)

// able adds the model "m", which can do everything, at 1.00 USD for a million tokens in and out.
func (e *environment) able() catalogtest.Model {
	e.t.Helper()
	return e.model("m", everything)
}

func (e *environment) model(slug string, can catalog.Capabilities) catalogtest.Model {
	e.t.Helper()
	m := catalogtest.Servable(e.t, e.owner, slug, can)
	catalogtest.Priced(e.t, e.owner, m, "1.00", "1.00")
	return m
}

// sees lets the gateway remember what it gets on both wires. Its usage is the one given.
func (e *environment) sees(u aigateway.Usage) *aigateway.ChatRequest {
	sent := &aigateway.ChatRequest{}
	e.onChat(func(_ context.Context, r aigateway.ChatRequest) (aigateway.ChatResponse, error) {
		*sent = r
		return aigateway.ChatResponse{Content: ptr("ok"), FinishReason: "stop", Usage: &u, UpstreamStatus: 200}, nil
	})
	e.onStream(func(ctx context.Context, r aigateway.ChatRequest) (aigateway.ChatStream, error) {
		*sent = r
		return &script{ctx: ctx, steps: []step{delta, finish, usageStep(u), eof}}, nil
	})
	return sent
}

const (
	estimateRow = `SELECT concat_ws(' ', s ->> 'est_input_tokens', e ->> 'ascii_bytes', e ->> 'text_parts', coalesce(e ->> 'dense_bytes', '-'),
		coalesce(e ->> 'tools', '-'), coalesce(e ->> 'instructions', '-'), coalesce(e ->> 'images', '-'), coalesce(e ->> 'tokens_per_image', '-'))
		FROM (SELECT price_snapshot AS s, price_snapshot -> 'estimate_inputs' AS e FROM wallet_reservations WHERE request_id = $1) AS x`
	nothing = "SELECT concat_ws(' ', (SELECT count(*) FROM inference_requests), (SELECT count(*) FROM wallet_reservations), (SELECT reserved_micros FROM wallets))"
)

func TestParametersReachTheGateway(t *testing.T) {
	e := newEnvironment(t)
	e.able()
	usage := aigateway.Usage{InputTokens: 10, OutputTokens: 5, TotalTokens: 15}
	const schema = `"response_format":{"type":"json_schema","json_schema":{"name":"a","strict":true,"schema":{"type":"object"}}}`
	for name, test := range map[string]struct{ body, estimate string }{
		// 2 and 7 bytes of text are 3 tokens, with 2 parts and one tool result 24 more; the definition has 9 + 33 bytes, the call
		// 2 + 7 + 7, the result 2 + 5; 32 for a tool and a call, and 512.
		"tools": {
			chat(called+`,{"role":"tool","tool_call_id":"c1","content":"[1,2]"}`,
				strings.Replace(toolWith(`"strict":true`), "look_up", "look_upto", 1), `"tool_choice":"auto"`, `"parallel_tool_calls":false`),
			"636 9 3 65 2 1 - -",
		},
		"a schema and an image": {chat(imageWith(theImage), schema), "1539 1 1 18 - 1 1 1000"},
		"the same in a stream":  {chat(imageWith(theImage), schema, `"stream":true`), "1539 1 1 18 - 1 1 1000"},
		"an effort and a bias":  {chat(hi, `"reasoning_effort":"low"`, `"logit_bias":{"5":-100}`), "9 2 1 - - - - -"},
	} {
		t.Run(name, func(t *testing.T) {
			sent := e.sees(usage)
			r := e.post(test.body)
			if r.status != 200 {
				t.Fatalf("got %d %s", r.status, r.body)
			}
			call, problem := parseChat([]byte(test.body), manyMessages)
			if problem != nil {
				t.Fatalf("%+v", problem)
			}
			got := *sent
			got.AttemptID, got.RequestID, got.OrgID, got.Route, got.MaxOutputTokens = [16]byte{}, [16]byte{}, [16]byte{}, aigateway.Route{}, 0
			if !reflect.DeepEqual(got, call.upstream) || sent.MaxOutputTokens != 1024 || sent.Route.Model != "upstream-m" {
				t.Errorf("sent %+v\nwant %+v", *sent, call.upstream)
			}
			e.expect(test.estimate, estimateRow, r.id)
			e.expect("settled success 200 - -", requestRow, r.id)
		})
	}
	e.invariants()
}

// A parameter that the model or the gateway cannot serve is refused right after the route is known: before
// the prices, the tokens of the minute and the hold.
func TestUnsupportedParametersLeaveNoTrace(t *testing.T) {
	e := newEnvironment(t)
	// Neither has a price, so an answer other than 503 shows that nobody asked for one.
	catalogtest.Servable(t, e.owner, "m", everything)
	catalogtest.Servable(t, e.owner, "plain", catalog.Capabilities{})
	for name, row := range decisions() {
		for _, stream := range []bool{false, true} {
			body := row.body
			if stream {
				body = strings.Replace(body, "{", `{"stream":true,`, 1)
			}
			call, problem := parseChat([]byte(body), manyMessages)
			if problem != nil {
				t.Fatalf("%s: %+v", name, problem)
			}
			for model, can := range map[string]catalog.Capabilities{"m": everything, "plain": {}} {
				r := e.post(strings.Replace(body, `"model":"m"`, `"model":"`+model+`"`, 1))
				problem := call.unmet(can)
				if problem == nil {
					r.expect(t, 503, "pricing_unavailable")
					continue
				}
				r.expect(t, 400, "unsupported_parameter")
				if !strings.Contains(r.body, `"param":"`+problem.Param+`"`) || r.header.Get("X-Bdrouter-Max-Output-Tokens") != "" ||
					r.header.Get("X-Ratelimit-Limit-Tokens") != "" || r.header.Get("X-Ratelimit-Limit-Requests") == "" {
					t.Errorf("%s, %s, stream %t: %v %s", name, model, stream, r.header, r.body)
				}
			}
		}
	}
	e.expect("0 0 0", nothing)
	e.untouched()
}

// JSON of numbers can take one token for each byte. The hold must cover that, for a tool result, for a
// schema and for the calls that the customer sends back.
func TestTheHoldCoversDenseInput(t *testing.T) {
	numbers := func(n int) string {
		var text strings.Builder
		for i := range n {
			fmt.Fprintf(&text, "%d,", 7*i%10)
		}
		return "[" + strings.TrimSuffix(text.String(), ",") + "]"
	}
	for name, test := range map[string]struct{ body, dense string }{
		"a tool result": {chat(called + `,{"role":"tool","tool_call_id":"c1","content":"` + numbers(3000) + `"}`), numbers(3000)},
		"an enum":       {chat(hi, toolWith(`"parameters":{"properties":{"a":{"enum":`+numbers(3000)+`}}}`)), numbers(3000)},
		"a schema":      {chat(hi, `"response_format":{"type":"json_schema","json_schema":{"name":"a","schema":{"enum":`+numbers(3000)+`}}}`), numbers(3000)},
		"arguments":     {chat(strings.Replace(called, `{\"a\":1}`, numbers(3000), 1)), numbers(3000)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnvironment(t)
			e.able()
			e.exec("UPDATE system_settings SET value = '0' WHERE key = 'reservation_safety_bps'")
			input := int64(len(test.dense))
			e.sees(aigateway.Usage{InputTokens: input, OutputTokens: 16, TotalTokens: input + 16})
			r := e.post(strings.Replace(test.body, "{", `{"max_tokens":16,`, 1))
			if r.status != 200 {
				t.Fatalf("got %d %s", r.status, r.body)
			}
			e.expect("0", "SELECT overage_micros::text FROM usage_records WHERE request_id = $1", r.id)
			e.expect("true", "SELECT (charge_micros > 750000 AND charge_micros <= hold_micros)::text FROM usage_records WHERE request_id = $1", r.id)
			if strings.Contains(e.log.String(), `"event":"overage"`) {
				t.Error("the hold was too small")
			}
			e.invariants()
		})
	}
}

// An image adds exactly the number of the model to the hold and to the tokens of the minute.
func TestTheHoldCoversImages(t *testing.T) {
	e := newEnvironment(t)
	can := everything
	can.ImageInputTokens = 40_000
	e.model("m", can)
	e.orgLimits(100, 1_000_000, 10)
	e.sees(aigateway.Usage{InputTokens: 80_000, OutputTokens: 16, TotalTokens: 80_016})
	left := 1_000_000
	post := func(images string, tokens int) {
		t.Helper()
		r := e.post(chat(imageWith(images), `"max_tokens":16`))
		if r.status != 200 {
			t.Fatalf("got %d %s", r.status, r.body)
		}
		e.expect(strconv.Itoa(tokens), "SELECT price_snapshot ->> 'est_input_tokens' FROM wallet_reservations WHERE request_id = $1", r.id)
		if left -= tokens + 16; r.header.Get("X-Ratelimit-Remaining-Tokens") != strconv.Itoa(left) {
			t.Errorf("%s tokens are left, want %d", r.header.Get("X-Ratelimit-Remaining-Tokens"), left)
		}
		if tokens >= 80_000 {
			e.expect("0", "SELECT overage_micros::text FROM usage_records WHERE request_id = $1", r.id)
		}
	}
	post(`{"type":"text","text":"y"}`, 1+16)
	post(theImage+`,{"type":"text","text":"y"}`, 40_000+1+16)
	post(theImage+","+theImage, 80_000+1+8)
	e.invariants()
}

// Core offered no tools, so it cannot pass a call on. The model answered all the same, and the provider
// may bill it: the hold stays until the evidence decides.
func TestCallsThatNobodyAskedFor(t *testing.T) {
	odd := answer(1000, 500)
	odd.ToolCalls = []aigateway.ToolCall{{ID: "c1", Name: "private_name", Arguments: "{}"}}
	piece := step{event: aigateway.Delta{ToolCalls: []aigateway.ToolCallDelta{{ID: "c1", Name: "private_name"}}}}
	usage := usageStep(aigateway.Usage{InputTokens: 1000, OutputTokens: 500, TotalTokens: 1500})
	const parked = "provider_usage_only gateway_error 0 10"
	for name, test := range map[string]struct {
		body, row, deferral string
		steps               []step
		status              int
		shown               string
	}{
		"chat":              {validBody, "settling - 502 upstream_error gateway_connection_lost", parked, nil, 502, ""},
		"stream":            {streamBody, "settling - 502 upstream_error gateway_connection_lost", parked, []step{piece, delta, finish, usage, eof}, 502, ""},
		"stream with text":  {streamBody, "settling - 200 upstream_error gateway_connection_lost", "provider_usage_only gateway_error 10 10", []step{delta, piece, delta, finish, usage, eof}, 200, "Dhaka !upstream_error/upstream_error"},
		"broken at the end": {streamBody, "settling - 502 upstream_error gateway_connection_lost", parked, []step{piece, finish, usage, {err: unknownOutcome}}, 502, ""},
		"the cap was dropped": {
			streamBody, "released gateway_error 502 upstream_error -", "",
			[]step{piece, finish, usage, broken(aigateway.Error{FaultDomain: aigateway.FaultGateway, Reason: aigateway.ReasonCapNotEnforced})}, 502, "",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnvironment(t)
			e.replies(odd, nil)
			e.streams(test.steps...)
			r := e.post(test.body)
			if test.shown != "" {
				if got := transcript(t, r); got != test.shown {
					t.Errorf("got %q, want %q", got, test.shown)
				}
			} else {
				r.expect(t, test.status, "upstream_error")
			}
			if strings.Contains(r.body+e.log.String(), "private_name") {
				t.Errorf("the name of the call got out: %s", r.body)
			}
			e.expect(test.row, requestRow, r.id)
			e.expect("none", usageRow, r.id)
			if test.deferral == "" {
				e.expect("released - inline", holdRow, r.id)
				e.alerted("route_stopped")
				return
			}
			e.expect(test.deferral, deferralRow, r.id)
			e.expect("held - -", holdRow, r.id)
			e.alerted("outcome_unknown")
			e.invariants()
		})
	}
}

func TestToolCallsAreAnsweredAndCounted(t *testing.T) {
	e := newEnvironment(t)
	e.able()
	response := answer(100, 50)
	response.Content, response.FinishReason = nil, "tool_calls"
	response.ToolCalls = []aigateway.ToolCall{{ID: "c1", Name: "look_up", Arguments: `{"a":1}`}, {ID: "c2", Name: "look_up", Arguments: "{}"}}
	e.replies(response, nil)
	r := e.post(chat(hi, oneTool))
	if r.status != 200 || !strings.Contains(r.body, `"message":{"role":"assistant","content":null,"tool_calls":[{"id":"c1","type":"function","function":{"name":"look_up","arguments":"{\"a\":1}"}},`+
		`{"id":"c2","type":"function","function":{"name":"look_up","arguments":"{}"}}]},"finish_reason":"tool_calls"`) {
		t.Errorf("got %d %s", r.status, r.body)
	}
	e.expect("settled success 200 - -", requestRow, r.id)

	// Without usage the estimate of the output is what the calls hold: 8 + 7 + 7 + 7 + 2.
	response.Usage = nil
	e.replies(response, nil)
	r = e.post(chat(hi, oneTool))
	e.expect("estimate_allowed success 31 10", deferralRow, r.id)
	e.invariants()
}

func TestStreamedToolCalls(t *testing.T) {
	piece := func(index int, id, name, arguments string) step {
		return step{event: aigateway.Delta{ToolCalls: []aigateway.ToolCallDelta{{Index: index, ID: id, Name: name, Arguments: arguments}}}}
	}
	done := step{event: aigateway.Finish{Reason: "tool_calls"}}
	pieces := []step{piece(0, "c1", "look_up", ""), piece(0, "", "", `{"a"`), piece(0, "", "", `:1}`), piece(1, "c2", "look_up", "{}")}
	const shown = `"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"c1","type":"function","function":{"name":"look_up","arguments":""}}]}|` +
		`"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"a\""}}]}|"delta":{"tool_calls":[{"index":0,"function":{"arguments":":1}"}}]}|` +
		`"delta":{"tool_calls":[{"index":1,"id":"c2","type":"function","function":{"name":"look_up","arguments":"{}"}}]}|`
	e := newEnvironment(t)
	e.able()
	body := chat(hi, oneTool, `"stream":true`)
	for name, test := range map[string]struct {
		steps          []step
		row, more, end string
	}{
		"complete":      {[]step{done, usageStep(aigateway.Usage{InputTokens: 10, OutputTokens: 5, TotalTokens: 15}), eof}, "settled success 200 - -", `"delta":{}|`, "[DONE]"},
		"without usage": {[]step{done, eof}, "settling - 200 - -", `"delta":{}|`, "[DONE]"},
		"cut":           {[]step{{err: unknownOutcome}}, "settling - 200 upstream_error gateway_connection_lost", "", "upstream_error"},
	} {
		e.streams(append(append([]step{}, pieces...), test.steps...)...)
		r := e.post(body)
		var got strings.Builder
		for event := range strings.SplitSeq(r.body, "\n\n") {
			if _, choice, found := strings.Cut(event, `"choices":[{"index":0,`); found {
				choice, _, _ = strings.Cut(choice, `,"finish_reason"`)
				got.WriteString(choice + "|")
			}
		}
		if got.String() != shown+test.more || !strings.Contains(r.body, test.end) {
			t.Errorf("%s: got %d %s", name, r.status, r.body)
		}
		e.expect(test.row, requestRow, r.id)
		if name != "complete" { // 8 + 7 + 7 + 7 + 2
			e.expect("31", "SELECT output_estimate::text FROM inference_requests WHERE id = $1", r.id)
		}
	}
	e.invariants()
}

// No price means no hold, whatever is missing (exit criterion 4).
func TestWithoutAPriceNothingIsHeld(t *testing.T) {
	age := func(age string) string {
		return "ALTER TABLE fx_rates DISABLE TRIGGER USER; UPDATE fx_rates SET effective_from = now() - interval '" + age + "'; ALTER TABLE fx_rates ENABLE TRIGGER USER"
	}
	for name, test := range map[string]struct{ setup, cause string }{
		"provider price":     {"UPDATE provider_price_versions SET effective_to = clock_timestamp()", "missing"},
		"list price":         {"UPDATE model_price_versions SET effective_to = clock_timestamp()", "missing"},
		"rate":               {"UPDATE fx_rates SET effective_to = clock_timestamp()", "missing"},
		"rate almost as old": {age("167 hours 59 minutes"), ""},
		"rate one older":     {age("168 hours"), "rate_too_old"},
		"shorter maximum":    {"UPDATE system_settings SET value = '24' WHERE key = 'fx_max_age';" + age("25 hours"), "rate_too_old"},
		"longer maximum":     {"UPDATE system_settings SET value = '200' WHERE key = 'fx_max_age';" + age("169 hours"), ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnvironment(t)
			e.exec(test.setup)
			before := e.text(walletRow)
			for _, body := range []string{validBody, streamBody} {
				r := e.post(body)
				if test.cause == "" {
					if r.status != 200 {
						t.Errorf("got %d %s", r.status, r.body)
					}
					continue
				}
				r.expect(t, 503, "pricing_unavailable")
				if r.header.Get("X-Ratelimit-Limit-Tokens") != "" {
					t.Error("the tokens were counted")
				}
			}
			if test.cause == "" {
				return
			}
			e.alerted("pricing_unavailable")
			if n := strings.Count(e.log.String(), `"cause":"`+test.cause+`"`); n != 2 {
				t.Errorf("the cause is named %d times:\n%s", n, e.log)
			}
			e.expect(before, walletRow)
			e.untouched()
		})
	}
}

// An old rate stops new requests. One that has a hold is charged at the rate of its admission.
func TestARateGetsTooOldWhileARequestRuns(t *testing.T) {
	e := newEnvironment(t)
	e.onChat(func(context.Context, aigateway.ChatRequest) (aigateway.ChatResponse, error) {
		e.exec("ALTER TABLE fx_rates DISABLE TRIGGER USER; UPDATE fx_rates SET effective_from = now() - interval '300 hours'")
		return answer(1000, 500), nil
	})
	r := e.post(validBody)
	e.expect("captured 937500 inline", holdRow, r.id)
	e.post(validBody).expect(t, 503, "pricing_unavailable")
	e.invariants()
}

func TestDrainMode(t *testing.T) {
	const drain = "UPDATE system_settings SET value = 'true' WHERE key = 'inference_drain'"
	refused := func(t *testing.T, r reply) {
		t.Helper()
		r.expect(t, 503, "service_unavailable")
		if wait := r.header.Get("Retry-After"); wait != "30" {
			t.Errorf("retry after %s", wait)
		}
	}
	t.Run("a request is refused before its key is looked at", func(t *testing.T) {
		e := newEnvironment(t)
		e.exec(drain)
		for _, r := range []reply{e.post(validBody), e.post(streamBody), e.postAs("", "{")} {
			refused(t, r)
			if r.header.Get("X-Ratelimit-Limit-Requests") != "" {
				t.Error("the request was counted")
			}
		}
		e.untouched()
	})
	t.Run("a request that was let through too early gets no hold", func(t *testing.T) {
		e := newEnvironment(t)
		access, err := e.service.keys.Check(t.Context(), e.key, apikeys.ScopeInference, netip.Addr{})
		if err != nil {
			t.Fatal(err)
		}
		call, problem := parseChat([]byte(validBody), manyMessages)
		if problem != nil {
			t.Fatal(problem)
		}
		e.exec(drain)
		_, err = e.service.admit(t.Context(), http.Header{}, access, call)
		var got *refusal
		if !errors.As(err, &got) || got.answer.Status != 503 || got.answer.Code != "service_unavailable" || got.wait != 30*time.Second {
			t.Errorf("got %v", err)
		}
		e.untouched()
	})
	t.Run("a request that has a hold goes on", func(t *testing.T) {
		e := newEnvironment(t)
		var during reply
		e.streams(delta, step{do: func() {
			e.exec(drain)
			time.Sleep(1100 * time.Millisecond) // until every process has noticed
			during = e.post(validBody)
		}, event: aigateway.Progress{}}, finish, usageStep(aigateway.Usage{InputTokens: 1000, OutputTokens: 500, TotalTokens: 1500}), eof)
		r := e.post(streamBody)
		refused(t, during)
		if got := transcript(t, r); got != "Dhaka<stop> [DONE]" {
			t.Errorf("got %q", got)
		}
		e.expect("captured 937500 inline", holdRow, r.id)
		e.expect("1", "SELECT count(*)::text FROM inference_requests")
		e.exec("UPDATE system_settings SET value = 'false' WHERE key = 'inference_drain'")
		time.Sleep(1100 * time.Millisecond)
		if r := e.post(validBody); r.status != 200 {
			t.Errorf("after the drain: %d %s", r.status, r.body)
		}
		e.invariants()
	})
}
