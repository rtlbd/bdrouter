package harness

import (
	"encoding/json"
	"net/http"
	"net/url"
	"testing"
	"time"

	mockupstream "github.com/rtlbd/bdrouter/tests/mock-upstream"
)

// Mock is the mock upstream of a stack.
type Mock struct {
	*Container
}

// Requests returns the recorded requests with this directive id, oldest first.
// An empty id returns all requests of the stack.
func (m *Mock) Requests(t testing.TB, id string) []mockupstream.Record {
	t.Helper()
	resp, err := http.Get("http://" + m.stack.addresses["mock"] + "/_mock/requests?id=" + url.QueryEscape(id)) //nolint:noctx // A local container that answers at once.
	if err != nil {
		t.Fatalf("read the mock's records: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	var list mockupstream.RecordList
	if err := json.NewDecoder(resp.Body).Decode(&list); err != nil {
		t.Fatalf("read the mock's records: %v", err)
	}
	if list.Evicted > 0 {
		t.Fatalf("the mock dropped %d records: a count of requests would be wrong", list.Evicted)
	}
	return list.Requests
}

// WaitRequest waits until the mock has a request with this id that meets the
// condition. The end of a request and a disconnect are recorded a moment after
// the client sees them.
func (m *Mock) WaitRequest(t testing.TB, id string, timeout time.Duration, done func(mockupstream.Record) bool) (mockupstream.Record, bool) {
	t.Helper()
	var found mockupstream.Record
	ok := Eventually(timeout, func() bool {
		for _, record := range m.Requests(t, id) {
			if done(record) {
				found = record
				return true
			}
		}
		return false
	})
	return found, ok
}
