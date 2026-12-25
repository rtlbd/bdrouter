package ratelimit

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"
)

func TestChangesOfAUser(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, one, other := NewChanges(3), uuid.New(), uuid.New()
		for range 2 {
			for range 3 {
				if wait := c.Take(one); wait != 0 {
					t.Fatalf("a free change waits %s", wait)
				}
			}
			for range 2 {
				if wait := c.Take(one); wait != time.Minute {
					t.Errorf("wait %s", wait)
				}
			}
			if wait := c.Take(other); wait != 0 {
				t.Errorf("another user waits %s", wait)
			}
			time.Sleep(time.Minute)
		}
	})
}
