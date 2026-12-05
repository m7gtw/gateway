package evals

import (
	"testing"

	"github.com/m7gtw/gateway/internal/store"
)

// A run's calls without a ledger row leave its cost partial or unknown,
// never complete.
func TestCompleteRunCost(t *testing.T) {
	known := store.JudgeRunCost{LedgerCost: store.LedgerCost{State: "known", KnownUSD: "0.1", Requests: 2}}
	for name, tc := range map[string]struct {
		in    store.JudgeRunCost
		calls int
		want  string
		reqs  int
	}{
		"all rows":       {known, 2, "known", 2},
		"a row missing":  {known, 3, "partial", 3},
		"no rows":        {store.JudgeRunCost{}, 2, "unknown", 2},
		"unknown rows":   {store.JudgeRunCost{LedgerCost: store.LedgerCost{State: "unknown", Requests: 1, UnvaluedRequests: 1}}, 2, "unknown", 2},
		"a fallback row": {store.JudgeRunCost{LedgerCost: store.LedgerCost{State: "known", Requests: 3}}, 2, "known", 3},
	} {
		got := completeRunCost(tc.in, tc.calls)
		if got.State != tc.want || got.Requests != tc.reqs || got.UnvaluedRequests < got.Requests-tc.in.Requests {
			t.Fatalf("%s: %+v", name, got)
		}
	}
}
