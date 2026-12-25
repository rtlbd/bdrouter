package management

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/rtlbd/bdrouter/apps/core/api/openapi"
	"github.com/rtlbd/bdrouter/apps/core/internal/identity"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/problem"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/webapi"
)

// The table says for each endpoint what the contract says: the session that it needs, and whether
// the router has to check the organization.
func TestTheRoutesAreThoseOfTheContract(t *testing.T) {
	documented, err := openapi.Operations("management")
	if err != nil {
		t.Fatal(err)
	}
	want, got := []string{}, []string{}
	line := func(pattern, need string, orgScoped bool) string {
		if orgScoped {
			need += " organization"
		}
		return pattern + " " + need
	}
	for _, o := range documented {
		want = append(want, line(o.String(), o.Session, o.OrgScoped))
	}
	for _, e := range (&API{}).endpoints() {
		got = append(got, line(strings.ReplaceAll(e.pattern, "...}", "}"), string(e.need), e.orgScoped))
	}
	slices.Sort(want)
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func testDeps() Deps {
	console, _ := url.Parse("https://console.example")
	sessions := config.Sessions{Key: config.NewSecret("dev-only-session-key"), CSRFKey: config.NewSecret("dev-only-csrf-key")}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	return Deps{
		Identity: identity.New(identity.Deps{Sessions: sessions, TOTPKeys: config.Keys{Version: 1, Current: config.NewSecret("dev-only-totp-key")}, Log: log}),
		Sessions: sessions, Console: console, Log: log,
	}
}

func muxOf(api *API) *http.ServeMux {
	mux := http.NewServeMux()
	for _, route := range api.Routes() {
		mux.Handle(route.Pattern, route.Handler)
	}
	return mux
}

func request(e endpoint) (method, path string) {
	method, path, _ = strings.Cut(e.pattern, " ")
	for _, name := range []string{"{org_id}", "{key_id}", "{id}", "{slug...}"} {
		path = strings.ReplaceAll(path, name, ids.New().String())
	}
	return method, path
}

func TestNothingWorksWithoutTheSessionThatItNeeds(t *testing.T) {
	api, err := New(testDeps())
	if err != nil {
		t.Fatal(err)
	}
	mux := muxOf(api)
	for _, e := range api.endpoints() {
		method, path := request(e)
		ask := func(site string) int {
			r := httptest.NewRequest(method, path, strings.NewReader("{}"))
			r.Header.Set("Sec-Fetch-Site", site)
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, r)
			return w.Code
		}
		if code := ask("same-origin"); (e.need != webapi.None && e.need != webapi.Optional) != (code == http.StatusUnauthorized) {
			t.Errorf("%s without a session: %d", e.pattern, code)
		}
		if code := ask("cross-site"); method != http.MethodGet && code != http.StatusForbidden {
			t.Errorf("%s from another site: %d", e.pattern, code)
		}
	}
}

// The router asks about the membership with the user of the session, before the handler runs. The
// organization of somebody else looks like one that does not exist.
func TestEveryOrganizationPathChecksTheMembership(t *testing.T) {
	const token = "dev-only-token"
	user := identity.User{ID: ids.New()}
	asked := 0
	api, err := newAPI(testDeps(), func(_ context.Context, got string) (identity.Session, bool, error) {
		if got != token {
			return identity.Session{}, false, problem.Unauthenticated
		}
		return identity.Session{ID: ids.New(), User: user}, true, nil
	}, func(_ context.Context, userID, orgID uuid.UUID) error {
		asked++
		if userID != user.ID || orgID == uuid.Nil {
			t.Errorf("asked about user %s and organization %s", userID, orgID)
		}
		return problem.NotFound
	})
	if err != nil {
		t.Fatal(err)
	}
	mux := muxOf(api)
	shown := httptest.NewRecorder()
	api.sessions.ShowCSRF(shown, token)
	scoped := 0
	for _, e := range api.endpoints() {
		if !e.orgScoped {
			continue
		}
		scoped++
		method, path := request(e)
		r := httptest.NewRequest(method, path, strings.NewReader("{}"))
		r.AddCookie(&http.Cookie{Name: SessionCookie, Value: token})
		r.Header.Set(webapi.CSRFHeader, shown.Header().Get(webapi.CSRFHeader))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), `"code":"not_found"`) {
			t.Errorf("%s: %d %s", e.pattern, w.Code, w.Body)
		}
	}
	if scoped == 0 || asked != scoped {
		t.Errorf("%d questions for %d paths", asked, scoped)
	}
}

// Removing a second factor that does not exist leaves the session as it is. Without the check the
// cookie would become empty, which is a logout.
func TestASessionIsRenewedOnlyWithANewToken(t *testing.T) {
	api, err := New(testDeps())
	if err != nil {
		t.Fatal(err)
	}
	for _, token := range []string{"", "dev-only-token"} {
		w := httptest.NewRecorder()
		if err := api.renewed(call{w: w}, token, nil); err != nil || w.Code != http.StatusNoContent {
			t.Errorf("%d, %v", w.Code, err)
		}
		if cookie, csrf := w.Header().Get("Set-Cookie"), w.Header().Get(webapi.CSRFHeader); (cookie != "") != (token != "") || (csrf != "") != (token != "") {
			t.Errorf("token %q: cookie %q, CSRF token %q", token, cookie, csrf)
		}
	}
}

func TestTheBodyOfAKeyHoldsThePasswordBesideTheChange(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"name": "a", "current_password": "dev-only-p", "code": "123456"}`))
	body, _, err := webapi.Body[keyBody](r)
	if err != nil || body.Name.Value == nil || *body.Name.Value != "a" || body.again != (again{"dev-only-p", "123456"}) {
		t.Errorf("got %+v, %v", body, err)
	}
	r = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"recovery_code": "x"}`))
	if _, _, err := webapi.Body[keyBody](r); err == nil {
		t.Error("a recovery code was accepted")
	}
}
