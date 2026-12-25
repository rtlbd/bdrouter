// Package backoffice is what staff see and change of the data of customers and of the catalog. It is
// the only package of the APIs whose queries cross organizations, so nothing but the Admin API may
// import it.
//
// The catalog holds nothing of customers, so reading it is not audited; see catalog.go. Reading one user, organization, wallet, ledger or request, searching users or organizations, and
// listing the wallets or requests of one customer is audited: these methods write their audit row
// before they return anything.
package backoffice

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/rtlbd/bdrouter/apps/core/internal/approvals"
	"github.com/rtlbd/bdrouter/apps/core/internal/audit"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/problem"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/webapi"
	"github.com/rtlbd/bdrouter/apps/core/internal/staff"
)

// Service reads and changes customer data and the catalog for staff.
type Service struct {
	pool      *pgxpool.Pool
	approvals *approvals.Service
}

// New returns the service.
func New(pool *pgxpool.Pool, requests *approvals.Service) *Service {
	return &Service{pool: pool, approvals: requests}
}

// Kinds returns the kinds of approval that change the data of this package, for approvals.New.
func Kinds() map[string]approvals.Kind {
	return map[string]approvals.Kind{approvals.OrgLimitChange: orgLimitChange}
}

// checkReason checks a reason and removes the spaces around it. It stays in the audit log for good.
func checkReason(c *problem.Check, reason *string) {
	*reason = strings.TrimSpace(*reason)
	c.Text("reason", *reason, 1, 1000)
}

// target is what an audit row is about.
type target struct {
	kind  string
	id    string // empty for none
	orgID *uuid.UUID
}

// write appends the audit row of a staff user, as the last statement of the transaction.
func write(ctx context.Context, tx pgx.Tx, c webapi.Client, session staff.Session, action audit.Action, t target, before, after map[string]any) error {
	return audit.Write(ctx, tx, audit.Entry{
		Actor: audit.Staff(session.User.ID), OrgID: t.orgID, Action: action, TargetType: t.kind, TargetID: t.id, Client: c, Before: before, After: after,
	})
}

// within runs a read or a change with its audit row in one transaction. The caller gets the value
// only when both are committed.
func within[T any](ctx context.Context, s *Service, run func(pgx.Tx) (T, error)) (T, error) {
	var none, value T
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) (err error) {
		value, err = run(tx)
		return err
	})
	if err != nil {
		return none, err
	}
	return value, nil
}

// filters returns the names of the filters that are set. Their values are not recorded: one of them
// can be an email address.
func filters(set map[string]bool) map[string]any {
	names := []string{}
	for name, is := range set {
		if is {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return map[string]any{"filters": names}
}

// StatusChange is the body of the requests that suspend and reactivate.
type StatusChange struct {
	Status string `json:"status"` // active or suspended
	Reason string `json:"reason"`
}

// LimitsChange is the body of PUT /orgs/{org_id}/limits. Every field is required; null means the default.
type LimitsChange struct {
	RPMLimit              webapi.Field[int64] `json:"rpm_limit"`
	TPMLimit              webapi.Field[int64] `json:"tpm_limit"`
	MaxConcurrentRequests webapi.Field[int64] `json:"max_concurrent_requests"`
	Reason                string              `json:"reason"`
}

// WalletFilter selects wallets. An empty field selects all.
type WalletFilter struct {
	OrgID    *uuid.UUID
	Status   string
	Negative *bool
}

// LedgerFilter selects entries. An empty field selects all; From is included, To is not.
type LedgerFilter struct {
	Type     string
	From, To *time.Time
}

// RequestFilter selects requests. An empty field selects all; From is included, To is not.
type RequestFilter struct {
	OrgID, APIKeyID, ModelID, ProviderModelID, AttemptID *uuid.UUID
	Status, Outcome, ErrorCode                           string
	From, To                                             *time.Time
}
