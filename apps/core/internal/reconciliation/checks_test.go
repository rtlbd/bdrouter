package reconciliation

import (
	"bytes"
	"testing"
	"time"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/ids"
)

func TestFirstIDSeparatesIDsByTime(t *testing.T) {
	now := time.Now()
	id := ids.New()
	if before := firstID(now.Add(-time.Second)); bytes.Compare(before[:], id[:]) >= 0 {
		t.Errorf("%s is not below %s", before, id)
	}
	if after := firstID(now.Add(time.Second)); bytes.Compare(after[:], id[:]) <= 0 {
		t.Errorf("%s is not above %s", after, id)
	}
	if got := firstID(time.UnixMilli(0x0123456789ab)).String(); got != "01234567-89ab-0000-0000-000000000000" {
		t.Error(got)
	}
	if got := firstID(epoch.Add(-time.Hour)).String(); got != "00000000-0000-0000-0000-000000000000" {
		t.Error(got)
	}
}
