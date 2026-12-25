// Package approvals makes sensitive changes wait for a second person (docs/SECURITY.md, section
// 5.5). A request holds the exact change; approving it applies the change in the same transaction.
//
// The packages that own what a request changes give their kinds to New: backoffice the limits of an
// organization, pricebook the prices and the exchange rate, control the settings. The other kinds that
// the table knows come with the code that applies them.
package approvals

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/rtlbd/bdrouter/apps/core/internal/audit"
	"github.com/rtlbd/bdrouter/apps/core/internal/idempotency"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/problem"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/webapi"
	"github.com/rtlbd/bdrouter/apps/core/internal/staff"
)

// The kinds that can be requested.
const (
	OrgLimitChange = "org_limit_change" // the limits of an organization
	PriceChange    = "price_change"     // of a provider or of a model
	FXChange       = "fx_change"        // the exchange rate
	SettingChange  = "setting_change"   // a higher limit of what one person may do alone
)

// Kind describes one kind of change.
type Kind struct {
	// Request and Approve are the permissions of the two steps. Cancelling needs Request.
	Request, Approve staff.Permission

	// Check refuses, with problem.Conflict or problem.NotFound, a change that could not be applied now.
	Check func(ctx context.Context, tx pgx.Tx, a Approval) error

	// Apply makes the change that was approved, and returns the old and the new values for the
	// audit row of the decision. It returns problem.ApprovalNotApplied when the change is no longer
	// possible; the request then stays pending.
	Apply func(ctx context.Context, tx pgx.Tx, a Approval) (before, after map[string]any, err error)

	// The rest may be nil.

	// Alone refuses, with problem.GuardRail, a change that its requester may not approve alone. It is
	// asked after the rules that hold for every kind, and only then.
	Alone func(ctx context.Context, tx pgx.Tx, a Approval) error

	// Review returns what an approver has to know about a pending request, for Get. The transaction is
	// read only and has no locks.
	Review func(ctx context.Context, tx pgx.Tx, a Approval) (any, error)

	// Applied is told of a change after its commit, with the values that Apply returned.
	Applied func(a Approval, after map[string]any)
}

// Approval is a request as the Admin API shows it.
type Approval struct {
	ID             uuid.UUID       `json:"id"`
	Kind           string          `json:"kind"`
	SubjectType    string          `json:"subject_type"`
	SubjectID      *uuid.UUID      `json:"subject_id"`
	Payload        json.RawMessage `json:"payload"`
	AmountMicros   *int64          `json:"amount_micros"`
	Currency       *string         `json:"currency"`
	Reason         string          `json:"reason"`
	Status         string          `json:"status"`
	RequestedBy    uuid.UUID       `json:"requested_by"`
	DecidedBy      *uuid.UUID      `json:"decided_by"`
	DecidedAt      *time.Time      `json:"decided_at"`
	SingleOperator bool            `json:"single_operator"`
	CreatedAt      time.Time       `json:"created_at"`

	Review any `json:"review,omitempty" db:"-"` // only from Get, see Kind.Review
}

// SettlingPeriod is how long an account that somebody made, enabled, disabled or gave a role in the
// Admin API takes no part in a decision, as the requester or as the approver: a working default.
// Without it an owner makes a second account and approves with it. As long after somebody was
// disabled there nobody decides alone. Without that an owner disables the others and does so.
const SettlingPeriod = 7 * 24 * time.Hour

// Service works on approval requests.
type Service struct {
	pool  *pgxpool.Pool
	kinds map[string]Kind
}

// New returns the service. A request of a kind that is not in the map can be read, and nothing else.
func New(pool *pgxpool.Pool, kinds map[string]Kind) *Service {
	return &Service{pool: pool, kinds: kinds}
}

// Proposal is a new request.
type Proposal struct {
	Kind         string
	SubjectType  string
	SubjectID    *uuid.UUID // nil when the kind has no id
	OrgID        *uuid.UUID // for the audit row
	Payload      any
	AmountMicros *int64
	Currency     *string
	Reason       string
}

