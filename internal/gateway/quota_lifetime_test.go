package gateway

import (
	"github.com/m7gtw/gateway/internal/store"
	"net/http/httptest"
	"testing"
)

func TestQuotaLifetimeRefusalHasNoRetryClock(t *testing.T) {
	for _, tc := range []struct {
		dimension string
		after     int
		want      string
	}{{"lifetime", 0, ""}, {"day", 60, "60"}} {
		w := httptest.NewRecorder()
		(&Server{}).quotaExceeded(w, httptest.NewRequest("GET", "/", nil), &store.QuotaExceeded{PolicyID: "policy", Dimension: tc.dimension, RetryAfter: tc.after})
		if w.Code != 429 || w.Header().Get("Retry-After") != tc.want || w.Header().Get("X-Gateway-Quota-Dimension") != tc.dimension {
			t.Fatal("quota refusal invented or lost reset hints")
		}
	}
}
