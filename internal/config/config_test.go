package config

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
)

// fixtureValidationDatabase supplies a URL for config loaders that never dial it.
func fixtureValidationDatabase(t *testing.T) {
	t.Helper()
	t.Setenv(DefaultDatabaseURLEnv, "postgres://example.invalid/validation")
}

// fixtureKeys declares the platform team through its bootstrap keys, the
// same declaration used to seed the team directory at startup.
func fixtureKeys(keys ...Key) []Key {
	for i := range keys {
		if keys[i].Team == "" {
			keys[i].Team = "platform"
		}
	}
	return keys
}

func TestValidateEmptyInferenceConfiguration(t *testing.T) {
	t.Setenv("TEST_EMPTY_CONFIGURATION_DATABASE", "postgres://localhost/gateway")
	t.Setenv("TEST_EMPTY_CONFIGURATION_ENCRYPTION", strings.Repeat("a1", 32))
	adminHash := sha256.Sum256([]byte("empty configuration test admin"))
	t.Setenv("TEST_EMPTY_CONFIGURATION_ADMIN", hex.EncodeToString(adminHash[:]))
	t.Setenv("TEST_EMPTY_CONFIGURATION_SESSION", strings.Repeat("ab", 24))
	t.Setenv("TEST_EMPTY_CONFIGURATION_PROVIDER", "synthetic")
	for _, tc := range []struct {
		name                        string
		providerManagement, aliases bool
		withProvider                bool
		want                        string
	}{
		{name: "both enabled", providerManagement: true, aliases: true},
		{name: "both disabled", want: "features.provider_management and features.admin_model_editor"},
		{name: "only provider management", providerManagement: true, want: "features.admin_model_editor"},
		{name: "only alias management", aliases: true, want: "features.provider_management"},
		{name: "provider already declared", withProvider: true, aliases: true},
		{name: "provider declared without alias management", withProvider: true, providerManagement: true, want: "models are required unless features.admin_model_editor"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &Config{
				Version: 1,
				Features: map[string]bool{
					"ui":                  true,
					"provider_management": tc.providerManagement,
					"admin_model_editor":  tc.aliases,
				},
				Storage: Storage{
					DatabaseURLEnv:           "TEST_EMPTY_CONFIGURATION_DATABASE",
					ProviderEncryptionKeyEnv: "TEST_EMPTY_CONFIGURATION_ENCRYPTION",
				},
				Admin: Admin{
					TokenSHA256Env: "TEST_EMPTY_CONFIGURATION_ADMIN",
					SessionKeyEnv:  "TEST_EMPTY_CONFIGURATION_SESSION",
				},
			}
			if tc.withProvider {
				c.Providers = []Provider{{ID: "example", Protocol: "openai", BaseURL: "https://example.test/v1", APIKeyEnv: "TEST_EMPTY_CONFIGURATION_PROVIDER"}}
			}
			for _, validate := range []func() error{c.Validate, c.ValidateCandidate} {
				err := validate()
				if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
					t.Fatalf("validation error = %v, want %q", err, tc.want)
				}
			}
		})
	}
}

