//go:build integration

package inference

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/rtlbd/bdrouter/apps/core/internal/aigateway"
	"github.com/rtlbd/bdrouter/apps/core/internal/apikeys"
	"github.com/rtlbd/bdrouter/apps/core/internal/devseed"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/database"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/httpserver"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/logging"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/valkey"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/valkey/valkeytest"
	"github.com/rtlbd/bdrouter/apps/core/internal/ratelimit"
	"github.com/rtlbd/bdrouter/apps/core/internal/securityevents"
	"github.com/rtlbd/bdrouter/apps/core/migrations/migrationstest"
)

const (
	prompt = "What is the capital of Bangladesh?"
	// 34 ASCII bytes: 12 tokens and 8 of overhead, at 2.50 USD; a cap of 4,096 at 10.00 USD;
	// 125 BDT per USD; 5 % on top. (20 x 2.50 + 4,096 x 10.00) x 125 x 1.05 = 5,382,562.5
	hold = 5_382_563
)

// environment is a Core with a seeded database and a fake gateway.
type environment struct {
	t       *testing.T
	service *Service
	server  *httptest.Server
	key     string
	pool    *pgxpool.Pool // as bdrouter_app
	reader  *pgxpool.Pool // as bdrouter_worker, to look at what the edge writes and may not read
	owner   *pgx.Conn     // as bdrouter_owner, for faults that the application cannot cause
	log     *syncBuffer
	metrics *prometheus.Registry

	mu    sync.Mutex
	reply chatFunc
	play  func(context.Context, aigateway.ChatRequest) (aigateway.ChatStream, error)
	calls atomic.Int64
}

// unlimited are limits that no test of another subject meets, also when they are halved.
var unlimited = config.Limits{
	OrgRequestsPerMinute: 1e6, OrgTokensPerMinute: 1e12, OrgConcurrentRequests: 1e6, IPFailuresPerMinute: 1e6, MessagesPerRequest: manyMessages,
}

func newEnvironment(t *testing.T) *environment {
	t.Helper()
	return newLimitedEnvironment(t, valkeytest.Open(t), unlimited)
}

func newLimitedEnvironment(t *testing.T, client valkey.Client, limits config.Limits) *environment {
	t.Helper()
	roles := migrationstest.New(t)
	pepper := config.NewSecret(strings.Repeat("dev-only-pepper-", 4))
	key, err := devseed.Run(t.Context(), migrationstest.Connect(t, roles.Owner), pepper)
	if err != nil {
		t.Fatal(err)
	}
	open := func(db config.Database) *pgxpool.Pool {
		pool, err := database.OpenPool(t.Context(), db)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(pool.Close)
		return pool
	}
	pool := open(roles.App)
	e := &environment{
		t: t, key: key.Reveal(), pool: pool, reader: open(roles.Worker), owner: migrationstest.Connect(t, roles.Owner), log: &syncBuffer{},
	}
	log := logging.New(e.log, slog.LevelDebug)
	registry := prometheus.NewRegistry()
	e.metrics = registry
	e.service, err = NewService(Deps{
		Pool: pool, TrustedProxies: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}, Log: log, Registry: registry,
		Keys: apikeys.NewGate(pool, client, config.Keys{Current: pepper, Version: 1},
			config.NewSecret(strings.Repeat("dev-only-cache-key-", 3)), log, registry),
		PreAuth: ratelimit.NewPreAuth(limits.IPFailuresPerMinute), Limiter: ratelimit.NewLimiter(client, limits, log, registry),
		Events: securityevents.NewRecorder(pool, log, registry), MessagesPerRequest: limits.MessagesPerRequest, Gateway: fakeGateway{
			func(ctx context.Context, r aigateway.ChatRequest) (aigateway.ChatResponse, error) {
				e.calls.Add(1)
				e.mu.Lock()
				reply := e.reply
				e.mu.Unlock()
				return reply(ctx, r)
			},
			func(ctx context.Context, r aigateway.ChatRequest) (aigateway.ChatStream, error) {
				e.calls.Add(1)
				e.mu.Lock()
				play := e.play
				e.mu.Unlock()
				return play(ctx, r)
			},
		}})
	if err != nil {
		t.Fatal(err)
	}
	e.server = httptest.NewServer(httpserver.Surface{
		Name: "inference", Routes: e.service.Routes(), WriteError: httpserver.WriteOpenAIError,
		MaxBodyBytes: 10_000, Log: log, Metrics: httpserver.NewMetrics(prometheus.NewRegistry()),
	}.Handler())
	t.Cleanup(e.server.Close)
	e.replies(answer(1000, 500), nil)
	e.streams(spoken("Dhaka", 1000, 500)...)
	return e
}

// metric adds up the values of a metric.
func (e *environment) metric(name string) (total float64) {
	e.t.Helper()
	families, err := e.metrics.Gather()
	if err != nil {
		e.t.Fatal(err)
	}
	for _, family := range families {
		if family.GetName() == name {
			for _, m := range family.GetMetric() {
				total += m.GetCounter().GetValue() + m.GetGauge().GetValue()
			}
		}
	}
	return total
}

func (e *environment) replies(r aigateway.ChatResponse, err error) {
	e.onChat(func(context.Context, aigateway.ChatRequest) (aigateway.ChatResponse, error) { return r, err })
}

