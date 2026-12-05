package evals

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/store"
)

// runSimulation is the run's simulation, or nil for an ordinary run. An API
// run's metadata is the client's own, never a simulation.
func runSimulation(run store.EvalRun) *eehooks.SimulationConfig {
	if len(run.Metadata) == 0 || run.Origin == "api" {
		return nil
	}
	var meta struct {
		Simulation *eehooks.SimulationConfig `json:"simulation"`
	}
	if json.Unmarshal(run.Metadata, &meta) != nil || meta.Simulation == nil || meta.Simulation.UserModel == "" {
		return nil
	}
	return meta.Simulation
}

// simulationRemote is a simulation's agent under test when it is the team's
// endpoint (remote_experiments, sync mode): each agent turn posts the
// conversation so far as one item and reads the answer as its output.
type simulationRemote struct {
	ep     store.RemoteEndpoint
	secret string
	client *http.Client
}

type simulationRemoteKey struct{}

func withSimulationRemote(ctx context.Context, r *simulationRemote) context.Context {
	return context.WithValue(ctx, simulationRemoteKey{}, r)
}

func simulationRemoteOf(ctx context.Context) *simulationRemote {
	r, _ := ctx.Value(simulationRemoteKey{}).(*simulationRemote)
	return r
}
