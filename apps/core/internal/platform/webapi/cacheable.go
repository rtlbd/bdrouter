package webapi

import (
	"net/http"
	"time"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/unbuilt"
)

// Cacheable answers with a body that every client may keep for maxAge, or with 304 when the client has it.
func Cacheable(http.ResponseWriter, *http.Request, time.Duration, any) error { return unbuilt.Err }
