// Package settings reads the runtime configuration of the money path from the table
// system_settings (docs/DATABASE_SCHEMA.md, section 4.9).
package settings

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// maxAge is how long a changed setting may stay unnoticed. For the same time Core goes on
// with the values it knows when the table cannot be read.
const maxAge = 30 * time.Second

// Values are the settings at one moment. The database refuses values out of range.
type Values struct {
	ReservationSafetyBps int64         // safety margin on top of every hold
	PlatformOutputCap    int64         // upper bound of every output cap, in tokens
	MaxRequestDuration   time.Duration // longest call to the gateway
}

// Settings is a reader with a short memory. It may be used by several goroutines.
type Settings struct {
	pool *pgxpool.Pool

	mu     sync.Mutex
	known  Values
	readAt time.Time
}

// New returns a reader that has read nothing yet.
func New(pool *pgxpool.Pool) *Settings { return &Settings{pool: pool} }

// A missing key gives null, which does not fit the result: that is an error, not a default.
const query = `
SELECT max(value::bigint) FILTER (WHERE key = 'reservation_safety_bps'),
       max(value::bigint) FILTER (WHERE key = 'platform_output_cap'),
       max(value::bigint) FILTER (WHERE key = 'max_request_duration')
  FROM system_settings`

// Current returns the settings, at most maxAge old. An error means that they are not known:
// the caller then has to refuse, because a hold cannot be computed without them.
func (s *Settings) Current(ctx context.Context) (Values, error) {
	now := time.Now()
	s.mu.Lock()
	known, readAt := s.known, s.readAt
	s.mu.Unlock()
	if !readAt.IsZero() && now.Sub(readAt) < maxAge {
		return known, nil
	}

	var v Values
	var seconds int64
	if err := s.pool.QueryRow(ctx, query).Scan(&v.ReservationSafetyBps, &v.PlatformOutputCap, &seconds); err != nil {
		return Values{}, fmt.Errorf("read the settings: %w", err)
	}
	v.MaxRequestDuration = time.Duration(seconds) * time.Second

	s.mu.Lock()
	defer s.mu.Unlock()
	if now.After(s.readAt) { // a slow reader must not replace newer values
		s.known, s.readAt = v, now
	}
	return v, nil
}
