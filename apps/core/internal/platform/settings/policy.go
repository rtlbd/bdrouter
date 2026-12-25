package settings

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// Policy are the settings of accounts and approvals.
type Policy struct {
	EmailVerificationRequired bool
	SingleOperatorDailyCap    int64         // micro-units of one currency on one day (UTC)
	ApprovalLifetime          time.Duration // of an undecided request
}

// Querier is a pool or a transaction.
type Querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// A missing key gives null, which does not fit the result: that is an error, not a default.
const policyQuery = `
SELECT bool_or(value::boolean) FILTER (WHERE key = 'email_verification_required'),
       max(value::bigint) FILTER (WHERE key = 'single_operator_daily_cap_micros'),
       max(value::bigint) FILTER (WHERE key = 'approval_lifetime_hours')
  FROM system_settings`

// ReadPolicy reads the policy. It is not cached: a decision about money or access uses the values
// of its own transaction, and such decisions are rare.
func ReadPolicy(ctx context.Context, db Querier) (Policy, error) {
	var p Policy
	var hours int64
	if err := db.QueryRow(ctx, policyQuery).Scan(&p.EmailVerificationRequired, &p.SingleOperatorDailyCap, &hours); err != nil {
		return Policy{}, fmt.Errorf("read the policy: %w", err)
	}
	p.ApprovalLifetime = time.Duration(hours) * time.Hour
	return p, nil
}
