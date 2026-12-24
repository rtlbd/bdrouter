package apikeys

import (
	"context"
	"crypto/hmac"
	"encoding/binary"
	"encoding/json"
	"time"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/valkey"
)

const (
	// sealVersion is part of the seal. An entry of another version counts as a miss.
	sealVersion = 1

	// maxRefusalAge is how long an entry is believed that refuses for the state of the organization or
	// its wallet. A customer who has just paid must not wait for long, and one who asks all the time
	// costs one read of PostgreSQL in this time.
	maxRefusalAge = 2 * time.Second

	// clockSkew is how far in the future an issue time may be: the edge processes have clocks of their own.
	clockSkew = 5 * time.Second

	// cachePause is how long Core goes on without Valkey after a failure, so that an outage does not
	// cost every request the timeout of a command.
	cachePause = time.Second
)

func cacheKey(prefix string) string { return "bdr:auth:" + prefix }

// sealed is an entry in Valkey, which is not trusted (docs/SECURITY.md, section 4.3).
type sealed struct {
	Version  int    `json:"v"`
	IssuedAt int64  `json:"issued_at"` // Unix microseconds
	Payload  string `json:"payload"`   // an entry in JSON
	MAC      []byte `json:"mac"`
}

// sum is the authentication code of a sealed entry of a key prefix.
func (g *Gate) sum(prefix string, s sealed) []byte {
	var text []byte
	for _, part := range [][]byte{
		binary.BigEndian.AppendUint64(nil, uint64(s.Version)), //nolint:gosec // the bits identify the number, negative ones too
		[]byte(prefix),
		binary.BigEndian.AppendUint64(nil, uint64(s.IssuedAt)), //nolint:gosec // the same
		[]byte(s.Payload),
	} {
		// With the lengths nothing can move from one part to the next.
		text = append(binary.BigEndian.AppendUint64(text, uint64(len(part))), part...)
	}
	return g.seal.Hash(string(text))
}

func (g *Gate) sealEntry(prefix string, e entry, issued time.Time) (string, error) {
	payload, err := json.Marshal(e)
	if err != nil {
		return "", err
	}
	s := sealed{Version: sealVersion, IssuedAt: issued.UnixMicro(), Payload: string(payload)}
	s.MAC = g.sum(prefix, s)
	text, err := json.Marshal(s)
	return string(text), err
}

// maxAge returns how long an entry is believed.
func (e entry) maxAge() time.Duration {
	if e.account() != nil {
		return maxRefusalAge
	}
	return MaxCacheAge
}

// openEntry returns the entry of a text from Valkey if it can be believed. forged says that Core did
// not write the text for this prefix.
func (g *Gate) openEntry(prefix, text string, now time.Time) (e entry, ok, forged bool) {
	var s sealed
	if err := json.Unmarshal([]byte(text), &s); err != nil || !hmac.Equal(s.MAC, g.sum(prefix, s)) {
		return entry{}, false, true
	}
	age := now.Sub(time.UnixMicro(s.IssuedAt))
	if s.Version != sealVersion || age < -clockSkew || json.Unmarshal([]byte(s.Payload), &e) != nil || age > e.maxAge() {
		return entry{}, false, false
	}
	return e, true, false
}

func (g *Gate) fromCache(ctx context.Context, prefix string) (entry, bool) {
	if g.paused() {
		g.lookups.WithLabelValues("unavailable").Inc()
		return entry{}, false
	}
	command, cancel := context.WithTimeout(ctx, valkey.Timeout)
	defer cancel()
	text, err := g.client.Do(command, g.client.B().Get().Key(cacheKey(prefix)).Build()).ToString()
	switch {
	case valkey.IsMissing(err):
		g.lookups.WithLabelValues("miss").Inc()
		return entry{}, false
	case err != nil:
		g.unavailable(ctx, err)
		g.lookups.WithLabelValues("unavailable").Inc()
		return entry{}, false
	}
	e, ok, forged := g.openEntry(prefix, text, time.Now())
	if forged {
		g.alert("cache_forged", "key_prefix", prefix)
	}
	// A hash of the previous pepper is renewed with the row in hand.
	if !ok || e.PepperVersion != g.peppers.Version {
		g.lookups.WithLabelValues("rejected").Inc()
		return entry{}, false
	}
	g.lookups.WithLabelValues("hit").Inc()
	return e, true
}

// toCache stores an entry for the rest of its age. Without success the next request reads PostgreSQL.
func (g *Gate) toCache(ctx context.Context, prefix string, e entry, issued time.Time) {
	left := e.maxAge() - time.Since(issued)
	if left < time.Millisecond || e.PepperVersion != g.peppers.Version || g.paused() {
		return
	}
	text, err := g.sealEntry(prefix, e, issued)
	if err != nil { // no value of an entry can cause it
		g.log.Error("seal an entry of the authentication cache", "error", err.Error())
		return
	}
	command, cancel := context.WithTimeout(ctx, valkey.Timeout)
	defer cancel()
	if err := g.client.Do(command, g.client.B().Set().Key(cacheKey(prefix)).Value(text).Px(left).Build()).Error(); err != nil {
		g.unavailable(ctx, err)
	}
}

func (g *Gate) paused() bool { return time.Now().UnixNano() < g.pause.Load() }

// unavailable notes that a command failed, unless the caller ended it.
func (g *Gate) unavailable(ctx context.Context, err error) {
	if ctx.Err() != nil {
		return
	}
	g.pause.Store(time.Now().Add(cachePause).UnixNano())
	g.alert("cache_unavailable", "error", err.Error())
}

func (g *Gate) alert(event string, args ...any) {
	g.alerts.WithLabelValues(event).Inc()
	g.log.Error("apikeys alert", append([]any{"event", event}, args...)...)
}
