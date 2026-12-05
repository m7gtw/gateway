package sso

import (
	"bytes"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/gatewaytest"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/m7gtw/gateway/internal/store"
)

// Failures were logged without their cause, or not at all.
func TestOIDCFailuresLogTheirCause(t *testing.T) {
	f := gatewaytest.NewFakeOIDC(t)
	s := gatewayOIDC(t, f)
	var logs bytes.Buffer
	var mu sync.Mutex
	gatewaytest.SetLogger(s, slog.New(slog.NewJSONHandler(gatewaytest.LockedWriter{Mu: &mu, W: &logs}, nil)))
	// The issuer goes away: discovery fails with a transport error.
	dead := httptest.NewServer(http.NotFoundHandler())
	dead.Close()
	editConfig(s, func(cfg *config.Config) { cfg.Admin.OIDC.IssuerURL = dead.URL })
	w := httptest.NewRecorder()
	// Live SQL assurance authority is a separate, earlier gate;
	// it is supplied explicitly so the discovery failure path is exercised.
	moduleOf(s).oidcStartAuthorized(w, httptest.NewRequest("GET", "http://localhost:8080/api/v1/admin/auth/oidc/start", nil), gatewaytest.Running(s), store.FederatedMFAAuthority{ProviderID: "oidc"})
	mu.Lock()
	out := logs.String()
	mu.Unlock()
	if w.Code != 503 || !strings.Contains(out, `"msg":"oidc_unavailable"`) || !strings.Contains(out, "OIDC discovery unavailable") || !strings.Contains(out, "OIDC transport failed") {
		t.Fatal(w.Code, out)
	}
}
