package gateway

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// TestAuditChainAPIWithPostgres: the flag gates both routes, only a global
// administrator reads or verifies, verification needs CSRF, the worker seals
// what the API wrote, and a tampered row turns the stored indicator red.
func TestAuditChainAPIWithPostgres(t *testing.T) {
	f := newRotationFixture(t)
	if got := adminProviderRequest(f.server, "GET", "/api/v1/admin/audit-chain", f.cookie, "", ""); got.Code != 404 {
		t.Fatal("flag off served", got.Code)
	}
	f.server.base.Features["audit_tamper_evidence"] = true
	f.server.config.Store(f.server.base)
	if err := f.server.RefreshControl(context.Background()); err != nil {
		t.Fatal(err)
	}
	status := func() map[string]any {
		got := adminProviderRequest(f.server, "GET", "/api/v1/admin/audit-chain", f.cookie, "", "")
		var out map[string]any
		if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &out) != nil {
			t.Fatalf("GET %d %s", got.Code, got.Body.String())
		}
		return out
	}
	verify := func() map[string]any {
		got := adminProviderRequest(f.server, "POST", "/api/v1/admin/audit-chain/verify", f.cookie, f.csrf, "")
		var out map[string]any
		if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &out) != nil {
			t.Fatalf("verify %d %s", got.Code, got.Body.String())
		}
		return out
	}
	if st := status(); st["started"] != false {
		t.Fatalf("before the sealer %v", st)
	}
	if got := adminProviderRequest(f.server, "POST", "/api/v1/admin/audit-chain/verify", f.cookie, "", ""); got.Code != 403 {
		t.Fatal("verify without CSRF", got.Code)
	}
	for _, role := range []string{"viewer", "operator", "team_admin"} {
		var teams []string
		if strings.HasPrefix(role, "team_") {
			teams = []string{"platform"}
		}
		u := entitlementConsoleUser(t, f, role, teams)
		if got := adminProviderRequest(f.server, "GET", "/api/v1/admin/audit-chain", u.Cookie, "", ""); got.Code != 403 {
			t.Fatalf("%s read %d", role, got.Code)
		}
		if got := adminProviderRequest(f.server, "POST", "/api/v1/admin/audit-chain/verify", u.Cookie, u.CSRF, ""); got.Code != 403 {
			t.Fatalf("%s verify %d", role, got.Code)
		}
	}
	// The fixture's own setup wrote audit rows; the worker seals them.
	f.server.runEnterpriseJobs(context.Background())
	st := status()
	if st["started"] != true || st["head_seq"].(float64) < 1 || st["unsealed"] != float64(0) {
		t.Fatalf("after sealing %v", st)
	}
	report := verify()
	if report["status"] != "ok" || report["verified_rows"] != st["head_seq"] || report["head_hash"] != st["head_hash"] {
		t.Fatalf("verify %v", report)
	}
	if st = status(); st["last_verify_status"] != "ok" {
		t.Fatalf("stored result %v", st)
	}
	body := `{"expect":{"seq":` + strconv.FormatFloat(st["head_seq"].(float64), 'f', 0, 64) + `,"hash":"` + st["head_hash"].(string) + `"}}`
	got := adminProviderRequest(f.server, "POST", "/api/v1/admin/audit-chain/verify", f.cookie, f.csrf, body)
	if got.Code != 200 || !strings.Contains(got.Body.String(), `"result":"match"`) {
		t.Fatalf("expect %d %s", got.Code, got.Body.String())
	}
	if got := adminProviderRequest(f.server, "POST", "/api/v1/admin/audit-chain/verify", f.cookie, f.csrf, `{"expect":{"seq":1,"hash":"XYZ"}}`); got.Code != 400 {
		t.Fatal("malformed expect", got.Code)
	}
	conn, err := pgx.Connect(context.Background(), f.url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	if _, err := conn.Exec(context.Background(), `UPDATE gateway_identity_audit SET actor='rewritten' WHERE chain_seq=1; UPDATE gateway_control_audit SET actor='rewritten' WHERE chain_seq=1`); err != nil {
		t.Fatal(err)
	}
	report = verify()
	failure, _ := report["failure"].(map[string]any)
	if report["status"] != "tampered" || failure["kind"] != "altered" || failure["seq"] != float64(1) {
		t.Fatalf("tampered %v", report)
	}
	if st = status(); st["last_verify_status"] != "tampered" {
		t.Fatalf("indicator %v", st)
	}
	editLiveConfig(f.server, func(cfg *liveConfig) { cfg.Features["audit_tamper_evidence"] = false })
	if got := adminProviderRequest(f.server, "POST", "/api/v1/admin/audit-chain/verify", f.cookie, f.csrf, ""); got.Code != 404 {
		t.Fatal("flag off verified", got.Code)
	}
}
