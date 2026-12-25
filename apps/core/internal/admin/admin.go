// Package admin is the HTTP layer of the Admin API (api/openapi/admin.yaml). It reads requests,
// finds the staff session, checks the permission, and writes answers.
package admin

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"net/url"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/rtlbd/bdrouter/apps/core/internal/approvals"
	"github.com/rtlbd/bdrouter/apps/core/internal/audit"
	"github.com/rtlbd/bdrouter/apps/core/internal/backoffice"
	"github.com/rtlbd/bdrouter/apps/core/internal/control"
	"github.com/rtlbd/bdrouter/apps/core/internal/idempotency"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/httpserver"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/problem"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/webapi"
	"github.com/rtlbd/bdrouter/apps/core/internal/pricebook"
	"github.com/rtlbd/bdrouter/apps/core/internal/securityevents"
	"github.com/rtlbd/bdrouter/apps/core/internal/staff"
)

// SessionCookie is the name of the session cookie of staff.
const SessionCookie = "__Host-bdrouter_staff_session"

// Recorder stores a refused permission.
type Recorder interface {
	Record(ctx context.Context, e securityevents.Event)
}

// Deps are what the API works with.
type Deps struct {
	Pool           *pgxpool.Pool // for what has no service
	Staff          *staff.Service
	Approvals      *approvals.Service
	Backoffice     *backoffice.Service // the data of customers, and the catalog
	Prices         *pricebook.Service
	Control        *control.Service
	GatewayVersion string // that BDRouter expects
	Idempotency    *idempotency.Store
	Events         Recorder
	Sessions       config.Sessions
	Console        *url.URL
	TrustedProxies []netip.Prefix
	Log            *slog.Logger
}

// API serves the Admin API.
type API struct {
	Deps
	sessions *webapi.Sessions[staff.Session]
}

// New returns the API.
func New(d Deps) (*API, error) { return newAPI(d, d.Staff.FindSession) }

func newAPI(d Deps, find func(context.Context, string) (staff.Session, bool, error)) (*API, error) {
	sessions, err := webapi.NewSessions(webapi.SessionOptions[staff.Session]{
		Cookie: SessionCookie, SameSite: http.SameSiteStrictMode, Keys: d.Sessions, Console: d.Console, Find: find, Log: d.Log,
	})
	if err != nil {
		return nil, err
	}
	return &API{Deps: d, sessions: sessions}, nil
}

// call is a request that has passed the checks of its endpoint.
type call struct {
	w       http.ResponseWriter
	r       *http.Request
	client  webapi.Client
	session staff.Session // the zero value with webapi.None
}

// endpoint is a line of the route table. A test compares the table with the contract.
type endpoint struct {
	pattern    string
	need       webapi.Need
	permission staff.Permission // set with webapi.Full
	serve      func(call) error
}

