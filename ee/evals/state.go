package evals

import (
	"sync"
	"sync/atomic"
)

// state is everything the module keeps on one gateway between requests:
// its caches, the runtime of the live evaluators and of the judge
// guardrails, and what this process already reported. The host holds it
// (module.st); nothing outside the module reads it.
type state struct {
	// healthAlerted holds when this replica last raised
	// evaluator_health_changed per "<evaluator>:<state>", so a
	// burst of judge failures counts results once an hour, not per failure.
	healthAlerted sync.Map
	// captureCache holds every team's capture policy for live evaluation.
	captureCache capturePolicyCache
	// evaluatorRuntime is the process's view of the active evaluators and the
	// queue of the runs the span writer matched.
	evaluatorRuntime atomic.Pointer[evaluatorsState]
	// judgeGuards holds the evaluators judge guardrails resolved and their
	// result write slots.
	judgeGuards atomic.Pointer[judgeGuardrailState]
	// finishedRuns are the runs whose experiment_finished this process
	// reported, guarded by finishedMu.
	finishedMu   sync.Mutex
	finishedRuns map[string]bool
	// resultSchema is set once the analytics store's evaluation result
	// tables exist.
	resultSchema atomic.Bool
}
