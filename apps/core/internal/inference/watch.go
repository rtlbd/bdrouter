package inference

import (
	"context"
	"sync"
	"time"

	"github.com/rtlbd/bdrouter/apps/core/internal/billing"
)

// limits say when Core gives up an upstream call. They are backstops: the gateway has shorter
// ones and, unlike Core, can still report what the provider bills (docs/ARCHITECTURE.md,
// section 8.4).
type limits struct {
	total time.Duration // of the whole call, the wait for the first output included
	idle  time.Duration // between two events of a stream, from the first one on
	// graceOver ends the call because the process must stop; nil never does.
	graceOver <-chan struct{}
	// beforeClose stores why Core closes the connection. It returns before Core does so,
	// because nobody can find out the reason later.
	beforeClose func(billing.Cause)
}

// watch enforces the limits on one upstream call.
type watch struct {
	idle    time.Duration
	silence *time.Timer
	// stop ends the watch, once the call has ended. It returns why Core closed the call, or ""
	// when it did not.
	stop func() billing.Cause
}

// newWatch starts the watch. The context that it returns is for the upstream call. It does not
// end with the parent: a customer who disconnects must not stop the call (ADR-16).
func newWatch(parent context.Context, l limits) (context.Context, *watch) {
	call, closeCall := context.WithCancel(context.WithoutCancel(parent))
	w := &watch{idle: l.idle, silence: time.NewTimer(l.total)}
	w.silence.Stop() // until the first event only the total limit applies
	over, cause := make(chan struct{}), make(chan billing.Cause, 1)
	w.stop = sync.OnceValue(func() billing.Cause {
		close(over)
		defer closeCall()
		return <-cause
	})
	total := time.NewTimer(l.total)
	go func() {
		defer total.Stop()
		defer w.silence.Stop()
		var c billing.Cause
		select {
		case <-over:
			cause <- ""
			return
		case <-total.C:
			c = billing.CauseBackstopTimeout
		case <-w.silence.C:
			c = billing.CauseIdleTimeout
		case <-l.graceOver:
			c = billing.CauseShutdown
		}
		l.beforeClose(c)
		closeCall()
		cause <- c
	}()
	return call, w
}

// event tells the watch that the stream has given an event.
func (w *watch) event() { w.silence.Reset(w.idle) }
