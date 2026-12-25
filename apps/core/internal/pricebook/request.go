package pricebook

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/rtlbd/bdrouter/apps/core/internal/approvals"
	"github.com/rtlbd/bdrouter/apps/core/internal/idempotency"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/problem"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/webapi"
	"github.com/rtlbd/bdrouter/apps/core/internal/staff"
)

// Amounts are the five amounts of a request, as text.
type Amounts struct {
	Input       *string `json:"input_usd_per_mtok"`
	Output      *string `json:"output_usd_per_mtok"`
	CachedRead  *string `json:"cached_read_usd_per_mtok"`
	CachedWrite *string `json:"cached_write_usd_per_mtok"`
	PerRequest  *string `json:"per_request_usd"`
}

// ProviderPriceRequest is the body of POST /provider-prices. Ids and times are text here and in the
// next two types, so that a wrong one is answered with the name of its field.
type ProviderPriceRequest struct {
	ProviderModelID string `json:"provider_model_id"`
	Amounts
	EffectiveFrom *string `json:"effective_from"`
	Source        string  `json:"source"`
	Reason        string  `json:"reason"`
}

// ModelPriceRequest is the body of POST /model-prices.
type ModelPriceRequest struct {
	ModelID     string `json:"model_id"`
	PricingMode string `json:"pricing_mode"`
	MarkupBps   *int64 `json:"markup_bps"`
	Amounts
	EffectiveFrom *string `json:"effective_from"`
	Reason        string  `json:"reason"`
}

// FXRateRequest is the body of POST /fx-rates.
type FXRateRequest struct {
	Base          string  `json:"base_currency"`
	Quote         string  `json:"quote_currency"`
	MidRate       *string `json:"mid_rate"`
	SpreadBps     *int64  `json:"spread_bps"`
	EffectiveFrom *string `json:"effective_from"`
	Source        string  `json:"source"`
	Reason        string  `json:"reason"`
}

// The largest values that a request may have: working defaults against slipped digits.
var (
	maxPerMTok    = decimal.NewFromInt(10_000)
	maxPerRequest = decimal.NewFromInt(100)
	maxMidRate    = decimal.NewFromInt(1_000_000)
)

const (
	maxMarkupBps = 100_000
	maxSpreadBps = 5_000
)

// form is what the columns of the three tables hold without rounding.
var form = regexp.MustCompile(`^[0-9]{1,10}(\.[0-9]{1,10})?$`)

func number(c *problem.Check, field string, text *string, most decimal.Decimal) *decimal.Decimal {
	if text == nil {
		return nil
	}
	if !c.That(form.MatchString(*text), field, "Must be a decimal number as text, with at most 10 digits before the point and 10 after it.") {
		return nil
	}
	n, err := decimal.NewFromString(*text)
	if !c.That(err == nil && n.LessThanOrEqual(most), field, "Must be at most "+most.String()+".") {
		return nil
	}
	return &n
}

func (a Amounts) check(c *problem.Check) amounts {
	c.That(a.Input != nil, "input_usd_per_mtok", "Is required.")
	c.That(a.Output != nil, "output_usd_per_mtok", "Is required.")
	return amounts{
		Input: number(c, "input_usd_per_mtok", a.Input, maxPerMTok), Output: number(c, "output_usd_per_mtok", a.Output, maxPerMTok),
		CachedRead:  number(c, "cached_read_usd_per_mtok", a.CachedRead, maxPerMTok),
		CachedWrite: number(c, "cached_write_usd_per_mtok", a.CachedWrite, maxPerMTok),
		PerRequest:  number(c, "per_request_usd", a.PerRequest, maxPerRequest),
	}
}

func identity(c *problem.Check, field, text string) *uuid.UUID {
	id, err := uuid.Parse(text)
	c.That(err == nil && len(text) == 36, field, "Must be a UUID.")
	return &id
}

func sentence(c *problem.Check, field string, text *string, longest int) {
	*text = strings.TrimSpace(*text)
	c.Text(field, *text, 1, longest)
}

func beginning(c *problem.Check, text *string) *time.Time {
	if text == nil {
		return nil
	}
	at, err := time.Parse(time.RFC3339, *text)
	c.That(err == nil, "effective_from", "Must be an RFC 3339 time or null.")
	at = at.UTC().Truncate(time.Microsecond) // what the database can hold
	return &at
}

// RequestProviderPrice asks for a new price of a provider, which a second person approves.
func (s *Service) RequestProviderPrice(ctx context.Context, c webapi.Client, session staff.Session, claim *idempotency.Claim, in ProviderPriceRequest) (approvals.Approval, error) {
	var check problem.Check
	subject, prices, from := identity(&check, "provider_model_id", in.ProviderModelID), in.check(&check), beginning(&check, in.EffectiveFrom)
	sentence(&check, "source", &in.Source, 200)
	sentence(&check, "reason", &in.Reason, 1000)
	if err := check.Err(); err != nil {
		return approvals.Approval{}, err
	}
	return s.request(ctx, c, session, claim, providerPrices, subject, providerTerms{amounts: prices, Source: in.Source}, from, in.Reason)
}

