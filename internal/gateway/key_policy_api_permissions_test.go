package gateway

import (
	"net/http/httptest"
	"testing"
)

// Global policy inspection must not grant the operator access to keys or key
// writes. Scoped roles are separately denied by keyPolicyReady's role guard.
func TestKeyPolicyGlobalReadUsesNarrowConfigurationPermission(t *testing.T) {
	get := httptest.NewRequest("GET", "/api/v1/admin/security/key-policy", nil)
	get.Pattern = "GET /api/admin/security/key-policy"
	if controlRoutePermissions[get.Pattern] != "config:read" {
		t.Fatal("key policy read reused identity permission")
	}
	for _, role := range []string{"admin", "viewer", "operator"} {
		if !consoleRouteAllowed(role, get) {
			t.Fatal("global reader denied", role)
		}
	}
	if consolePermissions("operator")["keys:read"] || consolePermissions("operator")["keys:manage"] {
		t.Fatal("policy inspection broadened operator key access")
	}
	for _, method := range []string{"PUT", "DELETE"} {
		r := httptest.NewRequest(method, "/api/v1/admin/security/key-policy", nil)
		r.Pattern = method + " /api/admin/security/key-policy"
		if consoleRouteAllowed("operator", r) || consoleRouteAllowed("viewer", r) {
			t.Fatal("global reader obtained policy mutation")
		}
	}
}
