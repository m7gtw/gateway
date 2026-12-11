package config

import (
	"fmt"
	"net/url"
	"slices"
	"strings"
)

// Subscription passthrough (subscription_passthrough): a person who is
// signed in to their own provider plan in the provider's official coding
// client points that client at the gateway. The client keeps sending the
// credential of its own sign-in; the gateway authenticates the person by the
// gateway key in GatewayKeyHeader, forwards the client's credential to the
// provider's official host for that one request and keeps nothing of it.
//
// What the gateway never does with that credential: store it, log it, capture
// it, cache an answer under it, replay it, send it to a host that is not in
// the profile, or use it for another person's request. One subscription is
// one person's: nothing here serves a credential to anyone but the client
// that sent it.
//
// # Adding a client
//
// Everything that differs between clients is the data of a
// SubscriptionProfile, never code in the request path:
//
//  1. Add a profile to subscriptionProfiles: the protocol of its connections,
//     the official hosts, the header and scheme that carry the credential,
//     the marker the client sends when it uses a plan sign-in, the routes it
//     calls and how the client is recognized.
//  2. If the client calls a route no profile used before, call
//     Server.withSubscriptionCredential (internal/gateway/subscription_passthrough.go)
//     at the top of that route's handler, as the Messages routes do.
//  3. Add the profile's cases to the tests in
//     internal/config/subscription_passthrough_test.go and
//     internal/gateway/subscription_passthrough_test.go.
//
// The flag, the gateway key header, the upstream authentication type, the
// valuation ("covered by subscription") and the budget rule are shared.
const (
	// SubscriptionPassthroughFlag is the operator flag of the feature.
	SubscriptionPassthroughFlag = "subscription_passthrough"
	// AuthClientSubscription is the provider authentication type that sends
	// the credential of the client's own plan sign-in.
	AuthClientSubscription = "client_subscription"
	// GatewayKeyHeader carries the gateway key on a request whose
	// Authorization header belongs to the provider.
	GatewayKeyHeader = "X-Gateway-Key"
)

