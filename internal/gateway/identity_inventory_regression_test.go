package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

func inventoryReviewReader(t *testing.T, f rotationFixture, role string, teams ...string) (store.ConsoleUser, string) {
	t.Helper()
	digest := sha256.Sum256([]byte("synthetic inventory review " + role + corekit.RandomHex(8)))
	u, e := f.db.CreateConsoleUser(context.Background(), "Independent inventory reader", role, teams, digest[:], "test", "review-create-reader")
	if e != nil {
		t.Fatal(e)
	}
	cookie := f.server.signSession(fmt.Sprintf("%d.%s.inventory-review-csrf", time.Now().Add(time.Hour).Unix(), u.ID), f.server.config.Load())
	return u, adminCookie + "=" + cookie
}

func assertInventoryReviewScope(t *testing.T, f rotationFixture, cookie, own, foreign string) {
	t.Helper()
	for _, kind := range []string{"keys", "teams"} {
		got := adminGet(f.server, "/api/v1/admin/"+kind+"/page?limit=1", cookie)
		if got.Code != 200 {
			t.Fatalf("%s positive: %d %s", kind, got.Code, got.Body.String())
		}
		var p struct {
			Total     int64             `json:"total"`
			Items     []json.RawMessage `json:"items"`
			Truncated bool              `json:"truncated"`
		}
		if e := json.Unmarshal(got.Body.Bytes(), &p); e != nil {
			t.Fatal(e)
		}
		if p.Total != 1 || len(p.Items) != 1 || p.Truncated || !strings.Contains(got.Body.String(), own) || strings.Contains(got.Body.String(), foreign) {
			t.Fatalf("scoped count/page leaked: %s", got.Body.String())
		}
		if got.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("inventory response cacheable")
		}
		for _, marker := range []string{"secret_sha256", "token_sha256", "credential_id", "generation", "synthetic inventory review"} {
			if strings.Contains(got.Body.String(), marker) {
				t.Fatalf("credential metadata exposed: %s", marker)
			}
		}
		foreignFilter := adminGet(f.server, "/api/v1/admin/"+kind+"/page?team_id="+foreign, cookie)
		if foreignFilter.Code != 403 || strings.Contains(foreignFilter.Body.String(), foreign) {
			t.Fatalf("foreign explicit filter: %d %s", foreignFilter.Code, foreignFilter.Body.String())
		}
		deleted := adminGet(f.server, "/api/v1/admin/"+kind+"/page?status=deleted", cookie)
		if deleted.Code != 403 {
			t.Fatalf("scoped historical inventory granted: %d", deleted.Code)
		}
	}
}

func TestIdentityInventoryReviewIssuedCookieFollowsMembershipRoleAndDisablePostgres(t *testing.T) {
	f := newRotationFixture(t)
	editLiveConfig(f.server, func(cfg *liveConfig) { cfg.Features["identity_inventory"] = true })
	ctx := context.Background()
	other, e := f.db.CreateTeam(ctx, "Independent foreign inventory owner", "review-create-team")
	if e != nil {
		t.Fatal(e)
	}
	f.issue(t, "virtual", "platform")
	f.issue(t, "service_account", other.ID)
	for _, role := range []string{"user", "team_viewer", "team_admin"} {
		t.Run(role, func(t *testing.T) {
			u, cookie := inventoryReviewReader(t, f, role, "platform")
			assertInventoryReviewScope(t, f, cookie, "platform", other.ID)
			if got := adminGet(f.server, "/api/v1/admin/users/page", cookie); got.Code != 403 {
				t.Fatal("scoped role obtained global users", got.Code)
			}
			u, e = f.db.UpdateConsoleUser(ctx, u.ID, u.Name, role, []string{other.ID}, u.Version, "test", "review-move-membership")
			if e != nil {
				t.Fatal(e)
			}
			assertInventoryReviewScope(t, f, cookie, other.ID, "platform")
			u, e = f.db.UpdateConsoleUser(ctx, u.ID, u.Name, "operator", nil, u.Version, "test", "review-remove-inventory-right")
			if e != nil {
				t.Fatal(e)
			}
			for _, kind := range []string{"keys", "teams", "users"} {
				got := adminGet(f.server, "/api/v1/admin/"+kind+"/page", cookie)
				if got.Code != 403 || strings.Contains(got.Body.String(), `"items"`) {
					t.Fatalf("downgrade retained %s inventory: %d %s", kind, got.Code, got.Body.String())
				}
			}
			if e = f.db.DisableConsoleUser(ctx, u.ID, "test", "review-disable"); e != nil {
				t.Fatal(e)
			}
			if got := adminGet(f.server, "/api/v1/admin/keys/page", cookie); got.Code != 401 {
				t.Fatal("disabled cookie still authorized", got.Code)
			}
		})
	}
	u, cookie := inventoryReviewReader(t, f, "user", other.ID)
	if got := adminGet(f.server, "/api/v1/admin/keys/page", cookie); got.Code != 200 {
		t.Fatal("active membership baseline failed")
	}
	if e = f.db.DeleteTeam(ctx, other.ID, "review-delete-last-membership"); e != nil {
		t.Fatal(e)
	}
	for _, kind := range []string{"keys", "teams"} {
		if got := adminGet(f.server, "/api/v1/admin/"+kind+"/page", cookie); got.Code != 401 {
			t.Fatalf("last membership removal retained %s: user=%s status=%d", kind, u.ID, got.Code)
		}
	}
}