func (e *environment) onChat(f chatFunc) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.reply = f
}

func answer(input, output int64) aigateway.ChatResponse {
	return aigateway.ChatResponse{
		Content: ptr("Dhaka"), FinishReason: "stop",
		Usage:  &aigateway.Usage{InputTokens: input, OutputTokens: output, TotalTokens: input + output},
		Served: aigateway.ServedRoute{Provider: "mock-upstream", Model: "mock-chat-1"}, UpstreamStatus: 200,
	}
}

type reply struct {
	status int
	header http.Header
	body   string
	id     string // the request id
}

const validBody = `{"model":"mock-chat-1","messages":[{"role":"user","content":"` + prompt + `"}]}`

func (e *environment) post(body string) reply { return e.postAs("Bearer "+e.key, body) }

func (e *environment) postAs(authorization, body string) reply {
	return e.postFrom("", authorization, body)
}

// postFrom sends a request through a trusted proxy that saw the address.
func (e *environment) postFrom(address, authorization, body string) reply {
	e.t.Helper()
	r, err := http.NewRequestWithContext(e.t.Context(), http.MethodPost, e.server.URL+"/v1/chat/completions", strings.NewReader(body))
	if err != nil {
		e.t.Fatal(err)
	}
	r.Header.Set("Authorization", authorization)
	if address != "" {
		r.Header.Set("X-Forwarded-For", address)
	}
	response, err := e.server.Client().Do(r)
	if err != nil {
		e.t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	text, err := io.ReadAll(response.Body)
	if err != nil {
		e.t.Fatal(err)
	}
	return reply{response.StatusCode, response.Header, string(text), response.Header.Get("X-Request-Id")}
}

func (e *environment) exec(sql string, args ...any) {
	e.t.Helper()
	if _, err := e.owner.Exec(context.WithoutCancel(e.t.Context()), sql, args...); err != nil {
		e.t.Fatal(err)
	}
}

// text returns the one value of a query as text.
func (e *environment) text(sql string, args ...any) string {
	e.t.Helper()
	var s string
	if err := e.reader.QueryRow(e.t.Context(), sql, args...).Scan(&s); err != nil {
		e.t.Fatalf("%s: %v", sql, err)
	}
	return s
}

// expect compares the single text value of a query.
func (e *environment) expect(want, sql string, args ...any) {
	e.t.Helper()
	if got := e.text(sql, args...); got != want {
		e.t.Errorf("%s\ngot  %s\nwant %s", sql, got, want)
	}
}

const (
	requestRow = `SELECT concat_ws(' ', status, coalesce(outcome, '-'), coalesce(http_status::text, '-'),
	                     coalesce(error_code, '-'), coalesce(termination_cause, '-')) FROM inference_requests WHERE id = $1`
	holdRow = `SELECT concat_ws(' ', status, coalesce(captured_micros::text, '-'), coalesce(closed_by, '-'))
	             FROM wallet_reservations WHERE request_id = $1`
	usageRow = `SELECT coalesce((SELECT concat_ws(' ', input_tokens, output_tokens, usage_source, provider_cost_usd,
	                   coalesce(absorbed_cost_usd::text, '-'), list_price_usd, charge_micros, hold_micros, overage_micros)
	                   FROM usage_records WHERE request_id = $1), 'none')`
	// The last number is the grace period in minutes.
	deferralRow = `SELECT concat_ws(' ', settle_rule, pending_outcome, output_estimate,
	                      round(extract(epoch FROM evidence_until - now()) / 60)) FROM inference_requests WHERE id = $1`
	walletRow = "SELECT concat_ws(' ', balance_micros, reserved_micros, non_refundable_micros) FROM wallets"
	captures  = "SELECT count(*)::text FROM ledger_transactions WHERE type = 'usage_capture'"
)

// invariants checks I1, I2, I3, I4 and I7 of docs/BILLING_DESIGN.md section 14.1.
func (e *environment) invariants() {
	e.t.Helper()
	for name, violations := range map[string]string{
		"I1": `SELECT count(*)::text FROM (SELECT 1 FROM ledger_entries GROUP BY transaction_id, currency
		       HAVING sum(CASE direction WHEN 'debit' THEN amount_micros ELSE -amount_micros END) <> 0) v`,
		"I2": `SELECT count(*)::text FROM wallets w WHERE balance_micros <> (
		       SELECT coalesce(sum(CASE e.direction WHEN 'credit' THEN amount_micros ELSE -amount_micros END), 0)
		         FROM ledger_entries e JOIN ledger_accounts a ON a.id = e.account_id
		        WHERE a.kind = 'customer_wallet' AND a.wallet_id = w.id)`,
		"I3": `SELECT count(*)::text FROM wallets w WHERE reserved_micros <> (
		       SELECT coalesce(sum(amount_micros), 0) FROM wallet_reservations r WHERE r.wallet_id = w.id AND r.status = 'held')`,
		"I4": `SELECT count(*)::text FROM inference_requests r LEFT JOIN usage_records u ON u.request_id = r.id
		        WHERE r.status = 'settled' AND u.request_id IS NULL OR r.status = 'released' AND u.charge_micros > 0`,
		"I7": `SELECT count(*)::text FROM (SELECT * FROM usage_records WHERE charge_micros > 0) u
		         FULL JOIN (SELECT t.id, e.amount_micros FROM ledger_transactions t
		                      JOIN ledger_entries e ON e.transaction_id = t.id AND e.direction = 'debit'
		                     WHERE t.type = 'usage_capture') l
		           ON l.id = u.ledger_transaction_id AND l.amount_micros = u.charge_micros
		        WHERE u.request_id IS NULL OR l.id IS NULL`,
	} {
		if got := e.text(violations); got != "0" {
			e.t.Errorf("invariant %s: %s violations", name, got)
		}
	}
}

func (e *environment) alerted(event string) {
	e.t.Helper()
	if !strings.Contains(e.log.String(), `"event":"`+event+`"`) {
		e.t.Errorf("no alert %s; log:\n%s", event, e.log)
	}
}

func (r reply) expect(t *testing.T, status int, code string) {
	t.Helper()
	var body struct {
		Error struct{ Code string }
	}
	if err := json.Unmarshal([]byte(r.body), &body); err != nil || r.status != status || body.Error.Code != code {
		t.Errorf("got %d %s, want %d %s", r.status, r.body, status, code)
	}
	if wait := r.header.Get("Retry-After") != ""; wait != (status == 429 || status == 503) {
		t.Errorf("status %d, retry-after present: %v", status, wait)
	}
}

func TestCanonicalRequest(t *testing.T) {
	e := newEnvironment(t)
	var sent aigateway.ChatRequest
	e.onChat(func(_ context.Context, r aigateway.ChatRequest) (aigateway.ChatResponse, error) {
		sent = r
		e.expect("in_flight - - - -", requestRow, r.RequestID)
		e.expect("500000000 5382563 500000000", walletRow)
		return answer(1000, 500), nil
	})
	r := e.post(validBody)
	if r.status != 200 || !strings.Contains(r.body, `"content":"Dhaka"`) || !strings.Contains(r.body, `"id":"chatcmpl-`+r.id+`"`) ||
		!strings.Contains(r.body, `"usage":{"prompt_tokens":1000,"completion_tokens":500,"total_tokens":1500}`) {
		t.Errorf("got %d %s", r.status, r.body)
	}
	if limit := r.header.Get("X-Bdrouter-Max-Output-Tokens"); limit != "4096" || sent.MaxOutputTokens != 4096 {
		t.Errorf("cap in the header %q, sent %d", limit, sent.MaxOutputTokens)
	}
	want := aigateway.Route{Profile: "managed-default", Provider: "mock-upstream", Model: "mock-chat-1"}
	if sent.Route != want || sent.Messages[0].Parts[0].Text != prompt || sent.RequestID.String() != r.id {
		t.Errorf("sent %+v", sent)
	}

	e.expect("settled success 200 - -", requestRow, r.id)
	e.expect(sent.AttemptID.String()+" 4096 mock-upstream mock-chat-1 200", `SELECT concat_ws(' ', attempt_id, output_cap,
		served_provider, served_model, upstream_status) FROM inference_requests WHERE id = $1`, r.id)
	e.expect("captured 937500 inline", holdRow, r.id)
	e.expect("1000 500 provider_reported 0.0060000000 - 0.0075000000 937500 5382563 0", usageRow, r.id)
	e.expect("499062500 0 499062500", walletRow) // non-refundable credit is used first
	e.expect("1", "SELECT count(*)::text FROM ledger_transactions WHERE idempotency_key = 'usage:' || $1", r.id)
	e.expect("credit revenue_usage 937500 -, debit customer_wallet 937500 499062500", `
		SELECT string_agg(concat_ws(' ', direction, kind, amount_micros, coalesce(wallet_balance_after_micros::text, '-')), ', ' ORDER BY direction)
		  FROM ledger_entries e JOIN ledger_accounts a ON a.id = e.account_id
		  JOIN ledger_transactions t ON t.id = e.transaction_id WHERE t.type = 'usage_capture'`)
	e.expect("20 4096 500", `SELECT concat_ws(' ', price_snapshot ->> 'est_input_tokens', price_snapshot ->> 'output_cap',
		price_snapshot ->> 'reservation_safety_bps') FROM wallet_reservations WHERE request_id = $1`, r.id)
	e.invariants()

	if log := e.log.String(); strings.Contains(log, prompt) || strings.Contains(log, "Dhaka") || strings.Contains(log, e.key) {
		t.Errorf("the log holds content or the key:\n%s", log)
	}
}

func TestRefusedRequestsLeaveNoTrace(t *testing.T) {
	const noCap = ""
	for name, test := range map[string]struct {
		setup  string // run as the owner
		body   string
		status int
		code   string
		text   string // part of the message
		cap    string // the header
	}{
		"unknown field":       {"", strings.Replace(validBody, "{", `{"store":true,`, 1), 400, "unsupported_parameter", "", noCap},
		"stream options":      {"", strings.Replace(validBody, "{", `{"stream_options":{"include_usage":true},`, 1), 400, "invalid_request", "", noCap},
		"too large":           {"", strings.Replace(validBody, prompt, strings.Repeat("x", 10_000), 1), 413, "request_too_large", "", noCap},
		"unknown model":       {"", strings.Replace(validBody, "mock-chat-1", "other", 1), 404, "model_not_found", "", noCap},
		"route disabled":      {"UPDATE model_routes SET status = 'disabled'", validBody, 503, "model_unavailable", "", noCap},
		"provider disabled":   {"UPDATE providers SET status = 'disabled'", validBody, 503, "model_unavailable", "", noCap},
		"usage not verified":  {"UPDATE provider_models SET usage_reliability = 'unverified'", validBody, 503, "model_unavailable", "", noCap},
		"private model":       {"UPDATE models SET visibility = 'private'", validBody, 404, "model_not_found", "", noCap},
		"drain mode":          {"UPDATE system_settings SET value = 'true' WHERE key = 'inference_drain'", validBody, 503, "service_unavailable", "", noCap},
		"drain row missing":   {"DELETE FROM system_settings WHERE key = 'inference_drain'", validBody, 503, "service_unavailable", "", "4096"},
		"no streaming":        {"UPDATE provider_models SET capabilities = capabilities - 'streaming'", streamBody, 400, "unsupported_parameter", "", noCap},
		"bad capabilities":    {`UPDATE provider_models SET capabilities = '{"tools": 1}'`, validBody, 500, "internal_error", "", noCap},
		"provider price gone": {"UPDATE provider_price_versions SET effective_to = clock_timestamp()", validBody, 503, "pricing_unavailable", "", "4096"},
		"cap not verified":    {"UPDATE provider_models SET cap_verified = false", validBody, 503, "model_unavailable", "", noCap},
		"price expired":       {"UPDATE model_price_versions SET effective_to = clock_timestamp()", validBody, 503, "pricing_unavailable", "", "4096"},
		"exchange rate gone":  {"UPDATE fx_rates SET effective_to = clock_timestamp()", validBody, 503, "pricing_unavailable", "", "4096"},
		"wallet frozen":       {"UPDATE wallets SET status = 'frozen'", validBody, 403, "wallet_inactive", "", noCap},
		"wallet closed":       {"UPDATE wallets SET status = 'closed', balance_micros = 0, non_refundable_micros = 0", validBody, 403, "wallet_inactive", "", noCap},
		"frozen and in debt":  {"UPDATE wallets SET status = 'frozen', balance_micros = -1, non_refundable_micros = 0", validBody, 403, "wallet_inactive", "", noCap},
		"settings gone":       {"REVOKE SELECT ON system_settings FROM bdrouter_app", validBody, 503, "service_unavailable", "", noCap},
		"balance too small": {
			"UPDATE wallets SET balance_micros = 5382562, non_refundable_micros = 0", validBody, 402, "insufficient_balance",
			"this request needs a hold of 5.382563 BDT and 5.382562 BDT is available.", "4096",
		},
		"balance negative": {
			"UPDATE wallets SET balance_micros = -1, non_refundable_micros = 0", validBody, 402, "insufficient_balance",
			"nothing is available", noCap,
		},
		// Refused before the body is looked at, like a wrong key.
		"nothing available": {
			"UPDATE wallets SET balance_micros = 0, non_refundable_micros = 0", "{}", 402, "insufficient_balance",
			"nothing is available", noCap,
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnvironment(t)
			if test.setup != "" {
				e.exec(test.setup)
			}
			before := e.text(walletRow)
			r := e.post(test.body)
			r.expect(t, test.status, test.code)
			if !strings.Contains(r.body, test.text) || r.header.Get("X-Bdrouter-Max-Output-Tokens") != test.cap {
				t.Errorf("cap %q, body %s", r.header.Get("X-Bdrouter-Max-Output-Tokens"), r.body)
			}
			e.expect("0 0", "SELECT concat_ws(' ', (SELECT count(*) FROM inference_requests), (SELECT count(*) FROM wallet_reservations))")
			e.expect(before, walletRow)
			if n := e.calls.Load(); n != 0 {
				t.Errorf("%d calls to the gateway", n)
			}
		})
	}
}

