package deploytest

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// The pinned PostgreSQL of the deployment guide (as scripts/certify-runtime.py).
const pyGuardPostgres = "postgres:16.15-alpine@sha256:0cefaabd882e42bcb2a2f3dc56d3ce4770560ba62fd7f197f1a2e008fd5731ab"

// TestPythonGuardrailExampleOverGenericAPI builds the Python example
// (extensions/examples/python-guardrail) into an image, runs it in
// containers and puts the real gateway binary in front of it through
// provider.type: generic_api. It checks deny, redact, allow, a
// service slower than the gateway's check timeout and a stopped service,
// each failure both with on_error: block and with on_error: allow. Since
// The redaction reaches the provider unchanged without
// apply_redactions and redacted with it, on the request and on the answer,
// and a guardrail's own timeout cuts a slow check.
//
// Opt-in: it needs Docker and builds images, so the hermetic gate skips it
// unless GATEWAY_TEST_PYTHON_GUARDRAIL=1. Every container, volume and image
// it creates is named cc-py-guard-* and removed at the end.
func TestPythonGuardrailExampleOverGenericAPI(t *testing.T) {
	if os.Getenv("GATEWAY_TEST_PYTHON_GUARDRAIL") != "1" {
		t.Skip("set GATEWAY_TEST_PYTHON_GUARDRAIL=1 to build and run the Python guardrail example in Docker")
	}
	if _, err := exec.LookPath("docker"); err != nil {
		t.Fatal("docker is required")
	}
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	suffix := randomHex(t, 4)
	image := "cc-py-guard-pyguard:" + suffix
	names := map[string]string{"pg": "cc-py-guard-pg-" + suffix, "guard": "cc-py-guard-pyguard-" + suffix, "slow": "cc-py-guard-pyguard-slow-" + suffix}
	docker := func(args ...string) (string, error) {
		out, err := exec.Command("docker", args...).CombinedOutput()
		return strings.TrimSpace(string(out)), err
	}
	t.Cleanup(func() {
		for _, name := range names {
			_, _ = docker("rm", "-f", "-v", name)
		}
		_, _ = docker("rmi", "-f", image)
	})
	if out, err := docker("build", "-q", "-t", image, "-f", filepath.Join(root, "extensions/examples/python-guardrail/Containerfile"), filepath.Join(root, "extensions/examples/python-guardrail")); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	guardKey := randomHex(t, 16)
	run := func(name string, env ...string) string {
		args := []string{"run", "-d", "--name", name, "-p", "127.0.0.1::8080", "-e", "GUARD_API_KEY"}
		for _, e := range env {
			args = append(args, "-e", e)
		}
		cmd := exec.Command("docker", append(args, image)...)
		cmd.Env = append(os.Environ(), "GUARD_API_KEY="+guardKey)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("run %s: %v\n%s", name, err, out)
		}
		port, err := docker("port", name, "8080/tcp")
		if err != nil {
			t.Fatal(port, err)
		}
		return "http://" + strings.Split(port, "\n")[0]
	}
	guardURL := run(names["guard"])
	slowURL := run(names["slow"], "GUARD_DELAY_SECONDS=7")
	pgPassword := randomHex(t, 16)
	if out, err := docker("run", "-d", "--name", names["pg"], "-e", "POSTGRES_PASSWORD="+pgPassword, "-e", "POSTGRES_DB=gw", "-p", "127.0.0.1::5432", pyGuardPostgres); err != nil {
		t.Fatalf("postgres: %v\n%s", err, out)
	}
	pgPort, err := docker("port", names["pg"], "5432/tcp")
	if err != nil {
		t.Fatal(pgPort, err)
	}
	waitFor(t, "postgres", 60*time.Second, func() bool {
		_, err := docker("exec", names["pg"], "pg_isready", "-U", "postgres", "-d", "gw")
		return err == nil
	})
	for _, base := range []string{guardURL, slowURL} {
		waitFor(t, "guardrail health", 30*time.Second, func() bool {
			resp, err := http.Get(base + "/health")
			if err == nil {
				resp.Body.Close()
			}
			return err == nil && resp.StatusCode == 200
		})
	}
	// The Docker health check passes too.
	waitFor(t, "container health", 40*time.Second, func() bool {
		status, _ := docker("inspect", "-f", "{{.State.Health.Status}}", names["guard"])
		return status == "healthy"
	})

	// The service answers the generic guardrail API contract directly.
	direct := func(key string, texts ...string) (int, map[string]any) {
		body, _ := json.Marshal(map[string]any{"input_type": "request", "texts": texts, "request_data": map[string]string{}, "model": "m", "call_id": "c", "trace_id": "t"})
		req, _ := http.NewRequest("POST", guardURL+"/check", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("x-api-key", key)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}
	if code, out := direct(guardKey, "see TCK-1234 and TCK-99", "plain"); code != 200 || out["action"] != "GUARDRAIL_INTERVENED" || fmt.Sprint(out["texts"]) != "[see [TICKET] and TCK-99 plain]" {
		t.Fatal("redact", code, out)
	}
	if code, out := direct(guardKey, "status of Project Bluebird"); code != 200 || out["action"] != "BLOCKED" {
		t.Fatal("deny", code, out)
	}
	if code, out := direct(guardKey, "hello"); code != 200 || out["action"] != "NONE" {
		t.Fatal("allow", code, out)
	}
	if code, _ := direct("wrong", "hello"); code != 401 {
		t.Fatal("wrong key accepted", code)
	}

	// The real gateway binary, with a fake provider in this process.
	var mu sync.Mutex
	var upstream []string
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		upstream = append(upstream, string(b))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		// A request that asks for it gets an answer with a ticket in it, for
		// the output stage.
		content := "ok"
		if strings.Contains(string(b), "ECHO") {
			content = "ticket TCK-7777 is closed"
		}
		w.Write([]byte(`{"id":"x","object":"chat.completion","model":"upstream","choices":[{"index":0,"message":{"role":"assistant","content":"` + content + `"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`))
	}))
	defer provider.Close()
	dir := t.TempDir()
	binary := filepath.Join(dir, "gateway")
	build := exec.Command(filepath.Join(runtime.GOROOT(), "bin", "go"), "build", "-o", binary, "./cmd/gateway")
	build.Dir = root
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build gateway: %v\n%s", err, out)
	}
	listen := freeAddr(t)
	guardrail := func(id, model, endpoint, onError string, extra ...string) string {
		return fmt.Sprintf(`  - id: %s
    name: Python guardrail %s
    mode: block
    models: [%s]
    provider:
      type: generic_api
      endpoint: %s/check
      api_key_env: TEST_GUARD_KEY
      on_error: %s
`, id, id, model, endpoint, onError) + strings.Join(extra, "")
	}
	models := []string{"guarded", "guarded-open", "slow-block", "slow-allow", "redacting", "redacting-out", "slow-short"}
	var cfg strings.Builder
	fmt.Fprintf(&cfg, `version: 1
listen: %q
features:
  chat_completions: true
  guardrails: true
storage:
  database_url_env: PY_GUARD_DATABASE_URL
  database:
    tls:
      mode: disable
keys:
  - id: py-guard-client
    principal: py-guard-client
    team: py-guard-team
    kind: service_account
    sha256_env: PY_GUARD_CLIENT_HASH
    allowed_models: [%s]
    scopes: ["route:models", "route:chat"]
providers:
  - id: mock
    protocol: openai
    base_url: %s/v1
    api_key_env: PY_GUARD_MOCK_KEY
models:
`, listen, strings.Join(models, ", "), provider.URL)
	for _, m := range models {
		fmt.Fprintf(&cfg, "  - id: %s\n    capabilities: [chat]\n    targets: [{provider: mock, model: upstream}]\n", m)
	}
	cfg.WriteString("guardrails:\n")
	cfg.WriteString(guardrail("py", "guarded", guardURL, "block"))
	cfg.WriteString(guardrail("py-open", "guarded-open", guardURL, "allow"))
	cfg.WriteString(guardrail("slow-block", "slow-block", slowURL, "block"))
	cfg.WriteString(guardrail("slow-allow", "slow-allow", slowURL, "allow"))
	cfg.WriteString(guardrail("redacting", "redacting", guardURL, "block", "      apply_redactions: true\n"))
	cfg.WriteString(guardrail("redacting-out", "redacting-out", guardURL, "block", "      apply_redactions: true\n", "    stages: [input, output]\n"))
	cfg.WriteString(guardrail("slow-short", "slow-short", slowURL, "block", "      timeout: 1s\n"))
	configPath := filepath.Join(dir, "gateway.yaml")
	if err := os.WriteFile(configPath, []byte(cfg.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	client := randomHex(t, 24)
	hash := sha256.Sum256([]byte(client))
	env := append(os.Environ(), "GATEWAY_CONFIG="+configPath, "PY_GUARD_DATABASE_URL=postgres://postgres:"+pgPassword+"@"+pgPort+"/gw?sslmode=disable",
		"PY_GUARD_CLIENT_HASH="+hex.EncodeToString(hash[:]), "PY_GUARD_MOCK_KEY=mock-key", "TEST_GUARD_KEY="+guardKey)
	validate := exec.Command(binary, "validate")
	validate.Env = env
	if out, err := validate.CombinedOutput(); err != nil {
		t.Fatalf("validate: %v\n%s", err, out)
	}
	var logs bytes.Buffer
	gw := exec.Command(binary)
	gw.Env = env
	gw.Stdout, gw.Stderr = &logs, &logs
	if err := gw.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = gw.Process.Kill()
		_ = gw.Wait()
		if t.Failed() {
			t.Log(logs.String())
		}
	}()
	base := "http://" + listen
	waitFor(t, "gateway ready", 90*time.Second, func() bool {
		resp, err := http.Get(base + "/health/ready")
		if err == nil {
			resp.Body.Close()
		}
		return err == nil && resp.StatusCode == 200
	})
	chat := func(model, text string) (int, string) {
		body, _ := json.Marshal(map[string]any{"model": model, "messages": []map[string]string{{"role": "user", "content": text}}})
		req, _ := http.NewRequest("POST", base+"/v1/chat/completions", bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+client)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	last := func() string {
		mu.Lock()
		defer mu.Unlock()
		if len(upstream) == 0 {
			return ""
		}
		return upstream[len(upstream)-1]
	}
	for _, model := range []string{"guarded", "guarded-open"} {
		if code, body := chat(model, "hello"); code != 200 {
			t.Fatal(model, "allow", code, body)
		}
		if code, body := chat(model, "status of Project Bluebird"); code != 400 || !strings.Contains(body, "guardrail_blocked") {
			t.Fatal(model, "deny", code, body)
		}
		// The service redacts in its answer (checked above); without
		// apply_redactions the redaction is advice, so the request goes on
		// unchanged.
		if code, body := chat(model, "see TCK-1234 please"); code != 200 || !strings.Contains(last(), "TCK-1234") {
			t.Fatal(model, "redact", code, body, last())
		}
	}
	// With apply_redactions the service's texts reach the
	// provider, and BLOCKED still blocks.
	if code, body := chat("redacting", "see TCK-1234 please"); code != 200 || strings.Contains(last(), "TCK-1234") || !strings.Contains(last(), "see [TICKET] please") {
		t.Fatal("applied redaction", code, body, last())
	}
	if code, body := chat("redacting", "status of Project Bluebird"); code != 400 || !strings.Contains(body, "guardrail_blocked") {
		t.Fatal("applied deny", code, body)
	}
	// On the output stage the answer's text is redacted too; without the
	// option the answer goes out as the provider wrote it.
	if code, body := chat("redacting-out", "ECHO TCK-1234"); code != 200 || strings.Contains(body, "TCK-7777") || !strings.Contains(body, "ticket [TICKET] is closed") || strings.Contains(last(), "TCK-1234") {
		t.Fatal("applied output redaction", code, body, last())
	}
	if code, body := chat("guarded", "ECHO"); code != 200 || !strings.Contains(body, "TCK-7777") {
		t.Fatal("advisory answer", code, body)
	}
	// Slower than the gateway's 5 s check timeout: on_error decides.
	started := time.Now()
	if code, body := chat("slow-block", "hello"); code != 503 || time.Since(started) > 7*time.Second {
		t.Fatal("timeout with on_error block", code, body, time.Since(started))
	}
	if code, body := chat("slow-allow", "hello"); code != 200 {
		t.Fatal("timeout with on_error allow", code, body)
	}
	// A guardrail's own timeout cuts the check sooner.
	started = time.Now()
	if code, body := chat("slow-short", "hello"); code != 503 || time.Since(started) > 3*time.Second {
		t.Fatal("guardrail timeout", code, body, time.Since(started))
	}
	// The service is down: on_error decides again.
	if out, err := docker("stop", "-t", "5", names["guard"]); err != nil {
		t.Fatal(out, err)
	}
	if code, body := chat("guarded", "hello"); code != 503 {
		t.Fatal("down with on_error block", code, body)
	}
	if code, body := chat("guarded-open", "hello"); code != 200 {
		t.Fatal("down with on_error allow", code, body)
	}
	// The gateway logs never carry the checked text.
	if strings.Contains(logs.String(), "Bluebird") || strings.Contains(logs.String(), "TCK-1234") || strings.Contains(logs.String(), "TCK-7777") || strings.Contains(logs.String(), "[TICKET]") {
		t.Fatal("checked text reached the gateway log")
	}
	// The applied redactions were audited by count and guardrail only.
	if !strings.Contains(logs.String(), `"guardrail_redaction_applied"`) || !strings.Contains(logs.String(), `"guardrail_id":"redacting-out"`) {
		t.Fatal("redaction not audited", logs.String())
	}
}

func randomHex(t *testing.T, n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b)
}

func freeAddr(t *testing.T) string {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().String()
}

func waitFor(t *testing.T, what string, limit time.Duration, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(limit)
	for time.Now().Before(deadline) {
		if ok() {
			return
		}
		time.Sleep(250 * time.Millisecond)
	}
	t.Fatalf("%s not reached within %s", what, limit)
}
