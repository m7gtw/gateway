package config

import (
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// ProviderAuth selects how the gateway authenticates to a provider. The zero
// value keeps the historical behavior: the protocol's own header with the
// secret from api_key_env (Bearer, x-goog-api-key for gemini).
//
// Cloud identities never leave their cloud: each type is accepted only with
// a base_url on that cloud's official domains, so a token minted for Azure,
// Google or AWS cannot be sent to an arbitrary host by a configuration typo.
type ProviderAuth struct {
	// Type is bearer (default), header, none (self-hosted runtimes),
	// azure_entra, gcp_adc or aws_sigv4.
	Type string `yaml:"type" json:"type"`
	// Header names the header for type header (for example api-key on Azure).
	Header string `yaml:"header,omitempty" json:"header,omitempty"`
	// Credential picks the identity source for cloud types:
	// azure_entra: auto, cli, client_secret, workload_identity, managed_identity.
	// aws_sigv4: auto, env, web_identity, container, instance (EC2 role,
	// IMDSv2), process (or cli).
	// gcp_adc: auto (Application Default Credentials).
	Credential string `yaml:"credential,omitempty" json:"credential,omitempty"`
	// Scope overrides the OAuth scope for azure_entra and gcp_adc.
	Scope string `yaml:"scope,omitempty" json:"scope,omitempty"`
	// Region and Service sign aws_sigv4 requests (service defaults to bedrock).
	Region  string `yaml:"region,omitempty" json:"region,omitempty"`
	Service string `yaml:"service,omitempty" json:"service,omitempty"`
	// Profile selects the AWS CLI profile for local development, or the OCI
	// config profile for oci_api_key; never a secret.
	Profile string `yaml:"profile,omitempty" json:"profile,omitempty"`
	// Compartment is the OCI compartment the calls run in (oci_api_key);
	// the tenancy, the root compartment, when empty.
	Compartment string `yaml:"compartment,omitempty" json:"compartment,omitempty"`
	// Project is the watsonx.ai project ID the calls run in (ibm_iam).
	Project string `yaml:"project,omitempty" json:"project,omitempty"`
	// TokenURL and ClientID are the OAuth client of oauth_client_credentials:
	// the token endpoint and the client ID of an SAP AI Core service key.
	// The client secret is the provider's api_key_env.
	TokenURL string `yaml:"token_url,omitempty" json:"token_url,omitempty"`
	ClientID string `yaml:"client_id,omitempty" json:"client_id,omitempty"`
}

var (
	headerName = lazyregexp.New(`^[A-Za-z][A-Za-z0-9-]{0,63}$`)
	awsRegion  = lazyregexp.New(`^[a-z]{2}(-gov)?-[a-z]+-[0-9]$`)
	awsProfile = lazyregexp.New(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,63}$`)
	// Hosts each cloud identity may be presented to.
	azureHost = lazyregexp.New(`^[a-z0-9][a-z0-9-]{0,62}\.(openai\.azure\.com|cognitiveservices\.azure\.com|services\.ai\.azure\.com)$`)
	// Vertex AI: a regional host, the global host, or the us and eu
	// multi-region hosts.
	gcpHost = lazyregexp.New(`^(([a-z0-9-]+-)?aiplatform\.googleapis\.com|aiplatform\.(us|eu)\.rep\.googleapis\.com)$`)
	awsHost = lazyregexp.New(`^bedrock-runtime(-fips)?\.([a-z]{2}(-gov)?-[a-z]+-[0-9])\.amazonaws\.com$`)
	// OCI Generative AI inference.
	ociHost      = lazyregexp.New(`^inference\.generativeai\.([a-z]{2}-[a-z]+-[0-9])\.oci\.oraclecloud\.com$`)
	ociProfileRE = lazyregexp.New(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,63}$`)
	ociCompartRE = lazyregexp.New(`^ocid1\.(compartment|tenancy)\.oc1\.[a-z0-9-]*\.[a-z0-9]{20,80}$`)
	// SageMaker Runtime is the other AWS host a provider signs for.
	sagemakerHost = lazyregexp.New(`^runtime(-fips)?\.sagemaker\.([a-z]{2}(-gov)?-[a-z]+-[0-9])\.amazonaws\.com$`)
	// watsonx.ai regional hosts on IBM Cloud, public or private endpoint:
	// us-south.ml.cloud.ibm.com, private.eu-de.ml.cloud.ibm.com.
	watsonxHost = lazyregexp.New(`^(private\.)?[a-z]{2}-[a-z]+(-[0-9])?\.ml\.cloud\.ibm\.com$`)
	// watsonx.ai project IDs are UUIDs.
	watsonxProject = lazyregexp.New(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	// SAP AI Core API hosts and the XSUAA token hosts of their subaccounts:
	// api.ai.prod.eu-central-1.aws.ml.hana.ondemand.com and
	// <subdomain>.authentication.eu10.hana.ondemand.com.
	sapAICoreHost = lazyregexp.New(`^api\.ai\.[a-z0-9.-]+\.ml\.hana\.ondemand\.com$`)
	sapTokenHost  = lazyregexp.New(`^[a-z0-9][a-z0-9-]{0,62}\.authentication\.[a-z0-9.-]+\.hana\.ondemand\.com$`)
	sapClientID   = lazyregexp.New(`^[A-Za-z0-9!|._:-]{1,256}$`)
	// The orchestration deployment an SAP AI Core provider calls.
	sapDeploymentPath = lazyregexp.New(`^/v2/inference/deployments/[a-z0-9]{1,64}/?$`)
)

// AuthType returns the effective auth type of a provider.
func (p Provider) AuthType() string {
	if p.Auth == nil || p.Auth.Type == "" {
		return schemaEnumDefault("providers[].auth.type")
	}
	return p.Auth.Type
}

// UsesStaticSecret reports whether the provider needs api_key_env or a
// console-stored credential; cloud identities obtain tokens at runtime.
func (p Provider) UsesStaticSecret() bool {
	c, ok := authContext(p.AuthType())
	return ok && c.StaticSecret
}

// ValidateProviderAuthOptions validates type, applicability and intrinsic option
// values without granting any destination trust. Stored metadata omits the
// YAML-only custom endpoint trust decision, so store mutations use this boundary.
func ValidateProviderAuthOptions(p Provider) error {
	if p.Auth == nil {
		return nil
	}
	a := p.Auth
	context, known := authContext(p.AuthType())
	if !known {
		return fmt.Errorf("provider %q: unknown auth type %q", p.ID, a.Type)
	}
	allowed := map[string]bool{}
	for _, name := range context.Options {
		allowed[name] = true
	}

	for _, option := range []struct{ name, value string }{
		{"header", a.Header}, {"credential", a.Credential}, {"scope", a.Scope},
		{"region", a.Region}, {"service", a.Service}, {"profile", a.Profile}, {"compartment", a.Compartment},
		{"project", a.Project}, {"token_url", a.TokenURL}, {"client_id", a.ClientID},
	} {
		if option.value != "" && !allowed[option.name] {
			return fmt.Errorf("provider %q: auth option %s is not applicable to %s", p.ID, option.name, p.AuthType())
		}
	}
	switch p.AuthType() {
	case "header":
		if !headerName.MatchString(a.Header) || strings.EqualFold(a.Header, "Host") || strings.EqualFold(a.Header, "Content-Length") {
			return fmt.Errorf("provider %q: header auth needs a valid header name", p.ID)
		}
	case "azure_entra":
		if !slices.Contains(context.Credentials, a.Credential) {
			return fmt.Errorf("provider %q: unknown azure_entra credential %q", p.ID, a.Credential)
		}
		if !slices.Contains(context.Scopes, a.Scope) {
			return fmt.Errorf("provider %q: azure_entra scope must be the Cognitive Services or AI Foundry scope", p.ID)
		}
	case "gcp_adc":
		if !slices.Contains(context.Credentials, a.Credential) {
			return fmt.Errorf("provider %q: gcp_adc uses Application Default Credentials (credential auto)", p.ID)
		}
		if !slices.Contains(context.Scopes, a.Scope) {
			return fmt.Errorf("provider %q: gcp_adc scope must be cloud-platform", p.ID)
		}
	case "aws_sigv4":
		if !awsRegion.MatchString(a.Region) {
			return fmt.Errorf("provider %q: aws_sigv4 needs a valid auth.region", p.ID)
		}
		service := (Provider{Protocol: p.Protocol}).SigningService()
		if a.Service != "" && a.Service != service {
			return fmt.Errorf("provider %q: aws_sigv4 service must be %s", p.ID, service)
		}
		if !slices.Contains(context.Credentials, a.Credential) {
			return fmt.Errorf("provider %q: unknown aws_sigv4 credential %q", p.ID, a.Credential)
		}
		if a.Profile != "" && !awsProfile.MatchString(a.Profile) {
			return fmt.Errorf("provider %q: invalid aws profile", p.ID)
		}
	case "ibm_iam":
		if !watsonxProject.MatchString(a.Project) {
			return fmt.Errorf("provider %q: ibm_iam needs auth.project, the watsonx.ai project ID (a UUID)", p.ID)
		}
	case "oauth_client_credentials":
		if !sapClientID.MatchString(a.ClientID) {
			return fmt.Errorf("provider %q: oauth_client_credentials needs auth.client_id", p.ID)
		}
		if u, err := url.Parse(a.TokenURL); err != nil || u.Scheme != "https" || u.Port() != "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || !sapTokenHost.MatchString(strings.ToLower(u.Hostname())) || u.Path != "/oauth/token" {
			return fmt.Errorf("provider %q: oauth_client_credentials needs auth.token_url https://<subdomain>.authentication.<region>.hana.ondemand.com/oauth/token", p.ID)
		}
	case "oci_api_key":
		if a.Profile != "" && !ociProfileRE.MatchString(a.Profile) {
			return fmt.Errorf("provider %q: invalid oci profile", p.ID)
		}
		if a.Compartment != "" && !ociCompartRE.MatchString(a.Compartment) {
			return fmt.Errorf("provider %q: compartment must be a compartment or tenancy OCID", p.ID)
		}
	}
	return nil
}