func TestWithoutAGatewayNothingIsHeld(t *testing.T) {
	e := newEnvironment(t)
	e.service.gateway = nil
	e.post(validBody).expect(t, 503, "service_unavailable")
	e.expect("0", "SELECT count(*)::text FROM wallet_reservations")
}

func TestUnauthenticatedRequests(t *testing.T) {
	e := newEnvironment(t)
	want := e.postAs("", validBody)
	want.expect(t, 401, "invalid_api_key")
	for _, authorization := range []string{"Basic " + e.key, "Bearer", "Bearer nonsense", e.key} {
		if got := e.postAs(authorization, validBody); got.status != 401 || got.body != want.body {
			t.Errorf("got %d %s, want 401 %s", got.status, got.body, want.body)
		}
	}
	if r := e.postAs("bearer "+e.key, validBody); r.status != 200 {
		t.Errorf("scheme in lower case: %d", r.status)
	}
}

func TestFailuresReleaseTheHold(t *testing.T) {
	const provider, gateway = aigateway.FaultProvider, aigateway.FaultGateway
	billed := &aigateway.Usage{InputTokens: 1000, OutputTokens: 500, TotalTokens: 1500}
	for name, test := range map[string]struct {
		err    *aigateway.Error
		status int
		code   string
		row    string
		usage  string
	}{
		"provider error": {
			&aigateway.Error{FaultDomain: provider, UpstreamStatus: 500}, 502, "upstream_error", "released upstream_error 502 upstream_error -", "none",
		},
		"provider rate limit": {
			&aigateway.Error{FaultDomain: provider, Reason: aigateway.ReasonRateLimited, UpstreamStatus: 429},
			429, "rate_limit_exceeded", "released upstream_error 429 rate_limit_exceeded -", "none",
		},
		"provider timeout": {
			&aigateway.Error{FaultDomain: provider, Reason: aigateway.ReasonTimeout, UpstreamStatus: 504},
			504, "upstream_timeout", "released timeout 504 upstream_timeout -", "none",
		},
		"platform credential": {
			&aigateway.Error{FaultDomain: provider, Reason: aigateway.ReasonCredentials, UpstreamStatus: 401},
			503, "service_unavailable", "released platform_error 503 service_unavailable -", "none",
		},
		"gateway unreachable": {
			&aigateway.Error{FaultDomain: gateway, Reason: aigateway.ReasonUnreachable}, 503, "service_unavailable",
			"released gateway_error 503 service_unavailable -", "none",
		},
		"billed all the same": {
			&aigateway.Error{FaultDomain: provider, BilledUsage: billed, UpstreamStatus: 502}, 502, "upstream_error",
			"released upstream_error 502 upstream_error -", "1000 500 provider_reported 0.0000000000 0.0060000000 0.0000000000 0 5382563 0",
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnvironment(t)
			e.replies(aigateway.ChatResponse{}, test.err)
			r := e.post(validBody)
			r.expect(t, test.status, test.code)
			e.expect(test.row, requestRow, r.id)
			e.expect("released - inline", holdRow, r.id)
			e.expect(test.usage, usageRow, r.id)
			e.expect("500000000 0 500000000", walletRow)
			e.expect("0", captures)
			e.invariants()
		})
	}
}

