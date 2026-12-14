package gateway

import (
	"net/http/httptest"
	"testing"

	"github.com/m7gtw/gateway/internal/store"
)

// The child template is an exact typed object: unknown or misspelled
// fields are refused rather than silently dropped.
func TestQuotaPolicyInputChildExactFields(t *testing.T) {
	for _, tc := range []struct {
		body string
		ok   bool
	}{
		{`{"version":1,"base_fingerprint":"x","policy":{"id":"tree","subject":"team","subject_id":"acme","child":{"selector":"key","tpm":10}}}`, true},
		{`{"version":1,"base_fingerprint":"x","policy":{"id":"tree","subject":"team","subject_id":"acme","child":{"selector":"key","tpms":10}}}`, false},
		{`{"version":1,"base_fingerprint":"x","policy":{"id":"tree","subject":"team","subject_id":"acme","child":null}}`, false},
		{`{"version":1,"base_fingerprint":"x","policy":{"id":"tree","subject":"team","subject_id":"acme","Child":{"selector":"key","tpm":10}}}`, false},
	} {
		w := httptest.NewRecorder()
		input, ok := decodeQuotaPolicyInput(w, []byte(tc.body))
		if ok != tc.ok {
			t.Fatalf("%s: ok=%v status=%d body=%s", tc.body, ok, w.Code, w.Body.String())
		}
		if ok && (input.Policy.Child == nil || input.Policy.Child.Selector != "key" || input.Policy.Child.TPM != 10) {
			t.Fatalf("child not decoded: %+v", input.Policy.Child)
		}
	}
}

func TestQuotaExceededNamesChildScope(t *testing.T) {
	w := httptest.NewRecorder()
	(&Server{}).quotaExceeded(w, httptest.NewRequest("GET", "/", nil), &store.QuotaExceeded{PolicyID: "tree", Dimension: "tokens", Child: true, RetryAfter: 3})
	if w.Code != 429 || w.Header().Get("X-Gateway-Quota-Scope") != "child" || w.Header().Get("X-Gateway-Quota-Policy") != "tree" {
		t.Fatalf("child refusal: %d %v", w.Code, w.Header())
	}
	w = httptest.NewRecorder()
	(&Server{}).quotaExceeded(w, httptest.NewRequest("GET", "/", nil), &store.QuotaExceeded{PolicyID: "tree", Dimension: "tokens"})
	if w.Header().Get("X-Gateway-Quota-Scope") != "" {
		t.Fatal("parent refusal named a child scope")
	}
}
