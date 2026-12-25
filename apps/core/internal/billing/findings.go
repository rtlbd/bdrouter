package billing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
	"github.com/rtlbd/bdrouter/apps/core/internal/wallet"
)

// Topic is what an outbox event is about. The database fixes the list.
type Topic string

// The topics.
const (
	TopicSettled  Topic = "request_settled"
	TopicReleased Topic = "request_released"
)

// AddEvent inserts an outbox event about a request into the transaction that closes it, as its
// last statement. The payload is {"request_id": "<uuid>"}.
func AddEvent(ctx context.Context, tx pgx.Tx, topic Topic, requestID uuid.UUID) error {
	_, err := tx.Exec(ctx, "INSERT INTO outbox_events (id, topic, payload) VALUES ($1, $2, jsonb_build_object('request_id', $3::uuid))",
		ids.New(), string(topic), requestID)
	if err != nil {
		return fmt.Errorf("insert the outbox event: %w", err)
	}
	return nil
}

// Item is a finding for a person: a row of reconciliation_items.
type Item struct {
	RunID       *uuid.UUID // nil outside a reconciliation run
	Code        ItemCode
	SubjectType SubjectType
	SubjectID   string
	Expected    any // stored as JSON; ids, counts and amounts only, never content
	Observed    any
	DeltaMicros *int64
	Currency    string // set exactly when DeltaMicros is
	Severity    Severity
}

// ItemCode names what was found.
type ItemCode string

// The findings of settlement. Reconciliation defines its own.
const (
	ItemHoldExpired   ItemCode = "hold_expired"
	ItemLateCapture   ItemCode = "late_capture"
	ItemUncharged     ItemCode = "released_after_platform_fault"
	ItemUsageAboveCap ItemCode = "usage_above_cap"
)

// SubjectType is the kind of thing that an item is about. The database fixes the list.
type SubjectType string

// The subject types.
const (
	SubjectRequest           SubjectType = "inference_request"
	SubjectWallet            SubjectType = "wallet"
	SubjectLedgerTransaction SubjectType = "ledger_transaction"
	SubjectLedgerAccount     SubjectType = "ledger_account"
	SubjectGateway           SubjectType = "gateway"
)

// Severity is the urgency of an item. The database fixes the list.
type Severity string

// The severities.
const (
	SeverityInfo     Severity = "info"
	SeverityWarning  Severity = "warning"
	SeverityCritical Severity = "critical"
)

// AddItem opens an item, unless one with the same code and subject, opened by the same role of the
// database, is open already. The statement names no index: that would need the right to read the table,
// which only the worker has.
func AddItem(ctx context.Context, db wallet.Execer, i Item) error {
	expected, err1 := itemJSON(i.Expected)
	observed, err2 := itemJSON(i.Observed)
	if err := errors.Join(err1, err2); err != nil {
		return fmt.Errorf("encode the item %s: %w", i.Code, err)
	}
	_, err := db.Exec(ctx, `
		INSERT INTO reconciliation_items (id, run_id, code, subject_type, subject_id, expected, observed,
		                                  delta_micros, currency, severity)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, nullif($9, ''), $10)
		ON CONFLICT DO NOTHING`,
		ids.New(), i.RunID, string(i.Code), string(i.SubjectType), i.SubjectID, expected, observed,
		i.DeltaMicros, i.Currency, string(i.Severity))
	if err != nil {
		return fmt.Errorf("open the item %s: %w", i.Code, err)
	}
	return nil
}

// itemJSON returns nil, which is stored as null, for nil.
func itemJSON(value any) ([]byte, error) {
	if value == nil {
		return nil, nil
	}
	return json.Marshal(value)
}