const withdrawals = `
	SELECT coalesce(string_agg(concat_ws(' ', actor_type, action, after ->> 'finding', after ->> 'found_by', jsonb_array_length(after -> 'stopped_routes')), ', '), 'none')
	  FROM audit_logs WHERE action LIKE 'provider_model.%'`

func withdrawn(finding string) string {
	return "system provider_model.cap_withdrawn " + finding + " bdrouter_app 1"
}

func TestDroppedCapDisablesTheRoute(t *testing.T) {
	e := newEnvironment(t)
	e.replies(aigateway.ChatResponse{}, &aigateway.Error{FaultDomain: aigateway.FaultGateway, Reason: aigateway.ReasonCapNotEnforced, UpstreamStatus: 200})
	r := e.post(validBody)
	r.expect(t, 502, "upstream_error")
	e.expect("released gateway_error 502 upstream_error -", requestRow, r.id)
	e.alerted("output_cap_not_enforced")
	e.alerted("route_stopped")
	e.expect(withdrawn("cap_not_enforced"), withdrawals)
	e.post(validBody).expect(t, 503, "model_unavailable")
	e.invariants()
}

// When the usage is not known, the hold stays for deferred settlement.
func TestUnknownUsageKeepsTheHold(t *testing.T) {
	estimated := answer(1000, 500)
	estimated.Usage.Estimated = true
	noUsage := answer(0, 0)
	noUsage.Usage = nil
	onlyTotal := answer(0, 0)
	onlyTotal.Usage.TotalTokens = 5
	for name, test := range map[string]struct {
		response aigateway.ChatResponse
		err      error
		row      string
		alert    string
	}{
		"zero usage":        {answer(0, 0), nil, "settling - 200 - -", "usage_unknown"},
		"no usage":          {noUsage, nil, "settling - 200 - -", "usage_unknown"},
		"only a total":      {onlyTotal, nil, "settling - 200 - -", "usage_unknown"},
		"estimated usage":   {estimated, nil, "settling - 200 - -", "usage_unknown"},
		"negative usage":    {answer(1000, -1), nil, "settling - 200 - -", "usage_invalid"},
		"impossible usage":  {answer(1<<40, 1), nil, "settling - 200 - -", "usage_invalid"},
		"impossible output": {answer(1, 1<<40), nil, "settling - 200 - -", "usage_invalid"},
		"connection lost": {
			aigateway.ChatResponse{}, &aigateway.Error{FaultDomain: aigateway.FaultGateway, Reason: aigateway.ReasonOutcomeUnknown},
			"settling - 502 upstream_error gateway_connection_lost", "outcome_unknown",
		},
		"unplanned error": {
			aigateway.ChatResponse{}, errors.New("not an error of the port"),
			"settling - 502 upstream_error gateway_connection_lost", "outcome_unknown",
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnvironment(t)
			e.replies(test.response, test.err)
			r := e.post(validBody)
			if test.err != nil {
				r.expect(t, 502, "upstream_error")
			} else if r.status != 200 || !strings.Contains(r.body, "Dhaka") || strings.Contains(r.body, `"usage"`) {
				t.Errorf("got %d %s", r.status, r.body)
			}
			e.expect(test.row, requestRow, r.id)
			// "Dhaka" has 5 bytes: 2 tokens and 8 for the message.
			rule := "estimate_allowed success 10 10"
			if test.err != nil {
				rule = "provider_usage_only gateway_error 0 10"
			}
			e.expect(rule, deferralRow, r.id)
			e.expect("held - -", holdRow, r.id)
			e.expect("none", usageRow, r.id)
			e.expect("500000000 5382563 500000000", walletRow)
			e.expect("0", "SELECT count(*)::text FROM reconciliation_items")
			e.alerted(test.alert)
			e.invariants()
		})
	}
}