// SubscriptionProfile is what the gateway knows about one official client
// that can use a plan sign-in through a gateway.
type SubscriptionProfile struct {
	// ID names the profile in logs, usage and documentation.
	ID string `json:"id"`
	// Protocol is the provider protocol of the connections it applies to.
	// One profile per protocol: the protocol selects the profile.
	Protocol string `json:"protocol"`
	// Hosts are the only hosts the credential is ever sent to, over https
	// on the default port, and BasePaths the base_url paths a connection
	// may name there ("" is the bare host).
	Hosts     []string `json:"hosts"`
	BasePaths []string `json:"base_paths"`
	// CredentialHeader and CredentialScheme say where the client puts the
	// credential of its sign-in: "Authorization" and "Bearer".
	CredentialHeader string `json:"credential_header"`
	CredentialScheme string `json:"credential_scheme"`
	// MarkerHeader and MarkerPrefix name the value the client adds when the
	// request is authenticated by a plan sign-in and the provider requires:
	// a comma-separated item of MarkerHeader that begins with MarkerPrefix
	// (any non-empty value when the prefix is empty). A request without it
	// is not a plan sign-in (an API key of the person's own arrives the
	// same way) and is refused.
	MarkerHeader string `json:"marker_header"`
	MarkerPrefix string `json:"marker_prefix"`
	// CredentialShape, when the profile has no marker header, is the shape
	// that tells a plan sign-in from an API key: "jwt" is three non-empty
	// base64url segments, which a plan's access token is and a key is not.
	CredentialShape string `json:"credential_shape"`
	// KeyRefusalStatus is the status of a missing or unknown gateway key
	// on a request that is the client's plan sign-in, when it must not be
	// 401: this client reads every 401 as its own sign-in expiring and
	// starts a refresh. Zero keeps the gateway's 401.
	KeyRefusalStatus int `json:"key_refusal_status"`
	// UserAgentPrefixes are the names the client's releases have used in
	// User-Agent. They decide nothing about forwarding or admission: a
	// client renames itself between releases and anyone can send a name.
	// They only pick this profile's KeyRefusalStatus on a route every
	// client shares (the model list).
	UserAgentPrefixes []string `json:"user_agent_prefixes"`
	// RequestHeaders and RequestHeaderPrefixes are the client request
	// headers that reach the provider as sent: exact names, and name
	// prefixes, in lower case. Every other header stays at the gateway, so
	// what a proxy in front of the gateway adds about the person (an
	// identity token, an e-mail, the client's address) never leaves. The
	// lists hold what the client's captured releases sent; a header a
	// later release adds outside them needs a profile change and a test.
	// The credential header travels apart, and the headers no profile
	// forwards (SubscriptionForwardedRequestHeader) stay even when a
	// prefix matches them.
	RequestHeaders        []string `json:"request_headers"`
	RequestHeaderPrefixes []string `json:"request_header_prefixes"`
	// RelayQuery sends the client's query string to the provider as sent.
	RelayQuery bool `json:"relay_query"`
	// PlanUsageHeaderPrefix is the prefix of the response headers in which
	// the provider reports the plan's own usage windows; with
	// PlanUsageHeaderContains, only the names that also contain one of
	// those words. Like every
	// response header they are relayed to the client; these are also
	// logged for the operator when the provider sends them, and nothing
	// is derived when it does not.
	PlanUsageHeaderPrefix   string   `json:"plan_usage_header_prefix"`
	PlanUsageHeaderContains []string `json:"plan_usage_header_contains"`
	// Probes are requests the client makes besides its inference calls
	// that the gateway answers itself, with a fixed status and no body:
	// the provider's documentation calls them best-effort.
	Probes []SubscriptionProbe `json:"probes"`
	// NotForwarded are paths the client also calls on its base URL that
	// the provider does not document for gateways. They carry the
	// person's credential to account services, so the gateway neither
	// forwards nor imitates them: it answers 404 with a reason, and the
	// client goes on without what they would have returned.
	NotForwarded []SubscriptionPath `json:"not_forwarded"`
	// CatalogPath is the provider's model catalog under the base path, when
	// the provider's gateway guide says to fetch the client's model list
	// there with the client's own credential (Codex: "/models"). It is sent
	// once per request and never cached, and the list the client receives
	// holds only the aliases the caller's key may call on that plan. Empty:
	// the model list is the gateway's own.
	CatalogPath string `json:"catalog_path"`
	// Capabilities are the alias capabilities a model on such a connection
	// may declare: the routes the client calls.
	Capabilities []string `json:"capabilities"`
	// MaxCredentialBytes bounds the credential the gateway accepts.
	MaxCredentialBytes int `json:"max_credential_bytes"`
	// MeteredMethods and RelayedMethods are, for a client that calls an
	// RPC-style API on one base URL (Code Assist: {base}/v1internal:{method}),
	// the methods the gateway serves. A metered method names a model and
	// is served through an alias, measured and limited like any inference
	// call; a relayed method is one of the client's setup or account calls,
	// sent unmetered to the connection the caller's key may use. Any other
	// method is refused with its name: a method a later release adds needs
	// a profile change and a test.
	MeteredMethods []string `json:"metered_methods"`
	RelayedMethods []string `json:"relayed_methods"`
	// HostHeader, when set, names the request header in which the local
	// forwarder says which of Hosts the client was pointed at; absent, the
	// first host. It only chooses among Hosts.
	HostHeader string `json:"host_header"`
}

// SubscriptionProbe is a client request the gateway answers by itself.
type SubscriptionProbe struct {
	Method string `json:"method"`
	Path   string `json:"path"`
	Status int    `json:"status"`
}

