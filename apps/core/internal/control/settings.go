package control

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/rtlbd/bdrouter/apps/core/internal/approvals"
	"github.com/rtlbd/bdrouter/apps/core/internal/audit"
	"github.com/rtlbd/bdrouter/apps/core/internal/idempotency"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/problem"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/settings"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/webapi"
	"github.com/rtlbd/bdrouter/apps/core/internal/staff"
)

const (
	drainKey = "inference_drain"

	// longestRequestDuration is the largest value that Core can work with: the lease of a hold rests on it.
	longestRequestDuration = 5 * time.Minute

	largestAmount = 1<<53 - 1 // that JavaScript reads exactly
)

// setting is what Core accepts for one key: true and false, or a whole number in a range. The table has
// the same ranges, but for max_request_duration, where it knows nothing of the gateway.
type setting struct {
	smallest, largest int64 // both 0 for a boolean
	guardsMoney       bool  // staff are told of every change
}

func (s setting) boolean() bool { return s.smallest == 0 && s.largest == 0 }

var known = map[string]setting{
	"approval_lifetime_hours":          {smallest: 1, largest: 720},
	"email_verification_required":      {},
	"fx_max_age":                       {smallest: 1, largest: 720, guardsMoney: true},
	drainKey:                           {},
	"max_request_duration":             {smallest: int64(settings.ShortestRequestDuration / time.Second), largest: int64(longestRequestDuration / time.Second)},
	"platform_output_cap":              {smallest: 16, largest: 1<<31 - 1},
	"price_guard_rail_bps":             {largest: 5000, guardsMoney: true},
	"provider_spend_alarm_usd_micros":  {smallest: 1, largest: largestAmount, guardsMoney: true},
	"reservation_safety_bps":           {largest: 10_000},
	"single_operator_daily_cap_micros": {largest: largestAmount, guardsMoney: true},
}

// raisedByTwo are the settings that bound what one person may do alone. If one person could raise them,
// they would bound nothing. A working default: to undo it, empty this list.
var raisedByTwo = []string{"price_guard_rail_bps", "single_operator_daily_cap_micros"}

// Setting is a setting as the Admin API shows it.
type Setting struct {
	Key                string          `json:"key"`
	Value              json.RawMessage `json:"value"`
	RaiseNeedsApproval bool            `json:"raise_needs_approval"`
	UpdatedBy          *uuid.UUID      `json:"updated_by"`
	UpdatedAt          time.Time       `json:"updated_at"`
}

// Change is the body of PUT /system-settings/{key}.
type Change struct {
	Value  json.RawMessage `json:"value"`
	Reason string          `json:"reason"`
}

// A whole number can be stored with zeros behind its point.
const columns = "key, CASE WHEN jsonb_typeof(value) = 'number' THEN to_jsonb(trunc(value::numeric)) ELSE value END AS value, updated_by, updated_at"

func scan(row pgx.CollectableRow) (Setting, error) {
	var s Setting
	err := row.Scan(&s.Key, &s.Value, &s.UpdatedBy, &s.UpdatedAt)
	s.RaiseNeedsApproval = slices.Contains(raisedByTwo, s.Key)
	return s, err
}

// List returns every setting, ordered by key.
func (s *Service) List(ctx context.Context) (webapi.List[Setting], error) {
	rows, _ := s.pool.Query(ctx, "SELECT "+columns+` FROM system_settings ORDER BY key COLLATE "C"`)
	found, err := pgx.CollectRows(rows, scan)
	if err != nil {
		return webapi.List[Setting]{}, fmt.Errorf("list the settings: %w", err)
	}
	return webapi.List[Setting]{Data: found}, nil
}

// Get returns one setting, or problem.NotFound.
func (s *Service) Get(ctx context.Context, key string) (Setting, error) {
	if _, found := known[key]; !found {
		return Setting{}, problem.NotFound
	}
	rows, _ := s.pool.Query(ctx, "SELECT "+columns+" FROM system_settings WHERE key = $1", key)
	return only(rows)
}

