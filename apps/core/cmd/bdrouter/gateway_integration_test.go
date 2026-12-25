//go:build integration

package main

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/rtlbd/bdrouter/apps/core/internal/devseed"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
	"github.com/rtlbd/bdrouter/apps/core/migrations/migrationstest"
)

// These tests run "bdrouter edge" in front of a fake gateway that gives the answers of the
// pinned one, headers included. `make test-adapter` checks the recording against the real one.

type gatewayAnswer struct {
	Status int             `json:"status"`
	Header http.Header     `json:"header"`
	Body   json.RawMessage `json:"body"`
}

func recordedAnswers(t *testing.T) map[string]gatewayAnswer {
	t.Helper()
	data, err := os.ReadFile(adapterData + "answers.json")
	if err != nil {
		t.Fatal(err)
	}
	var answers map[string]gatewayAnswer
	if err := json.Unmarshal(data, &answers); err != nil {
		t.Fatal(err)
	}
	return answers
}

// core is a running process with a seeded database.
type core struct {
	t    *testing.T
	env  map[string]string
	key  string
	db   *pgx.Conn // of a process that may read usage records
	stop func() (int, string)
}

func newCore(t *testing.T, gateway http.HandlerFunc, settings ...func(map[string]string)) *core {
	t.Helper()
	server := httptest.NewServer(gateway)
	t.Cleanup(server.Close)
	roles := migrationstest.New(t)
	env := edgeEnv(serveEnv(t, roles.App.Reveal(), "", ""))
	env["GATEWAY_BASE_URL"] = server.URL
	for _, set := range settings {
		set(env)
	}
	key, err := devseed.Run(t.Context(), migrationstest.Connect(t, roles.Owner), config.NewSecret(env["API_KEY_PEPPER"]))
	if err != nil {
		t.Fatal(err)
	}
	return &core{t: t, env: env, key: key.Reveal(), db: migrationstest.Connect(t, roles.Worker), stop: start(t, env, "edge")}
}

func (c *core) chat() (status int, header http.Header, body string) {
	c.t.Helper()
	request, err := http.NewRequestWithContext(c.t.Context(), http.MethodPost, "http://"+c.env["INFERENCE_LISTEN_ADDR"]+"/v1/chat/completions",
		strings.NewReader(`{"model":"mock-chat-1","messages":[{"role":"user","content":"Hello"}]}`))
	if err != nil {
		c.t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+c.key)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		c.t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	text, err := io.ReadAll(response.Body)
	if err != nil {
		c.t.Fatal(err)
	}
	return response.StatusCode, response.Header, string(text)
}

// closed describes what a request left in the database.
func (c *core) closed(requestID string) string {
	c.t.Helper()
	var text string
	if err := c.db.QueryRow(c.t.Context(), `
		SELECT concat_ws(' ', r.status, h.status, coalesce(h.captured_micros::text, '-'), w.reserved_micros > 0,
		                 (SELECT count(*) FROM usage_records u WHERE u.request_id = r.id))
		  FROM inference_requests r JOIN wallet_reservations h ON h.request_id = r.id JOIN wallets w ON w.id = h.wallet_id
		 WHERE r.id = $1`, requestID).Scan(&text); err != nil {
		c.t.Fatal(err)
	}
	return text
}

var createdNow = regexp.MustCompile(`"created":[0-9]+`)

