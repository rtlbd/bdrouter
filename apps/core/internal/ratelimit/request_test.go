package ratelimit

import (
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
)

// requests are the cases of Request that Valkey and the process must decide alike, as in decisions.
func requests(t *testing.T, l *Limiter, times int64) {
	twice := func(n int64) *int64 { return limit(n * times) }
	c := caller(Caps{Requests: twice(4), Concurrent: twice(1)}, Caps{Requests: twice(3)})
	expect := func(when string, c Caller, refused Refusal, window string) {
		t.Helper()
		d := l.Request(t.Context(), c)
		if d.Refused != refused || show(d.Requests) != window || d.Tokens != nil || (d.RetryAfter > 0) != (refused != "") || d.RetryAfter > time.Minute {
			t.Errorf("%s: %+v, %s", when, d, show(d.Requests))
		}
	}
	// It shares the count with Admit, and the one slot does not matter to it.
	lease, _ := admitted(t, l, c)
	expect("beside a running request", c, "", "1 of 3")
	expect("the last one of the key", c, "", "0 of 3")
	expect("one too many", c, ByRequests, "0 of 3")
	expect("and another one", c, ByRequests, "0 of 3")
	lease.Release()
	if _, d := admitted(t, l, c); d.Refused != ByRequests {
		t.Errorf("Admit does not see what Request counted: %+v", d)
	}
	// What was refused for the key does not count for the organization.
	sibling := c
	sibling.KeyID, sibling.Key = ids.New(), Caps{}
	expect("another key of the organization", sibling, "", "0 of 4")
	expect("the organization has no more", sibling, ByRequests, "0 of 4")
}

func TestRequestInTheProcess(t *testing.T) {
	l := localLimiter()
	requests(t, l, 2)
	if sum(l.refused.WithLabelValues(string(ByRequests)).(prometheus.Collector)) == 0 {
		t.Error("no refusal was counted")
	}
}
