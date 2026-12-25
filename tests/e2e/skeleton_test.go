//go:build e2e

// Package e2e sends real HTTP requests to the whole development environment, with the real
// gateway in between, and then looks at the database. The requests are those of a customer who
// signed up through the Management API and the mail catcher.
//
//   - access_test.go: the sign-up, a staff login, a suspension, limits, and Valkey away
//   - catalog_test.go: prices that change during a request, drain mode with a restart of the gateway, and a
//     probe in the split processes
//   - faults_test.go: parts of the platform fail in the middle of a request
//   - relay_test.go: streaming
//   - skeleton_test.go: requests without streaming (work package 1.10 of the roadmap)
//
// All tests share one stack and one wallet, that of the customer. The skeleton spends the wallet, so it is the last
// file by name, which is the order in which Go runs them.
package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	mockupstream "github.com/rtlbd/bdrouter/tests/mock-upstream"
)

// The prices and the exchange rate of the canonical example, docs/BILLING_DESIGN.md section
// 4.3. They are ILLUSTRATIVE. They are written here a second time, and not read from the
// database, so that the test computes a charge on its own.
var (
	inputUSDPerToken  = big.NewRat(250, 100*1_000_000)
	outputUSDPerToken = big.NewRat(1000, 100*1_000_000)
	bdtPerUSD         = big.NewRat(125, 1)
)

// expectedCharge is ceil((input × 2.50 + output × 10.00) / 1,000,000 × 125 × 1,000,000).
func expectedCharge(input, output int64) int64 {
	usd := new(big.Rat).Add(
		new(big.Rat).Mul(big.NewRat(input, 1), inputUSDPerToken),
		new(big.Rat).Mul(big.NewRat(output, 1), outputUSDPerToken))
	micros := usd.Mul(usd, bdtPerUSD)
	micros.Mul(micros, big.NewRat(1_000_000, 1))
	up := new(big.Int).Add(micros.Num(), new(big.Int).Sub(micros.Denom(), big.NewInt(1)))
	return up.Div(up, micros.Denom()).Int64()
}

type object = map[string]any

// marker is what the provider sends and no customer may see.
const marker = "must-not-reach-the-customer"

type reply struct {
	status int
	header http.Header
	body   string
}

func (r reply) id() string { return r.header.Get("X-Request-Id") }

func (r reply) errorCode() string {
	var body struct{ Error struct{ Code string } }
	_ = json.Unmarshal([]byte(r.body), &body)
	return body.Error.Code
}

// chat is a request whose answer the directive scripts, with the given fields added.
func chat(d mockupstream.Directive, extra object) object {
	body := object{"model": "mock-chat-1", "messages": []object{{"role": "user", "content": "Hello " + d.String()}}}
	for name, value := range extra {
		body[name] = value
	}
	return body
}

func newRequest(ctx context.Context, body object) (*http.Request, error) {
	return newRequestWith(ctx, env.apiKey, body)
}

func newRequestWith(ctx context.Context, key string, body object) (*http.Request, error) {
	data, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, env.core+"/v1/chat/completions", bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	request.Header.Set("Authorization", "Bearer "+key)
	request.Header.Set("Content-Type", "application/json")
	return request, nil
}

func send(body object) (reply, error) { return sendWith(env.apiKey, body) }

func sendWith(key string, body object) (reply, error) {
	request, err := newRequestWith(context.Background(), key, body)
	if err != nil {
		return reply{}, err
	}
	client := http.Client{Timeout: 5 * time.Minute, Transport: &http.Transport{DisableKeepAlives: true}} // Core restarts
	response, err := client.Do(request)
	if err != nil {
		return reply{}, err
	}
	defer func() { _ = response.Body.Close() }()
	text, err := io.ReadAll(response.Body)
	return reply{response.StatusCode, response.Header, string(text)}, err
}

func post(t *testing.T, body object, wantStatus int) reply {
	t.Helper()
	r, err := send(body)
	if err != nil {
		t.Fatal(err)
	}
	if r.status != wantStatus {
		t.Fatalf("got %d %s, want %d", r.status, r.body, wantStatus)
	}
	return r
}

