package management

import (
	"errors"
	"net/http"
	"time"

	"github.com/rtlbd/bdrouter/apps/core/internal/idempotency"
	"github.com/rtlbd/bdrouter/apps/core/internal/identity"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/httpserver"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/problem"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/webapi"
)

func (a *API) register(c call) error {
	body, raw, err := webapi.Body[identity.Registration](c.r)
	if err != nil {
		return err
	}
	// Before the claim, which would store a row for each attempt.
	if err := a.Identity.AdmitRegistration(c.r.Context(), c.client, body.Email); err != nil {
		return err
	}
	return a.once(c, raw, func(claim *idempotency.Claim) error {
		answer, err := a.Identity.Register(c.r.Context(), c.client, claim, body)
		if err != nil {
			return err
		}
		httpserver.WriteJSON(c.w, http.StatusAccepted, answer)
		return nil
	})
}

func (a *API) login(c call) error {
	body, _, err := webapi.Body[identity.Credentials](c.r)
	if err != nil {
		return err
	}
	if device, err := c.r.Cookie(DeviceCookie); err == nil {
		body.Device = device.Value
	}
	token, answer, err := a.Identity.Login(c.r.Context(), c.client, body)
	if err != nil {
		return err
	}
	mark(c, answer.Device)
	a.sessions.Start(c.w, token)
	httpserver.WriteJSON(c.w, http.StatusOK, answer)
	return nil
}

// mark gives the browser the token by which the next login knows it.
func mark(c call, device string) {
	http.SetCookie(c.w, &http.Cookie{
		Name: DeviceCookie, Value: device, Path: "/", MaxAge: int(identity.DeviceLifetime / time.Second),
		Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode,
	})
}

func (a *API) completeLogin(c call) error {
	body, _, err := webapi.Body[identity.SecondFactor](c.r)
	if err != nil {
		return err
	}
	token, user, err := a.Identity.CompleteLogin(c.r.Context(), c.client, c.session, body)
	if err != nil {
		return err
	}
	a.sessions.Start(c.w, token)
	httpserver.WriteJSON(c.w, http.StatusOK, struct {
		User identity.User `json:"user"`
	}{user})
	return nil
}

func (a *API) logout(c call) error {
	if err := a.Identity.Logout(c.r.Context(), c.client, c.session); err != nil {
		return err
	}
	a.sessions.End(c.w)
	webapi.NoContent(c.w)
	return nil
}

func (a *API) verifyEmail(c call) error {
	body, _, err := webapi.Body[struct {
		Token    string `json:"token"`
		Password string `json:"password"`
	}](c.r)
	if err != nil {
		return err
	}
	device, err := a.Identity.VerifyEmail(c.r.Context(), c.client, body.Token, body.Password)
	if err != nil {
		return err
	}
	mark(c, device)
	webapi.NoContent(c.w)
	return nil
}

func (a *API) resendVerification(c call) error {
	body, _, err := webapi.OptionalBody[struct {
		Email *string `json:"email"`
	}](c.r)
	if err != nil {
		return err
	}
	email := ""
	if body.Email != nil {
		email = *body.Email
	} else {
		session, err := a.sessions.Authenticate(c.r, webapi.Any)
		if errors.Is(err, problem.Unauthenticated) {
			return problem.Invalid("email", "Is required without a session.")
		}
		if err != nil {
			return err
		}
		email = session.User.Email
	}
	answer, err := a.Identity.ResendVerification(c.r.Context(), c.client, email)
	if err != nil {
		return err
	}
	httpserver.WriteJSON(c.w, http.StatusAccepted, answer)
	return nil
}

func (a *API) forgotPassword(c call) error {
	body, _, err := webapi.Body[struct {
		Email string `json:"email"`
	}](c.r)
	if err != nil {
		return err
	}
	answer, err := a.Identity.ForgotPassword(c.r.Context(), c.client, body.Email)
	if err != nil {
		return err
	}
	httpserver.WriteJSON(c.w, http.StatusAccepted, answer)
	return nil
}

