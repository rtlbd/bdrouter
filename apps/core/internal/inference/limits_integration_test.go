//go:build integration

package inference

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/rtlbd/bdrouter/apps/core/internal/aigateway"
	"github.com/rtlbd/bdrouter/apps/core/internal/apikeys"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/httpserver"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/valkey/valkeytest"
)

// untouched checks that a refused request reached neither the wallet nor the gateway.
func (e *environment) untouched() {
	e.t.Helper()
	e.expect("0 0", "SELECT concat_ws(' ', (SELECT count(*) FROM inference_requests), (SELECT count(*) FROM wallet_reservations))")
	if n := e.calls.Load(); n != 0 {
		e.t.Errorf("%d calls to the gateway", n)
	}
}

// orgLimits gives the organization limits of its own.
func (e *environment) orgLimits(requests, tokens, concurrent int) {
	e.t.Helper()
	e.exec(`INSERT INTO org_limits (org_id, rpm_limit, tpm_limit, max_concurrent_requests) SELECT id, $1, $2, $3 FROM organizations
	        ON CONFLICT (org_id) DO UPDATE SET rpm_limit = $1, tpm_limit = $2, max_concurrent_requests = $3`, requests, tokens, concurrent)
}

// slots returns how many slots of the organization are taken in Valkey.
func (e *environment) slots() int64 {
	e.t.Helper()
	client := valkeytest.Open(e.t)
	n, err := client.Do(e.t.Context(), client.B().Zcard().Key("bdr:lease:org:"+e.text("SELECT id::text FROM organizations")).Build()).AsInt64()
	if err != nil {
		e.t.Fatal(err)
	}
	return n
}

func (r reply) limits(kind string) string {
	return strings.Join([]string{r.header.Get("X-Ratelimit-Limit-" + kind), r.header.Get("X-Ratelimit-Remaining-" + kind)}, " ")
}

// What a key may not do is refused before the body is looked at, and before anything is counted.
func TestWhatAKeyMayNotDo(t *testing.T) {
	const wrongModel = `{"model":"no-such-model","messages":[{"role":"user","content":"x"}]}`
	for name, test := range map[string]struct {
		setup, body  string
		status       int
		code, header string // the requests that are counted
	}{
		"another scope":            {"UPDATE api_keys SET scopes = '{models.read}'", "{", 403, "permission_denied", " "},
		"another address":          {"UPDATE api_keys SET allowed_ips = '{192.0.2.0/24}'", "{", 403, "permission_denied", " "},
		"its own address":          {"UPDATE api_keys SET allowed_ips = '{198.51.100.0/24}'", validBody, 200, "", "1000000 999999"},
		"suspended organization":   {"UPDATE organizations SET status = 'suspended'", "{", 403, "account_suspended", " "},
		"revoked key":              {"UPDATE api_keys SET status = 'revoked', revoked_at = now()", "{", 401, "invalid_api_key", " "},
		"another model":            {"UPDATE api_keys SET allowed_models = '{other}'", validBody, 403, "model_not_allowed", "1000000 999999"},
		"another model, not known": {"UPDATE api_keys SET allowed_models = '{other}'", wrongModel, 403, "model_not_allowed", "1000000 999999"},
		"its own model":            {"UPDATE api_keys SET allowed_models = '{mock-chat-1}'", validBody, 200, "", "1000000 999999"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnvironment(t)
			e.exec(test.setup)
			r := e.postFrom("198.51.100.7", "Bearer "+e.key, test.body)
			if r.limits("Requests") != test.header {
				t.Errorf("the headers are %q, want %q", r.limits("Requests"), test.header)
			}
			if test.status == 200 {
				if r.status != 200 {
					t.Errorf("got %d %s", r.status, r.body)
				}
				return
			}
			r.expect(t, test.status, test.code)
			e.untouched()
		})
	}
}

func TestTooManyMessagesAreRefusedWithoutAHold(t *testing.T) {
	limits := unlimited
	limits.MessagesPerRequest = 3
	e := newLimitedEnvironment(t, valkeytest.Open(t), limits)
	r := e.post(`{"model":"mock-chat-1","messages":` + list(`{"role":"user","content":"x"}`, 4) + `}`)
	r.expect(t, 400, "invalid_request")
	if !strings.Contains(r.body, "At most 3 messages are allowed.") || !strings.Contains(r.body, `"param":"messages"`) {
		t.Errorf("got %s", r.body)
	}
	e.untouched()
}

