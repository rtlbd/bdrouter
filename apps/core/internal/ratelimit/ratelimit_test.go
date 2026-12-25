package ratelimit

import (
	"fmt"
	"net/http"
	"net/netip"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/clientip"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/valkey"
)

var defaults = config.Limits{OrgRequestsPerMinute: 8, OrgTokensPerMinute: 200, OrgConcurrentRequests: 4}

func newLimiter(client valkey.Client) *Limiter {
	return NewLimiter(client, defaults, quiet, prometheus.NewRegistry())
}

func localLimiter() *Limiter {
	l := newLimiter(nil)
	l.server.withoutValkey()
	return l
}

func caller(org, key Caps) Caller {
	return Caller{KeyID: ids.New(), OrgID: ids.New(), Key: key, Org: org}
}

func limit(n int64) *int64 { return &n }

// admitted reports whether the lease agrees with the decision, and what the decision is.
func admitted(t *testing.T, l *Limiter, c Caller) (*Lease, Decision) {
	t.Helper()
	lease, d := l.Admit(t.Context(), c)
	if (lease != nil) != (d.Refused == "") || (d.RetryAfter > 0) != (d.Refused != "") {
		t.Fatalf("lease %v, decision %+v", lease, d)
	}
	return lease, d
}

func tokens(t *testing.T, l *Limiter, c Caller, n int64) Decision {
	t.Helper()
	return l.Tokens(t.Context(), c, n)
}

func show(w *Window) string {
	if w == nil {
		return "-"
	}
	return fmt.Sprintf("%d of %d", w.Remaining, w.Limit)
}

