package admin

import (
	"net/http"

	"github.com/google/uuid"

	"github.com/rtlbd/bdrouter/apps/core/internal/control"
	"github.com/rtlbd/bdrouter/apps/core/internal/idempotency"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/httpserver"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/webapi"
)

func (a *API) listSettings(c call) error {
	list, err := a.Control.List(c.r.Context())
	return answer(c, list, err)
}

func (a *API) getSetting(c call) error {
	setting, err := a.Control.Get(c.r.Context(), c.r.PathValue("key"))
	return answer(c, setting, err)
}

func (a *API) updateSetting(c call) error {
	body, raw, err := webapi.Body[control.Change](c.r)
	if err != nil {
		return err
	}
	return a.once(c, uuid.Nil, raw, func(claim *idempotency.Claim) error {
		setting, approval, err := a.Control.Update(c.r.Context(), c.client, c.session, claim, c.r.PathValue("key"), body)
		if err != nil {
			return a.denied(c, err)
		}
		if approval != nil {
			httpserver.WriteJSON(c.w, http.StatusAccepted, approval)
			return nil
		}
		return answer(c, setting, nil)
	})
}
