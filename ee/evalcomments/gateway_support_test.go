package evalcomments

import (
	"testing"

	"github.com/m7gtw/gateway/internal/gatewaytest"
)

// The tests in the *_gateway_test.go files drive a whole gateway on
// PostgreSQL (internal/gatewaytest); the evaluation module, linked by
// mentions_test.go, mounts this module's routes.

// TestMain migrates the template database before the first test and drops
// it after the last (gatewaytest.Main).
func TestMain(m *testing.M) { gatewaytest.Main(m) }
