package admin

import (
	"errors"

	"github.com/rtlbd/bdrouter/apps/core/internal/approvals"
	"github.com/rtlbd/bdrouter/apps/core/internal/securityevents"
)

// denied records a permission that the approvals service found missing for the kind of a request.
// The router records those of whole endpoints.
func (a *API) denied(c call, err error) error {
	var missing *approvals.Denied
	if errors.As(err, &missing) {
		a.Events.Record(c.r.Context(), securityevents.Event{
			Kind: securityevents.PermissionDenied, ActorType: securityevents.Staff, ActorID: &c.session.User.ID, IP: c.client.IP,
			Detail: map[string]any{"operation": c.r.Pattern, "permission": string(missing.Permission), "role": string(c.session.User.Role)},
		})
	}
	return err
}
