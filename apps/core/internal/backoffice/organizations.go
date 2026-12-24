package backoffice

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/rtlbd/bdrouter/apps/core/internal/audit"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/problem"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/webapi"
	"github.com/rtlbd/bdrouter/apps/core/internal/staff"
)

const organizationQuery = `
	SELECT o.id, o.name, o.slug, o.type, o.status, o.country, o.billing_email, o.created_at, o.updated_at, ` + limitColumns + `
	  FROM organizations o LEFT JOIN org_limits l ON l.org_id = o.id `

func scanOrganization(row pgx.CollectableRow) (o Organization, _ error) {
	return o, row.Scan(append([]any{&o.ID, &o.Name, &o.Slug, &o.Type, &o.Status, &o.Country, &o.BillingEmail, &o.CreatedAt, &o.UpdatedAt},
		o.Limits.fields()...)...)
}

func organization(ctx context.Context, tx pgx.Tx, id uuid.UUID) (Organization, error) {
	rows, _ := tx.Query(ctx, organizationQuery+"WHERE o.id = $1", id)
	o, err := pgx.CollectExactlyOneRow(rows, scanOrganization)
	if errors.Is(err, pgx.ErrNoRows) {
		return Organization{}, problem.NotFound
	}
	if err != nil {
		return Organization{}, fmt.Errorf("read an organization: %w", err)
	}
	return o, nil
}

func organizationTarget(id uuid.UUID) target {
	return target{kind: "organization", id: id.String(), orgID: &id}
}

// ListOrganizations searches by a part of the name or the slug, and by status. It is audited like
// ListUsers: a personal organization has the name of its owner, and there can be an address for bills.
func (s *Service) ListOrganizations(ctx context.Context, c webapi.Client, session staff.Session, text, status string, page webapi.Page) (webapi.List[Organization], error) {
	return within(ctx, s, func(tx pgx.Tx) (list webapi.List[Organization], _ error) {
		// strpos has no pattern characters, unlike LIKE.
		rows, _ := tx.Query(ctx, organizationQuery+`
			 WHERE o.id < $1 AND ($2 = '' OR strpos(lower(o.name), lower($2)) > 0 OR strpos(o.slug, lower($2)) > 0) AND ($3 = '' OR o.status = $3)
			 ORDER BY o.id DESC LIMIT $4`, page.Before, text, status, page.Limit+1)
		found, err := pgx.CollectRows(rows, scanOrganization)
		if err != nil {
			return list, fmt.Errorf("list the organizations: %w", err)
		}
		list = webapi.ListOf(found, page, func(o Organization) uuid.UUID { return o.ID })
		return list, write(ctx, tx, c, session, audit.OrgsViewed, target{kind: "organization"}, nil,
			filters(map[string]bool{"q": text != "", "status": status != ""}))
	})
}

// Organization returns one organization. The wallet is missing for a role that may not see wallets.
func (s *Service) Organization(ctx context.Context, c webapi.Client, session staff.Session, id uuid.UUID) (OrganizationDetail, error) {
	return within(ctx, s, func(tx pgx.Tx) (d OrganizationDetail, err error) {
		if d.Organization, err = organization(ctx, tx, id); err != nil {
			return d, err
		}
		rows, _ := tx.Query(ctx, `
			SELECT m.user_id, u.email, u.display_name, m.role, m.created_at
			  FROM organization_members m JOIN users u ON u.id = m.user_id WHERE m.org_id = $1 ORDER BY m.created_at, m.user_id`, id)
		if d.Members, err = pgx.CollectRows(rows, pgx.RowToStructByName[Member]); err != nil {
			return d, fmt.Errorf("read the members: %w", err)
		}
		if session.User.Role.May(staff.ViewWallets) {
			rows, _ := tx.Query(ctx, walletQuery+"WHERE w.org_id = $1 ORDER BY w.id LIMIT 1", id) // there is one currency
			wallets, err := pgx.CollectRows(rows, pgx.RowToAddrOfStructByName[Wallet])
			if err != nil {
				return d, fmt.Errorf("read the wallet: %w", err)
			}
			if len(wallets) == 1 {
				d.Wallet = wallets[0]
			}
		}
		return d, write(ctx, tx, c, session, audit.OrgViewed, organizationTarget(id), nil, nil)
	})
}

// check checks the body of the requests that suspend and reactivate.
func (in *StatusChange) check() error {
	var check problem.Check
	check.That(in.Status == "active" || in.Status == "suspended", "status", "Must be one of active, suspended.")
	checkReason(&check, &in.Reason)
	return check.Err()
}

// SetOrganizationStatus suspends or reactivates. A closed organization is problem.Conflict. The Inference
// API follows within apikeys.MaxCacheAge. The present status again changes and records nothing.
func (s *Service) SetOrganizationStatus(ctx context.Context, c webapi.Client, session staff.Session, id uuid.UUID, in StatusChange) (Organization, error) {
	if err := in.check(); err != nil {
		return Organization{}, err
	}
	return within(ctx, s, func(tx pgx.Tx) (o Organization, _ error) {
		if err := session.Hold(ctx, tx); err != nil {
			return o, err
		}
		old, err := lockOrganization(ctx, tx, &id)
		if err != nil {
			return o, err
		}
		if old == "closed" {
			return o, errClosed
		}
		if old != in.Status {
			if _, err := tx.Exec(ctx, "UPDATE organizations SET status = $2, updated_at = now() WHERE id = $1", id, in.Status); err != nil {
				return o, fmt.Errorf("set the status of an organization: %w", err)
			}
		}
		if o, err = organization(ctx, tx, id); err != nil || old == in.Status {
			return o, err
		}
		return o, write(ctx, tx, c, session, audit.OrgStatusChanged, organizationTarget(id),
			map[string]any{"status": old}, map[string]any{"status": in.Status, "reason": in.Reason})
	})
}
