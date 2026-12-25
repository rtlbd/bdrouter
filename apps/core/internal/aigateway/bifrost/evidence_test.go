package bifrost

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/rtlbd/bdrouter/apps/core/internal/aigateway"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
)

const (
	testUsername = "dev-only-admin"
	testPassword = "dev-only-" + marker
)

// admin is a stand-in for the management API. It keeps the calls in their order.
type admin struct {
	mu       sync.Mutex
	calls    []string
	sessions int  // number of logins that worked; the last session is the valid one
	expired  bool // the last session does not work any more
	database bool // without it, health and login fail and every session is refused
	password string
	answer   http.HandlerFunc // for a valid session
}

func (a *admin) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.calls = append(a.calls, r.Method+" "+r.RequestURI)
	body, _ := io.ReadAll(r.Body)
	const refused = `{"is_bifrost_error":false,"status_code":401,"error":{"message":"Unauthorized"}}`
	switch {
	case r.Header.Get("Authorization") != "" || r.Header.Get("User-Agent") != "":
		respond(400, "a header that Core does not send")(w, r)
	case r.URL.Path == "/health" && !a.database:
		respond(503, `{"error":{"message":"config store not available"}}`)(w, r)
	case r.URL.Path == "/health":
		respond(200, `{"status":"ok"}`)(w, r)
	case r.URL.Path == "/api/session/login" && !a.database:
		respond(500, `{"error":{"message":"Failed to get auth config"}}`)(w, r)
	case r.URL.Path == "/api/session/login":
		if want := fmt.Sprintf(`{"password":%q,"username":%q}`, a.password, testUsername); string(body) != want {
			respond(401, refused)(w, r)
			return
		}
		a.sessions++
		a.expired = false
		http.SetCookie(w, &http.Cookie{Name: "other", Value: "x"})
		http.SetCookie(w, &http.Cookie{Name: "token", Value: fmt.Sprint("session-", a.sessions), Path: "/", HttpOnly: true})
		respond(200, `{"message":"Login successful"}`)(w, r)
	case !a.database || a.expired || r.Header.Get("Cookie") != fmt.Sprint("token=session-", a.sessions):
		respond(401, refused)(w, r)
	default:
		a.answer(w, r)
	}
}

// change alters the state between two calls.
func (a *admin) change(do func()) {
	a.mu.Lock()
	defer a.mu.Unlock()
	do()
	a.calls = nil
}

func (a *admin) made(t *testing.T, want ...string) {
	t.Helper()
	a.mu.Lock()
	defer a.mu.Unlock()
	if !slices.Equal(a.calls, want) {
		t.Errorf("the calls were %q, want %q", a.calls, want)
	}
	a.calls = nil
}

const (
	askHealth  = "GET /health"
	askLogin   = "POST /api/session/login"
	askRow     = "GET /api/logs/" + attemptID
	askDropped = "GET /api/logs/dropped"
)

func newEvidence(t *testing.T, answer http.HandlerFunc) (*Evidence, *admin) {
	t.Helper()
	a := &admin{answer: answer, database: true, password: testPassword}
	server := httptest.NewServer(a)
	t.Cleanup(server.Close)
	return evidenceFor(t, server.URL), a
}

