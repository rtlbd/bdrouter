//go:build integration

package ratelimit

import (
	"context"
	"fmt"
	"math/rand/v2"
	"net"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/clientip"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/valkey"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/valkey/valkeytest"
)

// Tests share the server, so each one has subjects and addresses of its own.
func subject() string { return ids.New().String() + "@example.invalid" }

func address() netip.Addr {
	a := [16]byte{0x20, 0x01, 0x0d, 0xb8} // random addresses of the range for documentation
	for i := 4; i < 16; i++ {
		a[i] = byte(rand.N(256))
	}
	return netip.AddrFrom16(a)
}

func open(t *testing.T) valkey.Client {
	t.Helper()
	c := valkeytest.Open(t)
	if err := valkey.Ping(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	return c
}

func set(t *testing.T, c valkey.Client, key, field, value string) {
	t.Helper()
	if err := c.Do(t.Context(), c.B().Hset().Key(key).FieldValue().FieldValue(field, value).Build()).Error(); err != nil {
		t.Fatal(err)
	}
}

func alerts(th *Throttle) float64 { return sum(th.server.alerts) }

func TestThrottle(t *testing.T) {
	c := open(t)
	th, a, ip := newThrottle(c), subject(), address()
	key := th.subjectKey(SecondFactor, a)
	for range 5 {
		if wait := mustTake(t, th, SecondFactor, a, ip); wait != 0 {
			t.Fatalf("a free attempt waits %s", wait)
		}
	}
	for later := range 14 {
		want := min(time.Second<<later, time.Hour)
		for range 3 { // a refused attempt is not counted
			if got := mustTake(t, th, SecondFactor, a, ip); got > want || got < want-900*time.Millisecond {
				t.Fatalf("wait %s, want %s", got, want)
			}
		}
		set(t, c, key, "next", "0") // the wait is over
		if wait := mustTake(t, th, SecondFactor, a, ip); wait != 0 {
			t.Fatalf("after the wait: %s", wait)
		}
	}
	if wait := mustTake(t, th, SecondFactor, subject(), ip); wait != 0 {
		t.Errorf("another subject waits %s", wait)
	}
	th.Succeeded(t.Context(), SecondFactor, a)
	if wait := mustTake(t, th, SecondFactor, a, ip); wait != 0 {
		t.Errorf("after a success: %s", wait)
	}
	if n := alerts(th); n != 0 {
		t.Errorf("%v alerts", n)
	}
}

// See the two tests of the same in the process.
func TestRightAttemptsGoBackToTheAddress(t *testing.T) {
	c := open(t)
	th, ip := newThrottle(c), address()
	right := func(account string) time.Duration {
		wait := mustTake(t, th, Login, "", ip)
		if wait == 0 {
			th.Passed(t.Context(), Login, account, ip)
		}
		return wait
	}
	accounts := []string{ids.New().String(), ids.New().String(), ids.New().String(), ids.New().String()}
	for i := range 80 {
		if wait := right(accounts[i%4]); wait != 0 {
			t.Fatalf("attempt %d waits %s", i+1, wait)
		}
	}
	one, account := 0, ids.New().String()
	for one < 1000 && right(account) == 0 {
		one++
	}
	if one > 80 { // 20 are given back, and 50 are free
		t.Errorf("one account made %d attempts", one)
	}
	// An attempt that is right ends the wait that it caused, but the count of the wrong ones stays.
	network := th.networkKeys(Login, ip)[0]
	set(t, c, network, "next", "0")
	if wait := right(accounts[0] + " again"); wait != 0 {
		t.Fatalf("after the wait: %s", wait)
	}
	if wait := mustTake(t, th, Login, "", ip); wait != 0 {
		t.Errorf("after a right one: %s", wait)
	}
	if wait := mustTake(t, th, Login, "", ip); wait < 500*time.Millisecond {
		t.Errorf("after a wrong one: %s", wait)
	}
}

func TestTheCountOfABusyAddressGoesDown(t *testing.T) {
	c := open(t)
	th, a, ip := newThrottle(c), subject(), address()
	network := th.networkKeys(Login, ip)[0]
	for range 3 {
		mustTake(t, th, Login, a, ip)
	}
	back := func(d time.Duration) string { return fmt.Sprint(time.Now().Add(-d).UnixMilli()) }
	for _, step := range []struct {
		count string
		ago   time.Duration
		want  string
	}{{"50", 73 * time.Second, "50"}, {"50", 71 * time.Second, "51"}, {"50", 10*72*time.Second + time.Second, "41"}, {"3", time.Hour, "1"}} {
		set(t, c, network, "count", step.count)
		set(t, c, network, "next", "0")
		set(t, c, network, "since", back(step.ago))
		mustTake(t, th, Login, "", ip)
		if got, err := c.Do(t.Context(), c.B().Hget().Key(network).Field("count").Build()).ToString(); err != nil || got != step.want {
			t.Errorf("%s after %s: %s, want %s, %v", step.count, step.ago, got, step.want, err)
		}
	}
	// The count of a subject stays until nobody tries for an hour.
	set(t, c, th.subjectKey(Login, a), "since", back(time.Hour))
	mustTake(t, th, Login, a, ip)
	mustTake(t, th, Login, a, ip)
	if wait := mustTake(t, th, Login, a, ip); wait == 0 {
		t.Error("the count of a subject went down")
	}
}

func TestTheWaitEndsByItself(t *testing.T) {
	th, a, ip := newThrottle(open(t)), subject(), address()
	for range 5 {
		mustTake(t, th, Login, a, ip)
	}
	wait := mustTake(t, th, Login, a, ip)
	if wait <= 0 {
		t.Fatal("no wait")
	}
	time.Sleep(wait + 10*time.Millisecond)
	if wait := mustTake(t, th, Login, a, ip); wait != 0 {
		t.Errorf("%s more", wait)
	}
}

func TestThrottleByAddress(t *testing.T) {
	c := open(t)
	for name, test := range map[string]struct {
		vary int // the byte of the address that changes
		free int
	}{"one /64": {15, 20}, "one /48": {7, 80}} {
		th, base := newThrottle(c), address().As16()
		free := 0
		for ; free < 200; free++ {
			base[test.vary] = byte(free)
			if mustTake(t, th, EmailToken, "", netip.AddrFrom16(base)) != 0 {
				break
			}
		}
		if free != test.free {
			t.Errorf("%s: %d attempts, want %d", name, free, test.free)
		}
	}
}

// An attempt that the address refuses leaves the subject alone, so nobody can use up the attempts of
// an account from an address that has to wait.
func TestARefusalCountsNothingAnywhere(t *testing.T) {
	c := open(t)
	th, a, ip := newThrottle(c), subject(), address()
	network := th.key(Registration, "network", clientip.Networks(ip)[0].String())
	set(t, c, network, "next", fmt.Sprint(time.Now().Add(10*time.Second).UnixMilli()))
	if wait := mustTake(t, th, Registration, a, ip); wait < 9*time.Second {
		t.Fatalf("wait %s", wait)
	}
	if n, err := c.Do(t.Context(), c.B().Exists().Key(th.subjectKey(Registration, a)).Build()).AsInt64(); err != nil || n != 0 {
		t.Errorf("the subject has a count: %d, %v", n, err)
	}
}

func TestAttemptsAtTheSameTimeAreCountedOneByOne(t *testing.T) {
	c := open(t)
	a, ip := subject(), address()
	throttles := []*Throttle{newThrottle(c), newThrottle(open(t))} // two processes
	var free atomic.Int64
	var wg sync.WaitGroup
	for i := range 40 {
		wg.Go(func() {
			if wait, err := throttles[i%2].Take(t.Context(), Login, a, ip); err == nil && wait == 0 {
				free.Add(1)
			}
		})
	}
	wg.Wait()
	if free.Load() != 5 {
		t.Errorf("%d attempts were free, want 5", free.Load())
	}
}

func TestValkeyHoldsNoSubjectAndNoAddress(t *testing.T) {
	c := open(t)
	th, a, ip := newThrottle(c), subject(), address()
	mustTake(t, th, Login, a, ip)
	key := th.subjectKey(Login, a)
	if !strings.HasPrefix(key, "bdr:throttle:customer:login:subject:") || strings.Contains(key, "@") {
		t.Errorf("the key is %s", key)
	}
	state, err := c.Do(t.Context(), c.B().Hgetall().Key(key).Build()).AsStrMap()
	if err != nil || len(state) != 2 || state["count"] != "1" {
		t.Errorf("the value is %v, %v", state, err)
	}
	for _, k := range append([]string{key}, th.key(Login, "network", clientip.Networks(ip)[0].String()), th.key(Login, "network", clientip.Networks(ip)[1].String())) {
		ttl, err := c.Do(t.Context(), c.B().Pttl().Key(k).Build()).AsInt64()
		if err != nil || ttl < 3_590_000 || ttl > 3_600_000 {
			t.Errorf("%s lives for %d ms, %v", k, ttl, err)
		}
	}
}

// The clock of the server can be set back. Then no account is locked until the old time is reached.
func TestAWaitThatIsTooLongIsNotBelieved(t *testing.T) {
	c := open(t)
	th, a, ip := newThrottle(c), subject(), address()
	mustTake(t, th, Login, a, ip)
	set(t, c, th.subjectKey(Login, a), "next", fmt.Sprint(time.Now().Add(time.Hour).UnixMilli()))
	if wait := mustTake(t, th, Login, a, ip); wait != 0 {
		t.Errorf("wait %s", wait)
	}
}

func TestThrottleWithoutValkey(t *testing.T) {
	th, a, ip := newThrottle(valkeytest.Away(t)), subject(), address()
	start := time.Now()
	for range 2 {
		if wait := mustTake(t, th, Login, a, ip); wait != 0 {
			t.Fatalf("a free attempt waits %s", wait)
		}
	}
	if wait := mustTake(t, th, Login, a, ip); wait <= 0 {
		t.Error("the third attempt is free: the process has to allow less")
	}
	if took := time.Since(start); took > 500*time.Millisecond {
		t.Errorf("three attempts took %s", took)
	}
	if n := alerts(th); n != 1 {
		t.Errorf("%v alerts, want 1", n)
	}
	time.Sleep(pause)
	mustTake(t, th, Login, a, ip)
	if n := alerts(th); n != 2 {
		t.Errorf("%v alerts after the pause, want 2", n)
	}
}

// Somebody who sends requests and hangs up cannot switch the counters of everybody to the process.
func TestACallerWhoGoesAwayIsNoOutage(t *testing.T) {
	th, a, ip := newThrottle(open(t)), subject(), address()
	gone, leave := context.WithCancel(t.Context())
	leave()
	for range 6 {
		if _, err := th.Take(gone, Login, a, ip); err != nil {
			t.Fatal(err)
		}
	}
	if wait := mustTake(t, th, Login, a, ip); wait <= 0 {
		t.Error("the attempts were not counted")
	}
	if alerts(th) != 0 || th.server.away {
		t.Error("it looks like an outage")
	}
}

// A server that accepts connections and never answers costs a caller the timeout and no more.
func TestASilentServer(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	go func() {
		for {
			connection, err := listener.Accept()
			if err != nil {
				return
			}
			defer func() { _ = connection.Close() }()
		}
	}()
	start := time.Now()
	c, err := valkey.Open(config.NewSecret("valkey://"+listener.Addr().String()), "test")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	t.Logf("opened after %s", time.Since(start))
	th := newThrottle(c)
	start = time.Now()
	mustTake(t, th, Login, subject(), address())
	if took := time.Since(start); took > 3*valkey.Timeout {
		t.Errorf("an attempt took %s", took)
	}
}
