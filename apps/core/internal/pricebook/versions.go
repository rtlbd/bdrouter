package pricebook

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/rtlbd/bdrouter/apps/core/internal/audit"
	"github.com/rtlbd/bdrouter/apps/core/internal/idempotency"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/problem"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/webapi"
	"github.com/rtlbd/bdrouter/apps/core/internal/staff"
)

// ProviderPrice is a version of what a provider charges, as staff see it, with the fields of
// api/openapi/admin.yaml. Decimal numbers are text.
type ProviderPrice struct {
	ID                    uuid.UUID  `json:"id"`
	ProviderModelID       uuid.UUID  `json:"provider_model_id"`
	InputUSDPerMTok       string     `json:"input_usd_per_mtok"`
	OutputUSDPerMTok      string     `json:"output_usd_per_mtok"`
	CachedReadUSDPerMTok  *string    `json:"cached_read_usd_per_mtok"`
	CachedWriteUSDPerMTok *string    `json:"cached_write_usd_per_mtok"`
	PerRequestUSD         *string    `json:"per_request_usd"`
	Source                string     `json:"source"`
	EffectiveFrom         time.Time  `json:"effective_from"`
	EffectiveTo           *time.Time `json:"effective_to"`
	Status                string     `json:"status"`
	ApprovalRequestID     uuid.UUID  `json:"approval_request_id"`
	CreatedBy             uuid.UUID  `json:"created_by"`
}

// ModelPrice is a version of a list price, like ProviderPrice.
type ModelPrice struct {
	ID                    uuid.UUID  `json:"id"`
	ModelID               uuid.UUID  `json:"model_id"`
	PricingMode           string     `json:"pricing_mode"`
	MarkupBps             *int64     `json:"markup_bps"`
	InputUSDPerMTok       *string    `json:"input_usd_per_mtok"`
	OutputUSDPerMTok      *string    `json:"output_usd_per_mtok"`
	CachedReadUSDPerMTok  *string    `json:"cached_read_usd_per_mtok"`
	CachedWriteUSDPerMTok *string    `json:"cached_write_usd_per_mtok"`
	PerRequestUSD         *string    `json:"per_request_usd"`
	EffectiveFrom         time.Time  `json:"effective_from"`
	EffectiveTo           *time.Time `json:"effective_to"`
	Status                string     `json:"status"`
	ApprovalRequestID     uuid.UUID  `json:"approval_request_id"`
	CreatedBy             uuid.UUID  `json:"created_by"`
}

// FXRate is a version of the exchange rate, like ProviderPrice.
type FXRate struct {
	ID                uuid.UUID  `json:"id"`
	BaseCurrency      string     `json:"base_currency"`
	QuoteCurrency     string     `json:"quote_currency"`
	MidRate           string     `json:"mid_rate"`
	SpreadBps         int64      `json:"spread_bps"`
	Rate              string     `json:"rate"`
	Source            string     `json:"source"`
	EffectiveFrom     time.Time  `json:"effective_from"`
	EffectiveTo       *time.Time `json:"effective_to"`
	Status            string     `json:"status"`
	ApprovalRequestID uuid.UUID  `json:"approval_request_id"`
	CreatedBy         uuid.UUID  `json:"created_by"`
}

// The columns of the three types, in their order.
const (
	amountTexts = `trim_scale(input_usd_per_mtok)::text, trim_scale(output_usd_per_mtok)::text, trim_scale(cached_read_usd_per_mtok)::text,
		trim_scale(cached_write_usd_per_mtok)::text, trim_scale(per_request_usd)::text`
	common = `effective_from, effective_to,
		CASE WHEN isempty(tstzrange(effective_from, effective_to)) THEN 'withdrawn'
		     WHEN effective_from > now() THEN 'planned'
		     WHEN effective_to <= now() THEN 'ended'
		     ELSE 'in_force' END, approval_request_id, created_by`

	providerPriceColumns = "SELECT id, provider_model_id, " + amountTexts + ", source, " + common + " FROM provider_price_versions"
	modelPriceColumns    = "SELECT id, model_id, pricing_mode, markup_bps, " + amountTexts + ", " + common + " FROM model_price_versions"
	fxRateColumns        = `SELECT id, base_currency, quote_currency, trim_scale(mid_rate)::text, spread_bps, trim_scale(rate)::text, source, ` + common + " FROM fx_rates"
)

