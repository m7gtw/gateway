package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/gatewaytest"
	"github.com/m7gtw/gateway/internal/mcpclient"
	"github.com/m7gtw/gateway/internal/telemetry"
)

func TestLoggingCoverageCanonicalFieldsCannotBeOverridden(t *testing.T) {
	var out bytes.Buffer
	s := &Server{log: telemetry.WithContextLogger(slog.New(slog.NewJSONHandler(&out, nil)))}
	r := gatewaytest.LoggingCoverageRequest()
	w := httptest.NewRecorder()
	s.failAs(w, r, "fixture_failed", 503, "storage_unavailable", "Unavailable", errors.New("fixture database down"),
		slog.String("request_id", "SPOOF"), slog.String("trace_id", "SPOOF"), slog.String("span_id", "SPOOF"),
		slog.Int("status", 200), slog.String("code", "SPOOF"), slog.String("route", "SPOOF"), slog.String("error", "SPOOF"),
		slog.Group("", slog.String("request_id", "SPOOF")), slog.String("provider", "fixture"))
	if strings.Contains(out.String(), "SPOOF") {
		t.Fatal("reserved metadata reached the event")
	}
	var got map[string]any
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got["request_id"] != "logging-coverage-request" || got["status"] != float64(503) || got["code"] != "storage_unavailable" || got["route"] != "POST /fixture" || got["error"] != "fixture database down" || got["provider"] != "fixture" {
		t.Fatal(got)
	}
	for _, key := range []string{"request_id", "status", "code", "error", "route", "trace_id", "span_id"} {
		if bytes.Count(out.Bytes(), []byte(`"`+key+`":`)) != 1 {
			t.Fatal("duplicate canonical key", key)
		}
	}
}

func TestLoggingCoverageMissingInternalRoutesAndMCPFailure(t *testing.T) {
	for _, name := range []string{"embeddings", "ocr", "mcp"} {
		t.Run(name, func(t *testing.T) {
			logger, logs := gatewaytest.CaptureLogger()
			s := &Server{log: logger}
			r := gatewaytest.LoggingCoverageRequest()
			w := httptest.NewRecorder()
			event := "request_failed"
			switch name {
			case "embeddings":
				s.embedTexts(w, r, "fixture", []string{"private text"}, nil)
			case "ocr":
				s.ocrText(w, r, "application/pdf", []byte("private document"))
			case "mcp":
				s.mcpUpstreamProblem(w, r, mcpclient.ErrTimeout, "MCP failed")
				event = "mcp_upstream_failed"
			}
			got := logs.One(t, event)
			if got.Level != slog.LevelError || got.Attrs["error"] == "" || got.Attrs["request_id"] != "logging-coverage-request" || got.Attrs["route"] != "POST /fixture" || got.Attrs["status"] == "" || got.Attrs["code"] == "" {
				t.Fatal(got)
			}
			if strings.Contains(logs.Dump(), "private text") || strings.Contains(logs.Dump(), "private document") {
				t.Fatal("logged request content")
			}
		})
	}
}

func TestLoggingCoverageProviderHTTPFailureHasNoPayload(t *testing.T) {
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(503)
		_, _ = w.Write([]byte(`{"error":{"message":"PRIVATE_PROVIDER_BODY","code":"provider_fixture"}}`))
	}))
	defer provider.Close()
	s, logs := loggedFixture(t, provider.URL+"/v1")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, requestWithIDs("POST", "/v1/chat/completions", `{"model":"public","messages":[{"role":"user","content":"PRIVATE_PROMPT"}]}`))
	if w.Code != 503 {
		t.Fatal(w.Code, w.Body.String())
	}
	got := logs.One(t, "provider_response_failed")
	if got.Level != slog.LevelError || got.Attrs["status"] != "503" || got.Attrs["upstream_status"] != "503" || got.Attrs["request_id"] != "req-l8" || got.Attrs["provider"] == "" || got.Attrs["error"] == "" {
		t.Fatal(got)
	}
	if strings.Contains(logs.Dump(), "PRIVATE_PROVIDER_BODY") || strings.Contains(logs.Dump(), "PRIVATE_PROMPT") {
		t.Fatal("remote failure logged content")
	}
}

func TestLoggingCoverageInternalTraceParentsRemainTrusted(t *testing.T) {
	for _, kind := range []string{"embeddings", "ocr"} {
		t.Run(kind, func(t *testing.T) {
			s := fixture(t)
			r := gatewaytest.LoggingCoverageRequest()
			r.Header.Set("traceparent", "00-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa-bbbbbbbbbbbbbbbb-01")
			s.self.Store(http.HandlerFunc(func(w http.ResponseWriter, inner *http.Request) {
				if inner.Header.Get("traceparent") != telemetry.FromContext(r.Context()).Traceparent() {
					t.Error("inner call lost trusted trace context")
				}
				wantSuffix := ".e0"
				body := `{"data":[{"index":0,"embedding":[1,0]}]}`
				if kind == "ocr" {
					wantSuffix = ".ocr"
					body = `{"pages":[{"markdown":"fixture"}]}`
				}
				if inner.Header.Get("X-Request-Id") != "logging-coverage-request"+wantSuffix {
					t.Error("derived request ID lost")
				}
				_, _ = w.Write([]byte(body))
			}))
			w := httptest.NewRecorder()
			if kind == "embeddings" {
				if _, ok := s.embedTexts(w, r, "fixture", []string{"fixture"}, nil); !ok {
					t.Fatal(w.Code)
				}
			} else {
				if _, ok := s.ocrText(w, r, "application/pdf", []byte("fixture")); !ok {
					t.Fatal(w.Code)
				}
			}
		})
	}
}

