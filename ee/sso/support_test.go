package sso

import (
	"io"
	"log/slog"
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/gateway"
	"github.com/m7gtw/gateway/internal/gatewaytest"
)

// testServer is the host of these tests: the gateway's own host without a
// running server (request decoding, problem bodies and configuration clones
// are the real ones) around a configuration and a logger the test owns.
// Anything else a test reaches panics, which names the missing piece.
type testServer struct {
	eehooks.SSOHost
	config atomic.Pointer[config.Config]
	base   *config.Config
	log    *slog.Logger
}

func (s *testServer) Running() *config.Config             { return s.config.Load() }
func (s *testServer) Config(*http.Request) *config.Config { return s.config.Load() }
func (s *testServer) Base() *config.Config                { return s.base }
func (s *testServer) Log() *slog.Logger                   { return s.log }
func (s *testServer) host() *testServer {
	if s.SSOHost == nil {
		s.SSOHost = gatewaytest.BareHost(gateway.New).(eehooks.SSOHost)
	}
	return s
}

// ssoOf is single sign-on on s; a nil s is the host without any state.
func ssoOf(s *testServer) *module {
	if s == nil {
		return &module{h: gatewaytest.BareHost(gateway.New).(eehooks.SSOHost)}
	}
	return &module{h: s.host()}
}

// ssoOn is single sign-on on a real gateway without a database: its
// failure writers and its logger are the gateway's own.
func ssoOn(t *testing.T) *module {
	t.Helper()
	return &module{h: gatewaytest.BareHost(gateway.New).(eehooks.SSOHost)}
}

// editLiveConfig publishes a changed copy of the running configuration.
func editLiveConfig(t *testing.T, s *testServer, change func(*config.Config)) {
	t.Helper()
	next, err := s.host().CloneConfig(s.config.Load())
	if err != nil {
		t.Fatal(err)
	}
	change(next)
	s.config.Store(next)
}

// oidcGateway is a host whose console signs in through f.
func oidcGateway(t *testing.T, f *gatewaytest.FakeOIDC) *testServer {
	t.Helper()
	t.Setenv("OIDC_TEST_CLIENT_SECRET", "client-secret-for-test")
	t.Setenv("OIDC_TEST_SESSION_KEY", "32-byte-session-key-for-oidc-test-secret")
	c := &config.Config{Features: map[string]bool{"ui": true, "console_users": true, "oidc_login": true}, Admin: config.Admin{SessionKeyEnv: "OIDC_TEST_SESSION_KEY", AllowInsecureHTTP: true, OIDC: &config.OIDC{Label: "Corporate login", IssuerURL: f.Server.URL, ClientID: "gateway", ClientSecretEnv: "OIDC_TEST_CLIENT_SECRET", RedirectURL: "http://localhost:8080/api/v1/admin/auth/oidc/callback", AllowLoopbackHTTP: true, SubjectUsers: map[string]string{"subject-one": gatewaytest.OIDCTestUser}}}}
	s := &testServer{base: c, log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	s.config.Store(c)
	return s
}

func groupOIDCFixture(t *testing.T) (*testServer, *gatewaytest.FakeOIDC) {
	t.Helper()
	f := gatewaytest.NewFakeOIDC(t)
	s := oidcGateway(t, f)
	c := s.config.Load()
	c.Features["oidc_group_policy"] = true
	c.Admin.OIDC.SessionEpoch = "groups-reviewed-v1"
	c.Admin.OIDC.GroupPolicy = &config.OIDCGroupPolicy{Claim: "groups", Match: "any", RequiredGroups: []string{"engineering", "operators"}}
	return s, f
}
