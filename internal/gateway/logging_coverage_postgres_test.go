package gateway

import (
	"fmt"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/gatewaytest"
)

// Exercise an actual configured PostgreSQL pool failing at an administrative
// action boundary, rather than certifying it with a nil repository alone.
func TestLoggingCoverageClosedPostgresPoolKeepsRequestJourney(t *testing.T) {
	f := newRotationFixture(t)
	s := f.server
	s.base.Features["feature_management"] = true
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["feature_management"] = true })
	logger, logs := gatewaytest.CaptureLogger()
	s.log = logger
	f.db.Close()
	r := httptest.NewRequest("PUT", "/api/v1/admin/features/request_log_columns", strings.NewReader(fmt.Sprintf(`{"version":%d,"enabled":false}`, s.version.Load())))
	r.Header.Set("Cookie", f.cookie)
	r.Header.Set("X-CSRF-Token", f.csrf)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Request-Id", "failed-admin-request")
	r.Header.Set("traceparent", gatewaytest.TraceparentL8)
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	// Since native MFA every session read consults PostgreSQL, so a
	// failed pool denies the mutation at authentication, before the handler.
	if w.Code != 503 || !strings.Contains(w.Body.String(), "authentication_state_unavailable") {
		t.Fatal("failed pool did not deny the mutation", w.Code, w.Body.String())
	}
	got := logs.One(t, "request_failed")
	if got.Level != slog.LevelError || got.Attrs["status"] != "503" || got.Attrs["code"] != "authentication_state_unavailable" || got.Attrs["error"] == "" || got.Attrs["request_id"] != "failed-admin-request" || got.Attrs["trace_id"] != "4bf92f3577b34da6a3ce929d0e0e4736" || got.Attrs["span_id"] == "" {
		t.Fatal("failure lost cause or correlation", got)
	}
	if len(logs.AtLeast(slog.LevelError)) != 1 {
		t.Fatal("database cause logged more than once", logs.Dump())
	}
}
