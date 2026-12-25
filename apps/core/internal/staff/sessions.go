package staff

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/rtlbd/bdrouter/apps/core/internal/audit"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/crypto"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/problem"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/webapi"
	"github.com/rtlbd/bdrouter/apps/core/internal/securityevents"
)

// userColumns are the fields of User. The table is u.
const userColumns = `u.id, u.email, u.role, u.status, u.totp_confirmed_at IS NOT NULL AS totp_confirmed, u.last_login_at, u.created_at, u.updated_at`

// scanUser reads userColumns, and then the columns that follow them.
func scanUser(row pgx.Row, u *User, more ...any) error {
	return row.Scan(append([]any{&u.ID, &u.Email, &u.Role, &u.Status, &u.TOTPConfirmed, &u.LastLoginAt, &u.CreatedAt, &u.UpdatedAt}, more...)...)
}

// valid is the condition of a session s of the user u that may still be used: $1 is the idle limit
// and $2 the time that a session waits for its second factor.
const valid = `s.revoked_at IS NULL AND s.expires_at > now() AND s.last_seen_at > now() - $1::interval AND u.status = 'active'
	AND (s.mfa_verified_at IS NOT NULL OR s.created_at > now() - $2::interval)`

// FindSession implements webapi.SessionOptions.Find. It is complete only when mfa_verified_at is
// set: there is no staff login without a second factor. A session that is not complete ends
// PendingLifetime after the password. It notes the visit, at most once a minute.
func (s *Service) FindSession(ctx context.Context, token string) (Session, bool, error) {
	found := Session{tokenHash: s.tokens.Hash(token)}
	var seen time.Duration // since the visit that was noted last
	err := scanUser(s.Pool.QueryRow(ctx, `
		SELECT `+userColumns+`, s.id, s.mfa_verified_at, now() - s.last_seen_at
		  FROM staff_sessions s JOIN staff_users u ON u.id = s.staff_user_id
		 WHERE s.token_hash = $3 AND `+valid, s.Sessions.Idle, PendingLifetime, found.tokenHash),
		&found.User, &found.ID, &found.MFAVerifiedAt, &seen)
	if errors.Is(err, pgx.ErrNoRows) {
		return Session{}, false, problem.Unauthenticated
	}
	if err != nil {
		return Session{}, false, fmt.Errorf("find a staff session: %w", err)
	}
	// With a very short idle limit, a visit that is not noted for a minute would end the session.
	if seen > min(time.Minute, s.Sessions.Idle/10) {
		if _, err := s.Pool.Exec(ctx, "UPDATE staff_sessions SET last_seen_at = now() WHERE id = $1", found.ID); err != nil {
			return Session{}, false, fmt.Errorf("note the visit of a staff session: %w", err)
		}
	}
	return found, found.MFAVerifiedAt != nil, nil
}

// Hold is the first statement of a transaction in which a staff user changes something. It locks
// the user, and refuses with problem.Unauthenticated when the account or the session has ended or
// the role has changed since the request began. From then on no statement of the transaction waits
// longer than audit.LockTimeout for a lock: others wait for the user meanwhile, and the connections
// are few. What gives up is a 503, see problem.Write.
func (s Session) Hold(ctx context.Context, tx pgx.Tx) error {
	_, err := s.hold(ctx, tx)
	return err
}

// hold returns the present hash of the password.
func (s Session) hold(ctx context.Context, tx pgx.Tx) (passwordHash string, _ error) {
	if _, err := tx.Exec(ctx, "SELECT set_config('lock_timeout', $1, true)", audit.LockTimeout.String()); err != nil {
		return "", fmt.Errorf("limit the wait for locks: %w", err)
	}
	err := tx.QueryRow(ctx, "SELECT password_hash FROM staff_users WHERE id = $1 AND status = 'active' AND role = $2 FOR UPDATE",
		s.User.ID, s.User.Role).Scan(&passwordHash)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", problem.Unauthenticated
	}
	if err != nil {
		return "", fmt.Errorf("lock the staff user: %w", err)
	}
	// Whoever ends the sessions of a user locks the user first, so this answer stays true.
	var live bool
	if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT FROM staff_sessions WHERE id = $1 AND revoked_at IS NULL)", s.ID).Scan(&live); err != nil {
		return "", fmt.Errorf("check the staff session: %w", err)
	}
	if !live {
		return "", problem.Unauthenticated
	}
	return passwordHash, nil
}

// start inserts a session that awaits the second factor.
func (s *Service) start(ctx context.Context, tx pgx.Tx, c webapi.Client, userID, sessionID uuid.UUID) (token string, _ error) {
	token = crypto.NewToken()
	var ip any
	if c.IP.IsValid() {
		ip = c.IP
	}
	_, err := tx.Exec(ctx, `INSERT INTO staff_sessions (id, staff_user_id, token_hash, ip, user_agent, expires_at)
	                        VALUES ($1, $2, $3, $4, nullif($5, ''), now() + $6::interval)`,
		sessionID, userID, s.tokens.Hash(token), ip, c.UserAgent, s.Sessions.Lifetime)
	if err != nil {
		return "", fmt.Errorf("start a staff session: %w", err)
	}
	return token, nil
}

