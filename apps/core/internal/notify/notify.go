// Package notify sends email. The provider is not chosen (OD-12): Mailer is the port, and the only
// adapter hands messages to the mail catcher of the development environment.
package notify

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// Message is a plain text email to one recipient. Its text can hold a link with a token, so it is
// never logged and never stored.
type Message struct {
	To      string
	Subject string
	Text    string
}

// Mailer hands a message over to whoever delivers it.
type Mailer interface {
	Send(ctx context.Context, m Message) error
}

// ErrRefused says that the recipient does not exist or does not want the message. Trying again is useless.
var ErrRefused = errors.New("the recipient was refused")

// Task writes a message, or decides that there is none to send. It runs after the request that
// caused it. What the request must not reveal, such as whether an address is known, is looked up
// here, and a token is made and stored here. A task that fails is run again.
type Task func(ctx context.Context) (m Message, send bool, err error)

// Ready is the task of a message that is written already.
func Ready(m Message) Task {
	return func(context.Context) (Message, bool, error) { return m, true, nil }
}

// Queue writes and sends messages after the requests that caused them, so that the time of an answer
// does not tell whether there was one. It lives in memory: what is waiting when a process ends is
// lost, and the customer asks for a new message.
type Queue struct {
	mailer  Mailer
	waiting chan Task
	log     *slog.Logger
	alerts  *prometheus.CounterVec
}

const (
	queueLength = 256
	reserve     = 64 // places that Offer leaves for Add
	workers     = 4  // so that a message that is tried again does not hold up every other one

	tries      = 3
	tryTimeout = 10 * time.Second
	firstPause = time.Second     // before the second try; each further pause is five times as long
	grace      = 5 * time.Second // for what is waiting when the process ends
)

// NewQueue returns a queue that works while Run runs.
func NewQueue(mailer Mailer, log *slog.Logger, registry prometheus.Registerer) *Queue {
	q := &Queue{mailer: mailer, waiting: make(chan Task, queueLength), log: log, alerts: prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "bdrouter_notify_alerts_total",
		Help: "Emails that could not be sent.",
	}, []string{"event"})}
	registry.MustRegister(q.alerts)
	return q
}

// Add never waits. Call it after the commit. It reports false, after an alert, when the queue is full.
func (q *Queue) Add(t Task) bool {
	select {
	case q.waiting <- t:
		return true
	default:
		q.alert("queue_full")
		return false
	}
}

// Offer is Add for a message that anybody can ask for without a session. It leaves some places free, so
// that a flood of such requests does not push out the notices about a new password or a new key.
func (q *Queue) Offer(t Task) bool {
	if len(q.waiting) >= queueLength-reserve {
		q.alert("queue_full")
		return false
	}
	return q.Add(t)
}

func (q *Queue) alert(event string) {
	q.alerts.WithLabelValues(event).Inc()
	q.log.Error("notify alert", "event", event)
}

// Run works until ctx ends, and then on what is waiting, for a few seconds. A task or a message that
// fails is tried again a few times, unless its recipient was refused, and then dropped with an alert. A
// written message is not written again.
func (q *Queue) Run(ctx context.Context) error {
	// Work that has begun goes on after ctx, until the grace period is over.
	work, stop := context.WithCancel(context.WithoutCancel(ctx))
	defer stop()
	defer context.AfterFunc(ctx, func() { time.AfterFunc(grace, stop) })()

	var running sync.WaitGroup
	for range workers {
		running.Go(func() {
			for {
				select {
				case t := <-q.waiting:
					q.do(work, t)
				case <-ctx.Done():
					for { // no worker waits any more: take what is there
						select {
						case t := <-q.waiting:
							q.do(work, t)
						default:
							return
						}
					}
				}
			}
		})
	}
	running.Wait()
	return nil
}

// do writes and sends one message.
func (q *Queue) do(ctx context.Context, t Task) {
	var m Message
	var written, send bool
	pause := firstPause
	for try := 1; ; try++ {
		err := func() (err error) {
			ctx, cancel := context.WithTimeout(ctx, tryTimeout)
			defer cancel()
			if !written {
				if m, send, err = t(ctx); err != nil {
					return fmt.Errorf("write: %w", err)
				}
				written = true
			}
			if !send {
				return nil
			}
			return q.mailer.Send(ctx, m)
		}()
		if err == nil {
			return
		}
		// The error has no text of the message and no address, see SMTP.Send.
		q.log.Warn("email not sent", "try", try, "error", err.Error())
		if errors.Is(err, ErrRefused) || try == tries || !sleep(ctx, pause) {
			q.alert("send_failed")
			return
		}
		pause *= 5
	}
}

// sleep reports false when ctx ended first.
func sleep(ctx context.Context, d time.Duration) bool {
	select {
	case <-time.After(d):
		return true
	case <-ctx.Done():
		return false
	}
}