// ValidateProviderAuth adds the effective configuration's protocol and cloud
// destination trust checks. Call it before publishing a complete snapshot.
func ValidateProviderAuth(p Provider) error {
	if err := ValidateProviderAuthOptions(p); err != nil {
		return err
	}
	if p.Protocol == "code_assist" && p.AuthType() != AuthClientSubscription {
		// Google Code Assist is served only with the person's own plan
		// sign-in, which the official client sends.
		return fmt.Errorf("provider %q: protocol code_assist takes auth %s only", p.ID, AuthClientSubscription)
	}
	if p.Auth == nil {
		return nil
	}
	a := p.Auth
	u, err := url.Parse(p.BaseURL)
	if err != nil {
		return fmt.Errorf("provider %q: invalid base_url", p.ID)
	}
	host := strings.ToLower(u.Hostname())
	https := u.Scheme == "https" && u.Port() == ""
	cloudOnly := func(name string) error {
		if p.Protocol != "openai" && p.Protocol != "anthropic" && p.Protocol != "gemini" && p.Protocol != "bedrock" && ((p.Protocol != "sagemaker" && p.Protocol != ProtocolPolly) || name != "aws_sigv4") {
			return fmt.Errorf("provider %q: auth %s supports the openai, anthropic, gemini and bedrock protocols (and sagemaker and polly with aws_sigv4)", p.ID, name)
		}
		if p.APIKeyEnv != "" {
			return fmt.Errorf("provider %q: auth %s obtains tokens at runtime; remove api_key_env", p.ID, name)
		}
		return nil
	}
	switch p.AuthType() {
	case "none":
		if p.APIKeyEnv != "" {
			return fmt.Errorf("provider %q: auth none sends no credential; remove api_key_env", p.ID)
		}
	case "azure_entra":
		if err := cloudOnly(a.Type); err != nil {
			return err
		}
		if !https || !azureHost.MatchString(host) {
			return fmt.Errorf("provider %q: azure_entra tokens are only sent to https://<resource>.openai.azure.com, .cognitiveservices.azure.com or .services.ai.azure.com", p.ID)
		}
	case "gcp_adc":
		if err := cloudOnly(a.Type); err != nil {
			return err
		}
		if !https || !gcpHost.MatchString(host) {
			return fmt.Errorf("provider %q: gcp_adc tokens are only sent to https://<region>-aiplatform.googleapis.com, https://aiplatform.googleapis.com or https://aiplatform.<us|eu>.rep.googleapis.com", p.ID)
		}
	case "aws_sigv4":
		if err := cloudOnly(a.Type); err != nil {
			return err
		}
		hostRE := awsHost
		if p.Protocol == "sagemaker" {
			hostRE = sagemakerHost
		}
		if p.Protocol == ProtocolPolly {
			hostRE = pollyHost
		}
		if p.Protocol != "bedrock" || !p.CustomEndpoint {
			m := hostRE.FindStringSubmatch(host)
			if !https || m == nil {
				return fmt.Errorf("provider %q: aws_sigv4 signs only https://bedrock-runtime.<region>.amazonaws.com, https://runtime.sagemaker.<region>.amazonaws.com for sagemaker or https://polly.<region>.amazonaws.com for polly; a bedrock connection to another host needs custom_endpoint: true", p.ID)
			}
			if a.Region != m[2] {
				return fmt.Errorf("provider %q: aws_sigv4 region must match the endpoint region", p.ID)
			}
		}
	case "ibm_iam":
		if p.Protocol != "watsonx" {
			return fmt.Errorf("provider %q: ibm_iam is for the watsonx protocol", p.ID)
		}
		if !https || !watsonxHost.MatchString(host) || u.User != nil {
			return fmt.Errorf("provider %q: ibm_iam tokens are only sent to https://<region>.ml.cloud.ibm.com", p.ID)
		}
	case "oauth_client_credentials":
		if p.Protocol != "sap_ai_core" {
			return fmt.Errorf("provider %q: oauth_client_credentials is for the sap_ai_core protocol", p.ID)
		}
		if !https || !sapAICoreHost.MatchString(host) || u.User != nil || !sapDeploymentPath.MatchString(u.Path) {
			return fmt.Errorf("provider %q: oauth_client_credentials tokens are only sent to https://api.ai.<region>.ml.hana.ondemand.com/v2/inference/deployments/<deployment>", p.ID)
		}
	case AuthClientSubscription:
		if err := validateSubscriptionProvider(p); err != nil {
			return err
		}
	case "oci_api_key":
		if p.Protocol != "oci" {
			return fmt.Errorf("provider %q: oci_api_key signs only for the oci protocol", p.ID)
		}
		if p.APIKeyEnv != "" {
			return fmt.Errorf("provider %q: oci_api_key reads the OCI config file; remove api_key_env", p.ID)
		}
		m := ociHost.FindStringSubmatch(host)
		if !https || m == nil {
			return fmt.Errorf("provider %q: oci_api_key signs only https://inference.generativeai.<region>.oci.oraclecloud.com", p.ID)
		}
		if a.Region != "" && a.Region != m[1] {
			return fmt.Errorf("provider %q: oci_api_key region must match the endpoint region", p.ID)
		}
	}
	return nil
}

