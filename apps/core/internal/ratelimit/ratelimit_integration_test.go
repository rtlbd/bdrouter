//go:build integration

package ratelimit

import (
	"context"
	"io"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/valkey"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/valkey/valkeytest"
)

func TestLimits(t *testing.T) {
	l := newLimiter(open(t))
	decisions(t, l, 1)
	if sum(l.server.alerts) != 0 || sum(l.server.gauge) != 0 {
		t.Error("the decisions were made in the process")
	}
	for _, kind := range []Refusal{ByRequests, ByTokens, ByConcurrency} {
		if sum(l.refused.WithLabelValues(string(kind)).(prometheus.Collector)) == 0 {
			t.Errorf("no refusal by %s was counted", kind)
		}
	}
}

func TestTwoProcessesShareTheLimits(t *testing.T) {
	one, other, c := newLimiter(open(t)), newLimiter(open(t)), caller(Caps{Requests: limit(3), Concurrent: limit(2)}, Caps{})
	first, _ := admitted(t, one, c)
	admitted(t, other, c)
	if _, d := admitted(t, one, c); d.Refused != ByConcurrency {
		t.Errorf("%+v", d)
	}
	first.Release()
	admitted(t, other, c)
	if _, d := admitted(t, one, c); d.Refused != ByRequests {
		t.Errorf("%+v", d)
	}
}

func milliseconds(t *testing.T, c valkey.Client, key string) int64 {
	t.Helper()
	ttl, err := c.Do(t.Context(), c.B().Pttl().Key(key).Build()).AsInt64()
	if err != nil {
		t.Fatal(err)
	}
	return ttl
}

// Every key ends by itself, and the window does not move with later requests.
func TestLifetimes(t *testing.T) {
	c := open(t)
	l, who := newLimiter(c), caller(Caps{}, Caps{Requests: limit(5), Tokens: limit(50)})
	admitted(t, l, who)
	tokens(t, l, who, 1)
	time.Sleep(200 * time.Millisecond)
	admitted(t, l, who)
	tokens(t, l, who, 1)
	for _, key := range []string{
		"bdr:rpm:org:" + who.OrgID.String(), "bdr:rpm:key:" + who.KeyID.String(),
		"bdr:tpm:org:" + who.OrgID.String(), "bdr:tpm:key:" + who.KeyID.String(),
	} {
		if ttl := milliseconds(t, c, key); ttl > 59_800 || ttl < 50_000 {
			t.Errorf("%s lives for %d ms", key, ttl)
		}
	}
	if ttl := milliseconds(t, c, "bdr:lease:org:"+who.OrgID.String()); ttl > 60_000 || ttl < 59_000 {
		t.Errorf("the slots live for %d ms", ttl)
	}

	// The count begins anew when its key has gone, also when a key has lost its lifetime.
	if err := c.Do(t.Context(), c.B().Persist().Key("bdr:rpm:key:"+who.KeyID.String()).Build()).Error(); err != nil {
		t.Fatal(err)
	}
	if _, d := admitted(t, l, who); show(d.Requests) != "4 of 5" {
		t.Errorf("%s", show(d.Requests))
	}
	if ttl := milliseconds(t, c, "bdr:rpm:key:"+who.KeyID.String()); ttl <= 0 {
		t.Errorf("the key lives for %d ms", ttl)
	}
}

// crash ends the renewals of a lease without giving it back.
func (l *Limiter) crash() { l.leaseRenewal = time.Hour }

