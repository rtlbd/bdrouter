package harness

import (
	"fmt"
	"slices"
)

// GateTest is one contract test of the gate.
type GateTest struct {
	ID    string
	Group string
	Title string
}

// Gate lists the 25 tests of the Phase 1 gate (roadmap section 4.5), and the two that Phase 4 added for
// the parameters of a chat.
var Gate = []GateTest{
	{"CT-01", "A", "Boot from config.json with PostgreSQL stores and pinned datasheets"},
	{"CT-02", "A", "Inference and the management API refuse a caller without a credential"},
	{"CT-03", "A", "Static virtual key, deny-by-default providers and models"},
	{"CT-21", "A", "config.json is the configuration authority; virtual-key rotation"},
	{"CT-04", "B", "Non-streaming chat: usage, routing information, request id"},
	{"CT-05", "B", "Streaming chat: heartbeat, final usage, [DONE], missing usage"},
	{"CT-18", "B", "Embeddings: usage and error envelope"},
	{"CT-20", "B", "The output cap reaches the upstream unchanged"},
	{"CT-24", "B", "Exactly one provider is attempted"},
	{"CT-06", "C", "Error envelopes and error types"},
	{"CT-09", "C", "Deadline and idle timeout inside Bifrost"},
	{"CT-12", "C", "Retries and key rotation"},
	{"CT-26", "C", "Bifrost's timeouts fire before Core's"},
	{"CT-07", "D", "Log row by attempt id, and when it is readable"},
	{"CT-08", "D", "Client disconnect in mid-stream"},
	{"CT-10", "D", "Duplicate request id"},
	{"CT-19", "D", "Unary disconnect, early stream disconnect, draining"},
	{"CT-25", "D", "Session login, dropped-log counter, bulk log query"},
	{"CT-11", "E", "Header and fallbacks hygiene"},
	{"CT-14", "E", "Passthrough lock-down"},
	{"CT-22", "E", "Log privacy and metadata"},
	{"CT-23", "E", "Response surface"},
	{"CT-28", "E", "Encryption at rest"},
	{"CT-13", "F", "Restart and crash"},
	{"CT-27", "F", "Overload, and /health without PostgreSQL"},
	{"CT-29", "G", "Every shape of a chat request reaches the provider unchanged"},
	{"CT-30", "G", "Tool calls in answers and in streams"},
}

func gateTest(id string) (GateTest, error) {
	i := slices.IndexFunc(Gate, func(g GateTest) bool { return g.ID == id })
	if i < 0 {
		return GateTest{}, fmt.Errorf("%q is not a contract test of the gate", id)
	}
	return Gate[i], nil
}