// BedrockEmbeddingFamily names the InvokeModel body a Bedrock embedding model
// takes (titan or cohere), or "" when the gateway cannot translate it. An
// inference-profile prefix (us., eu., apac., global.) is ignored.
func BedrockEmbeddingFamily(model string) string {
	id := model
	for _, prefix := range []string{"us.", "eu.", "apac.", "global."} {
		id = strings.TrimPrefix(id, prefix)
	}
	switch {
	case strings.HasPrefix(id, "amazon.titan-embed-text-"):
		return "titan"
	case strings.HasPrefix(id, "cohere.embed-english-v3"), strings.HasPrefix(id, "cohere.embed-multilingual-v3"), strings.HasPrefix(id, "cohere.embed-v4"):
		return "cohere"
	}
	return ""
}

// Headers the gateway owns: credentials, framing, tracing and SigV4. A fixed
// provider header must not override them, so a configuration typo cannot
// leak a credential to the wrong place or break the request.
var reservedProviderHeaders = map[string]bool{
	"authorization": true, "proxy-authorization": true, "x-api-key": true, "api-key": true, "x-goog-api-key": true,
	"cookie": true, "host": true, "content-length": true, "content-type": true, "transfer-encoding": true,
	"connection": true, "te": true, "upgrade": true, "keep-alive": true, "expect": true,
	"traceparent": true, "tracestate": true, "x-request-id": true, "x-idempotency-key": true,
}