// decisions are the cases that Valkey and the process must decide alike. Without Valkey half of a
// limit applies, so the caller passes the double: times is 1 or 2.
func decisions(t *testing.T, l *Limiter, times int64) {
	twice := func(n int64) *int64 { return limit(n * times) }

	t.Run("requests of an organization", func(t *testing.T) {
		c := caller(Caps{Requests: twice(3)}, Caps{})
		for left := 2; left >= 0; left-- {
			lease, d := admitted(t, l, c)
			lease.Release()
			if got := show(d.Requests); got != fmt.Sprintf("%d of 3", left) || d.Tokens != nil {
				t.Fatalf("%s, %+v", got, d)
			}
		}
		for range 3 { // a refused request is not counted
			_, d := admitted(t, l, c)
			if d.Refused != ByRequests || show(d.Requests) != "0 of 3" || d.RetryAfter > time.Minute || d.RetryAfter < 50*time.Second {
				t.Fatalf("%+v, %s", d, show(d.Requests))
			}
		}
		other := c
		other.OrgID = ids.New()
		if _, d := admitted(t, l, other); d.Refused != "" {
			t.Errorf("another organization is refused: %+v", d)
		}
		sibling := c
		sibling.KeyID = ids.New()
		if _, d := admitted(t, l, sibling); d.Refused != ByRequests {
			t.Errorf("another key of the organization: %+v", d)
		}
	})

	t.Run("the default of the platform", func(t *testing.T) {
		c, free := caller(Caps{Concurrent: twice(100)}, Caps{}), int64(0)
		for ; free < 20; free++ {
			if _, d := admitted(t, l, c); d.Refused != "" {
				break
			}
		}
		if free != defaults.OrgRequestsPerMinute/times {
			t.Errorf("%d requests", free)
		}
	})

	t.Run("requests of a key", func(t *testing.T) {
		c := caller(Caps{Requests: twice(5)}, Caps{Requests: twice(2)})
		for _, want := range []string{"1 of 2", "0 of 2"} {
			lease, d := admitted(t, l, c)
			lease.Release()
			if show(d.Requests) != want {
				t.Errorf("%s, want %s", show(d.Requests), want)
			}
		}
		for range 5 {
			if _, d := admitted(t, l, c); d.Refused != ByRequests || show(d.Requests) != "0 of 2" {
				t.Fatalf("%+v", d)
			}
		}
		// The refusals of the key were not counted for the organization either.
		c.KeyID, c.Key = ids.New(), Caps{Requests: twice(100)}
		if _, d := admitted(t, l, c); show(d.Requests) != "2 of 5" {
			t.Errorf("%s, want that of the organization", show(d.Requests))
		}
	})

	t.Run("requests at the same time", func(t *testing.T) {
		c := caller(Caps{Requests: twice(4), Concurrent: twice(2)}, Caps{})
		first, _ := admitted(t, l, c)
		second, _ := admitted(t, l, c)
		for range 5 { // a refused request is not counted
			if _, d := admitted(t, l, c); d.Refused != ByConcurrency || d.RetryAfter != slotWait || show(d.Requests) != "2 of 4" {
				t.Fatalf("%+v, %s", d, show(d.Requests))
			}
		}
		first.Release()
		first.Release() // does nothing
		third, d := admitted(t, l, c)
		if d.Refused != "" {
			t.Fatalf("after a release: %+v", d)
		}
		if _, d := admitted(t, l, c); d.Refused != ByConcurrency {
			t.Fatalf("a second release gave another slot: %+v", d)
		}
		second.Release()
		third.Release()
		last, d := admitted(t, l, c)
		if d.Refused != "" {
			t.Fatalf("%+v", d)
		}
		last.Release()
		if _, d := admitted(t, l, c); d.Refused != ByRequests {
			t.Errorf("no slots are taken, and no requests are left: %+v", d)
		}
	})

	t.Run("tokens", func(t *testing.T) {
		c := caller(Caps{Tokens: twice(100)}, Caps{Tokens: twice(50)})
		if d := tokens(t, l, c, 30); d.Refused != "" || show(d.Tokens) != "20 of 50" || d.Requests != nil {
			t.Fatalf("%+v", d)
		}
		for range 3 { // a refused request is not counted
			if d := tokens(t, l, c, 21); d.Refused != ByTokens || show(d.Tokens) != "20 of 50" || d.RetryAfter < 50*time.Second {
				t.Fatalf("%+v", d)
			}
		}
		if d := tokens(t, l, c, 20); d.Refused != "" || show(d.Tokens) != "0 of 50" {
			t.Errorf("%+v", d)
		}
		c.KeyID, c.Key = ids.New(), Caps{}
		if d := tokens(t, l, c, 51); d.Refused != ByTokens || show(d.Tokens) != "50 of 100" {
			t.Errorf("a key without a limit has that of its organization: %+v, %s", d, show(d.Tokens))
		}
		if d := tokens(t, l, caller(Caps{}, Caps{}), 1000); d.Refused != ByTokens || d.RetryAfter != time.Minute || show(d.Tokens) != fmt.Sprintf("%[1]d of %[1]d", defaults.OrgTokensPerMinute/times) {
			t.Errorf("more than a minute has: %+v, %s", d, show(d.Tokens))
		}
	})

	t.Run("many at once", func(t *testing.T) {
		c := caller(Caps{Requests: twice(100), Concurrent: twice(7)}, Caps{Requests: twice(20)})
		var mu sync.Mutex
		var leases []*Lease
		var wg sync.WaitGroup
		for range 40 {
			wg.Go(func() {
				if lease, _ := l.Admit(t.Context(), c); lease != nil {
					mu.Lock()
					defer mu.Unlock()
					leases = append(leases, lease)
				}
			})
		}
		wg.Wait()
		if len(leases) != 7 {
			t.Errorf("%d requests run, want 7", len(leases))
		}
		for _, lease := range leases {
			wg.Go(lease.Release)
		}
		wg.Wait()
		if lease, d := admitted(t, l, c); show(d.Requests) != "12 of 20" {
			t.Errorf("%s: 8 are counted", show(d.Requests))
		} else {
			lease.Release()
		}
	})
}

func TestLimitsInTheProcess(t *testing.T) { decisions(t, localLimiter(), 2) }