func TestValidateRejectsUnknownModelAndMissingSecret(t *testing.T) {
	h := sha256.Sum256([]byte("a-long-random-token"))
	c := &Config{Version: 1, Keys: fixtureKeys(Key{ID: "k", Principal: "app", Kind: "virtual", SHA256: hex.EncodeToString(h[:]), AllowedModels: []string{"missing"}}), Providers: []Provider{{ID: "p", Protocol: "openai", BaseURL: "https://example.org/v1", APIKeyEnv: "TEST_MISSING_KEY"}}, Models: []Model{{ID: "known", Targets: []Target{{Provider: "p", Model: "model"}}}}}
	if err := c.Validate(); err == nil {
		t.Fatal("expected missing provider secret")
	}
	t.Setenv("TEST_MISSING_KEY", "secret")
	if err := c.Validate(); err == nil {
		t.Fatal("expected unknown model error")
	}
	c.Keys[0].AllowedModels = []string{"known"}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	c.Keys[0].Team = ""
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "keys[0].team is required") {
		t.Fatalf("missing bootstrap key team: %v", err)
	}
	c.Keys[0].Team = " platform "
	if err := c.Validate(); err == nil {
		t.Fatal("expected invalid team")
	}
	c.Keys[0].Team = "platform"
	c.Features = map[string]bool{"request_logs": true}
	if err := c.Validate(); err == nil {
		t.Fatal("request_logs must require ui and analytics")
	}
	c.Features = map[string]bool{"audit_explorer": true}
	if err := c.Validate(); err == nil || !RuntimeMutableFeature("audit_explorer") {
		t.Fatal("audit_explorer must require UI and permit runtime disablement")
	}
	c.Features = map[string]bool{"request_log_export": true}
	if err := c.Validate(); err == nil {
		t.Fatal("request_log_export must require request_logs")
	}
	c.Features = map[string]bool{"request_log_status_code": true}
	if c.Validate() == nil {
		t.Fatal("request_log_status_code must require request_logs")
	}
	c.Features = map[string]bool{"audit_export": true}
	if c.Validate() == nil {
		t.Fatal("audit_export must require audit_explorer")
	}
	c.Features = map[string]bool{"analytics_comparison": true}
	if c.Validate() == nil {
		t.Fatal("analytics_comparison must require usage_analytics")
	}
	c.Features = map[string]bool{"analytics_status_breakdown": true}
	if c.Validate() == nil {
		t.Fatal("analytics_status_breakdown must require usage_analytics")
	}
}

func TestManualPriceBookValidatesExactSourceAndDecimalRates(t *testing.T) {
	t.Setenv("TEST_PRICE_PROVIDER_KEY", "secret")
	h := sha256.Sum256([]byte("client-token"))
	c := &Config{
		Version:   1,
		Features:  map[string]bool{"manual_price_catalog": true},
		Keys:      fixtureKeys(Key{ID: "k", Principal: "app", Kind: "virtual", SHA256: hex.EncodeToString(h[:]), AllowedModels: []string{"public"}}),
		Providers: []Provider{{ID: "deepinfra", Protocol: "openai", BaseURL: "https://api.deepinfra.com/v1/openai", APIKeyEnv: "TEST_PRICE_PROVIDER_KEY"}},
		Models:    []Model{{ID: "public", Targets: []Target{{Provider: "deepinfra", Model: "lab/open-model"}}}},
		PriceBook: []ManualPrice{{ProviderID: "deepinfra", ModelID: "lab/open-model", InputPerMillion: "0.10", OutputPerMillion: "0.35", EffectiveFrom: "2026-10-23T00:00:00Z", SourceURL: "https://deepinfra.com/models/lab/open-model"}},
	}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	bad := []ManualPrice{
		{ProviderID: "deepinfra", ModelID: "lab/open-model", InputPerMillion: "NaN", OutputPerMillion: "0.35", EffectiveFrom: "2026-10-23T00:00:00Z", SourceURL: "https://deepinfra.com/models/lab/open-model"},
		{ProviderID: "deepinfra", ModelID: "lab/open-model", InputPerMillion: "-1", OutputPerMillion: "0.35", EffectiveFrom: "2026-10-23T00:00:00Z", SourceURL: "https://deepinfra.com/models/lab/open-model"},
		{ProviderID: "deepinfra", ModelID: "lab/open-model", InputPerMillion: "0.10", OutputPerMillion: "0.35", EffectiveFrom: "bad", SourceURL: "https://deepinfra.com/models/lab/open-model"},
		{ProviderID: "deepinfra", ModelID: "lab/open-model", InputPerMillion: "0.10", OutputPerMillion: "0.35", EffectiveFrom: "2026-10-23T00:00:00Z", SourceURL: "https://user:secret@deepinfra.com/models"},
		{ProviderID: "deepinfra", ModelID: "lab/open-model", InputPerMillion: "0.10", OutputPerMillion: "0.35", EffectiveFrom: "2026-10-23T00:00:00Z", SourceURL: "javascript:alert(1)"},
	}
	for _, price := range bad {
		c.PriceBook[0] = price
		if err := c.Validate(); err == nil {
			t.Fatalf("invalid price accepted: %+v", price)
		}
	}
	c.PriceBook = []ManualPrice{{ProviderID: "deepinfra", ModelID: "lab/open-model", InputPerMillion: "0", OutputPerMillion: "0.35", EffectiveFrom: "2026-10-23T00:00:00Z", SourceURL: "https://deepinfra.com/models/lab/open-model"}}
	c.PriceBook = append(c.PriceBook, c.PriceBook[0])
	if err := c.Validate(); err == nil {
		t.Fatal("duplicate provider/model price accepted")
	}
	// Service-tier prices: named tiers only, input and output
	// required, the same decimal bounds as the standard price.
	c.PriceBook = c.PriceBook[:1]
	c.PriceBook[0].ServiceTiers = map[string]ManualTierPrice{"priority": {InputPerMillion: "0.2", OutputPerMillion: "0.7", CacheReadPerMillion: "0.02"}, "flex": {InputPerMillion: "0.05", OutputPerMillion: "0.175"}}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, tiers := range []map[string]ManualTierPrice{
		{"scale": {InputPerMillion: "1", OutputPerMillion: "1"}},
		{"default": {InputPerMillion: "1", OutputPerMillion: "1"}},
		{"priority": {InputPerMillion: "1"}},
		{"priority": {InputPerMillion: "1", OutputPerMillion: "-1"}},
		{"priority": {InputPerMillion: "1", OutputPerMillion: "1", CacheWritePerMillion: "1e3"}},
	} {
		c.PriceBook[0].ServiceTiers = tiers
		if err := c.Validate(); err == nil {
			t.Fatalf("invalid tier accepted: %+v", tiers)
		}
	}
}

