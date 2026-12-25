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
	FXMaxAge             time.Duration // of the exchange rate, counted from when it began
}

// ShortestRequestDuration is the smallest value that staff can give to MaxRequestDuration, a working
// default. It is above what the gateway needs to give up first (rule 8 of tests/bifrostlint).
const ShortestRequestDuration = 270 * time.Second

// Settings is a reader with a short memory. It may be used by several goroutines.
type Settings struct {
	pool *pgxpool.Pool

	mu     sync.Mutex
	known  Values
	readAt time.Time

	draining     bool // false until it was read once
	drainAskedAt time.Time
}

// New returns a reader that has read nothing yet.
func New(pool *pgxpool.Pool) *Settings { return &Settings{pool: pool} }

// A missing key gives null, which does not fit the result: that is an error, not a default.
const query = `
SELECT max(value::bigint) FILTER (WHERE key = 'reservation_safety_bps'),
       max(value::bigint) FILTER (WHERE key = 'platform_output_cap'),
       max(value::bigint) FILTER (WHERE key = 'max_request_duration'),
       max(value::bigint) FILTER (WHERE key = 'fx_max_age')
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
	var seconds, hours int64
	if err := s.pool.QueryRow(ctx, query).Scan(&v.ReservationSafetyBps, &v.PlatformOutputCap, &seconds, &hours); err != nil {
		return Values{}, fmt.Errorf("read the settings: %w", err)
	}
	v.MaxRequestDuration, v.FXMaxAge = time.Duration(seconds)*time.Second, time.Duration(hours)*time.Hour

	s.mu.Lock()
	defer s.mu.Unlock()
	if now.After(s.readAt) { // a slow reader must not replace newer values
		s.known, s.readAt = v, now
	}
	return v, nil
}