func TestAWindowInTheProcessEnds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l, c := localLimiter(), caller(Caps{Requests: limit(2), Tokens: limit(20)}, Caps{})
		admitted(t, l, c)
		tokens(t, l, c, 10)
		time.Sleep(40 * time.Second)
		if _, d := admitted(t, l, c); d.Refused != ByRequests || d.RetryAfter != 20*time.Second {
			t.Errorf("%+v", d)
		}
		if d := tokens(t, l, c, 1); d.Refused != ByTokens || d.RetryAfter != 20*time.Second {
			t.Errorf("%+v", d)
		}
		time.Sleep(20 * time.Second)
		if _, d := admitted(t, l, c); d.Refused != "" {
			t.Errorf("%+v", d)
		}
		if d := tokens(t, l, c, 1); d.Refused != "" {
			t.Errorf("%+v", d)
		}
	})
}

func TestALimitOfOneIsNotHalvedToNothing(t *testing.T) {
	one := Caps{Requests: limit(1), Tokens: limit(1), Concurrent: limit(1)}
	l, c := localLimiter(), caller(one, one)
	if _, d := admitted(t, l, c); d.Refused != "" {
		t.Errorf("%+v", d)
	}
	if d := tokens(t, l, c, 1); d.Refused != "" {
		t.Errorf("%+v", d)
	}
}

// A slot whose organization was forgotten by the full table is given back without harm.
func TestASlotOutlivesTheTable(t *testing.T) {
	l, c := localLimiter(), caller(Caps{Concurrent: limit(2)}, Caps{})
	l.local.size = 1
	lease, _ := admitted(t, l, c)
	tokens(t, l, caller(Caps{}, Caps{}), 1)
	lease.Release()
	if _, d := admitted(t, l, c); d.Refused != "" {
		t.Errorf("%+v", d)
	}
	if _, d := admitted(t, l, c); d.Refused != ByConcurrency {
		t.Errorf("the old slot made room for one more: %+v", d)
	}
}

func TestReport(t *testing.T) {
	limits := []rule{{limit: 10}, {limit: 5}}
	for name, c := range map[string]struct {
		readings []reading
		amount   int64
		want     string
		wait     time.Duration
	}{
		"the organization has less":   {[]reading{{9, 30 * time.Second}, {1, time.Minute}}, 1, "1 of 10 in 30s", 0},
		"the key has less":            {[]reading{{2, 30 * time.Second}, {4, time.Minute}}, 1, "1 of 5 in 1m0s", 0},
		"both are full":               {[]reading{{10, 30 * time.Second}, {5, 20 * time.Second}}, 1, "0 of 10 in 30s", 30 * time.Second},
		"the limit was lowered":       {[]reading{{2, 30 * time.Second}, {9, 20 * time.Second}}, 1, "0 of 5 in 20s", 20 * time.Second},
		"only the amount is too much": {[]reading{{4, 30 * time.Second}, {0, 20 * time.Second}}, 7, "5 of 5 in 20s", 30 * time.Second},
	} {
		w := report(limits, c.readings)
		if got := fmt.Sprintf("%s in %s", show(w), w.Reset); got != c.want {
			t.Errorf("%s: %s, want %s", name, got, c.want)
		}
		if got := wait(limits, c.readings, c.amount); got != c.wait {
			t.Errorf("%s: wait %s, want %s", name, got, c.wait)
		}
	}
}

func TestSetHeaders(t *testing.T) {
	h := http.Header{}
	Decision{Requests: &Window{300, 299, 59001 * time.Millisecond}}.SetHeaders(h)
	if len(h) != 3 {
		t.Fatalf("%v", h)
	}
	Decision{Tokens: &Window{1000, 0, 12 * time.Second}}.SetHeaders(h)
	for name, want := range map[string]string{
		"x-ratelimit-limit-requests": "300", "x-ratelimit-remaining-requests": "299", "x-ratelimit-reset-requests": "60s",
		"x-ratelimit-limit-tokens": "1000", "x-ratelimit-remaining-tokens": "0", "x-ratelimit-reset-tokens": "12s",
	} {
		if got := h.Get(name); got != want {
			t.Errorf("%s: %q, want %q", name, got, want)
		}
	}
}

