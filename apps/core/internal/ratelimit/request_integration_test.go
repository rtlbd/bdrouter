//go:build integration

package ratelimit

import "testing"

func TestRequestInValkey(t *testing.T) {
	c := open(t)
	l := newLimiter(c)
	requests(t, l, 1)
	if sum(l.server.alerts) != 0 || sum(l.server.gauge) != 0 {
		t.Error("the decisions were made in the process")
	}
	who := caller(Caps{}, Caps{})
	l.Request(t.Context(), who)
	if ttl := milliseconds(t, c, "bdr:rpm:org:"+who.OrgID.String()); ttl > 60_000 || ttl < 50_000 {
		t.Errorf("the count lives for %d ms", ttl)
	}
	if n, err := c.Do(t.Context(), c.B().Exists().Key("bdr:lease:org:"+who.OrgID.String()).Build()).AsInt64(); err != nil || n != 0 {
		t.Errorf("it took a slot: %d, %v", n, err)
	}
}
