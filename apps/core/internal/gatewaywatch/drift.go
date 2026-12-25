package gatewaywatch

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/rtlbd/bdrouter/apps/core/internal/aigateway"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
)

// checkDrift compares the gateway with the catalog: every active route gets one call, because only a
// call uses the key, the provider and the model together. A failure is reported and does not stop the
// route, so that a short fault of a provider needs nobody to bring a model back.
func (s *Service) checkDrift(ctx context.Context) error {
	begun, _, err := s.profiles(ctx)
	if err != nil {
		return err
	}
	// A gateway that is away, or refuses the key of Core, says nothing about a route.
	asked := false
	if report := s.inspect(ctx); healthy(report) {
		if asked, err = s.checkRoutes(ctx); err != nil {
			return err
		}
	}
	configuration := observation{part: "configuration", status: "unknown"}
	var unread error
	if asked && ctx.Err() == nil {
		configuration, unread = s.checkConfiguration(ctx)
	}
	if ctx.Err() != nil {
		return nil // whatever failed then, failed because the process stops
	}
	return errors.Join(unread, s.observe(ctx, begun, configuration))
}

// checkRoutes reports whether the gateway could be asked about all of them.
func (s *Service) checkRoutes(ctx context.Context) (bool, error) {
	var last uuid.UUID
	for {
		r, begun, err := s.nextRoute(ctx, last)
		if errors.Is(err, pgx.ErrNoRows) {
			return true, nil
		}
		if err != nil {
			return false, fmt.Errorf("read the active routes: %w", err)
		}
		last = r.id
		attempt := ids.New()
		failure := s.try(ctx, r, attempt, aigateway.PurposeDriftCheck)
		switch failure {
		case workerLost:
			return false, nil
		case gatewayUnreachable:
			s.raise(ctx, gatewayNotAlive, "", "reason", "unreachable")
			return false, nil
		}
		stored, err := s.store(ctx, "record_route_check($2, $3, $4)", r, attempt, failure, r.id, begun)
		if err != nil {
			return false, fmt.Errorf("store the check of a route: %w", err)
		}
		switch {
		case !stored: // the route has a newer result, or stopped meanwhile
		case failure == "":
			s.alerts.clear(routeFailed, r.id.String())
		case !disprovesCap(failure): // those are reported by store
			s.raise(ctx, routeFailed, r.id.String(), "route_id", r.id.String(), "model", r.model, "failure", failure, "attempt_id", attempt.String())
		}
	}
}

// nextRoute reads one route at a time: the calls take a while, and one that staff stop meanwhile must
// not be called any more. It also returns the time at which this check begins, by the clock of the database:
// the result of a probe that ends during the call is newer than the one of the check.
func (s *Service) nextRoute(ctx context.Context, after uuid.UUID) (r route, begun time.Time, err error) {
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	err = s.pool.QueryRow(ctx, "SELECT r.id, clock_timestamp(),"+routeColumns+" FROM model_routes r"+routeTables+
		" WHERE r.status = 'active' AND r.id > $1 ORDER BY r.id LIMIT 1", after).Scan(append([]any{&r.id, &begun}, r.columns()...)...)
	return r, begun, err
}

// checkConfiguration asks what the gateway runs with. Core changes nothing there (ADR-29).
func (s *Service) checkConfiguration(ctx context.Context) (observation, error) {
	call, cancel := context.WithTimeout(ctx, askTimeout)
	defer cancel()
	differences, err := s.gateway.CheckConfiguration(call)
	o := observation{part: "configuration", status: "ok", detail: map[string]any{"differences": differences}}
	switch {
	case err != nil:
		return observation{part: "configuration", status: "unknown"}, fmt.Errorf("read the configuration of the gateway: %w", err)
	case len(differences) > 0:
		o.status = "failed"
		s.raise(ctx, configurationChanged, "", "differences", differences)
	default:
		o.detail = map[string]any{"differences": []string{}}
		s.alerts.clear(configurationChanged, "")
	}
	return o, nil
}
