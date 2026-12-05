package topicsapi

import (
	"context"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/gateway"
	"github.com/m7gtw/gateway/internal/gatewaytest"
	"github.com/m7gtw/gateway/internal/store"
)

// The tests in the *_gateway_test.go files drive a whole gateway on
// PostgreSQL and call one step of this module on it. They build
// that gateway with the fixtures the gateway's own tests use
// (internal/gatewaytest), under the names below.

// TestMain migrates the template database before the first test and drops
// it after the last (gatewaytest.Main).
func TestMain(m *testing.M) { gatewaytest.Main(m) }

// moduleOf is Topics on a running gateway.
func moduleOf(s *gateway.Server) *module {
	return &module{gatewaytest.Host(s).(eehooks.TopicsHost)}
}

// editConfig changes the running configuration of s in place. Only between
// the requests of a gateway that runs no worker: nothing else reads the
// configuration then.
func editConfig(s *gateway.Server, change func(*config.Config)) { change(gatewaytest.Running(s)) }

func ownershipFixture(t *testing.T, upstream string) (*gateway.Server, *store.Store, string) {
	return gatewaytest.OwnershipFixture(t, gateway.New, upstream)
}

func adminRequest(s *gateway.Server, method, path, cookie, csrf, body string) *httptest.ResponseRecorder {
	return gatewaytest.AdminRequest(s, method, path, cookie, csrf, body)
}

// fixtureSQL is a connection to the database of the test's ownership
// fixture, for the rows a test plants and the counts it reads.
func fixtureSQL(t *testing.T) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(context.Background(), os.Getenv("TEST_OWNERSHIP_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close(context.Background()) })
	return conn
}
