package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
)

func TestProviderManagementWithPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	db, testDatabaseURL := isolatedPostgresStore(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer provider-test-secret" {
			t.Errorf("provider secret not forwarded")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer upstream.Close()
	s, cookie := adminFixture(t)
	id := "p" + corekit.RandomHex(6)
	t.Setenv("TEST_PROVIDER_ENCRYPTION_KEY", strings.Repeat("ab", 32))
	t.Setenv("TEST_PROVIDER_DATABASE_URL", testDatabaseURL)
	s.base.Storage.DatabaseURLEnv = "TEST_PROVIDER_DATABASE_URL"
	s.base.Storage.ProviderEncryptionKeyEnv = "TEST_PROVIDER_ENCRYPTION_KEY"
	s.base.Features["provider_management"] = true
	s.SetStore(db, 0)
	if err := s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	csrf := strings.Split(cookie, ".")[1]
	body := func(version int64, secret string) string {
		v, _ := json.Marshal(map[string]any{"version": version, "provider": map[string]string{"id": id, "protocol": "openai", "base_url": upstream.URL}, "secret": secret})
		return string(v)
	}
	path := "/api/admin/providers/" + id
	initialVersion := s.version.Load()
	for _, invalidSecret := range []string{"invalid\x01secret", "invalid\x7fsecret", "invalid\x00secret"} {
		rejected := adminProviderRequest(s, "PUT", path, cookie, csrf, body(initialVersion, invalidSecret))
		if rejected.Code != 400 || s.version.Load() != initialVersion || strings.Contains(rejected.Body.String(), invalidSecret) {
			t.Fatal("invalid scalar credential mutated state or was disclosed")
		}
	}
	if got := adminProviderRequest(s, "PUT", path, cookie, "wrong", body(initialVersion, "provider-test-secret")); got.Code != 403 {
		t.Fatalf("csrf = %d", got.Code)
	}
	created := adminProviderRequest(s, "PUT", path, cookie, csrf, body(initialVersion, "provider-test-secret"))
	if created.Code != 201 {
		t.Fatalf("create = %d %s", created.Code, created.Body.String())
	}
	if got := adminGet(s, "/api/admin/config", cookie); got.Code != 200 || strings.Contains(got.Body.String(), "provider-test-secret") || !strings.Contains(got.Body.String(), id) {
		t.Fatalf("config leaked secret or omitted provider: %d", got.Code)
	}
	conn, err := pgx.Connect(ctx, testDatabaseURL)
	if err != nil {
		t.Fatal(err)
	}
	var ciphertext, raw []byte
	if err := conn.QueryRow(ctx, `SELECT secret,body FROM gateway_provider_overrides WHERE id=$1`, id).Scan(&ciphertext, &raw); err != nil {
		t.Fatal(err)
	}
	var auditRequestID string
	if err := conn.QueryRow(ctx, `SELECT request_id FROM gateway_control_audit WHERE action='provider.upsert' AND target_id=$1 AND version=$2`, id, initialVersion+1).Scan(&auditRequestID); err != nil {
		t.Fatal(err)
	}
	if auditRequestID == "" || auditRequestID != created.Header().Get("X-Request-Id") {
		t.Fatal("provider mutation not correlated with request ID")
	}
	if len(ciphertext) < 40 || strings.Contains(string(ciphertext), "provider-test-secret") || strings.Contains(string(raw), "provider-test-secret") {
		t.Fatal("provider secret persisted in plaintext")
	}
	var configured *config.Provider
	for i := range s.config.Load().Providers {
		if s.config.Load().Providers[i].ID == id {
			configured = &s.config.Load().Providers[i]
			break
		}
	}
	if configured == nil || configured.Source != "console" {
		t.Fatal("provider not active")
	}
	response, err := s.forward(ctx, configured, "/chat/completions", "application/json", []byte(`{}`))
	if err != nil || response.StatusCode != 200 {
		t.Fatalf("forward = %v %v", response, err)
	}
	_ = response.Body.Close()
	if got := adminProviderRequest(s, "PUT", path, cookie, csrf, body(initialVersion, "")); got.Code != 409 {
		t.Fatalf("stale version = %d", got.Code)
	}
	if got := adminProviderRequest(s, "PUT", path, cookie, csrf, body(s.version.Load(), "")); got.Code != 200 {
		t.Fatalf("update retaining secret = %d %s", got.Code, got.Body.String())
	}
	if got := adminProviderRequest(s, "DELETE", path, cookie, "bad", `{"version":`+strconv.FormatInt(s.version.Load(), 10)+`}`); got.Code != 403 {
		t.Fatalf("delete csrf = %d", got.Code)
	}
	editLiveConfig(s, func(cfg *config.Config) {
		cfg.Models[0].Targets = append(s.config.Load().Models[0].Targets, config.Target{Provider: id, Model: "test"})
	})
	if got := adminProviderRequest(s, "DELETE", path, cookie, csrf, `{"version":`+strconv.FormatInt(s.version.Load(), 10)+`}`); got.Code != 422 {
		t.Fatalf("delete referenced provider = %d %s", got.Code, got.Body.String())
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Models[0].Targets = s.config.Load().Models[0].Targets[:1] })
	deleteVersion := s.version.Load()
	deleted := adminProviderRequest(s, "DELETE", path, cookie, csrf, `{"version":`+strconv.FormatInt(deleteVersion, 10)+`}`)
	if deleted.Code != 204 {
		t.Fatalf("delete = %d %s", deleted.Code, deleted.Body.String())
	}
	if err := conn.QueryRow(ctx, `SELECT request_id FROM gateway_control_audit WHERE action='provider.delete' AND target_id=$1 AND version=$2`, id, deleteVersion+1).Scan(&auditRequestID); err != nil {
		t.Fatal(err)
	}
	if auditRequestID == "" || auditRequestID != deleted.Header().Get("X-Request-Id") {
		t.Fatal("provider deletion not correlated with request ID")
	}
	for _, p := range s.config.Load().Providers {
		if p.ID == id {
			t.Fatal("deleted provider remained active")
		}
	}
	baseProvider := s.base.Providers[0]
	yamlOverride, _ := json.Marshal(map[string]any{"version": s.version.Load(), "provider": map[string]string{"id": baseProvider.ID, "protocol": "openai", "base_url": upstream.URL}})
	if got := adminProviderRequest(s, "PUT", "/api/admin/providers/"+baseProvider.ID, cookie, csrf, string(yamlOverride)); got.Code != 200 {
		t.Fatalf("YAML provider override = %d %s", got.Code, got.Body.String())
	}
	var overrideBody []byte
	if err := conn.QueryRow(ctx, `SELECT body FROM gateway_provider_overrides WHERE id=$1`, baseProvider.ID).Scan(&overrideBody); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(overrideBody), "TEST_PROVIDER_KEY") || strings.Contains(string(overrideBody), "upstream-secret") {
		t.Fatal("YAML credential reference persisted in override")
	}
	var active *config.Provider
	for i := range s.config.Load().Providers {
		if s.config.Load().Providers[i].ID == baseProvider.ID {
			active = &s.config.Load().Providers[i]
			break
		}
	}
	if active == nil || active.APIKeyEnv != "TEST_PROVIDER_KEY" || active.Source != "console" {
		t.Fatal("YAML credential was not inherited")
	}
	if got := adminProviderRequest(s, "DELETE", "/api/admin/providers/"+baseProvider.ID, cookie, csrf, `{"version":`+strconv.FormatInt(s.version.Load(), 10)+`}`); got.Code != 204 {
		t.Fatalf("YAML override revert = %d %s", got.Code, got.Body.String())
	}
	if s.config.Load().Providers[0].BaseURL != baseProvider.BaseURL || s.config.Load().Providers[0].Source == "console" {
		t.Fatal("YAML provider was not restored")
	}
	_ = conn.Close(ctx)
}
