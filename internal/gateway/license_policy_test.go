package gateway

import (
	"github.com/m7gtw/gateway/internal/config"
	"net/http/httptest"
	"testing"
)

func TestEnterpriseCatalogReferencesRealMutationActions(t *testing.T) {
	c, err := config.ParseEnterpriseCatalog([]byte(`{"version":1,"features":{"prompt_management":["prompts:manage"]}}`))
	if err != nil || validateEnterpriseCatalog(c) != nil {
		t.Fatal("real action rejected", err)
	}
	c, err = config.ParseEnterpriseCatalog([]byte(`{"version":1,"features":{"prompt_management":["does_not_exist:manage"]}}`))
	if err != nil {
		t.Fatal(err)
	}
	if validateEnterpriseCatalog(c) == nil {
		t.Fatal("nonexistent action accepted")
	}
}

func TestClassifiedLicenseFlagOffDeniesCreationButPreservesRecovery(t *testing.T) {
	s, _ := adminFixture(t)
	s.base.Features["enterprise_license"] = false
	catalog, err := config.ParseEnterpriseCatalog([]byte(`{"version":1,"features":{"identity_management":["keys:manage","users:manage","teams:manage"]}}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		method, path, pattern string
		allowed               bool
	}{
		{"POST", "/api/admin/keys", "POST /api/admin/keys", false},
		{"POST", "/api/admin/users", "POST /api/admin/users", false},
		{"PUT", "/api/admin/teams/team", "PUT /api/admin/teams/{id}", false},
		{"POST", "/api/admin/keys/key/revoke", "POST /api/admin/keys/{id}/revoke", true},
		{"DELETE", "/api/admin/users/user", "DELETE /api/admin/users/{id}", true},
		{"DELETE", "/api/admin/teams/team", "DELETE /api/admin/teams/{id}", true},
		{"PUT", "/api/admin/license", "PUT /api/admin/license", true},
	} {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		req.Pattern = tc.pattern
		rec := httptest.NewRecorder()
		allowed := s.requireLicenseCatalogWrite(rec, req, catalog)
		if allowed != tc.allowed || (!allowed && rec.Code != 403) {
			t.Fatalf("unexpected classified action: %s %d", tc.pattern, rec.Code)
		}
	}
	empty, err := config.ParseEnterpriseCatalog([]byte(`{"version":1,"features":{}}`))
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("POST", "/api/admin/keys", nil)
	req.Pattern = "POST /api/admin/keys"
	if !s.requireLicenseCatalogWrite(httptest.NewRecorder(), req, empty) {
		t.Fatal("empty vendor catalog chose cutoff")
	}
}
