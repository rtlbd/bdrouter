package admin

import (
	"net/http"

	"github.com/rtlbd/bdrouter/apps/core/internal/backoffice"
	"github.com/rtlbd/bdrouter/apps/core/internal/idempotency"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/httpserver"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/webapi"
)

func (a *API) listOrganizations(c call) error {
	q := webapi.ReadQuery(c.r)
	page, text, status := q.Page(), q.Text("q", 100), q.One("status", "active", "suspended", "closed")
	if err := q.Err(); err != nil {
		return err
	}
	list, err := a.Backoffice.ListOrganizations(c.r.Context(), c.client, c.session, text, status, page)
	return answer(c, list, err)
}

func (a *API) getOrganization(c call) error {
	id, err := webapi.PathID(c.r, "org_id")
	if err != nil {
		return err
	}
	org, err := a.Backoffice.Organization(c.r.Context(), c.client, c.session, id)
	return answer(c, org, err)
}

func (a *API) setOrganizationStatus(c call) error {
	id, err := webapi.PathID(c.r, "org_id")
	if err != nil {
		return err
	}
	body, _, err := webapi.Body[backoffice.StatusChange](c.r)
	if err != nil {
		return err
	}
	org, err := a.Backoffice.SetOrganizationStatus(c.r.Context(), c.client, c.session, id, body)
	return answer(c, org, err)
}

func (a *API) getLimits(c call) error {
	id, err := webapi.PathID(c.r, "org_id")
	if err != nil {
		return err
	}
	limits, err := a.Backoffice.Limits(c.r.Context(), c.client, c.session, id)
	return answer(c, limits, err)
}

func (a *API) requestLimits(c call) error {
	id, err := webapi.PathID(c.r, "org_id")
	if err != nil {
		return err
	}
	body, raw, err := webapi.Body[backoffice.LimitsChange](c.r)
	if err != nil {
		return err
	}
	return a.once(c, id, raw, func(claim *idempotency.Claim) error {
		approval, err := a.Backoffice.RequestLimits(c.r.Context(), c.client, c.session, claim, id, body)
		if err != nil {
			return a.denied(c, err)
		}
		httpserver.WriteJSON(c.w, http.StatusAccepted, approval)
		return nil
	})
}

func (a *API) listUsers(c call) error {
	q := webapi.ReadQuery(c.r)
	page, email, status := q.Page(), q.Text("email", 254), q.One("status", "active", "suspended", "deleted")
	if err := q.Err(); err != nil {
		return err
	}
	list, err := a.Backoffice.ListUsers(c.r.Context(), c.client, c.session, email, status, page)
	return answer(c, list, err)
}

func (a *API) getUser(c call) error {
	id, err := webapi.PathID(c.r, "id")
	if err != nil {
		return err
	}
	user, err := a.Backoffice.User(c.r.Context(), c.client, c.session, id)
	return answer(c, user, err)
}

func (a *API) setUserStatus(c call) error {
	id, err := webapi.PathID(c.r, "id")
	if err != nil {
		return err
	}
	body, _, err := webapi.Body[backoffice.StatusChange](c.r)
	if err != nil {
		return err
	}
	user, err := a.Backoffice.SetUserStatus(c.r.Context(), c.client, c.session, id, body)
	return answer(c, user, err)
}

func (a *API) listWallets(c call) error {
	q := webapi.ReadQuery(c.r)
	page, filter := q.Page(), backoffice.WalletFilter{
		OrgID: q.ID("org_id"), Status: q.One("status", "active", "frozen", "closed"), Negative: q.Bool("negative"),
	}
	if err := q.Err(); err != nil {
		return err
	}
	list, err := a.Backoffice.ListWallets(c.r.Context(), c.client, c.session, filter, page)
	return answer(c, list, err)
}

func (a *API) getWallet(c call) error {
	id, err := webapi.PathID(c.r, "wallet_id")
	if err != nil {
		return err
	}
	wallet, err := a.Backoffice.Wallet(c.r.Context(), c.client, c.session, id)
	return answer(c, wallet, err)
}

func (a *API) listLedger(c call) error {
	id, err := webapi.PathID(c.r, "wallet_id")
	if err != nil {
		return err
	}
	q := webapi.ReadQuery(c.r)
	page, filter := q.Page(), backoffice.LedgerFilter{
		Type: q.One("type", "usage_capture", "topup", "refund", "chargeback", "adjustment", "goodwill_credit", "writeoff", "reversal"),
		From: q.Time("from"), To: q.Time("to"),
	}
	if err := q.Err(); err != nil {
		return err
	}
	list, err := a.Backoffice.Ledger(c.r.Context(), c.client, c.session, id, filter, page)
	return answer(c, list, err)
}

func (a *API) listRequests(c call) error {
	q := webapi.ReadQuery(c.r)
	page, filter := q.Page(), backoffice.RequestFilter{
		OrgID: q.ID("org_id"), APIKeyID: q.ID("api_key_id"), ModelID: q.ID("model_id"),
		ProviderModelID: q.ID("provider_model_id"), AttemptID: q.ID("attempt_id"),
		Status: q.One("status", "reserved", "in_flight", "settling", "settled", "released"),
		Outcome: q.One("outcome", "success", "upstream_error", "gateway_error", "platform_error", "client_cancelled", "timeout",
			"content_filtered", "abandoned"),
		ErrorCode: q.Text("error_code", 100), From: q.Time("from"), To: q.Time("to"),
	}
	if err := q.Err(); err != nil {
		return err
	}
	list, err := a.Backoffice.ListRequests(c.r.Context(), c.client, c.session, filter, page)
	return answer(c, list, err)
}

func (a *API) getRequest(c call) error {
	id, err := webapi.PathID(c.r, "id")
	if err != nil {
		return err
	}
	request, err := a.Backoffice.Request(c.r.Context(), c.client, c.session, id)
	return answer(c, request, err)
}