// SubscriptionPath is a client request the gateway refuses with a reason.
type SubscriptionPath struct {
	Method string `json:"method"`
	Path   string `json:"path"`
	// Effect is what the client does without it, for the refusal's text
	// and the documentation.
	Effect string `json:"effect"`
}

// subscriptionProfiles is the list of supported clients. Data only.
var subscriptionProfiles = []SubscriptionProfile{
	{
		// Claude Code signed in with a Claude plan. Its documentation for
		// gateways says the login's token travels in Authorization and
		// that anthropic-beta carries an OAuth capability the provider
		// requires: https://code.claude.com/docs/en/llm-gateway
		ID:                "claude_code",
		Protocol:          "anthropic",
		Hosts:             []string{"api.anthropic.com"},
		BasePaths:         []string{"", "/v1"},
		CredentialHeader:  "Authorization",
		CredentialScheme:  "Bearer",
		MarkerHeader:      "anthropic-beta",
		MarkerPrefix:      "oauth-",
		UserAgentPrefixes: []string{"claude-cli/"},
		// What Claude Code sends besides its credential (captures of
		// 2.1.90 and 2.1.332): anthropic-version, anthropic-beta and
		// anthropic-dangerous-direct-browser-access, its SDK's
		// x-stainless-* headers, x-app, its session header.
		RequestHeaders:        []string{"user-agent", "x-app", "content-type", "accept"},
		RequestHeaderPrefixes: []string{"anthropic-", "x-stainless-", "x-claude-code-", "accept-"},
		// Its documentation: "Inference requests post to
		// /v1/messages?beta=true".
		RelayQuery:            true,
		PlanUsageHeaderPrefix: "anthropic-ratelimit-unified-",
		// Its documentation: a connection-warming probe a gateway "can
		// reject without breaking anything".
		Probes: []SubscriptionProbe{{Method: "HEAD", Path: "/api/hello", Status: 200}},
		// Seen from Claude Code 2.1.332 in a real run and not in the
		// provider's gateway documentation.
		NotForwarded:       []SubscriptionPath{{Method: "GET", Path: "/api/claude_cli/bootstrap", Effect: "Claude Code does not fetch its account's managed settings and organization policy through a gateway, and /status may show the login as expired; inference is not affected"}},
		Capabilities:       []string{"messages"},
		MaxCredentialBytes: 4096,
	},
	{
		// Codex signed in with a ChatGPT plan. Its documentation: a custom
		// model provider with requires_openai_auth = true keeps the ChatGPT
		// sign-in "when you access OpenAI models through an LLM proxy
		// server" (https://learn.chatgpt.com/docs/auth), and its gateway
		// guide tells a gateway to proxy /responses to this base with
		// Authorization and ChatGPT-Account-ID unchanged
		// (https://learn.chatgpt.com/docs/enterprise/connect-to-a-gateway).
		ID:               "codex",
		Protocol:         "openai",
		Hosts:            []string{"chatgpt.com"},
		BasePaths:        []string{"/backend-api/codex"},
		CredentialHeader: "Authorization",
		CredentialScheme: "Bearer",
		// The client names the ChatGPT account in ChatGPT-Account-ID only
		// "when available", so the plan sign-in is told by the token's
		// shape: an access token is a JWT, an API key is not.
		CredentialShape:  "jwt",
		KeyRefusalStatus: 403,
		// codex-tui, codex_exec, codex_cli_rs, codex_vscode: the name
		// changed between releases (codex-tui/0.163.0 in a real run).
		UserAgentPrefixes: []string{"codex"},
		// What the Codex CLI sends (0.163.0 and the earlier spellings of
		// its releases: session_id, conversation_id, OpenAI-Beta,
		// version), and If-None-Match on the model catalog.
		RequestHeaders:        []string{"user-agent", "originator", "chatgpt-account-id", "session-id", "session_id", "thread-id", "conversation_id", "x-client-request-id", "openai-beta", "x-openai-subagent", "version", "content-type", "accept", "if-none-match"},
		RequestHeaderPrefixes: []string{"x-codex-", "accept-"},
		RelayQuery:            true,
		// x-codex-primary-used-percent and its siblings; x-codex-turn-state
		// is session state, relayed like every header and not logged.
		PlanUsageHeaderPrefix:   "x-codex-",
		PlanUsageHeaderContains: []string{"used-percent", "reset", "window-minutes"},
		// Its gateway guide: proxy /models and /responses to this base; the
		// catalog request carries the client's version and credential.
		CatalogPath:  "/models",
		Capabilities: []string{"responses"},
		// A ChatGPT access token is a signed JWT with its claims.
		MaxCredentialBytes: 8192,
	},
	{
		// The Antigravity CLI (agy) signed in with a Google account's own
		// Antigravity plan. Its Code Assist host follows CLOUD_CODE_URL
		// (read in the 1.5.26 release; Google does not document it), which
		// the gateway's local forwarder points at itself. The forwarder
		// adds the gateway key; Google's own sign-in stays in
		// Authorization. Antigravity's terms forbid sharing a plan and
		// repurposing the client as a raw model proxy: the client stays
		// unmodified and the gateway relays only its own calls.
		ID:       "antigravity",
		Protocol: "code_assist",
		// Standard first: the host when the forwarder names none.
		Hosts:            []string{"cloudcode-pa.googleapis.com", "daily-cloudcode-pa.googleapis.com"},
		BasePaths:        []string{""},
		CredentialHeader: "Authorization",
		CredentialScheme: "Bearer",
		// Code Assist accepts only a Google OAuth access token; an API key
		// travels in x-goog-api-key, which never reaches Google here.
		CredentialShape:   "google_oauth",
		KeyRefusalStatus:  403,
		UserAgentPrefixes: []string{"antigravity", "agy"},
		// What a Code Assist client sends besides its credential (the
		// reference forwards the same set). x-goog-user-project names a
		// Cloud quota project of the application-default sign-in, which
		// this profile does not serve, and stays at the gateway.
		RequestHeaders: []string{"user-agent", "content-type", "accept", "x-goog-api-client"},
		// streamGenerateContent?alt=sse
		RelayQuery:   true,
		Capabilities: []string{"code_assist"},
		// A Google access token is opaque and short; the bound leaves room.
		MaxCredentialBytes: 4096,
		// Generation: what the person's prompts cost their plan.
		MeteredMethods: []string{"generateContent", "streamGenerateContent"},
		// Setup and account calls of agy 1.5.26 (method names read in the
		// binary), and countTokens, which generates nothing. agy 1.5.27,
		// run for real, also sends writeTrajectoryAcls after each answer
		// (its body names only the conversation, trajectoryId). Remote
		// control, device and mesh methods are not inference and are
		// refused.
		RelayedMethods: []string{
			"loadCodeAssist", "onboardUser", "fetchAvailableModels", "listModelConfigs",
			"fetchUserInfo", "fetchAdminControls", "retrieveUserQuota", "retrieveUserQuotaSummary",
			"listExperiments", "getCodeAssistGlobalUserSetting", "setCodeAssistGlobalUserSetting",
			"setUserSettings", "listCloudAICompanionProjects", "fetchCodeCustomizationState",
			"countTokens", "recordClientEvent", "recordCodeAssistMetrics", "writeTrajectoryAcls",
		},
		HostHeader: "X-Gateway-Code-Assist-Host",
	},
}

