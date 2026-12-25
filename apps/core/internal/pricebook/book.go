package pricebook

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/rtlbd/bdrouter/apps/core/internal/approvals"
	"github.com/rtlbd/bdrouter/apps/core/internal/audit"
)

// book is one of the three tables of versions. In its SQL texts $1 is the subject of the versions: a
// provider model, a model, or null for the one exchange rate. All texts are constants of this file.
type book struct {
	table   string
	subject string // the subject_type of its approval requests
	kind    string // of these requests
	field   string // that names the subject in a request
	target  string // the target_type of an audit row about a version

	exists  string // whether the subject exists
	key     string // the condition for the versions of a subject
	values  string // the terms as a JSON object
	insert  string // the columns of the subject and the terms
	from    string // the same columns, where $5 is the subject and $6 the terms
	routes  string // the condition for the routes that a change concerns, r
	decode  func([]byte) (terms, error)
	longest time.Duration // from a request to a planned beginning, a working default

	withdrawn audit.Action
}

// The five amounts of a price. The numbers travel as text, so that no driver conversion can touch them.
const (
	amountColumns = "input_usd_per_mtok, output_usd_per_mtok, cached_read_usd_per_mtok, cached_write_usd_per_mtok, per_request_usd"
	amountValues  = `'input_usd_per_mtok', trim_scale(input_usd_per_mtok)::text, 'output_usd_per_mtok', trim_scale(output_usd_per_mtok)::text,
	'cached_read_usd_per_mtok', trim_scale(cached_read_usd_per_mtok)::text, 'cached_write_usd_per_mtok', trim_scale(cached_write_usd_per_mtok)::text,
	'per_request_usd', trim_scale(per_request_usd)::text`
)

// The currencies of the prices and of the wallets: the only pair with a rate, a working default (OD-01).
const (
	usd = "USD"
	bdt = "BDT"
)

var (
	providerPrices = &book{
		table: "provider_price_versions", subject: "provider_model", kind: approvals.PriceChange, field: "provider_model_id", target: "provider_price",
		exists: "SELECT EXISTS (SELECT FROM provider_models WHERE id = $1)",
		key:    "provider_model_id = $1",
		values: "jsonb_build_object(" + amountValues + ", 'source', source)",
		insert: "provider_model_id, " + amountColumns + ", source",
		from:   "$5::uuid, " + amountColumns + ", source FROM jsonb_populate_record(NULL::provider_price_versions, $6::jsonb)",
		routes: "r.provider_model_id = $1", decode: decode[providerTerms], longest: 90 * 24 * time.Hour, withdrawn: audit.ProviderPriceWithdrawn,
	}
	modelPrices = &book{
		table: "model_price_versions", subject: "model", kind: approvals.PriceChange, field: "model_id", target: "model_price",
		exists: "SELECT EXISTS (SELECT FROM models WHERE id = $1)",
		key:    "model_id = $1",
		values: "jsonb_build_object('pricing_mode', pricing_mode, 'markup_bps', markup_bps, " + amountValues + ")",
		insert: "model_id, pricing_mode, markup_bps, " + amountColumns,
		from:   "$5::uuid, pricing_mode, markup_bps, " + amountColumns + " FROM jsonb_populate_record(NULL::model_price_versions, $6::jsonb)",
		routes: "r.model_id = $1", decode: decode[modelTerms], longest: 90 * 24 * time.Hour, withdrawn: audit.ModelPriceWithdrawn,
	}
	fxRates = &book{
		table: "fx_rates", subject: "fx_rate", kind: approvals.FXChange, target: "fx_rate",
		exists: "SELECT $1::uuid IS NULL",
		key:    "$1::uuid IS NULL AND base_currency = '" + usd + "' AND quote_currency = '" + bdt + "'",
		values: `jsonb_build_object('base_currency', base_currency, 'quote_currency', quote_currency, 'mid_rate', trim_scale(mid_rate)::text,
			'spread_bps', spread_bps, 'rate', trim_scale(rate)::text, 'source', source)`,
		insert: "base_currency, quote_currency, mid_rate, spread_bps, rate, source",
		from: `base_currency, quote_currency, mid_rate, spread_bps, rate, source FROM jsonb_populate_record(NULL::fx_rates, $6::jsonb)
			WHERE $5::uuid IS NULL AND base_currency = '` + usd + "' AND quote_currency = '" + bdt + "'",
		routes: "$1::uuid IS NULL", decode: decode[rateTerms], longest: rateLifetime, withdrawn: audit.FXRateWithdrawn,
	}
)

// rateLifetime is how long after its request an exchange rate may begin: a working default. The age of
// a rate counts from its beginning, so without this an old rate would pass for a new one.
const rateLifetime = 24 * time.Hour

// bookOf returns the table that a request changes.
func bookOf(a approvals.Approval) (*book, error) {
	for _, b := range []*book{providerPrices, modelPrices, fxRates} {
		if b.kind == a.Kind && b.subject == a.SubjectType && (a.SubjectID == nil) == (b == fxRates) {
			return b, nil
		}
	}
	return nil, fmt.Errorf("approval request %s of the kind %s has the subject %q", a.ID, a.Kind, a.SubjectType)
}