// only returns the one row of a known key. That it is missing is a fault and not an answer.
func only(rows pgx.Rows) (Setting, error) {
	found, err := pgx.CollectExactlyOneRow(rows, scan)
	if err != nil {
		return Setting{}, fmt.Errorf("read a setting: %w", err)
	}
	return found, nil
}

// read checks a value and returns it as Core stores it.
func (s setting) read(raw json.RawMessage) (string, error) {
	text := string(bytes.TrimSpace(raw))
	if s.boolean() {
		if text != "true" && text != "false" {
			return "", problem.Invalid("value", "Must be true or false.")
		}
		return text, nil
	}
	n, err := strconv.ParseInt(text, 10, 64) // the JSON was read before, so there is no plus sign and no zero in front
	if err != nil || n < s.smallest || n > s.largest {
		return "", problem.Invalid("value", fmt.Sprintf("Must be a whole number from %d to %d.", s.smallest, s.largest))
	}
	return strconv.FormatInt(n, 10), nil
}

// raises reports whether a change needs a second person. Both values were read by setting.read.
func raises(key, before, value string) bool {
	if !slices.Contains(raisedByTwo, key) {
		return false
	}
	old, err1 := strconv.ParseInt(before, 10, 64)
	wanted, err2 := strconv.ParseInt(value, 10, 64)
	return err1 != nil || err2 != nil || wanted > old
}

// Update changes a setting, or asks for the change when it raises a limit of what one person may do
// alone: then the approval is not nil and nothing has changed. The present value again changes and
// records nothing.
func (s *Service) Update(ctx context.Context, c webapi.Client, session staff.Session, claim *idempotency.Claim, key string, in Change) (Setting, *approvals.Approval, error) {
	rule, found := known[key]
	if !found {
		return Setting{}, nil, problem.NotFound
	}
	value, err := rule.read(in.Value)
	if err != nil {
		return Setting{}, nil, err
	}
	reason := strings.TrimSpace(in.Reason)
	var check problem.Check
	check.Text("reason", reason, 1, 1000)
	if err := check.Err(); err != nil {
		return Setting{}, nil, err
	}

	if slices.Contains(raisedByTwo, key) {
		now, err := s.Get(ctx, key)
		if err != nil {
			return Setting{}, nil, err
		}
		if raises(key, string(now.Value), value) {
			requested, err := s.approvals.Request(ctx, c, session, claim, approvals.Proposal{
				Kind: approvals.SettingChange, SubjectType: "system_setting", Reason: reason,
				Payload: raise{Key: key, Value: json.RawMessage(value), Before: now.Value},
			})
			return Setting{}, &requested, err
		}
	}

	var before, after Setting
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) (err error) {
		if err := session.Hold(ctx, tx); err != nil {
			return err
		}
		if before, err = lock(ctx, tx, key); err != nil {
			return err
		}
		old := string(before.Value)
		if raises(key, old, value) { // somebody lowered it since it was read above
			return problem.Conflict.With("The value was changed at the same moment. This change needs an approval now.")
		}
		after = before
		if old != value {
			if after, err = store(ctx, tx, key, value, &session.User.ID); err != nil {
				return err
			}
		}
		if err := claim.Complete(ctx, tx, idempotency.Result{Status: http.StatusOK, Body: after}); err != nil {
			return err
		}
		if old == value {
			return nil
		}
		return audit.Write(ctx, tx, audit.Entry{
			Actor: audit.Staff(session.User.ID), Action: audit.SettingUpdated, TargetType: "system_setting", TargetID: key, Client: c,
			Before: map[string]any{"value": before.Value}, After: map[string]any{"value": after.Value, "reason": reason},
		})
	})
	if err != nil {
		return Setting{}, nil, err
	}
	if string(before.Value) != value {
		s.alerts.changed(key, string(before.Value), value, session.User.ID)
	}
	return after, nil, nil
}

