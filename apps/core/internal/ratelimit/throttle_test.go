package ratelimit

import (
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/netip"
	"testing"
	"testing/synctest"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/crypto"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/valkey"
)

var (
	quiet  = slog.New(slog.NewTextHandler(io.Discard, nil))
	hasher = crypto.NewHasher(config.NewSecret("dev-only-throttle-key-0123456789abcdef"), crypto.ForThrottles)
	home   = netip.MustParseAddr("192.0.2.1")
)

// withoutValkey makes the counters stay in the process.
func (s *server) withoutValkey() { s.away, s.retry = true, time.Now().Add(1000*time.Hour) }

// sum adds up the values of a metric.
func sum(c prometheus.Collector) (total float64) {
	registry := prometheus.NewRegistry()
	registry.MustRegister(c)
	families, _ := registry.Gather()
	for _, family := range families {
		for _, m := range family.GetMetric() {
			total += m.GetCounter().GetValue() + m.GetGauge().GetValue()
		}
	}
	return total
}

func localThrottle() *Throttle {
	t := newThrottle(nil)
	t.server.withoutValkey()
	return t
}

func newThrottle(client valkey.Client) *Throttle {
	return NewThrottle(client, hasher, "customer", quiet, prometheus.NewRegistry())
}

func mustTake(t *testing.T, th *Throttle, a Attempt, subject string, ip netip.Addr) time.Duration {
	t.Helper()
	wait, err := th.Take(t.Context(), a, subject, ip)
	if err != nil {
		t.Fatal(err)
	}
	return wait
}

// The working defaults of the interface.
func TestPaces(t *testing.T) {
	for a, want := range map[Attempt]string{
		Login: "5 1m0s, 50 15m0s", SecondFactor: "5 1h0m0s, 50 15m0s",
		Registration: "3 15m0s, 20 15m0s", EmailRequest: "3 15m0s, 20 15m0s", EmailToken: "0 0s, 20 15m0s",
	} {
		p := paces[a]
		if got := fmt.Sprintf("%d %s, %d %s", p.subject.free, p.subject.longest, p.network.free, p.network.longest); got != want {
			t.Errorf("%s: %s, want %s", a, got, want)
		}
	}
	if len(paces) != 5 {
		t.Errorf("%d attempts", len(paces))
	}
	for longest, want := range map[time.Duration]time.Duration{time.Minute: time.Hour, time.Hour: 2 * time.Hour} {
		if got := (pace{1, longest}).keep(); got != want {
			t.Errorf("a longest wait of %s is kept for %s", longest, got)
		}
	}
}

func TestTheWaitDoublesUpToTheLongest(t *testing.T) {
	p := pace{1, 90 * time.Second}
	for later, want := range map[int64]time.Duration{
		0: time.Second, 1: 2 * time.Second, 6: 64 * time.Second, 7: 90 * time.Second, 30: 90 * time.Second, math.MaxInt64: 90 * time.Second,
	} {
		if got := p.wait(later); got != want {
			t.Errorf("%d: %s, want %s", later, got, want)
		}
	}
}

func TestThrottleInTheProcess(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		th := localThrottle()
		for range 2 { // half of 5
			if wait := mustTake(t, th, Login, "a@example.invalid", home); wait != 0 {
				t.Fatalf("a free attempt waits %s", wait)
			}
		}
		for _, want := range []time.Duration{1, 2, 4, 8, 16, 32, 60, 60} {
			for range 3 { // a refused attempt is not counted
				if got := mustTake(t, th, Login, "a@example.invalid", home); got != want*time.Second {
					t.Fatalf("wait %s, want %d s", got, want)
				}
			}
			time.Sleep(want * time.Second)
			if wait := mustTake(t, th, Login, "a@example.invalid", home); wait != 0 {
				t.Fatalf("after %d s: %s more", want, wait)
			}
		}
		if wait := mustTake(t, th, Login, "b@example.invalid", home); wait != 0 {
			t.Errorf("another subject waits %s", wait)
		}
		if wait := mustTake(t, th, SecondFactor, "a@example.invalid", home); wait != 0 {
			t.Errorf("another attempt waits %s", wait)
		}
		th.Succeeded(t.Context(), Login, "a@example.invalid")
		if wait := mustTake(t, th, Login, "a@example.invalid", home); wait != 0 {
			t.Errorf("after a success: %s", wait)
		}
		mustTake(t, th, Login, "a@example.invalid", home)
		time.Sleep(paces[Login].subject.keep() + time.Second)
		for range 2 {
			if wait := mustTake(t, th, Login, "a@example.invalid", home); wait != 0 {
				t.Errorf("an old count is still there: %s", wait)
			}
		}
	})
}

// Whoever changes the subject with each attempt is stopped by the address, a /48 later than a /64.
func TestThrottleByAddressInTheProcess(t *testing.T) {
	for name, c := range map[string]struct {
		address func(i int) string
		free    int
	}{
		"IPv4":         {func(int) string { return "192.0.2.7" }, 25},
		"one /64":      {func(i int) string { return fmt.Sprintf("2001:db8:1:2::%x", i) }, 25},
		"one /48":      {func(i int) string { return fmt.Sprintf("2001:db8:1:%x::1", i) }, 100},
		"no addresses": {func(int) string { return "" }, 25},
	} {
		synctest.Test(t, func(t *testing.T) {
			th, free := localThrottle(), 0
			for ; free < 1000; free++ {
				ip, _ := netip.ParseAddr(c.address(free))
				if mustTake(t, th, Login, fmt.Sprintf("%d@example.invalid", free), ip) != 0 {
					break
				}
			}
			if free != c.free {
				t.Errorf("%s: %d attempts, want %d", name, free, c.free)
			}
			if wait := mustTake(t, th, Login, "x@example.invalid", netip.MustParseAddr("198.51.100.1")); wait != 0 {
				t.Errorf("%s: another address waits %s", name, wait)
			}
		})
	}
}

// Attempts that were right give the address its free ones back, but not without end for one account.
func TestRightAttemptsInTheProcess(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		th := localThrottle()
		right := func(account string) time.Duration {
			wait := mustTake(t, th, Login, "", home)
			if wait == 0 {
				th.Passed(t.Context(), Login, account, home)
			}
			return wait
		}
		for i := range 100 {
			if wait := right(fmt.Sprint(i % 10)); wait != 0 {
				t.Fatalf("attempt %d waits %s", i+1, wait)
			}
		}
		one := 0
		for one < 1000 && right("one") == 0 {
			one++
		}
		if one > 40 { // 10 are given back, and 25 are free
			t.Errorf("one account made %d attempts", one)
		}
	})
}

// The count of a busy address goes down, although it never rests.
func TestABusyAddressInTheProcess(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		th := localThrottle()
		for i := range 500 { // 50 in an hour are free
			if wait := mustTake(t, th, Login, "", home); wait != 0 {
				t.Fatalf("attempt %d waits %s", i+1, wait)
			}
			time.Sleep(73 * time.Second)
		}
	})
}

func TestAnUnknownAttemptIsAnError(t *testing.T) {
	if _, err := localThrottle().Take(t.Context(), "other", "", home); err == nil {
		t.Error("accepted")
	}
}
