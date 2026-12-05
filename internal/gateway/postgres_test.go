package gateway

import (
	"testing"

	"github.com/m7gtw/gateway/internal/gatewaytest"
)

// TestMain migrates the package's template database before the first test
// and drops it after the last (gatewaytest.Main).
func TestMain(m *testing.M) { gatewaytest.Main(m) }
