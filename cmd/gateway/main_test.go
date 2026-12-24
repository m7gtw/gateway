package main

import (
	"bytes"
	"errors"
	"fmt"
	bundledconfig "github.com/m7gtw/gateway/config"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/testservices"
	"go.yaml.in/yaml/v3"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func envOf(values map[string]string) func(string) string {
	return func(name string) string { return values[name] }
}

// bootFixtureFlags keeps focused boot fixtures independent of optional feature defaults.
func bootFixtureFlags(enabled ...string) string {
	var flags strings.Builder
	for _, f := range config.FeatureCatalog {
		fmt.Fprintf(&flags, "  %s: %t\n", f.ID, slices.Contains(enabled, f.ID))
	}
	return flags.String()
}

// A failed health check says why on stderr instead of a bare exit 1.
func TestHealthcheckSaysWhyItFailed(t *testing.T) {
	ready := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) }))
	defer ready.Close()
	draining := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(503) }))
	defer draining.Close()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closed := "http://" + listener.Addr().String() + "/health/ready"
	_ = listener.Close()

	var stderr bytes.Buffer
	if code := healthcheck(envOf(map[string]string{"GATEWAY_HEALTHCHECK_URL": ready.URL}), &stderr); code != 0 || stderr.Len() != 0 {
		t.Fatalf("ready: %d %q", code, stderr.String())
	}
	stderr.Reset()
	if code := healthcheck(envOf(map[string]string{"GATEWAY_HEALTHCHECK_URL": draining.URL}), &stderr); code != 1 || !strings.Contains(stderr.String(), `"status":503`) || !strings.Contains(stderr.String(), `"msg":"healthcheck_failed"`) {
		t.Fatalf("draining: %d %q", code, stderr.String())
	}
	stderr.Reset()
	if code := healthcheck(envOf(map[string]string{"GATEWAY_HEALTHCHECK_URL": closed}), &stderr); code != 1 || !strings.Contains(stderr.String(), `"msg":"healthcheck_failed"`) || !strings.Contains(stderr.String(), `"code":"refused"`) {
		t.Fatalf("unreachable: %d %q", code, stderr.String())
	}
}

// A startup failure logs its cause, then undoes what was started,
// newest first, once.
func TestStartupFailureLogsAndClosesInReverse(t *testing.T) {
	var out bytes.Buffer
	var order []string
	st := &startup{stderr: io.Discard, log: slog.New(slog.NewJSONHandler(&out, nil))}
	st.started(func() { order = append(order, "exporter") })
	st.started(func() { order = append(order, "database") })
	st.started(func() { order = append(order, "workers") })
	if code := st.fail("database unavailable", errors.New("connection refused")); code != 1 {
		t.Fatalf("exit %d", code)
	}
	st.close()
	if strings.Join(order, ",") != "workers,database,exporter" {
		t.Fatalf("cleanup order %v", order)
	}
	line := out.String()
	if !strings.Contains(line, `"msg":"startup_failed"`) || !strings.Contains(line, `"stage":"database unavailable"`) || !strings.Contains(line, `"error":"connection refused"`) || !strings.Contains(line, `"level":"ERROR"`) {
		t.Fatalf("startup log: %s", line)
	}
	var stderr bytes.Buffer
	early := &startup{stderr: &stderr}
	if code := early.fail("invalid configuration", errors.New("bad yaml")); code != 1 || stderr.String() != "invalid configuration: bad yaml\n" {
		t.Fatalf("before the logger: %d %q", code, stderr.String())
	}
}

