package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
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

func TestEmptyInferenceBootAndFirstManagedAliasPostgres(t *testing.T) {
	db, databaseURL := isolatedPostgresStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	adminToken := corekit.RandomHex(24)
	adminDigest := sha256.Sum256([]byte(adminToken))
	t.Setenv("TEST_EMPTY_BOOT_DATABASE", databaseURL)
	t.Setenv("TEST_EMPTY_BOOT_ENCRYPTION", corekit.RandomHex(32))
	t.Setenv("TEST_EMPTY_BOOT_ADMIN", hex.EncodeToString(adminDigest[:]))
	t.Setenv("TEST_EMPTY_BOOT_SESSION", corekit.RandomHex(32))
	c, err := config.LoadRaw([]byte(`version: 1
features:
  ui: true
  provider_management: true
  admin_model_editor: true
  team_management: true
  identity_management: true
  usage_analytics: true
  request_logs: true
  span_store: true
  chat_completions: true
  embeddings: true
  anthropic_messages: true
  batches: true
  message_batches: true
  external_model_catalog: false
  manual_price_catalog: true
admin:
  token_sha256_env: TEST_EMPTY_BOOT_ADMIN
  session_key_env: TEST_EMPTY_BOOT_SESSION
  allow_insecure_http: true
storage:
  database_url_env: TEST_EMPTY_BOOT_DATABASE
  provider_encryption_key_env: TEST_EMPTY_BOOT_ENCRYPTION
  database:
    admission_timeout: 30s
    admin_timeout: 30s
    background_timeout: 30s
providers: []
models: []
keys: []
team_policies: []
price_book:
  - provider_id: first
    model_id: upstream-model
    input_per_million: "1"
    output_per_million: "2"
    effective_from: "2000-01-01T00:00:00Z"
    source_url: https://example.test/pricing
`))
	if err != nil {
		t.Fatal(err)
	}
	s := New(c, slog.New(slog.NewTextHandler(io.Discard, nil)))
	s.SetStore(db, 0)
	if err := s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	s.spans.start()
	t.Cleanup(func() {
		drainCtx, stop := context.WithTimeout(context.Background(), 30*time.Second)
		defer stop()
		if err := s.FlushSpanStore(drainCtx); err != nil {
			t.Error(err)
		}
	})
	for _, path := range []string{"/health/live", "/health/ready"} {
		if got := call(s, "GET", path, "", ""); got.Code != 200 {
			t.Fatal(path, got.Code, got.Body.String())
		}
	}
	login := adminProviderRequest(s, "POST", "/api/v1/admin/login", "", "", fmt.Sprintf(`{"token":%q}`, adminToken))
	var session struct {
		CSRF string `json:"csrf_token"`
	}
	cookies := login.Result().Cookies()
	if login.Code != 200 || len(cookies) == 0 || json.Unmarshal(login.Body.Bytes(), &session) != nil || session.CSRF == "" {
		t.Fatal("empty gateway admin login failed", login.Code)
	}
	admin := func(method, path, body string, status int) *httptest.ResponseRecorder {
		t.Helper()
		w := adminProviderRequest(s, method, "/api/v1/admin"+path, cookies[0].String(), session.CSRF, body)
		if w.Code != status {
			t.Fatalf("%s %s = %d %s, want %d", method, path, w.Code, w.Body.String(), status)
		}
		return w
	}
	team := admin("POST", "/teams", `{"name":"First team"}`, 201)
	var createdTeam store.Team
	if err := json.Unmarshal(team.Body.Bytes(), &createdTeam); err != nil || createdTeam.ID == "" {
		t.Fatal("team ID missing", err)
	}
	const scopes = `["route:chat","route:embeddings","route:messages","route:models","batches:write"]`
	policyPath := "/teams/" + createdTeam.ID + "/policy"
	policy := admin("PUT", policyPath, fmt.Sprintf(`{"version":%d,"allowed_models":[],"scopes":%s}`, createdTeam.Version, scopes), 200)
	var policyState struct{ Version int64 }
	if err := json.Unmarshal(policy.Body.Bytes(), &policyState); err != nil {
		t.Fatal(err)
	}
	key := admin("POST", "/keys", fmt.Sprintf(`{"alias":"First key","principal":"first-app","kind":"virtual","team":%q,"allowed_models":["*"],"scopes":%s}`, createdTeam.ID, scopes), 201)
	var credential struct{ Secret string }
	if err := json.Unmarshal(key.Body.Bytes(), &credential); err != nil || credential.Secret == "" {
		t.Fatal("key secret missing", err)
	}
	list := func(want string) {
		t.Helper()
		w := call(s, "GET", "/v1/models", credential.Secret, "")
		var got struct {
			Object string
			Data   []struct{ ID string }
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &got) != nil || got.Object != "list" || got.Data == nil {
			t.Fatal(w.Code, w.Body.String())
		}
		if want == "" && len(got.Data) != 0 || want != "" && (len(got.Data) != 1 || got.Data[0].ID != want) {
			t.Fatalf("model list = %v, want %q", got.Data, want)
		}
	}
	list("")
	const body = `{"model":"first-alias","messages":[{"role":"user","content":"Hello"}]}`
	if w := call(s, "POST", "/v1/chat/completions", "", body); w.Code != 401 {
		t.Fatal("unauthenticated request exposed the empty registry", w.Code, w.Body.String())
	}
	refused := call(s, "POST", "/v1/chat/completions", credential.Secret, body)
	var reason struct {
		Error struct{ Code, Message string }
	}
	requestID := refused.Header().Get("X-Request-Id")
	trace := strings.Split(refused.Header().Get("Traceparent"), "-")
	if refused.Code != 404 || requestID == "" || len(trace) != 4 || len(trace[1]) != 32 ||
		json.Unmarshal(refused.Body.Bytes(), &reason) != nil || reason.Error.Code != "no_models_configured" ||
		!strings.Contains(reason.Error.Message, "Add a provider and a model alias") {
		t.Fatal(refused.Code, refused.Header(), refused.Body.String())
	}
	for _, request := range []struct{ path, body string }{
		{"/v1/embeddings", `{"model":"first-alias","input":"Hello"}`},
		{"/v1/batches", `{"input_file_id":"file-first","endpoint":"/v1/chat/completions","completion_window":"24h"}`},
		{"/v1/messages/batches", `{"requests":[{"custom_id":"first","params":{"model":"first-alias","max_tokens":32,"messages":[{"role":"user","content":"Hello"}]}}]}`},
	} {
		if w := call(s, "POST", request.path, credential.Secret, request.body); w.Code != 404 || !strings.Contains(w.Body.String(), `"no_models_configured"`) {
			t.Fatal(request.path, w.Code, w.Body.String())
		}
	}
	logs := admin("GET", "/logs?request_id="+requestID, "", 200)
	var history struct{ Items []store.UsageEvent }
	if err := json.Unmarshal(logs.Body.Bytes(), &history); err != nil || len(history.Items) != 1 ||
		history.Items[0].RequestID != requestID || history.Items[0].TraceID != trace[1] ||
		history.Items[0].Status != 404 || history.Items[0].ErrorCode != "no_models_configured" {
		t.Fatal("refusal missing from request logs", logs.Body.String(), err)
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var input struct{ Model string }
		if r.URL.Path != "/chat/completions" || json.NewDecoder(r.Body).Decode(&input) != nil || input.Model != "upstream-model" {
			t.Error("unexpected upstream request", r.URL.Path, input.Model)
			w.WriteHeader(400)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"First answer"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	defer upstream.Close()
	admin("PUT", "/providers/first", fmt.Sprintf(`{"version":%d,"provider":{"id":"first","protocol":"openai","base_url":%q},"secret":%q}`, s.version.Load(), upstream.URL, corekit.RandomHex(24)), 201)
	list("")
	admin("PUT", "/models/first-alias", fmt.Sprintf(`{"version":%d,"model":{"id":"first-alias","capabilities":["chat"],"targets":[{"provider":"first","model":"upstream-model"}]}}`, s.version.Load()), 200)
	admin("PUT", policyPath, fmt.Sprintf(`{"version":%d,"allowed_models":["first-alias"],"scopes":%s}`, policyState.Version, scopes), 200)
	list("first-alias")
	if w := call(s, "POST", "/v1/chat/completions", credential.Secret, body); w.Code != 200 || !strings.Contains(w.Body.String(), "First answer") {
		t.Fatal(w.Code, w.Body.String())
	}
	if err := s.FlushSpanStore(ctx); err != nil {
		t.Fatal(err)
	}
	stored, _, err := s.readStoredTrace(ctx, trace[1], nil)
	if err != nil || len(stored.Spans) != 1 || stored.Spans[0].SpanID != trace[2] ||
		stored.Spans[0].RequestID != requestID || stored.Spans[0].ErrorCode != "no_models_configured" {
		t.Fatal("refusal missing from stored trace", stored, err)
	}
}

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