// InForce returns the list price of a model that applies now, by the clock of the database, or nil.
func (s *Service) InForce(ctx context.Context, modelID uuid.UUID) (*ModelPrice, error) {
	rows, _ := s.pool.Query(ctx, modelPriceColumns+" WHERE model_id = $1 AND tstzrange(effective_from, effective_to) @> now()", modelID)
	found, err := pgx.CollectExactlyOneRow(rows, pgx.RowToAddrOfStructByPos[ModelPrice])
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the list price of a model: %w", err)
	}
	return found, nil
}

// Filter selects versions. An empty field selects all.
type Filter struct {
	Subject           *uuid.UUID // the provider model or the model; not for a rate
	Base, Quote       string     // of a rate only
	At                *time.Time // in force at this time
	ApprovalRequestID *uuid.UUID
}

const (
	filtered = ` WHERE id < $1 AND ($2::timestamptz IS NULL OR tstzrange(effective_from, effective_to) @> $2)
		AND ($3::uuid IS NULL OR approval_request_id = $3) AND `
	paged = " ORDER BY id DESC LIMIT $4"
)

// ProviderPrices returns the versions of what the providers charge.
func (s *Service) ProviderPrices(ctx context.Context, f Filter, page webapi.Page) (webapi.List[ProviderPrice], error) {
	return list(ctx, s, providerPriceColumns+filtered+"($5::uuid IS NULL OR provider_model_id = $5)"+paged, f, page,
		func(v ProviderPrice) uuid.UUID { return v.ID }, f.Subject)
}

// ModelPrices returns the versions of the list prices.
func (s *Service) ModelPrices(ctx context.Context, f Filter, page webapi.Page) (webapi.List[ModelPrice], error) {
	return list(ctx, s, modelPriceColumns+filtered+"($5::uuid IS NULL OR model_id = $5)"+paged, f, page,
		func(v ModelPrice) uuid.UUID { return v.ID }, f.Subject)
}

// FXRates returns the versions of the exchange rate.
func (s *Service) FXRates(ctx context.Context, f Filter, page webapi.Page) (webapi.List[FXRate], error) {
	return list(ctx, s, fxRateColumns+filtered+"($5 = '' OR base_currency = $5) AND ($6 = '' OR quote_currency = $6)"+paged, f, page,
		func(v FXRate) uuid.UUID { return v.ID }, f.Base, f.Quote)
}

func list[T any](ctx context.Context, s *Service, sql string, f Filter, page webapi.Page, id func(T) uuid.UUID, more ...any) (webapi.List[T], error) {
	rows, _ := s.pool.Query(ctx, sql, append([]any{page.Before, f.At, f.ApprovalRequestID, page.Limit + 1}, more...)...)
	found, err := pgx.CollectRows(rows, pgx.RowToStructByPos[T])
	if err != nil {
		return webapi.List[T]{}, fmt.Errorf("list the versions: %w", err)
	}
	return webapi.ListOf(found, page, id), nil
}

// WithdrawProviderPrice takes back a planned version that has not begun.
func (s *Service) WithdrawProviderPrice(ctx context.Context, c webapi.Client, session staff.Session, claim *idempotency.Claim, id uuid.UUID, reason string) (ProviderPrice, error) {
	return withdraw[ProviderPrice](ctx, s, c, session, claim, providerPrices, providerPriceColumns, "SELECT provider_model_id FROM provider_price_versions WHERE id = $1", id, reason)
}

// WithdrawModelPrice takes back a planned version that has not begun.
func (s *Service) WithdrawModelPrice(ctx context.Context, c webapi.Client, session staff.Session, claim *idempotency.Claim, id uuid.UUID, reason string) (ModelPrice, error) {
	return withdraw[ModelPrice](ctx, s, c, session, claim, modelPrices, modelPriceColumns, "SELECT model_id FROM model_price_versions WHERE id = $1", id, reason)
}