// everybody, money and guards are the rows of x-bdrouter-approval-visibility in api/openapi/admin.yaml.
var (
	everybody = []staff.Role{staff.Owner, staff.Finance, staff.Support, staff.Catalog, staff.Readonly}
	money     = []staff.Role{staff.Owner, staff.Finance, staff.Support}
	guards    = []staff.Role{staff.Owner, staff.Finance, staff.Readonly}
)

// visibility says which roles see the requests of a kind. A test compares it with the contract.
var visibility = map[string][]staff.Role{
	"manual_topup":      money,
	"wallet_adjustment": money,
	"goodwill_credit":   money,
	"refund":            money,
	PriceChange:         everybody,
	FXChange:            everybody,
	OrgLimitChange:      everybody,
	SettingChange:       guards,
}

// visible returns the kinds that a role sees.
func visible(role staff.Role) []string {
	kinds := []string{}
	for kind, roles := range visibility {
		if slices.Contains(roles, role) {
			kinds = append(kinds, kind)
		}
	}
	return kinds
}

// Denied says that the role lacks the permission for a kind. It is problem.Forbidden for whoever
// answers the request; the Admin API also records it as a security event.
type Denied struct {
	Permission staff.Permission // or the kind, when nobody may do this with it here
}

func (d *Denied) Error() string { return "the role lacks " + string(d.Permission) }

// Unwrap makes the answer problem.Forbidden.
func (d *Denied) Unwrap() error { return problem.Forbidden }

// permitted returns the kind when it is offered here and the role has the permission that need
// picks from it.
func (s *Service) permitted(role staff.Role, name string, need func(Kind) staff.Permission) (Kind, error) {
	kind, offered := s.kinds[name]
	if !offered {
		return Kind{}, &Denied{Permission: staff.Permission(name)}
	}
	if !role.May(need(kind)) {
		return Kind{}, &Denied{Permission: need(kind)}
	}
	return kind, nil
}

func requesting(k Kind) staff.Permission { return k.Request }
func approving(k Kind) staff.Permission  { return k.Approve }

// columns are the fields of Approval.
const columns = `id, kind, subject_type, subject_id, payload, amount_micros, currency, reason, status, requested_by,
	decided_by, decided_at, single_operator, created_at`

func one(ctx context.Context, tx pgx.Tx, sql string, args ...any) (Approval, error) {
	rows, _ := tx.Query(ctx, sql, args...)
	return pgx.CollectExactlyOneRow(rows, pgx.RowToStructByName[Approval])
}

// checkText returns a reason or a note without surrounding spaces.
func checkText(field, value string, shortest int) (string, error) {
	var check problem.Check
	value = strings.TrimSpace(value)
	check.Text(field, value, shortest, 1000)
	return value, check.Err()
}

// Request stores a request. Its answer may be replayed: it holds no secret.
func (s *Service) Request(ctx context.Context, c webapi.Client, session staff.Session, claim *idempotency.Claim, p Proposal) (Approval, error) {
	kind, err := s.permitted(session.User.Role, p.Kind, requesting)
	if err != nil {
		return Approval{}, err
	}
	reason, err := checkText("reason", p.Reason, 1)
	if err != nil {
		return Approval{}, err
	}
	payload, err := json.Marshal(p.Payload)
	if err != nil {
		return Approval{}, fmt.Errorf("encode the payload of an approval request: %w", err)
	}
	var stored Approval
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := session.Hold(ctx, tx); err != nil {
			return err
		}
		stored, err = one(ctx, tx, `
			INSERT INTO approval_requests (id, kind, subject_type, subject_id, payload, amount_micros, currency, reason, requested_by)
			VALUES ($1, $2, $3, $4, $5::jsonb, $6, $7, $8, $9) RETURNING `+columns,
			ids.New(), p.Kind, p.SubjectType, p.SubjectID, string(payload), p.AmountMicros, p.Currency, reason, session.User.ID)
		if err != nil {
			return fmt.Errorf("store an approval request: %w", err)
		}
		if err := kind.Check(ctx, tx, stored); err != nil {
			return err
		}
		if err := claim.Complete(ctx, tx, idempotency.Result{Status: http.StatusAccepted, Body: stored}); err != nil {
			return err
		}
		after := map[string]any{"kind": stored.Kind, "subject_type": stored.SubjectType, "subject_id": stored.SubjectID,
			"payload": stored.Payload, "reason": stored.Reason}
		if stored.AmountMicros != nil {
			after["amount_micros"], after["currency"] = stored.AmountMicros, stored.Currency
		}
		return write(ctx, tx, audit.Staff(session.User.ID), c, stored, p.OrgID, audit.ApprovalRequested, nil, after)
	})
	if err != nil {
		return Approval{}, err
	}
	return stored, nil
}

