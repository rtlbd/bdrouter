package ratelimit

import (
	"crypto/sha256"
	"net/netip"
	"sync"
	"time"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/clientip"
)

// PreAuth stops the requests of an address that sends too many without a valid key. It lives in the
// process and does no input or output. What a valid key does is limited by that key.
//
// Many customers can share an address: an office, a mobile network, a cloud. So that one of them
// cannot shut the others out with wrong keys, a key that this process has accepted before passes
// whatever its address does. Nobody can guess such a key, so the exception helps no guess.
type PreAuth struct {
	perMinute int64

	mu       sync.Mutex
	failures *table[netip.Prefix, window]
	accepted *table[[sha256.Size]byte, struct{}] // hashes of keys
}

// NewPreAuth returns a limiter with a bounded memory. When it is full, it forgets the address that
// failed the longest ago: new addresses never share a count, or a flood from many would shut out
// everybody else.
func NewPreAuth(perMinute int64) *PreAuth {
	return &PreAuth{
		perMinute: perMinute, failures: newTable[netip.Prefix, window](localSubjects),
		accepted: newTable[[sha256.Size]byte, struct{}](localSubjects),
	}
}

// Allow refuses an address of which one of clientip.Networks has reached its limit of failures,
// unless the presented key was accepted before. It counts nothing.
func (p *PreAuth) Allow(ip netip.Addr, key string) Decision {
	d := p.look(ip)
	if d.Refused != "" && p.knows(key) {
		return Decision{}
	}
	return d
}

func (p *PreAuth) look(ip netip.Addr) (d Decision) {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	for i, network := range clientip.Networks(ip) {
		limit := p.perMinute
		if i > 0 {
			limit *= clientip.WideShare
		}
		if w := p.failures.peek(network); w != nil && w.end.After(now) && w.count >= limit {
			d.Refused, d.RetryAfter = ByRequests, max(d.RetryAfter, w.end.Sub(now))
		}
	}
	return d
}

func (p *PreAuth) knows(key string) bool {
	hash := sha256.Sum256([]byte(key))
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.accepted.peek(hash) != nil
}

// Passed remembers a key that apikeys.Gate has accepted.
func (p *PreAuth) Passed(key string) {
	hash := sha256.Sum256([]byte(key))
	p.mu.Lock()
	defer p.mu.Unlock()
	p.accepted.touch(hash)
}

// Failed counts a request without a valid key, and forgets the key if it was accepted before: call
// it when apikeys.Gate answers ErrInvalid.
func (p *PreAuth) Failed(ip netip.Addr, key string) {
	hash := sha256.Sum256([]byte(key))
	p.mu.Lock()
	defer p.mu.Unlock()
	p.accepted.remove(hash)
	now := time.Now()
	for _, network := range clientip.Networks(ip) {
		w := p.failures.touch(network)
		w.begin(now)
		w.count++
	}
}
