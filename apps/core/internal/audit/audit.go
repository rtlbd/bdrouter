// Package audit records who changed what in a chain of hashes, proves that the chain is
// unbroken, and copies its head to a place outside the database (docs/SECURITY.md, section 14.1).
package audit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/problem"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/webapi"
)

// Actor is who did something: a user, a staff user, or Core itself.
type Actor struct {
	kind string
	id   *uuid.UUID
}

// User returns the actor of a customer action.
func User(id uuid.UUID) Actor { return Actor{"user", &id} }

// Staff returns the actor of a staff action.
func Staff(id uuid.UUID) Actor { return Actor{"staff", &id} }

// System is the actor of a job and of the operator command line.
var System = Actor{kind: "system"}

// Action names what happened: the kind of the target and a verb in the past tense.
type Action string

// The actions. The console and the filter of GET /audit-logs know them by these names.
const (
	UserRegistered            Action = "user.registered"
	UserEmailVerified         Action = "user.email_verified"
	UserPasswordChanged       Action = "user.password_changed"
	UserPasswordReset         Action = "user.password_reset"
	UserTOTPEnrolled          Action = "user.totp_enrolled" // confirmed, not begun
	UserTOTPRemoved           Action = "user.totp_removed"
	UserRecoveryCodesCreated  Action = "user.recovery_codes_created"
	UserRecoveryCodeUsed      Action = "user.recovery_code_used"
	UserSessionRevoked        Action = "user.session_revoked"
	UserStatusChanged         Action = "user.status_changed"
	OrgUpdated                Action = "organization.updated"
	OrgNotificationsUpdated   Action = "organization.notification_settings_updated"
	OrgStatusChanged          Action = "organization.status_changed"
	KeyCreated                Action = "api_key.created"
	KeyUpdated                Action = "api_key.updated"
	KeyRotated                Action = "api_key.rotated"
	KeyRevoked                Action = "api_key.revoked"
	StaffCreated              Action = "staff_user.created"
	StaffUpdated              Action = "staff_user.updated" // role or status
	StaffPasswordChanged      Action = "staff_user.password_changed"
	StaffPasswordReset        Action = "staff_user.password_reset"
	StaffTOTPEnrolled         Action = "staff_user.totp_enrolled"
	StaffTOTPReset            Action = "staff_user.totp_reset"
	StaffRecoveryCodesCreated Action = "staff_user.recovery_codes_created"
	StaffRecoveryCodeUsed     Action = "staff_user.recovery_code_used"
	StaffSessionRevoked       Action = "staff_user.session_revoked"
	TOTPKeysRotated           Action = "secrets.totp_keys_rotated"
	ApprovalRequested         Action = "approval_request.created"
	ApprovalApproved          Action = "approval_request.approved"
	ApprovalRejected          Action = "approval_request.rejected"
	ApprovalCancelled         Action = "approval_request.cancelled"
	ApprovalExpired           Action = "approval_request.expired"
	UsersViewed               Action = "user.listed" // the search; its filters are in after
	UserViewed                Action = "user.viewed"
	OrgsViewed                Action = "organization.listed" // like user.listed
	OrgViewed                 Action = "organization.viewed"
	WalletViewed              Action = "wallet.viewed"
	LedgerViewed              Action = "wallet.ledger_viewed"
	RequestViewed             Action = "inference_request.viewed"
	ProviderCreated           Action = "provider.created"
	ProviderUpdated           Action = "provider.updated"
	ProviderModelCreated      Action = "provider_model.created"
	ProviderModelUpdated      Action = "provider_model.updated"
	ModelCreated              Action = "model.created"
	ModelUpdated              Action = "model.updated"
	RouteCreated              Action = "model_route.created"
	RouteUpdated              Action = "model_route.updated"
	RouteProbeRequested       Action = "model_route.probe_requested"
	ProviderPriceWithdrawn    Action = "provider_price.plan_withdrawn" // a version that had not begun
	ModelPriceWithdrawn       Action = "model_price.plan_withdrawn"
	FXRateWithdrawn           Action = "fx_rate.plan_withdrawn"
	SettingUpdated            Action = "system_setting.updated"
)

