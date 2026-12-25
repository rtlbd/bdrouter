package main

import (
	"log/slog"
	"maps"
	"slices"
	"testing"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/rtlbd/bdrouter/apps/core/internal/approvals"
	"github.com/rtlbd/bdrouter/apps/core/internal/control"
	"github.com/rtlbd/bdrouter/apps/core/internal/pricebook"
)

// Every kind that is offered, and which of them the only active staff user may approve without a limit.
// A new kind has to be written down here.
func TestKindsWithoutARuleForOnePerson(t *testing.T) {
	log, registry := slog.New(slog.DiscardHandler), prometheus.NewRegistry()
	kinds := approvalKinds(pricebook.NewAlerts(log, registry), control.NewAlerts(log, registry))
	offered := slices.Sorted(maps.Keys(kinds))
	if want := []string{approvals.FXChange, approvals.OrgLimitChange, approvals.PriceChange, approvals.SettingChange}; !slices.Equal(offered, want) {
		t.Errorf("offered: %q, want %q", offered, want)
	}
	without := slices.DeleteFunc(offered, func(name string) bool { return kinds[name].Alone != nil })
	if want := []string{approvals.OrgLimitChange}; !slices.Equal(without, want) {
		t.Errorf("without a rule for one person: %q, want %q", without, want)
	}
}
