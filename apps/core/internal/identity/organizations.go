package identity

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/rtlbd/bdrouter/apps/core/internal/audit"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/problem"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/webapi"
)

// Me is the answer of GET /me.
type Me struct {
	User          User         `json:"user"`
	Organizations []Membership `json:"organizations"`
}

// Membership is an organization in the profile of its member.
type Membership struct {
	ID   uuid.UUID `json:"id"`
	Name string    `json:"name"`
	Slug string    `json:"slug"`
	Type string    `json:"type"`
	Role string    `json:"role"`
}

// Organization is an organization as its member sees it.
type Organization struct {
	ID           uuid.UUID `json:"id"`
	Name         string    `json:"name"`
	Slug         string    `json:"slug"`
	Type         string    `json:"type"`
	Status       string    `json:"status"`
	Country      *string   `json:"country"`
	BillingEmail *string   `json:"billing_email"`
	Limits       Limits    `json:"limits"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// Limits are what staff set for an organization. nil means the default of the platform.
type Limits struct {
	RPMLimit              *int64 `json:"rpm_limit"`
	TPMLimit              *int64 `json:"tpm_limit"`
	MaxConcurrentRequests *int64 `json:"max_concurrent_requests"`
}

// OrganizationChange is the body of PATCH /orgs/{org_id}.
type OrganizationChange struct {
	Name         webapi.Field[string] `json:"name"` // null is refused
	Country      webapi.Field[string] `json:"country"`
	BillingEmail webapi.Field[string] `json:"billing_email"`
}

// NotificationSettings are the answer of the notification settings.
type NotificationSettings struct {
	LowBalanceEnabled    bool       `json:"low_balance_enabled"`
	BillingEmails        []string   `json:"billing_emails"`
	LowBalanceLastSentAt *time.Time `json:"low_balance_last_sent_at"`
}

// NotificationChange is the body of PATCH notification-settings. Neither field accepts null.
type NotificationChange struct {
	LowBalanceEnabled webapi.Field[bool]     `json:"low_balance_enabled"`
	BillingEmails     webapi.Field[[]string] `json:"billing_emails"`
}

// Member returns nil when the user belongs to the organization, and problem.NotFound otherwise,
// whether or not the organization exists. The router calls it for every path with an
// organization, so that no handler can forget it. The methods below take only ids that passed it.
func (s *Service) Member(ctx context.Context, userID, orgID uuid.UUID) error {
	var member bool
	if err := s.Pool.QueryRow(ctx, "SELECT EXISTS (SELECT FROM organization_members WHERE org_id = $1 AND user_id = $2)", orgID, userID).
		Scan(&member); err != nil {
		return fmt.Errorf("find a member: %w", err)
	}
	if !member {
		return problem.NotFound
	}
	return nil
}

// Me returns the profile of the user.
func (s *Service) Me(ctx context.Context, session Session) (Me, error) {
	rows, err := s.Pool.Query(ctx, `
		SELECT o.id, o.name, o.slug, o.type, m.role
		  FROM organization_members m JOIN organizations o ON o.id = m.org_id
		 WHERE m.user_id = $1 ORDER BY o.id DESC`, session.User.ID)
	if err != nil {
		return Me{}, fmt.Errorf("list the memberships: %w", err)
	}
	organizations, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Membership])
	if err != nil {
		return Me{}, fmt.Errorf("list the memberships: %w", err)
	}
	return Me{User: session.User, Organizations: organizations}, nil
}

const selectOrganization = `
	SELECT o.id, o.name, o.slug, o.type, o.status, o.country, o.billing_email::text,
	       l.rpm_limit, l.tpm_limit, l.max_concurrent_requests, o.created_at, o.updated_at
	  FROM organizations o LEFT JOIN org_limits l ON l.org_id = o.id`

func scanOrganization(row pgx.CollectableRow) (Organization, error) {
	var o Organization
	err := row.Scan(&o.ID, &o.Name, &o.Slug, &o.Type, &o.Status, &o.Country, &o.BillingEmail,
		&o.Limits.RPMLimit, &o.Limits.TPMLimit, &o.Limits.MaxConcurrentRequests, &o.CreatedAt, &o.UpdatedAt)
	return o, err
}

// ListOrganizations returns the organizations of the user.
func (s *Service) ListOrganizations(ctx context.Context, session Session, page webapi.Page) (webapi.List[Organization], error) {
	rows, err := s.Pool.Query(ctx, selectOrganization+`
		  JOIN organization_members m ON m.org_id = o.id
		 WHERE m.user_id = $1 AND o.id < $2 ORDER BY o.id DESC LIMIT $3`, session.User.ID, page.Before, page.Limit+1)
	if err != nil {
		return webapi.List[Organization]{}, fmt.Errorf("list the organizations: %w", err)
	}
	organizations, err := pgx.CollectRows(rows, scanOrganization)
	if err != nil {
		return webapi.List[Organization]{}, fmt.Errorf("list the organizations: %w", err)
	}
	return webapi.ListOf(organizations, page, func(o Organization) uuid.UUID { return o.ID }), nil
}

// queryer is a pool or a transaction.
type queryer interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

func readOrganization(ctx context.Context, db queryer, id uuid.UUID) (Organization, error) {
	rows, err := db.Query(ctx, selectOrganization+" WHERE o.id = $1", id)
	if err != nil {
		return Organization{}, fmt.Errorf("read an organization: %w", err)
	}
	o, err := pgx.CollectExactlyOneRow(rows, scanOrganization)
	if errors.Is(err, pgx.ErrNoRows) {
		return Organization{}, problem.NotFound
	}
	if err != nil {
		return Organization{}, fmt.Errorf("read an organization: %w", err)
	}
	return o, nil
}

// lockOrganization is the first statement of a change, so that the old values in the audit log are those
// that the change replaced.
func lockOrganization(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	n, err := exec(ctx, tx, "lock an organization", "SELECT FROM organizations WHERE id = $1 FOR UPDATE", id)
	if err == nil && n == 0 {
		return problem.NotFound
	}
	return err
}

// Organization returns one organization.
func (s *Service) Organization(ctx context.Context, id uuid.UUID) (Organization, error) {
	return readOrganization(ctx, s.Pool, id)
}

// UpdateOrganization changes the fields that are set.
func (s *Service) UpdateOrganization(ctx context.Context, client webapi.Client, session Session, id uuid.UUID, change OrganizationChange) (Organization, error) {
	var check problem.Check
	if change.Name.Set && check.That(change.Name.Value != nil, "name", "Must not be null.") {
		*change.Name.Value = strings.TrimSpace(*change.Name.Value)
		check.Text("name", *change.Name.Value, 1, 100)
	}
	if country := change.Country.Value; country != nil {
		check.That(len(*country) == 2 && strings.Trim(*country, "ABCDEFGHIJKLMNOPQRSTUVWXYZ") == "", "country", "Must be a code of two capital letters.")
	}
	if email := change.BillingEmail.Value; email != nil {
		*email = emailAddress(&check, "billing_email", *email)
	}
	if err := check.Err(); err != nil {
		return Organization{}, err
	}

	var changed Organization
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := lockOrganization(ctx, tx, id); err != nil {
			return err
		}
		old, err := readOrganization(ctx, tx, id)
		if err != nil {
			return err
		}
		next, before, after := old, map[string]any{}, map[string]any{}
		if change.Name.Set && *change.Name.Value != old.Name {
			next.Name = *change.Name.Value
			before["name"], after["name"] = old.Name, next.Name
		}
		if change.Country.Set && !equal(change.Country.Value, old.Country) {
			next.Country = change.Country.Value
			before["country"], after["country"] = old.Country, next.Country
		}
		if change.BillingEmail.Set && !equal(change.BillingEmail.Value, old.BillingEmail) {
			next.BillingEmail = change.BillingEmail.Value
			before["billing_email"], after["billing_email"] = withoutAddress(old.BillingEmail), withoutAddress(next.BillingEmail)
		}
		if len(after) == 0 {
			changed = old
			return nil
		}
		if _, err := exec(ctx, tx, "change an organization", `UPDATE organizations SET name = $2, country = $3, billing_email = $4, updated_at = now()
		                                                       WHERE id = $1`, id, next.Name, next.Country, next.BillingEmail); err != nil {
			return err
		}
		if changed, err = readOrganization(ctx, tx, id); err != nil {
			return err
		}
		return auditOrganization(ctx, tx, client, session, id, audit.OrgUpdated, before, after)
	})
	if err != nil {
		return Organization{}, err
	}
	return changed, nil
}

func equal(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// withoutAddress stands for an address in the audit log, whose rows can never be redacted.
func withoutAddress(address *string) any {
	if address == nil {
		return nil
	}
	return "(an address)"
}

func auditOrganization(ctx context.Context, tx pgx.Tx, client webapi.Client, session Session, id uuid.UUID, action audit.Action, before, after map[string]any) error {
	return audit.Write(ctx, tx, audit.Entry{
		Actor: audit.User(session.User.ID), OrgID: &id, Action: action, TargetType: "organization", TargetID: id.String(),
		Client: client, Before: before, After: after,
	})
}

func readNotificationSettings(ctx context.Context, db querier, id uuid.UUID) (NotificationSettings, error) {
	n := NotificationSettings{}
	err := db.QueryRow(ctx, "SELECT low_balance_enabled, billing_emails, low_balance_last_sent_at FROM org_notification_settings WHERE org_id = $1", id).
		Scan(&n.LowBalanceEnabled, &n.BillingEmails, &n.LowBalanceLastSentAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return NotificationSettings{LowBalanceEnabled: true, BillingEmails: []string{}}, nil // the defaults of the columns
	}
	if err != nil {
		return NotificationSettings{}, fmt.Errorf("read the notification settings: %w", err)
	}
	return n, nil
}

// NotificationSettings returns the settings, or the defaults when nobody has changed them.
func (s *Service) NotificationSettings(ctx context.Context, id uuid.UUID) (NotificationSettings, error) {
	return readNotificationSettings(ctx, s.Pool, id)
}

const maxBillingEmails = 10

// UpdateNotificationSettings changes the fields that are set.
func (s *Service) UpdateNotificationSettings(ctx context.Context, client webapi.Client, session Session, id uuid.UUID, change NotificationChange) (NotificationSettings, error) {
	var check problem.Check
	check.That(!change.LowBalanceEnabled.Set || change.LowBalanceEnabled.Value != nil, "low_balance_enabled", "Must not be null.")
	var emails []string
	if change.BillingEmails.Set && check.That(change.BillingEmails.Value != nil, "billing_emails", "Must not be null.") &&
		check.That(len(*change.BillingEmails.Value) <= maxBillingEmails, "billing_emails", "Must not have more than 10 addresses.") {
		emails = make([]string, 0, len(*change.BillingEmails.Value))
		seen := map[string]bool{}
		for i, typed := range *change.BillingEmails.Value {
			field := fmt.Sprintf("billing_emails[%d]", i)
			email := emailAddress(&check, field, typed)
			check.That(!seen[strings.ToLower(email)], field, "Is in the list twice.")
			seen[strings.ToLower(email)] = true
			emails = append(emails, email)
		}
	}
	if err := check.Err(); err != nil {
		return NotificationSettings{}, err
	}

	var next NotificationSettings
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := lockOrganization(ctx, tx, id); err != nil {
			return err
		}
		old, err := readNotificationSettings(ctx, tx, id)
		if err != nil {
			return err
		}
		next = old
		before, after := map[string]any{}, map[string]any{}
		if v := change.LowBalanceEnabled.Value; v != nil && *v != old.LowBalanceEnabled {
			next.LowBalanceEnabled = *v
			before["low_balance_enabled"], after["low_balance_enabled"] = old.LowBalanceEnabled, *v
		}
		if change.BillingEmails.Set && !slices.Equal(emails, old.BillingEmails) {
			next.BillingEmails = emails
			// Only how many: the log keeps no address.
			before["billing_emails"], after["billing_emails"] = len(old.BillingEmails), len(emails)
		}
		if len(after) == 0 {
			return nil
		}
		if _, err := exec(ctx, tx, "change the notification settings", `
			INSERT INTO org_notification_settings (org_id, low_balance_enabled, billing_emails) VALUES ($1, $2, $3)
			ON CONFLICT (org_id) DO UPDATE SET low_balance_enabled = excluded.low_balance_enabled, billing_emails = excluded.billing_emails`,
			id, next.LowBalanceEnabled, next.BillingEmails); err != nil {
			return err
		}
		return auditOrganization(ctx, tx, client, session, id, audit.OrgNotificationsUpdated, before, after)
	})
	if err != nil {
		return NotificationSettings{}, err
	}
	return next, nil
}
