package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/telemetry"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestLoggingBootUncaptured(t *testing.T) {
	s, _ := adminFixture(t)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["boot_settings_view"] = true })
	rows, ok := infrastructureView(s.config.Load(), s.limits)["logging_settings"].([]config.BootSetting)
	if !ok || len(rows) != 1 {
		t.Fatal("missing bounded logging boot row")
	}
	if rows[0].Value != nil || rows[0].Source != nil {
		t.Fatal("custom logger factory invented owned capture")
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["boot_settings_view"] = false })
	if _, exists := infrastructureView(s.config.Load(), s.limits)["logging_settings"]; exists {
		t.Fatal("disabled view leaked logging capture")
	}
}

func TestLoggingBootJSONSeverityAndRequestContext(t *testing.T) {
	for _, level := range []slog.Level{slog.LevelInfo, slog.LevelWarn, slog.LevelError} {
		t.Run(level.String(), func(t *testing.T) {
			s := fixture(t, "http://127.0.0.1:1/v1")
			defer s.CloseIdleConnections()
			var stdout bytes.Buffer
			s.log = telemetry.WithContextLogger(slog.New(slog.NewJSONHandler(&stdout, &slog.HandlerOptions{Level: level})))
			c := s.config.Load()
			c.Keys[0].Team = "team-a"
			c.Features["team_policy_enforcement"] = true
			response := httptest.NewRecorder()
			s.Handler().ServeHTTP(response, requestWithIDs("GET", "/v1/models", ""))
			if response.Code != 503 {
				t.Fatal("controlled no-storage request failure unavailable")
			}
			failures, requests := 0, 0
			for _, line := range bytes.Split(bytes.TrimSpace(stdout.Bytes()), []byte("\n")) {
				var event map[string]any
				if json.Unmarshal(line, &event) != nil {
					t.Fatal("stdout stopped being structured JSON")
				}
				if event["request_id"] != "req-l8" || event["trace_id"] != "4bf92f3577b34da6a3ce929d0e0e4736" || event["span_id"] == "" {
					t.Fatal("JSON severity filtering lost request correlation")
				}
				if event["msg"] == "request_failed" {
					failures++
					if event["level"] != "ERROR" {
						t.Fatal("server failure severity changed")
					}
				}
				if event["msg"] == "request" {
					requests++
				}
			}
			if failures != 1 || (level == slog.LevelInfo && requests != 1) || (level != slog.LevelInfo && requests != 0) {
				t.Fatal("configured threshold changed error/Info filtering")
			}
		})
	}
}

func TestLoggingBootRealPostgresRefresh(t *testing.T) {
	db, dsn := isolatedPostgresStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	logging, err := poolLoadedFixture(t, 512).Logging.CaptureLevel("info")
	if err != nil {
		t.Fatal(err)
	}
	s, cookie := adminFixture(t)
	defer s.CloseIdleConnections()
	s.base.Logging = logging
	s.base.Features["boot_settings_view"], s.base.Features["feature_management"] = true, true
	s.base.Storage.DatabaseURLEnv = "LOGGING_BOOT_TEST_DATABASE"
	t.Setenv("LOGGING_BOOT_TEST_DATABASE", dsn)
	s.SetStore(db, 0)
	if err := db.EnsureDeclaredTeams(ctx, s.base.Keys); err != nil {
		t.Fatal(err)
	}
	if err := s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(s.Handler())
	defer server.Close()
	read := func() []config.BootSetting {
		t.Helper()
		request, err := http.NewRequestWithContext(ctx, "GET", server.URL+"/api/v1/admin/config", nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Cookie", cookie)
		response, err := server.Client().Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		var result struct {
			Infrastructure struct {
				Rows []config.BootSetting `json:"logging_settings"`
			} `json:"infrastructure"`
		}
		if response.StatusCode != 200 || json.NewDecoder(response.Body).Decode(&result) != nil {
			t.Fatal("actual metadata read failed")
		}
		return result.Infrastructure.Rows
	}
	want := logging.Settings()
	if !reflect.DeepEqual(read(), want) {
		t.Fatal("HTTP did not preserve controlled boot capture")
	}
	csrf := strings.Split(cookie, ".")[1]
	for _, method := range []string{"PUT", "DELETE"} {
		payload := fmt.Sprintf(`{"version":%d,"enabled":false}`, s.version.Load())
		if method == "DELETE" {
			payload = fmt.Sprintf(`{"version":%d}`, s.version.Load())
		}
		if got := adminProviderRequest(s, method, "/api/v1/admin/features/metrics_endpoint", cookie, csrf, payload); got.Code != 200 {
			t.Fatal("unrelated controlled mutation failed")
		}
		if !reflect.DeepEqual(read(), want) {
			t.Fatal("managed refresh lost logging capture")
		}
	}
}
