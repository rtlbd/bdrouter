package pricebook

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/rtlbd/bdrouter/apps/core/internal/approvals"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/problem"
)

// lastMinute is how long before its beginning a planned version can no longer be withdrawn: a working
// default. The transaction that withdraws it may wait for the audit log before it commits, and a
// customer must not be charged at a version that is then called withdrawn. So this is far above
// audit.LockTimeout.
const lastMinute = time.Minute

// Why a change cannot be applied now, for people.
const (
	obstacleChanged  = "The versions were changed after this request was made. Request the change again."
	obstaclePassed   = "The planned time has passed. Request the change again."
	obstacleImminent = "The planned version begins in a moment. Wait until it has begun, then request the change again."
	obstacleRateOld  = "The rate is too old. Request it again with the rate of today."
)

// obstacle returns why the request cannot be applied now, or "".
func (p proposal) obstacle() string {
	switch {
	case !p.inForce.is(p.Replaces) || !p.planned.is(p.Withdraws):
		return obstacleChanged
	case p.From != nil && !p.From.After(p.now):
		return obstaclePassed
	case p.planned.imminent(p.now):
		return obstacleImminent
	case p.book == fxRates && p.start.Sub(p.CreatedAt) > rateLifetime:
		return obstacleRateOld
	default:
		return ""
	}
}

func (v *version) imminent(now time.Time) bool { return v != nil && v.From.Before(now.Add(lastMinute)) }

// check refuses a request that could not be applied now.
func check(ctx context.Context, tx pgx.Tx, a approvals.Approval) error {
	p, err := open(ctx, tx, a, true)
	if err != nil {
		return err
	}
	if o := p.obstacle(); o != "" {
		return problem.Conflict.With(o)
	}
	return nil
}

// apply makes the version that was approved. The version in force ends at the instant at which the new
// one begins, so there is no moment without a version and none with two.
func apply(ctx context.Context, tx pgx.Tx, a approvals.Approval) (before, after map[string]any, _ error) {
	p, err := open(ctx, tx, a, true)
	if err != nil {
		return nil, nil, err
	}
	if o := p.obstacle(); o != "" {
		return nil, nil, problem.ApprovalNotApplied.With(o)
	}
	id := ids.New()
	if p.planned != nil {
		if err := p.end(ctx, tx, p.planned, &p.planned.From); err != nil {
			return nil, nil, err
		}
	}
	if p.inForce != nil {
		if err := p.end(ctx, tx, p.inForce, &p.start); err != nil {
			return nil, nil, err
		}
	}
	tag, err := tx.Exec(ctx, "INSERT INTO "+p.table+" (id, effective_from, approval_request_id, created_by, "+p.insert+`)
		SELECT $1::uuid, $2::timestamptz, $3::uuid, $4::uuid, `+p.from, id, p.start, a.ID, a.RequestedBy, a.SubjectID, string(p.New))
	if pgErr := (*pgconn.PgError)(nil); errors.As(err, &pgErr) && pgErr.Code == exclusionViolation {
		return nil, nil, problem.ApprovalNotApplied.With(obstacleChanged) // a version that the locks could not find
	}
	if err != nil {
		return nil, nil, fmt.Errorf("insert into %s: %w", p.table, err)
	}
	if tag.RowsAffected() != 1 {
		return nil, nil, fmt.Errorf("approval request %s made %d versions", a.ID, tag.RowsAffected())
	}
	if p.Replaces != nil {
		if err := json.Unmarshal(p.inForce.Values, &before); err != nil {
			return nil, nil, fmt.Errorf("read the replaced values: %w", err)
		}
	}
	if err := json.Unmarshal(p.New, &after); err != nil {
		return nil, nil, fmt.Errorf("read the new values: %w", err)
	}
	after["version_id"], after["effective_from"] = id, p.start
	after["ended_version_id"], after["withdrawn_version_id"] = p.inForce.id(), p.planned.id()
	routes, err := p.concerned(ctx, tx)
	if err != nil {
		return nil, nil, err
	}
	for _, r := range routes {
		if r.active && r.after.loses() {
			after[belowCost] = true
		}
	}
	return before, after, nil
}

const exclusionViolation = "23P01"

// end gives a version another end, or takes it away. A version that ends where it begins was withdrawn.
func (b *book) end(ctx context.Context, tx pgx.Tx, v *version, at *time.Time) error {
	tag, err := tx.Exec(ctx, "UPDATE "+b.table+" SET effective_to = $2 WHERE id = $1", v.ID, at)
	if err != nil {
		return fmt.Errorf("change the end of version %s of %s: %w", v.ID, b.table, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("version %s of %s does not exist", v.ID, b.table)
	}
	return nil
}
