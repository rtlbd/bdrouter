package inference

import (
	"context"
	"errors"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/rtlbd/bdrouter/apps/core/internal/aigateway"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/httpserver"
	"github.com/rtlbd/bdrouter/apps/core/internal/ratelimit"
	"github.com/rtlbd/bdrouter/apps/core/internal/wallet"
)

// stream is run for a streaming request. The answer goes out while the model produces it, so
// an error after the first event is an event itself, and no [DONE] follows. The slot is free before the
// last event goes out: the call to the gateway is over then, and whoever has the whole answer can
// send the next request. When the customer has gone, the slot stays taken until the call has ended.
func (s *Service) stream(w http.ResponseWriter, r *http.Request, a admitted, includeUsage bool, slot *ratelimit.Lease) {
	// customer ends when the connection breaks, or when Core gives a slow reader up.
	customer, leave := context.WithCancel(r.Context())
	defer leave()
	if answer := s.start(customer, a); answer != nil {
		writeError(w, r, *answer)
		return
	}
	out := newEventStream(w, customer, leave, time.Now().Add(a.maxDuration+leaseMargin))
	defer func() { // on a panic too
		leave()
		out.wait()
	}()
	stopRenewing := s.keepLease(customer, a)
	defer stopRenewing()
	call, watch := newWatch(customer, s.limits(customer, a))
	defer watch.stop()

	chunks := newChunks(a.id, a.modelSlug, time.Now())
	got, err := s.relay(call, watch, a, out, &chunks)
	closedByCore := watch.stop()
	// Whoever closes the connection from here on has got the answer and cancels nothing.
	got.left = customer.Err() != nil
	if out.started() {
		got.sentStatus = http.StatusOK
	}

	usage := readUsage(a, got.usage)
	if err != nil && usage.known() && !isReason(err, aigateway.ReasonCapNotEnforced) {
		// The usage is the last thing that a provider sends. Only the end marker is missing.
		err = nil
	}
	if err != nil {
		f := explain(err, closedByCore)
		if out.started() {
			out.fail(httpserver.OpenAIErrorBody(f.answer), slot.Release)
		}
		stopRenewing()
		s.fail(customer, a, f, got)
		if !out.started() {
			writeError(w, r, f.answer)
		}
		out.wait()
		return
	}
	// The customer waits neither for the lease nor for the settlement, which can take a while
	// when the database is away.
	if includeUsage && usage.known() {
		out.send(chunks.usage(*got.usage))
	}
	out.finish(slot.Release)
	stopRenewing()
	s.succeed(customer, a, usage, got)
	out.wait()
}

// relay passes the answer on until the call ends. The error is nil only for a complete stream.
func (s *Service) relay(call context.Context, watch *watch, a admitted, out *eventStream, chunks *chunks) (progress, error) {
	var got progress
	upstream, err := s.gateway.ChatStream(call, a.upstream)
	if err != nil {
		return got, err
	}
	defer func() { _ = upstream.Close() }()
	got.upstreamStatus = http.StatusOK
	unasked := false // the answer has calls of tools that the request does not have
	for {
		event, err := upstream.Next()
		if unasked && err != nil {
			got.usage = nil // it would make a complete answer of this one
			if errors.Is(err, io.EOF) {
				err = errUnaskedCalls
			}
		}
		if errors.Is(err, io.EOF) {
			return got, nil
		}
		if err != nil {
			return got, err
		}
		watch.event()
		if event == (aigateway.Progress{}) {
			continue // nothing for the customer, so it does not count as the begin of the answer
		}
		got.begun = true
		switch event := event.(type) {
		case aigateway.Delta:
			// Nothing more goes out, but the stream is read to its end: closing it would lose the usage, in the
			// records of the gateway as well.
			unasked = unasked || len(event.ToolCalls) > 0 && len(a.upstream.Tools) == 0
			if unasked {
				continue
			}
			if got.firstByte == 0 {
				got.firstByte = max(1, time.Since(a.admittedAt))
			}
			got.receive(event.Content, event.Refusal)
			for _, piece := range event.ToolCalls {
				got.receiveCall(piece.Name, piece.Arguments)
			}
			out.send(chunks.delta(event))
		case aigateway.Finish:
			got.finishReason, got.served = event.Reason, event.Served
			if event.Reason != "" && !unasked {
				out.send(chunks.finish(event.Reason))
			}
		case aigateway.StreamUsage:
			got.usage = &event.Usage
		}
	}
}

// keepLease renews the lease of the hold until stop is called. The lease tells the worker
// that this process still looks after the request.
func (s *Service) keepLease(ctx context.Context, a admitted) (stop func()) {
	over, ended := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(ended)
		tick := time.NewTicker(s.leaseRenewal)
		defer tick.Stop()
		for {
			select {
			case <-over:
				return
			case <-tick.C:
			}
			err := s.billing.RenewLease(ctx, a.id, a.maxDuration+leaseMargin)
			if errors.Is(err, wallet.ErrClosed) {
				// Another actor owns the hold now. The settlement will find out how it ended.
				s.alert("lease_lost", a.id)
				return
			}
			if err != nil { // the next try may succeed, and the lease outlasts several
				s.log.Error("lease not renewed", "request_id", a.id.String(), "error", err.Error())
			}
		}
	}()
	return sync.OnceFunc(func() {
		close(over)
		<-ended
	})
}

func isReason(err error, reason aigateway.Reason) bool {
	var e *aigateway.Error
	return errors.As(err, &e) && e.Reason == reason
}