func TestRequestsOfAMinute(t *testing.T) {
	e := newEnvironment(t)
	e.orgLimits(4, 1_000_000, 10)
	e.exec("UPDATE api_keys SET rpm_limit = 2")
	stream := e.post(streamBody)
	if stream.status != 200 || stream.limits("Requests") != "2 1" || stream.limits("Tokens") != "1000000 995884" { // 20 + 4,096
		t.Errorf("got %d, %v", stream.status, stream.header)
	}
	// An error of the customer counts, and carries the headers.
	if r := e.post("{}"); r.status != 400 || r.limits("Requests") != "2 0" || r.limits("Tokens") != " " {
		t.Errorf("got %d, %v", r.status, r.header)
	}
	r := e.post(validBody)
	r.expect(t, 429, "rate_limit_exceeded")
	wait, err := strconv.Atoi(r.header.Get("Retry-After"))
	if err != nil || wait < 1 || wait > 60 || r.header.Get("X-Ratelimit-Reset-Requests") != fmt.Sprintf("%ds", wait) || r.limits("Requests") != "2 0" {
		t.Errorf("got %v", r.header)
	}
	if n := e.calls.Load(); n != 1 {
		t.Errorf("%d calls to the gateway", n)
	}
	e.expect("1", "SELECT count(*)::text FROM wallet_reservations")
	e.invariants()
}

func TestTokensOfAMinute(t *testing.T) {
	e := newEnvironment(t)
	e.orgLimits(100, 5000, 10)
	if r := e.post(validBody); r.status != 200 || r.limits("Tokens") != "5000 884" {
		t.Fatalf("got %d, %v", r.status, r.header)
	}
	before := e.text(walletRow)
	r := e.post(validBody)
	r.expect(t, 429, "rate_limit_exceeded")
	if r.limits("Tokens") != "5000 884" || r.header.Get("X-Bdrouter-Max-Output-Tokens") != "4096" {
		t.Errorf("got %v", r.header)
	}
	e.expect(before, walletRow)
	e.expect("1", "SELECT count(*)::text FROM wallet_reservations")
	if r := e.post(strings.Replace(validBody, "{", `{"max_tokens":864,`, 1)); r.status != 200 || r.limits("Tokens") != "5000 0" {
		t.Errorf("a request that fits: %d, %v", r.status, r.header)
	}
	e.invariants()
}

// The slot of a request comes back however the request ends.
func TestEveryEndingGivesTheSlotBack(t *testing.T) {
	provider := &aigateway.Error{FaultDomain: aigateway.FaultProvider, UpstreamStatus: 500}
	noUsage := answer(0, 0)
	leaving := func(e *environment, body string) {
		customer, leave := context.WithCancel(e.t.Context())
		defer leave()
		arrived := make(chan struct{})
		wait := func() { close(arrived); time.Sleep(200 * time.Millisecond) }
		e.onChat(func(ctx context.Context, _ aigateway.ChatRequest) (aigateway.ChatResponse, error) {
			wait()
			return answer(1000, 500), ctx.Err()
		})
		steps := spoken("Dhaka", 1000, 500)
		steps[1].do = wait
		e.streams(steps...)
		go func() { <-arrived; leave() }()
		r, _ := http.NewRequestWithContext(customer, http.MethodPost, e.server.URL+"/v1/chat/completions", strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+e.key)
		if response, err := e.server.Client().Do(r); err == nil {
			_, _ = io.Copy(io.Discard, response.Body)
			_ = response.Body.Close()
		}
	}
	for name, end := range map[string]func(e *environment){
		"answered":          func(e *environment) { e.post(validBody) },
		"the body is wrong": func(e *environment) { e.post("{") },
		"the body is large": func(e *environment) { e.post(strings.Repeat(" ", 20_000)) },
		"no such model":     func(e *environment) { e.post(strings.Replace(validBody, "mock-chat-1", "x", 1)) },
		"the hold is refused": func(e *environment) {
			e.exec("UPDATE wallets SET balance_micros = 1, non_refundable_micros = 0")
			e.post(validBody)
		},
		"the provider fails": func(e *environment) { e.replies(aigateway.ChatResponse{}, provider); e.post(validBody) },
		"nobody knows":       func(e *environment) { e.replies(aigateway.ChatResponse{}, unknownOutcome); e.post(validBody) },
		"no usage":           func(e *environment) { e.replies(noUsage, nil); e.post(validBody) },
		"it is not settled":  func(e *environment) { e.exec("REVOKE INSERT ON ledger_entries FROM bdrouter_app"); e.post(validBody) },
		"it is not started": func(e *environment) {
			e.exec("REVOKE UPDATE ON inference_requests FROM bdrouter_app")
			e.post(validBody)
		},
		"a panic": func(e *environment) {
			e.onChat(func(context.Context, aigateway.ChatRequest) (aigateway.ChatResponse, error) {
				panic("a fault of the test")
			})
			e.post(validBody)
		},
		"a panic in a stream": func(e *environment) {
			e.streams(delta, step{do: func() { panic("a fault of the test") }})
			if response, leave, err := e.open(e.t.Context()); err == nil {
				defer leave()
				_, _ = io.Copy(io.Discard, response.Body)
				_ = response.Body.Close()
			}
		},
		"a stream":                 func(e *environment) { e.post(streamBody) },
		"a stream that breaks":     func(e *environment) { e.streams(delta, step{err: provider}); e.post(streamBody) },
		"a stream that is not one": func(e *environment) { e.streams(step{err: provider}); e.post(streamBody) },
		"a stream that is lost":    func(e *environment) { e.streams(delta, step{err: unknownOutcome}); e.post(streamBody) },
		"the customer leaves":      func(e *environment) { leaving(e, validBody) },
		"and leaves a stream":      func(e *environment) { leaving(e, streamBody) },
		"within the body": func(e *environment) {
			conn, err := net.Dial("tcp", e.server.Listener.Addr().String())
			if err != nil {
				e.t.Fatal(err)
			}
			_, _ = fmt.Fprintf(conn, "POST /v1/chat/completions HTTP/1.1\r\nHost: x\r\nAuthorization: Bearer %s\r\nContent-Length: 100\r\n\r\n{", e.key)
			for e.slots() == 0 {
				time.Sleep(5 * time.Millisecond)
			}
			_ = conn.Close()
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnvironment(t)
			e.orgLimits(1000, 1_000_000, 1)
			end(e)
			// A customer who left does not see the end.
			for deadline := time.Now().Add(10 * time.Second); e.slots() != 0; time.Sleep(10 * time.Millisecond) {
				if time.Now().After(deadline) {
					t.Fatalf("%d slots are taken", e.slots())
				}
			}
			if r := e.post("{}"); r.status != 400 { // refused for its body, which comes after the slot
				t.Errorf("the next request: %d %s", r.status, r.body)
			}
			if name != "the hold is refused" { // it changed the balance without the ledger
				e.invariants()
			}
		})
	}
}

