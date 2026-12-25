package management

import (
	"github.com/rtlbd/bdrouter/apps/core/internal/identity"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/webapi"
)

func (a *API) me(c call) error {
	// The console asks for the profile after it was loaded anew, and needs the CSRF token then.
	a.sessions.ShowCSRF(c.w, a.sessions.Token(c.r))
	me, err := a.Identity.Me(c.r.Context(), c.session)
	return answer(c, me, err)
}

func (a *API) listOrganizations(c call) error {
	q := webapi.ReadQuery(c.r)
	page := q.Page()
	if err := q.Err(); err != nil {
		return err
	}
	list, err := a.Identity.ListOrganizations(c.r.Context(), c.session, page)
	return answer(c, list, err)
}

func (a *API) getOrganization(c call) error {
	org, err := a.Identity.Organization(c.r.Context(), c.orgID)
	return answer(c, org, err)
}

func (a *API) updateOrganization(c call) error {
	body, _, err := webapi.Body[identity.OrganizationChange](c.r)
	if err != nil {
		return err
	}
	org, err := a.Identity.UpdateOrganization(c.r.Context(), c.client, c.session, c.orgID, body)
	return answer(c, org, err)
}

func (a *API) getNotificationSettings(c call) error {
	settings, err := a.Identity.NotificationSettings(c.r.Context(), c.orgID)
	return answer(c, settings, err)
}

func (a *API) updateNotificationSettings(c call) error {
	body, _, err := webapi.Body[identity.NotificationChange](c.r)
	if err != nil {
		return err
	}
	settings, err := a.Identity.UpdateNotificationSettings(c.r.Context(), c.client, c.session, c.orgID, body)
	return answer(c, settings, err)
}
