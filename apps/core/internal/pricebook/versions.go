package pricebook

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// ModelPrice is a version of a list price as staff see it, with the fields of api/openapi/admin.yaml.
// Decimal numbers are text.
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

// InForce returns the list price of a model that applies now, by the clock of the database, or nil.
func (s *Service) InForce(ctx context.Context, modelID uuid.UUID) (*ModelPrice, error) {
	rows, _ := s.pool.Query(ctx, `
		SELECT id, model_id, pricing_mode, markup_bps,
		       trim_scale(input_usd_per_mtok)::text, trim_scale(output_usd_per_mtok)::text,
		       trim_scale(cached_read_usd_per_mtok)::text, trim_scale(cached_write_usd_per_mtok)::text,
		       trim_scale(per_request_usd)::text, effective_from, effective_to, 'in_force', approval_request_id, created_by
		  FROM model_price_versions
		 WHERE model_id = $1 AND tstzrange(effective_from, effective_to) @> now()`, modelID)
	found, err := pgx.CollectExactlyOneRow(rows, pgx.RowToAddrOfStructByPos[ModelPrice])
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the list price of a model: %w", err)
	}
	return found, nil
}
