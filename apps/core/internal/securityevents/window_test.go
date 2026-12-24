package securityevents

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
)

// table stands for security_events and keeps "kind actor_type ip detail".
type table struct {
	mu   sync.Mutex
	rows []string
	err  error
}

func (d *table) Exec(_ context.Context, _ string, args ...any) (pgconn.CommandTag, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.err == nil {
		d.rows = append(d.rows, fmt.Sprint(args[1], " ", args[2], " ", args[5], " ", args[6]))
	}
	return pgconn.CommandTag{}, d.err
}

func recorder(logged io.Writer) (*Recorder, *table, *prometheus.Registry) {
	registry := prometheus.NewRegistry()
	r, db := NewRecorder(nil, slog.New(slog.NewTextHandler(logged, nil)), registry), &table{}
	r.db = db
	return r, db, registry
}

func alertCount(t *testing.T, registry *prometheus.Registry, event string) float64 {
	t.Helper()
	families, err := registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, family := range families {
		for _, m := range family.GetMetric() {
			if family.GetName() == "bdrouter_security_alerts_total" && m.GetLabel()[0].GetValue() == event {
				return m.GetCounter().GetValue()
			}
		}
	}
	return 0
}

func TestABurstOfFailedKeysIsOneEvent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, db, _ := recorder(io.Discard)
		fail := func(address string, times int, prefix string) {
			t.Helper()
			for range times {
				r.KeyFailed(t.Context(), netip.MustParseAddr(address), prefix)
			}
		}
		stored := func(want ...string) {
			t.Helper()
			if strings.Join(db.rows, "\n") != strings.Join(want, "\n") {
				t.Fatalf("stored\n%s\nwant\n%s", strings.Join(db.rows, "\n"), strings.Join(want, "\n"))
			}
			db.rows = nil
		}

		fail("192.0.2.1", 10, "AAA")
		fail("192.0.2.1", 5, "BBB")
		fail("192.0.2.1", 4, "") // no key that is well formed
		fail("192.0.2.2", 19, "AAA")
		stored() // nineteen touch the database for nothing
		fail("192.0.2.1", 1, "CCC")
		fail("192.0.2.1", 500, "DDD")
		stored(`key_auth_failed_burst user 192.0.2.1 {"failures":20,"prefixes":3,"window_seconds":60}`)

		time.Sleep(burstWindow - time.Nanosecond)
		fail("192.0.2.1", 1, "")
		stored()
		time.Sleep(time.Nanosecond)
		fail("192.0.2.2", 19, "") // what the window before counted does not count
		fail("192.0.2.1", 19, "")
		stored()
		fail("192.0.2.1", 1, "")
		stored(`key_auth_failed_burst user 192.0.2.1 {"failures":20,"prefixes":0,"window_seconds":60}`)
	})
}

func TestABurstCountsByTheNetworksOfIPv6(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, db, _ := recorder(io.Discard)
		// One /64 that changes its addresses: one event, also when the /48 reaches its number.
		for i := range 200 {
			r.KeyFailed(t.Context(), netip.MustParseAddr(fmt.Sprintf("2001:db8:1:1::%x", i+1)), "AAA")
		}
		if len(db.rows) != 1 || !strings.Contains(db.rows[0], `2001:db8:1:1::14 {"failures":20,`) {
			t.Errorf("one /64: %v", db.rows)
		}
		// Every failure from another /64 of one /48: none of them is a burst, the /48 is.
		db.rows = nil
		for i := range 79 {
			r.KeyFailed(t.Context(), netip.MustParseAddr(fmt.Sprintf("2001:db8:2:%x::1", i)), fmt.Sprint(i))
		}
		if len(db.rows) != 0 {
			t.Errorf("79 failures of a /48: %v", db.rows)
		}
		for i := range 70_000 {
			r.KeyFailed(t.Context(), netip.MustParseAddr(fmt.Sprintf("2001:db8:2:%x::1", (i+79)%65_536)), fmt.Sprint(i+79))
		}
		if len(db.rows) != 1 || !strings.HasSuffix(db.rows[0], `{"failures":80,"prefixes":80,"window_seconds":60}`) {
			t.Errorf("a /48: %v", db.rows)
		}
	})
}

// A flood from many addresses costs a bounded amount of memory and hides nobody who goes on.
func TestTheTableOfFailuresIsBounded(t *testing.T) {
	r, db, _ := recorder(io.Discard)
	attacker := netip.MustParseAddr("192.0.2.1")
	for i := range uint32(3 * maxSubjects) {
		var address [4]byte
		binary.BigEndian.PutUint32(address[:], 10<<24+i)
		r.KeyFailed(t.Context(), netip.AddrFrom4(address), "")
		if i%(maxSubjects/8) == 0 {
			r.KeyFailed(t.Context(), attacker, "")
		}
	}
	if n, ordered := len(r.keyFailures.entries), r.keyFailures.order.Len(); n != maxSubjects || ordered != n {
		t.Errorf("%d subjects, %d in order, want %d", n, ordered, maxSubjects)
	}
	if len(db.rows) != 1 || !strings.Contains(db.rows[0], attacker.String()) {
		t.Errorf("stored %v", db.rows)
	}
}

func TestConcurrentFailuresAreOneEvent(t *testing.T) {
	r, db, _ := recorder(io.Discard)
	var callers sync.WaitGroup
	for range 200 {
		callers.Go(func() { r.KeyFailed(t.Context(), netip.MustParseAddr("192.0.2.1"), "AAA") })
	}
	callers.Wait()
	if len(db.rows) != 1 {
		t.Errorf("stored %v", db.rows)
	}
}

func TestAnEventThatCannotBeStoredIsAnAlert(t *testing.T) {
	var logged strings.Builder
	r, db, registry := recorder(&logged)
	db.err = errors.New("the database is away")
	for range 25 {
		r.KeyFailed(t.Context(), netip.Addr{}, "AAA")
	}
	if n := alertCount(t, registry, "event_not_stored"); n != 1 || strings.Count(logged.String(), "event_not_stored") != 1 {
		t.Errorf("%v alerts, logged %s", n, logged.String())
	}
}

func TestRepeatedMFAFailuresOfAStaffUserAreAnAlert(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var logged strings.Builder
		r, db, registry := recorder(&logged)
		db.err = errors.New("the database is away") // the alert does not need the event
		one, other := ids.New(), ids.New()
		fail := func(kind Kind, surface string, id *uuid.UUID, times int) {
			for range times {
				r.Record(t.Context(), Event{Kind: kind, ActorType: surface, ActorID: id})
			}
		}
		alerts := func(want float64) {
			t.Helper()
			if got := alertCount(t, registry, "staff_mfa_failures"); got != want {
				t.Fatalf("%v alerts, want %v", got, want)
			}
		}
		fail(MFAFailed, User, &one, 10)
		fail(MFAFailed, Staff, nil, 10)
		fail(LoginFailed, Staff, &one, 10)
		fail(MFAFailed, Staff, &one, 4)
		fail(MFAFailed, Staff, &other, 4)
		alerts(0)
		fail(MFAFailed, Staff, &one, 1)
		alerts(1)
		if !strings.Contains(logged.String(), "staff_user_id="+one.String()) {
			t.Errorf("logged %s", logged.String())
		}
		fail(MFAFailed, Staff, &one, 20)
		alerts(1)
		time.Sleep(mfaWindow)
		fail(MFAFailed, Staff, &one, 4)
		alerts(1)
		fail(MFAFailed, Staff, &one, 1)
		alerts(2)
	})
}