// one returns the single value of a query.
func one[T any](t *testing.T, db *pgxpool.Pool, sql string, args ...any) T {
	t.Helper()
	var value T
	if err := db.QueryRow(t.Context(), sql, args...).Scan(&value); err != nil {
		t.Fatalf("%v\n%s", err, sql)
	}
	return value
}

func equal[T comparable](t *testing.T, what string, got, want T) {
	t.Helper()
	if got != want {
		t.Errorf("%s: got %v, want %v", what, got, want)
	}
}

type wallet struct {
	Balance  int64 `json:"balance_micros"`
	Reserved int64 `json:"reserved_micros"`
}

func theWallet(t *testing.T) wallet {
	t.Helper()
	var w wallet
	if err := env.db.QueryRow(t.Context(), "SELECT balance_micros, reserved_micros FROM wallets WHERE org_id = $1", env.customer.orgID).Scan(&w.Balance, &w.Reserved); err != nil {
		t.Fatal(err)
	}
	return w
}

// money is everything of the database that a request can change, as text.
func money(t *testing.T) string {
	t.Helper()
	return one[string](t, env.db, `SELECT concat_ws(E'\n',
		(SELECT string_agg(w::text, E'\n' ORDER BY id) FROM wallets w),
		(SELECT string_agg(h::text, E'\n' ORDER BY id) FROM wallet_reservations h),
		(SELECT string_agg(r::text, E'\n' ORDER BY id) FROM inference_requests r),
		(SELECT string_agg(u::text, E'\n' ORDER BY request_id) FROM usage_records u),
		(SELECT string_agg(x::text, E'\n' ORDER BY id) FROM ledger_transactions x),
		(SELECT string_agg(e::text, E'\n' ORDER BY id) FROM ledger_entries e))`)
}

// invariants checks I1, I2 and I3 of docs/BILLING_DESIGN.md section 14.1.
func invariants(t *testing.T) {
	t.Helper()
	for name, violations := range map[string]string{
		"I1, debits equal credits": `SELECT count(*) FROM (SELECT 1 FROM ledger_entries GROUP BY transaction_id, currency
			HAVING sum(CASE direction WHEN 'debit' THEN amount_micros ELSE -amount_micros END) <> 0) v`,
		"I2, the balance is the sum of the ledger": `SELECT count(*) FROM wallets w WHERE balance_micros <> (
			SELECT sum(CASE e.direction WHEN 'credit' THEN amount_micros ELSE -amount_micros END)
			  FROM ledger_entries e JOIN ledger_accounts a ON a.id = e.account_id WHERE a.wallet_id = w.id)`,
		"I3, the reserved amount is the sum of the open holds": `SELECT count(*) FROM wallets w WHERE reserved_micros <> (
			SELECT coalesce(sum(amount_micros), 0) FROM wallet_reservations r WHERE r.wallet_id = w.id AND r.status = 'held')`,
	} {
		equal(t, "violations of invariant "+name, one[int64](t, env.db, violations), 0)
	}
}

// noTrace checks that a refused request left no request row and no reservation.
func noTrace(t *testing.T, id string) {
	t.Helper()
	equal(t, "requests and reservations of "+id, one[int64](t, env.db, `SELECT
		(SELECT count(*) FROM inference_requests WHERE id = $1) + (SELECT count(*) FROM wallet_reservations WHERE request_id = $1)`, id), 0)
}

// received returns what the mock upstream has recorded under the id of a directive.
func received(t *testing.T, id string) []mockupstream.Record {
	t.Helper()
	response, err := http.Get(env.mock + "/_mock/requests?id=" + url.QueryEscape(id))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	var list mockupstream.RecordList
	if err := json.NewDecoder(response.Body).Decode(&list); err != nil {
		t.Fatal(err)
	}
	return list.Requests
}

// upstream returns how many requests of that directive reached the mock.
func upstream(t *testing.T, id string) int {
	t.Helper()
	return len(received(t, id))
}

func usage(prompt, completion int64) *mockupstream.Usage {
	return &mockupstream.Usage{Prompt: &prompt, Completion: &completion}
}

