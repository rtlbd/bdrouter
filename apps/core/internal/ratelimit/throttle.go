package ratelimit

import (
	"context"
	"fmt"
	"log/slog"
	"net/netip"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/clientip"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/crypto"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/valkey"
)

// Attempt is what is being tried.
type Attempt string

// The attempts. Each has numbers of its own.
const (
	Login        Attempt = "login"
	SecondFactor Attempt = "second_factor" // also a password or code that is asked for again
	Registration Attempt = "registration"
	EmailRequest Attempt = "email_request" // resend and forgot
	EmailToken   Attempt = "email_token"   // verify and reset
)

// pace is how many attempts are free and how long the wait after a later one can become.
type pace struct {
	free    int64
	longest time.Duration
}

// keep is how long an unused count lives. It outlasts every wait.
func (p pace) keep() time.Duration { return max(2*p.longest, time.Hour) }

// countRule is the pace of one counter. The count of an address goes down by one after each lapse, so that a
// busy address, which never rests for as long as keep, gets the same number of free attempts in that time.
// The count of a subject does not: lapse is 0.
type countRule struct {
	pace
	lapse time.Duration
}

// returns is how often an account gives an attempt back to its address: see Passed.
var returns = countRule{pace: pace{20, time.Minute}}

// paces are the numbers of docs/SECURITY.md, section 4.1: working defaults. An attempt without
// free ones for a subject is counted by the address only.
var paces = map[Attempt]struct{ subject, network pace }{
	Login:        {pace{5, time.Minute}, pace{50, 15 * time.Minute}},
	SecondFactor: {pace{5, time.Hour}, pace{50, 15 * time.Minute}},
	Registration: {pace{3, 15 * time.Minute}, pace{20, 15 * time.Minute}},
	EmailRequest: {pace{3, 15 * time.Minute}, pace{20, 15 * time.Minute}},
	EmailToken:   {pace{}, pace{20, 15 * time.Minute}},
}

// firstWait follows the last free attempt. Each further wait is twice as long.
const firstWait = time.Second

// localSubjects bounds the memory of the counters in the process.
const localSubjects = 65536

// Throttle slows down guessing: each further attempt on a subject waits longer, up to a maximum. A
// stranger can only delay a login, and by a minute at most. Whoever is asked for a second factor
// knew the password, so the waits there are long.
type Throttle struct {
	hasher  crypto.Hasher
	surface string
	server  server

	mu    sync.Mutex // while Valkey is away
	local *table[string, attempts]
}

// attempts is the count of one subject or network in the process.
type attempts struct {
	count int64
	last  time.Time
	next  time.Time // the first moment at which another attempt is allowed
	since time.Time // the count has gone down for the time before this
}

// NewThrottle returns the throttle of a surface, "customer" or "staff". The hasher must be made for
// crypto.ForThrottles: subjects are email addresses, and Valkey must not hold them.
func NewThrottle(client valkey.Client, hasher crypto.Hasher, surface string, log *slog.Logger, registry prometheus.Registerer) *Throttle {
	alerts := prometheus.NewCounterVec(prometheus.CounterOpts{
		Name:        "bdrouter_throttle_alerts_total",
		Help:        "Events of the login throttle that staff must look at.",
		ConstLabels: prometheus.Labels{"surface": surface}, // serve has one throttle for each surface
	}, []string{"event"})
	registry.MustRegister(alerts)
	return &Throttle{
		hasher: hasher, surface: surface, local: newTable[string, attempts](localSubjects),
		server: server{client: client, area: surface + " throttle", log: log, alerts: alerts},
	}
}

// take looks at every counter first and changes them only when none of them asks for a wait. A
// time that is further ahead than the longest wait comes from a clock that was set back.
//
// KEYS: the counters. ARGV: the first wait, then for each counter the free attempts, the longest
// wait, the lifetime and the lapse. Times are in milliseconds.
var take = valkey.NewScript(`
local t = redis.call('TIME')
local now = t[1] * 1000 + math.floor(t[2] / 1000)
local wait = 0
local counts, since = {}, {}
for i, key in ipairs(KEYS) do
  local state = redis.call('HMGET', key, 'count', 'next', 'since')
  local left = (tonumber(state[2]) or 0) - now
  if left <= tonumber(ARGV[i * 4 - 1]) then wait = math.max(wait, left) end
  local count, lapse = tonumber(state[1]) or 0, tonumber(ARGV[i * 4 + 1])
  if lapse > 0 then
    since[i] = tonumber(state[3]) or now
    local lapsed = math.max(0, math.floor((now - since[i]) / lapse))
    if lapsed < count then
      count, since[i] = count - lapsed, since[i] + lapsed * lapse
    else
      count, since[i] = 0, now
    end
  end
  counts[i] = count + 1
end
if wait > 0 then return {wait} end
for i, key in ipairs(KEYS) do
  local later = counts[i] - ARGV[i * 4 - 2]
  local next = now
  if later >= 0 then next = now + math.min(ARGV[1] * 2 ^ later, ARGV[i * 4 - 1]) end
  redis.call('HSET', key, 'count', string.format('%.0f', counts[i]), 'next', string.format('%.0f', next))
  if since[i] then redis.call('HSET', key, 'since', string.format('%.0f', since[i])) end
  redis.call('PEXPIRE', key, ARGV[i * 4])
end
return {0}`)

