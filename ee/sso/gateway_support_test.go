package sso

import (
	"context"
	"log/slog"
	"testing"

	// A user SCIM linked keeps its federated session through that module's
	// hook (TestSCIMLinkedUserKeepsFederatedSessionPostgres).
	_ "github.com/m7gtw/gateway/ee/scim"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/gateway"
	"github.com/m7gtw/gateway/internal/gatewaytest"
	"github.com/m7gtw/gateway/internal/store"
)

// The tests in the *_gateway_test.go files drive a whole gateway (a
// database, the control refresh, the session cookie's keyring, replicas)
// and, in the middle of that, reach into this module: to hold its admission
// state, to forge or open a sealed flow, or to call a step with an
// authority the test supplies. They build that gateway with the fixtures
// the gateway's own tests use (internal/gatewaytest), under the names
// below.

// TestMain migrates the template database before the first test and drops
// it after the last (gatewaytest.Main).
func TestMain(m *testing.M) { gatewaytest.Main(m) }

// newGateway is gateway.New through the fixtures' builder, which keeps the
// host the gateway hands this module (moduleOf).
func newGateway(t testing.TB, c *config.Config, log *slog.Logger) *gateway.Server {
	return gatewaytest.Build(t, gateway.New, c, log)
}

// moduleOf is single sign-on on a running gateway.
func moduleOf(s *gateway.Server) *module {
	return &module{h: gatewaytest.Host(s).(eehooks.SSOHost)}
}

// editConfig changes the running configuration of s in place. Only between
// the requests of a gateway that runs no worker: nothing else reads the
// configuration then.
func editConfig(s *gateway.Server, change func(*config.Config)) { change(gatewaytest.Running(s)) }

type samlFixture = gatewaytest.SAMLFixture[*gateway.Server]

type loginBodyRecorder = gatewaytest.LoginBodyRecorder

func fixture(t *testing.T, urls ...string) *gateway.Server {
	return gatewaytest.Fixture(t, gateway.New, urls...)
}

func adminFixture(t *testing.T) (*gateway.Server, string) {
	return gatewaytest.AdminFixture(t, gateway.New)
}

func ownershipFixture(t *testing.T, upstream string) (*gateway.Server, *store.Store, string) {
	return gatewaytest.OwnershipFixture(t, gateway.New, upstream)
}

func gatewayOIDC(t *testing.T, f *gatewaytest.FakeOIDC) *gateway.Server {
	return gatewaytest.OIDCGateway(t, gateway.New, f)
}

func oidcLogoutFixture(t *testing.T) (*gateway.Server, *gatewaytest.FakeOIDC, *store.Store, string, string) {
	return gatewaytest.OIDCLogoutFixture(t, gateway.New)
}

func newSAMLFixture(t *testing.T, mutate ...func(*config.Config)) samlFixture {
	return gatewaytest.NewSAMLFixture(t, gateway.New, mutate...)
}

func newSAMLLogoutFixture(t *testing.T, flags ...string) *gatewaytest.SAMLLogoutFixture[*gateway.Server] {
	return gatewaytest.NewSAMLLogoutFixture(t, gateway.New, flags...)
}

func isolatedPostgresStore(t testing.TB) (*store.Store, string) {
	return gatewaytest.IsolatedPostgresStore(t)
}

func openTestStore(ctx context.Context, databaseURL string) (*store.Store, error) {
	return gatewaytest.OpenTestStore(ctx, databaseURL)
}
