package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

func TestRatePoliciesAcrossReplicasWithPostgres(t *testing.T) {
	db, databaseURL := isolatedPostgresStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer upstream.Close()
	s, cookie := adminFixture(t)
	s.base.Providers[0].BaseURL = upstream.URL + "/v1"
	s.base.Features["rate_limits"] = true
	s.base.Features["rate_policy_management"] = true
	s.base.Features["identity_management"] = true
	s.base.Features["team_management"] = true
	s.base.Storage.DatabaseURLEnv = "TEST_RATE_DATABASE_URL"
	t.Setenv("TEST_RATE_DATABASE_URL", databaseURL)
	if err := db.EnsureDeclaredTeams(ctx, s.base.Keys); err != nil {
		t.Fatal(err)
	}
	s.SetStore(db, 0)
	if err := s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	replica := fixture(t, upstream.URL+"/v1")
	replica.base.Admin = s.base.Admin
	replica.base.Keys[0].Team = "platform"
	replica.base.Features["ui"] = true
	replica.base.Features["rate_limits"] = true
	replica.base.Features["rate_policy_management"] = true
	replica.base.Features["identity_management"] = true
	replica.base.Features["team_management"] = true
	replica.base.Storage.DatabaseURLEnv = "TEST_RATE_DATABASE_URL"
	replica.SetStore(db, 0)
	if err := replica.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	csrf := strings.Split(cookie, ".")[1]
	id := "rpm_" + corekit.RandomHex(4)
	path := "/api/admin/rate-policies/" + id
	put := func(version int64, rpm int, subject, subjectID, token string) *httptest.ResponseRecorder {
		body, _ := json.Marshal(map[string]any{"version": version, "policy": config.RatePolicy{ID: id, Subject: subject, SubjectID: subjectID, RPM: rpm}})
		return adminProviderRequest(s, "PUT", path, cookie, token, string(body))
	}
	remove := func(version int64) *httptest.ResponseRecorder {
		return adminProviderRequest(s, "DELETE", path, cookie, csrf, fmt.Sprintf(`{"version":%d}`, version))
	}
	chat := func(server *Server) *httptest.ResponseRecorder {
		return call(server, "POST", "/v1/chat/completions", testToken, `{"model":"public","messages":[{"role":"user","content":"hi"}]}`)
	}
	if got := put(s.version.Load(), 2, "team", "platform", "wrong"); got.Code != 403 {
		t.Fatalf("CSRF = %d", got.Code)
	}
	if got := put(s.version.Load(), 2, "team", "missing", csrf); got.Code != 422 {
		t.Fatalf("unknown team = %d", got.Code)
	}
	initialVersion := s.version.Load()
	created := put(initialVersion, 2, "team", "platform", csrf)
	if created.Code != 200 {
		t.Fatalf("create = %d %s", created.Code, created.Body.String())
	}
	if got := put(initialVersion, 2, "team", "platform", csrf); got.Code != 409 {
		t.Fatalf("stale version = %d", got.Code)
	}
	if err := replica.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	for _, server := range []*Server{s, replica} {
		if got := chat(server); got.Code != 200 {
			t.Fatalf("admitted request = %d %s", got.Code, got.Body.String())
		}
	}
	denied := chat(s)
	if denied.Code != 429 || denied.Header().Get("Retry-After") == "" {
		t.Fatalf("shared ceiling = %d retry=%q", denied.Code, denied.Header().Get("Retry-After"))
	}
	for _, server := range []*Server{s, replica} {
		got := adminGet(server, "/api/admin/rate-policies/status", cookie)
		var status store.RatePolicyStatus
		if got.Code != 200 || got.Header().Get("Cache-Control") != "no-store" || json.Unmarshal(got.Body.Bytes(), &status) != nil || len(status.Items) != 1 || status.Items[0].ID != id || status.Items[0].Used != 2 || status.Items[0].Remaining != 0 || status.ResetsAt.Sub(status.WindowStart) != time.Minute {
			t.Fatalf("shared policy status = %d %+v %s", got.Code, status, got.Body.String())
		}
	}
	if got := adminGet(s, "/api/admin/config", cookie); !strings.Contains(got.Body.String(), `"rate_policies"`) || !strings.Contains(got.Body.String(), `"subject_id":"platform"`) {
		t.Fatalf("policy absent from configuration: %s", got.Body.String())
	}
	conn, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var auditRequestID string
	if err := conn.QueryRow(ctx, `SELECT request_id FROM gateway_control_audit WHERE action='rate_policy.upsert' AND target_id=$1 AND version=$2`, id, initialVersion+1).Scan(&auditRequestID); err != nil || auditRequestID != created.Header().Get("X-Request-Id") {
		t.Fatalf("audit correlation = %q %v", auditRequestID, err)
	}
	if got := remove(s.version.Load()); got.Code != 204 {
		t.Fatalf("delete = %d %s", got.Code, got.Body.String())
	}
	if got := chat(s); got.Code != 200 {
		t.Fatalf("removed policy still blocks: %d", got.Code)
	}
	// A new counter is shared across concurrent requests, including both replicas.
	if got := put(s.version.Load(), 3, "key", "test", csrf); got.Code != 200 {
		t.Fatalf("key policy = %d %s", got.Code, got.Body.String())
	}
	if err := replica.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	const attempts = 12
	results := make(chan int, attempts)
	var wg sync.WaitGroup
	for i := 0; i < attempts; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			server := s
			if i%2 == 1 {
				server = replica
			}
			results <- chat(server).Code
		}(i)
	}
	wg.Wait()
	close(results)
	admitted, limited := 0, 0
	for code := range results {
		switch code {
		case 200:
			admitted++
		case 429:
			limited++
		default:
			t.Fatalf("unexpected concurrency result %d", code)
		}
	}
	if admitted != 3 || limited != attempts-3 {
		t.Fatalf("shared exact RPM: admitted=%d limited=%d", admitted, limited)
	}
}

