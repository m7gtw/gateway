package config

import (
	"net/http"
	"slices"
	"strings"
	"testing"
)

func subscriptionTestConfig() *Config {
	return &Config{
		Version:  1,
		Features: map[string]bool{SubscriptionPassthroughFlag: true, "anthropic_messages": true},
		Providers: []Provider{
			{ID: "plan", Protocol: "anthropic", BaseURL: "https://api.anthropic.com", Auth: &ProviderAuth{Type: AuthClientSubscription}},
			{ID: "keyed", Protocol: "anthropic", BaseURL: "https://api.anthropic.com", APIKeyEnv: "ANTHROPIC_API_KEY"},
		},
		Models: []Model{
			{ID: "claude-plan", Capabilities: []string{"messages"}, Targets: []Target{{Provider: "plan", Model: "claude-sonnet-4-5"}}},
			{ID: "claude-keyed", Capabilities: []string{"messages"}, Targets: []Target{{Provider: "keyed", Model: "claude-sonnet-4-5"}}},
		},
	}
}

// A person's plan credential goes to the provider's official host over
// https and nowhere else, and the connection holds nothing of its own.
func TestSubscriptionProviderDestination(t *testing.T) {
	base := subscriptionTestConfig().Providers[0]
	if err := ValidateProviderAuth(base); err != nil {
		t.Fatal(err)
	}
	withV1 := base
	withV1.BaseURL = "https://api.anthropic.com/v1"
	if err := ValidateProviderAuth(withV1); err != nil {
		t.Fatal(err)
	}
	for name, edit := range map[string]func(*Provider){
		"another host":           func(p *Provider) { p.BaseURL = "https://proxy.example.com" },
		"a look-alike host":      func(p *Provider) { p.BaseURL = "https://api.anthropic.com.example.net" },
		"a subdomain":            func(p *Provider) { p.BaseURL = "https://eu.api.anthropic.com" },
		"plain http":             func(p *Provider) { p.BaseURL = "http://api.anthropic.com" },
		"a port":                 func(p *Provider) { p.BaseURL = "https://api.anthropic.com:8443" },
		"user info":              func(p *Provider) { p.BaseURL = "https://x@api.anthropic.com" },
		"a query":                func(p *Provider) { p.BaseURL = "https://api.anthropic.com?to=elsewhere" },
		"localhost":              func(p *Provider) { p.BaseURL = "http://localhost:8080" },
		"a protocol without one": func(p *Provider) { p.Protocol = "openai"; p.BaseURL = "https://api.openai.com/v1" },
		"a key of its own":       func(p *Provider) { p.APIKeyEnv = "ANTHROPIC_API_KEY" },
		"a stored key":           func(p *Provider) { p.APIKey = "sk-ant-api03-made-up" },
		"a credential pool":      func(p *Provider) { p.Credentials = []ProviderCredential{{ID: "one"}} },
		"a metrics scrape":       func(p *Provider) { p.MetricsPath = "/metrics" },
		"a custom endpoint":      func(p *Provider) { p.CustomEndpoint = true },
		"insecure http allowed":  func(p *Provider) { p.AllowInsecureHTTP = true },
		"an auth option":         func(p *Provider) { p.Auth = &ProviderAuth{Type: AuthClientSubscription, Header: "x-api-key"} },
		"a fixed header":         func(p *Provider) { p.Headers = map[string]string{"anthropic-workspace-id": "w"} },
		"forwarded headers":      func(p *Provider) { p.ForwardClientHeaders = []string{"x-tenant"} },
	} {
		p := base
		auth := *base.Auth
		p.Auth = &auth
		edit(&p)
		if err := ValidateProviderAuth(p); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// An alias on such a connection is served by it alone: nothing that could
// answer from another connection, another person's cache or a later replay.
func TestSubscriptionAliasRules(t *testing.T) {
	if err := subscriptionTestConfig().ValidateSubscriptionPassthrough(); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		edit func(*Config)
		want string
	}{
		"the flag off": {func(c *Config) { c.Features[SubscriptionPassthroughFlag] = false }, "requires the subscription_passthrough"},
		"a second target with a key": {func(c *Config) {
			c.Models[0].Targets = append(c.Models[0].Targets, Target{Provider: "keyed", Model: "m"})
		}, "must be such a connection"},
		"two plan targets": {func(c *Config) {
			c.Models[0].Targets = append(c.Models[0].Targets, Target{Provider: "plan", Model: "m"})
		}, "more than one target"},
		"retry":                        {func(c *Config) { c.Models[0].Retry = &RetryPolicy{} }, "retry"},
		"an exact cache":               {func(c *Config) { c.Models[0].Cache = &ExactCachePolicy{} }, "answer cache"},
		"a semantic cache":             {func(c *Config) { c.Models[0].SemanticCache = &SemanticCachePolicy{} }, "answer cache"},
		"a context fallback":           {func(c *Config) { c.Models[0].ContextWindowFallback = "claude-keyed" }, "fallback alias"},
		"a content fallback":           {func(c *Config) { c.Models[0].ContentPolicyFallback = "claude-keyed" }, "fallback alias"},
		"canary":                       {func(c *Config) { c.Models[0].Canary = &CanaryPolicy{} }, "canary"},
		"auto routing":                 {func(c *Config) { c.Models[0].AutoRoute = &AutoRoute{Default: "claude-keyed"} }, "auto routing"},
		"a provider batch":             {func(c *Config) { c.Models[0].Batch = "provider" }, "provider batch"},
		"native passthrough":           {func(c *Config) { c.Models[0].Passthrough = &PassthroughPolicy{} }, "native passthrough"},
		"a health check":               {func(c *Config) { c.Models[0].Targets[0].HealthCheck = &TargetHealthCheck{} }, "health check"},
		"adaptive routing":             {func(c *Config) { c.Models[0].AdaptiveRouting = &AdaptiveRoutingPolicy{} }, "health, latency or affinity"},
		"latency routing":              {func(c *Config) { c.Models[0].LatencyRouting = &LatencyRoutingPolicy{} }, "health, latency or affinity"},
		"affinity":                     {func(c *Config) { c.Models[0].Affinity = &RoutingAffinityPolicy{} }, "health, latency or affinity"},
		"no capabilities (chat)":       {func(c *Config) { c.Models[0].Capabilities = nil }, "declare capabilities"},
		"a route the client lacks":     {func(c *Config) { c.Models[0].Capabilities = []string{"messages", "chat"} }, "capability chat"},
		"a keyed alias falling to it":  {func(c *Config) { c.Models[1].ContextWindowFallback = "claude-plan" }, "cannot be a fallback"},
		"a keyed alias falling to it2": {func(c *Config) { c.Models[1].ContentPolicyFallback = "claude-plan" }, "cannot be a fallback"},
		"auto routing choosing it": {func(c *Config) {
			c.Models[1].AutoRoute = &AutoRoute{Default: "claude-keyed", Tiers: map[string]string{"simple": "claude-plan"}}
		}, "auto routing cannot choose"},
	} {
		c := subscriptionTestConfig()
		tc.edit(c)
		if err := c.ValidateSubscriptionPassthrough(); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
	}
	c := subscriptionTestConfig()
	if !c.SubscriptionModel(&c.Models[0]) || c.SubscriptionModel(&c.Models[1]) || c.SubscriptionModel(nil) {
		t.Error("SubscriptionModel")
	}
	// Without any such connection the flag asks for nothing.
	c.Providers, c.Models = c.Providers[1:], c.Models[1:]
	c.Features[SubscriptionPassthroughFlag] = false
	if err := c.ValidateSubscriptionPassthrough(); err != nil {
		t.Error(err)
	}
}

// The profile is data: what it recognizes follows from its fields alone.
func TestSubscriptionProfileRecognition(t *testing.T) {
	p, ok := SubscriptionProfileFor("anthropic")
	if !ok || p.ID != "claude_code" {
		t.Fatal("no anthropic profile")
	}
	if _, ok := SubscriptionProfileFor("gemini"); ok {
		t.Error("a profile nobody added")
	}
	codex, ok := SubscriptionProfileFor("openai")
	if !ok || codex.ID != "codex" || codex.KeyRefusalStatus != 403 || !codex.OfficialClient("codex-tui/0.163.0 (Mac OS 15.5.0; arm64)") || !codex.OfficialClient("codex_exec/0.163.0") || codex.OfficialClient("openai-python/1.50.0") || !codex.OfficialHost("chatgpt.com") || codex.OfficialHost("api.openai.com") {
		t.Error("the codex profile")
	}
	// A ChatGPT access token is a JWT; an API key is not. The account
	// header plays no part: the client sends it only when it has one.
	for credential, want := range map[string]bool{
		"Bearer eyJhbGciOiJSUzI1NiJ9.eyJzdWIiOiJ4In0.c2lnbmF0dXJl": true,
		"Bearer sk-proj-made-up-api-key":                           false,
		"Bearer a.b":                                               false,
		"Bearer a..c":                                              false,
		"Bearer a.b.c.d":                                           false,
		"Bearer a.b c.d":                                           false,
		"":                                                         false,
	} {
		if codex.PlanSignIn("acct-1", credential) != want {
			t.Errorf("codex PlanSignIn(%q) = %v", credential, !want)
		}
	}
	for value, want := range map[string]bool{
		"oauth-2025-04-20":                               true,
		"claude-code-20250219, oauth-2025-04-20":         true,
		"claude-code-20250219,interleaved-thinking-2025": false,
		"not-oauth-2025-04-20":                           false,
		"":                                               false,
	} {
		if p.PlanSignIn(value, "Bearer anything") != want {
			t.Errorf("PlanSignIn(%q) = %v", value, !want)
		}
	}
	for agent, want := range map[string]bool{"claude-cli/2.1.300 (external, cli)": true, "claude-cli/": true, "curl/8.7.1": false, "": false, "my-claude-cli/1": false} {
		if p.OfficialClient(agent) != want {
			t.Errorf("OfficialClient(%q) = %v", agent, !want)
		}
	}
	for host, want := range map[string]bool{"api.anthropic.com": true, "API.Anthropic.com": true, "anthropic.com": false, "api.anthropic.com.evil.test": false} {
		if p.OfficialHost(host) != want {
			t.Errorf("OfficialHost(%q) = %v", host, !want)
		}
	}
	// The list handed out is a copy.
	copyOf := SubscriptionProfiles()
	copyOf[0].Hosts[0] = "changed.example"
	if !p.OfficialHost("api.anthropic.com") || p.OfficialHost("changed.example") {
		t.Error("SubscriptionProfiles hands out the live list")
	}
}

// What passes and what stays at the gateway, in both directions. Requests:
// the profile's lists, so a header nobody listed stays, and every header a
// captured release of the client sent passes. Responses: a deny-list.
func TestSubscriptionHeaderLists(t *testing.T) {
	// Never forwarded by any profile: the gateway's own and the network
	// path's headers, and what common proxies in front of a gateway add
	// about the person (identity tokens, e-mail, client address).
	never := []string{"Cookie", "Host", "Content-Length", "Connection", "Accept-Encoding", "X-Forwarded-For", "X-Forwarded-Proto", "Forwarded", "X-Real-Ip", "Via",
		"X-Gateway-Key", "X-Gateway-Session-Id", "X-Api-Key", "Proxy-Authorization", "Traceparent", "X-Request-Id", "Sec-Fetch-Mode", "Cf-Connecting-Ip", "Cf-Access-Jwt-Assertion",
		"X-Amzn-Oidc-Accesstoken", "X-Amzn-Oidc-Data", "X-Amzn-Oidc-Identity", "X-Auth-Request-Access-Token", "X-Auth-Request-Email", "X-Auth-Request-User", "X-Goog-Iap-Jwt-Assertion", "X-Goog-Authenticated-User-Email",
		"X-Ms-Token-Aad-Access-Token", "X-Ms-Client-Principal", "X-Ms-Client-Principal-Name", "True-Client-Ip", "X-Client-Ip", "X-Anything-New"}
	// What the clients' captured releases sent, credential aside: Claude
	// Code 2.1.332 (a run against a local recording stub, 2026-12-04) and
	// Codex 0.163.0 (C.1).
	captured := map[string][]string{
		"anthropic": {"accept", "anthropic-beta", "anthropic-dangerous-direct-browser-access", "anthropic-version", "content-type", "user-agent", "x-app", "x-claude-code-session-id",
			"x-stainless-arch", "x-stainless-lang", "x-stainless-os", "x-stainless-package-version", "x-stainless-retry-count", "x-stainless-runtime", "x-stainless-runtime-version", "x-stainless-timeout"},
		"openai": {"accept", "content-type", "user-agent", "originator", "chatgpt-account-id", "session-id", "thread-id", "x-client-request-id",
			"x-codex-beta-features", "x-codex-window-id", "x-codex-turn-metadata", "x-codex-turn-state", "if-none-match"},
	}
	for protocol, names := range captured {
		p, _ := SubscriptionProfileFor(protocol)
		for _, name := range names {
			if !p.SubscriptionForwardedRequestHeader(name) || !p.SubscriptionForwardedRequestHeader(http.CanonicalHeaderKey(name)) {
				t.Errorf("%s: %s, sent by the client, does not reach the provider", p.ID, name)
			}
		}
		for _, name := range never {
			if p.SubscriptionForwardedRequestHeader(name) {
				t.Errorf("%s: %s reaches the provider", p.ID, name)
			}
		}
		for _, name := range append(slices.Clone(p.RequestHeaders), p.RequestHeaderPrefixes...) {
			if name != strings.ToLower(name) || name == "" {
				t.Errorf("%s: list entry %q is not lower case", p.ID, name)
			}
		}
	}
	for name, denied := range map[string]bool{
		"Set-Cookie": true, "Content-Length": true, "Content-Encoding": true, "Transfer-Encoding": true, "Connection": true, "X-Gateway-Provider": true,
		"Retry-After": false, "Request-Id": false, "Anthropic-Ratelimit-Unified-Status": false, "Content-Type": false, "X-Should-Retry": false, "Anthropic-Organization-Id": false,
	} {
		if SubscriptionDeniedResponseHeader(name) != denied {
			t.Errorf("response header %s: denied = %v", name, !denied)
		}
	}
}

// A plan connection sends the person's credential over the system trust
// store, directly to the provider: no CA, client certificate or proxy of
// the operator's.
func TestSubscriptionConnectionTakesNoNetworkOverride(t *testing.T) {
	for name, network := range map[string]*ProviderNetwork{
		"a CA":                 {CAFileEnv: "SUBSCRIPTION_CA"},
		"a proxy":              {ProxyURLEnv: "SUBSCRIPTION_PROXY"},
		"a client certificate": {ClientCertFileEnv: "SUBSCRIPTION_CERT", ClientKeyFileEnv: "SUBSCRIPTION_KEY"},
		"a proxy pool":         {ProxyPool: "egress"},
		"no_proxy":             {NoProxy: []string{"api.anthropic.com"}},
	} {
		c := subscriptionTestConfig()
		c.Providers[0].Network = network
		if err := ValidateProviderAuth(c.Providers[0]); err == nil {
			t.Errorf("%s: ValidateProviderAuth accepted it", name)
		}
		if err := c.ValidateSubscriptionPassthrough(); err == nil {
			t.Errorf("%s: ValidateSubscriptionPassthrough accepted it", name)
		}
	}
}

// No approved dollar rate for a plan connection: no dollar budget counts
// its requests.
func TestSubscriptionConnectionTakesNoDollarRate(t *testing.T) {
	c := subscriptionTestConfig()
	c.Quotas.Rates = []QuotaRate{{ProviderID: "keyed", Model: "claude-sonnet-4-5", Connection: QuotaConnection(c.Providers[1]), InputUSDPerMillion: "1", OutputUSDPerMillion: "2", Revision: "v1"}}
	if err := c.ValidateSubscriptionPassthrough(); err != nil {
		t.Fatal(err)
	}
	c.Quotas.Rates = append(c.Quotas.Rates, QuotaRate{ProviderID: "plan", Model: "claude-sonnet-4-5", Connection: QuotaConnection(c.Providers[0]), InputUSDPerMillion: "1", OutputUSDPerMillion: "2", Revision: "v1"})
	if err := c.ValidateSubscriptionPassthrough(); err == nil || !strings.Contains(err.Error(), "dollar rate") {
		t.Errorf("a dollar rate for a plan connection: %v", err)
	}
}

// The Antigravity profile: Google's two Code Assist hosts and nothing else,
// the code_assist capability on its own connection only, and a Google
// access token told from an API key or an ID token.
func TestCodeAssistSubscriptionProfile(t *testing.T) {
	base := Provider{ID: "antigravity-plan", Protocol: "code_assist", BaseURL: "https://cloudcode-pa.googleapis.com", Auth: &ProviderAuth{Type: AuthClientSubscription}}
	for _, url := range []string{"https://cloudcode-pa.googleapis.com", "https://daily-cloudcode-pa.googleapis.com"} {
		p := base
		p.BaseURL = url
		if err := ValidateProviderAuth(p); err != nil {
			t.Errorf("%s: %v", url, err)
		}
	}
	// Google's pre-production hosts are in the client's binary; none is
	// ever a destination.
	for _, url := range []string{"https://cloudcode-pa.sandbox.googleapis.com", "https://autopush-cloudcode-pa.sandbox.googleapis.com", "https://preprod-daily-cloudcode-pa.sandbox.googleapis.com", "https://generativelanguage.googleapis.com", "https://cloudcode-pa.googleapis.com/v1internal", "http://cloudcode-pa.googleapis.com", "https://cloudcode-pa.googleapis.com.example.net"} {
		p := base
		p.BaseURL = url
		if err := ValidateProviderAuth(p); err == nil {
			t.Errorf("%s: accepted", url)
		}
	}
	keyed := base
	keyed.Auth, keyed.APIKeyEnv = nil, "GOOGLE_API_KEY"
	if err := ValidateProviderAuth(keyed); err == nil {
		t.Error("a code_assist connection with a key of its own: accepted")
	}
	c := &Config{
		Version:   1,
		Features:  map[string]bool{SubscriptionPassthroughFlag: true, "google_code_assist": true, "gemini_generate_content": true},
		Providers: []Provider{base, {ID: "gemini", Protocol: "gemini", BaseURL: "https://generativelanguage.googleapis.com", APIKeyEnv: "GEMINI_API_KEY"}},
		Models:    []Model{{ID: "gemini-plan", Capabilities: []string{"code_assist"}, Targets: []Target{{Provider: "antigravity-plan", Model: "gemini-plan"}}}},
	}
	if err := c.ValidateSubscriptionPassthrough(); err != nil {
		t.Fatal(err)
	}
	for name, model := range map[string]Model{
		"code_assist on a keyed Gemini connection": {ID: "gemini-keyed", Capabilities: []string{"code_assist"}, Targets: []Target{{Provider: "gemini", Model: "gemini-2.5-pro"}}},
		"another capability on the plan":           {ID: "gemini-plan-2", Capabilities: []string{"generate_content"}, Targets: []Target{{Provider: "antigravity-plan", Model: "gemini-plan"}}},
	} {
		bad := *c
		bad.Models = append(slices.Clone(c.Models), model)
		if err := bad.ValidateSubscriptionPassthrough(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	profile, ok := SubscriptionProfileFor("code_assist")
	if !ok || profile.ID != "antigravity" || profile.Hosts[0] != "cloudcode-pa.googleapis.com" {
		t.Fatalf("profile %+v", profile)
	}
	token := "ya" + "29." + "made-up-access"
	for credential, want := range map[string]bool{
		"Bearer " + token:                     true,
		"Bearer " + "AIza" + "made-up-key":    false,
		"Bearer " + "eyJ" + "made.up.idtoken": false,
		"Bearer " + "ya" + "29.":              false,
		"Basic " + token:                      false,
	} {
		if got := profile.PlanSignIn("", credential); got != want {
			t.Errorf("%q: %v", credential, got)
		}
	}
	for method, want := range map[string]string{"streamGenerateContent": "metered", "generateContent": "metered", "loadCodeAssist": "relayed", "countTokens": "relayed", "writeTrajectoryAcls": "relayed", "proxyCommand": "", "generateChat": "", "": ""} {
		if got := profile.MethodClass(method); got != want {
			t.Errorf("%s: %q", method, got)
		}
	}
}

// The method-override headers reach no provider on any profile, not even a
// profile whose lists would name them: they are on the list no profile
// forwards, so a later profile with a wide prefix cannot let them through.
func TestSubscriptionNeverForwardsMethodOverrideHeaders(t *testing.T) {
	overrides := []string{"X-HTTP-Method-Override", "X-HTTP-Method", "X-Method-Override"}
	profiles := SubscriptionProfiles()
	lower := make([]string, len(overrides))
	for i, name := range overrides {
		lower[i] = strings.ToLower(name)
	}
	profiles = append(profiles, SubscriptionProfile{ID: "wide", RequestHeaders: lower, RequestHeaderPrefixes: []string{"x-"}})
	for _, p := range profiles {
		for _, name := range overrides {
			if p.SubscriptionForwardedRequestHeader(name) || p.SubscriptionForwardedRequestHeader(strings.ToLower(name)) {
				t.Errorf("%s: %s reaches the provider", p.ID, name)
			}
		}
	}
}
