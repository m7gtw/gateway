package gateway

import (
	"context"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/controlrepo"
	"github.com/m7gtw/gateway/internal/corekit"
	"net/http"
	"net/http/httptest"
	"testing"
)

func namedOIDCClassifiedBuildCatalog(t *testing.T) config.EnterpriseCatalog {
	t.Helper()
	catalog, e := config.ParseEnterpriseCatalog([]byte(`{"version":1,"features":{"oidc_providers":["oidc_providers:manage"],"oidc_provider_management":["oidc_providers:manage"]}}`))
	if e != nil || validateEnterpriseCatalog(catalog) != nil || !catalog.Protects("oidc_providers:manage") {
		t.Fatal("synthetic compiled catalog does not protect the actual named mutation permission", e)
	}
	return catalog
}
func TestNamedOIDCClassifiedPreBodyLicenseGateRefusesHeldControlAndCancellation(t *testing.T) {
	catalog := namedOIDCClassifiedBuildCatalog(t)
	s, _ := adminFixture(t)
	s.base.Storage.DatabaseURLEnv = "TEST_NAMED_LICENSE_CONTROL_DB"
	t.Setenv("TEST_NAMED_LICENSE_CONTROL_DB", "postgres://fixture@127.0.0.1/unused")
	reader := &promptControlReader{controlReaderFixture: controlReaderFixture{snapshot: controlrepo.Snapshot{Version: 1}}}
	s.SetControlRepository(reader)
	before, version := s.config.Load(), s.version.Load()
	s.controlMu.Lock()
	defer s.controlMu.Unlock()
	for _, tc := range []struct{ method, path, pattern string }{{"PUT", "/api/admin/oidc-providers/work", "PUT /api/admin/oidc-providers/{id}"}, {"DELETE", "/api/admin/oidc-providers/work", "DELETE /api/admin/oidc-providers/{id}"}, {"POST", "/api/admin/oidc-providers/adopt-base", "POST /api/admin/oidc-providers/adopt-base"}} {
		// This is the actual pre-body license gate called by requireSession(write).
		// Same-goroutine lock ownership makes a blocking RefreshControl a causal
		// deadlock, not a race against a holder or a timing-based success assertion.
		r := httptest.NewRequest(tc.method, tc.path, nil)
		r.Pattern = tc.pattern
		w := httptest.NewRecorder()
		if s.requireLicenseCatalogWrite(w, r, catalog) || w.Code != http.StatusServiceUnavailable {
			t.Fatal("classified named pre-body gate failed to reject occupied control refresh", tc.pattern, w.Code)
		}
		canceled, cancel := context.WithCancel(t.Context())
		cancel()
		r = r.WithContext(canceled)
		w = httptest.NewRecorder()
		if s.requireLicenseCatalogWrite(w, r, catalog) || w.Code != corekit.StatusClientClosedRequest {
			t.Fatal("cancelled classified named mutation did not preserve client-closed result", tc.pattern, w.Code)
		}
	}
	if reader.calls != 0 || s.config.Load() != before || s.version.Load() != version {
		t.Fatal("failed pre-body admission performed I/O or replaced authority")
	}
}
func TestNamedOIDCClassifiedPreBodyGatePreservesLicenseDenial(t *testing.T) {
	catalog := namedOIDCClassifiedBuildCatalog(t)
	s, _ := adminFixture(t)
	r := httptest.NewRequest("PUT", "/api/admin/oidc-providers/work", nil)
	r.Pattern = "PUT /api/admin/oidc-providers/{id}"
	w := httptest.NewRecorder()
	if s.requireLicenseCatalogWrite(w, r, catalog) || w.Code != http.StatusForbidden {
		t.Fatal("bounded refresh dropped the classified license ceiling", w.Code)
	}
	empty, e := config.ParseEnterpriseCatalog([]byte(`{"version":1,"features":{}}`))
	if e != nil {
		t.Fatal(e)
	}
	if !s.requireLicenseCatalogWrite(httptest.NewRecorder(), r, empty) {
		t.Fatal("empty build catalog invented a license ceiling")
	}
	if namedOIDCMutationRoute("PUT /api/admin/providers/{id}") || namedOIDCMutationRoute("GET /api/admin/oidc-providers") {
		t.Fatal("named pre-body exception expanded to unrelated routes")
	}
}