func TestRunReportsInvalidConfiguration(t *testing.T) {
	var stdout, stderr bytes.Buffer
	missing := filepath.Join(t.TempDir(), "missing.yaml")
	if code := run(nil, envOf(map[string]string{"GATEWAY_CONFIG": missing}), &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), "invalid configuration:") {
		t.Fatalf("%d %q", code, stderr.String())
	}
}

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}
func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// The shipped profile turns on flags whose validation also needs the database;
// its refusal must name the variable too, not a per-feature reason.
func TestBundledProfileWithoutPostgreSQLNamesTheVariable(t *testing.T) {
	for name, value := range map[string]string{"GATEWAY_CLIENT_KEY_SHA256": strings.Repeat("a", 64), "GATEWAY_UI_ADMIN_SHA256": strings.Repeat("b", 64), "GATEWAY_UI_VIEWER_SHA256": strings.Repeat("c", 64), "GATEWAY_UI_SESSION_KEY": strings.Repeat("d", 64), "GATEWAY_PROVIDER_ENCRYPTION_KEY": strings.Repeat("e", 64), "OPENAI_API_KEY": "sk-synthetic", "GATEWAY_DATABASE_URL": ""} {
		t.Setenv(name, value)
	}
	_, err := loadStartupConfig(envOf(nil))
	if err == nil || !strings.Contains(err.Error(), "PostgreSQL is required: set GATEWAY_DATABASE_URL") {
		t.Fatal("bundled profile refusal does not name the database variable:", err)
	}
}

// Without a database URL the boot stops before opening the database or any
// listener, names the variable it read (the default one or the one the YAML
// declares) and still exports the refusal over OTLP before returning.
func TestRunRefusesToStartWithoutPostgreSQL(t *testing.T) {
	exported := &lockedBuffer{}
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		_, _ = exported.Write(body)
	}))
	defer collector.Close()
	// config.Secret reads the process environment: keep the shell's out.
	t.Setenv("GATEWAY_DATABASE_URL", "")
	for _, declared := range []string{"", "OPERATOR_DATABASE_URL"} {
		if declared != "" {
			t.Setenv(declared, "")
		}
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		address := listener.Addr().String()
		_ = listener.Close()
		t.Setenv("NO_DB_PROVIDER", "synthetic")
		storage := ""
		if declared != "" {
			storage = "storage: {database_url_env: " + declared + "}\n"
		}
		// Reach the independent serving guard after the logger is started.
		// Keep database-backed features out of this particular fixture.
		path := filepath.Join(t.TempDir(), "gateway.yaml")
		raw := fmt.Sprintf(`version: 1
listen: %q
features:
%s%s%s
providers: [{id: provider, protocol: openai, base_url: "http://127.0.0.1:1/v1", api_key_env: NO_DB_PROVIDER}]
models: [{id: public, capabilities: [chat], targets: [{provider: provider, model: exact-model}]}]
`, address, bootFixtureFlags("chat_completions", "otlp_logs"), storage, bootTestKeyYAML())
		if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		stdout, stderr := &lockedBuffer{}, &lockedBuffer{}
		if code := run(nil, envOf(map[string]string{"GATEWAY_CONFIG": path, "OTEL_EXPORTER_OTLP_LOGS_ENDPOINT": collector.URL}), stdout, stderr); code != 1 {
			t.Fatalf("started without PostgreSQL: %d", code)
		}
		want := declared
		if want == "" {
			want = "GATEWAY_DATABASE_URL"
		}
		out := stdout.String() + stderr.String()
		if !strings.Contains(out, "PostgreSQL is required") || !strings.Contains(out, want) {
			t.Fatalf("refusal does not name the database variable: %s", out)
		}
		if conn, err := net.DialTimeout("tcp", address, 200*time.Millisecond); err == nil {
			conn.Close()
			t.Fatal("a listener survived the refused boot")
		}
	}
	if !strings.Contains(exported.String(), "PostgreSQL is required") {
		t.Fatal("the refusal was not exported over OTLP before run returned")
	}
}

func bootTestKeyYAML() string {
	return fmt.Sprintf("keys: [{id: test, team: platform, principal: synthetic, kind: virtual, sha256: %q, allowed_models: [public], scopes: [route:chat]}]", strings.Repeat("c", 64))
}

// bootDatabase is the owned PostgreSQL a full boot needs: the gateway never
// starts without one. Without it the test is skipped.
func bootDatabase(t *testing.T) string {
	t.Helper()
	dsn := testservices.Database(t)
	return dsn
}