// SubscriptionProfiles returns the supported clients, for documentation and
// the configuration catalog.
func SubscriptionProfiles() []SubscriptionProfile {
	out := make([]SubscriptionProfile, len(subscriptionProfiles))
	for i, p := range subscriptionProfiles {
		p.BasePaths, p.PlanUsageHeaderContains = slices.Clone(p.BasePaths), slices.Clone(p.PlanUsageHeaderContains)
		p.Hosts, p.UserAgentPrefixes, p.Capabilities = slices.Clone(p.Hosts), slices.Clone(p.UserAgentPrefixes), slices.Clone(p.Capabilities)
		p.RequestHeaders, p.RequestHeaderPrefixes = slices.Clone(p.RequestHeaders), slices.Clone(p.RequestHeaderPrefixes)
		p.Probes, p.NotForwarded = slices.Clone(p.Probes), slices.Clone(p.NotForwarded)
		p.MeteredMethods, p.RelayedMethods = slices.Clone(p.MeteredMethods), slices.Clone(p.RelayedMethods)
		out[i] = p
	}
	return out
}

// subscriptionProtocols are the protocols a profile exists for.
func subscriptionProtocols() []string {
	var out []string
	for _, p := range subscriptionProfiles {
		out = append(out, p.Protocol)
	}
	return out
}

