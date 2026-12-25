package pricebook

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/shopspring/decimal"
)

// sale is what a model earns on a route: the list price, what the provider charges and the exchange
// rate. A part that is missing is nil.
type sale struct {
	list *modelTerms
	cost *providerTerms
	rate *rateTerms
}

// with replaces one part. Without terms the part is missing.
func (s sale) with(b *book, t terms) sale {
	switch t := t.(type) {
	case modelTerms:
		s.list = &t
	case providerTerms:
		s.cost = &t
	case rateTerms:
		s.rate = &t
	case nil:
		switch b {
		case modelPrices:
			s.list = nil
		case providerPrices:
			s.cost = nil
		case fxRates:
			s.rate = nil
		}
	}
	return s
}

// price returns what customers pay in USD before the exchange, or nil when it is not known. A model
// without a provider price cannot be sold.
func (s sale) price() *amounts {
	if s.list == nil || s.cost == nil {
		return nil
	}
	if s.list.PricingMode != costPlus {
		return &s.list.amounts
	}
	times := func(d *decimal.Decimal) *decimal.Decimal {
		if d == nil {
			return nil
		}
		product := d.Mul(s.list.factor()).Shift(-4)
		return &product
	}
	c := s.cost.amounts
	return &amounts{Input: times(c.Input), Output: times(c.Output), CachedRead: times(c.CachedRead), CachedWrite: times(c.CachedWrite), PerRequest: times(c.PerRequest)}
}

// pair is one amount from both sides, in the same unit: what the customer pays, and what it costs at
// the market rate.
type pair struct{ charge, cost decimal.Decimal }

func (p pair) loses() bool { return p.cost.GreaterThan(p.charge) }

// pairs returns the five amounts, or nil when a part is missing. The market rate is on both sides and
// falls out, so that the ten decimal places of the rate change no comparison. A cached amount that does
// not exist costs what other input costs, as in package pricing.
func (s sale) pairs() []pair {
	price := s.price()
	if price == nil || s.rate == nil {
		return nil
	}
	actual := func(a amounts) []decimal.Decimal {
		or := func(d, otherwise *decimal.Decimal) decimal.Decimal {
			if d == nil {
				return *otherwise
			}
			return *d
		}
		return []decimal.Decimal{*a.Input, *a.Output, or(a.CachedRead, a.Input), or(a.CachedWrite, a.Input), or(a.PerRequest, &decimal.Zero)}
	}
	charged, costs := actual(*price), actual(s.cost.amounts)
	pairs := make([]pair, len(charged))
	for i := range pairs {
		pairs[i] = pair{charge: charged[i].Mul(withBps(s.rate.SpreadBps)), cost: costs[i].Shift(4)}
	}
	return pairs
}

// margin returns the lowest margin over the amounts, in hundredths of a percent and rounded down. It is
// nil when a part is missing, every amount is free, or one is free that the provider charges for: that loss
// has no percentage.
func (s sale) margin() *decimal.Decimal {
	var lowest *decimal.Decimal
	for _, p := range s.pairs() {
		if p.charge.IsZero() {
			if p.loses() {
				return nil
			}
			continue
		}
		quotient, rest := p.charge.Sub(p.cost).Shift(4).QuoRem(p.charge, 0)
		if rest.IsNegative() {
			quotient = quotient.Sub(decimal.NewFromInt(1))
		}
		if lowest == nil || quotient.LessThan(*lowest) {
			lowest = &quotient
		}
	}
	return lowest
}

// loses reports whether customers pay less than the provider charges for one of the amounts.
func (s sale) loses() bool {
	for _, p := range s.pairs() {
		if p.loses() {
			return true
		}
	}
	return false
}

// losesMoreThan reports whether an amount has a negative margin that is lower than before.
func (s sale) losesMoreThan(before sale) bool {
	old := before.pairs()
	for i, p := range s.pairs() {
		if p.loses() && (old == nil || !old[i].loses() || p.cost.Mul(old[i].charge).GreaterThan(old[i].cost.Mul(p.charge))) {
			return true
		}
	}
	return false
}

// step is the sale without and with a change, from one moment on.
type step struct{ before, after sale }

// route is one that a change concerns. The first step is the beginning of the change; each later one is the
// beginning of a planned version of another part.
type route struct {
	id, providerModelID       uuid.UUID
	model, provider, upstream string
	active                    bool
	createdAt                 time.Time
	steps                     []step
}

