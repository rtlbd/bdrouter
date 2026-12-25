// Package management is the HTTP layer of the Management API (api/openapi/management.yaml). It
// reads requests, finds the session and the organization, and writes answers. What a request does
// is decided by the packages identity and apikeys.
package management

import (
	"context"
	"log/slog"
	"net/http"
	"net/netip"
	"net/url"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/rtlbd/bdrouter/apps/core/internal/apikeys"
	"github.com/rtlbd/bdrouter/apps/core/internal/idempotency"
	"github.com/rtlbd/bdrouter/apps/core/internal/identity"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/httpserver"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/problem"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/webapi"
	"github.com/rtlbd/bdrouter/apps/core/internal/ratelimit"
)

// SessionCookie is the name of the session cookie of customers.
const SessionCookie = "__Host-bdrouter_session"

// DeviceCookie is the name of the cookie of a browser whose user knew the password. It opens
// nothing and stays after a logout: see identity.Credentials.
const DeviceCookie = "__Host-bdrouter_device"

// Deps are what the API works with.
type Deps struct {
	Pool           *pgxpool.Pool // for the public catalog
	Identity       *identity.Service
	Keys           *apikeys.Service
	Idempotency    *idempotency.Store
	Sessions       config.Sessions
	Console        *url.URL
	TrustedProxies []netip.Prefix
	Log            *slog.Logger
}

// API serves the Management API.
type API struct {
	Deps
	sessions *webapi.Sessions[identity.Session]
	changes  *ratelimit.Changes
	member   func(ctx context.Context, userID, orgID uuid.UUID) error
	catalog  publicCatalog
}

// changesPerMinute is how many changes one user makes in a minute in each process: a working default, far
// above what a person does.
const changesPerMinute = 60

// New returns the API.
func New(d Deps) (*API, error) { return newAPI(d, d.Identity.FindSession, d.Identity.Member) }

// newAPI takes the two questions that the router asks, so that a test can answer them.
func newAPI(d Deps, find func(context.Context, string) (identity.Session, bool, error),
	member func(ctx context.Context, userID, orgID uuid.UUID) error) (*API, error) {
	sessions, err := webapi.NewSessions(webapi.SessionOptions[identity.Session]{
		Cookie: SessionCookie, SameSite: http.SameSiteLaxMode, Keys: d.Sessions, Console: d.Console,
		Find: find, Log: d.Log,
	})
	if err != nil {
		return nil, err
	}
	return &API{Deps: d, sessions: sessions, changes: ratelimit.NewChanges(changesPerMinute), member: member, catalog: newPublicCatalog(d)}, nil
}

// call is a request that has passed the checks of its endpoint.
type call struct {
	w       http.ResponseWriter
	r       *http.Request
	client  webapi.Client
	session identity.Session // the zero value with webapi.None and webapi.Optional
	orgID   uuid.UUID        // an organization of the user; uuid.Nil when the path has none
}

// endpoint is a line of the route table. A test compares the table with the contract.
type endpoint struct {
	pattern   string
	need      webapi.Need
	orgScoped bool
	serve     func(call) error
}