// SubscriptionProfileFor returns the profile of a protocol.
func SubscriptionProfileFor(protocol string) (*SubscriptionProfile, bool) {
	for i := range subscriptionProfiles {
		if subscriptionProfiles[i].Protocol == protocol {
			return &subscriptionProfiles[i], true
		}
	}
	return nil, false
}

// SubscriptionProfile returns the profile of a connection that forwards the
// client's plan credential; ok is false for every other connection.
func (p Provider) SubscriptionProfile() (*SubscriptionProfile, bool) {
	if p.AuthType() != AuthClientSubscription {
		return nil, false
	}
	return SubscriptionProfileFor(p.Protocol)
}

// OfficialHost reports whether host is one the profile's credential may be
// sent to.
func (p *SubscriptionProfile) OfficialHost(host string) bool {
	return slices.Contains(p.Hosts, strings.ToLower(host))
}

// OfficialClient reports whether a User-Agent names the profile's client.
// Never a condition for forwarding or admission (UserAgentPrefixes).
func (p *SubscriptionProfile) OfficialClient(userAgent string) bool {
	for _, prefix := range p.UserAgentPrefixes {
		if strings.HasPrefix(userAgent, prefix) {
			return true
		}
	}
	return false
}

// PlanSignIn reports whether a request is authenticated by a plan sign-in
// and not by an API key of the person's own: the marker header's value when
// the profile has one, the credential's shape otherwise. credential is the
// credential header's value, scheme included.
func (p *SubscriptionProfile) PlanSignIn(marker, credential string) bool {
	if p.MarkerHeader != "" {
		for _, item := range strings.Split(marker, ",") {
			if item = strings.TrimSpace(item); item != "" && strings.HasPrefix(item, p.MarkerPrefix) {
				return true
			}
		}
		return false
	}
	token := strings.TrimPrefix(credential, p.CredentialScheme+" ")
	switch p.CredentialShape {
	case "jwt":
		parts := strings.Split(token, ".")
		if len(parts) != 3 {
			return false
		}
		for _, part := range parts {
			if part == "" || strings.Trim(part, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_=") != "" {
				return false
			}
		}
		return true
	case "google_oauth":
		// A Google OAuth access token begins "ya29."; an API key does
		// not, nor does an ID token (a JWT begins "eyJ").
		return strings.HasPrefix(token, "ya29.") && len(token) > len("ya29.")
	}
	return false
}

// MethodClass says how the profile serves an RPC method: "metered",
// "relayed", or "" when it is not served.
func (p *SubscriptionProfile) MethodClass(method string) string {
	switch {
	case slices.Contains(p.MeteredMethods, method):
		return "metered"
	case slices.Contains(p.RelayedMethods, method):
		return "relayed"
	}
	return ""
}