// write appends the audit row of a request.
func write(ctx context.Context, tx pgx.Tx, actor audit.Actor, c webapi.Client, a Approval, orgID *uuid.UUID, action audit.Action, before, after map[string]any) error {
	return audit.Write(ctx, tx, audit.Entry{
		Actor: actor, OrgID: orgID, Action: action, TargetType: "approval_request", TargetID: a.ID.String(), Client: c, Before: before, After: after,
	})
}

// orgOf returns the organization that a request concerns, if its subject is one.
func orgOf(a Approval) *uuid.UUID {
	if a.SubjectType == "organization" {
		return a.SubjectID
	}
	return nil
}

// Filter selects requests. An empty field selects all.
type Filter struct {
	Status, Kind   string
	RequestedBy    *uuid.UUID
	SingleOperator *bool
}

// List returns the requests of the kinds that the role may see.
func (s *Service) List(ctx context.Context, session staff.Session, f Filter, page webapi.Page) (webapi.List[Approval], error) {
	rows, _ := s.pool.Query(ctx, `
		SELECT `+columns+` FROM approval_requests
		 WHERE id < $1 AND kind = ANY($2) AND ($3 = '' OR status = $3) AND ($4 = '' OR kind = $4)
		   AND ($5::uuid IS NULL OR requested_by = $5) AND ($6::boolean IS NULL OR single_operator = $6)
		 ORDER BY id DESC LIMIT $7`,
		page.Before, visible(session.User.Role), f.Status, f.Kind, f.RequestedBy, f.SingleOperator, page.Limit+1)
	found, err := pgx.CollectRows(rows, pgx.RowToStructByName[Approval])
	if err != nil {
		return webapi.List[Approval]{}, fmt.Errorf("list the approval requests: %w", err)
	}
	return webapi.ListOf(found, page, func(a Approval) uuid.UUID { return a.ID }), nil
}

// Get returns one request; problem.NotFound when the role may not see its kind. A pending one has a
// review when its kind gives one.
func (s *Service) Get(ctx context.Context, session staff.Session, id uuid.UUID) (Approval, error) {
	found, err := s.find(ctx, session, id)
	if err != nil || found.Status != "pending" || s.kinds[found.Kind].Review == nil {
		return found, err
	}
	err = pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) (err error) {
		found.Review, err = s.kinds[found.Kind].Review(ctx, tx, found)
		return err
	})
	if err != nil {
		return Approval{}, fmt.Errorf("review an approval request: %w", err)
	}
	return found, nil
}

func (s *Service) find(ctx context.Context, session staff.Session, id uuid.UUID) (Approval, error) {
	rows, _ := s.pool.Query(ctx, "SELECT "+columns+" FROM approval_requests WHERE id = $1 AND kind = ANY($2)", id, visible(session.User.Role))
	found, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByName[Approval])
	if errors.Is(err, pgx.ErrNoRows) {
		return Approval{}, problem.NotFound
	}
	if err != nil {
		return Approval{}, fmt.Errorf("read an approval request: %w", err)
	}
	return found, nil
}
