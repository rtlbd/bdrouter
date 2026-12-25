package problem

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/httpserver"
)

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