// validateSubscriptionProvider is the destination trust of a
// client_subscription connection: the official host over https and nothing
// that could send, keep or share the person's credential elsewhere.
func validateSubscriptionProvider(p Provider) error {
	profile, ok := SubscriptionProfileFor(p.Protocol)
	if !ok {
		return fmt.Errorf("provider %q: auth %s supports the protocols %s", p.ID, AuthClientSubscription, strings.Join(subscriptionProtocols(), ", "))
	}
	u, err := url.Parse(p.BaseURL)
	if err != nil || u.Scheme != "https" || u.Port() != "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || !profile.OfficialHost(u.Hostname()) || !slices.Contains(profile.BasePaths, strings.TrimRight(u.Path, "/")) {
		return fmt.Errorf("provider %q: auth %s forwards a person's own plan credential and sends it only to %s", p.ID, AuthClientSubscription, strings.Join(profile.officialBases(), " or "))
	}
	switch {
	case p.APIKeyEnv != "" || p.APIKey != "":
		return fmt.Errorf("provider %q: auth %s uses the credential the client sends; remove api_key_env", p.ID, AuthClientSubscription)
	case len(p.Credentials) > 0 || p.PrimaryCredentialID != "":
		return fmt.Errorf("provider %q: auth %s cannot have a credential pool: a plan credential is one person's and is never stored or shared", p.ID, AuthClientSubscription)
	case p.MetricsPath != "" || p.MetricsCredential:
		return fmt.Errorf("provider %q: auth %s has no credential of its own for a metrics scrape", p.ID, AuthClientSubscription)
	case p.CustomEndpoint || p.AllowInsecureHTTP:
		return fmt.Errorf("provider %q: auth %s accepts no custom or insecure endpoint", p.ID, AuthClientSubscription)
	case len(p.Headers) > 0 || len(p.ForwardClientHeaders) > 0 || len(p.RequestLabels) > 0:
		return fmt.Errorf("provider %q: auth %s relays the official client's own request; fixed headers, forward_client_headers and request_labels do not apply", p.ID, AuthClientSubscription)
	case p.Batch != nil:
		return fmt.Errorf("provider %q: auth %s cannot run provider batches: a batch outlives the request that carried the credential", p.ID, AuthClientSubscription)
	case p.Network != nil && (p.Network.CAFileEnv != "" || p.Network.ClientCertFileEnv != "" || p.Network.ClientKeyFileEnv != "" || p.Network.ProxyURLEnv != "" || len(p.Network.NoProxy) > 0 || p.Network.ProxyPool != ""):
		// A trusted CA of the operator's or a proxy would let something
		// other than the provider read the person's credential in transit.
		return fmt.Errorf("provider %q: auth %s sends a person's credential over the system trust store, directly to the provider; remove network (ca_file_env, client certificate, proxy_url_env, no_proxy, proxy_pool)", p.ID, AuthClientSubscription)
	}
	return nil
}

// SubscriptionModel reports whether an alias is served by connections that
// forward the client's plan credential. Validation guarantees it is all of
// its targets or none.
func (c *Config) SubscriptionModel(m *Model) bool {
	if c == nil || m == nil || len(m.Targets) == 0 {
		return false
	}
	for i := range c.Providers {
		if c.Providers[i].ID == m.Targets[0].Provider {
			_, ok := c.Providers[i].SubscriptionProfile()
			return ok
		}
	}
	return false
}