func TestIdentityInventoryReviewReadOnlyFlagsAndFailureDoNotLeakPostgres(t *testing.T) {
	f := newRotationFixture(t)
	editLiveConfig(f.server, func(cfg *liveConfig) { cfg.Features["identity_inventory"] = true })
	issued := f.issue(t, "virtual", "platform")
	ctx := context.Background()
	conn, e := pgx.Connect(ctx, f.url)
	if e != nil {
		t.Fatal(e)
	}
	defer conn.Close(ctx)
	var before int64
	if e = conn.QueryRow(ctx, `SELECT count(*) FROM gateway_identity_audit`).Scan(&before); e != nil {
		t.Fatal(e)
	}
	for _, kind := range []string{"keys", "teams", "users"} {
		path := "/api/v1/admin/" + kind + "/page"
		got := adminGet(f.server, path, f.cookie)
		if got.Code != 200 || strings.Contains(got.Body.String(), issued.Secret) {
			t.Fatalf("admin baseline/secret failed: %s %d", kind, got.Code)
		}
		editLiveConfig(f.server, func(cfg *liveConfig) { cfg.Features["identity_inventory"] = false })
		if got := adminGet(f.server, path, f.cookie); got.Code != 404 || strings.Contains(got.Body.String(), `"items"`) {
			t.Fatalf("flag off exposed %s", kind)
		}
		editLiveConfig(f.server, func(cfg *liveConfig) { cfg.Features["identity_inventory"] = true })
		if got := adminGet(f.server, path, ""); got.Code != 401 {
			t.Fatal("anonymous inventory", kind, got.Code)
		}
		for _, query := range []string{"?team_id=platform&team_id=platform", "?status=all&status=deleted", "?offset=10001", "?team_ids=platform", "?limit=1&search=%00"} {
			if got := adminGet(f.server, path+query, f.cookie); got.Code != 400 {
				t.Fatalf("closed query widened inventory %s %s=%d", kind, query, got.Code)
			}
		}
	}
	for _, tc := range []struct{ kind, flag string }{{"keys", "identity_management"}, {"teams", "team_management"}, {"users", "console_users"}} {
		editLiveConfig(f.server, func(cfg *liveConfig) { cfg.Features[tc.flag] = false })
		got := adminGet(f.server, "/api/v1/admin/"+tc.kind+"/page", f.cookie)
		if got.Code != 404 {
			t.Fatalf("required feature %s off returned %d", tc.flag, got.Code)
		}
		editLiveConfig(f.server, func(cfg *liveConfig) { cfg.Features[tc.flag] = true })
	}
	var after int64
	if e = conn.QueryRow(ctx, `SELECT count(*) FROM gateway_identity_audit`).Scan(&after); e != nil || after != before {
		t.Fatalf("inventory GET mutated audit/state: %d->%d %v", before, after, e)
	}
	f.db.Close()
	for _, kind := range []string{"keys", "teams", "users"} {
		got := adminGet(f.server, "/api/v1/admin/"+kind+"/page", f.cookie)
		if got.Code != 503 || strings.Contains(got.Body.String(), issued.Secret) || strings.Contains(got.Body.String(), `"items"`) {
			t.Fatalf("database failure reused inventory %s: %d", kind, got.Code)
		}
	}
	// Unknown methods remain closed even if an administrator cookie is present.
	r := httptest.NewRequest("PATCH", "/api/v1/admin/keys/page", nil)
	r.Header.Set("Cookie", f.cookie)
	w := httptest.NewRecorder()
	f.server.Handler().ServeHTTP(w, r)
	if w.Code != 405 {
		t.Fatalf("unknown inventory method accepted: %d", w.Code)
	}
}
