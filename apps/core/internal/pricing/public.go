package pricing

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// PublicPrice is the list price of a model as everybody may see it, in USD. For a cost_plus price it is
// the result, never the mark-up.
type PublicPrice struct {
	Rates
	EffectiveFrom time.Time // of a cost_plus price: when the later one of its two parts began
}

// The provider price has to be there for a fixed price too: without it Current refuses every request.
const publicPrices = `
SELECT m.model_id, m.markup_bps,
       p.input_usd_per_mtok::text, p.output_usd_per_mtok::text, p.cached_read_usd_per_mtok::text,
       p.cached_write_usd_per_mtok::text, p.per_request_usd::text,
       coalesce(m.input_usd_per_mtok, 0)::text, coalesce(m.output_usd_per_mtok, 0)::text,
       m.cached_read_usd_per_mtok::text, m.cached_write_usd_per_mtok::text, m.per_request_usd::text,
       CASE WHEN m.markup_bps IS NULL THEN m.effective_from ELSE greatest(m.effective_from, p.effective_from) END
  FROM model_price_versions m
  JOIN model_routes r            ON r.model_id = m.model_id AND r.status = 'active'
  JOIN provider_price_versions p ON p.provider_model_id = r.provider_model_id AND tstzrange(p.effective_from, p.effective_to) @> now()
 WHERE tstzrange(m.effective_from, m.effective_to) @> now()`

// Public returns the list prices that Current would use now, by the id of the model. A model without
// one, or without an active route, is missing. The age of the exchange rate does not matter here.
func (b Book) Public(ctx context.Context) (map[uuid.UUID]PublicPrice, error) {
	rows, err := b.Pool.Query(ctx, publicPrices)
	if err != nil {
		return nil, fmt.Errorf("load the public prices: %w", err)
	}
	prices := map[uuid.UUID]PublicPrice{}
	var (
		model          uuid.UUID
		markupBps      *int64 // set exactly when the pricing mode is cost_plus
		provider, list textRates
		from           time.Time
	)
	_, err = pgx.ForEachRow(rows, []any{
		&model, &markupBps,
		&provider.input, &provider.output, &provider.cachedRead, &provider.cachedWrite, &provider.perRequest,
		&list.input, &list.output, &list.cachedRead, &list.cachedWrite, &list.perRequest, &from,
	}, func() error {
		shown, factor := list, int64(0)
		if markupBps != nil {
			shown, factor = provider, *markupBps
		}
		rates, err := shown.parse()
		prices[model] = PublicPrice{Rates: rates.withMarkup(factor), EffectiveFrom: from}
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("load the public prices: %w", err)
	}
	return prices, nil
}
