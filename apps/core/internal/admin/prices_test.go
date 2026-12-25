//go:build integration

package admin

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/rtlbd/bdrouter/apps/core/internal/approvals"
	"github.com/rtlbd/bdrouter/apps/core/internal/catalog"
	"github.com/rtlbd/bdrouter/apps/core/internal/catalog/catalogtest"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/webapi"
	"github.com/rtlbd/bdrouter/apps/core/internal/pricebook"
	"github.com/rtlbd/bdrouter/apps/core/internal/staff"
)

// The way of a price through the API: requested, too large for one person, approved by a second one,
// planned again and withdrawn. Each write leaves one audit row.
func TestAPriceThroughTheAPI(t *testing.T) {
	s := setup(t)
	m := catalogtest.Servable(t, s.owner, "acme/one", catalog.Capabilities{})
	alone := s.person(staff.Owner)
	audited := func(want, what string) {
		t.Helper()
		if got := s.one("SELECT string_agg(action, ' ' ORDER BY seq) FROM audit_logs WHERE action LIKE 'approval%' OR action LIKE '%withdrawn'"); got != want {
			t.Errorf("%s: %s", what, got)
		}
	}

	rate := map[string]any{"base_currency": "USD", "quote_currency": "BDT", "mid_rate": "120", "spread_bps": 250, "source": "bank", "reason": "first"}
	var first, again approvals.Approval
	alone.key = "rate"
	got := alone.do("POST", "/fx-rates", rate)
	alone.want(got, 202, "")
	got.into(t, &first)
	alone.key = "rate"
	alone.do("POST", "/fx-rates", rate).into(t, &again)
	if first.ID != again.ID || first.SubjectID != nil || first.Kind != approvals.FXChange {
		t.Errorf("got %+v, then %+v", first, again)
	}
	alone.key = "rate"
	rate["mid_rate"] = "121"
	alone.want(alone.do("POST", "/fx-rates", rate), 409, "idempotency_key_reused")
	approval := "/approvals/" + first.ID.String()
	refused := alone.do("POST", approval+"/approve", nil)
	alone.want(refused, 403, "guard_rail_exceeded")
	if !strings.Contains(refused.body, "first_version") {
		t.Errorf("no reason: %s", refused.body)
	}
	var detail struct {
		Status string
		Review *pricebook.Review
	}
	alone.do("GET", approval, nil).into(t, &detail)
	if detail.Status != "pending" || detail.Review == nil || !detail.Review.BeyondGuardRail {
		t.Errorf("got %+v", detail)
	}
	if list := alone.do("GET", "/approvals", nil); strings.Contains(list.body, "review") {
		t.Errorf("the list has a review: %s", list.body)
	}

	finance := s.person(staff.Finance)
	finance.want(finance.do("POST", approval+"/approve", map[string]string{"note": "fine"}), 200, "")
	if after := finance.do("GET", approval, nil); strings.Contains(after.body, "review") {
		t.Errorf("a decided request has a review: %s", after.body)
	}
	audited("approval_request.created approval_request.approved", "the rate")
	var rates webapi.List[pricebook.FXRate]
	finance.do("GET", "/fx-rates?base_currency=USD&quote_currency=BDT&approval_request_id="+first.ID.String(), nil).into(t, &rates)
	if len(rates.Data) != 1 || rates.Data[0].Rate != "123" || rates.Data[0].Status != "in_force" {
		t.Errorf("got %+v", rates)
	}

	price := func(path string, body map[string]any) string {
		t.Helper()
		var a approvals.Approval
		alone.do("POST", path, body).into(t, &a)
		finance.want(finance.do("POST", "/approvals/"+a.ID.String()+"/approve", nil), 200, "")
		return a.ID.String()
	}
	price("/provider-prices", map[string]any{"provider_model_id": m.ProviderModelID, "input_usd_per_mtok": "1", "output_usd_per_mtok": "2",
		"cached_read_usd_per_mtok": nil, "source": "list", "reason": "x"})
	price("/model-prices", map[string]any{"model_id": m.ID, "pricing_mode": "cost_plus", "markup_bps": 1000, "reason": "x"})
	var in struct{ At string }
	if err := json.Unmarshal([]byte(s.one("SELECT json_build_object('at', now() + interval '1 hour')")), &in); err != nil {
		t.Fatal(err)
	}
	plan := price("/model-prices", map[string]any{"model_id": m.ID, "pricing_mode": "fixed", "input_usd_per_mtok": "2", "output_usd_per_mtok": "3",
		"effective_from": in.At, "reason": "x"})
	var versions webapi.List[pricebook.ModelPrice]
	alone.do("GET", "/model-prices?model_id="+m.ID.String(), nil).into(t, &versions)
	if len(versions.Data) != 2 || versions.Data[0].Status != "planned" || versions.Data[1].Status != "in_force" || versions.Data[0].ApprovalRequestID.String() != plan {
		t.Fatalf("got %+v", versions)
	}
	withdraw := "/model-prices/" + versions.Data[0].ID.String() + "/withdraw"
	finance.want(finance.do("POST", withdraw, map[string]string{}), 422, "validation_failed")
	finance.want(finance.do("POST", "/provider-prices/"+versions.Data[0].ID.String()+"/withdraw", map[string]string{"reason": "x"}), 404, "not_found")
	finance.want(finance.do("POST", "/model-prices/none/withdraw", map[string]string{"reason": "x"}), 404, "not_found")
	var withdrawn, replayed pricebook.ModelPrice
	finance.key = "w"
	finance.do("POST", withdraw, map[string]string{"reason": "slipped"}).into(t, &withdrawn)
	finance.key = "w"
	finance.do("POST", withdraw, map[string]string{"reason": "slipped"}).into(t, &replayed)
	if withdrawn.Status != "withdrawn" || replayed.ID != withdrawn.ID || replayed.Status != "withdrawn" {
		t.Errorf("got %+v, then %+v", withdrawn, replayed)
	}
	finance.want(finance.do("POST", withdraw, map[string]string{"reason": "slipped"}), 409, "conflict")
	audited(strings.Repeat("approval_request.created approval_request.approved ", 4)+"model_price.plan_withdrawn", "all")

	// The request that made the version in force, seen by everybody who may see prices.
	readonly := s.person(staff.Readonly)
	for _, path := range []string{"/provider-prices?provider_model_id=" + m.ProviderModelID.String(), "/model-prices?at=" + strings.ReplaceAll(in.At, "+", "%2B"), "/fx-rates?limit=1"} {
		got := readonly.do("GET", path, nil)
		readonly.want(got, 200, "")
		if strings.Count(got.body, `"status"`) != 1 {
			t.Errorf("%s: %s", path, got.body)
		}
	}
}

