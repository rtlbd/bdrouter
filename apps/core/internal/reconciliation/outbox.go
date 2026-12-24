package reconciliation

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/rtlbd/bdrouter/apps/core/internal/billing"
)

const (
	// eventBatch is how many events one transaction takes.
	eventBatch = 100
	// keepEvents is how long a processed event stays.
	keepEvents = 7 * 24 * time.Hour
	// stuckAfter is the age at which an event should have been processed long ago. The alert is
	// repeated after stuckRepeat.
	stuckAfter  = 15 * time.Minute
	stuckRepeat = time.Hour
)

// consumeOutbox processes the events that are due. Both topics are about a request that has
// just been closed, and they get the same treatment: its books are checked, and its API key is
// marked as used. Roll-ups and notices to customers are for the phases that build them.
//
// An event is processed at least once, and both steps may be repeated.
func (s *Service) consumeOutbox(ctx context.Context) {
	for ctx.Err() == nil {
		n, err := s.consumeBatch(ctx)
		if err != nil {
			s.failed(ctx, "outbox", err)
			break
		}
		if n < eventBatch {
			break
		}
	}
	if err := s.watchOutbox(ctx); err != nil {
		s.failed(ctx, "outbox_state", err)
	}
}

// consumeBatch takes events, processes them and returns how many it took. Taking is a
// transaction of its own that already moves the next delivery, so a process that dies loses
// nothing and a batch that fails does not come back at once.
func (s *Service) consumeBatch(ctx context.Context) (int, error) {
	work, cancel := detached(ctx)
	defer cancel()
	rows, err := s.pool.Query(work, `
		WITH due AS MATERIALIZED (
		    SELECT id FROM outbox_events WHERE processed_at IS NULL AND available_at <= now()
		     ORDER BY available_at, id LIMIT $1 FOR UPDATE SKIP LOCKED)
		UPDATE outbox_events e
		   SET attempts = attempts + 1, available_at = now() + interval '1 minute' * power(2, least(attempts, 6))
		  FROM due WHERE e.id = due.id
		RETURNING e.id, coalesce(e.payload ->> 'request_id', '')`, eventBatch)
	if err != nil {
		return 0, fmt.Errorf("take events: %w", err)
	}
	var (
		n                int
		events, requests []uuid.UUID
		event            uuid.UUID
		request          string
	)
	_, err = pgx.ForEachRow(rows, []any{&event, &request}, func() error {
		n++
		// An event that names no request stays and becomes visible as a stuck one.
		if id, err := uuid.Parse(request); err == nil {
			events, requests = append(events, event), append(requests, id)
		}
		return nil
	})
	if err != nil {
		return 0, fmt.Errorf("take events: %w", err)
	}
	if len(events) == 0 {
		return n, nil
	}
	if err := s.checkClosed(work, requests); err != nil {
		return 0, fmt.Errorf("check closed requests: %w", err)
	}
	if err := s.markKeys(work, requests); err != nil {
		return 0, fmt.Errorf("mark API keys as used: %w", err)
	}
	if _, err := s.pool.Exec(work, "UPDATE outbox_events SET processed_at = now() WHERE id = ANY ($1)", events); err != nil {
		return 0, fmt.Errorf("mark events as processed: %w", err)
	}
	return n, nil
}

// checkClosed checks single requests. An event exists only once its settlement is committed, so
// the snapshot contains it.
func (s *Service) checkClosed(ctx context.Context, requests []uuid.UUID) error {
	var items, opened []billing.Item
	err := s.read(ctx, func(ctx context.Context, snapshot pgx.Tx) (err error) {
		items, _, err = s.inspect(ctx, snapshot, closingChecks, scope{from: uuid.Max, requests: requests})
		return err
	})
	if err != nil || len(items) == 0 {
		return err
	}
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) (err error) {
		opened, err = open(ctx, tx, items)
		return err
	})
	if err != nil {
		return err
	}
	s.report(opened)
	return nil
}

// markKeys records when the keys of the requests were last used. The time only moves forward,
// because events arrive in any order. The keys are locked by id, so that two workers whose
// events name the same keys do not lock each other out.
func (s *Service) markKeys(ctx context.Context, requests []uuid.UUID) error {
	_, err := s.pool.Exec(ctx, `
		WITH used AS (
		    SELECT api_key_id, max(started_at) AS last FROM inference_requests WHERE id = ANY ($1) GROUP BY api_key_id
		), locked AS (
		    SELECT k.id, used.last FROM api_keys k JOIN used ON used.api_key_id = k.id
		     WHERE k.last_used_at IS NULL OR k.last_used_at < used.last
		     ORDER BY k.id FOR NO KEY UPDATE OF k)
		UPDATE api_keys k SET last_used_at = locked.last FROM locked WHERE k.id = locked.id`, requests)
	return err
}

// watchOutbox measures the backlog and raises an alert when an event waits for too long.
func (s *Service) watchOutbox(ctx context.Context) error {
	var (
		pending int64
		seconds float64
		oldest  *uuid.UUID
	)
	err := s.pool.QueryRow(ctx, `
		SELECT count(*), coalesce(extract(epoch FROM now() - min(created_at)), 0)::float8,
		       (SELECT id FROM outbox_events WHERE processed_at IS NULL ORDER BY created_at LIMIT 1)
		  FROM outbox_events WHERE processed_at IS NULL`).Scan(&pending, &seconds, &oldest)
	if err != nil {
		return err
	}
	s.outboxPending.Set(float64(pending))
	s.outboxOldest.Set(seconds)
	if seconds > stuckAfter.Seconds() && time.Since(s.stuckAlertAt) > stuckRepeat {
		s.stuckAlertAt = time.Now()
		s.alert("outbox_stuck", "event_id", oldest.String(), "pending", pending, "seconds", int64(seconds))
	}
	return nil
}