func (a *API) endpoints() []endpoint {
	const orgs, keys = "/api/v1/orgs/{org_id}", "/api/v1/orgs/{org_id}/api-keys"
	return []endpoint{
		{"POST /api/v1/auth/register", webapi.None, false, a.register},
		{"POST /api/v1/auth/login", webapi.None, false, a.login},
		{"POST /api/v1/auth/login/mfa", webapi.Pending, false, a.completeLogin},
		{"POST /api/v1/auth/logout", webapi.Any, false, a.logout},
		{"POST /api/v1/auth/verify-email", webapi.None, false, a.verifyEmail},
		{"POST /api/v1/auth/verify-email/resend", webapi.Optional, false, a.resendVerification},
		{"POST /api/v1/auth/password/forgot", webapi.None, false, a.forgotPassword},
		{"POST /api/v1/auth/password/reset", webapi.None, false, a.resetPassword},
		{"POST /api/v1/auth/password/change", webapi.Full, false, a.changePassword},
		{"POST /api/v1/auth/mfa/totp/enroll", webapi.Full, false, a.enrollTOTP},
		{"POST /api/v1/auth/mfa/totp/verify", webapi.Full, false, a.verifyTOTP},
		{"DELETE /api/v1/auth/mfa/totp", webapi.Full, false, a.removeTOTP},
		{"POST /api/v1/auth/mfa/recovery-codes", webapi.Full, false, a.createRecoveryCodes},
		{"GET /api/v1/auth/sessions", webapi.Full, false, a.listSessions},
		{"DELETE /api/v1/auth/sessions/{id}", webapi.Full, false, a.revokeSession},
		{"GET /api/v1/me", webapi.Full, false, a.me},
		{"GET /api/v1/orgs", webapi.Full, false, a.listOrganizations},
		{"GET " + orgs, webapi.Full, true, a.getOrganization},
		{"PATCH " + orgs, webapi.Full, true, a.updateOrganization},
		{"GET " + orgs + "/notification-settings", webapi.Full, true, a.getNotificationSettings},
		{"PATCH " + orgs + "/notification-settings", webapi.Full, true, a.updateNotificationSettings},
		{"GET " + keys, webapi.Full, true, a.listKeys},
		{"POST " + keys, webapi.Full, true, a.createKey},
		{"GET " + keys + "/{key_id}", webapi.Full, true, a.getKey},
		{"PATCH " + keys + "/{key_id}", webapi.Full, true, a.updateKey},
		{"DELETE " + keys + "/{key_id}", webapi.Full, true, a.revokeKey},
		{"POST " + keys + "/{key_id}/rotate", webapi.Full, true, a.rotateKey},
		{"GET /api/v1/catalog/models", webapi.None, false, a.listCatalogModels},
		{"GET /api/v1/catalog/models/{slug...}", webapi.None, false, a.getCatalogModel}, // a slug can have a slash
		{"GET /api/v1/catalog/providers", webapi.None, false, a.listCatalogProviders},
	}
}

// Routes returns the endpoints for the server.
func (a *API) Routes() []httpserver.Route {
	routes := []httpserver.Route{}
	for _, e := range a.endpoints() {
		routes = append(routes, httpserver.Route{Pattern: e.pattern, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			a.sessions.Handler(e.need, func(w http.ResponseWriter, r *http.Request, s identity.Session) error {
				c := call{w: w, r: r, client: webapi.ClientOf(r, a.TrustedProxies), session: s}
				if limited(e, r.Method) {
					if wait := a.changes.Take(s.User.ID); wait > 0 {
						return problem.Throttled(wait)
					}
				}
				if e.orgScoped {
					id, err := webapi.PathID(r, "org_id")
					if err != nil {
						return err
					}
					if err := a.member(r.Context(), s.User.ID, id); err != nil {
						return err
					}
					c.orgID = id
				}
				return e.serve(c)
			}).ServeHTTP(w, r)
		})})
	}
	return routes
}

// limited reports whether an endpoint counts for changesPerMinute. DELETE does not: whoever has stolen a
// session must not keep the owner from revoking it, or an API key. Each of those ends something that a
// limited endpoint made.
func limited(e endpoint, method string) bool {
	return e.need == webapi.Full && (method == http.MethodPost || method == http.MethodPatch)
}

// once runs an operation that takes an Idempotency-Key. The operation completes the claim in its
// transaction. A repetition gets the stored answer, or the error that Begin returns.
func (a *API) once(c call, body []byte, run func(*idempotency.Claim) error) error {
	key, err := webapi.IdempotencyKey(c.r)
	if err != nil {
		return err
	}
	principal := "anonymous"
	if c.session.User.ID != uuid.Nil {
		principal = "user:" + c.session.User.ID.String()
	}
	scope := idempotency.Scope{Principal: principal, OrgID: c.orgID, Operation: c.r.Method + " " + c.r.URL.Path}
	return idempotency.Run(c.r.Context(), a.Idempotency, a.Log, c.w, scope, key, body, run)
}
