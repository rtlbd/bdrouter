// Package idempotency makes the POST requests of the management and admin APIs safe to repeat
// (docs/API_SPECIFICATION.md, section 2.7).
package idempotency

import (
	"context"
	"crypto/hmac"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/crypto"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/httpserver"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/problem"
)

const (
	// Lifetime is how long a key is remembered: a working default of the API specification.
	Lifetime = 24 * time.Hour
	// Lock is how long a request may run before a repetition takes over from it. A process
	// that dies leaves its claim behind for this long.
	Lock = time.Minute
)

// Store keeps the keys in PostgreSQL.
type Store struct {
	pool   *pgxpool.Pool
	hasher crypto.Hasher
}

// New returns a store. The hasher must be made for crypto.ForIdempotency: a request body can
// hold a password, so its stored hash has to be keyed.
func New(pool *pgxpool.Pool, hasher crypto.Hasher) *Store { return &Store{pool: pool, hasher: hasher} }

// Scope names the owner and the meaning of a key. Two requests share a key only when all fields
// are equal.
type Scope struct {
	Principal string    // "user:<id>", "staff:<id>", or "anonymous"
	OrgID     uuid.UUID // uuid.Nil for none
	Operation string    // the pattern of the route, "POST /api/v1/orgs/{org_id}/api-keys", with its ids filled in
}

// text is the scope as it is stored. The parts before the operation have a fixed form, so no two
// scopes have the same text.
func (s Scope) text() string {
	org := "-"
	if s.OrgID != uuid.Nil {
		org = s.OrgID.String()
	}
	return s.Principal + ":" + org + ":" + s.Operation
}

// Claim is the right to execute a request once. The nil claim is that of a request without a key:
// its methods do nothing.
type Claim struct {
	pool       *pgxpool.Pool
	scope, key string
	until      time.Time // the locked_until of this claim. It is another one after a take-over.
}

// Replayed is the stored answer to the first request.
type Replayed struct {
	Status int
	Body   []byte // JSON
}

// Begin claims a key. An empty key gives the nil claim. The results are:
//
//   - a claim: execute the request;
//   - a replayed answer, for an operation that stores it: send it and stop;
//   - problem.Replay with the resource, for an operation that does not;
//   - problem.IdempotencyInProgress or problem.IdempotencyKeyReused.
//
// An expired key, and one whose first request is over its Lock, is claimed anew.
func (s *Store) Begin(ctx context.Context, scope Scope, key string, body []byte) (*Claim, *Replayed, error) {
	if key == "" {
		return nil, nil, nil
	}
	claim := &Claim{pool: s.pool, scope: scope.text(), key: key}
	hash := s.hasher.Hash(string(body))
	// Every statement decides alone. When another request came between two of them, look again.
	for range attempts {
		claimed, err := claim.insert(ctx, hash)
		if err != nil {
			return nil, nil, fmt.Errorf("claim an idempotency key: %w", err)
		}
		if claimed {
			return claim, nil, nil
		}
		r, err := claim.read(ctx)
		if errors.Is(err, pgx.ErrNoRows) {
			continue // it was released
		}
		if err != nil {
			return nil, nil, fmt.Errorf("read an idempotency key: %w", err)
		}
		switch {
		case r.expired:
			_, err = s.pool.Exec(ctx, "DELETE FROM idempotency_keys WHERE scope = $1 AND key = $2 AND expires_at <= now()", claim.scope, key)
			if err != nil {
				return nil, nil, fmt.Errorf("remove an expired idempotency key: %w", err)
			}
		case !hmac.Equal(r.hash, hash):
			return nil, nil, problem.IdempotencyKeyReused
		case r.completed && r.resourceID != nil:
			return nil, nil, problem.Replay(r.resourceType, *r.resourceID)
		case r.completed:
			return nil, &Replayed{Status: r.status, Body: r.body}, nil
		case r.locked:
			return nil, nil, problem.IdempotencyInProgress
		default:
			claimed, err := claim.takeOver(ctx, r.until)
			if err != nil {
				return nil, nil, fmt.Errorf("take over an idempotency key: %w", err)
			}
			if claimed {
				return claim, nil, nil
			}
		}
	}
	return nil, nil, problem.IdempotencyInProgress // others are quicker each time, so one of them runs
}

// attempts bounds the loop of Begin. Two are enough for every single race.
const attempts = 5

func (c *Claim) insert(ctx context.Context, hash []byte) (bool, error) {
	return c.locked(c.pool.QueryRow(ctx, `
		INSERT INTO idempotency_keys (scope, key, request_hash, state, locked_until, expires_at)
		VALUES ($1, $2, $3, 'in_progress', now() + $4::interval, now() + $5::interval)
		ON CONFLICT (scope, key) DO NOTHING RETURNING locked_until`, c.scope, c.key, hash, Lock, Lifetime))
}

// takeOver continues a claim whose request took too long. Of two that try, one finds the old lock.
func (c *Claim) takeOver(ctx context.Context, old time.Time) (bool, error) {
	return c.locked(c.pool.QueryRow(ctx, `
		UPDATE idempotency_keys SET locked_until = now() + $4::interval
		 WHERE scope = $1 AND key = $2 AND state = 'in_progress' AND locked_until = $3 AND locked_until <= now()
		RETURNING locked_until`, c.scope, c.key, old, Lock))
}

