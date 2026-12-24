package inference

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"sync"
	"time"
)

const (
	// maxPending is how far a customer may fall behind the model, in bytes of the answer. Core
	// never waits for a customer while it reads from the gateway: somebody who reads slowly on
	// purpose could otherwise run every stream into Core's own limit, after which hardly
	// anything is charged.
	maxPending = 4 << 20

	// pieceSize is how much is written before the time is checked again.
	pieceSize = 64 << 10
)

// eventStream sends server-sent events to the customer. The handler adds events without
// waiting, and a goroutine writes them at the speed of the customer. A customer who has gone,
// or who does not keep up, is given up by leave.
type eventStream struct {
	w        http.ResponseWriter
	customer context.Context
	leave    context.CancelFunc // ends the context customer
	until    time.Time          // the latest moment at which anything is still sent

	mu      sync.Mutex
	pending []byte
	ended   bool

	wake chan struct{} // holds one signal: pending or ended has changed
	done chan struct{} // closed when the goroutine has ended; nil before the first event
}

func newEventStream(w http.ResponseWriter, customer context.Context, leave context.CancelFunc, until time.Time) *eventStream {
	return &eventStream{w: w, customer: customer, leave: leave, until: until, wake: make(chan struct{}, 1)}
}

// started reports whether the customer has got the status 200. An error can then only be an
// event.
func (e *eventStream) started() bool { return e.done != nil }

// send adds an event.
func (e *eventStream) send(event any) {
	data, err := json.Marshal(event)
	if err != nil {
		panic("event of a type that JSON cannot express") // a fault of the program
	}
	e.add(data)
}

// finish ends a complete answer.
func (e *eventStream) finish() { e.add([]byte("[DONE]")) }

func (e *eventStream) add(data []byte) {
	if !e.started() {
		if e.customer.Err() != nil {
			return // nobody gets a status any more
		}
		header := e.w.Header()
		header.Set("Content-Type", "text/event-stream")
		header.Set("Cache-Control", "no-store")
		e.w.WriteHeader(http.StatusOK)
		e.done = make(chan struct{})
		go e.write()
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	switch {
	case e.customer.Err() != nil:
		return
	case len(e.pending)+len(data) > maxPending:
		e.leave()
		return
	}
	// JSON has no line break outside a string, and inside it is escaped, so one line is enough.
	e.pending = append(e.pending, "data: "...)
	e.pending = append(e.pending, data...)
	e.pending = append(e.pending, "\n\n"...)
	e.signal()
}

// close says that no event follows.
func (e *eventStream) close() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.ended = true
	e.signal()
}

// wait returns when everything is sent or the customer has gone. The handler must not return
// earlier, because its ResponseWriter is not valid after that.
func (e *eventStream) wait() {
	if e.started() {
		<-e.done
	}
}

// signal is called with the lock held.
func (e *eventStream) signal() {
	select {
	case e.wake <- struct{}{}:
	default: // a signal is waiting already
	}
}

func (e *eventStream) write() {
	defer close(e.done)
	connection := http.NewResponseController(e.w)
	for {
		select {
		case <-e.wake:
		case <-e.customer.Done():
			return
		}
		e.mu.Lock()
		data, ended := e.pending, e.ended
		e.pending = nil
		e.mu.Unlock()
		for piece := range slices.Chunk(data, pieceSize) {
			if e.customer.Err() != nil {
				return
			}
			// The surface gives every write a deadline.
			_, err := e.w.Write(piece)
			if err == nil {
				err = connection.Flush()
			}
			if err != nil || time.Now().After(e.until) {
				e.leave()
				return
			}
		}
		if ended {
			return
		}
	}
}