func (a *API) endpoints() []endpoint {
	return []endpoint{
		{"POST /admin/v1/auth/login", webapi.None, "", a.login},
		{"POST /admin/v1/auth/mfa", webapi.Pending, "", a.completeLogin},
		{"POST /admin/v1/auth/logout", webapi.Any, "", a.logout},
		{"POST /admin/v1/auth/mfa/totp/enroll", webapi.Pending, "", a.enrollTOTP},
		{"POST /admin/v1/auth/mfa/totp/verify", webapi.Pending, "", a.verifyTOTP},
		{"POST /admin/v1/auth/mfa/recovery-codes", webapi.Full, staff.Self, a.createRecoveryCodes},
		{"POST /admin/v1/auth/password/change", webapi.Full, staff.Self, a.changePassword},
		{"GET /admin/v1/auth/sessions", webapi.Full, staff.Self, a.listSessions},
		{"DELETE /admin/v1/auth/sessions/{id}", webapi.Full, staff.Self, a.revokeSession},
		{"GET /admin/v1/me", webapi.Full, staff.Self, a.me},
		{"GET /admin/v1/staff", webapi.Full, staff.ManageStaff, a.listStaff},
		{"POST /admin/v1/staff", webapi.Full, staff.ManageStaff, a.createStaff},
		{"GET /admin/v1/staff/{id}", webapi.Full, staff.ManageStaff, a.getStaff},
		{"PATCH /admin/v1/staff/{id}", webapi.Full, staff.ManageStaff, a.updateStaff},
		{"GET /admin/v1/providers", webapi.Full, staff.ViewCatalog, a.listProviders},
		{"POST /admin/v1/providers", webapi.Full, staff.EditCatalog, a.createProvider},
		{"GET /admin/v1/providers/{id}", webapi.Full, staff.ViewCatalog, a.getProvider},
		{"PATCH /admin/v1/providers/{id}", webapi.Full, staff.EditCatalog, a.updateProvider},
		{"GET /admin/v1/provider-models", webapi.Full, staff.ViewCatalog, a.listProviderModels},
		{"POST /admin/v1/provider-models", webapi.Full, staff.EditCatalog, a.createProviderModel},
		{"GET /admin/v1/provider-models/{id}", webapi.Full, staff.ViewCatalog, a.getProviderModel},
		{"PATCH /admin/v1/provider-models/{id}", webapi.Full, staff.EditCatalog, a.updateProviderModel},
		{"GET /admin/v1/models", webapi.Full, staff.ViewCatalog, a.listModels},
		{"POST /admin/v1/models", webapi.Full, staff.EditCatalog, a.createModel},
		{"GET /admin/v1/models/{id}", webapi.Full, staff.ViewCatalog, a.getModel},
		{"PATCH /admin/v1/models/{id}", webapi.Full, staff.EditCatalog, a.updateModel},
		{"GET /admin/v1/routes", webapi.Full, staff.ViewCatalog, a.listRoutes},
		{"POST /admin/v1/routes", webapi.Full, staff.EditCatalog, a.createRoute},
		{"GET /admin/v1/routes/{id}", webapi.Full, staff.ViewCatalog, a.getRoute},
		{"PATCH /admin/v1/routes/{id}", webapi.Full, staff.EditCatalog, a.updateRoute},
		{"POST /admin/v1/routes/{id}/probe", webapi.Full, staff.ProbeRoutes, a.probeRoute},
		{"GET /admin/v1/provider-prices", webapi.Full, staff.ViewPrices, a.listProviderPrices},
		{"POST /admin/v1/provider-prices", webapi.Full, staff.RequestPrices, a.requestProviderPrice},
		{"POST /admin/v1/provider-prices/{id}/withdraw", webapi.Full, staff.ApprovePrices, a.withdrawProviderPrice},
		{"GET /admin/v1/model-prices", webapi.Full, staff.ViewPrices, a.listModelPrices},
		{"POST /admin/v1/model-prices", webapi.Full, staff.RequestPrices, a.requestModelPrice},
		{"POST /admin/v1/model-prices/{id}/withdraw", webapi.Full, staff.ApprovePrices, a.withdrawModelPrice},
		{"GET /admin/v1/fx-rates", webapi.Full, staff.ViewPrices, a.listFXRates},
		{"POST /admin/v1/fx-rates", webapi.Full, staff.RequestPrices, a.requestFXRate},
		{"POST /admin/v1/fx-rates/{id}/withdraw", webapi.Full, staff.ApprovePrices, a.withdrawFXRate},
		{"GET /admin/v1/orgs", webapi.Full, staff.ViewOrgs, a.listOrganizations},
		{"GET /admin/v1/orgs/{org_id}", webapi.Full, staff.ViewOrgs, a.getOrganization},
		{"PUT /admin/v1/orgs/{org_id}/status", webapi.Full, staff.SuspendOrgs, a.setOrganizationStatus},
		{"GET /admin/v1/orgs/{org_id}/limits", webapi.Full, staff.ViewOrgs, a.getLimits},
		{"PUT /admin/v1/orgs/{org_id}/limits", webapi.Full, staff.RequestOrgLimits, a.requestLimits},
		{"GET /admin/v1/users", webapi.Full, staff.ViewUsers, a.listUsers},
		{"GET /admin/v1/users/{id}", webapi.Full, staff.ViewUsers, a.getUser},
		{"PUT /admin/v1/users/{id}/status", webapi.Full, staff.DisableUsers, a.setUserStatus},
		{"GET /admin/v1/wallets", webapi.Full, staff.ViewWallets, a.listWallets},
		{"GET /admin/v1/wallets/{wallet_id}", webapi.Full, staff.ViewWallets, a.getWallet},
		{"GET /admin/v1/wallets/{wallet_id}/ledger", webapi.Full, staff.ViewWallets, a.listLedger},
		{"GET /admin/v1/approvals", webapi.Full, staff.ViewApprovals, a.listApprovals},
		{"GET /admin/v1/approvals/{id}", webapi.Full, staff.ViewApprovals, a.getApproval},
		{"POST /admin/v1/approvals/{id}/approve", webapi.Full, staff.DecideApprovals, a.approve},
		{"POST /admin/v1/approvals/{id}/reject", webapi.Full, staff.DecideApprovals, a.reject},
		{"POST /admin/v1/approvals/{id}/cancel", webapi.Full, staff.WithdrawApprovals, a.cancel},
		{"GET /admin/v1/requests", webapi.Full, staff.ViewInferenceRequest, a.listRequests},
		{"GET /admin/v1/requests/{id}", webapi.Full, staff.ViewInferenceRequest, a.getRequest},
		{"GET /admin/v1/audit-logs", webapi.Full, staff.ViewAuditLog, a.listAuditLogs},
		{"GET /admin/v1/system-settings", webapi.Full, staff.ViewSettings, a.listSettings},
		{"GET /admin/v1/system-settings/{key}", webapi.Full, staff.ViewSettings, a.getSetting},
		{"PUT /admin/v1/system-settings/{key}", webapi.Full, staff.EditSettings, a.updateSetting},
		{"GET /admin/v1/gateway/health", webapi.Full, staff.ViewGateway, a.getGatewayHealth},
	}
}

