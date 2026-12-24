package approvals

import (
	"context"
	"errors"
	"fmt"
	"maps"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/rtlbd/bdrouter/apps/core/internal/audit"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/problem"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/settings"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/webapi"
	"github.com/rtlbd/bdrouter/apps/core/internal/staff"
)

var (
	errTooNew = problem.SelfApproval.With("One of the two accounts is new, or its status or role was changed a short time ago.")
	errNotYet = problem.SelfApproval.With("Another staff user was disabled a short time ago. Until some days later nobody decides alone.")
)

// Approve decides a request and applies its change. The requester may do it only as the single
// operator: while exactly one staff user is active, not before SettlingPeriod has passed since another
// one was disabled in the Admin API, and below the daily cap. A decision between two people needs two
// accounts that are older than SettlingPeriod, or were made on the command line.
func (s *Service) Approve(ctx context.Context, c webapi.Client, session staff.Session, id uuid.UUID, note string) (Approval, error) {
	note, err := checkText("note", note, 0)
	if err != nil {
		return Approval{}, err
	}
	kind, err := s.decidable(ctx, session, id, approving)
	if err != nil {
		return Approval{}, err
	}
	return s.decide(ctx, session, id, func(tx pgx.Tx, a Approval, p people, policy settings.Policy) (Approval, error) {
		single := a.RequestedBy == session.User.ID
		switch {
		case single && p.active != 1:
			return Approval{}, problem.SelfApproval
		case single && p.disabled:
			return Approval{}, errNotYet
		case !single && p.unsettled:
			return Approval{}, errTooNew
		}
		if single && a.AmountMicros != nil {
			if err := belowCap(ctx, tx, a, policy.SingleOperatorDailyCap); err != nil {
				return Approval{}, err
			}
		}
		decided, err := settle(ctx, tx, a, "approved", &session.User.ID, single)
		if err != nil {
			return Approval{}, err
		}
		before, applied, err := kind.Apply(ctx, tx, decided)
		if err != nil {
			return Approval{}, err
		}
		// The change under its own names, next to what was decided.
		after := maps.Clone(applied)
		if after == nil {
			after = map[string]any{}
		}
		maps.Copy(after, map[string]any{"kind": a.Kind, "subject_type": a.SubjectType, "subject_id": a.SubjectID, "single_operator": single})
		if note != "" {
			after["note"] = note
		}
		return decided, write(ctx, tx, audit.Staff(session.User.ID), c, a, orgOf(a), audit.ApprovalApproved, before, after)
	})
}

// Reject decides a request without applying it. The requester cancels instead. A new account may
// reject, because nothing changes by it.
func (s *Service) Reject(ctx context.Context, c webapi.Client, session staff.Session, id uuid.UUID, reason string) (Approval, error) {
	reason, err := checkText("reason", reason, 1)
	if err != nil {
		return Approval{}, err
	}
	if _, err := s.decidable(ctx, session, id, approving); err != nil {
		return Approval{}, err
	}
	return s.decide(ctx, session, id, func(tx pgx.Tx, a Approval, _ people, _ settings.Policy) (Approval, error) {
		if a.RequestedBy == session.User.ID {
			return Approval{}, problem.SelfApproval.With("Cancel your own request instead.")
		}
		decided, err := settle(ctx, tx, a, "rejected", &session.User.ID, false)
		if err != nil {
			return Approval{}, err
		}
		return decided, write(ctx, tx, audit.Staff(session.User.ID), c, a, orgOf(a), audit.ApprovalRejected, nil,
			map[string]any{"kind": a.Kind, "reason": reason})
	})
}

// Cancel withdraws the caller's own request.
func (s *Service) Cancel(ctx context.Context, c webapi.Client, session staff.Session, id uuid.UUID) (Approval, error) {
	if _, err := s.decidable(ctx, session, id, requesting); err != nil {
		return Approval{}, err
	}
	return s.decide(ctx, session, id, func(tx pgx.Tx, a Approval, _ people, _ settings.Policy) (Approval, error) {
		if a.RequestedBy != session.User.ID {
			return Approval{}, problem.Forbidden.With("Only the staff user who made the request can cancel it.")
		}
		cancelled, err := settle(ctx, tx, a, "cancelled", nil, false)
		if err != nil {
			return Approval{}, err
		}
		return cancelled, write(ctx, tx, audit.Staff(session.User.ID), c, a, orgOf(a), audit.ApprovalCancelled, nil, map[string]any{"kind": a.Kind})
	})
}

// decidable returns the kind of a request that the role sees and has the permission for. A kind
// never changes, so this needs no lock.
func (s *Service) decidable(ctx context.Context, session staff.Session, id uuid.UUID, need func(Kind) staff.Permission) (Kind, error) {
	a, err := s.Get(ctx, session, id)
	if err != nil {
		return Kind{}, err
	}
	return s.permitted(session.User.Role, a.Kind, need)
}

// people is what a decision has to know about the staff users.
type people struct {
	active    int  // staff users
	unsettled bool // the account of the requester or of the caller was changed too short a time ago
	disabled  bool // so was that of somebody who is disabled now
}

