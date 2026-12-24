package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"go.yaml.in/yaml/v3"
)

// This controlled profile consumes only the selected shipped flags. It does not
// claim that the full base profile's external services have been started.
func TestShippedFeatureDefaultsAndOverridesPostgres(t *testing.T) {
	targets := []string{"identity_details", "request_log_columns", "ask_ai", "log_destinations", "secret_manager", "guardrail_policies", "guardrail_compliance", "cost_adjustments", "cost_optimization", "mcp_catalog", "skill_management", "skill_entitlements"}
	raw, err := os.ReadFile("../../config/gateway.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var shipped struct {
		Features map[string]bool `yaml:"features"`
	}
	if err := yaml.Unmarshal(raw, &shipped); err != nil {
		t.Fatal(err)
	}
	db, databaseURL := isolatedPostgresStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	s, cookie := adminFixture(t)
	s.base.Features["feature_management"] = true
	s.base.Storage.DatabaseURLEnv = "TEST_DISABLED_PROFILE_DATABASE_URL"
	t.Setenv("TEST_DISABLED_PROFILE_DATABASE_URL", databaseURL)
	for _, id := range targets {
		delete(s.base.Features, id)
	}
	s.SetStore(db, 0)
	if err := db.EnsureDeclaredTeams(ctx, s.base.Keys); err != nil {
		t.Fatal(err)
	}
	if err := s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	httpServer := httptest.NewServer(s.Handler())
	defer httpServer.Close()
	csrf := strings.Split(cookie, ".")[1]
	request := func(method, path, token, body string, status int) map[string]any {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, method, httpServer.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Cookie", cookie)
		req.Header.Set("X-CSRF-Token", token)
		req.Header.Set("Content-Type", "application/json")
		resp, err := httpServer.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != status {
			t.Fatalf("%s %s = %d, want %d: %s", method, path, resp.StatusCode, status, data)
		}
		var result map[string]any
		if err := json.Unmarshal(data, &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	before := request("GET", "/api/v1/admin/config", "", "", 200)
	cacheBefore, logsBefore := cacheFingerprint(s.config.Load().CacheBackend), logFingerprint(s.config.Load())
	for _, id := range targets {
		value, present := shipped.Features[id]
		if !present || !value {
			t.Fatalf("shipped %s must explicitly be true", id)
		}
	}
	editLiveConfig(s, func(c *liveConfig) {
		for _, id := range targets {
			c.Features[id] = false
		}
	})
	after := request("GET", "/api/v1/admin/config", "", "", 200)
	// Explicitly disabling these flags changes their state and provenance.
	// Compare the rest of the catalog to catch neighboring changes.
	explicit := make(map[string]bool, len(targets))
	for _, id := range targets {
		explicit[id] = true
	}
	wantCatalog := make([]any, 0, len(before["feature_catalog"].([]any)))
	for _, entry := range before["feature_catalog"].([]any) {
		row := entry.(map[string]any)
		copyRow := make(map[string]any, len(row))
		for key, value := range row {
			copyRow[key] = value
		}
		if explicit[row["id"].(string)] {
			if row["source"] != "default" || row["enabled"] != true || row["base_enabled"] != true || row["requested"] != true {
				t.Fatalf("omitted flag has incorrect state: %v", row)
			}
			copyRow["source"] = "yaml"
			copyRow["enabled"], copyRow["base_enabled"], copyRow["requested"] = false, false, false
		}
		wantCatalog = append(wantCatalog, copyRow)
	}
	if !reflect.DeepEqual(wantCatalog, after["feature_catalog"]) {
		t.Fatal("explicit false changed unrelated catalog fields")
	}
	for _, field := range []string{"permissions", "admin_role", "can_manage", "can_manage_keys"} {
		if !reflect.DeepEqual(before[field], after[field]) {
			t.Fatalf("explicit false changed %s", field)
		}
	}
	if cacheBefore != cacheFingerprint(s.config.Load().CacheBackend) || logsBefore != logFingerprint(s.config.Load()) {
		t.Fatal("disabled declarations changed resource fingerprints")
	}
	assertFlag := func(snapshot map[string]any, id string, enabled bool, source string) {
		t.Helper()
		for _, entry := range snapshot["feature_catalog"].([]any) {
			f := entry.(map[string]any)
			if f["id"] == id {
				if f["enabled"] != enabled || f["base_enabled"] != false || f["source"] != source {
					t.Fatalf("incorrect state for %s: %v", id, f)
				}
				return
			}
		}
		t.Fatalf("catalog missing %s", id)
	}
	for _, id := range targets {
		assertFlag(after, id, false, "yaml")
	}
	initialVersion := s.version.Load()
	payload := fmt.Sprintf(`{"version":%d,"enabled":true}`, initialVersion)
	request("PUT", "/api/v1/admin/features/request_log_columns", "wrong", payload, 403)
	request("PUT", "/api/v1/admin/features/secret_manager", csrf, payload, 422)
	request("PUT", "/api/v1/admin/features/identity_details", csrf, payload, 422)
	if s.version.Load() != initialVersion {
		t.Fatal("denied mutation changed version")
	}
	request("PUT", "/api/v1/admin/features/request_log_columns", csrf, payload, 200)
	assertFlag(request("GET", "/api/v1/admin/config", "", "", 200), "request_log_columns", true, "console")
	replica, _ := adminFixture(t)
	replica.base.Features["feature_management"] = true
	replica.base.Storage.DatabaseURLEnv = "TEST_DISABLED_PROFILE_DATABASE_URL"
	for _, id := range targets {
		replica.base.Features[id] = false
	}
	replica.SetStore(db, 0)
	if err := replica.RefreshControl(ctx); err != nil || !replica.config.Load().Features["request_log_columns"] {
		t.Fatalf("replica override: %v", err)
	}
	request("PUT", "/api/v1/admin/features/request_log_columns", csrf, payload, 409)
	request("DELETE", "/api/v1/admin/features/request_log_columns", csrf, fmt.Sprintf(`{"version":%d}`, s.version.Load()), 200)
	assertFlag(request("GET", "/api/v1/admin/config", "", "", 200), "request_log_columns", false, "yaml")
	if err := replica.RefreshControl(ctx); err != nil || replica.config.Load().Features["request_log_columns"] {
		t.Fatalf("replica reversion: %v", err)
	}
	conn, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var audited int
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM gateway_control_audit WHERE target_id='request_log_columns' AND request_id<>'' AND action IN ('feature.set','feature.revert')`).Scan(&audited); err != nil {
		t.Fatal(err)
	}
	if audited != 2 {
		t.Fatalf("correlated set/revert audit count = %d", audited)
	}
}

func TestFeatureOverridesWithPostgres(t *testing.T) {
	db, databaseURL := isolatedPostgresStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	s, cookie := adminFixture(t)
	s.base.Features["feature_management"] = true
	s.base.Features["metrics_endpoint"] = true
	s.base.Storage.DatabaseURLEnv = "TEST_FEATURE_DATABASE_URL"
	t.Setenv("TEST_FEATURE_DATABASE_URL", databaseURL)
	s.SetStore(db, 0)
	if err := db.EnsureDeclaredTeams(ctx, s.base.Keys); err != nil {
		t.Fatal(err)
	}
	if err := s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	csrf := strings.Split(cookie, ".")[1]
	request := func(method, feature, token, payload string) int {
		response := adminProviderRequest(s, method, "/api/admin/features/"+feature, cookie, token, payload)
		return response.Code
	}
	if got := request("PUT", "metrics_endpoint", "wrong", `{"version":0,"enabled":false}`); got != 403 {
		t.Fatalf("CSRF guard = %d", got)
	}
	if got := request("PUT", "ui", csrf, `{"version":0,"enabled":false}`); got != 422 {
		t.Fatalf("startup-only flag = %d", got)
	}
	if got := request("PUT", "usage_analytics", csrf, fmt.Sprintf(`{"version":%d,"enabled":false}`, s.version.Load())); got != 422 {
		t.Fatalf("dependent request logs did not prevent invalid override: %d", got)
	}
	initialVersion := s.version.Load()
	if got := request("PUT", "metrics_endpoint", csrf, fmt.Sprintf(`{"version":%d,"enabled":false}`, initialVersion)); got != 200 {
		t.Fatalf("disable = %d", got)
	}
	if got := s.config.Load().Features["metrics_endpoint"]; got {
		t.Fatal("disabled override not active")
	}
	if got := adminGet(s, "/metrics", ""); got.Code != 404 {
		t.Fatalf("disabled route still served: %d", got.Code)
	}
	replica, _ := adminFixture(t)
	replica.base.Features["feature_management"] = true
	replica.base.Features["metrics_endpoint"] = true
	replica.base.Storage.DatabaseURLEnv = "TEST_FEATURE_DATABASE_URL"
	replica.SetStore(db, 0)
	if err := replica.RefreshControl(ctx); err != nil || replica.config.Load().Features["metrics_endpoint"] {
		t.Fatalf("replica did not receive override: %v", err)
	}
	if got := adminGet(s, "/api/admin/config", cookie); !strings.Contains(got.Body.String(), `"source":"console"`) || !strings.Contains(got.Body.String(), `"base_enabled":true`) {
		t.Fatalf("source/base metadata absent: %s", got.Body.String())
	}
	if got := request("PUT", "metrics_endpoint", csrf, fmt.Sprintf(`{"version":%d,"enabled":true}`, initialVersion)); got != 409 {
		t.Fatalf("stale version = %d", got)
	}
	if got := request("DELETE", "metrics_endpoint", csrf, fmt.Sprintf(`{"version":%d}`, s.version.Load())); got != 200 {
		t.Fatalf("revert = %d", got)
	}
	if !s.config.Load().Features["metrics_endpoint"] {
		t.Fatal("YAML value not restored")
	}
	if got := adminGet(s, "/metrics", ""); got.Code != 200 {
		t.Fatalf("reverted route = %d", got.Code)
	}
	if got := request("DELETE", "metrics_endpoint", csrf, fmt.Sprintf(`{"version":%d}`, s.version.Load())); got != 404 {
		t.Fatalf("missing override = %d", got)
	}
	conn, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var requestID string
	if err := conn.QueryRow(ctx, `SELECT request_id FROM gateway_control_audit WHERE action='feature.set' AND target_id='metrics_endpoint' AND version=$1`, initialVersion+1).Scan(&requestID); err != nil {
		t.Fatal(err)
	}
	if requestID == "" {
		t.Fatal("feature change missing correlated audit request ID")
	}
}

func TestModelsOnlyAdvertisesAliasesWithActiveCapabilities(t *testing.T) {
	s := fixture(t, "http://localhost:12345/v1")
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Models[0].Capabilities = []string{"responses"} })
	if got := call(s, "GET", "/v1/models", testToken, ""); got.Code != 200 || strings.Contains(got.Body.String(), `"id":"public"`) {
		t.Fatalf("disabled-only alias advertised: %d %s", got.Code, got.Body.String())
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["openai_responses"] = true })
	if got := call(s, "GET", "/v1/models", testToken, ""); !strings.Contains(got.Body.String(), `"id":"public"`) {
		t.Fatalf("enabled alias missing: %s", got.Body.String())
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["openai_responses"] = false })
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Models[0].Capabilities = []string{"chat", "responses"} })
	if got := call(s, "GET", "/v1/models", testToken, ""); !strings.Contains(got.Body.String(), `"id":"public"`) {
		t.Fatalf("chat-capable alias hidden: %s", got.Body.String())
	}
}
