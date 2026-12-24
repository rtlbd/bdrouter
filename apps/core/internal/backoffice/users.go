package backoffice

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/rtlbd/bdrouter/apps/core/internal/audit"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/problem"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/webapi"
	"github.com/rtlbd/bdrouter/apps/core/internal/staff"
)

const userQuery = `
	SELECT u.id, u.email, u.email_verified_at, u.display_name, u.status, u.last_login_at, u.created_at,
	       EXISTS (SELECT FROM user_mfa_factors f WHERE f.user_id = u.id AND f.confirmed_at IS NOT NULL) AS mfa_enabled
	  FROM users u `

func user(ctx context.Context, tx pgx.Tx, id uuid.UUID) (User, error) {
	rows, _ := tx.Query(ctx, userQuery+"WHERE u.id = $1", id)
	u, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByName[User])
	if errors.Is(err, pgx.ErrNoRows) {
		return User{}, problem.NotFound
	}
	if err != nil {
		return User{}, fmt.Errorf("read a user: %w", err)
	}
	return u, nil
}

// ListUsers searches by address and by status.
func (s *Service) ListUsers(ctx context.Context, c webapi.Client, session staff.Session, email, status string, page webapi.Page) (webapi.List[User], error) {
	email = strings.TrimSpace(email)
	return within(ctx, s, func(tx pgx.Tx) (list webapi.List[User], _ error) {
		rows, _ := tx.Query(ctx, userQuery+`
			 WHERE u.id < $1 AND ($2 = '' OR u.email = $2::citext) AND ($3 = '' OR u.status = $3)
			 ORDER BY u.id DESC LIMIT $4`, page.Before, email, status, page.Limit+1)
		found, err := pgx.CollectRows(rows, pgx.RowToStructByName[User])
		if err != nil {
			return list, fmt.Errorf("list the users: %w", err)
		}
		list = webapi.ListOf(found, page, func(u User) uuid.UUID { return u.ID })
		return list, write(ctx, tx, c, session, audit.UsersViewed, target{kind: "user"}, nil,
			filters(map[string]bool{"email": email != "", "status": status != ""}))
	})
}

// User returns one user.
func (s *Service) User(ctx context.Context, c webapi.Client, session staff.Session, id uuid.UUID) (UserDetail, error) {
	return within(ctx, s, func(tx pgx.Tx) (d UserDetail, err error) {
		if d.User, err = user(ctx, tx, id); err != nil {
			return d, err
		}
		rows, _ := tx.Query(ctx, `
			SELECT o.id, o.name, o.slug, o.type, o.status, m.role
			  FROM organization_members m JOIN organizations o ON o.id = m.org_id WHERE m.user_id = $1 ORDER BY o.id`, id)
		if d.Organizations, err = pgx.CollectRows(rows, pgx.RowToStructByName[Membership]); err != nil {
			return d, fmt.Errorf("read the organizations of a user: %w", err)
		}
		return d, write(ctx, tx, c, session, audit.UserViewed, target{kind: "user", id: id.String()}, nil, nil)
	})
}

// SetUserStatus disables or enables a user. Disabling revokes the sessions; the API keys belong to the
// organization and go on. The present status again changes and records nothing.
func (s *Service) SetUserStatus(ctx context.Context, c webapi.Client, session staff.Session, id uuid.UUID, in StatusChange) (User, error) {
	if err := in.check(); err != nil {
		return User{}, err
	}
	return within(ctx, s, func(tx pgx.Tx) (u User, _ error) {
		if err := session.Hold(ctx, tx); err != nil {
			return u, err
		}
		var old string
		err := tx.QueryRow(ctx, "SELECT status FROM users WHERE id = $1 FOR UPDATE", id).Scan(&old)
		if errors.Is(err, pgx.ErrNoRows) {
			return u, problem.NotFound
		}
		if err != nil {
			return u, fmt.Errorf("lock a user: %w", err)
		}
		if old == "deleted" {
			return u, problem.Conflict.With("The user is deleted.")
		}
		if old != in.Status {
			if _, err := tx.Exec(ctx, "UPDATE users SET status = $2, updated_at = now() WHERE id = $1", id, in.Status); err != nil {
				return u, fmt.Errorf("set the status of a user: %w", err)
			}
			// Also when the user is enabled again: a session from before must not come back to life.
			if _, err := tx.Exec(ctx, "UPDATE sessions SET revoked_at = now() WHERE user_id = $1 AND revoked_at IS NULL", id); err != nil {
				return u, fmt.Errorf("revoke the sessions of a user: %w", err)
			}
		}
		if u, err = user(ctx, tx, id); err != nil || old == in.Status {
			return u, err
		}
		return u, write(ctx, tx, c, session, audit.UserStatusChanged, target{kind: "user", id: id.String()},
			map[string]any{"status": old}, map[string]any{"status": in.Status, "reason": in.Reason})
	})
}