// The slot is taken from before the body is read until the call to the gateway is over, also when the
// customer left long ago.
func TestASlotIsTakenWhileTheRequestRuns(t *testing.T) {
	for name, body := range map[string]string{"stream": streamBody, "no stream": validBody} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnvironment(t)
			e.orgLimits(1000, 1_000_000, 1)
			running, finish := make(chan struct{}), make(chan struct{})
			wait := func() { close(running); <-finish }
			e.onChat(func(context.Context, aigateway.ChatRequest) (aigateway.ChatResponse, error) {
				wait()
				return answer(1000, 500), nil
			})
			steps := spoken("Dhaka", 1000, 500)
			steps[1].do = wait
			e.streams(steps...)

			customer, leave := context.WithCancel(t.Context())
			ended := make(chan struct{})
			go func() {
				defer close(ended)
				r, _ := http.NewRequestWithContext(customer, http.MethodPost, e.server.URL+"/v1/chat/completions", strings.NewReader(body))
				r.Header.Set("Authorization", "Bearer "+e.key)
				if response, err := e.server.Client().Do(r); err == nil {
					_, _ = io.Copy(io.Discard, response.Body)
					_ = response.Body.Close()
				}
			}()
			<-running
			refused := func(when string) {
				t.Helper()
				// The body never arrives: the refusal does not wait for it.
				conn, err := net.Dial("tcp", e.server.Listener.Addr().String())
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = conn.Close() }()
				_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
				_, _ = fmt.Fprintf(conn, "POST /v1/chat/completions HTTP/1.1\r\nHost: x\r\nConnection: close\r\nAuthorization: Bearer %s\r\nContent-Length: 100\r\n\r\n", e.key)
				response, err := http.ReadResponse(bufio.NewReader(conn), nil)
				if err != nil {
					t.Fatalf("%s: %v", when, err)
				}
				defer func() { _ = response.Body.Close() }()
				text, _ := io.ReadAll(response.Body)
				reply{response.StatusCode, response.Header, string(text), ""}.expect(t, 429, "concurrency_limit_exceeded")
			}
			refused("while it runs")
			leave()
			<-ended
			time.Sleep(200 * time.Millisecond) // until the server has noticed
			refused("after the customer has gone")
			close(finish)
			e.closed()
			for deadline := time.Now().Add(5 * time.Second); e.slots() != 0 && time.Now().Before(deadline); {
				time.Sleep(10 * time.Millisecond)
			}
			if r := e.post("{}"); r.status != 400 {
				t.Errorf("after the end: %d %s", r.status, r.body)
			}
			e.expect("1", "SELECT count(*)::text FROM wallet_reservations")
			e.invariants()
		})
	}
}

