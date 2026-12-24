package audit

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/webapi"
)

// Row is a row of the log as the Admin API shows it.
type Row struct {
	ID         uuid.UUID       `json:"id"`
	Seq        int64           `json:"seq"`
	ActorType  string          `json:"actor_type"`
	ActorID    *uuid.UUID      `json:"actor_id"`
	OrgID      *uuid.UUID      `json:"org_id"`
	Action     string          `json:"action"`
	TargetType string          `json:"target_type"`
	TargetID   *string         `json:"target_id"`
	IP         *string         `json:"ip"`
	UserAgent  *string         `json:"user_agent"`
	Before     json.RawMessage `json:"before"`
	After      json.RawMessage `json:"after"`
	PrevHash   string          `json:"prev_hash"` // 64 hexadecimal digits
	RowHash    string          `json:"row_hash"`
	CreatedAt  time.Time       `json:"created_at"`
}

// Filter selects rows. An empty field selects all.
type Filter struct {
	ActorType  string
	ActorID    *uuid.UUID
	OrgID      *uuid.UUID
	Action     string
	TargetType string
	TargetID   string
	From, To   *time.Time // From is included, To is not
}

// List returns a page of the log, newest first. The order is that of the ids, which differs from
// the order of the chain where two changes were made at the same moment.
func List(ctx context.Context, pool *pgxpool.Pool, f Filter, page webapi.Page) (webapi.List[Row], error) {
	rows, err := pool.Query(ctx, `
		SELECT id, seq, actor_type, actor_id, org_id, action, target_type, target_id, host(ip), user_agent, before, after,
		       encode(prev_hash, 'hex'), encode(row_hash, 'hex'), created_at
		  FROM audit_logs
		 WHERE id < $1
		   AND ($2 = '' OR actor_type = $2)
		   AND ($3::uuid IS NULL OR actor_id = $3)
		   AND ($4::uuid IS NULL OR org_id = $4)
		   AND ($5 = '' OR action = $5)
		   AND ($6 = '' OR target_type = $6)
		   AND ($7 = '' OR target_id = $7)
		   AND ($8::timestamptz IS NULL OR created_at >= $8)
		   AND ($9::timestamptz IS NULL OR created_at < $9)
		 ORDER BY id DESC
		 LIMIT $10`,
		page.Before, f.ActorType, f.ActorID, f.OrgID, f.Action, f.TargetType, f.TargetID, f.From, f.To, page.Limit+1)
	if err != nil {
		return webapi.List[Row]{}, fmt.Errorf("list the audit log: %w", err)
	}
	found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Row, error) {
		r, err := pgx.RowToStructByPos[Row](row)
		r.CreatedAt = r.CreatedAt.UTC()
		return r, err
	})
	if err != nil {
		return webapi.List[Row]{}, fmt.Errorf("list the audit log: %w", err)
	}
	return webapi.ListOf(found, page, func(r Row) uuid.UUID { return r.ID }), nil
}