func TestBackstopTimeout(t *testing.T) {
	e := newEnvironment(t)
	e.exec("UPDATE system_settings SET value = '1' WHERE key = 'max_request_duration'")
	e.onChat(func(ctx context.Context, r aigateway.ChatRequest) (aigateway.ChatResponse, error) {
		<-ctx.Done()
		e.expect("in_flight - - - core_backstop_timeout", requestRow, r.RequestID)
		return aigateway.ChatResponse{}, &aigateway.Error{FaultDomain: aigateway.FaultGateway, Reason: aigateway.ReasonOutcomeUnknown}
	})
	r := e.post(validBody)
	r.expect(t, 504, "upstream_timeout")
	e.expect("settling - 504 upstream_timeout core_backstop_timeout", requestRow, r.id)
	e.expect("provider_usage_only timeout 0 10", deferralRow, r.id)
	e.alerted("backstop_timeout")
	e.expect("held - -", holdRow, r.id)
	e.invariants()
}

func TestDisconnectIsDrainedAndCharged(t *testing.T) {
	e := newEnvironment(t)
	customer, disconnect := context.WithCancel(t.Context())
	defer disconnect()
	e.onChat(func(ctx context.Context, r aigateway.ChatRequest) (aigateway.ChatResponse, error) {
		disconnect()
		time.Sleep(300 * time.Millisecond) // until the server has noticed
		return answer(1000, 500), ctx.Err()
	})
	r, err := http.NewRequestWithContext(customer, http.MethodPost, e.server.URL+"/v1/chat/completions", strings.NewReader(validBody))
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Authorization", "Bearer "+e.key)
	if response, err := e.server.Client().Do(r); err == nil {
		_ = response.Body.Close()
		t.Fatal("the customer got an answer")
	}
	for range 100 {
		if e.text("SELECT count(*)::text FROM inference_requests WHERE status = 'settled'") == "1" {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	id := e.text("SELECT id::text FROM inference_requests")
	e.expect("settled client_cancelled - - -", requestRow, id)
	e.expect("captured 937500 inline", holdRow, id)
	e.expect("499062500 0 499062500", walletRow)
	e.invariants()
}

func TestChargeAboveTheHold(t *testing.T) {
	e := newEnvironment(t)
	e.replies(answer(5000, 4096), nil) // example D
	e.exec("UPDATE wallets SET balance_micros = 6000000, non_refundable_micros = 100")
	r := e.post(validBody)
	if r.status != 200 {
		t.Fatalf("got %d %s", r.status, r.body)
	}
	e.expect("settled success 200 - -", requestRow, r.id)
	e.expect("captured 6682500 inline", holdRow, r.id)
	e.expect("5000 4096 provider_reported 0.0427680000 - 0.0534600000 6682500 5382563 1299937", usageRow, r.id)
	e.expect("-682500 0 0", walletRow)
	e.alerted("overage")
	e.post(validBody).expect(t, 402, "insufficient_balance")
}

// Reported output above the cap is not captured without a person (working default of Q19).
func TestOutputAboveTheCap(t *testing.T) {
	e := newEnvironment(t)
	e.replies(answer(1000, 101), nil)
	r := e.post(strings.Replace(validBody, "{", `{"max_tokens":100,`, 1))
	if r.status != 200 || r.header.Get("X-Bdrouter-Max-Output-Tokens") != "100" || !strings.Contains(r.body, `"completion_tokens":101`) {
		t.Fatalf("got %d %s", r.status, r.body)
	}
	e.expect("settling - 200 - -", requestRow, r.id)
	e.expect("manual_review success 10 10", deferralRow, r.id)
	e.expect("held - -", holdRow, r.id)
	e.expect("none", usageRow, r.id)
	e.expect("0", captures)
	e.expect("usage_above_cap critical 101", `SELECT concat_ws(' ', code, severity, observed ->> 'output_tokens')
		FROM reconciliation_items WHERE subject_id = $1`, r.id)
	e.alerted("output_above_cap")
	e.alerted("route_stopped")
	e.expect(withdrawn("output_above_cap"), withdrawals)
	e.invariants()
	// The next hold would be no upper bound, so nothing more is served until a person has verified the cap.
	e.post(validBody).expect(t, 503, "model_unavailable")
	e.expect("1", "SELECT count(*)::text FROM wallet_reservations")
}

// The cap itself is allowed, and only a count of the provider is a proof against it.
func TestWhatIsNoProofAgainstTheCap(t *testing.T) {
	estimated := answer(1000, 5000)
	estimated.Usage.Estimated = true
	for name, test := range map[string]struct {
		response aigateway.ChatResponse
		err      error
		hold     string
	}{
		"as much as the cap":     {answer(1000, 100), nil, "captured 437500 inline"},
		"an estimate above it":   {estimated, nil, "held - -"},
		"a count that is absurd": {answer(1000, 1<<40), nil, "held - -"},
		"an estimate of a failure": {aigateway.ChatResponse{}, &aigateway.Error{
			FaultDomain: aigateway.FaultProvider, BilledUsage: estimated.Usage,
		}, "released - inline"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnvironment(t)
			e.replies(test.response, test.err)
			r := e.post(strings.Replace(validBody, "{", `{"max_tokens":100,`, 1))
			e.expect(test.hold, holdRow, r.id)
			e.expect("none", withdrawals)
			e.replies(answer(1000, 500), nil)
			if r := e.post(validBody); r.status != 200 {
				t.Errorf("got %d %s", r.status, r.body)
			}
			e.invariants()
		})
	}
}

// Many answers above the cap at once stop the routes once, and every one of the holds stays.
func TestManyAnswersAboveTheCap(t *testing.T) {
	const requests = 12
	e := newEnvironment(t)
	var waiting sync.WaitGroup
	waiting.Add(requests)
	e.onChat(func(context.Context, aigateway.ChatRequest) (aigateway.ChatResponse, error) {
		waiting.Done()
		waiting.Wait()
		return answer(1000, 4097), nil
	})
	var group sync.WaitGroup
	for range requests {
		group.Go(func() {
			if r := e.post(validBody); r.status != 200 {
				t.Errorf("got %d %s", r.status, r.body)
			}
		})
	}
	group.Wait()
	e.expect(withdrawn("output_above_cap"), withdrawals)
	e.expect("12", "SELECT count(*)::text FROM wallet_reservations WHERE status = 'held'")
	if n := strings.Count(e.log.String(), `"event":"route_stopped"`); n != 1 {
		t.Errorf("%d alerts", n)
	}
	e.post(validBody).expect(t, 503, "model_unavailable")
	e.invariants()
}

// The request is stored for a person before the routes are stopped, so nothing of it is lost when that fails.
func TestTheCapCannotBeWithdrawn(t *testing.T) {
	e := newEnvironment(t)
	e.exec("REVOKE EXECUTE ON FUNCTION withdraw_output_cap FROM bdrouter_app")
	e.replies(answer(1000, 4097), nil)
	r := e.post(validBody)
	if r.status != 200 {
		t.Errorf("got %d %s", r.status, r.body)
	}
	e.expect("settling - 200 - -", requestRow, r.id)
	e.alerted("route_not_disabled")
	e.expect("none", withdrawals)
	e.exec("GRANT EXECUTE ON FUNCTION withdraw_output_cap TO bdrouter_app")
	e.post(validBody) // the next one tries again
	e.expect(withdrawn("output_above_cap"), withdrawals)
	e.post(validBody).expect(t, 503, "model_unavailable")
	e.invariants()
}

// The statement that places the hold decides on its own, whatever was seen before it.
func TestAdmissionDoesNotTrustTheEarlyLook(t *testing.T) {
	e := newEnvironment(t)
	access, err := e.service.keys.Check(t.Context(), e.key, apikeys.ScopeInference, netip.Addr{})
	if err != nil {
		t.Fatal(err)
	}
	call, problem := parseChat([]byte(validBody), manyMessages)
	if problem != nil {
		t.Fatal(problem)
	}
	for change, status := range map[string]int{
		"UPDATE wallets SET status = 'frozen', balance_micros = 500000000":                      403,
		"UPDATE wallets SET status = 'active', balance_micros = 100, non_refundable_micros = 0": 402,
	} {
		e.exec(change)
		_, err := e.service.admit(t.Context(), http.Header{}, access, call)
		var refused *refusal
		if !errors.As(err, &refused) || refused.answer.Status != status {
			t.Errorf("%s: got %v, want %d", change, err, status)
		}
	}
	e.expect("0", "SELECT count(*)::text FROM wallet_reservations")
}

func TestSettingsSetTheHoldAndTheCap(t *testing.T) {
	e := newEnvironment(t)
	e.exec("UPDATE system_settings SET value = '1000' WHERE key = 'reservation_safety_bps'")
	e.exec("UPDATE system_settings SET value = '100' WHERE key = 'platform_output_cap'")
	e.exec("UPDATE system_settings SET value = '60' WHERE key = 'max_request_duration'")
	e.replies(answer(20, 10), nil)
	r := e.post(validBody)
	if limit := r.header.Get("X-Bdrouter-Max-Output-Tokens"); r.status != 200 || limit != "100" {
		t.Errorf("got %d, cap %s", r.status, limit)
	}
	// (20 x 2.50 + 100 x 10.00) x 125 x 1.10; the lease lasts 1 + 1 minutes, the hold 1 + 5 + 10.
	e.expect("144375 120 960", `SELECT concat_ws(' ', amount_micros, extract(epoch FROM lease_until - created_at)::int,
		extract(epoch FROM expires_at - created_at)::int) FROM wallet_reservations WHERE request_id = $1`, r.id)
}

func TestContentFilterWithUsageIsCharged(t *testing.T) {
	e := newEnvironment(t)
	filtered := answer(1000, 500)
	filtered.FinishReason = "content_filter"
	e.replies(filtered, nil)
	r := e.post(validBody)
	if r.status != 200 || !strings.Contains(r.body, `"finish_reason":"content_filter"`) {
		t.Errorf("got %d %s", r.status, r.body)
	}
	e.expect("settled content_filtered 200 - -", requestRow, r.id)
	e.expect("captured 937500 inline", holdRow, r.id)
	e.invariants()
}

func TestDatabaseFailureAtSettlement(t *testing.T) {
	t.Run("a short interruption is retried", func(t *testing.T) {
		e := newEnvironment(t)
		e.onChat(func(context.Context, aigateway.ChatRequest) (aigateway.ChatResponse, error) {
			// The next statement of the application finds its connection dead. Only the
			// superuser that the test connects as may cause that.
			e.exec("SET ROLE NONE")
			e.exec(`SELECT pg_terminate_backend(pid, 5000) FROM pg_stat_activity
				WHERE datname = current_database() AND pid <> pg_backend_pid()`)
			return answer(1000, 500), nil
		})
		r := e.post(validBody)
		if r.status != 200 {
			t.Errorf("got %d %s", r.status, r.body)
		}
		e.expect("settled success 200 - -", requestRow, r.id)
		e.expect("499062500 0 499062500", walletRow)
		e.invariants()
	})
	// A restart takes seconds, in which every connection is refused at once.
	t.Run("a restart is waited out", func(t *testing.T) {
		e := newEnvironment(t)
		var name string
		server, err := pgx.Connect(t.Context(), os.Getenv("TEST_DATABASE_URL")) // its own database
		if err == nil {
			err = e.owner.QueryRow(t.Context(), "SELECT current_database()").Scan(&name)
		}
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = server.Close(context.WithoutCancel(t.Context())) }()
		accept := func(yes string) {
			if _, err := server.Exec(t.Context(), "ALTER DATABASE "+name+" ALLOW_CONNECTIONS "+yes); err != nil {
				t.Error(err)
			}
		}
		up := make(chan struct{})
		e.onChat(func(context.Context, aigateway.ChatRequest) (aigateway.ChatResponse, error) {
			accept("false")
			if _, err := server.Exec(t.Context(), `SELECT pg_terminate_backend(pid, 5000) FROM pg_stat_activity
				WHERE datname = $1 AND usename = current_user AND application_name = 'bdrouter' AND pid <> $2`,
				name, int64(e.owner.PgConn().PID())); err != nil {
				t.Error(err)
			}
			go func() { defer close(up); time.Sleep(3 * time.Second); accept("true") }()
			return answer(1000, 500), nil
		})
		r := e.post(validBody)
		<-up
		if r.status != 200 {
			t.Errorf("got %d %s", r.status, r.body)
		}
		e.expect("settled success 200 - -", requestRow, r.id)
		e.expect("499062500 0 499062500", walletRow)
		e.invariants()
	})
	t.Run("a lasting failure keeps the hold", func(t *testing.T) {
		e := newEnvironment(t)
		e.exec("REVOKE INSERT ON ledger_entries FROM bdrouter_app") // the last money step fails
		r := e.post(validBody)
		if r.status != 200 || !strings.Contains(r.body, "Dhaka") {
			t.Errorf("got %d %s", r.status, r.body)
		}
		e.expect("in_flight - - - -", requestRow, r.id)
		e.expect("held - -", holdRow, r.id)
		e.expect("none", usageRow, r.id)
		e.expect("500000000 5382563 500000000", walletRow)
		e.alerted("settlement_failed")
		e.invariants()
	})
}

