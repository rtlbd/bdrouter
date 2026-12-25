// Package ratelimit limits how often and how much callers may ask (docs/SECURITY.md, sections 4.1
// and 6.7). The counters are in Valkey. When it is away, a counter in the process takes over that
// allows less. No limit protects money: the hold in PostgreSQL does.
package ratelimit

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/valkey"
)

// Caps are the limits of one key or one organization. nil means that it has none of its own: a key
// is then limited by its organization only, and an organization by the defaults of the platform.
type Caps struct {
	Requests   *int64 // per minute
	Tokens     *int64 // per minute, counted by the estimate before dispatch
	Concurrent *int64 // organizations only
}

// Caller is whom a request of the Inference API counts for.
type Caller struct {
	KeyID, OrgID uuid.UUID
	Key, Org     Caps
}

// Window is the state of one limit after a decision. The one closer to exhaustion is reported when
// the key and the organization both have a limit.
type Window struct {
	Limit, Remaining int64
	Reset            time.Duration // until the window begins anew
}

// Decision is the answer to one question. Requests and Tokens are set where they were counted.
type Decision struct {
	Refused    Refusal // empty when the request may go on
	RetryAfter time.Duration
	Requests   *Window
	Tokens     *Window
}

// Refusal says which kind of limit was reached.
type Refusal string

// The refusals and the codes of their answers.
const (
	ByRequests    Refusal = "requests"    // rate_limit_exceeded
	ByTokens      Refusal = "tokens"      // rate_limit_exceeded
	ByConcurrency Refusal = "concurrency" // concurrency_limit_exceeded
)

// SetHeaders writes the x-ratelimit headers that the decision knows.
func (d Decision) SetHeaders(h http.Header) {
	for kind, w := range map[string]*Window{"Requests": d.Requests, "Tokens": d.Tokens} {
		if w != nil {
			h.Set("X-Ratelimit-Limit-"+kind, strconv.FormatInt(w.Limit, 10))
			h.Set("X-Ratelimit-Remaining-"+kind, strconv.FormatInt(w.Remaining, 10))
			h.Set("X-Ratelimit-Reset-"+kind, strconv.FormatInt(Seconds(w.Reset), 10)+"s")
		}
	}
}

// Seconds rounds a wait up, so that nobody comes back too early.
func Seconds(d time.Duration) int64 { return int64((d + time.Second - 1) / time.Second) }

const (
	minute = time.Minute // the length of a window

	// A slot ends by itself after this time without a sign of life from its request, so a process
	// that crashed keeps none. Two renewals in a row may fail.
	leaseLife    = time.Minute
	leaseRenewal = 20 * time.Second

	// slotWait is what a refused request is told. Nobody knows when a running one ends.
	slotWait = 5 * time.Second
)

// Limiter decides about requests of the Inference API.
type Limiter struct {
	defaults config.Limits
	server   server
	refused  *prometheus.CounterVec

	leaseLife, leaseRenewal time.Duration // set by tests

	mu    sync.Mutex // while Valkey is away
	local *table[uuid.UUID, usage]
}

// usage is what one key or organization has used in this process.
type usage struct {
	requests, tokens window
	running          int64
}

// window is a count that begins anew a minute after its first event.
type window struct {
	count int64
	end   time.Time
}

func (w *window) begin(now time.Time) {
	if !w.end.After(now) {
		*w = window{end: now.Add(minute)}
	}
}

// NewLimiter returns the limiter of an edge process.
func NewLimiter(client valkey.Client, defaults config.Limits, log *slog.Logger, registry prometheus.Registerer) *Limiter {
	alerts := prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "bdrouter_ratelimit_alerts_total",
		Help: "Events of the rate limiter that staff must look at.",
	}, []string{"event"})
	degraded := prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "bdrouter_ratelimit_degraded",
		Help: "1 while the limits are kept in the process because Valkey is away.",
	})
	refused := prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "bdrouter_ratelimit_refused_total",
		Help: "Requests that a limit refused.",
	}, []string{"limit"})
	registry.MustRegister(alerts, degraded, refused)
	return &Limiter{
		defaults: defaults, refused: refused, leaseLife: leaseLife, leaseRenewal: leaseRenewal,
		server: server{client: client, area: "ratelimit", log: log, alerts: alerts, gauge: degraded},
		local:  newTable[uuid.UUID, usage](localSubjects),
	}
}

