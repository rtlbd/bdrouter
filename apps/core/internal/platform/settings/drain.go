package settings

import (
	"context"
	"fmt"
	"time"
)

const (
	drainMaxAge  = time.Second // how long the answer of Draining is good
	drainTimeout = time.Second // of the read
)

// Draining reports whether drain mode is on, as it was at most a second ago. It only serves to refuse
// a request before it costs anything: billing.Reserve reads the setting itself. So when the table
// cannot be read, the last answer stays, and that is false at first. One caller at a time reads; the
// others get the last answer meanwhile.
func (s *Settings) Draining(ctx context.Context) bool {
	now := time.Now()
	s.mu.Lock()
	last := s.draining
	if !s.drainAskedAt.IsZero() && now.Sub(s.drainAskedAt) < drainMaxAge {
		s.mu.Unlock()
		return last
	}
	s.drainAskedAt = now
	s.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), drainTimeout) // the answer is for the next callers too
	defer cancel()
	draining, err := DrainingNow(ctx, s.pool)
	if err != nil {
		return last
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.drainAskedAt.Equal(now) { // a slow reader must not replace a newer answer
		s.draining = draining
	}
	return draining
}

// DrainingNow reads whether drain mode is on, for a decision after which nobody looks at the setting again.
func DrainingNow(ctx context.Context, db Querier) (draining bool, err error) {
	if err := db.QueryRow(ctx, "SELECT value::boolean FROM system_settings WHERE key = 'inference_drain'").Scan(&draining); err != nil {
		return false, fmt.Errorf("read whether drain mode is on: %w", err)
	}
	return draining, nil
}

// SpendAlarm returns the cost of one provider in one hour above which staff are told, in micro-units
// of USD.
func SpendAlarm(ctx context.Context, db Querier) (int64, error) {
	var level int64
	if err := db.QueryRow(ctx, "SELECT value::bigint FROM system_settings WHERE key = 'provider_spend_alarm_usd_micros'").Scan(&level); err != nil {
		return 0, fmt.Errorf("read the level of the spend alarm: %w", err)
	}
	return level, nil
}