func TestLoggingCoverageMCPStatusTracksCancellationOwner(t *testing.T) {
	for _, tc := range []struct {
		name  string
		cause error
		want  int
	}{
		{"client", context.Canceled, corekit.StatusClientClosedRequest},
		{"operator", errGatewayStopped, http.StatusServiceUnavailable},
		{"deadline", context.DeadlineExceeded, http.StatusGatewayTimeout},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logger, _ := gatewaytest.CaptureLogger()
			s := &Server{log: logger}
			r := gatewaytest.LoggingCoverageRequest()
			ctx, cancel := context.WithCancelCause(r.Context())
			cancel(tc.cause)
			r = r.WithContext(ctx)
			if tc.want == http.StatusGatewayTimeout {
				deadlineCtx, deadlineCancel := context.WithDeadline(gatewaytest.LoggingCoverageRequest().Context(), time.Time{})
				defer deadlineCancel()
				r = r.WithContext(deadlineCtx)
			}
			w := httptest.NewRecorder()
			cause := error(mcpclient.ErrUnreachable)
			if tc.want == http.StatusGatewayTimeout {
				cause = mcpclient.ErrTimeout
			}
			status := s.mcpUpstreamProblem(w, r, cause, "MCP failed")
			if status != tc.want || w.Code != tc.want {
				t.Fatalf("reported %d, written %d, want %d", status, w.Code, tc.want)
			}
		})
	}
}

func TestLoggingCoverageSCIMKeepsWireFormatWithFailureCause(t *testing.T) {
	s, logs := loggedFixture(t)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["scim"] = true })
	r := gatewaytest.LoggingCoverageRequest()
	w := httptest.NewRecorder()
	// The SCIM admission wraps every provisioning route of ee/scim; without
	// storage it answers before the route's own handler runs.
	var scim http.HandlerFunc
	for _, route := range eehooks.SCIMRoutes {
		if route.Pattern == "POST /scim/v2/Users" {
			scim = route.Handler(serverHost{s})
		}
	}
	if scim == nil {
		t.Fatal("SCIM routes are not linked in")
	}
	scim(w, r)
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	got := logs.One(t, "scim_request_failed")
	if w.Code != 503 || body["status"] != "503" || !strings.Contains(w.Body.String(), "urn:ietf:params:scim:api:messages:2.0:Error") || w.Header().Get("Content-Type") != "application/scim+json" || got.Attrs["error"] == "" || got.Attrs["route"] != "POST /fixture" || got.Attrs["code"] != "scim_storage_error" {
		t.Fatal(w.Code, body, got)
	}
}

func TestLoggingCoverageOutputInspectionLimitHasFiniteCause(t *testing.T) {
	s, logs := loggedFixture(t)
	r := gatewaytest.LoggingCoverageRequest()
	w := httptest.NewRecorder()
	response := &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(strings.Repeat("x", guardedAnswerLimit+1)))}
	s.writeGuardedAnswer(w, r, response, []config.Guardrail{{ID: "fixture"}}, "chat", false)
	got := logs.One(t, "request_failed")
	if w.Code != 502 || got.Attrs["error"] != "upstream response exceeds output inspection limit" || got.Attrs["code"] != "guardrail_output_unavailable" {
		t.Fatal(w.Code, got)
	}
}

func TestLoggingCoverageSAMLUnconfiguredHasCausePostgres(t *testing.T) {
	st, _ := isolatedPostgresStore(t)
	_, version, err := st.SAMLGeneration(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"start", "metadata", "callback"} {
		t.Run(kind, func(t *testing.T) {
			s, logs := loggedFixture(t)
			editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["saml_login"] = true })
			s.SetStore(st, version)
			s.samlBootReady = true
			r := gatewaytest.LoggingCoverageRequest()
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			w := httptest.NewRecorder()
			// The handler itself, as the route table links it, without the
			// middleware in front: the failure must carry its cause on its own.
			pattern := map[string]string{"start": "GET /api/admin/saml/start", "metadata": "GET /api/admin/saml/metadata", "callback": "POST /api/admin/saml/callback"}[kind]
			var handler http.HandlerFunc
			for _, route := range eehooks.SSORoutes {
				if route.Pattern == pattern {
					handler = route.Handler(serverHost{s})
				}
			}
			if handler == nil {
				t.Fatalf("no linked route %q", pattern)
			}
			handler(w, r)
			got := logs.One(t, "request_failed")
			if w.Code != 503 || got.Attrs["code"] != "saml_unconfigured" || got.Attrs["error"] != "enabled SAML has no IdP trust configuration" {
				t.Fatal(w.Code, w.Body.String(), got)
			}
		})
	}
}

