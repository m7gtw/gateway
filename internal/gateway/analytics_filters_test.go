package gateway

import (
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestAnalyticsExactFilterValidation(t *testing.T) {
	for _, raw := range []string{"provider=%zz", "provider=a;b"} {
		w := httptest.NewRecorder()
		if _, ok := analyticsFilter(w, httptest.NewRequest("GET", "/?"+raw, nil), "authorized-team"); ok || w.Code != 400 {
			t.Fatalf("malformed query silently broadened: %s", raw)
		}
	}
	for _, field := range []string{"principal", "model", "team", "provider", "key_id", "operation"} {
		for _, values := range [][]string{{"a", "b"}, {strings.Repeat("x", 257)}, {"line\nbreak"}, {"\x7f"}, {string([]byte{255})}} {
			q := url.Values{field: values}
			r := httptest.NewRequest("GET", "/?"+q.Encode(), nil)
			w := httptest.NewRecorder()
			if _, ok := analyticsFilter(w, r, "authorized-team"); ok || w.Code != 400 {
				t.Fatalf("accepted invalid %s (%q): %d", field, values, w.Code)
			}
		}
	}
	// Exact IDs retain whitespace/case and are SQL parameters, never expressions.
	q := url.Values{"provider": {"Provider-A"}, "key_id": {strings.Repeat("x", 256)}, "operation": {"chat"}, "team": {"user-supplied"}, "model": {"literal' OR 1=1 --"}}
	w := httptest.NewRecorder()
	f, ok := analyticsFilter(w, httptest.NewRequest("GET", "/?"+q.Encode(), nil), "authorized-team")
	if !ok || f.Team != "authorized-team" || f.Provider != "Provider-A" || len(f.KeyID) != 256 || f.Model != q.Get("model") || f.Operation != "chat" {
		t.Fatalf("filter changed or bypassed authorized team: %+v", f)
	}
}
