package identity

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
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/problem"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/webapi"
	"github.com/rtlbd/bdrouter/apps/core/internal/securityevents"
)

// PendingLifetime is how long a session waits for its second factor.
const PendingLifetime = 10 * time.Minute

// A session s of the user u is valid under these conditions.
const (
	complete     = `(s.mfa_verified_at IS NOT NULL OR NOT ` + hasFactor + `)`
	validSession = `s.revoked_at IS NULL AND s.expires_at > now() AND s.last_seen_at > now() - @idle::interval
	                AND u.status = 'active' AND (` + complete + ` OR s.created_at > now() - @pending::interval)`
)

func (s *Service) limits(args pgx.NamedArgs) pgx.NamedArgs {
	args["idle"], args["pending"] = s.Sessions.Idle, PendingLifetime
	return args
}

// FindSession implements webapi.SessionOptions.Find. A session is valid when it is not revoked, both
// limits of its lifetime are ahead, and its user is active. It is complete when the user has no
// confirmed factor or the session has passed it. A session that is not complete ends PendingLifetime
// after the password. It notes the visit, at most once a minute.
func (s *Service) FindSession(ctx context.Context, token string) (Session, bool, error) {
	found := Session{tokenHash: s.tokens.Hash(token)}
	var isComplete, noteVisit bool
	err := s.Pool.QueryRow(ctx, `
		SELECT `+userColumns+`, s.id, s.mfa_verified_at, `+complete+`, s.last_seen_at < now() - interval '1 minute'
		  FROM sessions s JOIN users u ON u.id = s.user_id
		 WHERE s.token_hash = @token AND `+validSession, s.limits(pgx.NamedArgs{"token": found.tokenHash})).
		Scan(append(found.User.fields(), &found.ID, &found.MFAVerifiedAt, &isComplete, &noteVisit)...)
	if errors.Is(err, pgx.ErrNoRows) {
		return Session{}, false, problem.Unauthenticated
	}
	if err != nil {
		return Session{}, false, fmt.Errorf("find a session: %w", err)
	}
	if noteVisit {
		if _, err := s.Pool.Exec(ctx, `UPDATE sessions SET last_seen_at = now()
		                                WHERE id = $1 AND last_seen_at < now() - interval '1 minute'`, found.ID); err != nil {
			return Session{}, false, fmt.Errorf("note a visit: %w", err)
		}
	}
	return found, isComplete, nil
}

// startSession stores a new session and returns its token.
func (s *Service) startSession(ctx context.Context, tx pgx.Tx, client webapi.Client, user uuid.UUID) (string, error) {
	var ip any
	if client.IP.IsValid() {
		ip = client.IP
	}
	token := crypto.NewToken()
	_, err := exec(ctx, tx, "start a session", `
		INSERT INTO sessions (id, user_id, token_hash, ip, user_agent, expires_at)
		VALUES ($1, $2, $3, $4, nullif($5, ''), now() + $6::interval)`,
		ids.New(), user, s.tokens.Hash(token), ip, client.UserAgent, s.Sessions.Lifetime)
	return token, err
}

// What a new token does to mfa_verified_at of its session.
const (
	keepFactor   = "keep"
	passedFactor = "passed"
	noFactor     = "none"
)

// renew gives a session a new token. Of two requests that do so at once, the second one has no session
// any more. So has one whose session was revoked meanwhile.
func (s *Service) renew(ctx context.Context, tx pgx.Tx, session Session, factor string) (string, error) {
	token := crypto.NewToken()
	n, err := exec(ctx, tx, "renew a session", `
		UPDATE sessions SET token_hash = $1, last_seen_at = now(),
		       mfa_verified_at = CASE $2::text WHEN 'keep' THEN mfa_verified_at WHEN 'passed' THEN now() END
		 WHERE id = $3 AND token_hash = $4 AND revoked_at IS NULL`,
		s.tokens.Hash(token), factor, session.ID, session.tokenHash)
	if err != nil {
		return "", err
	}
	if n == 0 {
		return "", problem.Unauthenticated
	}
	return token, nil
}

