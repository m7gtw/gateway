package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// Run the real main path with only UI and quota management enabled: adding the
// management flag to validation/routes is insufficient if startup never opens SQL.
func TestQuotaReviewManagementOnlyBootWithPostgres(t *testing.T) {
	if os.Getenv("GATEWAY_QUOTA_REVIEW_CHILD") == "1" {
		// The child's own os.Args are the test binary's flags, which the
		// server refuses; it starts as the server does, with none.
		os.Exit(run(nil, os.Getenv, os.Stdout, os.Stderr))
	}
	dsn := os.Getenv("GATEWAY_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set GATEWAY_TEST_DATABASE_URL for PostgreSQL integration")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	schema := fmt.Sprintf("quota_startup_review_%d", time.Now().UnixNano())
	if _, err := conn.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	defer func() {
		cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		_, _ = conn.Exec(cleanup, "DROP SCHEMA "+schema+" CASCADE")
		_ = conn.Close(cleanup)
	}()
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	query := u.Query()
	query.Set("search_path", schema)
	u.RawQuery = query.Encode()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	_ = listener.Close()
	const token = "synthetic-startup-review-token"
	hash := sha256.Sum256([]byte(token))
	config := fmt.Sprintf(`version: 1
listen: %q
features: {ui: true, quota_management: true}
storage: {database_url_env: QUOTA_REVIEW_DATABASE}
admin: {token_sha256_env: QUOTA_REVIEW_ADMIN, session_key_env: QUOTA_REVIEW_SESSION, allow_insecure_http: true}
keys: [{id: test, principal: synthetic, kind: virtual, team: platform, sha256: %q, allowed_models: [public], scopes: [route:chat]}]
providers: [{id: provider, protocol: openai, base_url: "http://127.0.0.1:1/v1", api_key_env: QUOTA_REVIEW_PROVIDER}]
models: [{id: public, capabilities: [chat], targets: [{provider: provider, model: exact-model}]}]
`, address, strings.Repeat("c", 64))
	path := filepath.Join(t.TempDir(), "gateway.yaml")
	if err := os.WriteFile(path, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, executable, "-test.run=^TestQuotaReviewManagementOnlyBootWithPostgres$")
	cmd.Env = append(os.Environ(), "GATEWAY_QUOTA_REVIEW_CHILD=1", "GATEWAY_CONFIG="+path, "QUOTA_REVIEW_DATABASE="+u.String(), "QUOTA_REVIEW_ADMIN="+hex.EncodeToString(hash[:]), "QUOTA_REVIEW_SESSION="+strings.Repeat("s", 32), "QUOTA_REVIEW_PROVIDER=synthetic", "GATEWAY_DRAIN_DELAY=0s")
	logs, err := os.Create(filepath.Join(t.TempDir(), "startup.log"))
	if err != nil {
		t.Fatal(err)
	}
	defer logs.Close()
	cmd.Stdout, cmd.Stderr = logs, logs
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Signal(syscall.SIGTERM); _ = cmd.Wait() }()
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Timeout: time.Second, Jar: jar}
	base := "http://" + address
	ready := false
	for deadline := time.Now().Add(12 * time.Second); time.Now().Before(deadline); {
		response, err := client.Get(base + "/health/ready")
		if err == nil {
			_ = response.Body.Close()
			if response.StatusCode == 200 {
				ready = true
				break
			}
		}
		time.Sleep(30 * time.Millisecond)
	}
	if !ready {
		data, _ := os.ReadFile(logs.Name())
		t.Fatalf("management-only main did not become ready: %s", data)
	}
	response, err := client.Post(base+"/api/v1/admin/login", "application/json", bytes.NewBufferString(`{"token":"`+token+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if response.StatusCode != 200 {
		t.Fatalf("local login=%d", response.StatusCode)
	}
	response, err = client.Get(base + "/api/v1/admin/quota-policies")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(io.LimitReader(response.Body, 8192))
	_ = response.Body.Close()
	if response.StatusCode != 200 || !bytes.Contains(body, []byte(`"base_fingerprint"`)) {
		t.Fatalf("quota storage was not initialized: %d %s", response.StatusCode, body)
	}
}
