package ratelimit

import "context"

// Request counts a request that costs nothing, such as a list of the models, against the same limits of
// its key and organization as Admit. It takes no slot, because nothing runs for it.
func (l *Limiter) Request(ctx context.Context, c Caller) Decision {
	limits := rules(c, c.Org.Requests, l.defaults.OrgRequestsPerMinute, c.Key.Requests)
	limits, refused, readings := l.add(ctx, "rpm", limits, 1, func(u *usage) *window { return &u.requests })
	d := Decision{Requests: report(limits, readings)}
	if refused {
		d.Refused, d.RetryAfter = ByRequests, wait(limits, readings, 1)
	}
	l.count(d)
	return d
}

// add counts an amount in the windows of one kind: in all of them, or in none when it is refused. It
// returns the limits that it asked. While Valkey is away these are half of the given ones, and the
// windows of this process count.
func (l *Limiter) add(ctx context.Context, kind string, limits []rule, amount int64, of func(*usage) *window) ([]rule, bool, []reading) {
	refused, readings, err := l.ask(ctx, countAmount, kind, limits, amount, nil)
	if err != nil {
		limits = halved(limits)
		l.mu.Lock()
		defer l.mu.Unlock()
		windows := make([]*window, len(limits))
		for i, r := range limits {
			windows[i] = of(l.local.touch(r.id))
		}
		refused, readings = countLocal(limits, windows, amount, true)
	}
	return limits, refused != 0, readings
}
