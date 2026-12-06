package promptdelegations

import (
	"testing"

	"github.com/m7gtw/gateway/internal/gatewaytest"
)

// TestMain migrates the template database before the first test and drops
// it after the last (gatewaytest.Main): the *_gateway_test.go files drive a
// whole gateway on PostgreSQL.
func TestMain(m *testing.M) { gatewaytest.Main(m) }