// rotate gives a session a new token. Of two requests that do it at once, one is refused.
func (s *Service) rotate(ctx context.Context, tx pgx.Tx, session Session, passedFactor bool) (token string, _ error) {
	token = crypto.NewToken()
	tag, err := tx.Exec(ctx, `
		UPDATE staff_sessions
		   SET token_hash = $3, last_seen_at = now(), mfa_verified_at = CASE WHEN $4 THEN now() ELSE mfa_verified_at END
		 WHERE id = $1 AND token_hash = $2 AND revoked_at IS NULL`, session.ID, session.tokenHash, s.tokens.Hash(token), passedFactor)
	if err != nil {
		return "", fmt.Errorf("rotate the token of a staff session: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return "", problem.Unauthenticated
	}
	return token, nil
}

// revokeSessions ends the sessions of a user, except one if it is set.
func revokeSessions(ctx context.Context, tx pgx.Tx, userID uuid.UUID, except uuid.UUID) error {
	if _, err := tx.Exec(ctx, "UPDATE staff_sessions SET revoked_at = now() WHERE staff_user_id = $1 AND id <> $2 AND revoked_at IS NULL",
		userID, except); err != nil {
		return fmt.Errorf("revoke the staff sessions: %w", err)
	}
	return nil
}

// Logout revokes the session.
func (s *Service) Logout(ctx context.Context, _ webapi.Client, session Session) error {
	if _, err := s.Pool.Exec(ctx, "UPDATE staff_sessions SET revoked_at = now() WHERE id = $1 AND revoked_at IS NULL", session.ID); err != nil {
		return fmt.Errorf("end a staff session: %w", err)
	}
	return nil
}

// ListSessions returns the valid sessions of the caller, those that await the second factor included.
func (s *Service) ListSessions(ctx context.Context, session Session, page webapi.Page) (webapi.List[SessionView], error) {
	rows, _ := s.Pool.Query(ctx, `
		SELECT s.id, host(s.ip) AS ip, s.user_agent, s.created_at, s.last_seen_at, s.expires_at, s.id = $4 AS current
		  FROM staff_sessions s JOIN staff_users u ON u.id = s.staff_user_id
		 WHERE s.staff_user_id = $3 AND s.id < $5 AND `+valid+`
		 ORDER BY s.id DESC LIMIT $6`, s.Sessions.Idle, PendingLifetime, session.User.ID, session.ID, page.Before, page.Limit+1)
	sessions, err := pgx.CollectRows(rows, pgx.RowToStructByName[SessionView])
	if err != nil {
		return webapi.List[SessionView]{}, fmt.Errorf("list the staff sessions: %w", err)
	}
	return webapi.ListOf(sessions, page, func(v SessionView) uuid.UUID { return v.ID }), nil
}

// RevokeSession ends one session of the caller.
func (s *Service) RevokeSession(ctx context.Context, c webapi.Client, session Session, id uuid.UUID) error {
	return pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := session.Hold(ctx, tx); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `UPDATE staff_sessions SET revoked_at = now()
		                           WHERE id = $1 AND staff_user_id = $2 AND revoked_at IS NULL AND expires_at > now()`, id, session.User.ID)
		if err != nil {
			return fmt.Errorf("revoke a staff session: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return problem.NotFound
		}
		if err := securityevents.Write(ctx, tx, securityevents.Event{
			Kind: securityevents.SessionRevoked, ActorType: securityevents.Staff, ActorID: &session.User.ID, IP: c.IP,
			Detail: map[string]any{"cause": "user"},
		}); err != nil {
			return err
		}
		return s.write(ctx, tx, c, session.User.ID, audit.StaffSessionRevoked, nil, map[string]any{"session_id": id})
	})
}

// write appends the audit row of a change that a staff user made to the own account.
func (s *Service) write(ctx context.Context, tx pgx.Tx, c webapi.Client, id uuid.UUID, action audit.Action, before, after map[string]any) error {
	return audit.Write(ctx, tx, audit.Entry{
		Actor: audit.Staff(id), Action: action, TargetType: "staff_user", TargetID: id.String(), Client: c, Before: before, After: after,
	})
}

// DeleteExpired removes the sessions of staff that ended more than 30 days ago (a working default,
// OD-14). It calls a function of the database, because the worker has no right on the tables of staff;
// the function has the period and a batch of its own, 1000 rows. The recovery codes go when the user
// makes new ones or loses the factor.
func DeleteExpired(ctx context.Context, pool *pgxpool.Pool, _ int) (int64, error) {
	var deleted int64
	if err := pool.QueryRow(ctx, "SELECT delete_expired_staff_sessions()").Scan(&deleted); err != nil {
		return 0, fmt.Errorf("delete old staff sessions: %w", err)
	}
	return deleted, nil
}