// settled checks everything that a successful request must leave behind.
func settled(t *testing.T, r reply, before wallet, input, output int64) {
	t.Helper()
	charge := expectedCharge(input, output)
	id := r.id()
	equal(t, "request", one[string](t, env.db, `SELECT concat_ws(' ', status, outcome, http_status, served_provider, served_model)
		FROM inference_requests WHERE id = $1`, id), "settled success 200 mock-upstream mock-chat-1")
	equal(t, "reservation", one[string](t, env.db, `SELECT string_agg(concat_ws(' ', status, captured_micros), ', ')
		FROM wallet_reservations WHERE request_id = $1`, id), fmt.Sprintf("captured %d", charge))
	equal(t, "usage records", one[string](t, env.db, `SELECT string_agg(concat_ws(' ', usage_source, input_tokens, output_tokens, total_tokens, charge_micros), ', ')
		FROM usage_records WHERE request_id = $1`, id), fmt.Sprintf("provider_reported %d %d %d %d", input, output, input+output, charge))
	equal(t, "ledger transactions", one[string](t, env.db, `SELECT string_agg(concat_ws(' ', type, idempotency_key), ', ')
		FROM ledger_transactions WHERE reference_id = $1`, id), "usage_capture usage:"+id)
	equal(t, "ledger entries", one[string](t, env.db, `SELECT string_agg(concat_ws(' ', a.kind, e.direction, e.amount_micros), ', ' ORDER BY e.direction)
		FROM ledger_entries e JOIN ledger_accounts a ON a.id = e.account_id JOIN ledger_transactions t ON t.id = e.transaction_id
		WHERE t.idempotency_key = $1`, "usage:"+id), fmt.Sprintf("revenue_usage credit %[1]d, customer_wallet debit %[1]d", charge))
	equal(t, "wallet", theWallet(t), wallet{before.Balance - charge, before.Reserved})
	invariants(t)
}

// onlyDocumentedHeaders checks that every header is written by Core: those of
// docs/API_SPECIFICATION.md section 3.10 and the general ones of an HTTP answer.
func onlyDocumentedHeaders(t *testing.T, r reply) {
	t.Helper()
	allowed := []string{"X-Request-Id", "X-Bdrouter-Max-Output-Tokens", "Retry-After",
		"X-Ratelimit-Limit-Requests", "X-Ratelimit-Remaining-Requests", "X-Ratelimit-Reset-Requests",
		"X-Ratelimit-Limit-Tokens", "X-Ratelimit-Remaining-Tokens", "X-Ratelimit-Reset-Tokens",
		"Cache-Control", "Content-Length", "Content-Type", "Date", "X-Content-Type-Options"}
	for name, values := range r.header {
		if !slices.Contains(allowed, name) || strings.Contains(strings.Join(values, " "), marker) {
			t.Errorf("header %s: %q", name, values)
		}
	}
}

