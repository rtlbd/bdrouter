package admin

import (
	"context"
	"encoding/json"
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
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/webapi"
	"github.com/rtlbd/bdrouter/apps/core/internal/securityevents"
	"github.com/rtlbd/bdrouter/apps/core/internal/staff"
)

func TestTheRoutesAreThoseOfTheContract(t *testing.T) {
	documented, err := openapi.Operations("admin")
	if err != nil {
		t.Fatal(err)
	}
	want, got := []string{}, []string{}
	for _, o := range documented {
		want = append(want, o.String()+" "+o.Session+" "+o.Permission)
	}
	for _, e := range (&API{}).endpoints() {
		got = append(got, e.pattern+" "+string(e.need)+" "+string(e.permission))
	}
	slices.Sort(want)
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

type events struct{ stored []securityevents.Event }

func (e *events) Record(_ context.Context, event securityevents.Event) {
	e.stored = append(e.stored, event)
}

// Every role on every endpoint, and every other session: a refusal comes from the router, before
// any handler. The handlers are replaced, so that the test needs no database.
func TestTheMatrixIsEnforcedCellByCell(t *testing.T) {
	console, _ := url.Parse("https://staff.example")
	recorder := &events{}
	api, err := newAPI(Deps{
		Events: recorder, Console: console, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Sessions: config.Sessions{CSRFKey: config.NewSecret("dev-only-csrf-key")},
	}, func(_ context.Context, token string) (staff.Session, bool, error) {
		role, pending := strings.CutPrefix(token, "pending-")
		return staff.Session{User: staff.User{ID: ids.New(), Role: staff.Role(role)}}, !pending, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	matrix, err := openapi.Permissions()
	if err != nil {
		t.Fatal(err)
	}
	reached := false
	table := api.endpoints()
	for i := range table {
		table[i].serve = func(call) error { reached = true; return nil }
	}
	mux := http.NewServeMux()
	for _, route := range api.routes(table) {
		mux.Handle(route.Pattern, route.Handler)
	}

	roles := []string{"owner", "finance", "support", "catalog", "readonly"}
	for _, e := range table {
		method, path, _ := strings.Cut(e.pattern, " ")
		for _, name := range []string{"{org_id}", "{wallet_id}", "{id}", "{key}"} {
			path = strings.ReplaceAll(path, name, uuid.Nil.String())
		}
		ask := func(token string) string {
			r := httptest.NewRequest(method, path, nil)
			if token != "" {
				r.AddCookie(&http.Cookie{Name: SessionCookie, Value: token})
				shown := httptest.NewRecorder()
				api.sessions.ShowCSRF(shown, token)
				r.Header.Set(webapi.CSRFHeader, shown.Header().Get(webapi.CSRFHeader))
			}
			reached, recorder.stored = false, nil
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, r)
			if reached {
				return "allowed"
			}
			var answer struct{ Code string }
			_ = json.Unmarshal(w.Body.Bytes(), &answer)
			return answer.Code
		}

		want := map[webapi.Need]string{webapi.None: "allowed"}[e.need]
		if want == "" {
			want = "unauthenticated"
		}
		if got := ask(""); got != want {
			t.Errorf("%s without a session: %s, want %s", e.pattern, got, want)
		}
		if want = "allowed"; e.need == webapi.Full {
			want = "mfa_required"
		}
		if got := ask("pending-owner"); got != want {
			t.Errorf("%s with a pending session: %s, want %s", e.pattern, got, want)
		}
		if e.need != webapi.Full {
			continue
		}
		for _, role := range append(roles, "unknown") {
			want := "forbidden"
			if role != "unknown" && e.permission == staff.Self || slices.Contains(matrix[string(e.permission)], role) {
				want = "allowed"
			}
			if got := ask(role); got != want {
				t.Errorf("%s as %s: %s, want %s", e.pattern, role, got, want)
			}
			if (want == "forbidden") != (len(recorder.stored) == 1) {
				t.Errorf("%s as %s: %d security events", e.pattern, role, len(recorder.stored))
			}
		}
	}
}
