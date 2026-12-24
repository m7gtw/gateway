package config

import (
	"encoding/json"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

func TestFederatedMFAConfigBoundsOwnershipAndFiniteAuthority(t *testing.T) {
	age := int64(0)
	good := []FederatedMFAPolicy{{ProviderID: "corp", OIDC: &OIDCMFAProof{AllowedACR: []string{"urn:strong"}, RequiredAMR: []string{"pwd", "otp"}, MaxAuthAgeSeconds: &age}}, {ProviderID: "saml", SAML: &SAMLMFAProof{AllowedAuthnContexts: []string{"urn:strong"}}}}
	if ValidateFederatedMFAPolicies(good) != nil {
		t.Fatal("valid proofs rejected")
	}
	copy := CloneFederatedMFAPolicies(good)
	copy[0].OIDC.AllowedACR[0] = "modified"
	*copy[0].OIDC.MaxAuthAgeSeconds = 5
	if good[0].OIDC.AllowedACR[0] != "urn:strong" || age != 0 {
		t.Fatal("borrowed proof storage")
	}
	for _, mutate := range []func([]FederatedMFAPolicy){func(p []FederatedMFAPolicy) { p[0].OIDC.RequiredAMR = nil; p[0].OIDC.AllowedACR = nil }, func(p []FederatedMFAPolicy) { p[0].SAML = &SAMLMFAProof{AllowedAuthnContexts: []string{"x"}} }, func(p []FederatedMFAPolicy) { p[0].OIDC.ContextClaim = "arbitrary.path" }, func(p []FederatedMFAPolicy) { p[0].OIDC.RequiredAMR = []string{"otp", "otp"} }, func(p []FederatedMFAPolicy) { p[0].OIDC.RequiredAMR = []string{"two words"} }, func(p []FederatedMFAPolicy) { p[0].OIDC.AllowedACR = []string{strings.Repeat("x", 257)} }, func(p []FederatedMFAPolicy) { p[0].ProviderID = "saml" }, func(p []FederatedMFAPolicy) { *p[0].OIDC.MaxAuthAgeSeconds = 86401 }} {
		p := CloneFederatedMFAPolicies(good)
		mutate(p)
		if ValidateFederatedMFAPolicies(p) == nil {
			t.Fatal("invalid proof admitted")
		}
	}
	raw, e := json.Marshal(CloneFederatedMFAPolicies([]FederatedMFAPolicy{{ProviderID: "corp", OIDC: &OIDCMFAProof{RequiredAMR: []string{"otp"}}}}))
	if e != nil || strings.Contains(string(raw), `"allowed_acr":null`) || !strings.Contains(string(raw), `"allowed_acr":[]`) {
		t.Fatal("empty proof arrays must remain canonical")
	}
	for _, raw := range []string{`null`, `[{"provider_id":"corp","oidc":null}]`, `[{"provider_id":"corp","oidc":{"context_claim":"acr","allowed_acr":[],"required_amr":["otp"],"max_auth_age_seconds":null},"saml":null}]`, `[{"provider_id":"corp","oidc":{"context_claim":"acr","allowed_acr":[],"required_amr":["otp"],"required_amr":[],"max_auth_age_seconds":null}}]`, `[{"provider_id":"corp","oidc":{"context_claim":"acr","allowed_acr":[],"required_amr":["otp"]}}]`} {
		var p FederatedMFAPolicies
		if json.Unmarshal([]byte(raw), &p) == nil {
			t.Fatal("ambiguous/incomplete persisted authority accepted")
		}
	}
	var p FederatedMFAPolicies
	if e = yaml.Unmarshal([]byte("- provider_id: corp\n  oidc:\n    required_amr: [otp]\n"), &p); e != nil || p[0].OIDC.ContextClaim != "acr" || p[0].OIDC.MaxAuthAgeSeconds != nil {
		t.Fatal("YAML defaults", e)
	}
	old := FederatedMFAFingerprint(good)
	p2 := CloneFederatedMFAPolicies(good)
	p2[0].OIDC.ContextClaim = "acr"
	p2[0].OIDC.RequiredAMR = []string{"otp", "pwd"}
	if FederatedMFAFingerprint(p2) != old {
		t.Fatal("equivalent proof sets drifted")
	}
	if !KnownFeature("federated_mfa") || !RuntimeMutableFeature("federated_mfa") || TenantPlanFeature("federated_mfa") || !(&Config{}).FeatureOn("federated_mfa") {
		t.Fatal("operator default/flag")
	}
}
