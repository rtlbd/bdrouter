//go:build integration

package pricebook

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/rtlbd/bdrouter/apps/core/internal/approvals"
	"github.com/rtlbd/bdrouter/apps/core/internal/catalog"
	"github.com/rtlbd/bdrouter/apps/core/internal/catalog/catalogtest"
	"github.com/rtlbd/bdrouter/apps/core/internal/devseed"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/database"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/problem"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/webapi"
	"github.com/rtlbd/bdrouter/apps/core/internal/staff"
	"github.com/rtlbd/bdrouter/apps/core/internal/staff/stafftest"
	"github.com/rtlbd/bdrouter/apps/core/migrations/migrationstest"
)

// fixture is the service as the Admin API has it, with one active staff user: alone. A colleague is away
// until a test needs a second person. The seed gives an exchange rate of 125 without a spread.
type fixture struct {
	*testing.T
	*Service
	requests         *approvals.Service
	owner            *pgx.Conn
	pool             *pgxpool.Pool
	alone, colleague staff.Session
	registry         *prometheus.Registry
	models           int
}

func setup(t *testing.T) *fixture {
	t.Helper()
	roles := migrationstest.New(t)
	if _, err := devseed.Run(t.Context(), migrationstest.Connect(t, roles.Owner), config.NewSecret(strings.Repeat("dev-only-pepper-", 4))); err != nil {
		t.Fatal(err)
	}
	pool, err := database.OpenPool(t.Context(), roles.Staff)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	registry := prometheus.NewRegistry()
	alerts := NewAlerts(slog.New(slog.NewTextHandler(io.Discard, nil)), registry)
	f := &fixture{T: t, registry: registry, owner: migrationstest.Connect(t, roles.Owner), pool: pool, requests: approvals.New(pool, Kinds(alerts))}
	f.Service = New(pool, f.requests, alerts)
	f.alone, f.colleague = stafftest.New(t, f.owner, staff.Owner), stafftest.New(t, f.owner, staff.Finance)
	f.exec("UPDATE staff_users SET status = 'disabled' WHERE id = $1", f.colleague.User.ID)
	return f
}

func (f *fixture) exec(sql string, args ...any) {
	f.Helper()
	if _, err := f.owner.Exec(f.Context(), sql, args...); err != nil {
		f.Fatalf("%s: %v", sql, err)
	}
}

// rewrite changes what the database allows nobody to change.
func (f *fixture) rewrite(table, sql string, args ...any) {
	f.Helper()
	f.exec("ALTER TABLE " + table + " DISABLE TRIGGER USER")
	f.exec("UPDATE "+table+" "+sql, args...)
	f.exec("ALTER TABLE " + table + " ENABLE TRIGGER USER")
}

func (f *fixture) want(want, what, sql string, args ...any) {
	f.Helper()
	var got string
	if err := f.owner.QueryRow(f.Context(), "SELECT coalesce(("+sql+")::text, 'null')", args...).Scan(&got); err != nil {
		f.Fatalf("%s: %v", what, err)
	}
	if got != want {
		f.Errorf("%s: got %s, want %s", what, got, want)
	}
}

func (f *fixture) wantErr(err, want error, what string) {
	f.Helper()
	if !errors.Is(err, want) || want == nil && err != nil {
		f.Errorf("%s: got %v, want %v", what, err, want)
	}
}

func (f *fixture) alerts(event string) int {
	f.Helper()
	families, err := f.registry.Gather()
	if err != nil {
		f.Fatal(err)
	}
	for _, family := range families {
		for _, m := range family.GetMetric() {
			if m.GetLabel()[0].GetValue() == event {
				return int(m.GetCounter().GetValue())
			}
		}
	}
	return 0
}

// model makes a servable model. With numbers it has a provider price and a fixed list price, for input
// and output alike, that one person approved. That is the baseline of the guard rail.
func (f *fixture) model(numbers ...string) catalogtest.Model {
	f.Helper()
	f.models++
	m := catalogtest.Servable(f.T, f.owner, "model-"+string(rune('a'+f.models)), catalog.Capabilities{Streaming: true})
	if len(numbers) == 2 {
		catalogtest.Priced(f.T, f.owner, m, numbers[0], numbers[1])
	}
	return m
}

func both(number string) Amounts { return Amounts{Input: &number, Output: &number} }

func providerPrice(m catalogtest.Model, number string) ProviderPriceRequest {
	return ProviderPriceRequest{ProviderModelID: m.ProviderModelID.String(), Amounts: both(number), Source: "price list", Reason: "why"}
}

func modelPrice(m catalogtest.Model, number string) ModelPriceRequest {
	return ModelPriceRequest{ModelID: m.ID.String(), PricingMode: fixed, Amounts: both(number), Reason: "why"}
}

func markedUp(m catalogtest.Model, bps int64) ModelPriceRequest {
	return ModelPriceRequest{ModelID: m.ID.String(), PricingMode: costPlus, MarkupBps: &bps, Reason: "why"}
}

func fxRate(mid string, spread int64) FXRateRequest {
	return FXRateRequest{Base: "USD", Quote: "BDT", MidRate: &mid, SpreadBps: &spread, Source: "bank", Reason: "why"}
}

