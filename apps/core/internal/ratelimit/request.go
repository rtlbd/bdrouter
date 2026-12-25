package ratelimit

import "context"

// Request counts a request that costs nothing, such as a list of the models, against the limits of its
// key and organization. It takes no slot. Not built yet: it refuses.
func (l *Limiter) Request(context.Context, Caller) Decision {
	return Decision{Refused: ByRequests, RetryAfter: minute}
}