func TestRatePolicyFailsClosedWithoutSharedStorage(t *testing.T) {
	s := fixture(t, "http://localhost:12345/v1")
	s.base.Features["rate_limits"] = true
	s.base.RatePolicies = []config.RatePolicy{{ID: "key_rpm", Subject: "key", SubjectID: "test", RPM: 1}}
	got := call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","messages":[{"role":"user","content":"hi"}]}`)
	if got.Code != 503 || !strings.Contains(got.Body.String(), "rate_limit_unavailable") {
		t.Fatalf("configured limit admitted without shared storage: %d %s", got.Code, got.Body.String())
	}
}

func TestYAMLRatePolicyOverrideRevertAndWindowReset(t *testing.T) {
	db, databaseURL := isolatedPostgresStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer upstream.Close()
	s, cookie := adminFixture(t)
	s.base.Providers[0].BaseURL = upstream.URL + "/v1"
	s.base.Features["rate_limits"] = true
	s.base.Features["rate_policy_management"] = true
	s.base.Features["identity_management"] = true
	s.base.Features["team_management"] = true
	s.base.Storage.DatabaseURLEnv = "TEST_RATE_DATABASE_URL"
	s.base.RatePolicies = []config.RatePolicy{{ID: "yaml_rpm", Subject: "key", SubjectID: "test", RPM: 1}}
	t.Setenv("TEST_RATE_DATABASE_URL", databaseURL)
	s.SetStore(db, 0)
	if err := db.EnsureDeclaredTeams(ctx, s.base.Keys); err != nil {
		t.Fatal(err)
	}
	if err := s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	chat := func() int {
		return call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","messages":[{"role":"user","content":"hi"}]}`).Code
	}
	if got := chat(); got != 200 {
		t.Fatalf("first request = %d", got)
	}
	if got := chat(); got != 429 {
		t.Fatalf("YAML limit = %d", got)
	}
	csrf := strings.Split(cookie, ".")[1]
	put := fmt.Sprintf(`{"version":%d,"policy":{"id":"yaml_rpm","subject":"key","subject_id":"test","rpm":1,"disabled":true}}`, s.version.Load())
	if got := adminProviderRequest(s, "PUT", "/api/admin/rate-policies/yaml_rpm", cookie, csrf, put); got.Code != 200 {
		t.Fatalf("disable override = %d %s", got.Code, got.Body.String())
	}
	if got := chat(); got != 200 {
		t.Fatalf("disabled override should admit: %d", got)
	}
	remove := fmt.Sprintf(`{"version":%d}`, s.version.Load())
	if got := adminProviderRequest(s, "DELETE", "/api/admin/rate-policies/yaml_rpm", cookie, csrf, remove); got.Code != 204 {
		t.Fatalf("revert YAML = %d %s", got.Code, got.Body.String())
	}
	if got := chat(); got != 429 {
		t.Fatalf("reverted limit = %d", got)
	}
	conn, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, `UPDATE gateway_rpm_counters SET window_start=window_start - interval '1 minute'`); err != nil {
		t.Fatal(err)
	}
	if got := chat(); got != 200 {
		t.Fatalf("new minute should admit: %d", got)
	}
}
