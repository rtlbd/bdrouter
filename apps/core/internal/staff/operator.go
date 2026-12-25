package staff

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/rtlbd/bdrouter/apps/core/internal/audit"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/crypto"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/problem"
)

// Operator does the work of "bdrouter staff": it makes the first staff user and helps one who is
// locked out. Whoever can run it has access to the deployment. Its audit rows have the actor
// audit.System. Its errors are for the terminal.
type Operator struct {
	pool      *pgxpool.Pool
	passwords *crypto.Passwords
}

// NewOperator returns an operator.
func NewOperator(pool *pgxpool.Pool, passwords *crypto.Passwords) *Operator {
	return &Operator{pool: pool, passwords: passwords}
}

// The refusals of the operator.
var (
	errEmail     = errors.New("the email address is not valid")
	errRole      = errors.New("the role must be one of owner, finance, support, catalog, readonly")
	errTaken     = errors.New("a staff user has this address")
	errNoSuch    = errors.New("no staff user has this address")
	errNotOpened = errors.New("stored TOTP secrets that neither the current nor the previous key opens")
)

// Create makes a staff user and returns the generated password, for standard output only. created_by
// and access_changed_by stay empty, so the user may take part in approvals at once.
func (o *Operator) Create(ctx context.Context, email string, role Role) (password string, _ error) {
	var check problem.Check
	if email = checkEmail(&check, email); check.Err() != nil {
		return "", errEmail
	}
	if !slices.Contains(everyRole, role) {
		return "", errRole
	}
	password, hash, err := o.newPassword(ctx)
	if err != nil {
		return "", err
	}
	err = pgx.BeginFunc(ctx, o.pool, func(tx pgx.Tx) error {
		user, taken, err := insert(ctx, tx, email, role, hash, nil)
		if err != nil {
			return err
		}
		if taken {
			return errTaken
		}
		return o.write(ctx, tx, user.ID, audit.StaffCreated, map[string]any{"email": user.Email, "role": user.Role, "status": user.Status})
	})
	if err != nil {
		return "", err
	}
	return password, nil
}

func (o *Operator) newPassword(ctx context.Context) (password, hash string, _ error) {
	password = crypto.NewPassword()
	hash, err := o.passwords.Hash(ctx, password)
	if err != nil {
		return "", "", fmt.Errorf("hash the password: %w", err)
	}
	return password, hash, nil
}

func (o *Operator) write(ctx context.Context, tx pgx.Tx, id uuid.UUID, action audit.Action, after map[string]any) error {
	return audit.Write(ctx, tx, audit.Entry{Actor: audit.System, Action: action, TargetType: "staff_user", TargetID: id.String(), After: after})
}

// ResetPassword sets a generated password, revokes every session, sets the count of wrong codes to
// zero, and returns the password.
func (o *Operator) ResetPassword(ctx context.Context, email string) (password string, _ error) {
	return o.reset(ctx, email, audit.StaffPasswordReset, func(pgx.Tx, uuid.UUID) error { return nil })
}

// ResetTOTP does what ResetPassword does, and removes the second factor and the recovery codes. The
// user enrols a new factor with the next login. The password is new because that login needs nothing
// else: whoever knew the old one could set up a factor first.
func (o *Operator) ResetTOTP(ctx context.Context, email string) (password string, _ error) {
	return o.reset(ctx, email, audit.StaffTOTPReset, func(tx pgx.Tx, id uuid.UUID) error {
		if _, err := tx.Exec(ctx, `UPDATE staff_users SET totp_secret_encrypted = NULL, totp_confirmed_at = NULL, last_used_step = NULL, updated_at = now()
		                            WHERE id = $1`, id); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "DELETE FROM staff_recovery_codes WHERE staff_user_id = $1", id)
		return err
	})
}

