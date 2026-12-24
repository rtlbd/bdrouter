package notify

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

type fakeMailer struct {
	mu    sync.Mutex
	sent  []string
	fails int           // so many times before it works
	takes time.Duration // for each message
}

func (f *fakeMailer) Send(ctx context.Context, m Message) error {
	if !sleep(ctx, f.takes) {
		return ctx.Err()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fails > 0 {
		f.fails--
		return errors.New("the server is away")
	}
	f.sent = append(f.sent, m.Subject)
	return nil
}

type testQueue struct {
	*Queue
	registry *prometheus.Registry
	logged   strings.Builder
}

func newQueue(f *fakeMailer) *testQueue {
	q := &testQueue{registry: prometheus.NewRegistry()}
	q.Queue = NewQueue(f, slog.New(slog.NewTextHandler(&q.logged, nil)), q.registry)
	return q
}

func start(q *testQueue) (stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = q.Run(ctx) }()
	return func() { cancel(); <-done }
}

// count returns how often an alert was raised.
func (q *testQueue) count(event string) int {
	families, _ := q.registry.Gather()
	for _, family := range families {
		for _, metric := range family.GetMetric() {
			if metric.GetLabel()[0].GetValue() == event {
				return int(metric.GetCounter().GetValue())
			}
		}
	}
	return 0
}

func TestAMessageIsTriedAgainAndWrittenOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fakeMailer{fails: 2}
		q := newQueue(f)
		stop := start(q)
		written := 0
		q.Add(func(context.Context) (Message, bool, error) {
			written++
			if written == 1 {
				return Message{}, false, errors.New("the database is away")
			}
			return Message{Subject: "a"}, true, nil
		})
		q.Add(func(context.Context) (Message, bool, error) { return Message{Subject: "nothing to send"}, false, nil })
		time.Sleep(time.Minute)
		stop()
		// Three tries in all: one could not write, two could not send.
		if written != 2 || len(f.sent) != 0 || q.count("send_failed") != 1 {
			t.Errorf("written %d times, sent %v, %v alerts", written, f.sent, q.count("send_failed"))
		}

		f.fails = 2
		stop = start(q)
		q.Add(Ready(Message{Subject: "b"}))
		time.Sleep(firstPause + 5*firstPause + time.Second)
		stop()
		if !slices.Equal(f.sent, []string{"b"}) || q.count("send_failed") != 1 {
			t.Errorf("sent %v, %v alerts", f.sent, q.count("send_failed"))
		}
	})
}

func TestAFullQueueRefusesWithoutWaiting(t *testing.T) {
	q := newQueue(&fakeMailer{})
	for range queueLength {
		if !q.Add(Ready(Message{})) {
			t.Fatal("refused too early")
		}
	}
	if q.Add(Ready(Message{To: "a@example.invalid", Text: "dev-only-token"})) || q.count("queue_full") != 1 {
		t.Error("the queue took one more")
	}
	if strings.Contains(q.logged.String(), "@") || strings.Contains(q.logged.String(), "dev-only") {
		t.Errorf("logged %s", q.logged.String())
	}
}

func TestOneSlowMessageDoesNotHoldUpTheOthers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fakeMailer{}
		q := newQueue(f)
		stop := start(q)
		q.Add(func(ctx context.Context) (Message, bool, error) { <-ctx.Done(); return Message{}, false, ctx.Err() })
		q.Add(Ready(Message{Subject: "a"}))
		time.Sleep(time.Second)
		f.mu.Lock()
		if !slices.Equal(f.sent, []string{"a"}) {
			t.Errorf("sent %v", f.sent)
		}
		f.mu.Unlock()
		stop()
	})
}

func TestWhatWaitsAtTheEndIsStillSentForAWhile(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fakeMailer{takes: time.Second}
		q := newQueue(f)
		// In the grace period each worker sends one after another, and one more is cut off.
		const inTime = workers * int(grace/time.Second-1)
		for range inTime + 3*workers {
			q.Add(Ready(Message{Subject: "a"}))
		}
		stop := start(q)
		time.Sleep(time.Second / 2)
		began := time.Now()
		stop()
		if took := time.Since(began); took > grace {
			t.Errorf("the end took %s", took)
		}
		if len(f.sent) < inTime || len(f.sent)+q.count("send_failed") != inTime+3*workers {
			t.Errorf("%d sent, %v alerts", len(f.sent), q.count("send_failed"))
		}
	})
}