// AddressRefused counts a refusal of PreAuth, which has no metrics of its own.
func (l *Limiter) AddressRefused() { l.refused.WithLabelValues("address").Inc() }

// rule is a limit that applies to a request.
type rule struct {
	kind  string // "org" or "key"
	id    uuid.UUID
	limit int64
}

// rules returns the limit of the organization and that of the key, if it has one.
func rules(c Caller, org *int64, otherwise int64, key *int64) []rule {
	limits := []rule{{"org", c.OrgID, otherwise}}
	if org != nil {
		limits[0].limit = *org
	}
	if key != nil {
		limits = append(limits, rule{"key", c.KeyID, *key})
	}
	return limits
}

func halved(limits []rule) []rule {
	less := make([]rule, len(limits))
	for i, r := range limits {
		less[i] = rule{r.kind, r.id, half(r.limit)}
	}
	return less
}

// reading is what a counter said, after the request was counted or without it when it was refused.
type reading struct {
	count int64
	left  time.Duration
}

// report describes the limit that is closer to exhaustion.
func report(limits []rule, readings []reading) *Window {
	var closest *Window
	for i, r := range readings {
		w := Window{Limit: limits[i].limit, Remaining: max(0, limits[i].limit-r.count), Reset: r.left}
		if closest == nil || w.Remaining < closest.Remaining {
			closest = &w
		}
	}
	return closest
}

// wait returns when every limit that has no room for the amount begins anew.
func wait(limits []rule, readings []reading, amount int64) (longest time.Duration) {
	for i, r := range readings {
		if r.count+amount > limits[i].limit {
			longest = max(longest, r.left)
		}
	}
	return longest
}

// counting is the common part of the scripts below. The first KEYS are counters, and ARGV begins with
// the length of a window in milliseconds, the amount, and the limit of each counter. The answer of
// both scripts is the refusal as a number, then the count and the rest of the window of each counter.
const counting = `
local function look(counters)
  local full, state = false, {}
  for i = 1, counters do
    local count, left = tonumber(redis.call('GET', KEYS[i]) or 0), redis.call('PTTL', KEYS[i])
    local new = left < 0
    if new then count, left = 0, tonumber(ARGV[1]) end
    if count + ARGV[2] > tonumber(ARGV[2 + i]) then full = true end
    state[i] = {count = count, left = left, new = new}
  end
  return full, state
end
local function add(state)
  for i, s in ipairs(state) do
    if s.new then redis.call('SET', KEYS[i], ARGV[2], 'PX', ARGV[1]) else redis.call('INCRBY', KEYS[i], ARGV[2]) end
    s.count = s.count + ARGV[2]
  end
end
local function answer(refused, state)
  local list = {refused}
  for _, s in ipairs(state) do
    list[#list + 1] = s.count
    list[#list + 1] = s.left
  end
  return list
end`

const (
	refusedByCount = 1
	refusedBySlots = 2
)

var countTokens = valkey.NewScript(counting + `
local full, state = look(#KEYS)
if full then return answer(1, state) end
add(state)
return answer(0, state)`)

