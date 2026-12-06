package routeexperiments

import (
	"testing"

	"github.com/m7gtw/gateway/internal/gatewaytest"

	// gatewaytest captures the host from a route of a linked module that
	// it wraps; this module's routes are not among them, so one that is
	// is linked for gatewaytest.Host.
	_ "github.com/m7gtw/gateway/ee/customroles"
)

// The tests in the *_gateway_test.go files drive a whole gateway on
// PostgreSQL (internal/gatewaytest) and call one step of this module on it.

// TestMain migrates the template database before the first test and drops
// it after the last (gatewaytest.Main).
func TestMain(m *testing.M) { gatewaytest.Main(m) }
