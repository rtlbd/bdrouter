package problem

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/httpserver"
)

func TestWrite(t *testing.T) {
	locked := &pgconn.PgError{Code: "55P03", Message: "canceling statement due to lock timeout"}
	gone, leave := context.WithCancel(t.Context())
	leave()
	for name, c := range map[string]struct {
		err    error
		ctx    context.Context
		status int
		code   string
		retry  string
		logged string // a part of the line, or empty for no line
	}{
		"a lock that nobody gave back": {fmt.Errorf("lock a route: %w", locked), t.Context(), 503, "service_unavailable", "1", "lock a route"},
		"the same, inside a refusal":   {fmt.Errorf("%w: %w", Conflict, locked), t.Context(), 409, "conflict", "", ""},
		"another refusal of the database": {fmt.Errorf("store: %w", &pgconn.PgError{Code: "23514", Message: "a check"}), t.Context(),
			500, "internal_error", "", "a check"},
		"a fault":                      {errors.New("a fault"), t.Context(), 500, "internal_error", "", "a fault"},
		"a fault, and the caller left": {errors.New("a fault"), gone, 500, "internal_error", "", ""},
		"a lock, and the caller left":  {locked, gone, 503, "service_unavailable", "1", "55P03"},
		"a refusal":                    {NotFound, t.Context(), 404, "not_found", "", ""},
		"something away for a while":   {fmt.Errorf("the log: %w", Unavailable(1500*time.Millisecond)), t.Context(), 503, "service_unavailable", "2", "the log"},
	} {
		var log strings.Builder
		w := httptest.NewRecorder()
		Write(w, httptest.NewRequestWithContext(c.ctx, http.MethodPost, "/", nil), slog.New(slog.NewTextHandler(&log, nil)), c.err)
		if w.Code != c.status || !strings.Contains(w.Body.String(), `"code":"`+c.code+`"`) || w.Header().Get("Retry-After") != c.retry {
			t.Errorf("%s: %d %v %s", name, w.Code, w.Header(), w.Body)
		}
		if strings.Contains(w.Body.String(), "lock timeout") || !strings.Contains(log.String(), c.logged) || c.logged == "" && log.Len() > 0 {
			t.Errorf("%s: answered %s, logged %q", name, w.Body, log.String())
		}
	}
}

func TestUnmet(t *testing.T) {
	words := []string{"route_not_probed", "cap_not_verified"}
	err := Unmet(words)
	if err.Status != http.StatusConflict || err.Code != "activation_rule_not_met" || !slices.Equal(err.Details.Unmet, words) {
		t.Errorf("Unmet is %+v", err)
	}
	if !errors.Is(err, Unmet(nil)) || errors.Is(err, Conflict) {
		t.Error("the refusal has to be equal by its code, and only by it")
	}
	if Unmet(nil).Details.Unmet != nil {
		t.Error("the conditions of one refusal are in the next one")
	}

	w := httptest.NewRecorder()
	httpserver.WriteProblemDetails(w, httptest.NewRequest(http.MethodPatch, "/", nil),
		httpserver.APIError{Status: err.Status, Code: err.Code, Message: err.Title}, err.Details)
	if body := w.Body.String(); !strings.Contains(body, `"unmet":["route_not_probed","cap_not_verified"]`) {
		t.Errorf("the answer is %s", body)
	}
}