// admit has the slots of the organization as its last key, a set of leases by the time of their end,
// and three more arguments: the number of slots, the lifetime of a lease and its id. An end that is
// further ahead than any lease can have comes from a clock that was set back. Without the second
// removal such a slot of a crashed process stays taken until the clock is there again. A request that
// still runs takes its slot again with its next renewal.
var admit = valkey.NewScript(counting + `
local slots, a = KEYS[#KEYS], #KEYS + 1
local t = redis.call('TIME')
local now = t[1] * 1000 + math.floor(t[2] / 1000)
redis.call('ZREMRANGEBYSCORE', slots, '-inf', string.format('%.0f', now))
redis.call('ZREMRANGEBYSCORE', slots, string.format('(%.0f', now + 2 * ARGV[a + 2]), '+inf')
local full, state = look(#KEYS - 1)
if full then return answer(1, state) end
if redis.call('ZCARD', slots) >= tonumber(ARGV[a + 1]) then return answer(2, state) end
add(state)
redis.call('ZADD', slots, string.format('%.0f', now + ARGV[a + 2]), ARGV[a + 3])
redis.call('PEXPIRE', slots, ARGV[a + 2])
return answer(0, state)`)

// renew also takes a slot again that ended during an outage: its request is still running.
var renew = valkey.NewScript(`
local t = redis.call('TIME')
local ends = t[1] * 1000 + math.floor(t[2] / 1000) + ARGV[2]
redis.call('ZADD', KEYS[1], string.format('%.0f', ends), ARGV[1])
return {redis.call('PEXPIRE', KEYS[1], ARGV[2])}`)

var leave = valkey.NewScript(`return {redis.call('ZREM', KEYS[1], ARGV[1])}`)

// ask runs one of the counting scripts and reads its answer.
func (l *Limiter) ask(ctx context.Context, script *valkey.Script, kind string, limits []rule, amount int64, slots []string, more ...any) (int64, []reading, error) {
	keys, args := make([]string, 0, len(limits)+1), []any{minute.Milliseconds(), amount}
	for _, r := range limits {
		keys, args = append(keys, "bdr:"+kind+":"+r.kind+":"+r.id.String()), append(args, r.limit)
	}
	answer, err := l.server.run(ctx, script, 1+2*len(limits), append(keys, slots...), append(args, more...)...)
	if err != nil {
		return 0, nil, err
	}
	readings := make([]reading, len(limits))
	for i := range readings {
		readings[i] = reading{answer[1+2*i], time.Duration(answer[2+2*i]) * time.Millisecond}
	}
	return answer[0], readings, nil
}

// Admit counts a request and takes a slot, for the key and the organization together or not at
// all. Call it after authentication and before the body is read. The lease is not nil exactly when
// the request may go on; the caller releases it when the request has ended, also after a panic
// and after the customer has gone, because the call to the gateway goes on until then.
func (l *Limiter) Admit(ctx context.Context, c Caller) (*Lease, Decision) {
	limits := rules(c, c.Org.Requests, l.defaults.OrgRequestsPerMinute, c.Key.Requests)
	concurrent := l.defaults.OrgConcurrentRequests
	if c.Org.Concurrent != nil {
		concurrent = *c.Org.Concurrent
	}
	slots, id := "bdr:lease:org:"+c.OrgID.String(), ids.New().String()

	var lease *Lease
	refused, readings, err := l.ask(ctx, admit, "rpm", limits, 1, []string{slots}, concurrent, l.leaseLife.Milliseconds(), id)
	switch {
	case err != nil:
		limits = halved(limits)
		refused, readings, lease = l.admitLocal(c.OrgID, limits, half(concurrent))
		if !errors.Is(err, errPaused) { // the answer may be lost and the slot taken
			lease = l.alsoGiveBack(lease, slots, id)
		}
	case refused == 0:
		lease = l.keep(ctx, slots, id)
	}

	d := Decision{Requests: report(limits, readings)}
	switch refused {
	case refusedByCount:
		d.Refused, d.RetryAfter = ByRequests, wait(limits, readings, 1)
	case refusedBySlots:
		d.Refused, d.RetryAfter = ByConcurrency, slotWait
	}
	l.count(d)
	return lease, d
}