// A failure after the logger and the background workers started is
// logged, exported (the OTLP log exporter is flushed before run returns) and
// the workers are stopped; main then exits 1. Before, os.Exit skipped all of it.
func TestRunStartupFailureIsFlushedBeforeExit(t *testing.T) {
	t.Setenv("GATEWAY_DATABASE_URL", bootDatabase(t))
	previous := slog.Default()
	defer slog.SetDefault(previous)
	exported := &lockedBuffer{}
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		_, _ = exported.Write(body)
	}))
	defer collector.Close()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	_ = listener.Close()
	t.Setenv("STARTUP_REVIEW_PROVIDER", "synthetic")
	path := filepath.Join(t.TempDir(), "gateway.yaml")
	config := fmt.Sprintf(`version: 1
listen: %q
features: {otlp_logs: true, otlp_traces: true, chat_completions: true}
%s
providers: [{id: provider, protocol: openai, base_url: "http://127.0.0.1:1/v1", api_key_env: STARTUP_REVIEW_PROVIDER}]
models: [{id: public, capabilities: [chat], targets: [{provider: provider, model: exact-model}]}]
`, address, bootTestKeyYAML())
	if err := os.WriteFile(path, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	stdout, stderr := &lockedBuffer{}, &lockedBuffer{}
	done := make(chan int, 1)
	go func() {
		done <- run(nil, envOf(map[string]string{"GATEWAY_CONFIG": path, "OTEL_EXPORTER_OTLP_LOGS_ENDPOINT": collector.URL, "OTEL_EXPORTER_OTLP_TRACES_ENDPOINT": "synthetic-invalid"}), stdout, stderr)
	}()
	select {
	case code := <-done:
		if code != 1 {
			t.Fatalf("exit %d: %s %s", code, stdout.String(), stderr.String())
		}
	case <-time.After(15 * time.Second):
		t.Fatal("startup failure did not return")
	}
	if !strings.Contains(stdout.String(), `"msg":"startup_failed"`) || !strings.Contains(stdout.String(), "telemetry.otlp.traces_endpoint") {
		t.Fatalf("stdout: %s stderr: %s", stdout.String(), stderr.String())
	}
	if !strings.Contains(exported.String(), "startup_failed") {
		t.Fatalf("failure not exported before exit: %q", exported.String())
	}
}

// Net/http's own messages go to the structured log.
func TestHTTPServerErrorLogIsStructured(t *testing.T) {
	var out bytes.Buffer
	server := newHTTPServer("127.0.0.1:0", http.NotFoundHandler(), httpOptions{ReadTimeout: time.Second}, slog.New(slog.NewJSONHandler(&out, nil)))
	server.ErrorLog.Printf("http: TLS handshake error from %s: %v", "127.0.0.1:1", io.EOF)
	if line := out.String(); !strings.Contains(line, `"level":"WARN"`) || !strings.Contains(line, "TLS handshake error") {
		t.Fatalf("server log: %s", line)
	}
}

func bundledOperatorEnvironment(t *testing.T) {
	t.Helper()
	for name, value := range map[string]string{
		"GATEWAY_UI_ADMIN_SHA256": strings.Repeat("a", 64), "GATEWAY_UI_VIEWER_SHA256": strings.Repeat("b", 64), "GATEWAY_UI_SESSION_KEY": strings.Repeat("s", 64), "GATEWAY_CLIENT_KEY_SHA256": strings.Repeat("c", 64), "GATEWAY_PROVIDER_ENCRYPTION_KEY": strings.Repeat("e", 64), "OPENAI_API_KEY": "synthetic-unused-provider-key", "GATEWAY_DATABASE_URL": "postgres://unused:unused@127.0.0.1:1/unused?sslmode=disable",
	} {
		t.Setenv(name, value)
	}
}