// Entry is one row of the log. Before and After hold the changed fields only, under their names
// in the API, and never a secret, a hash of one, or an address for email that is not needed to
// understand the change: a row can neither be corrected nor redacted later.
type Entry struct {
	Actor         Actor
	OrgID         *uuid.UUID // the organization concerned, if there is one
	Action        Action
	TargetType    string // for example "api_key"
	TargetID      string // an id, or empty for none
	Client        webapi.Client
	Before, After map[string]any
}

// LockTimeout is how long a writer waits for the end of the log: a working default.
const LockTimeout = 3 * time.Second

const lockNotAvailable = "55P03"

// Write appends a row in the transaction of the change that it describes, so that neither
// exists without the other. It must be the last statement of the transaction: from here to
// the commit every other writer of the log waits. The transaction must be READ COMMITTED. A writer
// that waits longer than LockTimeout gives up with problem.Unavailable, and the change with it: a
// stuck transaction must not take every connection of the pool.
func Write(ctx context.Context, tx pgx.Tx, e Entry) error {
	before, beforeErr := object(e.Before)
	after, afterErr := object(e.After)
	if err := errors.Join(beforeErr, afterErr); err != nil {
		return fmt.Errorf("audit %s: %w", e.Action, err)
	}
	var ip any
	if e.Client.IP.IsValid() {
		ip = e.Client.IP
	}
	if _, err := tx.Exec(ctx, "SELECT set_config('lock_timeout', $1, true)", LockTimeout.String()); err != nil {
		return fmt.Errorf("audit %s: %w", e.Action, err)
	}
	_, err := tx.Exec(ctx, `
		INSERT INTO audit_logs (id, actor_type, actor_id, org_id, action, target_type, target_id, ip, user_agent, before, after)
		VALUES ($1, $2, $3, $4, $5, $6, nullif($7, ''), $8, nullif($9, ''), $10::jsonb, $11::jsonb)`,
		ids.New(), e.Actor.kind, e.Actor.id, e.OrgID, string(e.Action), e.TargetType, e.TargetID, ip, e.Client.UserAgent, before, after)
	if pgErr := (*pgconn.PgError)(nil); errors.As(err, &pgErr) && pgErr.Code == lockNotAvailable {
		return fmt.Errorf("audit %s: the log is locked: %w", e.Action, problem.Unavailable(time.Second))
	}
	if err != nil {
		return fmt.Errorf("audit %s: %w", e.Action, err)
	}
	return nil
}

// secretName matches the names of fields that must not be in a row that stays forever.
var secretName = regexp.MustCompile(`password|secret|token|_hash|otpauth|_code`)

// countNames are the fields that count tokens of a model. Only these exact names are no secrets.
var countNames = []string{"max_output_tokens", "image_input_tokens"}

func object(fields map[string]any) (*string, error) {
	if fields == nil {
		return nil, nil
	}
	raw, err := json.Marshal(fields)
	if err != nil {
		return nil, fmt.Errorf("encode the fields: %w", err)
	}
	// What is stored decides, not the Go value: a struct inside has its names in its tags.
	var stored any
	if err := json.Unmarshal(raw, &stored); err != nil {
		return nil, fmt.Errorf("read the fields: %w", err)
	}
	if name := findSecret(stored); name != "" {
		return nil, fmt.Errorf("the field %q must not be stored", name)
	}
	text := string(raw)
	return &text, nil
}

// findSecret returns the first name in the value that sounds like a secret. The values themselves,
// such as the name that a customer gave a key, may say anything.
func findSecret(value any) string {
	switch v := value.(type) {
	case map[string]any:
		for name, inner := range v {
			if secretName.MatchString(strings.ToLower(name)) && !slices.Contains(countNames, name) {
				return name
			}
			if found := findSecret(inner); found != "" {
				return found
			}
		}
	case []any:
		for _, inner := range v {
			if found := findSecret(inner); found != "" {
				return found
			}
		}
	}
	return ""
}