func TestTeamPolicyValidationRejectsImplicitAccess(t *testing.T) {
	t.Setenv("TEST_TEAM_POLICY_PROVIDER", "secret")
	h := sha256.Sum256([]byte("a-long-random-token"))
	c := &Config{
		Version:      1,
		Keys:         []Key{{ID: "k", Principal: "app", Team: "platform", Kind: "virtual", SHA256: hex.EncodeToString(h[:]), AllowedModels: []string{"known"}}},
		Providers:    []Provider{{ID: "p", Protocol: "openai", BaseURL: "https://example.org/v1", APIKeyEnv: "TEST_TEAM_POLICY_PROVIDER"}},
		Models:       []Model{{ID: "known", Targets: []Target{{Provider: "p", Model: "upstream"}}}},
		TeamPolicies: []TeamPolicy{{Team: "platform", AllowedModels: []string{"known"}, Scopes: []string{"route:models", "route:chat"}}},
	}
	if err := c.Validate(); err != nil {
		t.Fatalf("valid policy: %v", err)
	}
	for _, policy := range []TeamPolicy{
		{Team: "platform", AllowedModels: []string{"*"}, Scopes: []string{"route:models"}},
		{Team: "platform", AllowedModels: []string{"missing"}, Scopes: []string{"route:models"}},
		{Team: "platform", AllowedModels: []string{"known", "known"}, Scopes: []string{"route:models"}},
		{Team: "platform", AllowedModels: []string{"known"}, Scopes: []string{"route:*"}},
		{Team: "platform", AllowedModels: []string{"known"}, Scopes: []string{"route:unknown"}},
	} {
		c.TeamPolicies[0] = policy
		if err := c.Validate(); err == nil {
			t.Fatalf("unsafe policy accepted: %+v", policy)
		}
	}
	c.TeamPolicies[0] = TeamPolicy{Team: "platform", AllowedModels: []string{"known"}, Scopes: []string{"route:models"}}
	c.TeamPolicies = append(c.TeamPolicies, c.TeamPolicies[0])
	if err := c.Validate(); err == nil {
		t.Fatal("duplicate team policy accepted")
	}
	if RuntimeMutableFeature("team_policy_enforcement") || RuntimeMutableFeature("team_policy_management") {
		t.Fatal("team policy flags must require rollout")
	}
}

