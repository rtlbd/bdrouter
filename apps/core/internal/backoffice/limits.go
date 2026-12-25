package backoffice

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/rtlbd/bdrouter/apps/core/internal/approvals"
	"github.com/rtlbd/bdrouter/apps/core/internal/audit"
	"github.com/rtlbd/bdrouter/apps/core/internal/idempotency"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/problem"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/webapi"
	"github.com/rtlbd/bdrouter/apps/core/internal/staff"
)

// orgLimitChange sets the row of org_limits. Its payload is
//
//	{"rpm_limit": 600, "tpm_limit": null, "max_concurrent_requests": 40}
//
// where null means the default of the platform.
var orgLimitChange = approvals.Kind{
	Request: staff.RequestOrgLimits,
	Approve: staff.ApproveOrgLimits,
	Check:   checkLimits,
	Apply:   applyLimits,
}

// limitValues are the limits that a request sets, all of them together.
type limitValues struct {
	RPMLimit              *int64 `json:"rpm_limit"`
	TPMLimit              *int64 `json:"tpm_limit"`
	MaxConcurrentRequests *int64 `json:"max_concurrent_requests"`
}

func (v limitValues) fields() map[string]any {
	return map[string]any{"rpm_limit": v.RPMLimit, "tpm_limit": v.TPMLimit, "max_concurrent_requests": v.MaxConcurrentRequests}
}

// lockOrganization returns the status of an organization, or problem.NotFound.
func lockOrganization(ctx context.Context, tx pgx.Tx, id *uuid.UUID) (status string, _ error) {
	err := tx.QueryRow(ctx, "SELECT status FROM organizations WHERE id = $1 FOR UPDATE", id).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", problem.NotFound
	}
	if err != nil {
		return "", fmt.Errorf("lock an organization: %w", err)
	}
	return status, nil
}

var errClosed = problem.Conflict.With("The organization is closed.")

func checkLimits(ctx context.Context, tx pgx.Tx, a approvals.Approval) error {
	status, err := lockOrganization(ctx, tx, a.SubjectID)
	if err == nil && status == "closed" {
		return errClosed
	}
	return err
}

func applyLimits(ctx context.Context, tx pgx.Tx, a approvals.Approval) (before, after map[string]any, _ error) {
	var limits limitValues
	decoder := json.NewDecoder(bytes.NewReader(a.Payload))
	decoder.DisallowUnknownFields() // a field that this version does not know must not be dropped in silence
	if err := decoder.Decode(&limits); err != nil {
		return nil, nil, fmt.Errorf("read the payload of approval request %s: %w", a.ID, err)
	}
	status, err := lockOrganization(ctx, tx, a.SubjectID)
	if errors.Is(err, problem.NotFound) || err == nil && status == "closed" {
		return nil, nil, problem.ApprovalNotApplied.With("The organization is closed.")
	}
	if err != nil {
		return nil, nil, err
	}
	var old limitValues
	var changedSince bool
	err = tx.QueryRow(ctx, "SELECT rpm_limit, tpm_limit, max_concurrent_requests, updated_at >= $2 FROM org_limits WHERE org_id = $1", a.SubjectID, a.CreatedAt).
		Scan(&old.RPMLimit, &old.TPMLimit, &old.MaxConcurrentRequests, &changedSince)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, fmt.Errorf("read the limits: %w", err)
	}
	// The request holds all three limits as its maker saw them, so it would undo the later change.
	if changedSince {
		return nil, nil, problem.ApprovalNotApplied.With("The limits were changed after this request was made. Request the change again.")
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO org_limits (org_id, rpm_limit, tpm_limit, max_concurrent_requests, updated_by, updated_at) VALUES ($1, $2, $3, $4, $5, clock_timestamp())
		ON CONFLICT (org_id) DO UPDATE SET rpm_limit = excluded.rpm_limit, tpm_limit = excluded.tpm_limit,
			max_concurrent_requests = excluded.max_concurrent_requests, updated_by = excluded.updated_by, updated_at = excluded.updated_at`,
		a.SubjectID, limits.RPMLimit, limits.TPMLimit, limits.MaxConcurrentRequests, a.DecidedBy); err != nil {
		return nil, nil, fmt.Errorf("set the limits: %w", err)
	}
	return old.fields(), limits.fields(), nil
}

// Limits returns the limits of an organization.
func (s *Service) Limits(ctx context.Context, c webapi.Client, session staff.Session, id uuid.UUID) (Limits, error) {
	return within(ctx, s, func(tx pgx.Tx) (l Limits, _ error) {
		err := tx.QueryRow(ctx, "SELECT "+limitColumns+" FROM organizations o LEFT JOIN org_limits l ON l.org_id = o.id WHERE o.id = $1", id).
			Scan(l.fields()...)
		if errors.Is(err, pgx.ErrNoRows) {
			return l, problem.NotFound
		}
		if err != nil {
			return l, fmt.Errorf("read the limits: %w", err)
		}
		return l, write(ctx, tx, c, session, audit.OrgViewed, organizationTarget(id), nil, nil)
	})
}

const limitColumns = "l.rpm_limit, l.tpm_limit, l.max_concurrent_requests, l.updated_by, l.updated_at"

func (l *Limits) fields() []any {
	return []any{&l.RPMLimit, &l.TPMLimit, &l.MaxConcurrentRequests, &l.UpdatedBy, &l.UpdatedAt}
}

// RequestLimits asks for a change of the limits, which a second person approves.
func (s *Service) RequestLimits(ctx context.Context, c webapi.Client, session staff.Session, claim *idempotency.Claim, id uuid.UUID, in LimitsChange) (approvals.Approval, error) {
	var check problem.Check
	limit := func(name string, f webapi.Field[int64]) *int64 {
		if check.That(f.Set, name, "Is required; null stands for the default of the platform.") && f.Value != nil {
			check.That(*f.Value >= 1 && *f.Value <= math.MaxInt32, name, "Must be a number from 1 to 2147483647, or null.")
		}
		return f.Value
	}
	payload := limitValues{
		RPMLimit: limit("rpm_limit", in.RPMLimit), TPMLimit: limit("tpm_limit", in.TPMLimit),
		MaxConcurrentRequests: limit("max_concurrent_requests", in.MaxConcurrentRequests),
	}
	checkReason(&check, &in.Reason)
	if err := check.Err(); err != nil {
		return approvals.Approval{}, err
	}
	return s.approvals.Request(ctx, c, session, claim, approvals.Proposal{
		Kind: approvals.OrgLimitChange, SubjectType: "organization", SubjectID: &id, OrgID: &id, Payload: payload, Reason: in.Reason,
	})
}
