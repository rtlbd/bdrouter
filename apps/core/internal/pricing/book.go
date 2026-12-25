package pricing

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/shopspring/decimal"

	"github.com/rtlbd/bdrouter/apps/core/internal/aigateway"
)

// ErrUnavailable says that a price version or an exchange rate is missing. Core then
// refuses the request, because it could not be priced.
var ErrUnavailable = errors.New("no valid price or exchange rate is in force")

// ErrRateTooOld is the ErrUnavailable of an exchange rate that is in force and was not renewed in time.
var ErrRateTooOld = fmt.Errorf("the exchange rate is too old: %w", ErrUnavailable)

// Book reads price versions from the database.
type Book struct{ Pool *pgxpool.Pool }

// Numeric values travel as text, so that no driver conversion can touch them.
const versions = `
       p.id, p.input_usd_per_mtok::text, p.output_usd_per_mtok::text, p.cached_read_usd_per_mtok::text,
       p.cached_write_usd_per_mtok::text, p.per_request_usd::text,
       m.id, m.markup_bps,
       coalesce(m.input_usd_per_mtok, 0)::text, coalesce(m.output_usd_per_mtok, 0)::text,
       m.cached_read_usd_per_mtok::text, m.cached_write_usd_per_mtok::text, m.per_request_usd::text,
       f.id, f.rate::text
  FROM provider_price_versions p, model_price_versions m, fx_rates f`

// The exclusion constraints guarantee at most one version of each kind at any instant, and one
// statement gives all three the same instant: the database's now().
const currentVersions = "SELECT f.effective_from < now() - $4::interval," + versions + `
 WHERE p.provider_model_id = $1 AND tstzrange(p.effective_from, p.effective_to) @> now()
   AND m.model_id = $2 AND tstzrange(m.effective_from, m.effective_to) @> now()
   AND f.base_currency = 'USD' AND f.quote_currency = $3
   AND tstzrange(f.effective_from, f.effective_to) @> now()`

// Current returns the versions in force now, by the clock of the database. It refuses an exchange rate
// that began longer than fxMaxAge ago with ErrRateTooOld.
func (b Book) Current(ctx context.Context, modelID, providerModelID uuid.UUID, currency string, fxMaxAge time.Duration) (Versions, error) {
	return b.load(ctx, currentVersions, providerModelID, modelID, currency, fxMaxAge)
}

// Pinned returns the versions that a hold names, whether or not they are still in force, and however
// old the exchange rate is.
// Versions never change, so a request is settled at the prices of its admission.
func (b Book) Pinned(ctx context.Context, providerPriceID, modelPriceID, fxRateID uuid.UUID) (Versions, error) {
	return b.load(ctx, "SELECT false,"+versions+" WHERE p.id = $1 AND m.id = $2 AND f.id = $3", providerPriceID, modelPriceID, fxRateID)
}

func (b Book) load(ctx context.Context, query string, args ...any) (Versions, error) {
	var (
		v              Versions
		rateTooOld     bool
		provider, list textRates
		markupBps      *int64 // set exactly when the pricing mode is cost_plus
		fx             string
	)
	err := b.Pool.QueryRow(ctx, query, args...).Scan(&rateTooOld,
		&v.ProviderPriceID, &provider.input, &provider.output, &provider.cachedRead, &provider.cachedWrite, &provider.perRequest,
		&v.ModelPriceID, &markupBps,
		&list.input, &list.output, &list.cachedRead, &list.cachedWrite, &list.perRequest,
		&v.FXRateID, &fx)
	if errors.Is(err, pgx.ErrNoRows) {
		return Versions{}, ErrUnavailable
	}
	if err != nil {
		return Versions{}, fmt.Errorf("load price versions: %w", err)
	}
	if rateTooOld {
		return Versions{}, ErrRateTooOld
	}
	var errs [3]error
	v.Provider, errs[0] = provider.parse()
	v.List, errs[1] = list.parse()
	v.FXRate, errs[2] = decimal.NewFromString(fx)
	if err := errors.Join(errs[:]...); err != nil {
		return Versions{}, fmt.Errorf("read price versions: %w", err)
	}
	if markupBps != nil {
		v.List = v.Provider.withMarkup(*markupBps)
	}
	return v, nil
}

// The provider and the model are named as the gateway names them. Only one provider has a name there.
const providerPrice = `
SELECT v.input_usd_per_mtok::text, v.output_usd_per_mtok::text, v.cached_read_usd_per_mtok::text,
       v.cached_write_usd_per_mtok::text, v.per_request_usd::text
  FROM providers p
  JOIN provider_models pm ON pm.provider_id = p.id AND pm.upstream_model_id = $2
  JOIN provider_price_versions v ON v.provider_model_id = pm.id AND tstzrange(v.effective_from, v.effective_to) @> $3::timestamptz
 WHERE p.gateway_provider_name = $1`

// ProviderCost returns what a call cost that the route served at that time, in USD. It returns
// ErrUnavailable for an empty route, for a model that the catalog does not have, and when no price was
// in force then.
func (b Book) ProviderCost(ctx context.Context, served aigateway.ServedRoute, at time.Time, u aigateway.Usage) (decimal.Decimal, error) {
	if strings.Contains(served.Provider+served.Model, "\x00") {
		return decimal.Decimal{}, ErrUnavailable // PostgreSQL would refuse the parameter, not the name
	}
	var price textRates
	err := b.Pool.QueryRow(ctx, providerPrice, served.Provider, served.Model, at).
		Scan(&price.input, &price.output, &price.cachedRead, &price.cachedWrite, &price.perRequest)
	if errors.Is(err, pgx.ErrNoRows) {
		return decimal.Decimal{}, ErrUnavailable
	}
	if err != nil {
		return decimal.Decimal{}, fmt.Errorf("load the price of a provider: %w", err)
	}
	rates, err := price.parse()
	if err != nil {
		return decimal.Decimal{}, fmt.Errorf("read the price of a provider: %w", err)
	}
	return rates.cost(u), nil
}

type textRates struct {
	input, output                       string
	cachedRead, cachedWrite, perRequest *string
}

func (t textRates) parse() (Rates, error) {
	var errs []error
	number := func(s string) decimal.Decimal {
		d, err := decimal.NewFromString(s)
		errs = append(errs, err)
		return d
	}
	optional := func(s *string) decimal.NullDecimal {
		if s == nil {
			return decimal.NullDecimal{}
		}
		return decimal.NewNullDecimal(number(*s))
	}
	r := Rates{
		Input: number(t.input), Output: number(t.output),
		CachedRead: optional(t.cachedRead), CachedWrite: optional(t.cachedWrite), PerRequest: optional(t.perRequest),
	}
	return r, errors.Join(errs...)
}