func TestCapabilityRequiresExplicitSafePath(t *testing.T) {
	t.Setenv("TEST_PROVIDER_KEY", "secret")
	h := sha256.Sum256([]byte("a-long-random-token"))
	c := &Config{Version: 1, Keys: fixtureKeys(Key{ID: "k", Principal: "app", Kind: "virtual", SHA256: hex.EncodeToString(h[:]), AllowedModels: []string{"reranker"}}), Providers: []Provider{{ID: "p", Protocol: "openai", BaseURL: "https://example.org/v1", APIKeyEnv: "TEST_PROVIDER_KEY"}}, Models: []Model{{ID: "reranker", Capabilities: []string{"rerank"}, Targets: []Target{{Provider: "p", Model: "native"}}}}}
	if err := c.Validate(); err == nil {
		t.Fatal("expected missing custom path rejection")
	}
	c.Models[0].Targets[0].Paths = map[string]string{"rerank": "//evil.example/rerank"}
	if err := c.Validate(); err == nil {
		t.Fatal("expected unsafe path rejection")
	}
	c.Models[0].Targets[0].Paths["rerank"] = "/rerank"
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestMCPScopesRejectInvalidTeamAndDuplicates(t *testing.T) {
	t.Setenv("TEST_PROVIDER_KEY", "secret")
	h := sha256.Sum256([]byte("a-long-random-token"))
	c := &Config{Version: 1, Keys: fixtureKeys(Key{ID: "k", Principal: "app", Kind: "virtual", SHA256: hex.EncodeToString(h[:]), AllowedModels: []string{"known"}}), Providers: []Provider{{ID: "p", Protocol: "openai", BaseURL: "https://example.org/v1", APIKeyEnv: "TEST_PROVIDER_KEY"}}, Models: []Model{{ID: "known", Targets: []Target{{Provider: "p", Model: "upstream"}}}}, MCP: []MCPServer{{ID: "knowledge", Name: "Knowledge base", Transport: "streamable_http", URL: "https://example.org/mcp", Scopes: []string{"team:"}}}}
	if err := c.Validate(); err == nil {
		t.Fatal("empty team scope accepted")
	}
	c.MCP[0].Scopes = []string{"team:platform", "team:platform"}
	if err := c.Validate(); err == nil {
		t.Fatal("duplicate MCP scopes accepted")
	}
	c.MCP[0].Scopes = []string{"team:platform"}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestAnthropicProtocolAllowsLatentProviderAndChecksNativeCapability(t *testing.T) {
	t.Setenv("TEST_ANTHROPIC_KEY", "secret")
	h := sha256.Sum256([]byte("client-secret"))
	c := &Config{Version: 1, Keys: fixtureKeys(Key{ID: "k", Principal: "app", Kind: "virtual", SHA256: hex.EncodeToString(h[:]), AllowedModels: []string{"native"}}), Providers: []Provider{{ID: "anthropic", Protocol: "anthropic", BaseURL: "https://api.anthropic.com/v1", APIKeyEnv: "TEST_ANTHROPIC_KEY", APIVersion: "2023-06-01"}}, Models: []Model{{ID: "native", Capabilities: []string{"messages"}, Targets: []Target{{Provider: "anthropic", Model: "claude-test"}}}}}
	if err := c.Validate(); err != nil {
		t.Fatal("configured provider should be valid while its route flag is disabled:", err)
	}
	c.Features = map[string]bool{"anthropic_messages": true}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	// Chat is translated to Messages, but one alias never
	// serves both routes, and OpenAI-only capabilities stay refused.
	c.Models[0].Capabilities = []string{"chat"}
	if err := c.Validate(); err != nil {
		t.Fatal("translated chat alias rejected:", err)
	}
	// Responses reaches Anthropic through the canonical chat format (ADR
	// 0172), but still one capability per alias.
	c.Models[0].Capabilities = []string{"responses"}
	if err := c.Validate(); err != nil {
		t.Fatal("translated responses alias rejected:", err)
	}
	for _, caps := range [][]string{{"chat", "messages"}, {"responses", "messages"}, {"embeddings"}} {
		c.Models[0].Capabilities = caps
		if err := c.Validate(); err == nil {
			t.Fatalf("capabilities %v accepted for native provider", caps)
		}
	}
	c.Models[0].Capabilities = []string{"messages"}
	c.Providers[0].APIVersion = "not-a-version"
	if err := c.Validate(); err == nil {
		t.Fatal("malformed Anthropic version accepted")
	}
}

func TestGeminiProtocolAllowsLatentProviderAndChecksSafeNativeTarget(t *testing.T) {
	t.Setenv("TEST_GEMINI_KEY", "secret")
	h := sha256.Sum256([]byte("client-secret"))
	c := &Config{Version: 1, Keys: fixtureKeys(Key{ID: "k", Principal: "app", Kind: "virtual", SHA256: hex.EncodeToString(h[:]), AllowedModels: []string{"native"}}), Providers: []Provider{{ID: "gemini", Protocol: "gemini", BaseURL: "https://generativelanguage.googleapis.com/v1beta", APIKeyEnv: "TEST_GEMINI_KEY"}}, Models: []Model{{ID: "native", Capabilities: []string{"generate_content"}, Targets: []Target{{Provider: "gemini", Model: "gemini-2.5-flash"}}}}}
	if err := c.Validate(); err != nil {
		t.Fatal("configured provider should be valid while its route flag is disabled:", err)
	}
	c.Features = map[string]bool{"gemini_generate_content": true}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	// Chat is served by translation to generateContent; one
	// alias cannot mix it with the native route or other operations.
	c.Models[0].Capabilities = []string{"chat"}
	if err := c.Validate(); err != nil {
		t.Fatal("Gemini refused translated chat:", err)
	}
	for _, mixed := range [][]string{{"chat", "generate_content"}, {"embeddings"}} {
		c.Models[0].Capabilities = mixed
		if err := c.Validate(); err == nil {
			t.Fatalf("Gemini accepted capabilities %v", mixed)
		}
	}
	c.Models[0].Capabilities = []string{"generate_content"}
	c.Models[0].Targets[0].Model = "../other?key=leak"
	if err := c.Validate(); err == nil {
		t.Fatal("unsafe target model accepted")
	}
	c.Models[0].Targets[0].Model = "gemini-2.5-flash"
	c.Providers[0].BaseURL += "?key=leak"
	if err := c.Validate(); err == nil {
		t.Fatal("Gemini query in base URL accepted")
	}
}

func TestSystemOneProtocolsAllowLatentProviderAndCheckCompatibleTarget(t *testing.T) {
	t.Setenv("TEST_SYSTEMONE_KEY", "secret")
	h := sha256.Sum256([]byte("client-secret"))
	c := &Config{Version: 1, Keys: fixtureKeys(Key{ID: "k", Principal: "app", Kind: "virtual", SHA256: hex.EncodeToString(h[:]), AllowedModels: []string{"native"}}), Providers: []Provider{{ID: "typesafe", Protocol: "systemone", BaseURL: "https://api.typesafe.ai/v1", APIKeyEnv: "TEST_SYSTEMONE_KEY"}}, Models: []Model{{ID: "native", Capabilities: []string{"systemone"}, Targets: []Target{{Provider: "typesafe", Model: "jev"}}}}}
	if err := c.Validate(); err != nil {
		t.Fatal("configured provider should be valid while its route flag is disabled:", err)
	}
	c.Features = map[string]bool{"systemone_decisions": true}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	c.Models[0].Capabilities = []string{"chat"}
	if err := c.Validate(); err == nil {
		t.Fatal("System One provider accepted chat")
	}
	c.Models[0].Capabilities = []string{"systemone"}
	c.Providers[0].BaseURL += "?secret=leak"
	if err := c.Validate(); err == nil {
		t.Fatal("native provider accepted query in base URL")
	}
	c.Providers[0].BaseURL = "https://api.cloudflare.com/client/v4/accounts/account-id"
	c.Providers[0].Protocol = "cloudflare_ai"
	c.Models[0].Targets[0].Model = "clef"
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	c.Models[0].Targets[0].Model = "../other"
	if err := c.Validate(); err == nil {
		t.Fatal("Cloudflare accepted unsafe model path")
	}
	c.Models[0].Targets[0].Model = "clef-flash"
	c.Models[0].Targets[0].Paths = map[string]string{"systemone": "/other"}
	if err := c.Validate(); err == nil {
		t.Fatal("Cloudflare accepted custom generated path")
	}
	c.Models[0].Targets[0].Paths = nil
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestResponsesCapabilityAllowsLatentModelAndChecksOpenAIProtocol(t *testing.T) {
	t.Setenv("TEST_RESPONSES_KEY", "secret")
	h := sha256.Sum256([]byte("client-secret"))
	c := &Config{Version: 1, Keys: fixtureKeys(Key{ID: "k", Principal: "app", Kind: "virtual", SHA256: hex.EncodeToString(h[:]), AllowedModels: []string{"native"}}), Providers: []Provider{{ID: "openai", Protocol: "openai", BaseURL: "https://api.openai.com/v1", APIKeyEnv: "TEST_RESPONSES_KEY"}}, Models: []Model{{ID: "native", Capabilities: []string{"chat", "responses"}, Targets: []Target{{Provider: "openai", Model: "gpt-test"}}}}}
	if err := c.Validate(); err != nil {
		t.Fatal("configured model should be valid while its route flag is disabled:", err)
	}
	c.Features = map[string]bool{"openai_responses": true}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	c.Providers[0].Protocol = "gemini"
	c.Features["gemini_generate_content"] = true
	if err := c.Validate(); err == nil {
		t.Fatal("Responses accepted with Gemini target")
	}
}

func TestRatePolicyValidationRejectsDuplicateAndInvalidLimits(t *testing.T) {
	t.Setenv("TEST_RATE_PROVIDER_KEY", "secret")
	h := sha256.Sum256([]byte("client-secret"))
	c := &Config{Version: 1, Keys: fixtureKeys(Key{ID: "k", Principal: "app", Kind: "virtual", SHA256: hex.EncodeToString(h[:]), AllowedModels: []string{"known"}}), Providers: []Provider{{ID: "p", Protocol: "openai", BaseURL: "https://example.org/v1", APIKeyEnv: "TEST_RATE_PROVIDER_KEY"}}, Models: []Model{{ID: "known", Targets: []Target{{Provider: "p", Model: "upstream"}}}}, RatePolicies: []RatePolicy{{ID: "team_rpm", Subject: "team", SubjectID: "platform", RPM: 100}}}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	c.RatePolicies = append(c.RatePolicies, c.RatePolicies[0])
	if err := c.Validate(); err == nil {
		t.Fatal("duplicate rate policy accepted")
	}
	c.RatePolicies = c.RatePolicies[:1]
	c.RatePolicies[0].RPM = 0
	if err := c.Validate(); err == nil {
		t.Fatal("zero RPM accepted")
	}
	c.RatePolicies[0].RPM = 100
	c.RatePolicies[0].Subject = "org"
	if err := c.Validate(); err == nil {
		t.Fatal("unsupported subject accepted")
	}
	// Max_concurrent alone is a policy; both zero, out of bounds or on
	// end users are not.
	c.RatePolicies[0] = RatePolicy{ID: "team_cap", Subject: "team", SubjectID: "platform", MaxConcurrent: 4}
	if err := c.Validate(); err != nil {
		t.Fatal("max_concurrent without rpm refused:", err)
	}
	c.RatePolicies[0].RPM = 60
	if err := c.Validate(); err != nil {
		t.Fatal("rpm with max_concurrent refused:", err)
	}
	for _, bad := range []RatePolicy{
		{ID: "none", Subject: "team", SubjectID: "platform"},
		{ID: "negative", Subject: "key", SubjectID: "k", MaxConcurrent: -1, RPM: 10},
		{ID: "huge", Subject: "key", SubjectID: "k", MaxConcurrent: MaxRateConcurrency + 1},
		{ID: "end_users", Subject: "end_user", SubjectID: "platform", RPM: 10, MaxConcurrent: 2, Disabled: true},
	} {
		c.RatePolicies[0] = bad
		if err := c.Validate(); err == nil {
			t.Fatalf("rate policy %s accepted", bad.ID)
		}
	}
}

func TestCatalogOnboardingRequiresDiscoveryAndModelEditor(t *testing.T) {
	t.Setenv("TEST_CATALOG_PROVIDER_KEY", "secret")
	t.Setenv("TEST_CATALOG_ADMIN_HASH", hex.EncodeToString(sha256.New().Sum(nil)))
	t.Setenv("TEST_CATALOG_SESSION_KEY", "a-session-key-with-more-than-32-bytes")
	t.Setenv("TEST_CATALOG_DATABASE_URL", "postgres://example.invalid/test")
	h := sha256.Sum256([]byte("client-secret"))
	c := &Config{
		Version:   1,
		Admin:     Admin{TokenSHA256Env: "TEST_CATALOG_ADMIN_HASH", SessionKeyEnv: "TEST_CATALOG_SESSION_KEY"},
		Storage:   Storage{DatabaseURLEnv: "TEST_CATALOG_DATABASE_URL"},
		Features:  map[string]bool{"ui": true, "catalog_onboarding": true},
		Keys:      fixtureKeys(Key{ID: "k", Principal: "app", Kind: "virtual", SHA256: hex.EncodeToString(h[:]), AllowedModels: []string{"known"}}),
		Providers: []Provider{{ID: "p", Protocol: "openai", BaseURL: "https://example.org/v1", APIKeyEnv: "TEST_CATALOG_PROVIDER_KEY"}},
		Models:    []Model{{ID: "known", Targets: []Target{{Provider: "p", Model: "upstream"}}}},
	}
	if err := c.Validate(); err == nil {
		t.Fatal("onboarding accepted without discovery and editor")
	}
	c.Features["external_model_catalog"] = true
	if err := c.Validate(); err == nil {
		t.Fatal("onboarding accepted without model editor")
	}
	c.Features["admin_model_editor"] = true
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	c.Features["external_model_catalog"] = false
	c.Features["authenticated_provider_catalog"] = true
	c.Features["catalog_onboarding"] = false
	if err := c.Validate(); err == nil {
		t.Fatal("authenticated catalog accepted without external catalog")
	}
	c.Features["external_model_catalog"] = true
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestAdminViewerRequiresDistinctCredentialAndUI(t *testing.T) {
	t.Setenv("TEST_VIEWER_PROVIDER_KEY", "secret")
	adminHash := sha256.Sum256([]byte("admin-token"))
	viewerHash := sha256.Sum256([]byte("viewer-token"))
	t.Setenv("TEST_VIEWER_ADMIN_HASH", hex.EncodeToString(adminHash[:]))
	t.Setenv("TEST_VIEWER_TOKEN_HASH", hex.EncodeToString(viewerHash[:]))
	t.Setenv("TEST_VIEWER_SESSION_KEY", "a-session-key-with-more-than-32-bytes")
	h := sha256.Sum256([]byte("client-secret"))
	c := &Config{
		Version:   1,
		Features:  map[string]bool{"admin_viewer": true},
		Admin:     Admin{TokenSHA256Env: "TEST_VIEWER_ADMIN_HASH", ViewerSHA256Env: "TEST_VIEWER_TOKEN_HASH", SessionKeyEnv: "TEST_VIEWER_SESSION_KEY"},
		Keys:      fixtureKeys(Key{ID: "k", Principal: "app", Kind: "virtual", SHA256: hex.EncodeToString(h[:]), AllowedModels: []string{"known"}}),
		Providers: []Provider{{ID: "p", Protocol: "openai", BaseURL: "https://example.org/v1", APIKeyEnv: "TEST_VIEWER_PROVIDER_KEY"}},
		Models:    []Model{{ID: "known", Targets: []Target{{Provider: "p", Model: "upstream"}}}},
	}
	if err := c.Validate(); err == nil {
		t.Fatal("viewer login accepted without UI")
	}
	c.Features["ui"] = true
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEST_VIEWER_TOKEN_HASH", hex.EncodeToString(adminHash[:]))
	if err := c.Validate(); err == nil {
		t.Fatal("viewer credential equal to admin accepted")
	}
	t.Setenv("TEST_VIEWER_TOKEN_HASH", "invalid")
	if err := c.Validate(); err == nil {
		t.Fatal("invalid viewer hash accepted")
	}
	if RuntimeMutableFeature("admin_viewer") {
		t.Fatal("viewer login must be a rollout flag")
	}
}

func TestConsoleUsersRequiresUIAndDatabaseAtStartup(t *testing.T) {
	h := sha256.Sum256([]byte("client-secret"))
	c := &Config{Version: 1, Features: map[string]bool{"console_users": true}, Keys: fixtureKeys(Key{ID: "k", Principal: "app", Kind: "virtual", SHA256: hex.EncodeToString(h[:]), AllowedModels: []string{"known"}}), Providers: []Provider{{ID: "p", Protocol: "openai", BaseURL: "https://example.org/v1", APIKeyEnv: "TEST_CONSOLE_PROVIDER_KEY"}}, Models: []Model{{ID: "known", Targets: []Target{{Provider: "p", Model: "upstream"}}}}}
	t.Setenv("TEST_CONSOLE_PROVIDER_KEY", "secret")
	if err := c.Validate(); err == nil {
		t.Fatal("console users accepted without UI")
	}
	adminHash := sha256.Sum256([]byte("admin-token"))
	t.Setenv("TEST_CONSOLE_ADMIN_HASH", hex.EncodeToString(adminHash[:]))
	t.Setenv("TEST_CONSOLE_SESSION", "a-session-key-with-more-than-32-bytes")
	c.Features["ui"] = true
	c.Admin = Admin{TokenSHA256Env: "TEST_CONSOLE_ADMIN_HASH", SessionKeyEnv: "TEST_CONSOLE_SESSION"}
	if err := c.Validate(); err == nil {
		t.Fatal("console users accepted without PostgreSQL URL")
	}
	t.Setenv("TEST_CONSOLE_DATABASE_URL", "postgres://localhost/gateway")
	c.Storage.DatabaseURLEnv = "TEST_CONSOLE_DATABASE_URL"
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	c.Features["granular_rbac"] = true
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	c.Features["console_users"] = false
	if c.Validate() == nil {
		t.Fatal("granular RBAC accepted without named users")
	}
	c.Features["console_users"] = true
	if RuntimeMutableFeature("granular_rbac") {
		t.Fatal("granular RBAC must require rollout")
	}
	if RuntimeMutableFeature("console_users") {
		t.Fatal("console user login must require rollout")
	}
	c.Features["team_scoped_console"] = true
	if err := c.Validate(); err == nil {
		t.Fatal("team-scoped console accepted without team, identity, usage and logs")
	}
	for _, feature := range []string{"team_management", "identity_management", "usage_analytics", "request_logs"} {
		c.Features[feature] = true
	}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	if RuntimeMutableFeature("team_scoped_console") {
		t.Fatal("team membership changes must require rollout")
	}
	c.Features["team_scoped_console"] = false
	c.Features["team_admin_console"] = true
	if err := c.Validate(); err == nil {
		t.Fatal("team administrator accepted without scoped console")
	}
	c.Features["team_scoped_console"] = true
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	if RuntimeMutableFeature("team_admin_console") {
		t.Fatal("team administrator access must require rollout")
	}
}

func TestEntityRequiredKindsAndMCPTransportUseExistingConfigValidator(t *testing.T) {
	for _, kind := range []string{"", "unknown", "virtual", "service_account"} {
		c := extensionConfig(t)
		c.Keys[0].Kind = kind
		if (c.Validate() == nil) != (kind == "virtual" || kind == "service_account") {
			t.Fatal("required key kind", kind)
		}
	}
	for _, transport := range []string{"", "sse", "streamable_http"} {
		c := extensionConfig(t)
		c.MCP = []MCPServer{{ID: "docs", Name: "Docs", Transport: transport, URL: "https://example.test/mcp"}}
		if (c.Validate() == nil) != (transport == "streamable_http") {
			t.Fatal("required MCP transport", transport)
		}
	}
	seen := map[string]bool{}
	for _, f := range FeatureCatalog {
		if seen[f.ID] || !KnownFeature(f.ID) {
			t.Fatal("feature catalog mismatch")
		}
		seen[f.ID] = true
	}
	if KnownFeature("private-unknown") {
		t.Fatal("unknown feature allowed")
	}
}