func TestLoggingCoverageGuardrailFailureOwnsResponse(t *testing.T) {
	for _, stage := range []string{"input", "output", "output-relay"} {
		for _, mode := range []string{"block", "allow", "monitor"} {
			if stage == "output-relay" && mode != "monitor" {
				continue
			}
			failures := []string{"status", "unknown-action", "transport"}
			if mode != "monitor" {
				failures = append(failures, "cancel")
			}
			if stage == "output" && mode != "monitor" {
				failures = append(failures, "too-large")
			}
			for _, failure := range failures {
				t.Run(stage+"/"+mode+"/"+failure, func(t *testing.T) {
					s, logs := loggedFixture(t)
					editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["guardrails"] = true })
					r := gatewaytest.LoggingCoverageRequest()
					ctx, cancel := context.WithCancel(r.Context())
					defer cancel()
					r = r.WithContext(ctx)
					calls := 0
					s.client.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
						calls++
						if failure == "transport" {
							return nil, errors.New("fixture transport unavailable")
						}
						if failure == "cancel" {
							cancel()
							return nil, context.Canceled
						}
						status, body := 503, `{"action":"NONE"}`
						if failure == "unknown-action" {
							status, body = 200, `{"action":"PRIVATE_PROVIDER_ACTION"}`
						}
						return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
					})
					rail := config.Guardrail{ID: "external-check", Mode: "block", Stages: []string{stage}, Provider: &config.GuardrailProvider{Type: "generic_api", Endpoint: "https://PRIVATE_USER:PRIVATE_PASSWORD@guardrail.test/check?token=PRIVATE_QUERY#PRIVATE_FRAGMENT", OnError: "block"}}
					if mode == "allow" {
						rail.Provider.OnError = "allow"
					}
					if mode == "monitor" {
						rail.Mode = "monitor"
					}
					editLiveConfig(s, func(cfg *liveConfig) { cfg.Guardrails = []config.Guardrail{rail} })
					w := httptest.NewRecorder()
					if stage == "input" {
						body := map[string]json.RawMessage{"messages": json.RawMessage(`[{"role":"user","content":"PRIVATE_PROMPT"}]`)}
						s.applyGuardrails(w, r, "public", "chat", body)
					} else {
						text := "PRIVATE_ANSWER"
						if failure == "too-large" {
							text = strings.Repeat("x", genericGuardrailMaxChars+1)
						}
						textJSON, _ := json.Marshal(text)
						answer := `{"choices":[{"message":{"role":"assistant","content":` + string(textJSON) + `}}]}`
						upstream := &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(answer))}
						if stage == "output-relay" {
							s.monitorAnswer(r, []config.Guardrail{rail}, "chat", []byte(answer), true)
						} else {
							s.writeGuardedAnswer(w, r, upstream, []config.Guardrail{rail}, "chat", false)
						}
					}
					wantStatus, wantLevel, wantEvent := 503, slog.LevelError, "guardrail_provider_failed"
					if mode == "allow" || mode == "monitor" {
						wantStatus, wantLevel = 200, slog.LevelWarn
					}
					if failure == "too-large" {
						wantStatus, wantLevel = 502, slog.LevelError
					}
					if failure == "cancel" {
						wantStatus, wantLevel, wantEvent = corekit.StatusClientClosedRequest, slog.LevelInfo, "client_closed_request"
					}
					got := logs.One(t, wantEvent)
					if w.Code != wantStatus || got.Level != wantLevel || got.Attrs["error"] == "" {
						t.Fatal(w.Code, w.Body.String(), got)
					}
					if wantStatus >= 500 && (got.Attrs["status"] != strconv.Itoa(wantStatus) || got.Attrs["code"] == "" || got.Attrs["route"] != "POST /fixture" || got.Attrs["stage"] != stage || got.Attrs["guardrail"] != "external-check") {
						t.Fatal(got)
					}
					if failure == "too-large" && calls != 0 {
						t.Fatal("oversized answer dispatched to guardrail", calls)
					}
					if failure != "too-large" && calls != 1 {
						t.Fatal("guardrail failure replayed", calls)
					}
					for _, secret := range []string{"PRIVATE_PROMPT", "PRIVATE_ANSWER", "PRIVATE_QUERY", "PRIVATE_USER", "PRIVATE_PASSWORD", "PRIVATE_FRAGMENT", "PRIVATE_PROVIDER_ACTION"} {
						if strings.Contains(logs.Dump(), secret) {
							t.Fatal("guardrail log leaked private data", secret)
						}
					}
					if failure == "cancel" && len(logs.Find("guardrail_provider_failed")) != 0 {
						t.Fatal("cancel logged twice", logs.Dump())
					}
				})
			}
		}
	}
}
