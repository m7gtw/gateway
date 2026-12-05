package evals

import (
	"encoding/json"
	"testing"

	"github.com/m7gtw/gateway/internal/store"
)

// TestRunSimulationOnlyForGatewayRuns: an API run's metadata is the
// client's, so a "simulation" key there never makes it a simulation.
func TestRunSimulationOnlyForGatewayRuns(t *testing.T) {
	meta := json.RawMessage(`{"simulation":{"user_model":"chat","max_turns":3}}`)
	if runSimulation(store.EvalRun{Origin: "api", Metadata: meta}) != nil {
		t.Fatal("an API run's metadata was read as a simulation")
	}
	if sim := runSimulation(store.EvalRun{Origin: "gateway", Metadata: meta}); sim == nil || sim.MaxTurns != 3 {
		t.Fatalf("gateway run: %+v", sim)
	}
	if runSimulation(store.EvalRun{Metadata: json.RawMessage(`{"simulation":{}}`)}) != nil {
		t.Fatal("a simulation without a user model")
	}
}
