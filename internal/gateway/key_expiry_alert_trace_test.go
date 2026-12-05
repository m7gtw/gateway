package gateway

import (
	"context"
	"encoding/json"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestKeyExpiryAlertDeliveryOriginAndPrivacy(t *testing.T) {
	for _, eventType := range []string{"key_expiring", "key_expired"} {
		for _, origin := range []bool{true, false} {
			t.Run(eventType+map[bool]string{true: "_origin", false: "_legacy"}[origin], func(t *testing.T) {
				detail := map[string]string{"key_id": "fixture-key", "credential_id": "fixture-credential"}
				if origin {
					detail["request_id"] = "fixture-issuance"
					detail["trace_id"] = "12345678901234567890123456789012"
					detail["span_id"] = "1234567890123456"
				}
				raw, _ := json.Marshal(detail)
				event := store.AlertEvent{ID: "fixture-event", Event: eventType, Subject: "fixture-key", Detail: raw}
				span := keyExpiryDeliverySpan(event)
				if origin {
					if span.TraceID != detail["trace_id"] || span.ParentID != detail["span_id"] || span.RequestID != detail["request_id"] {
						t.Fatal("origin lost")
					}
				} else if span.ParentID != "" || span.RequestID != "key-expiry.fixture-event" {
					t.Fatal("legacy false parent")
				}
				received := false
				sink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					received = true
					if r.Header.Get("X-Request-Id") != span.RequestID || r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
						t.Error("correlation or privacy")
					}
					trace, parent, _, ok := telemetry.ParseTraceparent(r.Header.Get("traceparent"))
					if !ok || trace != span.TraceID || parent != span.SpanID {
						t.Error("outbound span missing")
					}
					body, e := io.ReadAll(io.LimitReader(r.Body, 4097))
					if e != nil || len(body) > 4096 {
						t.Error("notice body bound")
					}
					var payload map[string]any
					if json.Unmarshal(body, &payload) != nil || payload["event"] != eventType {
						t.Error("notice event")
					}
					w.WriteHeader(204)
				}))
				defer sink.Close()
				t.Setenv("EXPIRY_NOTICE_URL", sink.URL)
				c := &config.Config{Alerting: config.AlertingConfig{AllowLoopbackHTTP: true}}
				s := &Server{base: c}
				result := s.sendAlert(telemetry.ContextWithSpan(context.Background(), span), c, config.AlertChannel{ID: "fixture", Kind: "webhook", URLEnv: "EXPIRY_NOTICE_URL"}, alertPayload{Event: eventType, Operational: &event, DeliveryID: "fixture-delivery"})
				if !result.Delivered || result.HTTPStatus != 204 || !received {
					t.Fatal("controlledHTTPdelivery failed", result)
				}
			})
		}
	}
}