func evidenceFor(t *testing.T, address string) *Evidence {
	t.Helper()
	base, err := url.Parse(address)
	if err != nil {
		t.Fatal(err)
	}
	e, err := NewEvidence(config.GatewayEvidence{
		BaseURL: base, Username: config.NewSecret(testUsername), Password: config.NewSecret(testPassword),
	})
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func fetch(t *testing.T, e *Evidence) (aigateway.Evidence, error) {
	t.Helper()
	found, err := e.FetchEvidence(t.Context(), uuid.MustParse(attemptID))
	var known *aigateway.Error
	if err != nil && (!errors.As(err, &known) || !reflect.DeepEqual(found, aigateway.Evidence{})) {
		t.Errorf("got %+v and %v, want an error of the port alone", found, err)
	}
	if err != nil && strings.Contains(err.Error(), marker) {
		t.Errorf("text of the gateway came through: %v", err)
	}
	return found, err
}

func asked(status int) aigateway.Error {
	e := aigateway.Error{FaultDomain: aigateway.FaultGateway, Retryable: true, UpstreamStatus: status}
	if status == 0 {
		e.Reason = aigateway.ReasonUnreachable
	}
	return e
}

func TestEvidenceNeedsACredential(t *testing.T) {
	base, _ := url.Parse("http://gateway")
	secret := config.NewSecret("x")
	for _, cfg := range []config.GatewayEvidence{
		{Username: secret, Password: secret}, {BaseURL: base, Password: secret}, {BaseURL: base, Username: secret},
	} {
		if e, err := NewEvidence(cfg); e != nil || err == nil {
			t.Errorf("%+v was accepted", cfg)
		}
	}
}

// The rows have the fields of the pinned image (CT-07, CT-08, CT-09).
func TestRowIsRead(t *testing.T) {
	row := func(status, rest string) string {
		return `{"id":"` + attemptID + `","status":"` + status + `","provider":"a-provider","model":"vendor/a-model","number_of_retries":1,` +
			`"selected_key":{"name":"` + marker + `"},"cost":0.5` + rest + `}`
	}
	served := aigateway.ServedRoute{Provider: "a-provider", Model: "vendor/a-model"}
	for name, test := range map[string]struct {
		status int
		body   string
		want   aigateway.Evidence
		err    aigateway.Error
	}{
		"success": {
			200, row("success", `,"token_usage":{"prompt_tokens":1000,"prompt_tokens_details":{"cached_read_tokens":200,"cached_write_tokens":50},"completion_tokens":80,"completion_tokens_details":{"reasoning_tokens":30},"total_tokens":1080}`),
			aigateway.Evidence{State: aigateway.EvidenceTerminal, Succeeded: true, Served: served, Retries: 1,
				Usage: &aigateway.Usage{InputTokens: 1000, CachedReadTokens: 200, CachedWriteTokens: 50, OutputTokens: 80, ReasoningTokens: 30, TotalTokens: 1080}}, aigateway.Error{},
		},
		"success without usage": {
			200, row("success", ""), aigateway.Evidence{State: aigateway.EvidenceTerminal, Succeeded: true, Served: served, Retries: 1}, aigateway.Error{},
		},
		"success with impossible counts": {
			200, row("success", `,"token_usage":{"prompt_tokens":-10,"completion_tokens":5,"total_tokens":-5}`),
			aigateway.Evidence{State: aigateway.EvidenceTerminal, Succeeded: true, Served: served, Retries: 1, Usage: &aigateway.Usage{InputTokens: -10, OutputTokens: 5, TotalTokens: -5}}, aigateway.Error{},
		},
		"cancelled with an estimate": {
			200, row("cancelled", `,"error_details":{"status_code":499,"error":{"type":"request_cancelled","message":"`+marker+`"}},"token_usage":{"prompt_tokens":30,"completion_tokens":16,"total_tokens":46,"estimation":{"prompt":true,"completion":true,"tokenizer":"cl100k_base"}}`),
			aigateway.Evidence{State: aigateway.EvidenceTerminal, Served: served, Retries: 1, UpstreamStatus: 499, Usage: &aigateway.Usage{InputTokens: 30, OutputTokens: 16, TotalTokens: 46, Estimated: true}}, aigateway.Error{},
		},
		"error": {
			200, row("error", `,"error_details":{"status_code":502,"error":{"message":"`+marker+`"}},"token_usage":null`),
			aigateway.Evidence{State: aigateway.EvidenceTerminal, Served: served, Retries: 1, UpstreamStatus: 502}, aigateway.Error{},
		},
		// Nothing of a row that may still change is passed on.
		"processing": {
			200, row("processing", `,"token_usage":{"prompt_tokens":1,"total_tokens":1}`), aigateway.Evidence{State: aigateway.EvidenceProcessing}, aigateway.Error{},
		},
		"no row": {
			404, `{"is_bifrost_error":false,"status_code":404,"error":{"message":"log not found"},"extra_fields":{}}`, aigateway.Evidence{State: aigateway.EvidenceNotFound}, aigateway.Error{},
		},

		// Everything else says nothing about the request.
		"no such route":  {404, `{"status_code":404,"error":{"message":"Route not found: /api/logs/` + marker + `"}}`, aigateway.Evidence{}, asked(404)},
		"404 of a proxy": {404, "<html>", aigateway.Evidence{}, asked(404)},
		"unknown status": {200, row(marker, ""), aigateway.Evidence{}, asked(200)},
		"no status":      {200, `{"id":"` + attemptID + `"}`, aigateway.Evidence{}, asked(200)},
		"another row":    {200, strings.Replace(row("success", ""), attemptID, orgID, 1), aigateway.Evidence{}, asked(200)},
		"not JSON":       {200, "<html>" + marker, aigateway.Evidence{}, asked(200)},
		"wrong shape":    {200, row("success", `,"token_usage":"x"`), aigateway.Evidence{}, asked(200)},
		"store failure":  {500, `{"error":{"message":"failed to get log"}}`, aigateway.Evidence{}, asked(500)},
		"forbidden":      {403, `{}`, aigateway.Evidence{}, asked(403)},
	} {
		t.Run(name, func(t *testing.T) {
			e, admin := newEvidence(t, respond(test.status, test.body))
			got, err := fetch(t, e)
			if !reflect.DeepEqual(got, test.want) || portError(err) != test.err {
				t.Errorf("got  %+v %+v, %v\nwant %+v %+v, %+v", got, got.Usage, err, test.want, test.want.Usage, test.err)
			}
			admin.made(t, askHealth, askLogin, askRow)
		})
	}
}

func TestEvidenceHealth(t *testing.T) {
	for body, want := range map[string]struct {
		dropped int64
		err     aigateway.Error
	}{
		`{"dropped_requests":0,"dropped_during_maintenance":0}`: {0, aigateway.Error{}},
		`{"dropped_requests":7,"dropped_during_maintenance":2}`: {7, aigateway.Error{}},
		`{"dropped_during_maintenance":2}`:                      {0, asked(200)}, // not zero losses
		`{"dropped_requests":null}`:                             {0, asked(200)},
		`[]`:                                                    {0, asked(200)},
	} {
		e, admin := newEvidence(t, respond(200, body))
		got, err := e.EvidenceHealth(t.Context())
		if got.DroppedRecords != want.dropped || portError(err) != want.err {
			t.Errorf("%s: got %+v, %v", body, got, err)
		}
		admin.made(t, askHealth, askLogin, askDropped)
	}
}

func notFound(w http.ResponseWriter, r *http.Request) {
	respond(404, `{"error":{"message":"log not found"}}`)(w, r)
}

func TestOneSessionIsReused(t *testing.T) {
	e, admin := newEvidence(t, notFound)
	for range 3 {
		if _, err := fetch(t, e); err != nil {
			t.Fatal(err)
		}
	}
	admin.made(t, askHealth, askLogin, askRow, askRow, askRow)

	// It has ended: one new login, and the same question again.
	admin.change(func() { admin.expired = true })
	if found, err := fetch(t, e); err != nil || found.State != aigateway.EvidenceNotFound {
		t.Errorf("got %+v, %v", found, err)
	}
	admin.made(t, askRow, askHealth, askLogin, askRow)
}

func TestSessionIsSharedByConcurrentCalls(t *testing.T) {
	e, admin := newEvidence(t, notFound)
	var all sync.WaitGroup
	for range 20 {
		all.Go(func() {
			if _, err := e.FetchEvidence(t.Context(), uuid.MustParse(attemptID)); err != nil {
				t.Error(err)
			}
		})
	}
	all.Wait()
	if admin.sessions != 1 {
		t.Errorf("%d logins", admin.sessions)
	}
}

// Without its database, Bifrost refuses a valid session, which works again afterwards.
func TestDatabaseOfTheGatewayIsDown(t *testing.T) {
	e, admin := newEvidence(t, notFound)
	if _, err := fetch(t, e); err != nil {
		t.Fatal(err)
	}
	admin.change(func() { admin.database = false })
	for range 3 {
		if _, err := fetch(t, e); portError(err) != asked(503) {
			t.Errorf("got %v", err)
		}
	}
	admin.made(t, askRow, askHealth, askRow, askRow) // no login, and one look at the health per pause
	admin.change(func() { admin.database = true })
	if _, err := fetch(t, e); err != nil { // at once, although the pause has not ended
		t.Error(err)
	}
	admin.made(t, askRow)
	if admin.sessions != 1 {
		t.Errorf("%d logins", admin.sessions)
	}
}

func TestLoginBacksOff(t *testing.T) {
	e, admin := newEvidence(t, notFound)
	admin.password = "another"
	var pauses []time.Duration
	for range 9 {
		before := time.Now()
		for range 3 {
			if _, err := fetch(t, e); portError(err) != asked(401) {
				t.Errorf("got %v", err)
			}
		}
		admin.made(t, askHealth, askLogin) // for three calls
		pauses = append(pauses, e.retryAt.Sub(before).Round(time.Second))
		e.retryAt = time.Now() // the pause is over
	}
	want := []time.Duration{1, 2, 4, 8, 16, 32, 60, 60, 60}
	for i := range want {
		want[i] *= time.Second
	}
	if !slices.Equal(pauses, want) {
		t.Errorf("the pauses are %v", pauses)
	}

	admin.change(func() { admin.password = testPassword })
	if _, err := fetch(t, e); err != nil {
		t.Error(err)
	}
	if e.failures != 0 || !e.retryAt.IsZero() {
		t.Error("the pause does not start again from the beginning")
	}
}

// A new session that is refused as well must not lead to one login per call.
func TestNewSessionIsRefused(t *testing.T) {
	e, admin := newEvidence(t, respond(401, `{}`))
	for range 3 {
		if _, err := fetch(t, e); portError(err) != asked(401) {
			t.Errorf("got %v", err)
		}
	}
	admin.made(t, askHealth, askLogin, askRow, askHealth, askLogin, askRow, askRow, askRow)
}

func TestLoginWithoutACookie(t *testing.T) {
	var calls int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		respond(200, `{"message":"`+marker+`"}`)(w, r)
	}))
	defer server.Close()
	if _, err := fetch(t, evidenceFor(t, server.URL)); portError(err) != asked(200) || calls != 2 {
		t.Errorf("got %v after %d calls", err, calls)
	}
}

func TestEvidenceOfAnUnreachableGateway(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	server.Close()
	if _, err := fetch(t, evidenceFor(t, server.URL)); portError(err) != asked(0) {
		t.Errorf("got %v", err)
	}

	// It answers too late, or stops in the middle.
	for name, answer := range map[string]http.HandlerFunc{
		"late": func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() },
		"cut": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", "1000")
			_, _ = io.WriteString(w, `{"id":`)
		},
	} {
		e, _ := newEvidence(t, answer)
		e.timeout = 200 * time.Millisecond
		if _, err := fetch(t, e); portError(err) != asked(0) {
			t.Errorf("%s: got %v", name, err)
		}
	}
}

// A caller that stops during the login says nothing about the gateway.
func TestCancelledLoginCausesNoPause(t *testing.T) {
	e, admin := newEvidence(t, notFound)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := e.FetchEvidence(ctx, uuid.MustParse(attemptID)); portError(err) != asked(0) {
		t.Errorf("got %v", err)
	}
	if _, err := fetch(t, e); err != nil {
		t.Error(err)
	}
	admin.made(t, askHealth, askLogin, askRow)
}
