package config

import "slices"

// These definitions describe existing policy/schema only. Private reference
// validators retain their domain-specific rules and never enter this catalog.
type schemaEnumDefinition struct {
	Key                 string   `json:"key"`
	Group               string   `json:"group"`
	Kind                string   `json:"kind"`
	Default             *string  `json:"default"`
	Values              []string `json:"values"`
	Presence            string   `json:"presence"`
	Sources             []string `json:"sources"`
	RestartRequired     bool     `json:"restart_required"`
	YAMLRequiresRestart bool     `json:"yaml_requires_restart"`
}

func (d schemaEnumDefinition) parameterDescriptor() {}
func (d schemaEnumDefinition) bootSpec() (string, string) {
	if d.Default == nil {
		return d.Key, ""
	}
	return d.Key, *d.Default
}

type providerAuthContext struct {
	Type             string            `json:"type"`
	Protocols        []string          `json:"protocols"`
	Options          []string          `json:"options"`
	Credentials      []string          `json:"credentials"`
	Scopes           []string          `json:"scopes"`
	DefaultService   *string           `json:"default_service"`
	ServiceOverrides map[string]string `json:"service_overrides"`
	StaticSecret     bool              `json:"static_secret"`
}
type providerAuthDefinition struct {
	schemaEnumDefinition
	Contexts []providerAuthContext `json:"contexts"`
}

func (d providerAuthDefinition) parameterDescriptor()       {}
func (d providerAuthDefinition) bootSpec() (string, string) { return d.schemaEnumDefinition.bootSpec() }

var providerAuthContexts = []providerAuthContext{
	{Type: "bearer", Protocols: []string{"openai", "anthropic", "gemini", "systemone", "cloudflare_ai", "runway", "bedrock", "cohere", "elevenlabs", "deepgram", "stability", "replicate", "fal", "bfl", "azure_speech", "triton"}, StaticSecret: true},
	{Type: "header", Protocols: []string{"openai", "anthropic", "gemini", "systemone", "cloudflare_ai", "runway", "cohere", "elevenlabs", "deepgram", "stability", "replicate", "fal", "bfl", "azure_speech", "triton"}, Options: []string{"header"}, StaticSecret: true},
	{Type: "none", Protocols: []string{"openai", "anthropic", "gemini", "systemone", "cloudflare_ai", "runway", "cohere", "elevenlabs", "deepgram", "stability", "replicate", "fal", "bfl", "triton"}},
	{Type: "azure_entra", Protocols: []string{"openai", "anthropic", "gemini"}, Options: []string{"credential", "scope"}, Credentials: []string{"", "auto", "cli", "client_secret", "workload_identity", "managed_identity"}, Scopes: []string{"", "https://cognitiveservices.azure.com/.default", "https://ai.azure.com/.default"}},
	{Type: "gcp_adc", Protocols: []string{"openai", "anthropic", "gemini"}, Options: []string{"credential", "scope"}, Credentials: []string{"", "auto"}, Scopes: []string{"", "https://www.googleapis.com/auth/cloud-platform"}},
	{Type: "aws_sigv4", Protocols: []string{"openai", "anthropic", "gemini", "bedrock", "sagemaker", "polly"}, Options: []string{"region", "service", "credential", "profile"}, Credentials: []string{"", "auto", "env", "web_identity", "container", "instance", "process", "cli"}, DefaultService: nullablePolicyText("bedrock"), ServiceOverrides: map[string]string{"sagemaker": "sagemaker", "polly": "polly"}},
	{Type: "oci_api_key", Protocols: []string{"oci"}, Options: []string{"profile", "region", "compartment"}},
	// IBM Cloud IAM: the API key in api_key_env is exchanged for a
	// bearer token; project is the watsonx.ai project the calls run in.
	{Type: "ibm_iam", Protocols: []string{"watsonx"}, Options: []string{"project"}, StaticSecret: true},
	// OAuth 2.0 client credentials: the client secret in api_key_env
	// and client_id are exchanged at token_url, an SAP AI Core service key's
	// url plus /oauth/token.
	{Type: "oauth_client_credentials", Protocols: []string{"sap_ai_core"}, Options: []string{"token_url", "client_id"}, StaticSecret: true},
	// Subscription passthrough: the credential is the one the
	// official client sends with each request; the gateway holds none.
	{Type: AuthClientSubscription, Protocols: subscriptionProtocols()},
}

