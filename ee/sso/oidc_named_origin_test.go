package sso

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/telemetry"
)

func TestNamedOIDCEncryptedOriginCorrelationAndPrivacy(t *testing.T) {
	t.Setenv("NAMED_ORIGIN_SESSION_KEY", "synthetic-long-session-signing-key")
	c := &config.Config{Admin: config.Admin{SessionKeyEnv: "NAMED_ORIGIN_SESSION_KEY"}}
	p := config.NamedOIDCProvider{ID: "work", OIDC: config.OIDC{RedirectURL: "https://console.example/api/v1/admin/auth/oidc/work/callback"}}
	origin := telemetry.SpanContext{TraceID: "0af7651916cd43dd8448eb211c80319c", SpanID: "b7ad6b7169203331", Flags: "01", RequestID: "named.start"}
	start := httptest.NewRequest("GET", p.RedirectURL, nil).WithContext(telemetry.ContextWithSpan(t.Context(), origin))
	start.Header.Set("X-Request-Id", "untrusted_header_id")
	base := oidcFlow{State: "private_state_canary", Nonce: "private_nonce_canary", Verifier: "private_verifier_canary", Fingerprint: "private_fingerprint_canary", Expires: 1700000000}
	flow := captureNamedOIDCFlow(start, base)
	if flow.OriginRequestID != origin.RequestID || flow.OriginTraceID != origin.TraceID || flow.OriginSpanID != origin.SpanID || flow.OriginTraceFlags != origin.Flags {
		t.Fatal("start context was not captured through the canonical ID helper")
	}
	sealed, e := sealNamedOIDC(c, p, flow)
	if e != nil {
		t.Fatal(e)
	}
	if strings.Contains(sealed, origin.RequestID) || strings.Contains(sealed, origin.TraceID) {
		t.Fatal("flow cookie exposed plaintext origin")
	}
	opened, e := openNamedOIDC(c, p, sealed)
	if e != nil || opened != flow {
		t.Fatal("named encrypted origin failed roundtrip", e)
	}
	foreign := p
	foreign.ID = "partner"
	if _, e = openNamedOIDC(c, foreign, sealed); e == nil {
		t.Fatal("foreign profile accepted origin flow")
	}
	var log bytes.Buffer
	captured := make(chan []byte, 1)
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		captured <- body
		w.WriteHeader(200)
	}))
	defer collector.Close()
	handler, exporter, e := telemetry.NewHandler(slog.NewJSONHandler(&log, nil), collector.URL, telemetry.ProtocolJSON)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = exporter.Shutdown(ctx)
	})
	s := &testServer{log: telemetry.WithContextLogger(slog.New(handler))}
	callbackSpan := telemetry.SpanContext{TraceID: "1123456789abcdef0123456789abcdef", SpanID: "1123456789abcdef", Flags: "01", RequestID: "named.callback"}
	callback := httptest.NewRequest("GET", p.RedirectURL+"?state=private_state_canary&code=private_code_canary", nil).WithContext(telemetry.ContextWithSpan(t.Context(), callbackSpan))
	ssoOf(s).recordNamedOIDCOrigin(callback, p.ID, opened)
	var record map[string]any
	if e = json.Unmarshal(log.Bytes(), &record); e != nil {
		t.Fatal(e)
	}
	for key, want := range map[string]string{"msg": "oidc_callback_origin", "request_id": callbackSpan.RequestID, "trace_id": callbackSpan.TraceID, "span_id": callbackSpan.SpanID, "origin_request_id": origin.RequestID, "origin_trace_id": origin.TraceID, "origin_span_id": origin.SpanID, "provider_id": "work"} {
		if record[key] != want {
			t.Fatal("wrong correlation field", key)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if e = exporter.Shutdown(ctx); e != nil {
		t.Fatal(e)
	}
	payload := <-captured
	for _, body := range []string{log.String(), string(payload)} {
		for _, private := range []string{base.State, base.Nonce, base.Verifier, base.Fingerprint, "private_code_canary", "untrusted_header_id", "NAMED_ORIGIN_SESSION_KEY", "synthetic-long-session-signing-key"} {
			if strings.Contains(body, private) {
				t.Fatal("private OAuth material entered origin diagnostic")
			}
		}
		for _, id := range []string{origin.RequestID, origin.TraceID, origin.SpanID, callbackSpan.RequestID, callbackSpan.TraceID, callbackSpan.SpanID} {
			if !strings.Contains(body, id) {
				t.Fatal("structured log/OTLP correlation missing")
			}
		}
	}
}
func TestNamedOIDCOriginValidationAndLegacyFlowBytes(t *testing.T) {
	var output bytes.Buffer
	s := &testServer{log: telemetry.WithContextLogger(slog.New(slog.NewJSONHandler(&output, nil)))}
	r := httptest.NewRequest("GET", "https://console.example/callback", nil)
	valid := namedOIDCFlow{OriginRequestID: "start", OriginTraceID: "0af7651916cd43dd8448eb211c80319c", OriginSpanID: "b7ad6b7169203331", OriginTraceFlags: "01"}
	for _, mutate := range []func(*namedOIDCFlow){func(v *namedOIDCFlow) { v.OriginRequestID = "" }, func(v *namedOIDCFlow) { v.OriginRequestID = "invalid\nsecret" }, func(v *namedOIDCFlow) { v.OriginTraceID = strings.Repeat("0", 32) }, func(v *namedOIDCFlow) { v.OriginSpanID = "not-a-span" }, func(v *namedOIDCFlow) { v.OriginTraceFlags = "zz" }} {
		v := valid
		mutate(&v)
		ssoOf(s).recordNamedOIDCOrigin(r, "work", v)
	}
	ssoOf(s).recordNamedOIDCOrigin(r, "work", namedOIDCFlow{})
	if output.Len() != 0 {
		t.Fatal("malformed/missing encrypted origin produced fabricated correlation")
	}
	base := oidcFlow{State: "s", Nonce: "n", Verifier: "v", Fingerprint: "f", Expires: 1}
	raw, e := json.Marshal(base)
	if e != nil || string(raw) != `{"state":"s","nonce":"n","verifier":"v","fingerprint":"f","expires":1}` {
		t.Fatal("legacy flow JSON changed", e)
	}
	var previous namedOIDCFlow
	if e = json.Unmarshal(raw, &previous); e != nil || previous.oidcFlow != base || previous.OriginTraceID != "" {
		t.Fatal("prior named flow without origin became incompatible", e)
	}
}