const maxProviderHeaders = 16

func validateProviderHeaders(p Provider) error {
	if len(p.Headers) > maxProviderHeaders {
		return fmt.Errorf("provider %q: at most %d headers", p.ID, maxProviderHeaders)
	}
	for name, value := range p.Headers {
		lower := strings.ToLower(name)
		if !headerName.MatchString(name) || reservedProviderHeaders[lower] || strings.HasPrefix(lower, "x-amz-") {
			return fmt.Errorf("provider %q: header %q is invalid or reserved by the gateway", p.ID, name)
		}
		if value == "" || len(value) > 1024 || strings.ContainsAny(value, "\r\n\x00") {
			return fmt.Errorf("provider %q: header %q needs a value of 1-1024 characters without line breaks", p.ID, name)
		}
	}
	return validateForwardClientHeaders(p)
}

// Client headers that can never be forwarded, beyond the names fixed
// headers cannot use: credentials of any provider, cookies, hop-by-hop and
// proxy headers, body framing and encoding (the gateway rewrites the body and
// decodes compressed answers itself), the gateway's own tracing and control
// headers, and AWS signing headers (by prefix below). A forwarded credential
// would let a client choose the identity the provider bills; a forwarded
// framing or encoding header would corrupt the request the gateway built.
var unforwardableClientHeaders = map[string]bool{
	"set-cookie": true, "proxy-connection": true, "trailer": true, "accept-encoding": true,
	"baggage": true, "x-correlation-id": true, "anthropic-version": true,
	"x-key": true, "ocp-apim-subscription-key": true, "x-forwarded-authorization": true,
}