// loses reports whether the route sells below cost at any step after the change.
func (r route) loses() bool {
	return slices.ContainsFunc(r.steps, func(s step) bool { return s.after.loses() })
}

// losesMore reports whether the change makes a loss, or a larger one.
func (r route) losesMore() bool {
	return slices.ContainsFunc(r.steps, func(s step) bool { return s.after.losesMoreThan(s.before) })
}

// sellsBelowCost reports whether staff have to know of a loss: on an active route any one, and on a route
// that is stopped one that this change makes, because one person can start the route.
func sellsBelowCost(routes []route) bool {
	return slices.ContainsFunc(routes, func(r route) bool { return r.active && r.loses() || r.losesMore() })
}

// margin returns the lowest margin over the steps, or nil in the cases of sale.margin.
func (r route) margin() *decimal.Decimal {
	var lowest *decimal.Decimal
	for _, s := range r.steps {
		m := s.after.margin()
		if m == nil && s.after.loses() {
			return nil
		}
		if m != nil && (lowest == nil || m.LessThan(*lowest)) {
			lowest = m
		}
	}
	return lowest
}

// concerned returns the routes that the change concerns, from its beginning on.
func (p proposal) concerned(ctx context.Context, tx pgx.Tx) ([]route, error) {
	old, err := p.termsOf(p.inForce)
	if err != nil {
		return nil, err
	}
	return p.sales(ctx, tx, p.SubjectID, p.start, old, p.wanted)
}

// sales returns the routes that rest on the versions of a subject, with what they sell at from a time on:
// with the old terms of the subject, and with the wanted ones. The other parts are those in force at that
// time, and in later steps the planned ones.
func (b *book) sales(ctx context.Context, tx pgx.Tx, subject *uuid.UUID, from time.Time, old, wanted terms) ([]route, error) {
	const rates = "base_currency = '" + usd + "' AND quote_currency = '" + bdt + "' AND"
	at := func(b *book, subject string) string {
		return "(SELECT " + b.values + " FROM " + b.table + " WHERE " + subject + " tstzrange(effective_from, effective_to) @> t.at)"
	}
	later := func(b *book, subject string) string {
		return " UNION SELECT effective_from FROM " + b.table + " WHERE " + subject + " effective_from > $2 AND NOT isempty(tstzrange(effective_from, effective_to))"
	}
	rows, _ := tx.Query(ctx, `
		SELECT r.id, pm.id, m.slug, p.slug, pm.upstream_model_id, r.status = 'active', r.created_at,
		       `+at(modelPrices, "model_id = m.id AND")+`,
		       `+at(providerPrices, "provider_model_id = pm.id AND")+`,
		       `+at(fxRates, rates)+`
		  FROM model_routes r
		  JOIN models m ON m.id = r.model_id
		  JOIN provider_models pm ON pm.id = r.provider_model_id
		  JOIN providers p ON p.id = pm.provider_id
		 CROSS JOIN LATERAL (SELECT $2::timestamptz AS at`+later(modelPrices, "model_id = m.id AND")+later(providerPrices, "provider_model_id = pm.id AND")+
		later(fxRates, rates)+`) t
		 WHERE `+b.routes+` ORDER BY m.slug, r.id, t.at`, subject, from)
	steps, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (r route, err error) {
		var list, cost, rate json.RawMessage
		if err := row.Scan(&r.id, &r.providerModelID, &r.model, &r.provider, &r.upstream, &r.active, &r.createdAt, &list, &cost, &rate); err != nil {
			return r, err
		}
		var now sale
		for _, part := range []struct {
			b   *book
			raw json.RawMessage
		}{{modelPrices, list}, {providerPrices, cost}, {fxRates, rate}} {
			if part.raw == nil {
				continue
			}
			t, err := part.b.decode(part.raw)
			if err != nil {
				return r, err
			}
			now = now.with(part.b, t)
		}
		r.steps = []step{{now.with(b, old), now.with(b, wanted)}}
		return r, nil
	})
	if err != nil {
		return nil, fmt.Errorf("read the prices of the routes: %w", err)
	}
	var found []route
	for _, r := range steps {
		if last := len(found) - 1; last >= 0 && found[last].id == r.id {
			found[last].steps = append(found[last].steps, r.steps...)
		} else {
			found = append(found, r)
		}
	}
	return found, nil
}
