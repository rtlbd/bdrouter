package admin

import (
	"github.com/rtlbd/bdrouter/apps/core/internal/control"
	"github.com/rtlbd/bdrouter/apps/core/internal/gatewaywatch"
)

// gatewayHealth is what the worker found, and the drain mode, which is a setting.
type gatewayHealth struct {
	gatewaywatch.Health
	Drain control.Drain `json:"drain"`
}

func (a *API) getGatewayHealth(c call) error {
	found, err := gatewaywatch.ReadHealth(c.r.Context(), a.Pool, a.GatewayVersion)
	if err != nil {
		return err
	}
	drain, err := control.ReadDrain(c.r.Context(), a.Pool)
	return answer(c, gatewayHealth{found, drain}, err)
}