// ValidateSubscriptionPassthrough checks the aliases of client_subscription
// connections. A request that carries a person's plan credential is served
// by that plan or refused: it never falls back to a connection with a key
// (which would bill per token unannounced), is never answered from a cache
// another person can read, and is never copied to another target.
func (c *Config) ValidateSubscriptionPassthrough() error {
	subscription := map[string]*SubscriptionProfile{}
	for i := range c.Providers {
		if profile, ok := c.Providers[i].SubscriptionProfile(); ok {
			if err := validateSubscriptionProvider(c.Providers[i]); err != nil {
				return err
			}
			subscription[c.Providers[i].ID] = profile
		}
	}
	for i := range c.Models {
		// The Code Assist capability is the Antigravity client's, served
		// by its own connection and nowhere else.
		m := &c.Models[i]
		if !m.Supports("code_assist") {
			continue
		}
		for _, t := range m.Targets {
			if p := subscription[t.Provider]; p == nil || p.Protocol != "code_assist" {
				return fmt.Errorf("model %q: capability code_assist is served only by a connection with protocol code_assist and auth %s", m.ID, AuthClientSubscription)
			}
		}
	}
	if len(subscription) == 0 {
		return nil
	}
	if !c.Features[SubscriptionPassthroughFlag] {
		return fmt.Errorf("auth %s requires the %s feature flag", AuthClientSubscription, SubscriptionPassthroughFlag)
	}
	for _, rate := range c.Quotas.Rates {
		// A dollar rate prices what a connection's key spends; a plan
		// connection spends no key, and no dollar budget counts it.
		if subscription[rate.ProviderID] != nil {
			return fmt.Errorf("quota rate for provider %q: auth %s is paid by the person's own plan; dollar budgets do not count it, so it takes no approved dollar rate", rate.ProviderID, AuthClientSubscription)
		}
	}
	models := map[string]bool{}
	for i := range c.Models {
		m := &c.Models[i]
		var profile *SubscriptionProfile
		others := false
		for _, t := range m.Targets {
			if p := subscription[t.Provider]; p != nil {
				profile = p
			} else {
				others = true
			}
		}
		if profile == nil {
			continue
		}
		models[m.ID] = true
		refuse := func(what string) error {
			return fmt.Errorf("model %q: %s is not available on an alias that forwards a person's plan credential (auth %s)", m.ID, what, AuthClientSubscription)
		}
		switch {
		case others:
			return fmt.Errorf("model %q: every target of an alias that forwards a person's plan credential (auth %s) must be such a connection; a target with a key would bill per token as a fallback", m.ID, AuthClientSubscription)
		case len(m.Targets) != 1:
			return refuse("more than one target")
		case m.Retry != nil:
			return refuse("retry")
		case m.Cache != nil || m.SemanticCache != nil:
			return refuse("an answer cache")
		case m.ContextWindowFallback != "" || m.ContentPolicyFallback != "":
			return refuse("a fallback alias")
		case m.Canary != nil:
			return refuse("canary or shadow routing")
		case m.AutoRoute != nil:
			return refuse("auto routing")
		case m.Batch != "" && m.Batch != "gateway":
			return refuse("a provider batch")
		case m.Passthrough != nil:
			return refuse("native passthrough")
		case m.Targets[0].HealthCheck != nil:
			// A probe has no person's credential to send, and a person's
			// 401 or 429 says nothing about the provider for the others.
			return refuse("a health check")
		case m.AdaptiveRouting != nil || m.LatencyRouting != nil || m.Affinity != nil:
			return refuse("health, latency or affinity routing")
		}
		if len(m.Capabilities) == 0 {
			return fmt.Errorf("model %q: declare capabilities (%s): an alias that forwards a person's plan credential serves only the routes the %s client calls", m.ID, strings.Join(profile.Capabilities, ", "), profile.ID)
		}
		for _, capability := range m.Capabilities {
			if !slices.Contains(profile.Capabilities, capability) {
				return fmt.Errorf("model %q: capability %s is not one the %s client calls (%s)", m.ID, capability, profile.ID, strings.Join(profile.Capabilities, ", "))
			}
		}
	}
	for i := range c.Models {
		m := &c.Models[i]
		if models[m.ID] {
			continue
		}
		for _, alias := range []string{m.ContextWindowFallback, m.ContentPolicyFallback} {
			if models[alias] {
				return fmt.Errorf("model %q: its fallback %q forwards a person's plan credential (auth %s) and cannot be a fallback", m.ID, alias, AuthClientSubscription)
			}
		}
		if m.AutoRoute != nil {
			for _, alias := range autoRouteAliases(m.AutoRoute) {
				if models[alias] {
					return fmt.Errorf("model %q: auto routing cannot choose %q, which forwards a person's plan credential (auth %s)", m.ID, alias, AuthClientSubscription)
				}
			}
		}
	}
	return nil
}

