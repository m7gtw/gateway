package evaluationmetrics

import (
	"testing"

	"github.com/m7gtw/gateway/internal/gatewaytest"

	// gatewaytest reads a gateway's host through the host a module's route
	// is handed; this module has no route, so the custom roles' is linked.
	_ "github.com/m7gtw/gateway/ee/customroles"
)

// The tests in the *_gateway_test.go files drive a whole gateway on
// PostgreSQL (internal/gatewaytest).

// TestMain migrates the template database before the first test and drops
// it after the last (gatewaytest.Main).
func TestMain(m *testing.M) { gatewaytest.Main(m) }