func (a *API) resetPassword(c call) error {
	body, _, err := webapi.Body[struct {
		Token       string `json:"token"`
		NewPassword string `json:"new_password"`
	}](c.r)
	if err != nil {
		return err
	}
	device, err := a.Identity.ResetPassword(c.r.Context(), c.client, body.Token, body.NewPassword)
	if err != nil {
		return err
	}
	mark(c, device)
	webapi.NoContent(c.w)
	return nil
}

func (a *API) changePassword(c call) error {
	body, _, err := webapi.Body[struct {
		CurrentPassword string `json:"current_password"`
		NewPassword     string `json:"new_password"`
	}](c.r)
	if err != nil {
		return err
	}
	token, err := a.Identity.ChangePassword(c.r.Context(), c.client, c.session, body.CurrentPassword, body.NewPassword)
	return a.renewed(c, token, err)
}

// renewed answers a request that gave the session a new token, or an empty one when the session keeps
// the one it has.
func (a *API) renewed(c call, token string, err error) error {
	if err != nil {
		return err
	}
	if token != "" {
		a.sessions.Start(c.w, token)
	}
	webapi.NoContent(c.w)
	return nil
}

func (a *API) enrollTOTP(c call) error {
	body, raw, err := webapi.Body[struct {
		CurrentPassword string `json:"current_password"`
	}](c.r)
	if err != nil {
		return err
	}
	return a.once(c, raw, func(claim *idempotency.Claim) error {
		answer, err := a.Identity.EnrollTOTP(c.r.Context(), c.client, c.session, claim, body.CurrentPassword)
		if err != nil {
			return err
		}
		httpserver.WriteJSON(c.w, http.StatusOK, answer)
		return nil
	})
}

func (a *API) verifyTOTP(c call) error {
	body, _, err := webapi.Body[struct {
		Code string `json:"code"`
	}](c.r)
	if err != nil {
		return err
	}
	token, err := a.Identity.VerifyTOTP(c.r.Context(), c.client, c.session, body.Code)
	return a.renewed(c, token, err)
}

func (a *API) removeTOTP(c call) error {
	body, _, err := webapi.Body[identity.Reauthentication](c.r)
	if err != nil {
		return err
	}
	token, err := a.Identity.RemoveTOTP(c.r.Context(), c.client, c.session, body)
	return a.renewed(c, token, err)
}

func (a *API) createRecoveryCodes(c call) error {
	body, raw, err := webapi.Body[identity.Reauthentication](c.r)
	if err != nil {
		return err
	}
	return a.once(c, raw, func(claim *idempotency.Claim) error {
		codes, err := a.Identity.CreateRecoveryCodes(c.r.Context(), c.client, c.session, claim, body)
		if err != nil {
			return err
		}
		httpserver.WriteJSON(c.w, http.StatusOK, struct {
			RecoveryCodes []string `json:"recovery_codes"`
		}{codes})
		return nil
	})
}

func (a *API) listSessions(c call) error {
	q := webapi.ReadQuery(c.r)
	page := q.Page()
	if err := q.Err(); err != nil {
		return err
	}
	list, err := a.Identity.ListSessions(c.r.Context(), c.session, page)
	return answer(c, list, err)
}

func (a *API) revokeSession(c call) error {
	id, err := webapi.PathID(c.r, "id")
	if err != nil {
		return err
	}
	if err := a.Identity.RevokeSession(c.r.Context(), c.client, c.session, id); err != nil {
		return err
	}
	if id == c.session.ID {
		a.sessions.End(c.w)
	}
	webapi.NoContent(c.w)
	return nil
}

// answer sends a value with status 200.
func answer(c call, value any, err error) error {
	if err != nil {
		return err
	}
	httpserver.WriteJSON(c.w, http.StatusOK, value)
	return nil
}