var unforwardableClientHeaderPrefixes = []string{"x-amz-", "proxy-", "content-", "x-gateway-", "sec-websocket-"}

const maxForwardClientHeaders = 16

// ClientCredentialHeader reports whether a client header carries a
// credential, a cookie, the gateway's own control or an AWS signature: the
// headers no path may relay to a provider. The realtime handshake,
// which relays the client's other headers, removes these.
func ClientCredentialHeader(name string) bool {
	lower := strings.ToLower(name)
	switch lower {
	case "authorization", "proxy-authorization", "x-api-key", "api-key", "x-goog-api-key", "x-key", "ocp-apim-subscription-key", "x-forwarded-authorization", "cookie", "set-cookie":
		return true
	}
	return strings.HasPrefix(lower, "x-gateway-") || strings.HasPrefix(lower, "x-amz-") || strings.HasPrefix(lower, "proxy-")
}

// validateForwardClientHeaders checks providers[].forward_client_headers: at
// most 16 valid, distinct names, none owned by the gateway, none also set as
// a fixed header (one source per header) and none that is this connection's
// own credential header.
func validateForwardClientHeaders(p Provider) error {
	if len(p.ForwardClientHeaders) > maxForwardClientHeaders {
		return fmt.Errorf("provider %q: forward_client_headers takes at most %d names", p.ID, maxForwardClientHeaders)
	}
	seen := map[string]bool{}
	for _, name := range p.ForwardClientHeaders {
		lower := strings.ToLower(name)
		if !headerName.MatchString(name) {
			return fmt.Errorf("provider %q: forward_client_headers %q is not a valid header name", p.ID, name)
		}
		reserved := reservedProviderHeaders[lower] || unforwardableClientHeaders[lower]
		for _, prefix := range unforwardableClientHeaderPrefixes {
			reserved = reserved || strings.HasPrefix(lower, prefix)
		}
		if p.Auth != nil && strings.EqualFold(p.Auth.Header, name) {
			reserved = true
		}
		if reserved {
			return fmt.Errorf("provider %q: forward_client_headers %q is a credential, framing, tracing, signing or gateway header and is never forwarded", p.ID, name)
		}
		if p.Protocol == "anthropic" && lower == "anthropic-beta" {
			return fmt.Errorf("provider %q: anthropic-beta is forwarded to anthropic connections after validation on the Messages and token-count routes, and is not configurable there; remove it from forward_client_headers", p.ID)
		}
		if seen[lower] {
			return fmt.Errorf("provider %q: forward_client_headers lists %q twice", p.ID, name)
		}
		seen[lower] = true
		for fixed := range p.Headers {
			if strings.EqualFold(fixed, name) {
				return fmt.Errorf("provider %q: %q is both a fixed header and in forward_client_headers; keep one", p.ID, name)
			}
		}
	}
	return nil
}

// UsesHTTP1 picks the HTTP version for calls to this provider. HTTP/2 is the
// default: one connection carries many streams, which the OpenAI benchmark
// showed is fastest and avoids a per-host connection ceiling. Google's API
// is the measured exception: with 8 concurrent streams, HTTP/2 on one
// connection gave p50 ~1020 ms and p90 ~1500 ms against ~900 and ~1140 ms
// with one HTTP/1.1 connection per stream (https://m7gtw.com/docs/performance/method/),
// so auto uses HTTP/1.1 for generativelanguage.googleapis.com.
func (p Provider) UsesHTTP1() bool {
	switch p.HTTPVersion {
	case "http1":
		return true
	case "http2":
		return false
	}
	u, err := url.Parse(p.BaseURL)
	return err == nil && u.Hostname() == "generativelanguage.googleapis.com"
}

func validateHTTPVersion(p Provider) error {
	if p.HTTPVersion == "" || validSchemaEnum("providers[].http_version", p.HTTPVersion) {
		return nil
	}
	return fmt.Errorf("provider %q: http_version must be auto, http1 or http2", p.ID)
}