// revokeSessions ends the sessions of a user, except one. uuid.Nil ends all.
func revokeSessions(ctx context.Context, tx pgx.Tx, user, except uuid.UUID) error {
	_, err := exec(ctx, tx, "revoke the sessions", `UPDATE sessions SET revoked_at = now()
	                                                 WHERE user_id = $1 AND id <> $2 AND revoked_at IS NULL`, user, except)
	return err
}

// Logout revokes the session.
func (s *Service) Logout(ctx context.Context, _ webapi.Client, session Session) error {
	if _, err := s.Pool.Exec(ctx, "UPDATE sessions SET revoked_at = now() WHERE id = $1 AND revoked_at IS NULL", session.ID); err != nil {
		return fmt.Errorf("log out: %w", err)
	}
	return nil
}

// ListSessions returns the valid sessions of the user.
func (s *Service) ListSessions(ctx context.Context, session Session, page webapi.Page) (webapi.List[SessionView], error) {
	rows, err := s.Pool.Query(ctx, `
		SELECT s.id, host(s.ip), s.user_agent, s.created_at, s.last_seen_at, s.expires_at, s.id = @current
		  FROM sessions s JOIN users u ON u.id = s.user_id
		 WHERE s.user_id = @user AND s.id < @before AND `+validSession+`
		 ORDER BY s.id DESC LIMIT @limit`,
		s.limits(pgx.NamedArgs{"user": session.User.ID, "current": session.ID, "before": page.Before, "limit": page.Limit + 1}))
	if err != nil {
		return webapi.List[SessionView]{}, fmt.Errorf("list the sessions: %w", err)
	}
	views, err := pgx.CollectRows(rows, pgx.RowToStructByPos[SessionView])
	if err != nil {
		return webapi.List[SessionView]{}, fmt.Errorf("list the sessions: %w", err)
	}
	return webapi.ListOf(views, page, func(v SessionView) uuid.UUID { return v.ID }), nil
}

// RevokeSession ends one session of the user, also the present one. One that has ended already stays
// as it is.
func (s *Service) RevokeSession(ctx context.Context, client webapi.Client, session Session, id uuid.UUID) error {
	return pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		var ended bool
		err := tx.QueryRow(ctx, "SELECT revoked_at IS NOT NULL FROM sessions WHERE id = $1 AND user_id = $2 FOR UPDATE",
			id, session.User.ID).Scan(&ended)
		if errors.Is(err, pgx.ErrNoRows) {
			return problem.NotFound
		}
		if err != nil {
			return fmt.Errorf("find the session to revoke: %w", err)
		}
		if ended {
			return nil
		}
		if _, err := exec(ctx, tx, "revoke a session", "UPDATE sessions SET revoked_at = now() WHERE id = $1", id); err != nil {
			return err
		}
		if err := securityevents.Write(ctx, tx, securityevents.Event{
			Kind: securityevents.SessionRevoked, ActorType: securityevents.User, ActorID: &session.User.ID, IP: client.IP,
			Detail: map[string]any{"cause": "user"},
		}); err != nil {
			return err
		}
		return auditUser(ctx, tx, client, session.User.ID, audit.UserSessionRevoked, map[string]any{"session_id": id})
	})
}

// DeleteExpired removes sessions 30 days after their end and email tokens 7 days after their expiry
// (working defaults, OD-14), at most batch of each, and returns the number of rows.
func DeleteExpired(ctx context.Context, pool *pgxpool.Pool, batch int) (int64, error) {
	var deleted int64
	for _, query := range []string{
		`DELETE FROM sessions WHERE id IN (
			SELECT id FROM sessions WHERE least(revoked_at, expires_at) < now() - interval '30 days' LIMIT $1 FOR UPDATE SKIP LOCKED)`,
		`DELETE FROM email_tokens WHERE id IN (
			SELECT id FROM email_tokens WHERE expires_at < now() - interval '7 days' LIMIT $1 FOR UPDATE SKIP LOCKED)`,
	} {
		tag, err := pool.Exec(ctx, query, batch)
		if err != nil {
			return deleted, fmt.Errorf("delete expired sessions and email tokens: %w", err)
		}
		deleted += tag.RowsAffected()
	}
	return deleted, nil
}