func TestOnlyDocumentedFieldsAndHeadersLeaveCore(t *testing.T) {
	const (
		usage = `"usage":{"prompt_tokens":1000,"completion_tokens":500,"total_tokens":1500,` +
			`"prompt_tokens_details":{"cached_tokens":200},"completion_tokens_details":{"reasoning_tokens":30}}`
		completion = `{"id":"chatcmpl-ID","object":"chat.completion","created":NOW,"model":"mock-chat-1","choices":[{"index":0,` +
			`"message":{"role":"assistant","content":%s},"finish_reason":"%s"}],` + usage + "}\n"
		failure = `{"error":{"message":"%s","type":"%s","code":"%s","param":null}}` + "\n"
	)
	// The X-Bdrouter header, the X-Ratelimit headers, Retry-After and X-Request-Id are those of
	// api/openapi/inference.yaml. Core and net/http write the others into every answer.
	headers := []string{
		"Cache-Control", "Content-Length", "Content-Type", "Date", "X-Bdrouter-Max-Output-Tokens", "X-Content-Type-Options",
		"X-Ratelimit-Limit-Requests", "X-Ratelimit-Limit-Tokens", "X-Ratelimit-Remaining-Requests", "X-Ratelimit-Remaining-Tokens",
		"X-Ratelimit-Reset-Requests", "X-Ratelimit-Reset-Tokens", "X-Request-Id",
	}
	want := map[string]struct {
		status  int
		body    string
		headers []string
	}{
		"chat": {200, fmt.Sprintf(completion, `"mock-1 mock-2 mock-3 "`, "stop"), headers},
		// The request offered no tool, so a call in the answer is malformed, and its name stays here.
		"tool_call": {502, fmt.Sprintf(failure, "The model could not answer the request.", "upstream_error", "upstream_error"), headers},
		"upstream_error": {429, fmt.Sprintf(failure, "The model is receiving too many requests. Try again later.", "rate_limit_error", "rate_limit_exceeded"),
			append([]string{"Retry-After"}, headers...)},
		"refusal": {503, fmt.Sprintf(failure, "The service is not available at the moment.", "api_error", "service_unavailable"),
			append([]string{"Retry-After"}, headers...)},
	}
	answers := recordedAnswers(t)
	if len(answers) != len(want) {
		t.Errorf("%d answers are recorded, %d are tested", len(answers), len(want))
	}
	var current gatewayAnswer
	c := newCore(t, func(w http.ResponseWriter, _ *http.Request) { current.write(w) })
	for kind, test := range want {
		current = answers[kind]
		if text, header := string(current.Body), fmt.Sprint(current.Header); !strings.Contains(text, "mock-upstream") || !strings.Contains(header, "mock-upstream") {
			t.Fatalf("%s: the recording names no provider, so the test shows nothing", kind)
		}
		status, header, body := c.chat()
		body = strings.ReplaceAll(createdNow.ReplaceAllString(body, `"created":NOW`), header.Get("X-Request-Id"), "ID")
		if status != test.status || body != test.body {
			t.Errorf("%s: got %d\n%s\nwant %d\n%s", kind, status, body, test.status, test.body)
		}
		slices.Sort(test.headers)
		if got := slices.Sorted(maps.Keys(header)); !slices.Equal(got, test.headers) {
			t.Errorf("%s: got the headers %q, want %q", kind, got, test.headers)
		}
		for name, values := range header {
			if text := strings.Join(values, " "); strings.Contains(text, "marker") || strings.Contains(text, "mock") {
				t.Errorf("%s: header %s: %s", kind, name, text)
			}
		}
	}
	// Names of routes are for staff. What the provider and the gateway wrote is for nobody.
	if _, log := c.stop(); strings.Contains(log, "marker") || strings.Contains(log, "mock-1 mock-2") || strings.Contains(log, "not allowed for") {
		t.Errorf("the log quotes the gateway:\n%s", log)
	}
}

func (a gatewayAnswer) write(w http.ResponseWriter) {
	for name, values := range a.Header {
		if name != "Content-Length" { // the recording is formatted
			w.Header()[name] = values
		}
	}
	w.WriteHeader(a.Status)
	_, _ = w.Write(a.Body)
}

// docs/BILLING_DESIGN.md section 7.1: a success without usage, or with a total of zero, is
// "usage unknown" and never free. The hold stays for deferred settlement.
func TestSuccessWithoutUsageIsNotFree(t *testing.T) {
	recorded := recordedAnswers(t)["chat"]
	var current gatewayAnswer
	c := newCore(t, func(w http.ResponseWriter, _ *http.Request) { current.write(w) })
	for name, usage := range map[string]string{
		"absent":       "",
		"null":         "null",
		"empty":        "{}",
		"zeros":        `{"prompt_tokens":0,"completion_tokens":0,"total_tokens":0}`,
		"cost only":    `{"total_tokens":0,"cost":{"total_cost":0.5}}`,
		"zero total":   `{"prompt_tokens":1000,"completion_tokens":500,"total_tokens":0}`,
		"details only": `{"total_tokens":0,"prompt_tokens_details":{"cached_tokens":5}}`,
		"only a total": `{"total_tokens":1500}`,
	} {
		var body map[string]json.RawMessage
		if err := json.Unmarshal(recorded.Body, &body); err != nil {
			t.Fatal(err)
		}
		delete(body, "usage")
		if usage != "" {
			body["usage"] = json.RawMessage(usage)
		}
		text, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		current = gatewayAnswer{recorded.Status, recorded.Header, text}
		status, header, answer := c.chat()
		if status != 200 || !strings.Contains(answer, "mock-1") || strings.Contains(answer, `"usage"`) {
			t.Errorf("%s: got %d %s", name, status, answer)
		}
		if got := c.closed(header.Get("X-Request-Id")); got != "settling held - t 0" {
			t.Errorf("%s: %s", name, got)
		}
	}
	if _, log := c.stop(); strings.Count(log, `"event":"usage_unknown"`) != 8 {
		t.Errorf("not every request was reported:\n%s", log)
	}
}

// A stop signal does not cut a request that is running, whatever it still has to do.
func TestStopWaitsForARunningRequest(t *testing.T) {
	recorded := recordedAnswers(t)["chat"]
	arrived := make(chan struct{})
	c := newCore(t, func(w http.ResponseWriter, _ *http.Request) {
		close(arrived)
		time.Sleep(time.Second)
		recorded.write(w)
	})
	stopped := make(chan int, 1)
	go func() {
		<-arrived
		code, _ := c.stop()
		stopped <- code
	}()
	status, header, body := c.chat()
	if status != 200 {
		t.Errorf("got %d %s", status, body)
	}
	if code := <-stopped; code != exitOK {
		t.Errorf("exit code %d", code)
	}
	if got := c.closed(header.Get("X-Request-Id")); got != "settled captured 937500 f 1" {
		t.Errorf("the request left %s", got)
	}
}