func TestTheSlotOfACrashedProcessComesBack(t *testing.T) {
	crashed, l, c := newLimiter(open(t)), newLimiter(open(t)), caller(Caps{Requests: limit(1000), Concurrent: limit(2)}, Caps{})
	crashed.leaseLife = 400 * time.Millisecond
	crashed.crash()
	start := time.Now()
	admitted(t, crashed, c)
	admitted(t, l, c) // a request that goes on, so that the set of slots does not end as a whole
	if _, d := admitted(t, l, c); d.Refused != ByConcurrency {
		t.Fatalf("%+v", d)
	}
	for {
		if _, d := admitted(t, l, c); d.Refused == "" {
			break
		}
		if time.Since(start) > 5*time.Second {
			t.Fatal("the slot is lost")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if took := time.Since(start); took < 390*time.Millisecond || took > 2*time.Second {
		t.Errorf("the slot came back after %s", took)
	}
}

// A request may run longer than a lease.
func TestARunningRequestKeepsItsSlot(t *testing.T) {
	l, c := newLimiter(open(t)), caller(Caps{Requests: limit(1000), Concurrent: limit(1)}, Caps{})
	l.leaseLife, l.leaseRenewal = 600*time.Millisecond, 100*time.Millisecond
	ctx, leave := context.WithCancel(t.Context())
	lease, d := l.Admit(ctx, c)
	if lease == nil {
		t.Fatalf("%+v", d)
	}
	leave() // the customer goes, and the call to the gateway goes on
	for end := time.Now().Add(1500 * time.Millisecond); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		if _, d := admitted(t, l, c); d.Refused != ByConcurrency {
			t.Fatalf("%+v", d)
		}
	}
	lease.Release()
	lease, d = admitted(t, l, c)
	if d.Refused != "" {
		t.Fatalf("after the release: %+v", d)
	}
	lease.Release()
}

func TestLimitsWithoutValkey(t *testing.T) {
	l, c := newLimiter(valkeytest.Away(t)), caller(Caps{Requests: limit(6), Concurrent: limit(4)}, Caps{})
	start := time.Now()
	first, d := admitted(t, l, c)
	if show(d.Requests) != "2 of 3" {
		t.Errorf("%s", show(d.Requests))
	}
	admitted(t, l, c)
	if _, d := admitted(t, l, c); d.Refused != ByConcurrency {
		t.Errorf("%+v", d)
	}
	if d := tokens(t, l, c, 101); d.Refused != ByTokens {
		t.Errorf("%+v", d)
	}
	first.Release()
	admitted(t, l, c)
	if _, d := admitted(t, l, c); d.Refused != ByRequests {
		t.Errorf("%+v", d)
	}
	if took := time.Since(start); took > 500*time.Millisecond {
		t.Errorf("the outage costs %s", took)
	}
	if n := sum(l.server.alerts); n != 1 || sum(l.server.gauge) != 1 {
		t.Errorf("%v alerts, degraded %v", n, sum(l.server.gauge))
	}
}

// use makes a limiter talk to another server.
func (l *Limiter) use(c valkey.Client) {
	l.server.mu.Lock()
	defer l.server.mu.Unlock()
	l.server.client = c
}

func TestValkeyComesBack(t *testing.T) {
	there, c := open(t), caller(Caps{Requests: limit(100), Concurrent: limit(1)}, Caps{})
	l := newLimiter(there)
	before, _ := admitted(t, l, c)
	l.use(valkeytest.Away(t))
	during, _ := admitted(t, l, c) // the process does not know the slots in Valkey
	before.Release()               // which fails now
	if sum(l.server.gauge) != 1 {
		t.Error("the outage is not shown")
	}
	l.use(there)
	time.Sleep(pause)
	during.Release()
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		lease, d := admitted(t, l, c)
		if d.Refused == "" && !l.server.isAway() {
			lease.Release()
			break
		}
		lease.Release()
		if time.Now().After(end) {
			t.Fatalf("the slot that could not be given back is still taken: %+v", d)
		}
	}
	if sum(l.server.gauge) != 0 {
		t.Error("the end of the outage is not shown")
	}
}

func (s *server) isAway() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.away
}

