package admin

import (
	"context"
	"net/http"

	"github.com/google/uuid"

	"github.com/rtlbd/bdrouter/apps/core/internal/approvals"
	"github.com/rtlbd/bdrouter/apps/core/internal/idempotency"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/httpserver"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/webapi"
	"github.com/rtlbd/bdrouter/apps/core/internal/pricebook"
	"github.com/rtlbd/bdrouter/apps/core/internal/staff"
)

func (a *API) listProviderPrices(c call) error {
	return listVersions(c, "provider_model_id", a.Prices.ProviderPrices)
}

func (a *API) listModelPrices(c call) error {
	return listVersions(c, "model_id", a.Prices.ModelPrices)
}

func (a *API) listFXRates(c call) error { return listVersions(c, "", a.Prices.FXRates) }

// listVersions reads the filters of the three lists. A rate has no subject, but two currencies.
func listVersions[T any](c call, subject string, list func(context.Context, pricebook.Filter, webapi.Page) (webapi.List[T], error)) error {
	q := webapi.ReadQuery(c.r)
	page, filter := q.Page(), pricebook.Filter{At: q.Time("at"), ApprovalRequestID: q.ID("approval_request_id")}
	if subject != "" {
		filter.Subject = q.ID(subject)
	} else {
		filter.Base, filter.Quote = q.One("base_currency", "USD"), q.One("quote_currency", "BDT")
	}
	if err := q.Err(); err != nil {
		return err
	}
	found, err := list(c.r.Context(), filter, page)
	return answer(c, found, err)
}

func (a *API) requestProviderPrice(c call) error {
	return requestVersion(a, c, a.Prices.RequestProviderPrice)
}

func (a *API) requestModelPrice(c call) error {
	return requestVersion(a, c, a.Prices.RequestModelPrice)
}

func (a *API) requestFXRate(c call) error { return requestVersion(a, c, a.Prices.RequestFXRate) }

func requestVersion[T any](a *API, c call,
	request func(context.Context, webapi.Client, staff.Session, *idempotency.Claim, T) (approvals.Approval, error)) error {
	body, raw, err := webapi.Body[T](c.r)
	if err != nil {
		return err
	}
	return a.once(c, uuid.Nil, raw, func(claim *idempotency.Claim) error {
		approval, err := request(c.r.Context(), c.client, c.session, claim, body)
		if err != nil {
			return a.denied(c, err)
		}
		httpserver.WriteJSON(c.w, http.StatusAccepted, approval)
		return nil
	})
}

func (a *API) withdrawProviderPrice(c call) error {
	return withdrawVersion(a, c, a.Prices.WithdrawProviderPrice)
}

func (a *API) withdrawModelPrice(c call) error {
	return withdrawVersion(a, c, a.Prices.WithdrawModelPrice)
}

func (a *API) withdrawFXRate(c call) error { return withdrawVersion(a, c, a.Prices.WithdrawFXRate) }

func withdrawVersion[T any](a *API, c call,
	withdraw func(context.Context, webapi.Client, staff.Session, *idempotency.Claim, uuid.UUID, string) (T, error)) error {
	id, err := webapi.PathID(c.r, "id")
	if err != nil {
		return err
	}
	body, raw, err := webapi.Body[struct {
		Reason string `json:"reason"`
	}](c.r)
	if err != nil {
		return err
	}
	return a.once(c, uuid.Nil, raw, func(claim *idempotency.Claim) error {
		withdrawn, err := withdraw(c.r.Context(), c.client, c.session, claim, id, body.Reason)
		return answer(c, withdrawn, err)
	})
}