// RequestModelPrice asks for a new list price, which a second person approves.
func (s *Service) RequestModelPrice(ctx context.Context, c webapi.Client, session staff.Session, claim *idempotency.Claim, in ModelPriceRequest) (approvals.Approval, error) {
	var check problem.Check
	subject, from := identity(&check, "model_id", in.ModelID), beginning(&check, in.EffectiveFrom)
	wanted := modelTerms{PricingMode: in.PricingMode, MarkupBps: in.MarkupBps}
	switch in.PricingMode {
	case fixed:
		check.That(in.MarkupBps == nil, "markup_bps", "Is only for cost_plus.")
		wanted.amounts = in.check(&check)
	case costPlus:
		check.That(in.MarkupBps != nil && *in.MarkupBps >= 0 && *in.MarkupBps <= maxMarkupBps, "markup_bps", "Must be a number from 0 to 100000.")
		for name, amount := range map[string]*string{
			"input_usd_per_mtok": in.Input, "output_usd_per_mtok": in.Output, "cached_read_usd_per_mtok": in.CachedRead,
			"cached_write_usd_per_mtok": in.CachedWrite, "per_request_usd": in.PerRequest,
		} {
			check.That(amount == nil, name, "Is only for fixed.")
		}
	default:
		check.That(false, "pricing_mode", "Must be one of fixed, cost_plus.")
	}
	sentence(&check, "reason", &in.Reason, 1000)
	if err := check.Err(); err != nil {
		return approvals.Approval{}, err
	}
	return s.request(ctx, c, session, claim, modelPrices, subject, wanted, from, in.Reason)
}

// RequestFXRate asks for a new exchange rate, which a second person approves. The rate that customers
// are charged at is computed here, once, so that the approver sees the very number.
func (s *Service) RequestFXRate(ctx context.Context, c webapi.Client, session staff.Session, claim *idempotency.Claim, in FXRateRequest) (approvals.Approval, error) {
	var check problem.Check
	check.That(in.Base == usd, "base_currency", "Must be USD.")
	check.That(in.Quote == bdt, "quote_currency", "Must be BDT.")
	check.That(in.MidRate != nil, "mid_rate", "Is required.")
	mid, from := number(&check, "mid_rate", in.MidRate, maxMidRate), beginning(&check, in.EffectiveFrom)
	check.That(mid == nil || mid.IsPositive(), "mid_rate", "Must be above 0.")
	check.That(in.SpreadBps != nil && *in.SpreadBps >= 0 && *in.SpreadBps <= maxSpreadBps, "spread_bps", "Must be a number from 0 to 5000.")
	sentence(&check, "source", &in.Source, 200)
	sentence(&check, "reason", &in.Reason, 1000)
	if err := check.Err(); err != nil {
		return approvals.Approval{}, err
	}
	return s.request(ctx, c, session, claim, fxRates, nil, rateTerms{
		Base: usd, Quote: bdt, MidRate: *mid, SpreadBps: *in.SpreadBps, Rate: mid.Mul(withBps(*in.SpreadBps)).Shift(-4).Round(10), Source: in.Source,
	}, from, in.Reason)
}

// request stores what is wanted together with what it replaces, so that the approver and the audit log
// have both. Whether that is still true is checked again under the locks, now and with the approval.
func (s *Service) request(ctx context.Context, c webapi.Client, session staff.Session, claim *idempotency.Claim, b *book, subject *uuid.UUID,
	wanted terms, from *time.Time, reason string) (approvals.Approval, error) {
	var exists bool
	if err := s.pool.QueryRow(ctx, b.exists, subject).Scan(&exists); err != nil {
		return approvals.Approval{}, fmt.Errorf("find the subject of a price: %w", err)
	}
	if !exists {
		return approvals.Approval{}, problem.Invalid(b.field, "Does not exist.")
	}
	found, err := b.read(ctx, s.pool, subject, false)
	if err != nil {
		return approvals.Approval{}, err
	}
	if from != nil && (!from.After(found.now) || from.Sub(found.now) > b.longest) {
		return approvals.Approval{}, problem.Invalid("effective_from",
			fmt.Sprintf("Must be in the future, and at most %d hours away.", int(b.longest.Hours())))
	}
	values, err := json.Marshal(wanted)
	if err != nil {
		return approvals.Approval{}, fmt.Errorf("encode the values of a version: %w", err)
	}
	return s.approvals.Request(ctx, c, session, claim, approvals.Proposal{
		Kind: b.kind, SubjectType: b.subject, SubjectID: subject, Reason: reason,
		Payload: payload{New: values, From: from, Replaces: found.inForce, Withdraws: found.planned},
	})
}