// TestConcurrentAdmission sends more requests than the balance covers, all at once.
func TestConcurrentAdmission(t *testing.T) {
	const requests, affordable = 24, 7
	e := newEnvironment(t)
	e.exec("UPDATE wallets SET balance_micros = $1, non_refundable_micros = 0", affordable*hold+hold-1)

	// No admitted request ends before every other request was refused.
	finish := make(chan struct{})
	e.onChat(func(context.Context, aigateway.ChatRequest) (aigateway.ChatResponse, error) {
		<-finish
		return answer(1000, 500), nil
	})
	var statuses sync.Map
	var refused atomic.Int64
	var group sync.WaitGroup
	for i := range requests {
		group.Go(func() {
			r := e.post(validBody)
			statuses.Store(i, r.status)
			if r.status == 402 && refused.Add(1) == requests-affordable {
				close(finish)
			}
		})
	}
	done := make(chan struct{})
	go func() { group.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		e.t.Errorf("%d refused, %d dispatched", refused.Load(), e.calls.Load())
		close(finish)
		<-done
	}
	served := 0
	statuses.Range(func(_, status any) bool {
		if status == 200 {
			served++
		} else if status != 402 {
			t.Errorf("unexpected status %v", status)
		}
		return true
	})
	if served != affordable || e.calls.Load() != affordable {
		t.Errorf("%d served, %d dispatched, want %d", served, e.calls.Load(), affordable)
	}
	e.expect("7", "SELECT count(*)::text FROM wallet_reservations WHERE status = 'captured'")
	e.expect("7", "SELECT count(*)::text FROM inference_requests")
	e.expect("0", "SELECT reserved_micros::text FROM wallets")
	e.expect("6562500", captured) // 7 x 937,500
}

const captured = "SELECT sum(captured_micros)::text FROM wallet_reservations"

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}
