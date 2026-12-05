package gateway

import (
	"context"
	"encoding/json"
	"github.com/m7gtw/gateway/internal/config"
	"strings"
	"testing"
)

// TestAuditRetentionAndLegalHoldAPIWithPostgres: global admin only, CSRF,
// contract-tightening rule, confirmation, version CAS, a hold visible in
// the policy view, release with a reason, and both flags.
func TestAuditRetentionAndLegalHoldAPIWithPostgres(t *testing.T) {
	f := newRotationFixture(t)
	base := config.AuditRetentionConfig{Revision: 1, MinimumDays: 365}
	f.server.base.AuditRetention = base
	f.server.base.Features["audit_retention"] = true
	f.server.base.Features["legal_holds"] = true
	f.server.config.Store(f.server.base)
	if err := f.server.RefreshControl(context.Background()); err != nil {
		t.Fatal(err)
	}
	get := func(path string) (int, map[string]any) {
		got := adminProviderRequest(f.server, "GET", "/api/v1/admin"+path, f.cookie, "", "")
		var out map[string]any
		_ = json.Unmarshal(got.Body.Bytes(), &out)
		return got.Code, out
	}
	code, view := get("/audit-retention")
	if code != 200 || view["source"] != "yaml" {
		t.Fatalf("GET %d %v", code, view)
	}
	put := func(p config.AuditRetentionPolicy, version int64, confirm bool, csrf string) int {
		raw, _ := json.Marshal(map[string]any{"version": version, "base_fingerprint": base.Fingerprint(), "policy": p, "confirm_delete_expired_audit": confirm})
		return adminProviderRequest(f.server, "PUT", "/api/v1/admin/audit-retention", f.cookie, csrf, string(raw)).Code
	}
	good := config.AuditRetentionPolicy{RetainDays: 400, MinimumDays: 400}
	if put(good, 0, true, "") != 403 {
		t.Fatal("CSRF missing accepted")
	}
	if put(good, 0, false, f.csrf) != 400 {
		t.Fatal("confirmation bypassed")
	}
	if put(config.AuditRetentionPolicy{RetainDays: 100, MinimumDays: 100}, 0, true, f.csrf) != 400 {
		t.Fatal("floor below the YAML contract accepted")
	}
	if put(config.AuditRetentionPolicy{RetainDays: 30}, 0, true, f.csrf) != 400 {
		t.Fatal("period under the floor accepted")
	}
	if c := put(good, 0, true, f.csrf); c != 204 {
		t.Fatal("PUT", c)
	}
	if put(good, 0, true, f.csrf) != 409 {
		t.Fatal("stale version accepted")
	}
	for _, role := range []string{"viewer", "operator", "user", "team_viewer", "team_admin"} {
		var teams []string
		if role == "user" || strings.HasPrefix(role, "team_") {
			teams = []string{"platform"}
		}
		u := entitlementConsoleUser(t, f, role, teams)
		for _, path := range []string{"/audit-retention", "/audit-retention/preview", "/legal-holds"} {
			if got := adminProviderRequest(f.server, "GET", "/api/v1/admin"+path, u.Cookie, "", ""); got.Code != 403 {
				t.Fatalf("%s read %s: %d", role, path, got.Code)
			}
		}
	}
	if got := adminProviderRequest(f.server, "POST", "/api/v1/admin/legal-holds", f.cookie, f.csrf, `{"reason":""}`); got.Code != 400 {
		t.Fatal("hold without reason", got.Code)
	}
	got := adminProviderRequest(f.server, "POST", "/api/v1/admin/legal-holds", f.cookie, f.csrf, `{"reason":"Regulator request","reference":"REG-7"}`)
	var hold map[string]any
	_ = json.Unmarshal(got.Body.Bytes(), &hold)
	id, _ := hold["id"].(string)
	if got.Code != 201 || !strings.HasPrefix(id, "lh_") {
		t.Fatalf("place %d %s", got.Code, got.Body.String())
	}
	if code, view = get("/audit-retention"); code != 200 || view["active_legal_holds"] != float64(1) {
		t.Fatalf("hold not visible %v", view)
	}
	if code, preview := get("/audit-retention/preview"); code != 200 || preview["blocked"] != true {
		t.Fatalf("preview %d %v", code, preview)
	}
	if got := adminProviderRequest(f.server, "POST", "/api/v1/admin/legal-holds/"+id+"/release", f.cookie, f.csrf, `{}`); got.Code != 400 {
		t.Fatal("release without reason", got.Code)
	}
	if got := adminProviderRequest(f.server, "POST", "/api/v1/admin/legal-holds/"+id+"/release", f.cookie, f.csrf, `{"reason":"Closed"}`); got.Code != 204 {
		t.Fatal("release", got.Code, got.Body.String())
	}
	if got := adminProviderRequest(f.server, "POST", "/api/v1/admin/legal-holds/"+id+"/release", f.cookie, f.csrf, `{"reason":"Closed"}`); got.Code != 404 {
		t.Fatal("double release", got.Code)
	}
	if code, list := get("/legal-holds"); code != 200 || list["active"] != float64(0) {
		t.Fatalf("list %v", list)
	}
	raw, _ := json.Marshal(map[string]any{"version": 1, "base_fingerprint": base.Fingerprint()})
	if got := adminProviderRequest(f.server, "DELETE", "/api/v1/admin/audit-retention", f.cookie, f.csrf, string(raw)); got.Code != 204 {
		t.Fatal("revert", got.Code, got.Body.String())
	}
	editLiveConfig(f.server, func(cfg *liveConfig) { cfg.Features["legal_holds"] = false })
	if code, _ := get("/legal-holds"); code != 404 {
		t.Fatal("legal_holds flag off ignored")
	}
	editLiveConfig(f.server, func(cfg *liveConfig) { cfg.Features["audit_retention"] = false })
	if code, _ := get("/audit-retention"); code != 404 {
		t.Fatal("audit_retention flag off ignored")
	}
}
