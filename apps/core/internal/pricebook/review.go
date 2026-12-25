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
	OtherRoutes     *[]ReviewedRoute `json:"other_routes,omitempty"` // nil unless it is about a list price
}

// ReviewedRoute is a route that is not active, whose price the approval confirms.
type ReviewedRoute struct {
	ID              uuid.UUID `json:"id"`
	ProviderModelID uuid.UUID `json:"provider_model_id"`
	ProviderSlug    string    `json:"provider_slug"`
	UpstreamModelID string    `json:"upstream_model_id"`
	ListPrice       *amounts  `json:"list_price"`
	MarginBps       *int64    `json:"margin_bps"`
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
	others := []ReviewedRoute{}
	var lowest *decimal.Decimal
	for _, route := range routes {
		margin := route.after.margin()
		if !route.active {
			// A route that is younger than the request needs another one: see route_unmet in the database.
			if !route.createdAt.After(a.CreatedAt) {
				others = append(others, ReviewedRoute{
					ID: route.id, ProviderModelID: route.providerModelID, ProviderSlug: route.provider, UpstreamModelID: route.upstream,
					ListPrice: route.after.price(), MarginBps: shown(margin),
				})
			}
			continue
		}
		loses := route.after.loses()
		r.BelowCost = r.BelowCost || loses
		switch {
		case margin != nil && (lowest == nil || margin.LessThan(*lowest)):
			lowest, r.MarginModel = margin, &route.model
		case margin == nil && loses && r.MarginModel == nil:
			r.MarginModel = &route.model // it is free, and the provider is not
		}
	}
	r.MarginBps = shown(lowest)
	if p.book == modelPrices {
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