func (c *Claim) locked(row pgx.Row) (bool, error) {
	err := row.Scan(&c.until)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

type record struct {
	hash                       []byte
	completed, locked, expired bool
	until                      time.Time
	status                     int
	resourceType               string
	resourceID                 *uuid.UUID
	body                       []byte
}

func (c *Claim) read(ctx context.Context) (r record, err error) {
	err = c.pool.QueryRow(ctx, `
		SELECT request_hash, state = 'completed', coalesce(locked_until > now(), false), expires_at <= now(),
		       coalesce(locked_until, now()), coalesce(response_status, 0), coalesce(resource_type, ''), resource_id, response_body
		  FROM idempotency_keys WHERE scope = $1 AND key = $2`, c.scope, c.key).
		Scan(&r.hash, &r.completed, &r.locked, &r.expired, &r.until, &r.status, &r.resourceType, &r.resourceID, &r.body)
	return r, err
}

// Result is what a repetition will be told.
type Result struct {
	Status       int
	ResourceType string    // api_key, totp_factor or staff_user; empty with Body
	ResourceID   uuid.UUID // uuid.Nil without a type
	Body         any       // only for operations whose answer holds no secret
}

// Complete stores the result in the transaction of the effect, before its audit row. It fails when
// another request has taken over, and then the transaction must be rolled back.
func (c *Claim) Complete(ctx context.Context, tx pgx.Tx, r Result) error {
	if c == nil {
		return nil
	}
	var (
		resourceType *string
		resourceID   *uuid.UUID
		body         *string
	)
	switch hasResource := r.ResourceType != "" && r.ResourceID != uuid.Nil; {
	case hasResource && r.Body == nil:
		resourceType, resourceID = &r.ResourceType, &r.ResourceID
	case !hasResource && r.ResourceType == "" && r.ResourceID == uuid.Nil && r.Body != nil:
		raw, err := json.Marshal(r.Body)
		if err != nil {
			return fmt.Errorf("encode the result of an idempotent request: %w", err)
		}
		text := string(raw)
		body = &text
	default:
		return errors.New("the result of an idempotent request is either a resource or a body")
	}
	tag, err := tx.Exec(ctx, `
		UPDATE idempotency_keys
		   SET state = 'completed', locked_until = NULL, response_status = $4, resource_type = $5, resource_id = $6, response_body = $7::jsonb
		 WHERE scope = $1 AND key = $2 AND state = 'in_progress' AND locked_until = $3`,
		c.scope, c.key, c.until, r.Status, resourceType, resourceID, body)
	if err != nil {
		return fmt.Errorf("complete an idempotency key: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return errTakenOver
	}
	return nil
}

// errTakenOver undoes the work of a request that ran longer than its Lock.
var errTakenOver = fmt.Errorf("the request took longer than its idempotency key was locked: %w", problem.IdempotencyInProgress)

// releaseTimeout bounds the statement that a request makes after its context may have ended.
const releaseTimeout = 2 * time.Second

// Release gives up a claim that was not completed, so that a corrected request can use the
// key again. Defer it after Begin. After Complete and a commit it does nothing.
func (c *Claim) Release(ctx context.Context) error {
	if c == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, releaseTimeout)
	defer cancel()
	_, err := c.pool.Exec(ctx, `DELETE FROM idempotency_keys
	                             WHERE scope = $1 AND key = $2 AND state = 'in_progress' AND locked_until = $3`, c.scope, c.key, c.until)
	if err != nil {
		return fmt.Errorf("release an idempotency key: %w", err)
	}
	return nil
}

// DeleteExpired removes the keys of customers and staff that are past their lifetime, and returns
// their number. It calls a function of the database, which has a batch of its own, 1000 rows: the
// worker does not see the keys of staff.
func DeleteExpired(ctx context.Context, pool *pgxpool.Pool, _ int) (int64, error) {
	var deleted int64
	if err := pool.QueryRow(ctx, "SELECT delete_expired_idempotency_keys()").Scan(&deleted); err != nil {
		return 0, fmt.Errorf("delete expired idempotency keys: %w", err)
	}
	return deleted, nil
}

// Run is Begin for a handler: it executes the request with its claim, or sends the stored answer.
// An empty key runs the request without the store.
func Run(ctx context.Context, s *Store, log *slog.Logger, w http.ResponseWriter, scope Scope, key string, body []byte,
	run func(*Claim) error) error {
	if key == "" {
		return run(nil)
	}
	claim, replayed, err := s.Begin(ctx, scope, key, body)
	if err != nil {
		return err
	}
	if replayed != nil {
		httpserver.WriteJSON(w, replayed.Status, json.RawMessage(replayed.Body))
		return nil
	}
	defer func() {
		// The caller may have gone. A claim that stays blocks the key until its Lock ends.
		if err := claim.Release(context.WithoutCancel(ctx)); err != nil {
			log.Warn("idempotency key not released", "operation", scope.Operation, "error", err.Error())
		}
	}()
	return run(claim)
}
