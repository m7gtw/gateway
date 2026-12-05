package deploytest

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// TestUpgradeN1N runs the previous release binary (N-1) and the current one
// (N) against one PostgreSQL database during a rolling upgrade:
//
//  1. N-1 creates the schema and writes data (a model override through the
//     console API, inference usage);
//  2. N starts on the same database while N-1 keeps serving, and applies its
//     migrations;
//  3. N-1, still running, keeps serving inference and the reads and writes
//     it supports;
//  4. N reads everything N-1 wrote, and writes;
//  5. a restarted N-1 refuses the newer schema at boot, cleanly (a clear
//     error, a non-zero exit) instead of serving it;
//  6. no row is lost: every usage event and the latest model override are
//     there, and the schema history holds both binaries' migrations.
//
// scripts/upgrade-n1-n.sh builds both binaries and supplies the database;
// see docs/upgrade-n1-n.md.
func TestUpgradeN1N(t *testing.T) {
	previous, current, database := os.Getenv("GATEWAY_UPGRADE_PREVIOUS_BINARY"), os.Getenv("GATEWAY_UPGRADE_CURRENT_BINARY"), os.Getenv("GATEWAY_UPGRADE_DATABASE_URL")
	if previous == "" || current == "" || database == "" {
		t.Skip("run scripts/upgrade-n1-n.sh (sets GATEWAY_UPGRADE_PREVIOUS_BINARY, GATEWAY_UPGRADE_CURRENT_BINARY and GATEWAY_UPGRADE_DATABASE_URL)")
	}
	ctx := context.Background()
	// A database of its own, dropped at the end.
	name := "upgrade_" + randomHex(t, 6)
	admin, err := pgx.Connect(ctx, database)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(ctx)
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = admin.Exec(context.Background(), "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)") }()
	u, err := url.Parse(database)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	dbURL := u.String()

	var mu sync.Mutex
	upstreamCalls := 0
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		mu.Lock()
		upstreamCalls++
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"x","object":"chat.completion","model":"upstream","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5}}`)
	}))
	defer provider.Close()

	dir := t.TempDir()
	clientKey, adminToken := "gw_"+randomHex(t, 24), "gw_admin_"+randomHex(t, 24)
	clientHash, adminHash := sha256.Sum256([]byte(clientKey)), sha256.Sum256([]byte(adminToken))
	env := append(os.Environ(),
		"UPGRADE_DATABASE_URL="+dbURL,
		"UPGRADE_CLIENT_HASH="+hex.EncodeToString(clientHash[:]),
		"UPGRADE_ADMIN_HASH="+hex.EncodeToString(adminHash[:]),
		"UPGRADE_SESSION_KEY="+randomHex(t, 32),
		"UPGRADE_PROVIDER_KEY=upstream-key",
	)
	config := func(listen string) string {
		path := filepath.Join(dir, strings.ReplaceAll(listen, ":", "_")+".yaml")
		body := fmt.Sprintf(`version: 1
listen: %q
features:
  chat_completions: true
  ui: true
  admin_model_editor: true
  usage_analytics: true
admin:
  token_sha256_env: UPGRADE_ADMIN_HASH
  session_key_env: UPGRADE_SESSION_KEY
  allow_insecure_http: true
storage:
  database_url_env: UPGRADE_DATABASE_URL
  database:
    tls:
      mode: disable
keys:
  - id: upgrade-client
    principal: upgrade-client
    team: upgrade-team
    kind: service_account
    sha256_env: UPGRADE_CLIENT_HASH
    allowed_models: [public]
    scopes: ["route:models", "route:chat"]
providers:
  - id: mock
    protocol: openai
    base_url: %s/v1
    api_key_env: UPGRADE_PROVIDER_KEY
models:
  - id: public
    capabilities: [chat]
    targets: [{provider: mock, model: upstream}]
`, listen, provider.URL)
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	type gateway struct {
		cmd  *exec.Cmd
		logs *bytes.Buffer
		base string
		done chan error
	}
	start := func(binary, label string) *gateway {
		listen := freeAddr(t)
		g := &gateway{logs: &bytes.Buffer{}, base: "http://" + listen, done: make(chan error, 1)}
		g.cmd = exec.Command(binary)
		g.cmd.Env = append(append([]string{}, env...), "GATEWAY_CONFIG="+config(listen))
		g.cmd.Stdout, g.cmd.Stderr = g.logs, g.logs
		if err := g.cmd.Start(); err != nil {
			t.Fatal(label, err)
		}
		go func() { g.done <- g.cmd.Wait() }()
		t.Cleanup(func() {
			_ = g.cmd.Process.Kill()
			if t.Failed() {
				t.Logf("%s logs:\n%s", label, g.logs.String())
			}
		})
		return g
	}
	ready := func(g *gateway, label string) {
		t.Helper()
		deadline := time.Now().Add(90 * time.Second)
		for time.Now().Before(deadline) {
			select {
			case err := <-g.done:
				t.Fatalf("%s exited before ready: %v\n%s", label, err, g.logs.String())
			default:
			}
			if resp, err := http.Get(g.base + "/health/ready"); err == nil {
				resp.Body.Close()
				if resp.StatusCode == 200 {
					return
				}
			}
			time.Sleep(200 * time.Millisecond)
		}
		t.Fatalf("%s not ready\n%s", label, g.logs.String())
	}
	chat := func(g *gateway) int {
		t.Helper()
		req, _ := http.NewRequest("POST", g.base+"/v1/chat/completions", strings.NewReader(`{"model":"public","messages":[{"role":"user","content":"hi"}]}`))
		req.Header.Set("Authorization", "Bearer "+clientKey)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, resp.Body)
		return resp.StatusCode
	}
	type console struct {
		client *http.Client
		csrf   string
		base   string
	}
	login := func(g *gateway) *console {
		t.Helper()
		jar, _ := cookiejar.New(nil)
		c := &console{client: &http.Client{Jar: jar}, base: g.base}
		resp, err := c.client.Post(g.base+"/api/admin/login", "application/json", strings.NewReader(`{"token":"`+adminToken+`"}`))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out struct {
			CSRF string `json:"csrf_token"`
		}
		if resp.StatusCode != 200 || json.NewDecoder(resp.Body).Decode(&out) != nil || out.CSRF == "" {
			t.Fatalf("login %d", resp.StatusCode)
		}
		c.csrf = out.CSRF
		return c
	}
	do := func(c *console, method, path string, body any) (int, map[string]any) {
		t.Helper()
		var reader io.Reader
		if body != nil {
			raw, _ := json.Marshal(body)
			reader = bytes.NewReader(raw)
		}
		req, _ := http.NewRequest(method, c.base+path, reader)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-CSRF-Token", c.csrf)
		resp, err := c.client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}
	version := func(c *console) float64 {
		t.Helper()
		code, out := do(c, "GET", "/api/admin/config", nil)
		if code != 200 {
			t.Fatalf("config read %d %v", code, out)
		}
		v, _ := out["version"].(float64)
		return v
	}
	saveModel := func(c *console, timeout string) int {
		t.Helper()
		code, _ := do(c, "PUT", "/api/admin/models/public", map[string]any{"version": version(c), "model": map[string]any{"id": "public", "capabilities": []string{"chat"}, "targets": []map[string]string{{"provider": "mock", "model": "upstream"}}, "request_timeout": timeout}})
		return code
	}
	modelTimeout := func(c *console) string {
		t.Helper()
		code, out := do(c, "GET", "/api/admin/config", nil)
		if code != 200 {
			t.Fatalf("config read %d", code)
		}
		models, _ := out["models"].([]any)
		for _, raw := range models {
			if m, _ := raw.(map[string]any); m["id"] == "public" {
				timeout, _ := m["request_timeout"].(string)
				return timeout
			}
		}
		return ""
	}

	// 1. N-1 alone: schema, a console write and usage.
	old := start(previous, "N-1")
	ready(old, "N-1")
	oldConsole := login(old)
	if code := saveModel(oldConsole, "41s"); code != 200 {
		t.Fatalf("N-1 model save %d", code)
	}
	for i := 0; i < 3; i++ {
		if code := chat(old); code != 200 {
			t.Fatalf("N-1 chat %d", code)
		}
	}
	db, err := pgx.Connect(ctx, dbURL)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(ctx)
	var oldLatest int
	if err := db.QueryRow(ctx, `SELECT max(version) FROM gateway_schema_migrations WHERE version NOT IN (193, 194)`).Scan(&oldLatest); err != nil {
		t.Fatal(err)
	}

	// 2. N joins while N-1 serves, and migrates.
	next := start(current, "N")
	ready(next, "N")
	var newLatest int
	if err := db.QueryRow(ctx, `SELECT max(version) FROM gateway_schema_migrations WHERE version NOT IN (193, 194)`).Scan(&newLatest); err != nil {
		t.Fatal(err)
	}
	if newLatest <= oldLatest {
		t.Fatalf("N applied no migration: N-1 at %d, N at %d", oldLatest, newLatest)
	}
	t.Logf("schema: N-1 %d, N %d", oldLatest, newLatest)

	// 3. N-1, still running, serves inference, reads and its writes.
	for i := 0; i < 2; i++ {
		if code := chat(old); code != 200 {
			t.Fatalf("N-1 chat after the upgrade %d", code)
		}
	}
	if got := modelTimeout(oldConsole); got != "41s" {
		t.Fatalf("N-1 read after the upgrade: %q", got)
	}
	// Nothing else wrote since N-1's last save, so its write must succeed.
	if code := saveModel(oldConsole, "42s"); code != 200 {
		t.Fatalf("N-1 write after the upgrade %d", code)
	}

	// 4. N reads what N-1 wrote, and writes.
	newConsole := login(next)
	// N sees N-1's last write once its control refresh ran.
	deadline := time.Now().Add(30 * time.Second)
	for modelTimeout(newConsole) != "42s" && time.Now().Before(deadline) {
		time.Sleep(250 * time.Millisecond)
	}
	if got := modelTimeout(newConsole); got != "42s" {
		t.Fatalf("N read of N-1's model: %q", got)
	}
	if code := chat(next); code != 200 {
		t.Fatalf("N chat %d", code)
	}
	// N-1's write moved the configuration version; N answers 409 until its
	// control refresh sees it, as for any two replicas.
	saved := 0
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(250 * time.Millisecond) {
		if saved = saveModel(newConsole, "43s"); saved != 409 {
			break
		}
	}
	if saved != 200 {
		t.Fatalf("N model save %d", saved)
	}

	// 5. A restarted N-1 refuses the newer schema at boot.
	_ = old.cmd.Process.Kill()
	<-old.done
	restarted := start(previous, "N-1 restart")
	select {
	case err := <-restarted.done:
		if err == nil {
			t.Fatal("N-1 booted against a newer schema")
		}
		if !strings.Contains(restarted.logs.String(), "newer than this binary supports") {
			t.Fatalf("N-1 refused without the schema reason:\n%s", restarted.logs.String())
		}
	case <-time.After(60 * time.Second):
		t.Fatalf("N-1 neither refused nor exited:\n%s", restarted.logs.String())
	}

	// 6. Nothing lost.
	var override string
	if err := db.QueryRow(ctx, `SELECT body->>'request_timeout' FROM gateway_model_overrides WHERE id='public'`).Scan(&override); err != nil || override != "43s" {
		t.Fatalf("model override %q %v", override, err)
	}
	deadline = time.Now().Add(15 * time.Second)
	for {
		var events int
		if err := db.QueryRow(ctx, `SELECT count(*) FROM gateway_usage_events WHERE model='public'`).Scan(&events); err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		calls := upstreamCalls
		mu.Unlock()
		if events == 6 && calls == 6 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("usage events %d for %d provider calls", events, calls)
		}
		time.Sleep(200 * time.Millisecond)
	}
	var audits int
	if err := db.QueryRow(ctx, `SELECT count(*) FROM gateway_control_audit WHERE action='model.upsert' AND target_id='public'`).Scan(&audits); err != nil || audits < 2 {
		t.Fatalf("audit rows %d %v", audits, err)
	}
	_ = next.cmd.Process.Signal(os.Interrupt)
	select {
	case <-next.done:
	case <-time.After(30 * time.Second):
		t.Fatal("N did not stop on interrupt")
	}
}
