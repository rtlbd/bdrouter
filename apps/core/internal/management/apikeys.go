package management

import (
	"net/http"

	"github.com/rtlbd/bdrouter/apps/core/internal/apikeys"
	"github.com/rtlbd/bdrouter/apps/core/internal/idempotency"
	"github.com/rtlbd/bdrouter/apps/core/internal/identity"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/httpserver"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/webapi"
)

func by(c call) apikeys.By {
	return apikeys.By{UserID: c.session.User.ID, Email: c.session.User.Email, Client: c.client}
}

// again is what the operations that issue a key or widen one ask for besides.
type again struct {
	CurrentPassword string `json:"current_password"`
	Code            string `json:"code"`
}

// keyBody is the body of a creation and of an edit.
type keyBody struct {
	apikeys.Change
	again
}

// prove checks the password of the request.
func (a *API) prove(c call, body again) (apikeys.Proof, error) {
	return a.Identity.Reauthenticate(c.r.Context(), c.client, c.session,
		identity.Reauthentication{CurrentPassword: body.CurrentPassword, Code: body.Code})
}

func (a *API) listKeys(c call) error {
	q := webapi.ReadQuery(c.r)
	page, status := q.Page(), q.One("status", "active", "revoked", "expired")
	if err := q.Err(); err != nil {
		return err
	}
	list, err := a.Keys.List(c.r.Context(), c.orgID, status, page)
	return answer(c, list, err)
}

func (a *API) createKey(c call) error {
	body, raw, err := webapi.Body[keyBody](c.r)
	if err != nil {
		return err
	}
	return a.once(c, raw, func(claim *idempotency.Claim) error {
		proof, err := a.prove(c, body.again)
		if err != nil {
			return err
		}
		issued, err := a.Keys.Create(c.r.Context(), by(c), proof, c.orgID, claim, body.Change)
		if err != nil {
			return err
		}
		httpserver.WriteJSON(c.w, http.StatusCreated, issued)
		return nil
	})
}

func (a *API) getKey(c call) error {
	id, err := webapi.PathID(c.r, "key_id")
	if err != nil {
		return err
	}
	key, err := a.Keys.Get(c.r.Context(), c.orgID, id)
	return answer(c, key, err)
}

func (a *API) updateKey(c call) error {
	id, err := webapi.PathID(c.r, "key_id")
	if err != nil {
		return err
	}
	body, _, err := webapi.Body[keyBody](c.r)
	if err != nil {
		return err
	}
	var proof apikeys.Proof // nil without a password, which is enough for a change that widens nothing
	if body.again != (again{}) {
		if proof, err = a.prove(c, body.again); err != nil {
			return err
		}
	}
	key, err := a.Keys.Update(c.r.Context(), by(c), proof, c.orgID, id, body.Change)
	return answer(c, key, err)
}

func (a *API) revokeKey(c call) error {
	id, err := webapi.PathID(c.r, "key_id")
	if err != nil {
		return err
	}
	if err := a.Keys.Revoke(c.r.Context(), by(c), c.orgID, id); err != nil {
		return err
	}
	webapi.NoContent(c.w)
	return nil
}

func (a *API) rotateKey(c call) error {
	id, err := webapi.PathID(c.r, "key_id")
	if err != nil {
		return err
	}
	body, raw, err := webapi.Body[again](c.r)
	if err != nil {
		return err
	}
	return a.once(c, raw, func(claim *idempotency.Claim) error {
		proof, err := a.prove(c, body)
		if err != nil {
			return err
		}
		issued, err := a.Keys.Rotate(c.r.Context(), by(c), proof, c.orgID, id, claim)
		if err != nil {
			return err
		}
		httpserver.WriteJSON(c.w, http.StatusCreated, issued)
		return nil
	})
}
