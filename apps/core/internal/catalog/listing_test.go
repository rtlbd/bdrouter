package catalog

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// source is a read that a test can make slow, or let fail.
type source struct {
	reads atomic.Int64
	takes time.Duration
	err   error
}

func (s *source) read(ctx context.Context) (int64, error) {
	n := s.reads.Add(1)
	select {
	case <-time.After(s.takes):
	case <-ctx.Done():
		return 0, ctx.Err()
	}
	return n, s.err
}

func TestASnapshotAges(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		from, log := &source{}, &bytes.Buffer{}
		s := NewSnapshot("things", slog.New(slog.NewTextHandler(log, nil)), from.read)
		expect := func(when string, value, reads int64) {
			t.Helper()
			if got, err := s.Get(t.Context()); err != nil || got != value || from.reads.Load() != reads {
				t.Errorf("%s: %d, %v after %d reads", when, got, err, from.reads.Load())
			}
		}
		expect("at first", 1, 1)
		time.Sleep(snapshotAge - 1)
		expect("still young", 1, 1)
		time.Sleep(time.Nanosecond)
		expect("too old", 2, 2)

		// Without the source the old value serves for a minute more, and not every caller asks.
		from.err = errors.New("away")
		time.Sleep(snapshotAge)
		expect("away", 2, 3)
		expect("a moment later", 2, 3)
		time.Sleep(snapshotPause)
		expect("after the pause", 2, 4)
		if !strings.Contains(log.String(), "list=things error=away") {
			t.Errorf("nobody was told: %s", log)
		}
		time.Sleep(snapshotGrace - snapshotPause - 1)
		expect("at the end of the grace", 2, 5)
		time.Sleep(time.Nanosecond)
		if got, err := s.Get(t.Context()); err == nil || got != 0 {
			t.Errorf("older than the grace: %d, %v", got, err)
		}
		from.err = nil
		time.Sleep(snapshotPause)
		expect("back again", 6, 6)
	})
}

func TestASnapshotThatWasNeverRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		away := errors.New("away")
		from := &source{err: away}
		s := NewSnapshot("things", slog.New(slog.DiscardHandler), from.read)
		for range 3 {
			if _, err := s.Get(t.Context()); !errors.Is(err, away) {
				t.Errorf("got %v", err)
			}
		}
		if n := from.reads.Load(); n != 1 {
			t.Errorf("%d reads", n)
		}
	})
}

// One read answers everybody who came while it ran, also when the one who began it has gone.
func TestOneReadAtATime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		from := &source{takes: time.Second}
		s := NewSnapshot("things", slog.New(slog.DiscardHandler), from.read)
		first, leave := context.WithCancel(t.Context())
		var all sync.WaitGroup
		all.Go(func() {
			if got, err := s.Get(first); got != 1 || err != nil {
				t.Errorf("the one who began: %d, %v", got, err)
			}
		})
		synctest.Wait()
		for range 50 {
			all.Go(func() {
				if got, err := s.Get(t.Context()); got != 1 || err != nil {
					t.Errorf("got %d, %v", got, err)
				}
			})
		}
		all.Go(func() {
			if _, err := s.Get(first); !errors.Is(err, context.Canceled) {
				t.Errorf("one who left: %v", err)
			}
		})
		synctest.Wait()
		leave()
		all.Wait()
		if n := from.reads.Load(); n != 1 {
			t.Errorf("%d reads", n)
		}

		// A source that does not answer holds nobody for longer than its time.
		from.takes = time.Hour
		time.Sleep(snapshotAge)
		began := time.Now()
		if got, err := s.Get(t.Context()); got != 1 || err != nil || time.Since(began) != snapshotTimeout {
			t.Errorf("got %d, %v after %s", got, err, time.Since(began))
		}
	})
}

// The server answers a panic with 500. The next request must not wait for the one that has gone.
func TestAReadThatPanics(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		broken := true
		s := NewSnapshot("things", slog.New(slog.DiscardHandler), func(context.Context) (int64, error) {
			if broken {
				panic("a fault of Core")
			}
			return 1, nil
		})
		func() {
			defer func() {
				if recover() == nil {
					t.Error("the fault was hidden")
				}
			}()
			_, _ = s.Get(t.Context())
		}()
		if _, err := s.Get(t.Context()); !errors.Is(err, errBroken) {
			t.Errorf("got %v", err)
		}
		broken = false
		time.Sleep(snapshotPause)
		if got, err := s.Get(t.Context()); got != 1 || err != nil {
			t.Errorf("got %d, %v", got, err)
		}
	})
}
