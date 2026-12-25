//go:build contract

package contract

import (
	"os"
	"testing"

	"github.com/rtlbd/bdrouter/tests/contract/harness"
)

func TestMain(m *testing.M) { os.Exit(harness.Main(m)) }
