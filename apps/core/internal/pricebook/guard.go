package pricebook

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/shopspring/decimal"

	"github.com/rtlbd/bdrouter/apps/core/internal/approvals"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/problem"
)

// Why one person may not approve a change alone, in the words and the order of the contract.
const (
	firstVersion    = "first_version"
	modeChanged     = "pricing_mode_changed"
	amountChanged   = "amount_added_or_removed"
	zeroAmount      = "zero_amount"
	aboveGuardRail  = "change_above_guard_rail"
	drifted         = "drift_above_guard_rail"
	withdrawsPlan   = "withdraws_planned_version"
	belowCost       = "below_cost" // also an alert, and a mark in the audit row
	guardRailDetail = "It needs a second person: "
)

// alone refuses a change that needs a second person in any case. The versions are locked as in apply,
// which follows, so both see the same ones.
func alone(ctx context.Context, tx pgx.Tx, a approvals.Approval) error {
	p, err := open(ctx, tx, a, true)
	if err != nil {
		return err
	}
	routes, err := p.concerned(ctx, tx)
	if err != nil {
		return err
	}
	reasons, _, err := p.beyond(ctx, tx, routes)
	if err != nil {
		return err
	}
	if len(reasons) > 0 {
		return problem.GuardRail.With(guardRailDetail + strings.Join(reasons, ", ") + ".")
	}
	return nil
}

// beyond returns why the change needs a second person, and its largest move in hundredths of a percent,
// rounded up, or nil when there is no percentage.
func (p proposal) beyond(ctx context.Context, tx pgx.Tx, routes []route) (reasons []string, move *int64, _ error) {
	var rail int64
	if err := tx.QueryRow(ctx, "SELECT value::bigint FROM system_settings WHERE key = 'price_guard_rail_bps'").Scan(&rail); err != nil {
		return nil, nil, fmt.Errorf("read the guard rail: %w", err)
	}
	reasons = []string{}
	old, err := p.termsOf(p.inForce)
	if err != nil {
		return nil, nil, err
	}
	if old == nil {
		reasons = append(reasons, firstVersion)
	} else {
		reasons, move = compare(old, p.wanted, rail)
	}
	agreed, err := p.baseline(ctx, tx, p.SubjectID, p.now)
	if err != nil {
		return nil, nil, err
	}
	if agreed != nil && !agreed.is(p.inForce) {
		old, err := p.termsOf(agreed)
		if err != nil {
			return nil, nil, err
		}
		if found, _ := compare(old, p.wanted, rail); len(found) > 0 {
			reasons = append(reasons, drifted)
		}
	}
	if p.planned != nil {
		reasons = append(reasons, withdrawsPlan)
	}
	// A provider that asks for more has to be recorded, also by one person. Every route counts: one person
	// can stop a route and start it again.
	if p.book != providerPrices && slices.ContainsFunc(routes, route.losesMore) {
		reasons = append(reasons, belowCost)
	}
	return reasons, move, nil
}

// compare measures a change against one version. A move of exactly the guard rail is within it.
func compare(old, wanted terms, rail int64) (reasons []string, move *int64) {
	reasons = []string{}
	if old.mode() != wanted.mode() {
		return append(reasons, modeChanged), nil
	}
	var added, zero, above bool
	largest := decimal.Zero
	before, after := old.measured(), wanted.measured()
	for i := range before {
		o, n := before[i], after[i]
		switch {
		case o == nil && n == nil:
		case o == nil || n == nil:
			added = true
		case o.Equal(*n):
		case o.IsZero() || n.IsZero():
			zero = true
		default:
			by := n.Sub(*o).Abs().Shift(4) // * 10,000
			above = above || by.GreaterThan(o.Mul(decimal.NewFromInt(rail)))
			quotient, rest := by.QuoRem(*o, 0)
			if !rest.IsZero() {
				quotient = quotient.Add(decimal.NewFromInt(1))
			}
			largest = decimal.Max(largest, quotient)
		}
	}
	for _, r := range []struct {
		is     bool
		reason string
	}{{added, amountChanged}, {zero, zeroAmount}, {above, aboveGuardRail}} {
		if r.is {
			reasons = append(reasons, r.reason)
		}
	}
	if added || zero {
		return reasons, nil
	}
	return reasons, clamp(largest)
}

// largestCount is the largest whole number that every client can hold exactly.
const largestCount = 1<<53 - 1

// clamp makes a whole number fit a client. A change of more than that is only shown, never compared.
func clamp(d decimal.Decimal) *int64 {
	limit := decimal.NewFromInt(largestCount)
	n := decimal.Max(limit.Neg(), decimal.Min(limit, d)).IntPart()
	return &n
}