// Every mistake is answered with the name of its field, also in the amounts and in what is no text.
func TestAWrongPriceIsNamed(t *testing.T) {
	s := setup(t)
	b := s.person(staff.Catalog)
	for _, c := range []struct{ path, body, field string }{
		{"/provider-prices", `{"input_usd_per_mtok": 1.5}`, "input_usd_per_mtok"}, // a JSON number was rounded by somebody
		{"/provider-prices", `{"provider_model_id": 7}`, "provider_model_id"},
		{"/provider-prices", `{"provider_model_id": "7"}`, "provider_model_id"},
		{"/provider-prices", `{"effective_from": "soon"}`, "effective_from"},
		{"/provider-prices", `{"approval_request_id": "x"}`, "approval_request_id"},
		{"/model-prices", `{"markup_bps": 1.5}`, "markup_bps"},
		{"/model-prices", `{"markup_bps": "1"}`, "markup_bps"},
		{"/model-prices", `{"source": "x"}`, "source"},
		{"/fx-rates", `{"rate": "125"}`, "rate"}, // only computed
		{"/fx-rates", `{"spread_bps": 99999999999999999999}`, "spread_bps"},
	} {
		got := b.do("POST", c.path, json.RawMessage(c.body))
		b.want(got, 422, "validation_failed")
		if !strings.Contains(got.body, `"field":"`+c.field+`"`) {
			t.Errorf("%s %s: %s", c.path, c.body, got.body)
		}
	}
	for _, path := range []string{"/fx-rates?base_currency=BDT", "/fx-rates?quote_currency=USD", "/model-prices?model_id=1", "/provider-prices?at=now",
		"/model-prices?approval_request_id=x", "/provider-prices?limit=0"} {
		b.want(b.do("GET", path, nil), 422, "validation_failed")
	}
	if got := s.one("SELECT count(*) FROM approval_requests"); got != "0" {
		t.Errorf("%s requests", got)
	}
}
