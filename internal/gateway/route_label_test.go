package gateway

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
)

// Regression: since the panic guard served a copy of the request, every
// log line, Prometheus series and span carried route="unmatched".
func TestRouteLabelSurvivesThePanicGuard(t *testing.T) {
	s := fixture(t, "http://localhost:12345/v1")
	var logs bytes.Buffer
	s.log = slog.New(slog.NewJSONHandler(&logs, nil))
	call(s, "GET", "/v1/models", testToken, "")
	metrics := call(s, "GET", "/metrics", "", "").Body.String()
	if !strings.Contains(metrics, `route="GET /v1/models"`) || strings.Contains(metrics, `route="unmatched",status="200"`) {
		t.Fatalf("route label lost:\n%s", metrics)
	}
	if !strings.Contains(logs.String(), `"route":"GET /v1/models"`) {
		t.Fatalf("request log route lost: %s", logs.String())
	}
}
