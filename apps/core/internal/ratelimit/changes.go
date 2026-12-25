package ratelimit

import (
	"sync"
	"time"

	"github.com/google/uuid"
)

// Changes bounds how many changes a user makes in a minute. Each one waits for the end of the one audit
// log, so without a bound one user could make everybody else wait. It lives in the process, like PreAuth.
type Changes struct {
	perMinute int64

	mu    sync.Mutex
	users *table[uuid.UUID, window]
}

// NewChanges returns a limiter with a bounded memory.
func NewChanges(perMinute int64) *Changes {
	return &Changes{perMinute: perMinute, users: newTable[uuid.UUID, window](localSubjects)}
}

// Take counts a change, or returns how long to wait. A refused one is not counted.
func (c *Changes) Take(user uuid.UUID) time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	w := c.users.touch(user)
	w.begin(now)
	if w.count >= c.perMinute {
		return w.end.Sub(now)
	}
	w.count++
	return 0
}
