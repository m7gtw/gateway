package guardrailpolicies

import (
	"net/http"
	"testing"

	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/gatewaytest"
)

// TestMain migrates the template database before the first test and drops
// it after the last (gatewaytest.Main): the *_gateway_test.go files drive a
// whole gateway on PostgreSQL.
func TestMain(m *testing.M) { gatewaytest.Main(m) }

// The fixtures find the host a gateway hands its modules through the first
// route of a kind they know (gatewaytest.Host); this module's route is of
// a kind they do not watch, so the tests link one plain admin route, which
// answers nothing, for gatewaytest.Running to work.
func init() {
	eehooks.AdminRoutes = append(eehooks.AdminRoutes, eehooks.AdminRoute{
		Pattern: "GET /api/admin/guardrailpolicies-test-host",
		Handler: func(eehooks.Host) http.HandlerFunc {
			return func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(404) }
		},
	})
}
