package webapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/problem"
)

const origin = "https://console.example"

type session struct{ user string }

func newSessions(t *testing.T) *Sessions[session] {
	t.Helper()
	console, _ := url.Parse(origin)
	s, err := NewSessions(SessionOptions[session]{
		Cookie: "__Host-test", SameSite: http.SameSiteLaxMode, Console: console,
		Keys: config.Sessions{CSRFKey: config.NewSecret("dev-only-csrf-key"), Lifetime: time.Hour},
		Find: func(_ context.Context, token string) (session, bool, error) {
			switch token {
			case "full", "pending":
				return session{token}, token == "full", nil
			case "broken":
				return session{}, false, errors.New("s3cr3t-marker")
			}
			return session{}, false, problem.Unauthenticated
		},
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestSessionsAndForgedRequests(t *testing.T) {
	s := newSessions(t)
	const right = "right"
	for _, c := range []struct {
		need                Need
		method, token, csrf string
		origin, fetchSite   string
		want                string // the user of the session, or the code of the refusal
	}{
		{None, "POST", "", "", "", "", "-"},
		{None, "POST", "", "", origin, "same-origin", "-"},
		{None, "POST", "", "", "https://evil.example", "cross-site", "csrf_failed"},
		{None, "POST", "", "", "https://evil.example", "", "csrf_failed"},
		{None, "POST", "", "", "https://other.example", "same-site", "csrf_failed"},
		{None, "GET", "", "", "https://evil.example", "cross-site", "-"},
		{Optional, "POST", "full", "", "", "", "-"},
		{Full, "GET", "", "", "", "", "unauthenticated"},
		{Full, "GET", "unknown", "", "", "", "unauthenticated"},
		{Full, "GET", "broken", "", "", "", "internal_error"},
		{Full, "GET", "full", "", "", "", "full"},
		{Full, "POST", "full", "", "", "", "csrf_failed"},
		{Full, "DELETE", "full", "wrong", "", "", "csrf_failed"},
		{Full, "POST", "full", right, "", "", "full"},
		{Full, "POST", "full", right, "https://evil.example", "cross-site", "csrf_failed"},
		{Full, "GET", "pending", "", "", "", "mfa_required"},
		{Full, "POST", "pending", "", "", "", "csrf_failed"},
		{Pending, "POST", "pending", right, "", "", "pending"},
		{Pending, "POST", "full", right, "", "", "conflict"},
		{Any, "POST", "full", right, "", "", "full"},
		{Any, "POST", "pending", right, "", "", "pending"},
	} {
		r := httptest.NewRequest(c.method, "https://api.example/x", nil)
		if c.token != "" {
			r.AddCookie(&http.Cookie{Name: "__Host-test", Value: c.token})
		}
		if c.csrf == right {
			shown := httptest.NewRecorder()
			s.ShowCSRF(shown, c.token)
			c.csrf = shown.Header().Get(CSRFHeader)
		}
		for name, value := range map[string]string{CSRFHeader: c.csrf, "Origin": c.origin, "Sec-Fetch-Site": c.fetchSite} {
			if value != "" {
				r.Header.Set(name, value)
			}
		}
		w := httptest.NewRecorder()
		s.Handler(c.need, func(w http.ResponseWriter, _ *http.Request, got session) error {
			_, err := io.WriteString(w, got.user+strings.Repeat("-", 1-min(1, len(got.user))))
			return err
		}).ServeHTTP(w, r)
		got := w.Body.String()
		if w.Code != http.StatusOK {
			var answer struct{ Code string }
			_ = json.Unmarshal([]byte(got), &answer)
			got = answer.Code
		}
		if got != c.want || strings.Contains(w.Body.String(), "s3cr3t") {
			t.Errorf("%+v: got %q", c, got)
		}
	}
}

func TestCookies(t *testing.T) {
	s := newSessions(t)
	w := httptest.NewRecorder()
	s.Start(w, "a-token")
	if got := w.Header().Get("Set-Cookie"); got != "__Host-test=a-token; Path=/; Max-Age=3600; HttpOnly; Secure; SameSite=Lax" {
		t.Errorf("cookie %q", got)
	}
	if token := w.Header().Get(CSRFHeader); len(token) != 43 || strings.Contains(token, "a-token") {
		t.Errorf("CSRF token %q", token)
	}
	w = httptest.NewRecorder()
	s.End(w)
	if got := w.Header().Get("Set-Cookie"); got != "__Host-test=; Path=/; Max-Age=0; HttpOnly; Secure; SameSite=Lax" {
		t.Errorf("cookie at the end %q", got)
	}
}

func TestOptionalBody(t *testing.T) {
	for body, want := range map[string]string{"": "", `{"name": "a"}`: "a"} {
		if got, _, err := OptionalBody[form](httptest.NewRequest("POST", "/", strings.NewReader(body))); err != nil || got.Name != want {
			t.Errorf("%q: %+v, %v", body, got, err)
		}
	}
	if _, _, err := OptionalBody[form](httptest.NewRequest("POST", "/", strings.NewReader("{"))); !errors.Is(err, problem.Malformed) {
		t.Errorf("half a body: %v", err)
	}
}

type form struct {
	Name  string           `json:"name"`
	Until Field[string]    `json:"until"`
	Limit Field[int64]     `json:"limit"`
	At    Field[time.Time] `json:"at"`
}

func TestBody(t *testing.T) {
	read := func(body string) (form, error) {
		value, _, err := Body[form](httptest.NewRequest("POST", "/", strings.NewReader(body)))
		return value, err
	}
	got, err := read(` {"name": "a", "until": null, "limit": 5} `)
	if err != nil || got.Name != "a" || !got.Until.Set || got.Until.Value != nil || *got.Limit.Value != 5 || got.At.Set {
		t.Errorf("got %+v, %v", got, err)
	}
	for body, want := range map[string]string{
		"": "malformed_request", "[]": "malformed_request", "null": "malformed_request", `{"name": "a"} {}`: "malformed_request",
		"{\"name\": \"\xff\"}": "malformed_request", `{"name": 5}`: "validation_failed name", `{"Extra\"s": 1}`: `validation_failed Extra"s`,
		`{"at": "soon"}`: "validation_failed ", `{"name": "` + strings.Repeat("a", maxBody) + `"}`: "request_too_large",
	} {
		_, err := read(body)
		var refusal *problem.Error
		if !errors.As(err, &refusal) {
			t.Fatalf("%.40q: %v", body, err)
		}
		got := refusal.Code
		if len(refusal.Details.Errors) > 0 {
			got += " " + refusal.Details.Errors[0].Field
		}
		if got != want {
			t.Errorf("%.40q: %q, want %q", body, got, want)
		}
	}
}

func TestPages(t *testing.T) {
	rows := []uuid.UUID{ids.New(), ids.New(), ids.New()}
	self := func(id uuid.UUID) uuid.UUID { return id }
	page := func(query string) (Page, error) {
		q := ReadQuery(httptest.NewRequest("GET", "/?"+query, nil))
		return q.Page(), q.Err()
	}
	first, err := page("limit=2")
	if err != nil || first.Limit != 2 || first.Before != uuid.Max {
		t.Fatalf("got %+v, %v", first, err)
	}
	list := ListOf(rows, first, self)
	if len(list.Data) != 2 || list.NextCursor == nil {
		t.Fatalf("got %+v", list)
	}
	second, err := page("cursor=" + *list.NextCursor)
	if err != nil || second.Limit != 50 || second.Before != rows[1] {
		t.Errorf("got %+v, %v", second, err)
	}
	if last := ListOf(rows[:2], first, self); last.NextCursor != nil {
		t.Error("the last page has a next one")
	}
	if text, _ := json.Marshal(ListOf(nil, first, self)); string(text) != `{"data":[],"next_cursor":null}` {
		t.Errorf("an empty list is %s", text)
	}
	for _, query := range []string{"limit=0", "limit=201", "limit=x", "cursor=x", "cursor=AAAA"} {
		if _, err := page(query); !errors.Is(err, problem.Invalid("", "")) {
			t.Errorf("%s: %v", query, err)
		}
	}
}

func TestQueryAndPathAndKey(t *testing.T) {
	id := ids.New()
	r := httptest.NewRequest("GET", "/?id="+id.String()+"&status=active&q=a%20b&flag=true&at=2026-01-02T03:04:05Z", nil)
	q := ReadQuery(r)
	if *q.ID("id") != id || q.One("status", "active", "closed") != "active" || q.Text("q", 3) != "a b" || !*q.Bool("flag") || q.Time("at").Year() != 2026 ||
		q.ID("none") != nil || q.One("none", "a") != "" || q.Bool("none") != nil || q.Time("none") != nil || q.Err() != nil {
		t.Errorf("a valid query: %v", q.Err())
	}
	q = ReadQuery(httptest.NewRequest("GET", "/?id=1&status=open&q=%00&flag=1&at=now", nil))
	q.ID("id")
	q.One("status", "active")
	q.Text("q", 3)
	q.Bool("flag")
	q.Time("at")
	var refusal *problem.Error
	if !errors.As(q.Err(), &refusal) || len(refusal.Details.Errors) != 5 {
		t.Errorf("an invalid query: %+v", refusal)
	}

	for text, want := range map[string]bool{id.String(): true, "": false, "x": false, "{" + id.String() + "}": false, strings.ReplaceAll(id.String(), "-", ""): false} {
		r.SetPathValue("id", text)
		if got, err := PathID(r, "id"); (err == nil && got == id) != want || (!want && !errors.Is(err, problem.NotFound)) {
			t.Errorf("path id %q: %v, %v", text, got, err)
		}
	}

	if key, err := IdempotencyKey(r); key != "" || err != nil {
		t.Errorf("no key: %q, %v", key, err)
	}
	for key, valid := range map[string]bool{"a-key": true, "": false, "a b": false, "é": false, strings.Repeat("k", 255): true, strings.Repeat("k", 256): false} {
		r.Header.Set("Idempotency-Key", key)
		if got, err := IdempotencyKey(r); (err == nil) != valid || (valid && got != key) {
			t.Errorf("key %q: %q, %v", key, got, err)
		}
	}
}

func TestClientOf(t *testing.T) {
	r := httptest.NewRequest("GET", "/", nil)
	r.RemoteAddr = "192.0.2.1:5"
	r.Header.Set("User-Agent", "a\x00b"+strings.Repeat("é", 200))
	if c := ClientOf(r, nil); c.IP.String() != "192.0.2.1" || !strings.HasPrefix(c.UserAgent, "abé") || len(c.UserAgent) > 256 {
		t.Errorf("got %+v", c)
	}
}

func TestProblems(t *testing.T) {
	id := ids.New()
	for _, c := range []struct {
		err          error
		status       int
		retry, parts string
	}{
		{problem.Throttled(1500 * time.Millisecond), 429, "2", `"code":"rate_limited"`},
		{problem.Unavailable(0), 503, "1", `"code":"service_unavailable"`},
		{problem.Replay("api_key", id), 409, "", `"resource_type":"api_key","resource_id":"` + id.String() + `"`},
		{problem.Invalid("name", "Is wrong."), 422, "", `"errors":[{"field":"name","message":"Is wrong."}]`},
		{problem.NotFound.With("More."), 404, "", `"type":"urn:bdrouter:problem:not_found"`},
		{errors.New("s3cr3t-marker"), 500, "", `"code":"internal_error"`},
	} {
		w := httptest.NewRecorder()
		problem.Write(w, httptest.NewRequest("GET", "/", nil), slog.New(slog.NewTextHandler(io.Discard, nil)), c.err)
		if w.Code != c.status || w.Header().Get("Retry-After") != c.retry || !strings.Contains(w.Body.String(), c.parts) ||
			strings.Contains(w.Body.String(), "s3cr3t") || w.Header().Get("Content-Type") != "application/problem+json" {
			t.Errorf("%v: %d %v %s", c.err, w.Code, w.Header(), w.Body)
		}
	}
	if !errors.Is(problem.NotFound.With("x"), problem.NotFound) || errors.Is(problem.NotFound, problem.Conflict) || errors.Is(errors.New("not_found"), problem.NotFound) {
		t.Error("refusals are not compared by their codes")
	}
}