// autoRouteAliases are the aliases an auto-routing policy can choose.
func autoRouteAliases(a *AutoRoute) []string {
	out := []string{a.Default}
	for _, r := range a.Routes {
		out = append(out, r.Target)
	}
	for _, alias := range a.Tiers {
		out = append(out, alias)
	}
	return out
}

// subscriptionDeniedRequestHeaders are the client request headers that never
// reach the provider on a subscription request, whatever a profile's lists
// say: connection and framing headers the gateway's own request carries,
// cookies, what tells the provider about the network path, the encoding
// the gateway negotiates itself (it reads the usage from the answer), the
// gateway's own key and control headers, its tracing headers, other
// credentials, and the method-override headers some servers read to run
// another method than the request line's.
var subscriptionDeniedRequestHeaders = map[string]bool{
	"connection": true, "keep-alive": true, "te": true, "trailer": true, "transfer-encoding": true, "upgrade": true,
	"host": true, "content-length": true, "expect": true, "accept-encoding": true,
	"cookie": true, "forwarded": true, "via": true, "x-real-ip": true,
	"traceparent": true, "tracestate": true, "baggage": true, "x-request-id": true, "x-correlation-id": true, "x-idempotency-key": true,
	"x-api-key": true, "api-key": true, "x-goog-api-key": true, "x-key": true, "ocp-apim-subscription-key": true,
	"x-http-method-override": true, "x-http-method": true, "x-method-override": true,
}

// SubscriptionForwardedRequestHeader reports whether a client request
// header reaches the provider on a subscription request of this profile:
// on the profile's lists and not one no profile forwards. The credential
// header is not part of the lists: it travels apart.
func (p *SubscriptionProfile) SubscriptionForwardedRequestHeader(name string) bool {
	lower := strings.ToLower(name)
	if subscriptionDeniedRequestHeaders[lower] || strings.HasPrefix(lower, "x-gateway-") || strings.HasPrefix(lower, "x-forwarded-") || strings.HasPrefix(lower, "proxy-") || strings.HasPrefix(lower, "sec-") || strings.HasPrefix(lower, "x-amz-") || strings.HasPrefix(lower, "cf-") {
		return false
	}
	if slices.Contains(p.RequestHeaders, lower) {
		return true
	}
	return slices.ContainsFunc(p.RequestHeaderPrefixes, func(prefix string) bool { return strings.HasPrefix(lower, prefix) })
}

// subscriptionDeniedResponseHeaders are the provider response headers that
// never reach the client on a subscription answer: cookies, and the framing
// of a body the gateway re-sends itself.
var subscriptionDeniedResponseHeaders = map[string]bool{
	"set-cookie": true, "set-cookie2": true, "connection": true, "keep-alive": true, "te": true, "trailer": true, "transfer-encoding": true, "upgrade": true,
	"content-length": true, "content-encoding": true, "alt-svc": true, "strict-transport-security": true,
	"x-request-id": true, "date": true,
}

// SubscriptionDeniedResponseHeader reports whether a provider response
// header stays at the gateway on a subscription answer.
func SubscriptionDeniedResponseHeader(name string) bool {
	lower := strings.ToLower(name)
	return subscriptionDeniedResponseHeaders[lower] || strings.HasPrefix(lower, "x-gateway-") || strings.HasPrefix(lower, "proxy-") || strings.HasPrefix(lower, "access-control-") || strings.HasPrefix(lower, "cf-")
}

// officialBases are the base URLs a connection of the profile may name.
func (p *SubscriptionProfile) officialBases() []string {
	var out []string
	for _, host := range p.Hosts {
		for _, path := range p.BasePaths {
			out = append(out, "https://"+host+path)
		}
	}
	return out
}
