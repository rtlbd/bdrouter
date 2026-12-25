package gatewaywatch

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/rtlbd/bdrouter/apps/core/internal/aigateway"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
)

// probe runs the probes that staff have requested, the oldest first and one at a time. A probe is one
// call: when it fails, staff ask again.
func (s *Service) probe(ctx context.Context) error {
	if err := s.endLostProbes(ctx); err != nil {
		return err
	}
	for ctx.Err() == nil {
		id, attempt, r, err := s.claimProbe(ctx)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("claim a probe: %w", err)
		}
		failure := s.try(ctx, r, attempt, aigateway.PurposeProbe)
		// When this fails, the probe ends as lost after its lease.
		ended, err := s.store(ctx, "finish_route_probe($2, $3, $4)", r, attempt, failure, id, attempt)
		if err != nil {
			return fmt.Errorf("store the result of a probe: %w", err)
		}
		switch {
		case !ended:
			s.log.Warn("the probe had ended before its result", "probe_id", id.String(), "attempt_id", attempt.String())
		case failure == "":
			s.alerts.clear(routeFailed, r.id.String())
		}
	}
	return nil
}

// endLostProbes ends the probes of workers that are gone. Such a probe may have called the provider, so
// nobody repeats it without being asked.
func (s *Service) endLostProbes(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	tag, err := s.pool.Exec(ctx,
		"SELECT finish_route_probe(id, attempt_id, $1) FROM route_probes WHERE status = 'running' AND locked_until < now()", workerLost)
	if err != nil {
		return fmt.Errorf("end lost probes: %w", err)
	}
	if n := tag.RowsAffected(); n > 0 {
		s.log.Warn("probes were lost with their worker", "count", n)
	}
	return nil
}

// claimProbe is one statement, and so a transaction of its own: none is open during the call.
func (s *Service) claimProbe(ctx context.Context) (id, attempt uuid.UUID, r route, err error) {
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	attempt = ids.New()
	err = s.pool.QueryRow(ctx, `
		WITH claimed AS (
		    UPDATE route_probes SET status = 'running', attempt_id = $1, locked_until = now() + $2::interval
		     WHERE id = (SELECT id FROM route_probes WHERE status = 'queued' ORDER BY created_at, id LIMIT 1 FOR UPDATE SKIP LOCKED)
		    RETURNING id, route_id
		)
		SELECT c.id, r.id,`+routeColumns+" FROM claimed c JOIN model_routes r ON r.id = c.route_id"+routeTables,
		attempt, probeLease).Scan(append([]any{&id, &r.id}, r.columns()...)...)
	return id, attempt, r, err
}
