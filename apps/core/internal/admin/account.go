package admin

import (
	"net/http"

	"github.com/google/uuid"

	"github.com/rtlbd/bdrouter/apps/core/internal/idempotency"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/httpserver"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/webapi"
	"github.com/rtlbd/bdrouter/apps/core/internal/staff"
)

func (a *API) login(c call) error {
	body, _, err := webapi.Body[staff.Credentials](c.r)
	if err != nil {
		return err
	}
	token, result, err := a.Staff.Login(c.r.Context(), c.client, body)
	if err != nil {
		return err
	}
	a.sessions.Start(c.w, token)
	return answer(c, result, nil)
}

func (a *API) completeLogin(c call) error {
	body, _, err := webapi.Body[staff.SecondFactor](c.r)
	if err != nil {
		return err
	}
	token, user, err := a.Staff.CompleteLogin(c.r.Context(), c.client, c.session, body)
	if err != nil {
		return err
	}
	a.sessions.Start(c.w, token)
	return answer(c, user, nil)
}

func (a *API) logout(c call) error {
	if err := a.Staff.Logout(c.r.Context(), c.client, c.session); err != nil {
		return err
	}
	a.sessions.End(c.w)
	webapi.NoContent(c.w)
	return nil
}

func (a *API) enrollTOTP(c call) error {
	return a.once(c, uuid.Nil, nil, func(claim *idempotency.Claim) error {
		enrollment, err := a.Staff.EnrollTOTP(c.r.Context(), c.client, c.session, claim)
		return answer(c, enrollment, err)
	})
}

func (a *API) verifyTOTP(c call) error {
	body, _, err := webapi.Body[struct {
		Code string `json:"code"`
	}](c.r)
	if err != nil {
		return err
	}
	token, user, err := a.Staff.VerifyTOTP(c.r.Context(), c.client, c.session, body.Code)
	if err != nil {
		return err
	}
	a.sessions.Start(c.w, token)
	return answer(c, user, nil)
}

func (a *API) createRecoveryCodes(c call) error {
	body, raw, err := webapi.Body[staff.Reauthentication](c.r)
	if err != nil {
		return err
	}
	return a.once(c, uuid.Nil, raw, func(claim *idempotency.Claim) error {
		codes, err := a.Staff.CreateRecoveryCodes(c.r.Context(), c.client, c.session, claim, body)
		return answer(c, struct {
			RecoveryCodes []string `json:"recovery_codes"`
		}{codes}, err)
	})
}

func (a *API) changePassword(c call) error {
	body, _, err := webapi.Body[struct {
		CurrentPassword string `json:"current_password"`
		NewPassword     string `json:"new_password"`
	}](c.r)
	if err != nil {
		return err
	}
	token, err := a.Staff.ChangePassword(c.r.Context(), c.client, c.session, body.CurrentPassword, body.NewPassword)
	if err != nil {
		return err
	}
	a.sessions.Start(c.w, token)
	webapi.NoContent(c.w)
	return nil
}

func (a *API) listSessions(c call) error {
	q := webapi.ReadQuery(c.r)
	page := q.Page()
	if err := q.Err(); err != nil {
		return err
	}
	list, err := a.Staff.ListSessions(c.r.Context(), c.session, page)
	return answer(c, list, err)
}

func (a *API) revokeSession(c call) error {
	id, err := webapi.PathID(c.r, "id")
	if err != nil {
		return err
	}
	if err := a.Staff.RevokeSession(c.r.Context(), c.client, c.session, id); err != nil {
		return err
	}
	if id == c.session.ID {
		a.sessions.End(c.w)
	}
	webapi.NoContent(c.w)
	return nil
}

func (a *API) me(c call) error {
	// The console asks for the profile after it was loaded anew, and needs the CSRF token then.
	a.sessions.ShowCSRF(c.w, a.sessions.Token(c.r))
	return answer(c, c.session.Me(), nil)
}

func (a *API) listStaff(c call) error {
	q := webapi.ReadQuery(c.r)
	page, filter := q.Page(), staff.Filter{
		Role: q.One("role", "owner", "finance", "support", "catalog", "readonly"), Status: q.One("status", "active", "disabled"),
	}
	if err := q.Err(); err != nil {
		return err
	}
	list, err := a.Staff.List(c.r.Context(), filter, page)
	return answer(c, list, err)
}

func (a *API) createStaff(c call) error {
	body, raw, err := webapi.Body[staff.NewUser](c.r)
	if err != nil {
		return err
	}
	return a.once(c, uuid.Nil, raw, func(claim *idempotency.Claim) error {
		created, err := a.Staff.Create(c.r.Context(), c.client, c.session, claim, body)
		if err != nil {
			return err
		}
		httpserver.WriteJSON(c.w, http.StatusCreated, created)
		return nil
	})
}

func (a *API) getStaff(c call) error {
	id, err := webapi.PathID(c.r, "id")
	if err != nil {
		return err
	}
	user, err := a.Staff.Get(c.r.Context(), id)
	return answer(c, user, err)
}

func (a *API) updateStaff(c call) error {
	id, err := webapi.PathID(c.r, "id")
	if err != nil {
		return err
	}
	body, _, err := webapi.Body[staff.Change](c.r)
	if err != nil {
		return err
	}
	user, err := a.Staff.Update(c.r.Context(), c.client, c.session, id, body)
	return answer(c, user, err)
}
