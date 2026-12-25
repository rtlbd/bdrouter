// Package unbuilt marks what a later step of Phase 4 builds. It goes away with the last stub, so
// nothing that ships imports it.
package unbuilt

import (
	"net/http"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/problem"
)

// Err is what every stub returns. The Management and Admin APIs answer it with 501.
var Err = &problem.Error{Status: http.StatusNotImplemented, Code: "not_implemented", Title: "This operation is not built yet."}