// reset sets a generated password, changes what else a login needs, and ends every session that an
// older one gave.
func (o *Operator) reset(ctx context.Context, email string, action audit.Action, change func(pgx.Tx, uuid.UUID) error) (password string, _ error) {
	var check problem.Check
	if email = checkEmail(&check, email); check.Err() != nil {
		return "", errEmail
	}
	password, hash, err := o.newPassword(ctx)
	if err != nil {
		return "", err
	}
	err = pgx.BeginFunc(ctx, o.pool, func(tx pgx.Tx) error {
		var id uuid.UUID
		err := tx.QueryRow(ctx, "SELECT id FROM staff_users WHERE email = $1 FOR UPDATE", email).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			return errNoSuch
		}
		if err != nil {
			return fmt.Errorf("lock the staff user: %w", err)
		}
		if _, err := tx.Exec(ctx, "UPDATE staff_users SET password_hash = $2, failed_codes = 0, updated_at = now() WHERE id = $1", id, hash); err != nil {
			return fmt.Errorf("set the password: %w", err)
		}
		if err := change(tx, id); err != nil {
			return fmt.Errorf("change the staff user: %w", err)
		}
		if err := revokeSessions(ctx, tx, id, uuid.Nil); err != nil {
			return err
		}
		return o.write(ctx, tx, id, action, nil)
	})
	if err != nil {
		return "", err
	}
	return password, nil
}

// rotationBatch is how many secrets one transaction of the rotation seals again.
const rotationBatch = 200

// RotateTOTPKeys seals every stored TOTP secret of staff and customers again that is not under the
// current key, and returns how many. It can be repeated after an interruption. Processes that still
// have the old key as the current one can store more of them, so run it after their restart. A
// secret that does not open is left alone and reported at the end. The secrets of customers are not
// for the role of staff, so their half has a pool with the role of the Management API.
func (o *Operator) RotateTOTPKeys(ctx context.Context, customerPool *pgxpool.Pool, staffKeys, customerKeys config.Keys) (staff, customers int, _ error) {
	staff, staffErr := rotate(ctx, o.pool, staffKeys, "staff",
		"SELECT id, totp_secret_encrypted FROM staff_users WHERE id > $1 AND totp_secret_encrypted IS NOT NULL ORDER BY id LIMIT $2 FOR UPDATE",
		"UPDATE staff_users SET totp_secret_encrypted = $2 WHERE id = $1")
	customers, customersErr := rotate(ctx, customerPool, customerKeys, "customers",
		"SELECT user_id, secret_encrypted FROM user_mfa_factors WHERE type = 'totp' AND user_id > $1 ORDER BY user_id LIMIT $2 FOR UPDATE",
		"UPDATE user_mfa_factors SET secret_encrypted = $2 WHERE user_id = $1 AND type = 'totp'")
	return staff, customers, errors.Join(staffErr, customersErr)
}

func rotate(ctx context.Context, pool *pgxpool.Pool, keys config.Keys, surface, read, update string) (sealed int, _ error) {
	sealer := crypto.NewSealer(keys, crypto.ForTOTPSecrets)
	type row struct {
		Owner  uuid.UUID
		Sealed []byte
	}
	damaged := 0
	after := uuid.Nil
	for {
		done, last := 0, false
		err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			rows, _ := tx.Query(ctx, read, after, rotationBatch)
			batch, err := pgx.CollectRows(rows, pgx.RowToStructByPos[row])
			if err != nil {
				return err
			}
			last = len(batch) < rotationBatch
			for _, r := range batch {
				after = r.Owner
				secret, outdated, err := sealer.Open(r.Sealed, r.Owner.String())
				if err != nil {
					damaged++
					continue
				}
				if !outdated {
					continue
				}
				if _, err := tx.Exec(ctx, update, r.Owner, sealer.Seal(secret, r.Owner.String())); err != nil {
					return err
				}
				done++
			}
			if done == 0 {
				return nil
			}
			return audit.Write(ctx, tx, audit.Entry{Actor: audit.System, Action: audit.TOTPKeysRotated, TargetType: "secrets",
				After: map[string]any{"surface": surface, "count": done, "key_version": keys.Version}})
		})
		if err != nil {
			return sealed, fmt.Errorf("rotate the TOTP keys of %s: %w", surface, err)
		}
		sealed += done
		if last {
			break
		}
	}
	if damaged > 0 {
		return sealed, fmt.Errorf("%s: %d %w", surface, damaged, errNotOpened)
	}
	return sealed, nil
}
