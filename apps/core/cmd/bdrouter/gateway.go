package main

import (
	"github.com/rtlbd/bdrouter/apps/core/internal/aigateway"
	"github.com/rtlbd/bdrouter/apps/core/internal/aigateway/bifrost"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
)

// newGateway returns the AI data plane, or an error when its settings cannot work. This
// file is the only place outside the port that may import an adapter.
func newGateway(cfg config.Gateway) (aigateway.Gateway, error) { return bifrost.New(cfg) }
