package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/store"
)

func TestAdministrativeAuditExplorerWithPostgres(t *testing.T) {
	url := os.Getenv("GATEWAY_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("set GATEWAY_TEST_DATABASE_URL for PostgreSQL integration")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	// A database of its own (internal/testdatabase), not the shared one.
	db, cloned := isolatedPostgresStore(t)
	url = cloned
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	id := "audit-test-" + requestID("")
	t.Cleanup(func() {
		cleanCtx, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		cleanConn, err := pgx.Connect(cleanCtx, url)
		if err != nil {
			t.Errorf("audit cleanup connection: %v", err)
			return
		}
		defer cleanConn.Close(cleanCtx)
		for _, table := range []string{"gateway_identity_audit", "gateway_control_audit"} {
			if _, err := cleanConn.Exec(cleanCtx, "DELETE FROM "+table+" WHERE request_id=$1", id); err != nil {
				t.Errorf("audit cleanup %s: %v", table, err)
			}
		}
	})
	now := time.Now().UTC()
	if _, err := conn.Exec(ctx, `INSERT INTO gateway_identity_audit (occurred_at,action,target_id,actor,request_id) VALUES ($1,'key.create','=SUM(1,1)','actor-a',$2)`, now.Add(-time.Second), id); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `INSERT INTO gateway_control_audit (occurred_at,action,target_id,actor,request_id,version) VALUES ($1,'model.upsert','model-a','actor-b',$2,7)`, now, id); err != nil {
		t.Fatal(err)
	}
	s, cookie := adminFixture(t)
	s.SetStore(db, 0)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["audit_explorer"] = true })
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["audit_export"] = true })
	path := "/api/admin/audit?request_id=" + id + "&limit=1"
	if got := adminGet(s, path, ""); got.Code != 401 {
		t.Fatalf("unauthenticated audit = %d", got.Code)
	}
	for _, query := range []string{"limit=0", "limit=101", "offset=-1", "offset=10001", "request_id=bad%20id", "actor=" + strings.Repeat("x", 129)} {
		if got := adminGet(s, "/api/admin/audit?"+query, cookie); got.Code != 400 {
			t.Errorf("invalid filter %q = %d", query, got.Code)
		}
	}
	first := adminGet(s, path, cookie)
	var firstPage store.AuditPage
	if first.Code != 200 || first.Header().Get("Cache-Control") != "no-store" || json.Unmarshal(first.Body.Bytes(), &firstPage) != nil || len(firstPage.Items) != 1 || !firstPage.HasMore || firstPage.Items[0].Source != "control" || firstPage.Items[0].Version == nil || *firstPage.Items[0].Version != 7 {
		t.Fatalf("first audit page: %d %+v %s", first.Code, firstPage, first.Body.String())
	}
	second := adminGet(s, path+"&offset=1", cookie)
	var secondPage store.AuditPage
	if second.Code != 200 || json.Unmarshal(second.Body.Bytes(), &secondPage) != nil || len(secondPage.Items) != 1 || secondPage.HasMore || secondPage.Items[0].Source != "identity" || secondPage.Items[0].Version != nil {
		t.Fatalf("second audit page: %d %+v %s", second.Code, secondPage, second.Body.String())
	}
	if got := adminGet(s, "/api/admin/audit?request_id="+id+"&actor=actor-a", cookie); got.Code != 200 || !strings.Contains(got.Body.String(), "key.create") || strings.Contains(got.Body.String(), "model.upsert") {
		t.Fatalf("actor filter: %d %s", got.Code, got.Body.String())
	}
	viewerToken := "gw_audit_viewer_token_with_enough_entropy"
	viewerHash := sha256.Sum256([]byte(viewerToken))
	t.Setenv("TEST_AUDIT_VIEWER_HASH", hex.EncodeToString(viewerHash[:]))
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Admin.ViewerSHA256Env = "TEST_AUDIT_VIEWER_HASH" })
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["admin_viewer"] = true })
	login := loginBodyCall(s, "/api/admin/login", `{"token":"`+viewerToken+`"}`)
	if login.Code != 200 || len(login.Result().Cookies()) != 1 {
		t.Fatalf("viewer login = %d %s", login.Code, login.Body.String())
	}
	if got := adminGet(s, path, login.Result().Cookies()[0].String()); got.Code != 200 {
		t.Fatalf("global viewer audit = %d", got.Code)
	}
	exportPath := "/api/admin/audit/export?request_id=" + id
	if got := adminGet(s, exportPath, ""); got.Code != 401 {
		t.Fatalf("unauthenticated export = %d", got.Code)
	}
	if got := adminGet(s, exportPath+"&actor="+strings.Repeat("x", 129), cookie); got.Code != 400 {
		t.Fatalf("invalid export filter = %d", got.Code)
	}
	exported := adminGet(s, exportPath, login.Result().Cookies()[0].String())
	rows, csvErr := csv.NewReader(strings.NewReader(exported.Body.String())).ReadAll()
	if exported.Code != 200 || exported.Header().Get("Cache-Control") != "no-store" || exported.Header().Get("X-Export-Truncated") != "" || csvErr != nil || len(rows) != 3 || rows[1][1] != "control" || rows[1][6] != "7" || rows[2][3] != "'=SUM(1,1)" || rows[2][6] != "" {
		t.Fatalf("audit CSV = %d %v %+v %s", exported.Code, csvErr, rows, exported.Body.String())
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["audit_export"] = false })
	if got := adminGet(s, exportPath, cookie); got.Code != 404 {
		t.Fatalf("disabled export = %d", got.Code)
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["audit_explorer"] = false })
	if got := adminGet(s, path, cookie); got.Code != 404 {
		t.Fatalf("disabled audit = %d", got.Code)
	}
}
