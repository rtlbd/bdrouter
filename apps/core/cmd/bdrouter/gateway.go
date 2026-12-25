package main

import (
	"errors"

	"github.com/rtlbd/bdrouter/apps/core/internal/aigateway"
	"github.com/rtlbd/bdrouter/apps/core/internal/aigateway/bifrost"
	"github.com/rtlbd/bdrouter/apps/core/internal/gatewaywatch"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
)

// This file is the only place outside the port that may import an adapter.

// newGateway returns the AI data plane, or an error when its settings cannot work.
func newGateway(cfg config.Gateway) (aigateway.Gateway, error) { return bifrost.New(cfg) }

// platformGateway is the gateway as the background jobs see it: its records, and the calls that Core
// makes for itself.
type platformGateway interface {
	gatewaywatch.Gateway
	aigateway.EvidenceReader
}

// newPlatformGateway returns the gateway for the worker, which alone may read the records.
func newPlatformGateway(calls config.Gateway, records config.GatewayEvidence) (platformGateway, error) {
	client, clientErr := bifrost.New(calls)
	evidence, evidenceErr := bifrost.NewEvidence(records)
	if err := errors.Join(clientErr, evidenceErr); err != nil {
		return nil, err
	}
	return struct {
		*bifrost.Client
		*bifrost.Evidence
	}{client, evidence}, nil
}

// gatewayVersion is the release that BDRouter expects.
func gatewayVersion() string { return bifrost.Version }
