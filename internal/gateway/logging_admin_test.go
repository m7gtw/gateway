package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/gatewaytest"
	"github.com/m7gtw/gateway/internal/telemetry"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
)

type loggingTestBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *loggingTestBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}
func (b *loggingTestBuffer) String() string { b.mu.Lock(); defer b.mu.Unlock(); return b.b.String() }
func loggingTestController(s *Server) (*slog.LevelVar, *loggingTestBuffer) {
	v := new(slog.LevelVar)
	b := new(loggingTestBuffer)
	s.log = telemetry.WithContextLogger(slog.New(slog.NewJSONHandler(b, &slog.HandlerOptions{Level: v})))
	s.SetLoggingLevelController(v)
	return v, b
}

type loggingBlockedResponse struct {
	header           http.Header
	entered, release chan struct{}
	once             sync.Once
}

func (w *loggingBlockedResponse) Header() http.Header { return w.header }
func (w *loggingBlockedResponse) WriteHeader(int)     {}
func (w *loggingBlockedResponse) Write(p []byte) (int, error) {
	w.once.Do(func() { close(w.entered) })
	<-w.release
	return len(p), nil
}

func TestLoggingManagementPostgresGuardsCASReplicaAndActualThreshold(t *testing.T) {
	db, url := isolatedPostgresStore(t)
	ctx := context.Background()
	one, cookie := adminFixture(t)
	one.base.Features["logging_management"], one.base.Features["feature_management"] = true, true
	one.base.Storage.DatabaseURLEnv = "TEST_LOGGING_RUNTIME_DATABASE"
	t.Setenv("TEST_LOGGING_RUNTIME_DATABASE", url)
	var err error
	one.base.Logging, err = poolLoadedFixture(t, 512).Logging.CaptureLevel("info")
	if err != nil {
		t.Fatal(err)
	}
	one.SetStore(db, 0)
	first, out := loggingTestController(one)
	two := New(one.base, nil)
	two.SetStore(db, 0)
	second, other := loggingTestController(two)
	originalGlobal := slog.Default()
	for _, s := range []*Server{one, two} {
		if err := s.RefreshControl(ctx); err != nil {
			t.Fatal(err)
		}
	}
	boot := one.base.Logging.Settings()
	csrf := strings.Split(cookie, ".")[1]
	write := func(s *Server, method, body, token, rid string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "/api/v1/admin/logging", strings.NewReader(body))
		r.Header.Set("Cookie", cookie)
		r.Header.Set("X-CSRF-Token", token)
		r.Header.Set("X-Request-Id", rid)
		r.Header.Set("traceparent", gatewaytest.TraceparentL8)
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	version := one.version.Load()
	valid := func(v int64, level string) string { return fmt.Sprintf(`{"version":%d,"level":%q}`, v, level) }
	for _, body := range []string{valid(version, "INFO"), valid(version, "debug"), `{"version":0,"level":null}`, `{"version":0,"Level":"warn"}`, `{"Version":0,"level":"warn"}`, `{"version":0,"level":"warn","level":"error"}`, `{"version":0,"level":"warn"}{}`, `{"version":0,"level":"warn","extra":1}`, `{"version":0,"level":1}`, `{"version":null,"level":"warn"}`} {
		if got := write(one, "PUT", body, csrf, "logging-invalid"); got.Code != 400 {
			t.Fatalf("invalid JSON status=%d", got.Code)
		}
	}
	if got := write(one, "PUT", valid(version, "warn"), "wrong", "logging-csrf"); got.Code != 403 {
		t.Fatal("CSRF accepted")
	}
	if one.version.Load() != version || first.Level() != slog.LevelInfo {
		t.Fatal("invalid request mutated current logging")
	}
	var wg sync.WaitGroup
	codes := make(chan int, 2)
	for i, s := range []*Server{one, two} {
		wg.Add(1)
		go func(i int, s *Server) {
			defer wg.Done()
			codes <- write(s, "PUT", valid(version, "warn"), csrf, fmt.Sprintf("logging-race-%d", i)).Code
		}(i, s)
	}
	wg.Wait()
	close(codes)
	counts := map[int]int{}
	for code := range codes {
		counts[code]++
	}
	if counts[204] != 1 || counts[409] != 1 {
		t.Fatalf("CAS verdicts=%v", counts)
	}
	for _, s := range []*Server{one, two} {
		if err := s.RefreshControl(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if first.Level() != slog.LevelWarn || second.Level() != slog.LevelWarn {
		t.Fatal("replica threshold mismatch")
	}
	one.log.Info("logging-info-hidden")
	one.log.Warn("logging-warn-kept")
	one.log.Error("logging-error-kept")
	if strings.Contains(out.String(), "logging-info-hidden") || !strings.Contains(out.String(), "logging-warn-kept") || !strings.Contains(out.String(), "logging-error-kept") {
		t.Fatal("actual threshold was not applied")
	}
	if strings.Contains(other.String(), "logging-warn-kept") || slog.Default() != originalGlobal {
		t.Fatal("controller changed another logger/process global")
	}
	if !reflect.DeepEqual(boot, one.config.Load().Logging.Settings()) || one.base.Logging.RuntimeOverride() != nil {
		t.Fatal("startup/YAML baseline changed")
	}
	get := adminGet(one, "/api/v1/admin/logging", cookie)
	if get.Code != 200 || get.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatal("logging read unavailable")
	}
	var snapshot struct {
		Override  *string
		Effective struct {
			Level  string
			Source *string
		}
		Applied struct {
			Level  *string
			Source *string
		}
		Restart bool `json:"restart_required"`
	}
	if json.Unmarshal(get.Body.Bytes(), &snapshot) != nil || snapshot.Override == nil || *snapshot.Override != "warn" || snapshot.Restart || snapshot.Applied.Level == nil || *snapshot.Applied.Level != "warn" || snapshot.Applied.Source == nil || *snapshot.Applied.Source != "console" {
		t.Fatal("current vs applied contract")
	}
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	before := one.config.Load()
	beforeVersion := one.version.Load()
	if _, err := conn.Exec(ctx, `UPDATE gateway_logging_override SET level='private-corrupt-level' WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	if err := one.RefreshControl(ctx); err == nil || strings.Contains(err.Error(), "private-corrupt-level") || one.config.Load() != before || one.version.Load() != beforeVersion || first.Level() != slog.LevelWarn {
		t.Fatal("corrupt snapshot changed active threshold/config or leaked")
	}
	if _, err := conn.Exec(ctx, `UPDATE gateway_logging_override SET level='warn' WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	off := false
	v, err := db.SetFeatureOverride(ctx, "logging_management", &off, beforeVersion, "logging-off")
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []*Server{one, two} {
		if err := s.RefreshControl(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if first.Level() != slog.LevelInfo || second.Level() != slog.LevelInfo || adminGet(one, "/api/v1/admin/logging", cookie).Code != 404 {
		t.Fatal("flag off did not restore baseline/hide editor")
	}
	on := true
	if _, err = db.SetFeatureOverride(ctx, "logging_management", &on, v, "logging-on"); err != nil {
		t.Fatal(err)
	}
	if err := one.RefreshControl(ctx); err != nil || first.Level() != slog.LevelWarn {
		t.Fatal("saved override lost on re-enable")
	}
	version = one.version.Load()
	if got := write(one, "DELETE", fmt.Sprintf(`{"version":%d,"level":null}`, version), csrf, "logging-invalid-delete"); got.Code != 400 {
		t.Fatal("DELETE extra member accepted")
	}
	if got := write(one, "DELETE", fmt.Sprintf(`{"version":%d}`, version), csrf, "logging-revert"); got.Code != 204 {
		t.Fatalf("revert=%d %s", got.Code, got.Body.String())
	}
	if first.Level() != slog.LevelInfo || one.config.Load().Logging.RuntimeOverride() != nil || !reflect.DeepEqual(boot, one.config.Load().Logging.Settings()) {
		t.Fatal("revert lost base/boot")
	}
	version = one.version.Load()
	accepted := one.config.Load()
	first.Set(slog.LevelDebug)
	if err := one.RefreshControl(ctx); err != nil || first.Level() != slog.LevelInfo || one.config.Load() != accepted || one.version.Load() != version {
		t.Fatal("unchanged-version refresh did not reconcile its owned minimum without mutating snapshot/version")
	}
	divergent := adminGet(one, "/api/v1/admin/logging", cookie)
	if divergent.Code != 200 || !strings.Contains(divergent.Body.String(), `"applied":{"level":"info","source":"default"}`) {
		t.Fatal("resynchronized controller did not report its accepted source")
	}

	one.SetLoggingLevelController(nil)
	before = one.config.Load()
	for _, method := range []string{"PUT", "DELETE"} {
		body := valid(version, "error")
		if method == "DELETE" {
			body = fmt.Sprintf(`{"version":%d}`, version)
		}
		requestID := "logging-no-controller-" + strings.ToLower(method)
		got := write(one, method, body, csrf, requestID)
		if got.Code != 503 || !strings.Contains(got.Body.String(), "logging_controller_unavailable") {
			t.Fatal("unowned controller mutation accepted")
		}
		failures, errorsLogged := 0, 0
		for _, line := range strings.Split(out.String(), "\n") {
			var event map[string]any
			if json.Unmarshal([]byte(line), &event) != nil || event["request_id"] != requestID {
				continue
			}
			if event["level"] == "ERROR" {
				errorsLogged++
			}
			if event["msg"] != "request_failed" {
				continue
			}
			failures++
			spanID, spanOK := event["span_id"].(string)
			if !spanOK || len(spanID) != 16 {
				t.Fatal("failure span correlation missing")
			}
			if event["level"] != "ERROR" || event["code"] != "logging_controller_unavailable" || event["status"] != float64(503) || event["trace_id"] != "4bf92f3577b34da6a3ce929d0e0e4736" || event["span_id"] == "" || event["error"] != "owned runtime logging controller unavailable" || event["route"] != method+" /api/admin/logging" {
				t.Fatal("unowned controller failure lost cause/correlation/route")
			}
		}
		if failures != 1 || errorsLogged != 1 {
			t.Fatal("unowned controller failure was not logged exactly once")
		}
	}
	get = adminGet(one, "/api/v1/admin/logging", cookie)
	if get.Code != 200 || !strings.Contains(get.Body.String(), `"applied":{"level":null,"source":null}`) || one.version.Load() != version || one.config.Load() != before {
		t.Fatal("unknown controller manufactured applied state")
	}
	blocked := &loggingBlockedResponse{header: make(http.Header), entered: make(chan struct{}), release: make(chan struct{})}
	request := httptest.NewRequest("GET", "/api/v1/admin/logging", nil)
	request.Header.Set("Cookie", cookie)
	done := make(chan struct{})
	go func() { defer close(done); one.Handler().ServeHTTP(blocked, request) }()
	<-blocked.entered
	free := one.controlMu.TryLock()
	if free {
		one.controlMu.Unlock()
	}
	close(blocked.release)
	<-done
	if !free {
		t.Fatal("logging response I/O retained global control lock")
	}

	var audits int
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM gateway_control_audit WHERE target_id='logging'`).Scan(&audits); err != nil || audits != 2 {
		t.Fatalf("logging audit count=%d err=%v", audits, err)
	}
}

func TestLoggingPermissionMatrixAndNoControllerSource(t *testing.T) {
	for _, role := range []string{"admin", "viewer", "operator", "team_admin", "team_viewer", "user", "unknown"} {
		for _, method := range []string{"GET", "PUT", "DELETE"} {
			r := httptest.NewRequest(method, "/", nil)
			r.Pattern = method + " /api/admin/logging"
			want := role == "admin" || role == "viewer" && method == "GET"
			if consoleRouteAllowed(role, r) != want {
				t.Fatal("logging authorization widened")
			}
		}
	}
	s, _ := adminFixture(t)
	v := new(slog.LevelVar)
	s.SetLoggingLevelController(v)
	if s.config.Load().Logging.EffectiveSource() != nil {
		t.Fatal("uncaptured source invented")
	}
}
