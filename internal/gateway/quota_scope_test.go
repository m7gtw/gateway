package gateway

import (
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/quotarepo"
	"net/http/httptest"
	"testing"
)

func TestQuotaScopeUnqualifiedCandidatesDetectWithoutAttribution(t *testing.T) {
	c := &config.Config{Features: map[string]bool{"budget_limits": true, "provider_budget_limits": true}, Providers: []config.Provider{{ID: "provider_one", Protocol: "openai"}, {ID: "provider_two", Protocol: "openai"}}}
	s := &Server{}
	s.config.Store(c)
	m := &config.Model{ID: "public", Targets: []config.Target{{Provider: "provider_one", Model: "upstream"}, {Provider: "provider_two", Model: "upstream"}}}
	r := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	r.Header.Set("X-Provider-ID", "forged")
	a := s.quotaAdmission(r, &usageState{keyID: "key_id", model: "public"}, m, "chat", []byte(`{"messages":[{"role":"user","content":"hello"}],"max_tokens":1}`), nil)
	if a.ProviderID != "" || a.ProfileError != "unsupported_operation_or_routing" || len(a.ProviderCandidates) != 2 {
		t.Fatal("unqualified route invented selected target", a.ProviderID, a.ProfileError)
	}
	policy := config.QuotaPolicy{Subject: "provider", SubjectID: "provider_two"}
	if !quotarepo.Matching(policy, a, quotarepo.QuotaAttribution{}) {
		t.Fatal("unqualified route could bypass candidate budget")
	}
	a.ProviderID = "provider_one"
	if quotarepo.Matching(policy, a, quotarepo.QuotaAttribution{}) {
		t.Fatal("candidate overrode actual selected provider")
	}
}