// A key with a value of another kind is an unbelievable answer. The limits hold all the same.
func TestAKeyThatIsNoCounter(t *testing.T) {
	c := open(t)
	l, who := newLimiter(c), caller(Caps{Requests: limit(2)}, Caps{})
	set(t, c, "bdr:rpm:org:"+who.OrgID.String(), "not", "a counter")
	defer c.Do(t.Context(), c.B().Del().Key("bdr:rpm:org:"+who.OrgID.String()).Build())
	if _, d := admitted(t, l, who); d.Refused != "" {
		t.Errorf("%+v", d)
	}
	if _, d := admitted(t, l, who); d.Refused != ByRequests {
		t.Errorf("%+v", d)
	}
	if sum(l.server.alerts) == 0 {
		t.Error("no alert")
	}
}

// late returns a client whose answers arrive after its patience while the switch is on. Its commands
// reach Valkey all the time.
func late(t *testing.T) (valkey.Client, *atomic.Bool) {
	t.Helper()
	server := strings.TrimPrefix(valkeytest.URL(t).Reveal(), "valkey://")
	listener, err := new(net.ListenConfig).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	slow := new(atomic.Bool)
	go func() {
		for {
			from, err := listener.Accept()
			if err != nil {
				return
			}
			to, err := new(net.Dialer).DialContext(context.Background(), "tcp", server)
			if err != nil {
				_ = from.Close()
				return
			}
			go func() { _, _ = io.Copy(to, from); _ = to.Close() }()
			go func() {
				answer := make([]byte, 4096)
				for {
					n, err := to.Read(answer)
					if err != nil {
						_ = from.Close()
						return
					}
					if slow.Load() {
						time.Sleep(2 * valkey.Timeout)
					}
					_, _ = from.Write(answer[:n])
				}
			}()
		}
	}()
	client, err := valkey.Open(config.NewSecret("valkey://"+listener.Addr().String()), "test")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	return client, slow
}

// Valkey can take a slot while its answer is lost. That slot ends with the request too.
func TestASlotWhoseAnswerWasLostComesBack(t *testing.T) {
	for name, alone := range map[string]bool{"admitted in the process": true, "refused in the process": false} {
		t.Run(name, func(t *testing.T) {
			client, slow := late(t)
			l, c := newLimiter(client), caller(Caps{Requests: limit(1000), Concurrent: limit(1)}, Caps{})
			for connected := false; !connected; connected = !l.server.isAway() {
				time.Sleep(50 * time.Millisecond)
				lease, _ := admitted(t, l, c)
				lease.Release()
			}
			var busy *Lease
			if !alone {
				_, _, busy = l.admitLocal(c.OrgID, nil, 1)
			}
			slow.Store(true)
			lease, d := admitted(t, l, c)
			slow.Store(false)
			if !l.server.isAway() || (d.Refused == "") != alone {
				t.Fatalf("the answer was not lost: %+v", d)
			}
			busy.Release()
			lease.Release()
			for end := time.Now().Add(5 * time.Second); ; time.Sleep(50 * time.Millisecond) {
				lease, d := admitted(t, l, c)
				lease.Release()
				if d.Refused == "" && !l.server.isAway() {
					break
				}
				if time.Now().After(end) {
					t.Fatalf("the slot is still taken: %+v", d)
				}
			}
		})
	}
}

// When the clock of Valkey is set back, the slots of a crashed process seem to end long from now.
func TestASlotFromTheFutureEnds(t *testing.T) {
	client := open(t)
	l, c := newLimiter(client), caller(Caps{Requests: limit(1000), Concurrent: limit(1)}, Caps{})
	slots := "bdr:lease:org:" + c.OrgID.String()
	at := func(ahead time.Duration) {
		score := float64(time.Now().Add(ahead).UnixMilli())
		if err := client.Do(t.Context(), client.B().Zadd().Key(slots).ScoreMember().ScoreMember(score, "crashed").Build()).Error(); err != nil {
			t.Fatal(err)
		}
	}
	at(leaseLife + 10*time.Second) // a small correction of the clock forgets nobody who is running
	if _, d := admitted(t, l, c); d.Refused != ByConcurrency {
		t.Errorf("%+v", d)
	}
	at(time.Hour)
	if _, d := admitted(t, l, c); d.Refused != "" {
		t.Errorf("%+v", d)
	}
}
