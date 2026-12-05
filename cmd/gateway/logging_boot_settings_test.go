package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/telemetry"
)

func TestLoggingStartupProcessHelper(t *testing.T) {
	profile := os.Getenv("GATEWAY_LOGGING_STARTUP_HELPER_PROFILE")
	if profile == "" {
		return
	}
	selected := false
	for _, arg := range os.Args[1:] {
		if arg == "-test.run=^TestLoggingStartupProcessHelper$" {
			selected = true
		}
	}
	if !selected {
		return
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	input := ""
	if profile != "omitted" {
		input = "logging: {level: " + profile + "}"
		if profile == "empty" {
			input = "logging: {level: ''}"
		}
	}
	path := lifecycleBootFixture(t, input)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	raw = []byte(strings.Replace(string(raw), `listen: "127.0.0.1:0"`, fmt.Sprintf("listen: %q", listener.Addr().String()), 1))
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	stdout, stderr := &lockedBuffer{}, &lockedBuffer{}
	if run(nil, envOf(map[string]string{"GATEWAY_CONFIG": path}), stdout, stderr) != 1 {
		t.Fatal("owned occupied listener did not produce controlled late startup failure")
	}
	// Test-only probes exercise the logger actually installed by run. Production
	// events and the existing Info-level config_applied threshold stay unchanged.
	ctx := telemetry.ContextWithSpan(context.Background(), telemetry.SpanContext{RequestID: "logging-startup-test", TraceID: "4bf92f3577b34da6a3ce929d0e0e4736", SpanID: "00f067aa0ba902b7"})
	for _, level := range []slog.Level{slog.LevelInfo, slog.LevelWarn, slog.LevelError} {
		slog.Default().Log(ctx, level, "logging_test_probe", "probe_level", level.String())
	}
	for _, line := range strings.Split(stdout.String(), "\n") {
		if line != "" {
			fmt.Println(line)
		}
	}
}

func TestLoggingActualStartupJSONThreshold(t *testing.T) {
	dsn := bootDatabase(t)
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, profile := range []string{"omitted", "empty", "info", "warn", "error"} {
		t.Run(profile, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, executable, "-test.run=^TestLoggingStartupProcessHelper$")
			for _, entry := range os.Environ() {
				if !strings.HasPrefix(entry, "GATEWAY_LOGGING_STARTUP_HELPER_PROFILE=") {
					cmd.Env = append(cmd.Env, entry)
				}
			}
			cmd.Env = append(cmd.Env, "GATEWAY_LOGGING_STARTUP_HELPER_PROFILE="+profile, "GATEWAY_DATABASE_URL="+dsn)
			output, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatal("isolated actual logger startup failed; raw output suppressed")
			}
			counts := map[string]int{}
			configEvents := 0
			startupFailures := 0
			for _, line := range bytes.Split(output, []byte("\n")) {
				if len(line) == 0 || line[0] != '{' {
					continue
				}
				var event struct {
					Message   string               `json:"msg"`
					Level     string               `json:"level"`
					Probe     string               `json:"probe_level"`
					RequestID string               `json:"request_id"`
					TraceID   string               `json:"trace_id"`
					SpanID    string               `json:"span_id"`
					Rows      []config.BootSetting `json:"logging_settings"`
				}
				if json.Unmarshal(line, &event) != nil {
					t.Fatal("actual startup stdout is not structured JSON")
				}
				if event.Message == "server failed" {
					startupFailures++
				}
				if event.Message == "config_applied" {
					configEvents++
					source := "yaml"
					if profile == "omitted" || profile == "empty" {
						source = "default"
					}
					if len(event.Rows) != 1 || event.Rows[0].Value == nil || *event.Rows[0].Value != "info" || event.Rows[0].Source == nil || *event.Rows[0].Source != source {
						t.Fatal("actual installed threshold metadata/source incorrect")
					}
				}
				if event.Message == "logging_test_probe" {
					counts[event.Probe]++
					if event.Level != event.Probe || event.RequestID != "logging-startup-test" || event.TraceID != "4bf92f3577b34da6a3ce929d0e0e4736" || event.SpanID != "00f067aa0ba902b7" {
						t.Fatal("installed logger filtering or context correlation changed")
					}
				}
			}
			wantInfo, wantWarn := 1, 1
			if profile == "warn" || profile == "error" {
				wantInfo = 0
			}
			if profile == "error" {
				wantWarn = 0
			}
			if counts["INFO"] != wantInfo || counts["WARN"] != wantWarn || counts["ERROR"] != 1 || startupFailures != 1 || configEvents != wantInfo {
				t.Fatal("actual threshold/Info configuration event suppression changed")
			}
		})
	}
}