func TestPreAuth(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := NewPreAuth(3)
		for range 100 {
			if d := p.Allow(home, "a wrong key"); d.Refused != "" { // asking counts nothing
				t.Fatalf("%+v", d)
			}
		}
		for range 3 {
			if d := p.Allow(home, "a wrong key"); d.Refused != "" {
				t.Fatalf("%+v", d)
			}
			p.Failed(home, "a wrong key")
			time.Sleep(10 * time.Second)
		}
		if d := p.Allow(home, "a wrong key"); d.Refused != ByRequests || d.RetryAfter != 30*time.Second {
			t.Errorf("%+v", d)
		}
		if d := p.Allow(netip.MustParseAddr("192.0.2.2"), "a wrong key"); d.Refused != "" {
			t.Errorf("a neighbour: %+v", d)
		}
		time.Sleep(30 * time.Second)
		if d := p.Allow(home, "a wrong key"); d.Refused != "" {
			t.Errorf("after a minute: %+v", d)
		}
	})
}

func TestPreAuthCountsBothNetworksOfIPv6(t *testing.T) {
	p := NewPreAuth(3)
	within := func(i, j int) netip.Addr { return netip.MustParseAddr(fmt.Sprintf("2001:db8:1:%x::%x", i, j)) }
	for i := range clientip.WideShare {
		for j := range 3 {
			p.Failed(within(i, j), "a wrong key")
		}
		if d := p.Allow(within(i, 9), "a wrong key"); d.Refused != ByRequests {
			t.Errorf("the /64 number %d: %+v", i, d)
		}
		if full := p.Allow(within(99, 1), "a wrong key").Refused != ""; full != (i == clientip.WideShare-1) {
			t.Errorf("after %d networks another one of the /48: refused %t", i+1, full)
		}
	}
	if d := p.Allow(netip.MustParseAddr("2001:db8:2::1"), "a wrong key"); d.Refused != "" {
		t.Errorf("another /48: %+v", d)
	}
}

// Somebody with a /48 has more networks than the table has room. They are stopped, and the table is
// full of them, but nobody else is refused.
func TestAFloodFromOneNetworkShutsNobodyElseOut(t *testing.T) {
	p := NewPreAuth(600)
	attacker := netip.MustParseAddr("2001:db8:bad::1").As16()
	for i := range 70_000 {
		attacker[6], attacker[7], attacker[5] = byte(i>>8), byte(i), 0xad^byte(i>>16) // 70,000 /64, two /48
		p.Failed(netip.AddrFrom16(attacker), "a wrong key")
	}
	if len(p.failures.entries) != localSubjects {
		t.Errorf("the table has %d entries", len(p.failures.entries))
	}
	attacker[7]++ // a /64 that is new
	if d := p.Allow(netip.AddrFrom16(attacker), "a wrong key"); d.Refused != ByRequests {
		t.Errorf("the /48 goes on: %+v", d)
	}
	for _, honest := range []string{"192.0.2.55", "2001:db8:900d::1"} {
		if d := p.Allow(netip.MustParseAddr(honest), "a wrong key"); d.Refused != "" {
			t.Errorf("%s: %+v", honest, d)
		}
		p.Failed(netip.MustParseAddr(honest), "a wrong key")
		if d := p.Allow(netip.MustParseAddr(honest), "a wrong key"); d.Refused != "" {
			t.Errorf("%s after a failure: %+v", honest, d)
		}
	}
}

// Many customers can share an address with somebody who sends wrong keys.
func TestAWorkingKeyPassesAnAddressThatIsRefused(t *testing.T) {
	p := NewPreAuth(3)
	p.Passed("a working key")
	for range 100 {
		p.Failed(home, "a wrong key")
	}
	if d := p.Allow(home, "a working key"); d != (Decision{}) {
		t.Errorf("a customer is shut out by a neighbour: %+v", d)
	}
	for _, key := range []string{"a wrong key", "a working ke", ""} {
		if d := p.Allow(home, key); d.Refused != ByRequests || d.RetryAfter <= 0 {
			t.Errorf("%q: %+v", key, d)
		}
	}
	p.Failed(home, "a working key") // it was revoked
	if d := p.Allow(home, "a working key"); d.Refused != ByRequests {
		t.Errorf("a revoked key: %+v", d)
	}
}