// version is one that exists, as the payload of a request shows it.
type version struct {
	ID     uuid.UUID       `json:"id"`
	From   time.Time       `json:"effective_from"`
	To     *time.Time      `json:"-"`
	Values json.RawMessage `json:"values"`
}

// is compares a version with the one that a request named, where both can be missing.
func (v *version) is(named *version) bool {
	return v == nil && named == nil || v != nil && named != nil && v.ID == named.ID
}

// id returns the id for an audit row, or nil.
func (v *version) id() *uuid.UUID {
	if v == nil {
		return nil
	}
	return &v.ID
}

// payload is what a request stores and what its approver and the audit log see.
type payload struct {
	New       json.RawMessage `json:"new"`
	From      *time.Time      `json:"effective_from"` // nil for the time of the approval
	Replaces  *version        `json:"replaces"`       // the version in force when the request was made
	Withdraws *version        `json:"withdraws"`      // the planned one
}

// state is what a subject has at a moment of the clock of the database.
type state struct {
	now     time.Time
	inForce *version
	planned *version
}

// querier is a pool or a transaction.
type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// read returns the versions that have neither ended nor been withdrawn. With lock nobody else changes
// them until the transaction ends. FOR UPDATE would also stop every settlement at these prices, because
// usage_records refers to them.
func (b *book) read(ctx context.Context, db querier, subject *uuid.UUID, lock bool) (s state, _ error) {
	sql := "SELECT id, effective_from, effective_to, " + b.values + " FROM " + b.table + " WHERE " + b.key + `
		   AND (effective_to IS NULL OR effective_to > now()) AND NOT isempty(tstzrange(effective_from, effective_to))
		 ORDER BY effective_from`
	if lock {
		sql += " FOR NO KEY UPDATE"
	}
	rows, _ := db.Query(ctx, sql, subject)
	open, err := pgx.CollectRows(rows, pgx.RowToAddrOfStructByPos[version])
	if err != nil {
		return s, fmt.Errorf("read the open versions of %s: %w", b.table, err)
	}
	// Read after the locks: the statement above may have waited for them.
	if err := db.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&s.now); err != nil {
		return s, fmt.Errorf("read the clock of the database: %w", err)
	}
	for _, v := range open {
		switch {
		case v.From.After(s.now):
			if s.planned == nil {
				s.planned = v
			}
		case v.To == nil || v.To.After(s.now):
			s.inForce = v
		}
	}
	return s, nil
}

// baseline returns the version from which small steps are counted: the last one that began and that two
// people approved, or the first one. route_unmet of the database asks in the same way.
func (b *book) baseline(ctx context.Context, tx pgx.Tx, subject *uuid.UUID, now time.Time) (*version, error) {
	rows, _ := tx.Query(ctx, `
		SELECT v.id, v.effective_from, v.effective_to, v.terms
		  FROM (SELECT id, effective_from, effective_to, approval_request_id, `+b.values+` AS terms FROM `+b.table+` WHERE `+b.key+`) v
		  JOIN approval_requests a ON a.id = v.approval_request_id
		 WHERE v.effective_from <= $2 AND NOT isempty(tstzrange(v.effective_from, v.effective_to))
		 ORDER BY a.single_operator, CASE WHEN a.single_operator THEN v.effective_from END, v.effective_from DESC LIMIT 1`, subject, now)
	v, err := pgx.CollectExactlyOneRow(rows, pgx.RowToAddrOfStructByPos[version])
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the last agreed version of %s: %w", b.table, err)
	}
	return v, nil
}

// proposal is a request together with what it meets.
type proposal struct {
	*book
	approvals.Approval
	payload
	state
	wanted terms
	start  time.Time // when the new version would begin
}

// open reads a request and the versions that it would change.
func open(ctx context.Context, tx pgx.Tx, a approvals.Approval, lock bool) (p proposal, err error) {
	p.Approval = a
	if p.book, err = bookOf(a); err != nil {
		return p, err
	}
	if err := json.Unmarshal(a.Payload, &p.payload); err != nil {
		return p, fmt.Errorf("read the payload of approval request %s: %w", a.ID, err)
	}
	if p.wanted, err = p.decode(p.New); err != nil {
		return p, fmt.Errorf("read the new values of approval request %s: %w", a.ID, err)
	}
	if p.state, err = p.read(ctx, tx, a.SubjectID, lock); err != nil {
		return p, err
	}
	p.start = p.now
	if p.From != nil {
		p.start = *p.From
	}
	return p, nil
}

// termsOf returns the terms of a version, or nil without one.
func (b *book) termsOf(v *version) (terms, error) {
	if v == nil {
		return nil, nil
	}
	t, err := b.decode(v.Values)
	if err != nil {
		return nil, fmt.Errorf("read the values of version %s: %w", v.ID, err)
	}
	return t, nil
}
