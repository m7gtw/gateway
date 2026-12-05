package gateway

import (
	"context"
	"strconv"
	"sync"
)

// Agent simulation (agent_simulation) is ee/agentsimulation:
// the scenarios, the simulated user and the conversation; the run executor
// is ee/evals. The core keeps what it reads itself when it values a call:
// the spend of a simulation run's calls in this process.

// simulationSpend is what a simulation run's conversations have cost in
// this process, from each call's valued cost: the request log is written
// after an answer completes, so the ledger alone lags the calls in flight.
type simulationSpend struct {
	mu  sync.Mutex
	usd float64
}

type simulationSpendKey struct{}

func withSimulationSpend(ctx context.Context, sp *simulationSpend) context.Context {
	return context.WithValue(ctx, simulationSpendKey{}, sp)
}

func simulationSpendOf(ctx context.Context) *simulationSpend {
	sp, _ := ctx.Value(simulationSpendKey{}).(*simulationSpend)
	return sp
}

// spent is what the conversations' calls have cost so far.
func (sp *simulationSpend) spent() float64 {
	if sp == nil {
		return 0
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	return sp.usd
}

// add counts one call's valued cost (X-Gateway-Cost-USD of an internal
// answer; absent when the cost is unknown).
func (sp *simulationSpend) add(amount string) {
	if sp == nil || amount == "" {
		return
	}
	if v, err := strconv.ParseFloat(amount, 64); err == nil && v > 0 {
		sp.mu.Lock()
		sp.usd += v
		sp.mu.Unlock()
	}
}
