package main

import (
	"github.com/rtlbd/bdrouter/apps/core/internal/aigateway"
	"github.com/rtlbd/bdrouter/apps/core/internal/aigateway/bifrost"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
)

// This file is the only place outside the port that may import an adapter.

// newGateway returns the AI data plane, or an error when its settings cannot work.
func newGateway(cfg config.Gateway) (aigateway.Gateway, error) { return bifrost.New(cfg) }

// evidence is the gateway as the background jobs see it.
type evidence interface {
	aigateway.EvidenceReader
	aigateway.EvidenceHealthReader
}

// newEvidence returns the records of the gateway, which only the worker may read.
func newEvidence(cfg config.GatewayEvidence) (evidence, error) { return bifrost.NewEvidence(cfg) }
