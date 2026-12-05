package gateway

import (
	"context"
	"maps"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/gatewaytest"
	"github.com/m7gtw/gateway/internal/store"
)

// The fixtures that build a gateway live in internal/gatewaytest, shared
// with the tests of the Enterprise modules. These are the same fixtures
// under the names this package's tests call them by, built with New.

// liveConfig names the configuration in the one-line edits of tests, where
// a local variable may shadow the config package.
type liveConfig = config.Config

// editLiveConfig applies a test's configuration change to the base and to the
// snapshot handlers read. a managed key write refreshes control
// and publishes a new snapshot, so a pointer loaded before it is stale.
//
// It never writes into a configuration a goroutine may be reading (the span
// writer, a scheduled worker, a request in flight): like the gateway's own
// reloads it changes copies and publishes them under controlMu, the live
// one through the same publication a control refresh uses. The base is
// replaced by a changed copy too, so a refresh rebuilt from it keeps the
// test's change.
func editLiveConfig(s *Server, change func(*config.Config)) {
	s.controlMu.Lock()
	defer s.controlMu.Unlock()
	live := s.config.Load()
	next := testConfigCopy(live)
	change(next)
	base := next
	if live != s.base {
		base = testConfigCopy(s.base)
		change(base)
	}
	s.setBase(base)
	if err := s.publishProviderNetworkSnapshot(next); err != nil {
		// A test may set a provider network the transport bundle refuses
		// (an invalid passthrough policy it then expects requests to
		// refuse): the configuration is still published, atomically, and
		// the previous bundle stays, as a failed reload leaves it.
		s.config.Store(next)
	}
}

// testConfigCopy is a copy of c a test may change while the gateway reads
// c: the deep copy the gateway's own edits use, or, for a configuration a
// test made on purpose that does not survive that copy (an invalid
// passthrough policy whose refusal it then tests), a copy whose maps and
// lists a test edits are its own.
func testConfigCopy(c *config.Config) *config.Config {
	if out, err := cloneConfig(c); err == nil {
		return out
	}
	out := *c
	out.Features = maps.Clone(c.Features)
	out.Keys = slices.Clone(c.Keys)
	out.Models = slices.Clone(c.Models)
	out.Providers = slices.Clone(c.Providers)
	out.TeamPolicies = slices.Clone(c.TeamPolicies)
	out.Guardrails = slices.Clone(c.Guardrails)
	return &out
}

func fixture(t *testing.T, urls ...string) *Server { return gatewaytest.Fixture(t, New, urls...) }

func adminFixture(t *testing.T) (*Server, string) { return gatewaytest.AdminFixture(t, New) }

func ownershipFixture(t *testing.T, upstream string) (*Server, *store.Store, string) {
	return gatewaytest.OwnershipFixture(t, New, upstream)
}

func oidcGateway(t *testing.T, f *gatewaytest.FakeOIDC) *Server {
	return gatewaytest.OIDCGateway(t, New, f)
}

func oidcLogoutFixture(t *testing.T) (*Server, *gatewaytest.FakeOIDC, *store.Store, string, string) {
	return gatewaytest.OIDCLogoutFixture(t, New)
}

type samlFixture = gatewaytest.SAMLFixture[*Server]

func newSAMLFixture(t *testing.T, mutate ...func(*config.Config)) samlFixture {
	return gatewaytest.NewSAMLFixture(t, New, mutate...)
}

// samlLogoutFixture adds this package's Single Logout steps to the shared
// fixture.
type samlLogoutFixture struct {
	*gatewaytest.SAMLLogoutFixture[*Server]
}

func newSAMLLogoutFixture(t *testing.T, flags ...string) *samlLogoutFixture {
	return &samlLogoutFixture{gatewaytest.NewSAMLLogoutFixture(t, New, flags...)}
}

const testToken = gatewaytest.TestToken

type loginBodyRecorder = gatewaytest.LoginBodyRecorder

func adminProviderRequest(s *Server, method, path, cookie, csrf, body string) *httptest.ResponseRecorder {
	return gatewaytest.AdminRequest(s, method, path, cookie, csrf, body)
}

func namedConsoleUser(t *testing.T, s *Server, admin, csrf, role string, teams ...string) (string, string) {
	return gatewaytest.NamedConsoleUser(t, s, admin, csrf, role, teams...)
}

func isolatedPostgresStore(t testing.TB) (*store.Store, string) {
	return gatewaytest.IsolatedPostgresStore(t)
}

func openTestStore(ctx context.Context, databaseURL string) (*store.Store, error) {
	return gatewaytest.OpenTestStore(ctx, databaseURL)
}

// evalsHost and topicsHost are the hosts the evaluation and Topics modules
// run on in s: what a test reads of the gateway's traces, leases and
// engines, it reads as those modules do.
func evalsHost(s *Server) eehooks.EvalsHost { return serverHost{s} }

func topicsHost(s *Server) eehooks.TopicsHost { return serverHost{s} }