// slotWriter notes how many slots are taken when a piece of the answer goes out.
type slotWriter struct {
	*httptest.ResponseRecorder
	e     *environment
	taken []int64
}

func (w *slotWriter) Write(p []byte) (int, error) {
	w.taken = append(w.taken, w.e.slots())
	return w.ResponseRecorder.Write(p)
}

// Whoever has the whole answer can send the next request, also with a limit of one.
func TestTheSlotIsFreeBeforeTheAnswerEnds(t *testing.T) {
	provider := &aigateway.Error{FaultDomain: aigateway.FaultProvider, UpstreamStatus: 500}
	for name, c := range map[string]struct {
		body, end string
		setup     func(*environment)
	}{
		"no stream":            {validBody, "}\n", func(*environment) {}},
		"stream":               {streamBody, "data: [DONE]\n\n", func(*environment) {}},
		"a stream that breaks": {streamBody, "}\n\n", func(e *environment) { e.streams(delta, step{err: provider}) }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnvironment(t)
			e.orgLimits(1000, 1_000_000, 1)
			c.setup(e)
			w := &slotWriter{ResponseRecorder: httptest.NewRecorder(), e: e}
			r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/chat/completions", strings.NewReader(c.body))
			r.Header.Set("Authorization", "Bearer "+e.key)
			httpserver.Surface{
				Name: "inference", Routes: e.service.Routes(), WriteError: httpserver.WriteOpenAIError, MaxBodyBytes: 10_000,
				Log: slog.New(slog.DiscardHandler), Metrics: httpserver.NewMetrics(prometheus.NewRegistry()),
			}.Handler().ServeHTTP(w, r)
			if w.Code != 200 || !strings.HasSuffix(w.Body.String(), c.end) {
				t.Fatalf("got %d %q", w.Code, w.Body)
			}
			if n := w.taken[len(w.taken)-1]; n != 0 {
				t.Errorf("%d slots are taken when the end of the answer goes out", n)
			}
			if name != "no stream" && w.taken[0] != 1 {
				t.Errorf("%d slots are taken while the model answers", w.taken[0])
			}
			e.invariants()
		})
	}
	// One after the other, as a customer does it.
	e := newEnvironment(t)
	e.orgLimits(1000, 1_000_000, 1)
	for i := range 20 {
		if response, leave, err := e.open(t.Context()); err != nil || response.StatusCode != 200 {
			t.Fatalf("stream %d: %v, %v", i, response, err)
		} else {
			lines := bufio.NewScanner(response.Body)
			for lines.Scan() && lines.Text() != "data: [DONE]" {
				continue
			}
			leave()
			_ = response.Body.Close()
		}
	}
}

func TestNoMoreThanTheSlotsRunAtOnce(t *testing.T) {
	const slots = 3
	e := newEnvironment(t)
	e.orgLimits(10_000, 100_000_000, slots)
	var running, most atomic.Int64
	e.onChat(func(context.Context, aigateway.ChatRequest) (aigateway.ChatResponse, error) {
		n := running.Add(1)
		defer running.Add(-1)
		for old := most.Load(); n > old && !most.CompareAndSwap(old, n); old = most.Load() {
			continue
		}
		time.Sleep(30 * time.Millisecond)
		return answer(1000, 500), nil
	})
	var served, refused atomic.Int64
	var group sync.WaitGroup
	for range 15 {
		group.Go(func() {
			for range 6 {
				switch r := e.post(validBody); r.status {
				case 200:
					served.Add(1)
				case 429:
					refused.Add(1)
				default:
					t.Errorf("got %d %s", r.status, r.body)
				}
			}
		})
	}
	group.Wait()
	if most.Load() != slots || served.Load() == 0 || refused.Load() == 0 {
		t.Errorf("%d at once, %d served, %d refused", most.Load(), served.Load(), refused.Load())
	}
	e.expect(fmt.Sprint(served.Load()), "SELECT count(*)::text FROM wallet_reservations WHERE status = 'captured'")
	if n := e.slots(); n != 0 {
		t.Errorf("%d slots are still taken", n)
	}
	e.invariants()
}

