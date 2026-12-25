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
		if p.loses() && (old == nil || p.worseThan(old[i])) {
			return true
		}
	}
	return false
}

// worseThan compares the loss with the pair before. An amount that is free before and after has no margin,
// so what it costs counts.
func (p pair) worseThan(old pair) bool {
	if p.charge.IsZero() && old.charge.IsZero() {
		return p.cost.GreaterThan(old.cost)
	}
	return !old.loses() || p.cost.Mul(old.charge).GreaterThan(old.cost.Mul(p.charge))
}

// step is the sale without and with a change, from one moment on.
type step struct {
	at            time.Time
	costKnownAt   *time.Time // when the provider price came that is in force then
	before, after sale
}

// route is one that a change concerns. It has a step for the beginning of the change, for that of a version
// which the change takes away, and for each later version of another part.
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

// from returns the step at which the change begins.
func (r route) from(start time.Time) int {
	return slices.IndexFunc(r.steps, func(s step) bool { return !s.at.Before(start) })
}

// confirmed reports whether a list price that was requested then counts for the route from "start" on. It does
// not when the route is younger, or a provider price at which the route would sell below cost.
func (r route) confirmed(requested, start time.Time) bool {
	return !r.createdAt.After(requested) && !slices.ContainsFunc(r.steps[r.from(start):], func(s step) bool {
		return s.after.loses() && s.costKnownAt.After(requested)
	})
}

// concerned returns the routes that the change concerns, with what they sell at.
func (p proposal) concerned(ctx context.Context, tx pgx.Tx) ([]route, error) {
	return p.sales(ctx, tx, p.SubjectID, p.state, p.start, p.wanted)
}

// sales returns the routes that rest on the versions of a subject, with what they sell at without and with a
// change: the wanted terms from "start" on, in place of the planned version. The two differ from the earlier
// of both beginnings on: when a plan is put off, the version in force goes on in between.
func (b *book) sales(ctx context.Context, tx pgx.Tx, subject *uuid.UUID, now state, start time.Time, wanted terms) ([]route, error) {
	inForce, err := b.termsOf(now.inForce)
	if err != nil {
		return nil, err
	}
	planned, err := b.termsOf(now.planned)
	if err != nil {
		return nil, err
	}
	begins := []time.Time{start}
	if now.planned != nil {
		begins = append(begins, now.planned.From)
	}
	const rates = "base_currency = '" + usd + "' AND quote_currency = '" + bdt + "' AND"
	at := func(b *book, subject string) string {
		return "(SELECT " + b.values + " FROM " + b.table + " WHERE " + subject + " tstzrange(effective_from, effective_to) @> t.at)"
	}
	later := func(b *book, subject string) string {
		return " UNION SELECT effective_from FROM " + b.table + " WHERE " + subject + " effective_from > (SELECT min(at) FROM unnest($2::timestamptz[]) at) AND NOT isempty(tstzrange(effective_from, effective_to))"
	}
	rows, _ := tx.Query(ctx, `
		SELECT r.id, pm.id, m.slug, p.slug, pm.upstream_model_id, r.status = 'active', r.created_at, t.at,
		       (SELECT created_at FROM provider_price_versions WHERE provider_model_id = pm.id AND tstzrange(effective_from, effective_to) @> t.at),
		       `+at(modelPrices, "model_id = m.id AND")+`,
		       `+at(providerPrices, "provider_model_id = pm.id AND")+`,
		       `+at(fxRates, rates)+`
		  FROM model_routes r
		  JOIN models m ON m.id = r.model_id
		  JOIN provider_models pm ON pm.id = r.provider_model_id
		  JOIN providers p ON p.id = pm.provider_id
		 CROSS JOIN LATERAL (SELECT unnest($2::timestamptz[]) AS at`+later(modelPrices, "model_id = m.id AND")+later(providerPrices, "provider_model_id = pm.id AND")+
		later(fxRates, rates)+`) t
		 WHERE `+b.routes+` ORDER BY m.slug, r.id, t.at`, subject, begins)
	steps, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (r route, err error) {
		var s step
		var list, cost, rate json.RawMessage
		if err := row.Scan(&r.id, &r.providerModelID, &r.model, &r.provider, &r.upstream, &r.active, &r.createdAt, &s.at, &s.costKnownAt, &list, &cost, &rate); err != nil {
			return r, err
		}
		var others sale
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
			others = others.with(part.b, t)
		}
		before, after := inForce, inForce
		if now.planned != nil && !s.at.Before(now.planned.From) {
			before = planned
		}
		if !s.at.Before(start) {
			after = wanted
		}
		s.before, s.after = others.with(b, before), others.with(b, after)
		r.steps = []step{s}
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
