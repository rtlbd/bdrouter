package control

import (
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/rtlbd/bdrouter/apps/core/internal/approvals"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/problem"
)

// The number is in the runbook: whoever changes one of its parts sees it here.
func TestQuietAfter(t *testing.T) {
	if quietAfter != 15*time.Second {
		t.Errorf("got %s", quietAfter)
	}
}

func TestAHigherLimitNeedsASecondPerson(t *testing.T) {
	if err := Kinds(nil)[approvals.SettingChange].Alone(t.Context(), pgx.Tx(nil), approvals.Approval{}); !errors.Is(err, problem.GuardRail) {
		t.Errorf("got %v", err)
	}
}
