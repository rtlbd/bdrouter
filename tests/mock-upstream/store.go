package mockupstream

import (
	"net/http"
	"sync"
	"time"
)

// Record is one request the mock received.
type Record struct {
	// Seq numbers all requests of this process in order of arrival, from 1.
	Seq int64 `json:"seq"`
	// ID is the id of the directive, or empty.
	ID string `json:"id"`
	// Attempt counts the requests with the same ID, from 1. It is 1 without an ID.
	Attempt int    `json:"attempt"`
	Method  string `json:"method"`
	Path    string `json:"path"`
	Query   string `json:"query,omitempty"`
	// Headers are the received headers, with Host added.
	Headers http.Header `json:"headers"`
	Body    string      `json:"body"`
	// ReceivedAt is the time at which the request headers had been read.
	ReceivedAt time.Time `json:"received_at"`
	// ClientDisconnectedAt is set when the client went away before the mock had
	// finished answering.
	ClientDisconnectedAt *time.Time `json:"client_disconnected_at"`
	// Finished says that the script ran to its end, a scripted failure included.
	Finished bool `json:"finished"`
	// ScriptError explains why the directive was refused.
	ScriptError string `json:"script_error,omitempty"`
}

// RecordList is the body of GET /_mock/requests.
type RecordList struct {
	Requests []Record `json:"requests"`
	// Evicted counts the records dropped since the last full reset to keep the
	// store bounded. If it is not zero, Requests may be incomplete.
	Evicted int `json:"evicted"`
}

// store keeps the most recent records, bounded in number and in body bytes.
type store struct {
	maxRecords int
	maxBytes   int

	mu      sync.Mutex
	seq     int64
	records []*Record
	bytes   int
	evicted int
	ids     map[string]*idState
}

// idState counts the attempts of one id for as long as a record of it is kept.
type idState struct{ attempts, kept int }

func newStore(maxRecords, maxBytes int) *store {
	return &store{maxRecords: maxRecords, maxBytes: maxBytes, ids: map[string]*idState{}}
}

// add numbers the record, stores it and returns its attempt. The caller must not
// touch the record afterwards.
func (s *store) add(r *Record) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seq++
	r.Seq, r.Attempt = s.seq, 1
	if r.ID != "" {
		state := s.ids[r.ID]
		if state == nil {
			state = &idState{}
			s.ids[r.ID] = state
		}
		state.attempts++
		state.kept++
		r.Attempt = state.attempts
	}
	s.records = append(s.records, r)
	s.bytes += len(r.Body)
	for len(s.records) > 1 && (len(s.records) > s.maxRecords || s.bytes > s.maxBytes) {
		s.forget(s.records[0])
		s.records[0] = nil
		s.records = s.records[1:]
		s.evicted++
	}
	return r.Attempt
}

// forget updates the counters for a record that leaves the store.
func (s *store) forget(r *Record) {
	s.bytes -= len(r.Body)
	if state := s.ids[r.ID]; state != nil {
		if state.kept--; state.kept == 0 {
			delete(s.ids, r.ID)
		}
	}
}

func (s *store) finish(r *Record) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r.Finished = true
}

func (s *store) disconnect(r *Record, at time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r.ClientDisconnectedAt = &at
}

// list returns copies of the records with the given id, or of all records.
func (s *store) list(id string) RecordList {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := RecordList{Requests: []Record{}, Evicted: s.evicted}
	for _, r := range s.records {
		if id == "" || r.ID == id {
			out.Requests = append(out.Requests, *r)
		}
	}
	return out
}

// reset forgets the records with the given id, or everything.
func (s *store) reset(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if id == "" {
		s.records, s.bytes, s.evicted = nil, 0, 0
		clear(s.ids)
		return
	}
	var kept []*Record
	for _, r := range s.records {
		if r.ID == id {
			s.forget(r)
		} else {
			kept = append(kept, r)
		}
	}
	s.records = kept
}
