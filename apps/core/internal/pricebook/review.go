package pricebook

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/shopspring/decimal"

	"github.com/rtlbd/bdrouter/apps/core/internal/approvals"
)

// Review is what the approver of a price or a rate has to know: the schema PriceReview.
type Review struct {
	Replaces        *version         `json:"replaces"`
	ChangeBps       *int64           `json:"change_bps"`
	BeyondGuardRail bool             `json:"beyond_guard_rail"`
	Reasons         []string         `json:"reasons"`
	Obstacle        *string          `json:"obstacle"`
	MarginBps       *int64           `json:"margin_bps"`
	MarginModel     *string          `json:"margin_model"`
	BelowCost       bool             `json:"below_cost"`
	OtherRoutes     *[]ReviewedRoute `json:"other_routes,omitempty"` // nil when it is about a rate
}

// ReviewedRoute is a route that is not active. The approval of a list price confirms the price for it; that
// of a provider price does not.
type ReviewedRoute struct {
	ID              uuid.UUID `json:"id"`
	ModelSlug       string    `json:"model_slug"`
	ProviderModelID uuid.UUID `json:"provider_model_id"`
	ProviderSlug    string    `json:"provider_slug"`
	UpstreamModelID string    `json:"upstream_model_id"`
	ListPrice       *amounts  `json:"list_price"`
	MarginBps       *int64    `json:"margin_bps"`
	BelowCost       bool      `json:"below_cost"`
}

// review reads the same as alone and apply, without their locks.
func review(ctx context.Context, tx pgx.Tx, a approvals.Approval) (Review, error) {
	p, err := open(ctx, tx, a, false)
	if err != nil {
		return Review{}, err
	}
	routes, err := p.concerned(ctx, tx)
	if err != nil {
		return Review{}, err
	}
	r := Review{Replaces: p.inForce}
	if r.Reasons, r.ChangeBps, err = p.beyond(ctx, tx, routes); err != nil {
		return Review{}, err
	}
	r.BeyondGuardRail = len(r.Reasons) > 0
	if o := p.obstacle(); o != "" {
		r.Obstacle = &o
	}
	r.BelowCost = sellsBelowCost(routes)
	others := []ReviewedRoute{}
	var lowest *decimal.Decimal
	unbounded := false // an amount is free, and the provider charges for it: no margin is lower
	for _, route := range routes {
		margin, loses := route.margin(), route.loses()
		if !route.active {
			// A route that is younger than the request needs another one: see route_unmet in the database.
			if p.book == providerPrices || !route.createdAt.After(a.CreatedAt) {
				others = append(others, ReviewedRoute{
					ID: route.id, ProviderModelID: route.providerModelID, ProviderSlug: route.provider, UpstreamModelID: route.upstream,
					ModelSlug: route.model, ListPrice: route.steps[0].after.price(), MarginBps: shown(margin), BelowCost: loses,
				})
			}
			continue
		}
		switch {
		case unbounded:
		case margin == nil && loses:
			unbounded, lowest, r.MarginModel = true, nil, &route.model
		case margin != nil && (lowest == nil || margin.LessThan(*lowest)):
			lowest, r.MarginModel = margin, &route.model
		}
	}
	r.MarginBps = shown(lowest)
	if p.book != fxRates {
		r.OtherRoutes = &others
	}
	return r, nil
}

func shown(margin *decimal.Decimal) *int64 {
	if margin == nil {
		return nil
	}
	return clamp(*margin)
}
