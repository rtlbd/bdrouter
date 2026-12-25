package admin

import (
	"github.com/rtlbd/bdrouter/apps/core/internal/approvals"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/webapi"
)

func (a *API) listApprovals(c call) error {
	q := webapi.ReadQuery(c.r)
	page, filter := q.Page(), approvals.Filter{
		Status: q.One("status", "pending", "approved", "rejected", "cancelled", "expired"),
		// Every kind can be read, also one that nobody can request yet.
		Kind: q.One("kind", "manual_topup", "wallet_adjustment", "goodwill_credit", "refund", approvals.PriceChange, approvals.FXChange,
			approvals.OrgLimitChange, approvals.SettingChange),
		RequestedBy: q.ID("requested_by"), SingleOperator: q.Bool("single_operator"),
	}
	if err := q.Err(); err != nil {
		return err
	}
	list, err := a.Approvals.List(c.r.Context(), c.session, filter, page)
	return answer(c, list, err)
}

func (a *API) getApproval(c call) error {
	id, err := webapi.PathID(c.r, "id")
	if err != nil {
		return err
	}
	approval, err := a.Approvals.Get(c.r.Context(), c.session, id)
	return answer(c, approval, err)
}

func (a *API) approve(c call) error {
	id, err := webapi.PathID(c.r, "id")
	if err != nil {
		return err
	}
	body, _, err := webapi.OptionalBody[struct {
		Note string `json:"note"`
	}](c.r)
	if err != nil {
		return err
	}
	approval, err := a.Approvals.Approve(c.r.Context(), c.client, c.session, id, body.Note)
	return answer(c, approval, a.denied(c, err))
}

func (a *API) reject(c call) error {
	id, err := webapi.PathID(c.r, "id")
	if err != nil {
		return err
	}
	body, _, err := webapi.Body[struct {
		Reason string `json:"reason"`
	}](c.r)
	if err != nil {
		return err
	}
	approval, err := a.Approvals.Reject(c.r.Context(), c.client, c.session, id, body.Reason)
	return answer(c, approval, a.denied(c, err))
}

func (a *API) cancel(c call) error {
	id, err := webapi.PathID(c.r, "id")
	if err != nil {
		return err
	}
	approval, err := a.Approvals.Cancel(c.r.Context(), c.client, c.session, id)
	return answer(c, approval, a.denied(c, err))
}