var forget = valkey.NewScript(`return {redis.call('DEL', KEYS[1])}`)

// giveBack takes one from each counter and ends its wait. A counter that has ended stays away.
var giveBack = valkey.NewScript(`
for _, key in ipairs(KEYS) do
  local count = tonumber(redis.call('HMGET', key, 'count')[1]) or 0
  if count > 0 then redis.call('HSET', key, 'count', string.format('%.0f', count - 1), 'next', '0') end
end
return {0}`)

// Take counts an attempt before it is checked, for the subject and for clientip.Networks, and returns how
// long to wait, or 0. The subject is a normalised email address or the id of an account, or "" for
// none. An unknown subject is treated like a known one. The answer to a wait is problem.Throttled.
// An attempt that has to wait is not counted. The absence of Valkey is no error.
func (t *Throttle) Take(ctx context.Context, a Attempt, subject string, ip netip.Addr) (time.Duration, error) {
	numbers, known := paces[a]
	if !known {
		return 0, fmt.Errorf("throttle: unknown attempt %q", a)
	}
	var keys []string
	var rules []countRule
	if subject != "" && numbers.subject.free > 0 {
		keys, rules = append(keys, t.subjectKey(a, subject)), append(rules, countRule{pace: numbers.subject})
	}
	for i, key := range t.networkKeys(a, ip) {
		p := numbers.network
		if i > 0 {
			p.free *= clientip.WideShare
		}
		keys, rules = append(keys, key), append(rules, countRule{pace: p, lapse: p.keep() / time.Duration(p.free)})
	}
	return t.count(ctx, keys, rules), nil
}

func (t *Throttle) networkKeys(a Attempt, ip netip.Addr) (keys []string) {
	for _, network := range clientip.Networks(ip) {
		keys = append(keys, t.key(a, "network", network.String()))
	}
	return keys
}

// count adds one to every counter, or returns how long to wait.
func (t *Throttle) count(ctx context.Context, keys []string, rules []countRule) time.Duration {
	args := []any{firstWait.Milliseconds()}
	for _, r := range rules {
		args = append(args, r.free, r.longest.Milliseconds(), r.keep().Milliseconds(), r.lapse.Milliseconds())
	}
	if answer, err := t.server.run(ctx, take, 1, keys, args...); err == nil {
		return time.Duration(answer[0]) * time.Millisecond
	}
	return t.takeLocal(keys, rules)
}

// takeLocal does the same in the process, with half of the free attempts.
func (t *Throttle) takeLocal(keys []string, rules []countRule) time.Duration {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := time.Now()
	var wait time.Duration
	for _, key := range keys {
		if state := t.local.peek(key); state != nil {
			wait = max(wait, state.next.Sub(now))
		}
	}
	if wait > 0 {
		return wait
	}
	for i, key := range keys {
		state, rule := t.local.touch(key), rules[i]
		if now.Sub(state.last) > rule.keep() {
			*state = attempts{}
		}
		if rule.lapse > 0 {
			lapsed := int64(now.Sub(state.since) / rule.lapse)
			if lapsed < state.count {
				state.count, state.since = state.count-lapsed, state.since.Add(time.Duration(lapsed)*rule.lapse)
			} else {
				state.count, state.since = 0, now
			}
		}
		state.count, state.last, state.next = state.count+1, now, now
		if later := state.count - half(rule.free); later >= 0 {
			state.next = now.Add(rule.wait(later))
		}
	}
	return 0
}

// wait returns the time after an attempt, by the number of attempts since the last free one.
func (p pace) wait(later int64) time.Duration {
	if later > 30 { // more doublings than any wait has
		return p.longest
	}
	return min(firstWait<<later, p.longest)
}

// Passed gives an attempt back to the address after Take let it pass and it was right. Many people can
// share an address, and those who know their password must not use up its attempts. The account is that of
// the user: whoever logs in again and again gives nothing more back, so that the address limits this too.
// It ends the wait after this attempt only, so no more than one guess follows each wait, as before.
func (t *Throttle) Passed(ctx context.Context, a Attempt, account string, ip netip.Addr) {
	if t.count(ctx, []string{t.key(a, "returned", account)}, []countRule{returns}) > 0 {
		return
	}
	keys := t.networkKeys(a, ip)
	_, _ = t.server.run(ctx, giveBack, 1, keys)
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, key := range keys {
		if state := t.local.peek(key); state != nil && state.count > 0 {
			state.count, state.next = state.count-1, time.Time{}
		}
	}
}

// Succeeded forgets the attempts of a subject. Those of the address stay. A count in Valkey that
// cannot be removed ends by itself.
func (t *Throttle) Succeeded(ctx context.Context, a Attempt, subject string) {
	key := t.subjectKey(a, subject)
	_, _ = t.server.run(ctx, forget, 1, []string{key})
	t.mu.Lock()
	defer t.mu.Unlock()
	t.local.remove(key)
}

func (t *Throttle) subjectKey(a Attempt, subject string) string { return t.key(a, "subject", subject) }

// key holds a hash and not the subject, because Valkey must not know who tries to log in.
func (t *Throttle) key(a Attempt, kind, value string) string {
	return "bdr:throttle:" + t.surface + ":" + string(a) + ":" + kind + ":" + t.hasher.Text(value)
}

// half is what the process allows without Valkey, where every process counts for itself.
func half(limit int64) int64 { return max(1, limit/2) }
