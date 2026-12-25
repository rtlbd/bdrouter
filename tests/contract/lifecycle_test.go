//go:build contract && lifecycle

package contract

import (
	"testing"
	"time"

	"github.com/rtlbd/bdrouter/tests/contract/harness"
)

// The tests of this file end badly on purpose, to check by hand that the harness
// cleans up and saves the logs then. They are not part of the gate and need a build
// tag of their own:
//
//	go test -tags contract,lifecycle -count=1 -run LifePanic ./contract/

func TestLifePanic(t *testing.T) {
	harness.New(t, harness.Options{})
	panic("deliberate")
}

// Run it with -timeout 25s.
func TestLifeTimeout(t *testing.T) {
	harness.New(t, harness.Options{})
	time.Sleep(time.Hour)
}

func TestLifeFail(t *testing.T) {
	s := harness.New(t, harness.Options{Patch: []harness.PatchOp{harness.Replace("/client/log_retention_days", 3)}})
	s.Bifrost.Kill(t)
	s.Bifrost.Start(t)
	t.Error("deliberate")
}

func TestLifeShared(t *testing.T) {
	harness.Base(t).Bifrost.Stop(t) // Refused.
}
