package staff

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/rtlbd/bdrouter/apps/core/internal/audit"
	"github.com/rtlbd/bdrouter/apps/core/internal/idempotency"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/crypto"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/problem"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/webapi"
)

// List returns staff users.
func (s *Service) List(ctx context.Context, f Filter, page webapi.Page) (webapi.List[User], error) {
	rows, _ := s.Pool.Query(ctx, `
		SELECT `+userColumns+` FROM staff_users u
		 WHERE u.id < $1 AND ($2 = '' OR u.role = $2) AND ($3 = '' OR u.status = $3)
		 ORDER BY u.id DESC LIMIT $4`, page.Before, f.Role, f.Status, page.Limit+1)
	users, err := pgx.CollectRows(rows, pgx.RowToStructByName[User])
	if err != nil {
		return webapi.List[User]{}, fmt.Errorf("list the staff users: %w", err)
	}
	return webapi.ListOf(users, page, func(u User) uuid.UUID { return u.ID }), nil
}

// Get returns one staff user.
func (s *Service) Get(ctx context.Context, id uuid.UUID) (user User, _ error) {
	err := scanUser(s.Pool.QueryRow(ctx, "SELECT "+userColumns+" FROM staff_users u WHERE u.id = $1", id), &user)
	if errors.Is(err, pgx.ErrNoRows) {
		return User{}, problem.NotFound
	}
	if err != nil {
		return User{}, fmt.Errorf("read a staff user: %w", err)
	}
	return user, nil
}

// insert makes a staff user, or finds that the address is taken. by is nil on the command line.
func insert(ctx context.Context, tx pgx.Tx, email string, role Role, passwordHash string, by *uuid.UUID) (user User, taken bool, _ error) {
	err := scanUser(tx.QueryRow(ctx, `
		INSERT INTO staff_users AS u (id, email, role, password_hash, created_by, access_changed_by, access_changed_at)
		VALUES ($1, $2, $3, $4, $5, $5, CASE WHEN $5::uuid IS NOT NULL THEN now() END)
		ON CONFLICT (email) DO NOTHING RETURNING `+userColumns, ids.New(), email, role, passwordHash, by), &user)
	if errors.Is(err, pgx.ErrNoRows) {
		return User{}, true, nil
	}
	if err != nil {
		return User{}, false, fmt.Errorf("create a staff user: %w", err)
	}
	return user, false, nil
}

func checkRole(c *problem.Check, role Role) {
	c.That(slices.Contains(everyRole, role), "role", "Must be one of owner, finance, support, catalog, readonly.")
}

// Create makes a staff user, who enrols a second factor with the first login. It records the caller
// in created_by and access_changed_by, and raises an alert: whoever makes an account can use it.
func (s *Service) Create(ctx context.Context, c webapi.Client, session Session, claim *idempotency.Claim, in NewUser) (Created, error) {
	var check problem.Check
	email := checkEmail(&check, in.Email)
	checkRole(&check, in.Role)
	if err := check.Err(); err != nil {
		return Created{}, err
	}
	password := crypto.NewPassword()
	hash, err := s.Passwords.Hash(ctx, password)
	if err != nil {
		return Created{}, fmt.Errorf("hash a staff password: %w", err)
	}
	by := session.User.ID
	var user User
	err = pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := session.Hold(ctx, tx); err != nil {
			return err
		}
		var taken bool
		if user, taken, err = insert(ctx, tx, email, in.Role, hash, &by); err != nil {
			return err
		}
		if taken {
			return problem.Conflict.With("A staff user has this address.")
		}
		if err := claim.Complete(ctx, tx, idempotency.Result{Status: 201, ResourceType: "staff_user", ResourceID: user.ID}); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{
			Actor: audit.Staff(by), Action: audit.StaffCreated, TargetType: "staff_user", TargetID: user.ID.String(), Client: c,
			After: map[string]any{"email": user.Email, "role": user.Role, "status": user.Status},
		})
	})
	if err != nil {
		return Created{}, err
	}
	s.alert("access_changed", user.ID, "change", "created", "by", by.String())
	return Created{User: user, InitialPassword: password}, nil
}

// Update changes the role or the status and revokes the sessions of the user. It refuses, with
// problem.Conflict, to leave the platform without an active owner, also when two owners do it to
// each other at the same time. Every change is recorded in access_changed_by and raises an alert,
// like Create. Disabling is one of them: whoever disables everybody else would be a single operator.
func (s *Service) Update(ctx context.Context, c webapi.Client, session Session, id uuid.UUID, change Change) (User, error) {
	var check problem.Check
	if check.That(!change.Role.Set || change.Role.Value != nil, "role", "Must not be null."); change.Role.Value != nil {
		checkRole(&check, *change.Role.Value)
	}
	if check.That(!change.Status.Set || change.Status.Value != nil, "status", "Must not be null."); change.Status.Value != nil {
		check.That(slices.Contains([]string{"active", "disabled"}, *change.Status.Value), "status", "Must be one of active, disabled.")
	}
	if err := check.Err(); err != nil {
		return User{}, err
	}
	by := session.User.ID
	var user User
	changed := false
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		// Everybody who counts for the rule below, in an order that all such transactions share. A
		// row that changed while this statement waited for it is read as it is now.
		rows, _ := tx.Query(ctx, `
			SELECT `+userColumns+` FROM staff_users u
			 WHERE u.id IN ($1, $2) OR (u.role = 'owner' AND u.status = 'active') ORDER BY u.id FOR UPDATE`, by, id)
		locked, err := pgx.CollectRows(rows, pgx.RowToStructByName[User])
		if err != nil {
			return fmt.Errorf("lock the staff users: %w", err)
		}
		at := slices.IndexFunc(locked, func(u User) bool { return u.ID == id })
		if at < 0 {
			return problem.NotFound
		}
		old := locked[at]
		user = old
		if change.Role.Set {
			user.Role = *change.Role.Value
		}
		if change.Status.Set {
			user.Status = *change.Status.Value
		}
		locked[at] = user
		// This comes before the check of the caller, so that the second of two owners who disable each
		// other learns the reason.
		if !slices.ContainsFunc(locked, func(u User) bool { return u.Role == Owner && u.Status == "active" }) {
			return problem.Conflict.With("The platform needs an active owner.")
		}
		if err := session.Hold(ctx, tx); err != nil {
			return err
		}
		if user == old {
			return nil
		}

		before, after := map[string]any{}, map[string]any{}
		if user.Role != old.Role {
			before["role"], after["role"] = old.Role, user.Role
		}
		if user.Status != old.Status {
			before["status"], after["status"] = old.Status, user.Status
		}
		changed = true
		if err := tx.QueryRow(ctx, `
			UPDATE staff_users SET role = $2, status = $3, updated_at = now(), access_changed_by = $4, access_changed_at = now()
			 WHERE id = $1 RETURNING updated_at`, id, user.Role, user.Status, by).Scan(&user.UpdatedAt); err != nil {
			return fmt.Errorf("change a staff user: %w", err)
		}
		if err := revokeSessions(ctx, tx, id, uuid.Nil); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{
			Actor: audit.Staff(by), Action: audit.StaffUpdated, TargetType: "staff_user", TargetID: id.String(), Client: c, Before: before, After: after,
		})
	})
	if err != nil {
		return User{}, err
	}
	if changed {
		s.alert("access_changed", id, "change", "updated", "by", by.String())
	}
	return user, nil
}