func TestBundledStartupUsesEditionProfileAndExplicitFilesRemainStrict(t *testing.T) {
	bundledOperatorEnvironment(t)
	t.Chdir(t.TempDir())
	if err := os.Mkdir("config", 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("config/gateway.yaml", []byte("invalid: ["), 0600); err != nil {
		t.Fatal(err)
	}
	c, err := loadStartupConfig(envOf(nil))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := config.BundledProfileYAML(bundledconfig.YAML())
	if err != nil {
		t.Fatal(err)
	}
	expected, err := config.LoadRaw(raw)
	if err != nil {
		t.Fatal(err)
	}
	if c.DocsSite.Dir != "" || fmt.Sprint(c.Features) != fmt.Sprint(expected.Features) {
		t.Fatal("bundled selection/profile or docs mode")
	}
	for _, path := range []string{"config/gateway.yaml", "missing.yaml"} {
		if _, err := loadStartupConfig(envOf(map[string]string{"GATEWAY_CONFIG": path})); err == nil {
			t.Fatal("explicit invalid/missing path fell back")
		}
	}
	copy := bundledconfig.YAML()
	copy[0] = 'X'
	if bundledconfig.YAML()[0] == 'X' {
		t.Fatal("bundled bytes aliased")
	}
	// A missing credential is never manufactured: without its digest the
	// declared client key authenticates nothing, and without the session
	// key the console remains inactive.
	t.Setenv("GATEWAY_CLIENT_KEY_SHA256", "")
	c, err = loadStartupConfig(envOf(nil))
	if err != nil || len(c.Keys) != 1 || c.Keys[0].SHA256 != "" || len(c.KeysMissingCredential()) != 1 {
		t.Fatal("a declared key without its digest must load without a credential", err)
	}
	t.Setenv("GATEWAY_UI_SESSION_KEY", "")
	if c, err := loadStartupConfig(envOf(nil)); err != nil || c.Features["ui"] || c.FeatureRequirements()["ui"].Detail == "" {
		t.Fatal("the console must wait for a session credential", err)
	}
}

// The image and the chart load these files explicitly. Neither
// the binary nor the image carries the documentation site, so a
// shipped directory would answer 503; the address is the published site at
// m7gtw.com/docs, and both keys are declared so operators find them.
func TestShippedProfilesDeclareTheSeparateDocsSite(t *testing.T) {
	for _, path := range []string{"../../config/gateway.yaml", "../../deploy/helm/gateway/files/gateway.yaml"} {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var profile struct {
			DocsSite *config.DocsSite `yaml:"docs_site"`
		}
		if err := yaml.Unmarshal(raw, &profile); err != nil {
			t.Fatal(path, err)
		}
		if profile.DocsSite == nil || profile.DocsSite.Dir != "" || profile.DocsSite.URL != "https://m7gtw.com/docs/" || profile.DocsSite.Validate() != nil || !strings.Contains(string(raw), "\n  url: \"https://m7gtw.com/docs/\"\n  dir: \"\"\n") {
			t.Fatal(path, "must declare docs_site.url as https://m7gtw.com/docs/ and docs_site.dir empty")
		}
	}
}

func TestBundledHealthcheckUsesRawProfileWithoutResolvingSecrets(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("GATEWAY_CLIENT_KEY_SHA256", "")
	t.Setenv("GATEWAY_UI_ADMIN_SHA256", "")
	t.Setenv("GATEWAY_UI_SESSION_KEY", "")
	target, err := healthcheckURL(envOf(nil))
	if err != nil || target != "http://127.0.0.1:8080/health/ready" {
		t.Fatalf("bundled secret-independent probe %q %v", target, err)
	}
	if _, err := healthcheckURL(envOf(map[string]string{"GATEWAY_CONFIG": "missing.yaml"})); err == nil {
		t.Fatal("explicit probe path fell back")
	}
	if target, err := healthcheckURL(envOf(map[string]string{"GATEWAY_CONFIG": "missing.yaml", "GATEWAY_HEALTHCHECK_URL": "http://127.0.0.1:1234/health/ready"})); err != nil || target != "http://127.0.0.1:1234/health/ready" {
		t.Fatal("standalone direct override lost precedence")
	}
}