// Tokens counts the estimate of a request after it was parsed: input plus the output cap. A refused
// one is not counted.
func (l *Limiter) Tokens(ctx context.Context, c Caller, estimate int64) Decision {
	limits := rules(c, c.Org.Tokens, l.defaults.OrgTokensPerMinute, c.Key.Tokens)
	refused, readings, err := l.ask(ctx, countTokens, "tpm", limits, estimate, nil)
	if err != nil {
		limits = halved(limits)
		l.mu.Lock()
		windows := make([]*window, len(limits))
		for i, r := range limits {
			windows[i] = &l.local.touch(r.id).tokens
		}
		refused, readings = countLocal(limits, windows, estimate, true)
		l.mu.Unlock()
	}
	d := Decision{Tokens: report(limits, readings)}
	if refused != 0 {
		d.Refused, d.RetryAfter = ByTokens, wait(limits, readings, estimate)
	}
	l.count(d)
	return d
}

func (l *Limiter) count(d Decision) {
	if d.Refused != "" {
		l.refused.WithLabelValues(string(d.Refused)).Inc()
	}
}

func (l *Limiter) admitLocal(org uuid.UUID, limits []rule, concurrent int64) (int64, []reading, *Lease) {
	l.mu.Lock()
	defer l.mu.Unlock()
	windows := make([]*window, len(limits))
	for i, r := range limits {
		windows[i] = &l.local.touch(r.id).requests
	}
	// The lease keeps the entry itself: the table may forget it while the request runs.
	entry := l.local.touch(org)
	free := entry.running < concurrent
	refused, readings := countLocal(limits, windows, 1, free)
	if refused == 0 && !free {
		refused = refusedBySlots
	}
	if refused != 0 {
		return refused, readings, nil
	}
	entry.running++
	return 0, readings, &Lease{release: sync.OnceFunc(func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		entry.running--
	})}
}

// countLocal does in the process what the scripts do. It adds the amount to all windows or to none,
// and never without mayAdd.
func countLocal(limits []rule, windows []*window, amount int64, mayAdd bool) (refused int64, readings []reading) {
	now := time.Now()
	for i, w := range windows {
		w.begin(now)
		if w.count+amount > limits[i].limit {
			refused = refusedByCount
		}
	}
	for _, w := range windows {
		if refused == 0 && mayAdd {
			w.count += amount
		}
		readings = append(readings, reading{w.count, w.end.Sub(now)})
	}
	return refused, readings
}

// Lease is a slot of the concurrency limit. It renews itself until it is released.
type Lease struct{ release func() }

// Release gives the slot back. Further calls do nothing.
func (l *Lease) Release() {
	if l != nil && l.release != nil {
		l.release()
	}
}

// keep renews a lease in Valkey until it is released.
func (l *Limiter) keep(ctx context.Context, slots, id string) *Lease {
	ctx = context.WithoutCancel(ctx)
	over, ended := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(ended)
		tick := time.NewTicker(l.leaseRenewal)
		defer tick.Stop()
		for {
			select {
			case <-over:
				return
			case <-tick.C:
				_, _ = l.server.run(ctx, renew, 1, []string{slots}, id, l.leaseLife.Milliseconds())
			}
		}
	}()
	return &Lease{release: sync.OnceFunc(func() {
		close(over)
		<-ended
		l.giveBack(slots, id)
	})}
}

// alsoGiveBack makes the end of a lease of the process the end of one in Valkey, or ends that one now
// when the process has given none.
func (l *Limiter) alsoGiveBack(lease *Lease, slots, id string) *Lease {
	if lease == nil {
		go l.giveBack(slots, id) // the refused request does not wait for it
		return nil
	}
	return &Lease{release: sync.OnceFunc(func() {
		lease.release()
		l.giveBack(slots, id)
	})}
}

// giveBack takes a slot out of Valkey. When Valkey is away for a moment, it tries again until the
// lease has ended by itself.
func (l *Limiter) giveBack(slots, id string) {
	give := func() bool {
		_, err := l.server.run(context.Background(), leave, 1, []string{slots}, id)
		return err == nil
	}
	if give() {
		return
	}
	go func() {
		for end := time.Now().Add(l.leaseLife); time.Now().Before(end); {
			time.Sleep(pause)
			if give() {
				return
			}
		}
	}()
}
