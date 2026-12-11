package gateway

import (
	"net/http/httptest"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// With budgets off, pricing a call costs nothing on the request path: no
// connection is hashed, nothing is reserved, and the settlement of a nil
// charge returns at once.
func TestPerCallBudgetsOffAllocateNothing(t *testing.T) {
	s := fixture(t)
	s.config.Load().Features["budget_limits"] = false
	r := httptest.NewRequest("POST", "/a2a/echo", nil)
	w := httptest.NewRecorder()
	agent := &config.Agent{ID: "echo", URL: "https://agents.example/a2a"}
	allocs := testing.AllocsPerRun(100, func() {
		charge, ok := s.reserveCall(w, r, func() quotaCall { return agentQuotaCall(agent) })
		if !ok || charge != nil {
			t.Fatal("a call was reserved with budgets off")
		}
		charge.send()
		charge.answer(200, true)
		s.settleCall(r, charge)
	})
	if allocs != 0 {
		t.Fatalf("pricing a call with budgets off allocates %.0f times", allocs)
	}
}