// The cases run in order, because they share the one wallet.
func TestSkeleton(t *testing.T) {
	var first, failedID string // a settled and a released request, for the replay

	t.Run("canonical request", func(t *testing.T) {
		before, cost := theWallet(t), 0.5
		r := post(t, chat(mockupstream.Directive{
			ID: "canonical", Usage: usage(1000, 500), UsageCost: &cost, Headers: map[string]string{"X-Custom": marker, "Openai-Organization": marker},
		}, nil), http.StatusOK)
		first = r.id()
		settled(t, r, before, 1000, 500)
		equal(t, "charge of the canonical example", before.Balance-theWallet(t).Balance, 937_500)
		equal(t, "upstream requests", upstream(t, "canonical"), 1)

		// The whole answer is compared, so that a field too many is a failure as well.
		var body object
		if err := json.Unmarshal([]byte(r.body), &body); err != nil {
			t.Fatal(err)
		}
		if created, _ := body["created"].(float64); time.Since(time.Unix(int64(created), 0)).Abs() > time.Minute {
			t.Errorf("created: %v", body["created"])
		}
		delete(body, "created")
		got, _ := json.Marshal(body)
		equal(t, "answer", string(got), `{"choices":[{"finish_reason":"stop","index":0,"message":{"content":"mock-1 mock-2 mock-3 ","role":"assistant"}}],`+
			`"id":"chatcmpl-`+r.id()+`","model":"mock-chat-1","object":"chat.completion","usage":{"completion_tokens":500,"prompt_tokens":1000,"total_tokens":1500}}`)
		equal(t, "x-bdrouter-max-output-tokens", r.header.Get("X-Bdrouter-Max-Output-Tokens"), "4096")
		onlyDocumentedHeaders(t, r)
		observe(t, object{"status": r.status, "headers": r.header, "body": json.RawMessage(r.body), "wallet_before": before, "wallet_after": theWallet(t)})
	})

	t.Run("charge is rounded up", func(t *testing.T) {
		charges := object{}
		for _, tokens := range [][2]int64{{1, 0}, {1, 1}, {7, 3}, {12_345, 678}} { // 312.5 micros per input token
			before := theWallet(t)
			r := post(t, chat(mockupstream.Directive{Usage: usage(tokens[0], tokens[1])}, nil), http.StatusOK)
			settled(t, r, before, tokens[0], tokens[1])
			charges[fmt.Sprintf("%d+%d", tokens[0], tokens[1])] = before.Balance - theWallet(t).Balance
		}
		observe(t, charges)
	})

	t.Run("output cap", func(t *testing.T) {
		seen := object{}
		for requested, want := range map[int]string{1: "16", 300: "300", 1_000_000: "16384"} {
			before := theWallet(t)
			id := fmt.Sprintf("cap-%d", requested)
			r := post(t, chat(mockupstream.Directive{ID: id, Usage: usage(10, 100_000)}, object{"max_tokens": requested}), http.StatusOK)
			got := r.header.Get("X-Bdrouter-Max-Output-Tokens")
			equal(t, "x-bdrouter-max-output-tokens", got, want)
			// The mock stops at the cap that reached it.
			var output int64
			if _, err := fmt.Sscan(want, &output); err != nil {
				t.Fatal(err)
			}
			settled(t, r, before, 10, output)
			equal(t, "overage", one[int64](t, env.db, "SELECT overage_micros FROM usage_records WHERE request_id = $1", r.id()), 0)
			seen[fmt.Sprint(requested)] = got
		}
		observe(t, seen)
	})

	t.Run("upstream error releases the hold", func(t *testing.T) {
		seen := object{}
		// docs/API_SPECIFICATION.md section 3.9.3. A 401 means that the provider refused the
		// credential of the platform, which is no fault of the customer.
		for status, want := range map[int]struct {
			status        int
			code, outcome string
		}{
			http.StatusBadRequest:          {http.StatusBadRequest, "invalid_request", "upstream_error"},
			http.StatusUnauthorized:        {http.StatusServiceUnavailable, "service_unavailable", "platform_error"},
			http.StatusInternalServerError: {http.StatusBadGateway, "upstream_error", "upstream_error"},
		} {
			before, id := theWallet(t), fmt.Sprintf("error-%d", status)
			r := post(t, chat(mockupstream.Directive{ID: id, Status: status, ErrorMessage: marker, Headers: map[string]string{"X-Custom": marker}}, nil), want.status)
			equal(t, "error code", r.errorCode(), want.code)
			failedID = r.id()
			if n := upstream(t, id); n == 0 {
				t.Error("the request did not reach the provider")
			}
			if strings.Contains(r.body, marker) || strings.Contains(strings.ToLower(r.body), "bifrost") {
				t.Errorf("text of the provider or the gateway: %s", r.body)
			}
			onlyDocumentedHeaders(t, r)
			equal(t, "request", one[string](t, env.db, "SELECT status || ' ' || outcome FROM inference_requests WHERE id = $1", r.id()), "released "+want.outcome)
			equal(t, "reservation", one[string](t, env.db, "SELECT concat_ws(' ', status, captured_micros) FROM wallet_reservations WHERE request_id = $1", r.id()), "released")
			equal(t, "usage records and ledger transactions", one[int64](t, env.db, `SELECT (SELECT count(*) FROM usage_records WHERE request_id = $1)
				+ (SELECT count(*) FROM ledger_transactions WHERE reference_id = $1)`, r.id()), 0)
			equal(t, "wallet", theWallet(t), before)
			seen[fmt.Sprint(status)] = object{"status": r.status, "body": json.RawMessage(r.body)}
		}
		invariants(t)
		observe(t, seen)
	})

	t.Run("replay changes nothing", func(t *testing.T) {
		// The settlement code is an internal package of another module, so the attempt is a
		// test there, which calls it for these requests on this database.
		if first == "" || failedID == "" {
			t.Fatal("the cases before this one served no request")
		}
		before := money(t)
		replay := exec.Command("go", "test", "-tags", "e2e", "-count=1", "-v", "-run", "^TestReplayOfServedRequests$", "./internal/billing")
		replay.Dir = repo + "/apps/core"
		replay.Env = append(env.env, "E2E_DATABASE_URL="+env.appURL, "E2E_REQUEST_IDS="+first+","+failedID)
		output, err := replay.CombinedOutput()
		if err != nil || !strings.Contains(string(output), "--- PASS: TestReplayOfServedRequests ") {
			t.Fatalf("%v\n%s", err, output)
		}
		equal(t, "the database", money(t), before)
		observe(t, "every replay was refused and no row changed")
	})

	t.Run("unknown field never reaches the gateway", func(t *testing.T) {
		requests := func() int64 { // without the calls of BDRouter itself: canaries and the checks of the routes
			return one[int64](t, env.gateway, `SELECT count(*) FROM logs WHERE coalesce(metadata, '') NOT LIKE '%"purpose"%'`)
		}
		// The gateway writes its log late. A request that does reach it shows when it is done.
		served := func() int64 {
			r := post(t, chat(mockupstream.Directive{}, nil), http.StatusOK)
			attempt := one[string](t, env.db, "SELECT attempt_id::text FROM inference_requests WHERE id = $1", r.id())
			for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
				if one[int64](t, env.gateway, "SELECT count(*) FROM logs WHERE id = $1 AND status = 'success'", attempt) == 1 {
					return requests()
				}
			}
			t.Fatal("the gateway did not log the control request")
			return 0
		}
		logged, before := served(), money(t)
		for _, field := range []object{{"fallbacks": []string{"mock-upstream/mock-chat-1"}}, {"no_such_field": 1}} {
			r := post(t, chat(mockupstream.Directive{ID: "unknown-field"}, field), http.StatusBadRequest)
			equal(t, "error code", r.errorCode(), "unsupported_parameter")
			noTrace(t, r.id())
		}
		equal(t, "the database", money(t), before)
		equal(t, "upstream requests", upstream(t, "unknown-field"), 0)
		equal(t, "requests in the log of the gateway", served(), logged+1)
		observe(t, "400 unsupported_parameter, no row, no request at the gateway or the provider")
	})

	// A request with this cap needs a hold of about 21.5 BDT.
	expensive := object{"max_tokens": 16384}

	t.Run("concurrent requests", func(t *testing.T) {
		const parallel = 40
		// The ids have one length, so every request needs the same hold.
		delay := 6000
		body := func(i int) object {
			return chat(mockupstream.Directive{ID: fmt.Sprintf("parallel-%03d", i), FirstByteDelayMS: &delay}, expensive)
		}
		probe := post(t, body(999), http.StatusOK)
		hold := one[int64](t, env.db, "SELECT original_amount_micros FROM wallet_reservations WHERE request_id = $1", probe.id())
		before := theWallet(t)
		covered := before.Balance / hold
		if covered < 2 || covered >= parallel {
			t.Fatalf("the balance covers %d of %d requests, so the case shows nothing", covered, parallel)
		}

		replies, errs := make([]reply, parallel), make([]error, parallel)
		var all sync.WaitGroup
		for i := range parallel {
			all.Go(func() { replies[i], errs[i] = send(body(i)) })
		}
		finished := make(chan struct{})
		go func() { all.Wait(); close(finished) }()
		var highest, holds int64
		for running := true; running; {
			select {
			case <-finished:
				running = false
			case <-time.After(50 * time.Millisecond):
				w := theWallet(t)
				if w.Reserved > w.Balance {
					t.Errorf("reserved %d of a balance of %d", w.Reserved, w.Balance)
				}
				highest = max(highest, w.Reserved)
				holds = max(holds, one[int64](t, env.db, "SELECT count(*) FROM wallet_reservations WHERE status = 'held'"))
			}
		}
		admitted, spent := int64(0), int64(0)
		for i, r := range replies {
			switch {
			case errs[i] != nil:
				t.Error(errs[i])
			case r.status == http.StatusOK:
				admitted++
				spent += expectedCharge(20, 10)
			case r.status == http.StatusPaymentRequired && r.errorCode() == "insufficient_balance":
				noTrace(t, r.id())
				equal(t, "upstream requests of a refused request", upstream(t, fmt.Sprintf("parallel-%03d", i)), 0)
			default:
				t.Errorf("got %d %s", r.status, r.body)
			}
		}
		// All of them were open at the same time, so exactly the covered ones got a hold.
		equal(t, "admitted requests", admitted, covered)
		equal(t, "highest number of open holds", holds, covered)
		equal(t, "highest reserved amount", highest, covered*hold)
		equal(t, "wallet", theWallet(t), wallet{before.Balance - spent, before.Reserved})
		invariants(t)
		observe(t, object{"parallel": parallel, "hold_micros": hold, "balance_micros": before.Balance, "covered": covered,
			"admitted": admitted, "highest_reserved_micros": highest})
	})

	t.Run("insufficient balance", func(t *testing.T) {
		body := chat(mockupstream.Directive{ID: "spend", Usage: usage(20, 16384)}, expensive)
		hold := one[int64](t, env.db, "SELECT max(original_amount_micros) FROM wallet_reservations")
		for range 30 {
			if theWallet(t).Balance < hold-200_000 { // the text of this request is a little shorter
				break
			}
			post(t, body, http.StatusOK)
		}
		before, reached := theWallet(t), upstream(t, "spend")
		if before.Balance <= 0 {
			t.Fatalf("balance %d: nothing is left", before.Balance)
		}
		rows := money(t)
		r := post(t, body, http.StatusPaymentRequired)
		equal(t, "error code", r.errorCode(), "insufficient_balance")
		noTrace(t, r.id())
		equal(t, "the database", money(t), rows)
		equal(t, "upstream requests", upstream(t, "spend"), reached)
		// What is left covers a smaller request.
		settled(t, post(t, chat(mockupstream.Directive{}, object{"max_tokens": 16}), http.StatusOK), before, 20, 10)
		observe(t, object{"balance_micros": before.Balance, "status": r.status, "body": json.RawMessage(r.body)})
	})

	// docs/BILLING_DESIGN.md section 7.1: the worker looks for evidence, finds a finished call
	// without counts, and charges Core's own estimate.
	t.Run("success without usage is not free", func(t *testing.T) {
		seen := object{}
		for name, d := range map[string]mockupstream.Directive{
			"missing": {ID: "usage-missing", Scenario: mockupstream.MissingUsage},
			"zero":    {ID: "usage-zero", Usage: usage(0, 0)},
		} {
			before := theWallet(t)
			r := post(t, chat(d, object{"max_tokens": 16}), http.StatusOK)
			if strings.Contains(r.body, `"usage"`) || !strings.Contains(r.body, `"content":"mock-1`) {
				t.Errorf("%s: %s", name, r.body)
			}
			charge := ended(t, r.id(), "settled success captured worker core_estimate")
			if hold := heldFor(t, r.id()); charge <= 0 || charge > hold {
				t.Errorf("%s: charged %d of a hold of %d", name, charge, hold)
			}
			equal(t, "http status", one[int64](t, env.db, "SELECT http_status FROM inference_requests WHERE id = $1", r.id()), 200)
			equal(t, "marked as an estimate", one[bool](t, env.db, "SELECT estimated FROM usage_records WHERE request_id = $1", r.id()), true)
			equal(t, "wallet", theWallet(t), wallet{before.Balance - charge, before.Reserved})
			seen[name] = object{"charge_micros": charge, "body": json.RawMessage(r.body)}
		}
		observe(t, seen)
	})

	reconciled(t)
	nothingOpen(t)
}
