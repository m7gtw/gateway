package main

import (
	"bytes"
	"context"
	"encoding/json"
	"go.yaml.in/yaml/v3"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/gatewaytest"
	"github.com/m7gtw/gateway/internal/telemetry"
)

func TestReencryptCommandTelemetryExportsCorrelatedSanitizedSignals(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		t.Run(map[bool]string{true: "enabled", false: "disabled"}[enabled], func(t *testing.T) {
			var mu sync.Mutex
			bodies := map[string][]byte{}
			collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				raw, e := io.ReadAll(io.LimitReader(r.Body, 1<<20))
				if e != nil {
					t.Error(e)
				}
				mu.Lock()
				bodies[r.URL.Path] = append(bodies[r.URL.Path], raw...)
				mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{}`))
			}))
			defer collector.Close()
			c := &config.Config{Features: map[string]bool{"otlp_logs": enabled, "otlp_traces": enabled}, Telemetry: config.Telemetry{OTLP: config.OTLPEndpoints{LogsEndpoint: collector.URL + "/v1/logs", TracesEndpoint: collector.URL + "/v1/traces", Protocol: config.OTLPProtocolJSON}}}
			span := telemetry.NewRoot("")
			span.RequestID = span.TraceID
			ctx, cancel := context.WithTimeout(telemetry.ContextWithSpan(context.Background(), span), 10*time.Second)
			defer cancel()
			var out bytes.Buffer
			log, finish, e := newReencryptTelemetry(ctx, c, &out, func(string) string { return "" }, time.Now())
			if e != nil {
				t.Fatal(e)
			}
			log.InfoContext(ctx, "provider_reencryption_checked", "scanned", 12, "snapshot_only", true)
			finish(3)
			var row map[string]any
			if json.Unmarshal(out.Bytes(), &row) != nil || row["request_id"] != span.RequestID || row["correlation_id"] != span.RequestID || row["trace_id"] != span.TraceID || row["span_id"] != span.SpanID {
				t.Fatal("stdout correlation")
			}
			mu.Lock()
			defer mu.Unlock()
			if !enabled {
				if len(bodies) != 0 {
					t.Fatal("disabled telemetry exported")
				}
				return
			}
			for _, path := range []string{"/v1/logs", "/v1/traces"} {
				raw := bodies[path]
				if !bytes.Contains(raw, []byte(span.RequestID)) || !bytes.Contains(raw, []byte(span.TraceID)) || !bytes.Contains(raw, []byte(span.SpanID)) {
					t.Fatal("OTLP correlation", path, string(raw))
				}
				for _, secret := range []string{"synthetic-private-key", "ciphertext", "key_ref", "postgres://"} {
					if bytes.Contains(raw, []byte(secret)) {
						t.Fatal("private command data exported")
					}
				}
			}
			var logs struct {
				ResourceLogs []struct {
					ScopeLogs []struct {
						Records []struct {
							Trace string `json:"traceId"`
							Span  string `json:"spanId"`
						} `json:"logRecords"`
					} `json:"scopeLogs"`
				} `json:"resourceLogs"`
			}
			if json.Unmarshal(bodies["/v1/logs"], &logs) != nil || len(logs.ResourceLogs) != 1 || len(logs.ResourceLogs[0].ScopeLogs) != 1 || len(logs.ResourceLogs[0].ScopeLogs[0].Records) != 1 {
				t.Fatal("OTLP logs envelope")
			}
			record := logs.ResourceLogs[0].ScopeLogs[0].Records[0]
			if record.Trace != span.TraceID || record.Span != span.SpanID {
				t.Fatal("OTLP top-level trace mapping")
			}
			if !strings.Contains(string(bodies["/v1/traces"]), "gateway.reencrypt") {
				t.Fatal("command span missing")
			}
		})
	}
}

func TestReencryptCommandTelemetryFailureKeepsIDsAndDoesNotRecurse(t *testing.T) {
	var mu sync.Mutex
	counts := map[string]int{}
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		counts[r.URL.Path]++
		mu.Unlock()
		_, _ = io.Copy(io.Discard, r.Body)
		w.WriteHeader(503)
	}))
	defer collector.Close()
	c := &config.Config{Features: map[string]bool{"otlp_logs": true, "otlp_traces": true}, Telemetry: config.Telemetry{OTLP: config.OTLPEndpoints{LogsEndpoint: collector.URL + "/private-endpoint-value/v1/logs", TracesEndpoint: collector.URL + "/private-endpoint-value/v1/traces", Protocol: config.OTLPProtocolJSON}}}
	span := telemetry.NewRoot("")
	span.RequestID = span.TraceID
	ctx, cancel := context.WithTimeout(telemetry.ContextWithSpan(context.Background(), span), 10*time.Second)
	defer cancel()
	var out bytes.Buffer
	log, finish, e := newReencryptTelemetry(ctx, c, &out, func(string) string { return "" }, time.Now())
	if e != nil {
		t.Fatal(e)
	}
	log.InfoContext(ctx, "provider_reencryption_applied", "applied", true, "rewritten", 12)
	finish(0)
	decoder := json.NewDecoder(bytes.NewReader(out.Bytes()))
	diagnostics := 0
	completion := false
	for decoder.More() {
		var row map[string]any
		if e = decoder.Decode(&row); e != nil {
			t.Fatal(e)
		}
		if row["request_id"] != span.RequestID || row["trace_id"] != span.TraceID || row["span_id"] != span.SpanID {
			t.Fatal("diagnostic correlation", row["msg"])
		}
		if row["msg"] == "provider_reencryption_applied" {
			completion = row["applied"] == true
		} else {
			diagnostics++
		}
	}
	if !completion || diagnostics != 2 {
		t.Fatal("export failure changed command result or diagnostics", diagnostics)
	}
	if strings.Contains(out.String(), "private-endpoint-value") || strings.Contains(out.String(), collector.URL) {
		t.Fatal("private export endpoint leaked")
	}
	mu.Lock()
	defer mu.Unlock()
	if counts["/private-endpoint-value/v1/logs"] != 1 || counts["/private-endpoint-value/v1/traces"] != 1 {
		t.Fatal("export diagnostics recursed", counts)
	}
	for _, line := range bytes.Split(bytes.TrimSpace(out.Bytes()), []byte("\n")) {
		for _, key := range []string{"request_id", "trace_id", "span_id"} {
			if bytes.Count(line, []byte(`"`+key+`"`)) != 1 {
				t.Fatal("duplicate canonical correlation field", key)
			}
		}
	}
}

func TestReencryptDisabledOperationStillExportsConfiguredRejection(t *testing.T) {
	var mu sync.Mutex
	paths := map[string]bool{}
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		mu.Lock()
		paths[r.URL.Path] = true
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	defer collector.Close()
	t.Setenv("REENCRYPT_REJECTION_DATABASE", "postgres://example.invalid/never-connect")
	t.Setenv("REENCRYPT_REJECTION_UPSTREAM", "synthetic-upstream")
	c := &config.Config{Version: 1, Features: map[string]bool{}, Storage: config.Storage{DatabaseURLEnv: "REENCRYPT_REJECTION_DATABASE"}, Keys: gatewaytest.BootstrapKeys(config.Key{ID: "test", Principal: "synthetic", Kind: "virtual", SHA256: strings.Repeat("33", 32), AllowedModels: []string{"synthetic"}}), Providers: []config.Provider{{ID: "p", Protocol: "openai", BaseURL: "https://example.invalid/v1", APIKeyEnv: "REENCRYPT_REJECTION_UPSTREAM"}}, Models: []config.Model{{ID: "synthetic", Targets: []config.Target{{Provider: "p", Model: "upstream"}}}}, Telemetry: config.Telemetry{OTLP: config.OTLPEndpoints{LogsEndpoint: collector.URL + "/v1/logs", TracesEndpoint: collector.URL + "/v1/traces", Protocol: config.OTLPProtocolJSON}}}
	for _, feature := range config.FeatureCatalog {
		c.Features[feature.ID] = false
	}
	c.Features["otlp_logs"] = true
	c.Features["otlp_traces"] = true
	raw, e := yaml.Marshal(c)
	if e != nil {
		t.Fatal(e)
	}
	path := filepath.Join(t.TempDir(), "config.yaml")
	if e = os.WriteFile(path, raw, 0600); e != nil {
		t.Fatal(e)
	}
	var out, errout bytes.Buffer
	if code := run([]string{"reencrypt", "--check"}, func(name string) string {
		if name == "GATEWAY_CONFIG" {
			return path
		}
		return ""
	}, &out, &errout); code != 1 {
		t.Fatal("disabled command result", code)
	}
	if !strings.Contains(out.String(), "provider_key_rotation_disabled") || strings.Contains(out.String(), "database_schema_unavailable") {
		t.Fatal("rejection path did not run before DB connection", out.String())
	}
	mu.Lock()
	defer mu.Unlock()
	if !paths["/v1/logs"] || !paths["/v1/traces"] {
		t.Fatal("valid configured rejection was not exported", out.String())
	}
	out.Reset()
	errout.Reset()
	if code := run([]string{"reencrypt", "--check"}, func(name string) string {
		if name == "GATEWAY_CONFIG" {
			return path
		}
		if name == "OTEL_EXPORTER_OTLP_LOGS_ENDPOINT" {
			return "https://private-endpoint-secret@invalid.example/v1/logs"
		}
		return ""
	}, &out, &errout); code != 1 {
		t.Fatal("invalid export selection", code)
	}
	var failure map[string]any
	if json.Unmarshal(out.Bytes(), &failure) != nil || failure["reason"] != "telemetry_configuration_unavailable" || failure["request_id"] == "" || failure["request_id"] != failure["correlation_id"] || failure["trace_id"] == "" || failure["span_id"] == "" {
		t.Fatal("telemetry setup fallback lost correlation")
	}
	if strings.Contains(out.String(), "private-endpoint-secret") {
		t.Fatal("telemetry setup fallback leaked endpoint")
	}
}