// decide runs a decision on a request that is still open, in one transaction. It locks every
// active staff user first, so that nobody is disabled or enabled meanwhile, and so that the
// decisions of a single operator wait for each other.
func (s *Service) decide(ctx context.Context, session staff.Session, id uuid.UUID,
	decision func(pgx.Tx, Approval, people, settings.Policy) (Approval, error)) (Approval, error) {
	var decided Approval
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		p, err := lockPeople(ctx, tx, session, id)
		if err != nil {
			return err
		}
		policy, err := settings.ReadPolicy(ctx, tx)
		if err != nil {
			return err
		}
		a, err := one(ctx, tx, "SELECT "+columns+" FROM approval_requests WHERE id = $1 FOR UPDATE", id)
		if err != nil {
			return fmt.Errorf("lock an approval request: %w", err)
		}
		// The job that expires requests runs from time to time; the lifetime ends without it.
		var tooOld bool
		if err := tx.QueryRow(ctx, "SELECT $1::timestamptz <= clock_timestamp() - $2::interval", a.CreatedAt, policy.ApprovalLifetime).Scan(&tooOld); err != nil {
			return fmt.Errorf("compare the age of an approval request: %w", err)
		}
		if a.Status != "pending" || tooOld {
			return problem.ApprovalNotPending
		}
		decided, err = decision(tx, a, p, policy)
		return err
	})
	if err != nil {
		return Approval{}, err
	}
	return decided, nil
}

func lockPeople(ctx context.Context, tx pgx.Tx, session staff.Session, id uuid.UUID) (p people, _ error) {
	rows, _ := tx.Query(ctx, `
		SELECT u.id FROM staff_users u
		 WHERE u.status = 'active' OR u.id = (SELECT requested_by FROM approval_requests WHERE id = $1) ORDER BY u.id FOR UPDATE OF u`, id)
	if _, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID]); err != nil {
		return p, fmt.Errorf("lock the staff users: %w", err)
	}
	if err := session.Hold(ctx, tx); err != nil {
		return p, err
	}
	// Counted after the locks and not with them: while the statement above waited, the transaction
	// it waited for may have enabled an account that the statement does not see.
	err := tx.QueryRow(ctx, `
		SELECT count(*) FILTER (WHERE status = 'active'),
		       coalesce(bool_or(recent) FILTER (WHERE id IN ($2, (SELECT requested_by FROM approval_requests WHERE id = $1))), false),
		       coalesce(bool_or(recent) FILTER (WHERE status <> 'active'), false)
		  FROM (SELECT id, status, access_changed_by IS NOT NULL AND access_changed_at > now() - $3::interval AS recent
		          FROM staff_users) AS everybody`, id, session.User.ID, SettlingPeriod).Scan(&p.active, &p.unsettled, &p.disabled)
	if err != nil {
		return p, fmt.Errorf("count the staff users: %w", err)
	}
	return p, nil
}

// belowCap adds the amount to what single operators approved on this day (UTC) in the same
// currency. The sign does not matter: a correction downwards is a decision about money too.
func belowCap(ctx context.Context, tx pgx.Tx, a Approval, limit int64) error {
	var below bool
	err := tx.QueryRow(ctx, `
		SELECT coalesce(sum(abs(amount_micros::numeric)), 0) + abs($2::numeric) <= $3
		  FROM approval_requests
		 WHERE single_operator AND status = 'approved' AND currency = $1
		   AND decided_at >= date_trunc('day', now(), 'UTC')`, a.Currency, *a.AmountMicros, limit).Scan(&below)
	if err != nil {
		return fmt.Errorf("add up the approvals of a single operator: %w", err)
	}
	if !below {
		return problem.SingleOperatorCap
	}
	return nil
}

// settle gives an open request its end. by is nil for an end that nobody decided.
func settle(ctx context.Context, tx pgx.Tx, a Approval, status string, by *uuid.UUID, single bool) (Approval, error) {
	decided, err := one(ctx, tx, `
		UPDATE approval_requests SET status = $2, decided_by = $3, decided_at = now(), single_operator = $4
		 WHERE id = $1 AND status = 'pending' RETURNING `+columns, a.ID, status, by, single)
	if errors.Is(err, pgx.ErrNoRows) {
		return Approval{}, problem.ApprovalNotPending
	}
	if err != nil {
		return Approval{}, fmt.Errorf("decide an approval request: %w", err)
	}
	return decided, nil
}

// ExpireDue ends pending requests that are older than their lifetime, at most batch, each with its
// audit row, and returns their number.
func ExpireDue(ctx context.Context, pool *pgxpool.Pool, batch int) (int64, error) {
	policy, err := settings.ReadPolicy(ctx, pool)
	if err != nil {
		return 0, err
	}
	rows, _ := pool.Query(ctx, `
		SELECT id FROM approval_requests WHERE status = 'pending' AND created_at <= now() - $1::interval
		 ORDER BY created_at LIMIT $2`, policy.ApprovalLifetime, batch)
	due, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return 0, fmt.Errorf("find the approval requests that are due: %w", err)
	}
	var expired int64
	var failed []error
	for _, id := range due {
		if ctx.Err() != nil {
			break // the next round goes on
		}
		err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			a, err := settle(ctx, tx, Approval{ID: id}, "expired", nil, false)
			if err != nil {
				return err
			}
			return write(ctx, tx, audit.System, webapi.Client{}, a, orgOf(a), audit.ApprovalExpired, nil, map[string]any{"kind": a.Kind})
		})
		switch {
		case err == nil:
			expired++
		case errors.Is(err, problem.ApprovalNotPending): // somebody decided it first
		default:
			failed = append(failed, fmt.Errorf("expire approval request %s: %w", id, err))
		}
	}
	return expired, errors.Join(failed...)
}
