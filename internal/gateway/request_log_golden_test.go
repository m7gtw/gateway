package gateway

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/telemetry"
)

// The request log and the upstream attempt log are a product surface:
// stdout, OTLP and every search by ID read them. These lines are what the
// gateway wrote before their encoding was made cheaper (typed attributes,
// no per-record set in the context handler); the fields, their order,
// their types and the level must not change; new fields are added after
// the existing ones (the identity hierarchy, key, principal, team
// and organization, on every line of a request). Only the time, the generated
// span IDs and the durations vary between runs, and are masked.
func TestRequestAndAttemptLogRecordsUnchanged(t *testing.T) {
	var rec bodyRecorder
	s := fixture(t, rec.server(t, 200))
	var out lockedBuffer
	s.log = telemetry.WithContextLogger(slog.New(slog.NewJSONHandler(&out, nil)))
	r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"public","messages":[{"role":"user","content":"hi"}]}`))
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Set("X-Request-Id", "req-golden-1")
	r.Header.Set("traceparent", "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("status %d %s", w.Code, w.Body.String())
	}
	mask := regexp.MustCompile(`"time":"[^"]+"|"(span_id|parent_span_id)":"[0-9a-f]{16}"|"duration_ms":\d+`)
	got := mask.ReplaceAllStringFunc(strings.TrimSpace(out.text()), func(m string) string {
		return m[:strings.Index(m, ":")+1] + "*"
	})
	want := strings.Join([]string{
		`{"time":*,"level":"INFO","msg":"upstream_attempt","request_id":"req-golden-1","correlation_id":"req-golden-1","trace_id":"0af7651916cd43dd8448eb211c80319c","span_id":*,"parent_span_id":*,"provider":"a","model":"public","status":200,"result":"response","duration_ms":*,"key_id":"test","principal":"app","team":"platform","organization_id":"","created_by":"yaml"}`,
		`{"time":*,"level":"INFO","msg":"request","request_id":"req-golden-1","correlation_id":"req-golden-1","trace_id":"0af7651916cd43dd8448eb211c80319c","span_id":*,"method":"POST","route":"POST /v1/chat/completions","status":200,"duration_ms":*,"principal":"app","key_id":"test","team":"platform","operation":"chat","model":"public","organization_id":"","created_by":"yaml"}`,
	}, "\n")
	if got != want {
		t.Fatalf("log records changed\n got:\n%s\nwant:\n%s", got, want)
	}
}