// lock returns a setting that nobody else can change until the transaction ends. Its readers do not wait.
func lock(ctx context.Context, tx pgx.Tx, key string) (Setting, error) {
	rows, _ := tx.Query(ctx, "SELECT "+columns+" FROM system_settings WHERE key = $1 FOR UPDATE", key)
	return only(rows)
}

// store takes the time after all locks and not at the start of the transaction: the drain mode counts
// from it (quietAfter).
func store(ctx context.Context, tx pgx.Tx, key, value string, by *uuid.UUID) (Setting, error) {
	rows, _ := tx.Query(ctx, "UPDATE system_settings SET value = $2::text::jsonb, updated_by = $3, updated_at = clock_timestamp() WHERE key = $1 RETURNING "+columns,
		key, value, by)
	return only(rows)
}

// raise is the payload of a request to raise one of raisedByTwo.
type raise struct {
	Key    string          `json:"key"`
	Value  json.RawMessage `json:"value"`
	Before json.RawMessage `json:"before"` // as the requester saw it
}

// Kinds returns the kinds of approval that change the data of this package, for approvals.New.
func Kinds(alerts *Alerts) map[string]approvals.Kind {
	return map[string]approvals.Kind{approvals.SettingChange: {
		Request: staff.EditSettings, Approve: staff.ApproveSettings,
		Check: func(ctx context.Context, tx pgx.Tx, a approvals.Approval) error {
			_, err := raisable(ctx, tx, a)
			if errors.Is(err, errMoved) {
				return problem.Conflict.With("The value was changed at the same moment.")
			}
			return err
		},
		Apply: applyRaise,
		// A higher limit of what one person may do alone always needs a second person.
		Alone: func(context.Context, pgx.Tx, approvals.Approval) error { return problem.GuardRail },
		Applied: func(a approvals.Approval, _ map[string]any) {
			var r raise
			if err := json.Unmarshal(a.Payload, &r); err != nil || a.DecidedBy == nil {
				return // Apply has read the same payload
			}
			alerts.changed(r.Key, string(r.Before), string(r.Value), *a.DecidedBy)
		},
	}}
}

var errMoved = errors.New("the setting has another value than the request says")

// raisable locks the setting of a request and returns the payload, or errMoved.
func raisable(ctx context.Context, tx pgx.Tx, a approvals.Approval) (raise, error) {
	var r raise
	decoder := json.NewDecoder(bytes.NewReader(a.Payload))
	decoder.DisallowUnknownFields() // a field that this version does not know must not be dropped in silence
	if err := decoder.Decode(&r); err != nil {
		return r, fmt.Errorf("read the payload of approval request %s: %w", a.ID, err)
	}
	// The ranges and the list of settings may have changed since the request.
	value, err := known[r.Key].read(r.Value)
	if err != nil || !raises(r.Key, string(r.Before), value) {
		return r, fmt.Errorf("approval request %s raises no setting: %w", a.ID, errMoved)
	}
	now, err := lock(ctx, tx, r.Key)
	if err != nil {
		return r, err
	}
	if string(now.Value) != string(r.Before) {
		return r, errMoved
	}
	return r, nil
}

func applyRaise(ctx context.Context, tx pgx.Tx, a approvals.Approval) (before, after map[string]any, _ error) {
	r, err := raisable(ctx, tx, a)
	if errors.Is(err, errMoved) {
		return nil, nil, problem.ApprovalNotApplied.With("The setting was changed after this request was made. Request the change again.")
	}
	if err != nil {
		return nil, nil, err
	}
	if _, err := store(ctx, tx, r.Key, string(r.Value), a.DecidedBy); err != nil {
		return nil, nil, err
	}
	return map[string]any{"key": r.Key, "value": r.Before}, map[string]any{"key": r.Key, "value": r.Value}, nil
}
