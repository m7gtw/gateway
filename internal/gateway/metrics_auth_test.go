package gateway

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// Metrics_auth off keeps /metrics open; on, it answers only a bearer
// key holding metrics:read (or *): no bearer and an unknown one get 401, a
// valid key without the scope 403, and the scrape key 200.
func TestMetricsAuthentication(t *testing.T) {
	s := fixture(t, "http://127.0.0.1:1/v1")
	c := s.config.Load()
	scrape := "metrics-scrape-key-0123456789"
	digest := sha256.Sum256([]byte(scrape))
	wildcard := "wildcard-scope-key-0123456789"
	wdigest := sha256.Sum256([]byte(wildcard))
	c.Keys = append(c.Keys,
		config.Key{ID: "prometheus", Principal: "prometheus", Kind: "service_account", SHA256: hex.EncodeToString(digest[:]), Scopes: []string{"metrics:read"}},
		config.Key{ID: "everything", Principal: "ops", Kind: "service_account", SHA256: hex.EncodeToString(wdigest[:]), Scopes: []string{"*"}})
	scrapeWith := func(token string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", "/metrics", nil)
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	if w := scrapeWith(""); w.Code != 200 || !strings.Contains(w.Body.String(), "# TYPE") {
		t.Fatalf("flag off: %d", w.Code)
	}
	c.Features["metrics_auth"] = true
	for token, want := range map[string]int{"": 401, "not-a-gateway-key-at-all": 401, testToken: 403, scrape: 200, wildcard: 200} {
		w := scrapeWith(token)
		if w.Code != want {
			t.Fatalf("token %q: %d, want %d: %s", token, w.Code, want, w.Body.String())
		}
		if want == 401 && !strings.HasPrefix(w.Header().Get("WWW-Authenticate"), "Bearer") {
			t.Fatal("401 without a Bearer challenge")
		}
		if want != 200 && strings.Contains(w.Body.String(), "# TYPE") {
			t.Fatal("series leaked on a refusal")
		}
	}
	// The endpoint flag still gates everything.
	c.Features["metrics_endpoint"] = false
	if w := scrapeWith(scrape); w.Code != 404 {
		t.Fatalf("endpoint off: %d", w.Code)
	}
}
