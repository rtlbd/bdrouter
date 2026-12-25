package gatewaywatch

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/rtlbd/bdrouter/apps/core/internal/aigateway"
)

// checkHealth asks the gateway how it is and stores the answers for the Admin API, which cannot reach it.
func (s *Service) checkHealth(ctx context.Context) error {
	begun, profiles, err := s.profiles(ctx)
	if err != nil {
		return err
	}
	report := s.inspect(ctx)
	seen := []observation{judged("liveness", "", report.Liveness)}
	for _, name := range profiles {
		canary := observation{part: "canary", subject: name, status: "unknown"}
		if reason, asked := report.Canaries[name]; asked {
			canary = judged("canary", name, reason)
		}
		seen = append(seen, canary)
	}
	evidence := observation{part: "evidence", status: "unknown"}
	if report.Liveness == "" {
		if dropped, err := s.droppedRecords(ctx); err == nil {
			evidence.status, evidence.detail = "ok", map[string]any{"dropped_logs": dropped}
		}
	}
	if ctx.Err() != nil {
		return nil // the questions were cut off, which says nothing about the gateway
	}
	return s.observe(ctx, begun, append(seen, evidence)...)
}

func (s *Service) droppedRecords(ctx context.Context) (int64, error) {
	ctx, cancel := context.WithTimeout(ctx, askTimeout)
	defer cancel()
	health, err := s.gateway.EvidenceHealth(ctx)
	return health.DroppedRecords, err
}

// inspect asks whether the gateway is alive and checks its credentials, and reports what is wrong.
func (s *Service) inspect(ctx context.Context) aigateway.HealthReport {
	call, cancel := context.WithTimeout(ctx, askTimeout)
	defer cancel()
	report := s.gateway.Inspect(call)
	if ctx.Err() != nil {
		return aigateway.HealthReport{Liveness: "unreachable"} // the process stops: nothing is reported or stored
	}
	if report.Liveness != "" {
		s.raise(ctx, gatewayNotAlive, "", "reason", report.Liveness)
		return report
	}
	s.alerts.clear(gatewayNotAlive, "")
	for profile, reason := range report.Canaries {
		if reason != "" {
			s.raise(ctx, canaryFailed, profile, "profile", profile, "reason", reason)
		} else {
			s.alerts.clear(canaryFailed, profile)
		}
	}
	return report
}

func healthy(report aigateway.HealthReport) bool {
	for _, reason := range report.Canaries {
		if reason != "" {
			return false
		}
	}
	return report.Liveness == ""
}

// observation is a row of gateway_observations.
type observation struct {
	part, subject, status, reason string
	detail                        map[string]any
}

func judged(part, subject, reason string) observation {
	o := observation{part: part, subject: subject, status: "ok", reason: reason}
	if reason != "" {
		o.status = "failed"
	}
	return o
}

// profiles returns the active profiles and the time, by the clock of the database. A check has the time
// at which it began: one that was running during a restart of the gateway must not look like a later one.
func (s *Service) profiles(ctx context.Context) (now time.Time, names []string, err error) {
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	err = s.pool.QueryRow(ctx, `SELECT now(), coalesce(array_agg(name ORDER BY name), '{}') FROM gateway_profiles
	                             WHERE gateway_instance = $1 AND status = 'active'`, instance).Scan(&now, &names)
	if err != nil {
		return time.Time{}, nil, fmt.Errorf("read the profiles: %w", err)
	}
	return now, names, nil
}

// observe stores what was seen, unless a check that began later has stored its result already.
func (s *Service) observe(ctx context.Context, begun time.Time, seen ...observation) error {
	ctx, cancel := storing(ctx)
	defer cancel()
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		for _, o := range seen {
			if o.detail == nil {
				o.detail = map[string]any{}
			}
			if _, err := tx.Exec(ctx, `
				INSERT INTO gateway_observations AS o (gateway_instance, part, subject, status, reason, detail, checked_at)
				VALUES ($1, $2, $3, $4, nullif($5, ''), $6, $7)
				ON CONFLICT (gateway_instance, part, subject) DO UPDATE
				   SET status = excluded.status, reason = excluded.reason, detail = excluded.detail, checked_at = excluded.checked_at
				 WHERE o.checked_at <= excluded.checked_at`,
				instance, o.part, o.subject, o.status, o.reason, o.detail, begun); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("store the health of the gateway: %w", err)
	}
	return nil
}