func authContext(kind string) (providerAuthContext, bool) {
	for _, c := range providerAuthContexts {
		if c.Type == kind {
			return c, true
		}
	}
	return providerAuthContext{}, false
}

const (
	bootstrapAuthDefault = "bearer"
	bootstrapTLSDefault  = "dsn"
	bootstrapHTTPDefault = "auto"
)

func schemaEnum(key string) schemaEnumDefinition {
	hot := key != "storage.database.tls.mode"
	d := schemaEnumDefinition{Key: key, Kind: "schema_enum", Presence: "default", Sources: []string{"default", "yaml"}, RestartRequired: !hot, YAMLRequiresRestart: true, Group: "provider"}
	if hot {
		d.Sources = append(d.Sources, "console")
	}
	switch key {
	case "storage.database.tls.mode":
		d.Group = "database"
		d.Default = nullablePolicyText(bootstrapTLSDefault)
		d.Values = []string{"dsn", "verify_full", "disable"}
	case "providers[].protocol":
		d.Presence = "required"
		d.Sources = []string{"yaml", "console"}
		d.Values = SupportedProviderProtocols()
	case "providers[].auth.type":
		d.Kind = "provider_auth"
		d.Default = nullablePolicyText(bootstrapAuthDefault)
		for _, c := range providerAuthContexts {
			d.Values = append(d.Values, c.Type)
		}
	case "providers[].http_version":
		d.Default = nullablePolicyText(bootstrapHTTPDefault)
		d.Values = []string{"auto", "http1", "http2"}
	}
	return d
}
func schemaEnumDefault(key string) string {
	switch key {
	case "storage.database.tls.mode":
		return bootstrapTLSDefault
	case "providers[].auth.type":
		return bootstrapAuthDefault
	case "providers[].http_version":
		return bootstrapHTTPDefault
	}
	return ""
}
func validSchemaEnum(key, value string) bool { return slices.Contains(schemaEnum(key).Values, value) }
func (p Provider) SigningService() string {
	if p.Auth != nil && p.Auth.Service != "" {
		return p.Auth.Service
	}
	c, _ := authContext("aws_sigv4")
	if v := c.ServiceOverrides[p.Protocol]; v != "" {
		return v
	}
	return *c.DefaultService
}

// Boot-only domain policies: no fabricated JWT TTL or OIDC group-match default.
type bootstrapIntegerDomain struct {
	defaultValue     *int
	minimum, maximum int
}

var jwtTTLDomain = bootstrapIntegerDomain{minimum: 60, maximum: 3600}
var jwtSkewDomain = bootstrapIntegerDomain{defaultValue: new(int), minimum: 0, maximum: 60}
var oidcGroupMatchDomain = []string{"any", "all"}

func validBootstrapInteger(p bootstrapIntegerDomain, value int) bool {
	return value >= p.minimum && value <= p.maximum
}
func ParameterDefinitionsV9() ParameterCatalogV2 {
	out := ParameterDefinitionsV8()
	out.Version = 9
	for _, key := range []string{"storage.database.tls.mode", "providers[].protocol", "providers[].auth.type", "providers[].http_version"} {
		d := schemaEnum(key)
		if d.Kind != "provider_auth" {
			out.Parameters = append(out.Parameters, d)
			continue
		}
		contexts := make([]providerAuthContext, 0, len(providerAuthContexts))
		for _, c := range providerAuthContexts {
			c.Protocols = append([]string{}, c.Protocols...)
			c.Options = append([]string{}, c.Options...)
			c.Credentials = append([]string{}, c.Credentials...)
			c.Scopes = append([]string{}, c.Scopes...)
			m := map[string]string{}
			for k, v := range c.ServiceOverrides {
				m[k] = v
			}
			c.ServiceOverrides = m
			if c.DefaultService != nil {
				c.DefaultService = nullablePolicyText(*c.DefaultService)
			}
			contexts = append(contexts, c)
		}
		out.Parameters = append(out.Parameters, providerAuthDefinition{schemaEnumDefinition: d, Contexts: contexts})
	}
	return out
}