// readTimeout bounds the work for a GET: a working default. Some searches read a whole table, and a
// few of them at the same time would keep every connection of the pool from the other requests.
var readTimeout = 15 * time.Second // changed by a test

// run runs the handler of a request that has passed the checks.
func (e endpoint) run(c call) error {
	if c.r.Method != http.MethodGet && c.r.Method != http.MethodHead {
		return e.serve(c)
	}
	ctx, cancel := context.WithTimeout(c.r.Context(), readTimeout)
	defer cancel()
	c.r = c.r.WithContext(ctx)
	err := e.serve(c)
	if err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("%s took longer than %s: %w", e.pattern, readTimeout, problem.Unavailable(time.Second))
	}
	return err
}

// Routes returns the endpoints for the server.
func (a *API) Routes() []httpserver.Route { return a.routes(a.endpoints()) }

func (a *API) routes(table []endpoint) []httpserver.Route {
	routes := []httpserver.Route{}
	for _, e := range table {
		routes = append(routes, httpserver.Route{Pattern: e.pattern, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			a.sessions.Handler(e.need, func(w http.ResponseWriter, r *http.Request, s staff.Session) error {
				c := call{w: w, r: r, client: webapi.ClientOf(r, a.TrustedProxies), session: s}
				if e.need == webapi.Full && !s.User.Role.May(e.permission) {
					a.Events.Record(r.Context(), securityevents.Event{
						Kind: securityevents.PermissionDenied, ActorType: securityevents.Staff, ActorID: &s.User.ID, IP: c.client.IP,
						Detail: map[string]any{"operation": e.pattern, "permission": string(e.permission), "role": string(s.User.Role)},
					})
					return problem.Forbidden
				}
				return e.run(c)
			}).ServeHTTP(w, r)
		})})
	}
	return routes
}

// once runs an operation that takes an Idempotency-Key. The operation completes the claim in its
// transaction. A repetition gets the stored answer, or the error that Begin returns.
func (a *API) once(c call, orgID uuid.UUID, body []byte, run func(*idempotency.Claim) error) error {
	key, err := webapi.IdempotencyKey(c.r)
	if err != nil {
		return err
	}
	scope := idempotency.Scope{Principal: "staff:" + c.session.User.ID.String(), OrgID: orgID, Operation: c.r.Method + " " + c.r.URL.Path}
	return idempotency.Run(c.r.Context(), a.Idempotency, a.Log, c.w, scope, key, body, run)
}

// answer sends a value with status 200.
func answer(c call, value any, err error) error {
	if err != nil {
		return err
	}
	httpserver.WriteJSON(c.w, http.StatusOK, value)
	return nil
}

func (a *API) listAuditLogs(c call) error {
	q := webapi.ReadQuery(c.r)
	page, filter := q.Page(), audit.Filter{
		ActorType: q.One("actor_type", "user", "staff", "system"), ActorID: q.ID("actor_id"), OrgID: q.ID("org_id"),
		Action: q.Text("action", 100), TargetType: q.Text("target_type", 100), TargetID: q.Text("target_id", 200),
		From: q.Time("from"), To: q.Time("to"),
	}
	if err := q.Err(); err != nil {
		return err
	}
	list, err := audit.List(c.r.Context(), a.Pool, filter, page)
	return answer(c, list, err)
}
