package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

func TestModelLifecycleWithPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	db, databaseURL := isolatedPostgresStore(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/custom/video" {
			t.Errorf("upstream path = %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"video-1"}`))
	}))
	defer upstream.Close()
	s, cookie := adminFixture(t)
	s.base.Features["admin_model_editor"] = true
	s.base.Providers[0].BaseURL = upstream.URL + "/v1"
	t.Setenv("TEST_MODEL_DATABASE_URL", databaseURL)
	s.base.Storage.DatabaseURLEnv = "TEST_MODEL_DATABASE_URL"
	s.SetStore(db, 0)
	if err := db.EnsureDeclaredTeams(ctx, s.base.Keys); err != nil {
		t.Fatal(err)
	}
	if err := s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	csrf := strings.Split(cookie, ".")[1]
	put := func(id string, model any, version int64) *httptest.ResponseRecorder {
		body, _ := json.Marshal(map[string]any{"version": version, "model": model})
		return adminProviderRequest(s, "PUT", "/api/admin/models/"+id, cookie, csrf, string(body))
	}
	remove := func(id string, version int64) *httptest.ResponseRecorder {
		return adminProviderRequest(s, "DELETE", "/api/admin/models/"+id, cookie, csrf, `{"version":`+strconv.FormatInt(version, 10)+`}`)
	}
	video := func() *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/v1/videos/generations", strings.NewReader(`{"model":"public","prompt":"x"}`))
		r.Header.Set("Authorization", "Bearer "+testToken)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	base := s.base.Models[0]
	base.Targets = append([]config.Target(nil), base.Targets...)
	base.Capabilities = []string{"chat", "video"}
	base.Targets[0].Paths = map[string]string{"video": "/custom/video"}
	// After this edit the alias serves only video calls in this test: a
	// target holds one price entry, so its price becomes the per-second one.
	addTestMediaPrices(s.base, base.Targets[0].Provider, "per_video_second", base.Targets[0].Model)
	addTestMediaPrices(s.config.Load(), base.Targets[0].Provider, "per_video_second", base.Targets[0].Model)
	if got := put(base.ID, base, s.version.Load()); got.Code != 200 {
		t.Fatalf("path override = %d %s", got.Code, got.Body.String())
	}
	if got := video(); got.Code != 200 {
		t.Fatalf("video route = %d %s", got.Code, got.Body.String())
	}
	base.Disabled = true
	if got := put(base.ID, base, s.version.Load()); got.Code != 200 {
		t.Fatalf("disable = %d %s", got.Code, got.Body.String())
	}
	if got := call(s, "GET", "/v1/models", testToken, ""); strings.Contains(got.Body.String(), `"id":"public"`) {
		t.Fatalf("disabled listed: %s", got.Body.String())
	}
	if got := video(); got.Code != 404 {
		t.Fatalf("disabled route = %d", got.Code)
	}
	if got := remove(base.ID, s.version.Load()); got.Code != 204 {
		t.Fatalf("YAML revert = %d %s", got.Code, got.Body.String())
	}
	if got := call(s, "GET", "/v1/models", testToken, ""); !strings.Contains(got.Body.String(), `"id":"public"`) {
		t.Fatalf("YAML alias not restored: %s", got.Body.String())
	}
	id := "scratch_" + corekit.RandomHex(4)
	model := map[string]any{"id": id, "targets": []map[string]string{{"provider": s.base.Providers[0].ID, "model": "test"}}, "capabilities": []string{"chat"}}
	if got := put(id, model, s.version.Load()); got.Code != 200 {
		t.Fatalf("create = %d %s", got.Code, got.Body.String())
	}
	if got := put(id, model, s.version.Load()-1); got.Code != 409 {
		t.Fatalf("stale update = %d", got.Code)
	}
	if got := remove(id, s.version.Load()-1); got.Code != 409 {
		t.Fatalf("stale delete = %d", got.Code)
	}
	if got := adminProviderRequest(s, "DELETE", "/api/admin/models/"+id, cookie, "wrong", `{"version":0}`); got.Code != 403 {
		t.Fatalf("CSRF = %d", got.Code)
	}
	digest := sha256.Sum256([]byte("a unique managed key"))
	key := store.ManagedKey{ID: "key_" + corekit.RandomHex(4), Alias: "key", Kind: "virtual", Principal: "tester", Team: "platform", AllowedModels: []string{id}, Scopes: []string{"route:chat"}}
	if err := db.CreateManagedKey(ctx, key, digest[:], "stale-key", s.version.Load()-1); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("stale key creation = %v", err)
	}
	if err := db.CreateManagedKey(ctx, key, digest[:], "key-request", s.version.Load()); err != nil {
		t.Fatal(err)
	}
	if got := remove(id, s.version.Load()); got.Code != 409 {
		t.Fatalf("referenced delete = %d %s", got.Code, got.Body.String())
	}
	if err := db.RevokeManagedKey(ctx, key.ID, "revoke-request"); err != nil {
		t.Fatal(err)
	}
	version := s.version.Load()
	deleted := remove(id, version)
	if deleted.Code != 204 {
		t.Fatalf("delete = %d %s", deleted.Code, deleted.Body.String())
	}
	if got := adminGet(s, "/api/admin/config", cookie); strings.Contains(got.Body.String(), `"id":"`+id+`"`) {
		t.Fatalf("deleted alias still listed: %s", got.Body.String())
	}
	conn, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var auditRequestID string
	if err := conn.QueryRow(ctx, `SELECT request_id FROM gateway_control_audit WHERE action='model.delete' AND target_id=$1 AND version=$2`, id, version+1).Scan(&auditRequestID); err != nil {
		t.Fatal(err)
	}
	if auditRequestID == "" || auditRequestID != deleted.Header().Get("X-Request-Id") {
		t.Fatal("model deletion audit lacks request correlation")
	}
}
