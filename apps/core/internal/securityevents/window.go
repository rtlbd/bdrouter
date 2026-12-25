package securityevents

import (
	"container/list"
	"time"
)

// maxSubjects bounds the subjects that one table counts at the same time.
const maxSubjects = 10_000

// windows counts signals per subject, such as a network or a staff user, in the process. The window
// of a subject begins with its first signal. When the table is full, the subject that was seen the
// longest ago goes, so that many new subjects neither use up the memory nor share a counter.
type windows[K comparable] struct {
	length  time.Duration
	entries map[K]*list.Element
	order   list.List // of *window[K], the one seen last in front
}

type window[K comparable] struct {
	subject  K
	started  time.Time
	count    int
	reported bool                // one report for each window is enough
	prefixes map[string]struct{} // the distinct key prefixes, for bursts of keys only
}

func newWindows[K comparable](length time.Duration) *windows[K] {
	return &windows[K]{length: length, entries: map[K]*list.Element{}}
}

// add counts one signal and returns the present window of the subject.
func (w *windows[K]) add(subject K) *window[K] {
	now := time.Now()
	element, known := w.entries[subject]
	if !known {
		if len(w.entries) >= maxSubjects {
			delete(w.entries, w.order.Remove(w.order.Back()).(*window[K]).subject)
		}
		element = w.order.PushFront(&window[K]{subject: subject, started: now})
		w.entries[subject] = element
	}
	w.order.MoveToFront(element)
	present := element.Value.(*window[K])
	if now.Sub(present.started) >= w.length {
		*present = window[K]{subject: subject, started: now}
	}
	present.count++
	return present
}