// send stores a request of the one who is alone.
func (f *fixture) send(in any) (approvals.Approval, error) {
	switch in := in.(type) {
	case ProviderPriceRequest:
		return f.RequestProviderPrice(f.Context(), webapi.Client{}, f.alone, nil, in)
	case ModelPriceRequest:
		return f.RequestModelPrice(f.Context(), webapi.Client{}, f.alone, nil, in)
	case FXRateRequest:
		return f.RequestFXRate(f.Context(), webapi.Client{}, f.alone, nil, in)
	default:
		f.Fatalf("no request: %T", in)
		return approvals.Approval{}, nil
	}
}

func (f *fixture) ask(in any) approvals.Approval {
	f.Helper()
	a, err := f.send(in)
	if err != nil {
		f.Fatal(err)
	}
	return a
}

// approveAlone is a decision of the requester.
func (f *fixture) approveAlone(a approvals.Approval) error {
	_, err := f.requests.Approve(f.Context(), webapi.Client{}, f.alone, a.ID, "")
	return err
}

// approveByTwo is one of the colleague, who then leaves again.
func (f *fixture) approveByTwo(a approvals.Approval) error {
	f.Helper()
	f.exec("UPDATE staff_users SET status = 'active' WHERE id = $1", f.colleague.User.ID)
	defer f.exec("UPDATE staff_users SET status = 'disabled' WHERE id = $1", f.colleague.User.ID)
	_, err := f.requests.Approve(f.Context(), webapi.Client{}, f.colleague, a.ID, "")
	return err
}

func (f *fixture) agree(in any) approvals.Approval {
	f.Helper()
	a := f.ask(in)
	f.wantErr(f.approveByTwo(a), nil, "two people")
	return a
}

// wantReasons checks why one person may not approve, as Alone refuses it and as Get shows it.
func (f *fixture) wantReasons(a approvals.Approval, want ...string) {
	f.Helper()
	err := f.approveAlone(a)
	f.wantErr(err, problem.GuardRail, "one person")
	var refusal *problem.Error
	if errors.As(err, &refusal) && refusal.Details.Detail != guardRailDetail+strings.Join(want, ", ")+"." {
		f.Errorf("got %q, want %v", refusal.Details.Detail, want)
	}
	if r := f.review(a); !r.BeyondGuardRail || strings.Join(r.Reasons, " ") != strings.Join(want, " ") {
		f.Errorf("the review: got %+v, want %v", r, want)
	}
	f.want("pending", "status", "SELECT status FROM approval_requests WHERE id = $1", a.ID)
	f.want("0", "versions", "SELECT (SELECT count(*) FROM provider_price_versions WHERE approval_request_id = $1) + (SELECT count(*) FROM model_price_versions WHERE approval_request_id = $1) + (SELECT count(*) FROM fx_rates WHERE approval_request_id = $1)", a.ID)
}

func (f *fixture) review(a approvals.Approval) Review {
	f.Helper()
	got, err := f.requests.Get(f.Context(), f.alone, a.ID)
	if err != nil {
		f.Fatal(err)
	}
	r, is := got.Review.(Review)
	if !is {
		f.Fatalf("no review: %+v", got)
	}
	return r
}

// in gives a time as it is in a request, by the clock of the database.
func (f *fixture) in(interval string) *string {
	f.Helper()
	var at string
	if err := f.owner.QueryRow(f.Context(), `SELECT to_char(clock_timestamp() AT TIME ZONE 'UTC' + $1::text::interval, 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"')`, interval).Scan(&at); err != nil {
		f.Fatal(err)
	}
	return &at
}

// approved stores a request that was approved without the service, and returns it.
func (f *fixture) approved(b *book, subject *uuid.UUID, wanted terms) approvals.Approval {
	f.Helper()
	s, err := b.read(f.Context(), f.pool, subject, false)
	if err != nil {
		f.Fatal(err)
	}
	values, _ := json.Marshal(wanted)
	raw, _ := json.Marshal(payload{New: values, Replaces: s.inForce, Withdraws: s.planned})
	a := approvals.Approval{ID: ids.New(), Kind: b.kind, SubjectType: b.subject, SubjectID: subject, Payload: raw, RequestedBy: f.alone.User.ID, CreatedAt: s.now}
	f.exec(`INSERT INTO approval_requests (id, kind, subject_type, subject_id, payload, reason, status, requested_by, decided_by, decided_at)
	        VALUES ($1, $2, $3, $4, $5, 'x', 'approved', $6, $7, now())`, a.ID, a.Kind, a.SubjectType, a.SubjectID, string(raw), a.RequestedBy, f.colleague.User.ID)
	return a
}

func (f *fixture) begin() pgx.Tx {
	f.Helper()
	tx, err := f.pool.Begin(f.Context())
	if err != nil {
		f.Fatal(err)
	}
	f.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	return tx
}

// modelOf only makes the table of TestAModelMoves... readable.
type modelOf struct{ catalogtest.Model }

var (
	client = webapi.Client{}
	page   = webapi.Page{Limit: 100, Before: uuid.Max}
)
