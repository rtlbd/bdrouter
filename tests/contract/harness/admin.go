package harness

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"
)

// Admin is a logged-in session of Bifrost's management API.
type Admin struct {
	stack  *Stack
	cookie string
}

// Admin returns a session. It logs in on the first use after a start, with the
// credential that Bifrost was started with, and then reuses the cookie, as Core's
// worker does.
func (s *Stack) Admin(t testing.TB) *Admin {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.admin == nil {
		admin, resp := s.Login(t, s.env["BIFROST_ADMIN_USERNAME"], s.env["BIFROST_ADMIN_PASSWORD"])
		if admin == nil {
			t.Fatalf("admin login: status %d: %s", resp.Status, resp.Body)
		}
		s.admin = admin
	}
	return s.admin
}

// Login opens a new session. The session is nil when Bifrost refuses the credential.
func (s *Stack) Login(t testing.TB, username, password string) (*Admin, *Response) {
	t.Helper()
	resp := s.Send(t, Request{
		Path: "/api/session/login", Bare: true, Header: map[string]string{"Content-Type": "application/json"},
		Body: map[string]string{"username": username, "password": password},
	})
	if resp.Status != http.StatusOK {
		return nil, resp
	}
	cookies := (&http.Response{Header: resp.Header}).Cookies()
	if len(cookies) == 0 {
		t.Fatal("the login answered 200 without a cookie")
	}
	return &Admin{stack: s, cookie: cookies[0].Name + "=" + cookies[0].Value}, resp
}

// Do calls the management API. A nil body sends none.
func (a *Admin) Do(t testing.TB, method, path string, body any) *Response {
	t.Helper()
	header := map[string]string{"Cookie": a.cookie}
	if body != nil {
		header["Content-Type"] = "application/json"
	}
	return a.stack.Send(t, Request{Method: method, Path: path, Body: body, Bare: true, Header: header})
}

// Get returns the decoded answer to a GET request that must succeed.
func (a *Admin) Get(t testing.TB, path string) any {
	t.Helper()
	resp := a.Do(t, http.MethodGet, path, nil)
	v, err := decodeJSON(resp.Body)
	if resp.Status != http.StatusOK || err != nil {
		t.Fatalf("GET %s: status %d: %s", path, resp.Status, resp.Body)
	}
	return v
}

// LogRow is a row of Bifrost's request log and the time it took to appear.
type LogRow struct {
	Row map[string]any
	// Visible is the time from `since` until the row was first readable, in any state.
	Visible time.Duration
	// Complete is the time until the row met the condition.
	Complete time.Duration
	// Statuses are the values of the status field in the order they were seen.
	Statuses []string
}

// Get returns the value at a dotted path of the row, or nil.
func (l LogRow) Get(path string) any { return Lookup(l.Row, path) }

// LogFinished is the usual condition for WaitLog: the request is over.
func LogFinished(row map[string]any) bool {
	status, _ := row["status"].(string)
	return status != "" && status != "processing"
}

// WaitLog polls GET /api/logs/{id} until the row meets the condition. Times are
// counted from since, for example Response.SentAt. It reports false after timeout,
// with what was last seen.
func (a *Admin) WaitLog(t testing.TB, id string, since time.Time, timeout time.Duration, done func(row map[string]any) bool) (LogRow, bool) {
	t.Helper()
	var result LogRow
	for deadline := time.Now().Add(timeout); ; time.Sleep(10 * time.Millisecond) {
		resp := a.Do(t, http.MethodGet, "/api/logs/"+id, nil)
		var row map[string]any
		switch {
		case resp.Status == http.StatusOK:
			if err := json.Unmarshal(resp.Body, &row); err != nil {
				t.Fatalf("GET /api/logs/%s: %v", id, err)
			}
			if result.Row == nil {
				result.Visible = time.Since(since)
			}
			result.Row = row
			if status, _ := row["status"].(string); len(result.Statuses) == 0 || result.Statuses[len(result.Statuses)-1] != status {
				result.Statuses = append(result.Statuses, status)
			}
			if done(row) {
				result.Complete = time.Since(since)
				return result, true
			}
		case resp.Status != http.StatusNotFound:
			t.Fatalf("GET /api/logs/%s: status %d: %s", id, resp.Status, resp.Body)
		}
		if time.Now().After(deadline) {
			return result, false
		}
	}
}

// Log returns the finished log row of a request, or fails the test after 20 s.
func (a *Admin) Log(t testing.TB, id string, since time.Time) LogRow {
	t.Helper()
	row, ok := a.WaitLog(t, id, since, 20*time.Second, LogFinished)
	if !ok {
		t.Fatalf("no finished log row for %s after 20 s; last seen: %v", id, row.Row)
	}
	return row
}

// Eventually calls check every 20 ms until it returns true or the time is over.
func Eventually(timeout time.Duration, check func() bool) bool {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	for !check() {
		select {
		case <-ctx.Done():
			return false
		case <-time.After(20 * time.Millisecond):
		}
	}
	return true
}