// WithdrawFXRate takes back a planned version that has not begun.
func (s *Service) WithdrawFXRate(ctx context.Context, c webapi.Client, session staff.Session, claim *idempotency.Claim, id uuid.UUID, reason string) (FXRate, error) {
	return withdraw[FXRate](ctx, s, c, session, claim, fxRates, fxRateColumns, "SELECT NULL::uuid FROM fx_rates WHERE id = $1", id, reason)
}

// withdraw needs one person only, a working default: the version in force, which was approved, goes on,
// and nothing new is priced. Otherwise somebody whose colleague is away could not stop a slipped digit.
// What goes on can sell below cost, when a provider price was planned with it: staff are told.
func withdraw[T any](ctx context.Context, s *Service, c webapi.Client, session staff.Session, claim *idempotency.Claim, b *book, columns, subjectOf string,
	id uuid.UUID, reason string) (withdrawn T, _ error) {
	var none T
	var loses bool
	var bad problem.Check
	sentence(&bad, "reason", &reason, 1000)
	if err := bad.Err(); err != nil {
		return none, err
	}
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := session.Hold(ctx, tx); err != nil {
			return err
		}
		var subject *uuid.UUID
		err := tx.QueryRow(ctx, subjectOf, id).Scan(&subject)
		if errors.Is(err, pgx.ErrNoRows) {
			return problem.NotFound
		}
		if err != nil {
			return fmt.Errorf("find a version of %s: %w", b.table, err)
		}
		found, err := b.read(ctx, tx, subject, true)
		if err != nil {
			return err
		}
		if found.planned == nil || found.planned.ID != id {
			return problem.Conflict.With("Only a planned version can be withdrawn.")
		}
		if found.planned.imminent(found.now) {
			return problem.Conflict.With("The version begins in a moment.")
		}
		// The constraint checks each statement, so the first range goes before the other one grows.
		if err := b.end(ctx, tx, found.planned, &found.planned.From); err != nil {
			return err
		}
		if found.inForce != nil {
			if err := b.end(ctx, tx, found.inForce, nil); err != nil {
				return err
			}
		}
		if loses, err = b.losesWithout(ctx, tx, subject, found.planned, found.inForce); err != nil {
			return err
		}
		rows, _ := tx.Query(ctx, columns+" WHERE id = $1", id)
		if withdrawn, err = pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[T]); err != nil {
			return fmt.Errorf("read a withdrawn version: %w", err)
		}
		if err := claim.Complete(ctx, tx, idempotency.Result{Status: http.StatusOK, Body: withdrawn}); err != nil {
			return err
		}
		after := map[string]any{"reason": reason, "version_id": id, "reopened_version_id": found.inForce.id()}
		if loses {
			after[belowCost] = true
		}
		return audit.Write(ctx, tx, audit.Entry{
			Actor: audit.Staff(session.User.ID), Action: b.withdrawn, TargetType: b.target, TargetID: id.String(), Client: c,
			After: after,
		})
	})
	if err != nil {
		return none, err
	}
	s.alerts.raise("plan_withdrawn", "version_id", id.String(), "version_of", b.subject)
	if loses {
		s.alerts.raise(belowCost, "version_id", id.String(), "subject_type", b.subject)
	}
	return withdrawn, nil
}

// losesWithout reports whether customers pay less than the provider charges, from the beginning of the
// planned version on, when the version before it goes on instead.
func (b *book) losesWithout(ctx context.Context, tx pgx.Tx, subject *uuid.UUID, planned, reopened *version) (bool, error) {
	old, err := b.termsOf(planned)
	if err != nil {
		return false, err
	}
	wanted, err := b.termsOf(reopened)
	if err != nil {
		return false, err
	}
	routes, err := b.sales(ctx, tx, subject, planned.From, old, wanted)
	return sellsBelowCost(routes), err
}