// An address that sends too many wrong keys waits, and nobody else does.
func TestTooManyWrongKeysFromAnAddress(t *testing.T) {
	limits := unlimited
	limits.IPFailuresPerMinute = 20
	e := newLimitedEnvironment(t, valkeytest.Open(t), limits)
	const attacker, honest = "198.51.100.66", "203.0.113.5"
	for range 30 {
		if r := e.postFrom(attacker, "Bearer "+e.key, "{"); r.status != 400 { // requests with a key are not counted
			t.Fatalf("got %d %s", r.status, r.body)
		}
	}
	for i := range 20 {
		authorization := "Bearer " + apikeys.Generate().Reveal()
		if i%2 == 0 {
			authorization = "" // no key at all counts as well
		}
		e.postFrom(attacker, authorization, validBody).expect(t, 401, "invalid_api_key")
	}
	r := e.postFrom(attacker, "Bearer "+apikeys.Generate().Reveal(), validBody)
	r.expect(t, 429, "rate_limit_exceeded")
	if wait, err := strconv.Atoi(r.header.Get("Retry-After")); err != nil || wait < 50 || wait > 60 || r.limits("Requests") != " " {
		t.Errorf("got %v", r.header)
	}
	// The key is not looked at any more, so a guess that is right tells nothing.
	fresh := apikeys.Generate()
	e.exec(`INSERT INTO api_keys (id, org_id, created_by, name, key_prefix, secret_hash, pepper_version, last4, scopes)
		SELECT $1, org_id, created_by, 'fresh', $2, $3, pepper_version, last4, scopes FROM api_keys`,
		ids.New(), fresh.Prefix(), fresh.Hash(config.NewSecret(strings.Repeat("dev-only-pepper-", 4))))
	e.postFrom(attacker, "Bearer "+fresh.Reveal(), validBody).expect(t, 429, "rate_limit_exceeded")
	// A customer behind the same address whose key has worked before goes on.
	if r := e.postFrom(attacker, "Bearer "+e.key, validBody); r.status != 200 {
		t.Errorf("a customer is shut out by a neighbour: %d %s", r.status, r.body)
	}
	// An address that somebody claims does not help: the last one is what the proxy saw.
	e.postFrom("192.0.2.200, "+attacker, "Bearer "+fresh.Reveal(), validBody).expect(t, 429, "rate_limit_exceeded")
	if r := e.postFrom(honest, "Bearer "+fresh.Reveal(), validBody); r.status != 200 {
		t.Errorf("another address: %d %s", r.status, r.body)
	}
	var event string // the role of the edge writes events and reads none
	if err := e.owner.QueryRow(t.Context(), `SELECT concat_ws(' ', count(*), min(ip::text), min(detail ->> 'failures'), min(detail ->> 'prefixes'))
		FROM security_events WHERE kind = 'key_auth_failed_burst'`).Scan(&event); err != nil || event != "1 198.51.100.66/32 20 10" {
		t.Errorf("event %q, %v", event, err)
	}
	if n := e.metric("bdrouter_ratelimit_refused_total"); n != 3 {
		t.Errorf("%v refusals are counted, want 3", n)
	}
}

// Without Valkey requests go on with half of the limits. The money is right as ever.
func TestRequestsWithoutValkey(t *testing.T) {
	e := newLimitedEnvironment(t, valkeytest.Away(t), unlimited)
	e.orgLimits(8, 1_000_000, 4)
	running, finish := make(chan struct{}, 2), make(chan struct{})
	e.onChat(func(context.Context, aigateway.ChatRequest) (aigateway.ChatResponse, error) {
		running <- struct{}{}
		<-finish
		return answer(1000, 500), nil
	})
	var group sync.WaitGroup
	for range 2 {
		group.Go(func() {
			if r := e.post(validBody); r.status != 200 {
				t.Errorf("got %d %s", r.status, r.body)
			}
		})
		<-running
	}
	e.post(validBody).expect(t, 429, "concurrency_limit_exceeded")
	close(finish)
	group.Wait()
	for range 2 {
		if r := e.post(streamBody); r.status != 200 || !strings.HasPrefix(r.limits("Requests"), "4 ") {
			t.Errorf("got %d, %v", r.status, r.header)
		}
	}
	e.post(validBody).expect(t, 429, "rate_limit_exceeded")
	e.expect("4", "SELECT count(*)::text FROM wallet_reservations WHERE status = 'captured'")
	if e.metric("bdrouter_ratelimit_degraded") != 1 || e.metric("bdrouter_ratelimit_alerts_total") == 0 {
		t.Error("the outage is not shown")
	}
	e.invariants()
}

func TestNewServiceNeedsItsParts(t *testing.T) {
	if _, err := NewService(Deps{}); err == nil {
		t.Error("a service without parts")
	}
}
