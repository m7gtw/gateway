package config

import (
	"bytes"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// Config is the operator-owned, versioned data-plane snapshot.
type Config struct {
	PromptDelegations          PromptDelegations  `yaml:"prompt_delegations" json:"-"`
	CustomRoles                CustomRolesConfig  `yaml:"custom_roles" json:"-"`
	KeySecurityBase            *KeySecurityPolicy `yaml:"-" json:"-"`
	KeySecurityOverride        *KeySecurityPolicy `yaml:"-" json:"-"`
	KeySecurityBaseFingerprint string             `yaml:"-" json:"-"`
	KeySecurityStoredBase      string             `yaml:"-" json:"-"`
	KeySecuritySource          string             `yaml:"-" json:"-"`
	providerNetworkRefs        providerNetworkGrants
	// snapshotOf is the published configuration a request configuration
	// with organization model aliases was derived from; nil for a
	// published one. See Snapshot.
	snapshotOf                *Config
	Security                  SecurityConfig         `yaml:"security" json:"-"`
	ManagedKeyCacheSource     string                 `yaml:"-" json:"-"`
	ManagedKeyCacheStoredBase string                 `yaml:"-" json:"-"`
	ManagedKeyCacheOverride   *ManagedKeyCachePolicy `yaml:"-" json:"-"`
	LocalMFASource            string                 `yaml:"-" json:"-"`
	LocalMFAStoredBase        string                 `yaml:"-" json:"-"`
	LocalMFAOverride          *LocalMFAPolicy        `yaml:"-" json:"-"`
	logDestinationRuntime     *logDestinationRuntime
	ProviderKeyring           *ProviderKeyring `yaml:"-" json:"-"`

	ModelRegistry ModelRegistryConfig `yaml:"model_registry" json:"-"`
	ModelRankings ModelRankingsConfig `yaml:"model_rankings" json:"-"`
	// Spans is the span store's policy and writer capacity.
	Spans SpansConfig `yaml:"spans" json:"-"`
	// TraceQuery bounds the query language's text search and the saved
	// views.
	TraceQuery TraceQueryConfig `yaml:"trace_query" json:"-"`
	// Dashboards bounds custom dashboards; read at startup.
	Dashboards DashboardsConfig `yaml:"dashboards" json:"-"`
	// Topics holds the model slots, bounds and schedules of Topics;
	// the settings API may replace it at run time.
	Topics TopicsConfig `yaml:"topics" json:"-"`
	// Review holds the defaults of review queues and the bounds of the
	// automations that fill them. Read at startup.
	Review ReviewConfig `yaml:"review" json:"-"`
	// Evaluation holds the evaluator runtime of evaluators (idle
	// windows, worker concurrency, test-pane bounds), the bounds
	// of the evaluation metrics and the evaluation monitors;
	// read at startup.
	Evaluation EvaluationConfig `yaml:"evaluation" json:"-"`
	// PromptTracking holds the bounds of prompt revision tracking
	// (features.prompt_tracking); read at startup.
	PromptTracking        PromptTrackingConfig `yaml:"prompt_tracking" json:"-"`
	License               LicenseConfig        `yaml:"license" json:"-"`
	DeclaredFeatures      map[string]bool      `yaml:"-" json:"-"`
	inactiveFeatures      map[string]FeatureRequirement
	CostAdjustmentsSource string          `yaml:"-" json:"-"`
	StreamClocksOverride  *StreamTimeouts `yaml:"-" json:"-"`
	Network               Network         `yaml:"network" json:"-"`
	// ProxyPools are named outbound proxy pools; boot trust.
	ProxyPools           []ProxyPool             `yaml:"proxy_pools,omitempty" json:"-"`
	Logging              Logging                 `yaml:"logging" json:"-"`
	Telemetry            Telemetry               `yaml:"telemetry" json:"-"`
	Server               ServerConfig            `yaml:"server" json:"-"`
	Lifecycle            LifecycleConfig         `yaml:"lifecycle" json:"-"`
	Runtime              RuntimeConfig           `yaml:"runtime" json:"-"`
	CacheBackend         CacheBackendConfig      `yaml:"cache_backend" json:"-"`
	Quotas               QuotaConfig             `yaml:"quotas" json:"-"`
	UsageTags            UsageTagPolicy          `yaml:"usage_tags" json:"-"`
	AttributionGroups    AttributionGroupPolicy  `yaml:"attribution_groups" json:"-"`
	CustomerPortal       CustomerPortalConfig    `yaml:"customer_portal" json:"-"`
	BillingConnectors    []BillingConnector      `yaml:"billing_connectors,omitempty" json:"-"`
	UsageConnectors      []UsageConnector        `yaml:"usage_connectors,omitempty" json:"-"`
	UsageTagsSource      string                  `yaml:"-" json:"-"`
	PublicHub            PublicHubListings       `yaml:"public_hub" json:"-"`
	PublicHubSource      string                  `yaml:"-" json:"-"`
	MetadataRetention    MetadataRetentionConfig `yaml:"metadata_retention" json:"-"`
	AuditRetention       AuditRetentionConfig    `yaml:"audit_retention" json:"-"`
	ContentCapture       ContentCaptureConfig    `yaml:"content_capture" json:"-"`
	ClientSourceMetadata ClientSourceMetadata    `yaml:"client_source_metadata" json:"client_source_metadata"`
	Skills               []SkillDefinition       `yaml:"skills" json:"-"`
	Prompts              []PromptDefinition      `yaml:"prompts" json:"-"`
	PlanEntitlements     PlanEntitlementsConfig  `yaml:"plan_entitlements" json:"-"`
	Version              int                     `yaml:"version"`
	Listen               string                  `yaml:"listen"`
	Features             map[string]bool         `yaml:"features"`
	Storage              Storage                 `yaml:"storage"`
	Admin                Admin                   `yaml:"admin"`
	Keys                 []Key                   `yaml:"keys"`
	Workloads            []Workload              `yaml:"workloads"`
	Branding             Branding                `yaml:"branding"`
	DocsSite             DocsSite                `yaml:"docs_site" json:"-"`
	EventWebhooks        EventWebhookSettings    `yaml:"event_webhooks" json:"-"`
	Alerting             AlertingConfig          `yaml:"alerting"`
	Guardrails           []Guardrail             `yaml:"guardrails"`
	GuardrailPolicies    []GuardrailPolicy       `yaml:"guardrail_policies" json:"guardrail_policies,omitempty"`
	GuardrailStreaming   GuardrailStreaming      `yaml:"guardrail_streaming" json:"guardrail_streaming"`
	AccessGroups         []AccessGroup           `yaml:"access_groups"`
	Projects             []Project               `yaml:"projects,omitempty"`
	Organizations        []Organization          `yaml:"organizations"`
	Providers            []Provider              `yaml:"providers"`
	Models               []Model                 `yaml:"models"`
	JWTAuth              *JWTAuthConfig          `yaml:"jwt_auth" json:"-"`
	MCPExecution         MCPExecutionConfig      `yaml:"mcp_execution" json:"-"`
	// ExternalAuthorization is the decision service of
	// external_authorization; boot trust, never served or edited at run
	// time.
	ExternalAuthorization ExternalAuthorization `yaml:"external_authorization" json:"-"`
	MCP                   []MCPServer           `yaml:"mcp_servers"`
	VectorStores          VectorStoresConfig    `yaml:"vector_stores" json:"-"`
	RatePolicies          []RatePolicy          `yaml:"rate_policies"`
	TeamPolicies          []TeamPolicy          `yaml:"team_policies"`
	TeamRequirements      []TeamRequirement     `yaml:"team_requirements,omitempty"`
	PriceBook             []ManualPrice         `yaml:"price_book"`
	Agents                []Agent               `yaml:"agents,omitempty"`
	PriceBookSource       string                `yaml:"-" json:"-"`
	// CatalogArchive is the approved catalog archive (catalog_review):
	// the rows in effect and the scheduled ones, loaded with the control
	// snapshot. Never read from YAML.
	CatalogArchive   []CatalogApproval `yaml:"-" json:"catalog_archive,omitempty"`
	ResiliencySource string            `yaml:"-" json:"-"`
	Resiliency       ResiliencyConfig  `yaml:"resiliency"`
	// RoutingState tunes the shared routing state worker
	// (shared_routing_state); read on every cycle.
	RoutingState RoutingStateConfig `yaml:"routing_state" json:"routing_state"`
	// ProviderMetrics tunes the scrape of self-hosted model servers' own
	// metrics (provider_metrics_scrape); read on every cycle.
	ProviderMetrics ProviderMetricsConfig `yaml:"provider_metrics" json:"provider_metrics"`
	// ProviderRequestLabels names the request labels sent to Vertex AI
	// targets (provider_request_labels); read on every request.
	ProviderRequestLabels ProviderRequestLabelsConfig `yaml:"provider_request_labels" json:"provider_request_labels"`
	// RequestCeilings (request_ceilings) cap the output tokens and the
	// reasoning effort, and pick a default model, per organization, team,
	// key or end user; see request_ceilings.go.
	RequestCeilings []RequestCeiling `yaml:"request_ceilings,omitempty" json:"request_ceilings,omitempty"`
	// AgentRecognition says how coding-agent runs are recognized from the
	// requests alone (agent_recognition); read on every request.
	AgentRecognition AgentRecognitionConfig `yaml:"agent_recognition" json:"agent_recognition"`
	// OTLPIngest bounds POST /v1/traces for application spans
	// (otlp_ingest); a runtime policy, read on every upload.
	OTLPIngest OTLPIngestConfig `yaml:"otlp_ingest" json:"otlp_ingest"`
	// ManagementMCP is the admin API as MCP tools (management_mcp); a
	// runtime policy, read on every MCP request.
	ManagementMCP ManagementMCPConfig `yaml:"management_mcp" json:"management_mcp"`
	// Artifacts is the pages agents publish over MCP (artifacts); a
	// runtime policy, read on every request, and its storage, read at
	// start.
	Artifacts ArtifactsConfig `yaml:"artifacts" json:"artifacts"`
	// LocalInference declares the self-hosted model server replicas the
	// gateway registers and may supervise (local_inference).
	LocalInference LocalInferenceConfig `yaml:"local_inference" json:"local_inference"`
	// GitOps says whether the YAML or the database wins for declared
	// objects (gitops_source_of_truth); boot only.
	GitOps GitOpsConfig `yaml:"gitops,omitempty" json:"gitops,omitempty"`
	// FX is the display currency layer (fx_display).
	FX FXConfig `yaml:"fx,omitempty" json:"fx,omitempty"`
	// Trash bounds the restore window (trash_restore).
	Trash TrashConfig `yaml:"trash,omitempty" json:"trash,omitempty"`
	// ImageInputs bounds the server-side download of image URLs
	// (image_url_download); read on every request.
	ImageInputs ImageInputsConfig `yaml:"image_inputs,omitempty" json:"image_inputs,omitempty"`
	// FileInputs names the file references a caller may send and
	// the per-page reservation ceiling; read on every request.
	FileInputs      FileInputsConfig    `yaml:"file_inputs,omitempty" json:"file_inputs,omitempty"`
	SecretManager   SecretManagerConfig `yaml:"secret_manager" json:"-"`
	LogDestinations []LogDestination    `yaml:"log_destinations" json:"-"`
	// DurableQueues bounds the generic durable queues; boot only.
	DurableQueues DurableQueuesConfig `yaml:"durable_queues" json:"-"`
	// ChargeAccounting bounds the single charge recovery; boot
	// only.
	ChargeAccounting ChargeAccountingConfig `yaml:"charge_accounting" json:"-"`
	// ProviderBatches paces provider-native batches
	// (provider_batches); boot only.
	ProviderBatches ProviderBatchesConfig `yaml:"provider_batches" json:"-"`
	// AnalyticsStore is the optional analytics store fed from the database
	// (named by function); boot only, never serialized.
	AnalyticsStore AnalyticsStoreConfig `yaml:"analytics_store" json:"-"`
	// Extensions is the sandboxed extension runtime; boot only, and
	// its trusted keys are boot trust.
	Extensions      ExtensionsConfig `yaml:"extensions" json:"-"`
	CostAdjustments CostAdjustments  `yaml:"cost_adjustments" json:"-"`
	Realtime        RealtimeConfig   `yaml:"realtime" json:"-"`
	// AskAI is m7 ai's default and allowed models; a console
	// override replaces it whole, and AskAISource says where it came from.
	AskAI       AskAISettings `yaml:"ask_ai" json:"-"`
	AskAISource string        `yaml:"-" json:"-"`
	// SkillSigning is boot trust: publisher keys come only from
	// the startup YAML, never from a runtime override.
	SkillSigning SkillSigningConfig `yaml:"skill_signing" json:"-"`
	// SkillMarketplace is the public origin of the installable feed.
	SkillMarketplace SkillMarketplaceConfig `yaml:"skill_marketplace" json:"-"`
}

type Admin struct {
	SAML *SAMLSettings `yaml:"saml,omitempty" json:"-"`
	// SAMLServiceProvider names the SP's own key pairs as secrets:
	// decryption of EncryptedAssertion and signing of LogoutRequest.
	SAMLServiceProvider *SAMLServiceProviderKeys `yaml:"saml_service_provider,omitempty" json:"-"`
	// JIT creates pending local users on a first federated login.
	JIT *JITProvisioning `yaml:"jit,omitempty" json:"-"`
	// IdPTeamSync maps exact IdP groups to team memberships.
	IdPTeamSync *IdPTeamSync `yaml:"idp_team_sync,omitempty" json:"-"`
	// InvitationEmail sends console invitations over SMTP.
	InvitationEmail *InvitationEmail     `yaml:"invitation_email,omitempty" json:"-"`
	FederatedMFA    FederatedMFAPolicies `yaml:"federated_mfa" json:"-"`
	// LocalMFA is native console MFA: TOTP, passkeys and
	// one-time recovery codes after the console's first factor.
	LocalMFA        *LocalMFAConfig    `yaml:"local_mfa,omitempty" json:"-"`
	OIDCProviders   NamedOIDCProviders `yaml:"oidc_providers" json:"-"`
	OIDC            *OIDC              `yaml:"oidc,omitempty"`
	TokenSHA256Env  string             `yaml:"token_sha256_env"`
	ViewerSHA256Env string             `yaml:"viewer_token_sha256_env"`
	SCIMSHA256Env   string             `yaml:"scim_token_sha256_env"`
	// SetupTokenEnv names the variable holding the one-use setup token that
	// creates the first administrator from the console (setup_token flag).
	SetupTokenEnv                string   `yaml:"setup_token_env"`
	AllowedSourceCIDRs           []string `yaml:"allowed_source_cidrs,omitempty" json:"-"`
	SessionKeyEnv                string   `yaml:"session_key_env"`
	SessionPreviousKeyEnv        string   `yaml:"session_previous_key_env" json:"-"`
	SessionPreviousKeyValidUntil string   `yaml:"session_previous_key_valid_until" json:"-"`
	sessionKeys                  *sessionKeyringCapture
	AllowInsecureHTTP            bool `yaml:"allow_insecure_http"`
	// allowInsecureHTTPSource: "environment" when
	// GATEWAY_ADMIN_ALLOW_INSECURE_HTTP set the field above.
	allowInsecureHTTPSource string
	// TokenLogin lets the shared admin and viewer tokens open a console
	// session. Omitted means true. With false only named users and
	// federated sign-in open the console.
	TokenLogin *bool `yaml:"token_login,omitempty"`
	// TokenBearer lets the shared admin and viewer tokens authenticate the
	// admin API directly as "Authorization: Bearer". Omitted means
	// false: a new operator control is off until the operator opts in, so
	// an upgrade never adds a credential path.
	TokenBearer *bool `yaml:"token_bearer,omitempty"`
	// LoginLockout locks a client address out of console token sign-in
	// after repeated failures; omitted means the defaults, on.
	LoginLockout *LoginLockout `yaml:"login_lockout,omitempty"`
}

// TokenBearerEnabled reports whether the shared tokens authenticate the
// admin API as a Bearer credential. It is false unless admin.token_bearer
// is true.
func (a Admin) TokenBearerEnabled() bool { return a.TokenBearer != nil && *a.TokenBearer }

// TokenBearerSource is "yaml" when admin.token_bearer is declared and
// "default" otherwise.
func (a Admin) TokenBearerSource() string {
	if a.TokenBearer == nil {
		return "default"
	}
	return "yaml"
}

// TokenLoginEnabled reports whether the shared admin and viewer tokens may
// open a console session. It is true unless admin.token_login is false.
func (a Admin) TokenLoginEnabled() bool { return a.TokenLogin == nil || *a.TokenLogin }

// TokenLoginSource is "yaml" when admin.token_login is declared and
// "default" otherwise.
func (a Admin) TokenLoginSource() string {
	if a.TokenLogin == nil {
		return "default"
	}
	return "yaml"
}

// ConsoleLoginMethods lists the ways a person can open the console in this
// configuration, in a stable order: token (shared admin/viewer token),
// personal_token (named console users), oidc and saml.
func (c *Config) ConsoleLoginMethods() []string {
	methods := []string{}
	if !c.Features["ui"] {
		return methods
	}
	if c.Admin.TokenLoginEnabled() {
		methods = append(methods, "token")
	}
	if c.Features["console_users"] {
		methods = append(methods, "personal_token")
		if c.Features["oidc_login"] && (c.Admin.OIDC != nil || c.Features["oidc_providers"] && len(c.Admin.OIDCProviders) > 0) {
			methods = append(methods, "oidc")
		}
		if c.Features["saml_login"] && c.Admin.SAML != nil {
			methods = append(methods, "saml")
		}
	}
	return methods
}

type Key struct {
	OrganizationID         string            `yaml:"-" json:"-"`
	CreatedBy              string            `yaml:"-" json:"-"`
	ProjectID              string            `yaml:"project_id,omitempty" json:"project_id,omitempty"`
	Reason                 string            `yaml:"reason,omitempty" json:"reason,omitempty"`
	Tags                   map[string]string `yaml:"tags,omitempty" json:"tags,omitempty"`
	ExpiresAt              *time.Time        `yaml:"expires_at,omitempty" json:"expires_at,omitempty"`
	AllowedSourceCIDRs     []string          `yaml:"allowed_source_cidrs,omitempty" json:"allowed_source_cidrs,omitempty"`
	ManagedSourceCIDRProof bool              `yaml:"-" json:"-"`
	// ManagedCredentialProof is trusted lookup metadata, never configured or serialized.
	ManagedCredentialProof bool      `yaml:"-" json:"-"`
	ManagedNotAfter        time.Time `yaml:"-" json:"-"`
	ManagedObservedAt      time.Time `yaml:"-" json:"-"`
	ID                     string    `yaml:"id"`
	Principal              string    `yaml:"principal"`
	Team                   string    `yaml:"team"`
	Kind                   string    `yaml:"kind"` // virtual or service_account
	SHA256                 string    `yaml:"sha256"`
	SHA256Env              string    `yaml:"sha256_env"`
	AllowedModels          []string  `yaml:"allowed_models"`
	Scopes                 []string  `yaml:"scopes"`
	Owner                  *KeyOwner `yaml:"owner,omitempty"`
	// Require is the attribution every inference request of this key must
	// declare, on top of its team's requirement.
	Require AttributionRequirement `yaml:"require,omitempty"`
	// StreamSettleOnDisconnect overrides the global
	// stream_settle_on_disconnect flag and the alias's value for this key:
	// inherit (default, also empty), on or off. Read only while
	// stream_settle_overrides is on.
	StreamSettleOnDisconnect string `yaml:"stream_settle_on_disconnect,omitempty" json:"stream_settle_on_disconnect,omitempty"`
	// CacheOnly makes every inference request of this key cache-only:
	// answered from the chat answer cache or refused with 504, never sent
	// to a provider, whatever Cache-Control the client sends. Read only
	// while cache_only_requests is on.
	CacheOnly bool `yaml:"cache_only,omitempty" json:"cache_only,omitempty"`
	// CacheGroup is the cache group of every chat request of this key: its
	// answers are stored and replayed in that group alone, inside the
	// key's organization and team, and a request naming another group is
	// refused. Empty: the request chooses. Read only while cache_groups is
	// on.
	CacheGroup string `yaml:"cache_group,omitempty" json:"cache_group,omitempty"`
	// TeamRequire is the stored requirement of the key's console team, read
	// with the key on each lookup. Never configured or serialized.
	TeamRequire AttributionRequirement `yaml:"-" json:"-"`
	// GroupRefs are the active access groups the request may use, resolved
	// per request after the team ceiling. Never configured or serialized.
	GroupRefs map[string]bool `yaml:"-" json:"-"`
	// GuardrailCall marks the gateway's own call to a moderation guardrail:
	// it is narrowed to the operator's moderation alias, so the caller's
	// team model ceiling does not apply, and it is exempt from budget, token
	// and RPM admission; its usage is still recorded under the key and team.
	// Never configured or serialized, so no client can set it.
	GuardrailCall bool `yaml:"-" json:"-"`
	// TeamExcluded are concrete models the key names that its team ceiling
	// removed for this request. Never configured or serialized.
	TeamExcluded []string `yaml:"-" json:"-"`
}

type Provider struct {
	credentialPoolIdentity []byte
	Network                *ProviderNetwork `yaml:"network,omitempty" json:"network,omitempty"`
	// Batch is the object storage of a Vertex AI or Bedrock batch job
	// (provider_batches).
	Batch                           *ProviderBatchStorage `yaml:"batch,omitempty" json:"batch,omitempty"`
	Credentials                     []ProviderCredential  `yaml:"credentials,omitempty" json:"credentials,omitempty"`
	PrimaryCredentialID             string                `yaml:"primary_credential_id,omitempty" json:"primary_credential_id,omitempty"`
	CredentialCooldownStatuses      *[]int                `yaml:"credential_cooldown_statuses,omitempty" json:"credential_cooldown_statuses,omitempty"`
	CredentialSelectionMaxBodyBytes int                   `yaml:"credential_selection_max_body_bytes,omitempty" json:"credential_selection_max_body_bytes,omitempty"`
	ID                              string                `yaml:"id" json:"id"`
	Protocol                        string                `yaml:"protocol" json:"protocol"`
	BaseURL                         string                `yaml:"base_url" json:"base_url"`
	APIVersion                      string                `yaml:"api_version" json:"api_version,omitempty"`
	APIKeyEnv                       string                `yaml:"api_key_env" json:"api_key_env,omitempty"`
	APIKey                          string                `yaml:"-" json:"-"` // Decrypted control-plane credential; never serialized.
	Auth                            *ProviderAuth         `yaml:"auth,omitempty" json:"auth,omitempty"`
	// Preset names a known provider endpoint (see ProviderPresets).
	Preset string `yaml:"preset,omitempty" json:"preset,omitempty"`
	// RequestLabels are static request labels sent on every Vertex AI
	// generateContent call of this connection (provider_static_labels):
	// app: m7gtw, env: prod. Only a connection whose API carries labels may
	// declare them; the gateway's own provider_request_labels keys win.
	RequestLabels map[string]string `yaml:"request_labels,omitempty" json:"request_labels,omitempty"`
	// PriorityPayGo asks Vertex AI for Priority PayGo on this connection's
	// generateContent calls (vertex_priority_paygo): off (default),
	// on (Priority PayGo only) or provisioned_first (Provisioned Throughput
	// first, then Priority PayGo). Gemini on Vertex AI at the global, us or
	// eu location only; see provider_vertex.go.
	PriorityPayGo string `yaml:"priority_paygo,omitempty" json:"priority_paygo,omitempty"`
	// Headers are fixed, non-secret headers sent on every call to this
	// provider (anthropic-workspace-id, OpenAI-Project, a corporate
	// gateway's routing header). Credentials belong in auth, never here.
	Headers map[string]string `yaml:"headers,omitempty" json:"headers,omitempty"`
	// ForwardClientHeaders names the client request headers copied, as the
	// client sent them, to every call to this provider made while serving
	// that request. An explicit allowlist: nothing else the client
	// sends reaches the provider, and names the gateway owns are refused
	// (see validateForwardClientHeaders).
	ForwardClientHeaders []string `yaml:"forward_client_headers,omitempty" json:"forward_client_headers,omitempty"`
	// HTTPVersion is auto (default), http1 or http2; see UsesHTTP1.
	HTTPVersion string `yaml:"http_version,omitempty" json:"http_version,omitempty"`
	// MetricsPath opts a self-hosted model server into the scrape of its
	// own Prometheus metrics (provider_metrics_scrape): a path such
	// as /metrics, resolved against the origin of BaseURL and never another
	// host. Empty: not scraped. MetricsCredential also sends the
	// connection's static bearer secret with the scrape, for a server that
	// protects its metrics with its API key; see
	// ValidateProviderMetricsTarget.
	MetricsPath       string `yaml:"metrics_path,omitempty" json:"metrics_path,omitempty"`
	MetricsCredential bool   `yaml:"metrics_credential,omitempty" json:"metrics_credential,omitempty"`
	// CustomEndpoint lets a bedrock connection call a host other than
	// bedrock-runtime.<region>.amazonaws.com: a VPC interface endpoint, a
	// corporate proxy or a test mock. The signed request, or the
	// Bedrock API key, then goes to that host, so it is an operator decision
	// taken in the YAML only; the admin API refuses to set it.
	CustomEndpoint bool `yaml:"custom_endpoint,omitempty" json:"custom_endpoint,omitempty"`
	// AllowInsecureHTTP accepts an http:// custom endpoint on a local host,
	// for tests and mocks. Without it a custom endpoint must be https.
	AllowInsecureHTTP bool   `yaml:"allow_insecure_http,omitempty" json:"allow_insecure_http,omitempty"`
	Source            string `yaml:"-" json:"-"`
}

type Target struct {
	HealthCheck *TargetHealthCheck `yaml:"health_check,omitempty" json:"health_check,omitempty"`
	When        *TargetWhen        `yaml:"when,omitempty" json:"when,omitempty"`
	Provider    string             `yaml:"provider" json:"provider"`
	Model       string             `yaml:"model" json:"model"`
	// ResponseModels are the model IDs this target may answer with besides
	// Model, such as the dated snapshot a provider names for an alias.
	// They let a token-only reservation (TPM, TPD) settle; a
	// budget keeps the approved rate's own response_models.
	ResponseModels []string          `yaml:"response_models,omitempty" json:"response_models,omitempty"`
	Paths          map[string]string `yaml:"paths" json:"paths,omitempty"`
	Weight         *int              `yaml:"weight,omitempty" json:"weight,omitempty"`
	// Tags reserve the target for requests whose usage tags carry them all
	// (tag_routing).
	Tags      map[string]string `yaml:"tags,omitempty" json:"tags,omitempty"`
	Admission *TargetAdmission  `yaml:"admission,omitempty" json:"admission,omitempty"`
	// API picks the OpenAI wire API of an openai-protocol target:
	// chat_completions or responses, or auto, which picks
	// one per request. Empty means responses on a responses alias and
	// chat_completions everywhere else.
	API string `yaml:"api,omitempty" json:"api,omitempty"`
	// Request parameter policy of this target (request_parameter_policy):
	// defaults fill parameters the client left out, overrides replace them,
	// max_output_tokens caps the output limit and drop_parameters removes
	// fields before this target is called.
	RequestDefaults  map[string]any `yaml:"request_defaults,omitempty" json:"request_defaults,omitempty"`
	RequestOverrides map[string]any `yaml:"request_overrides,omitempty" json:"request_overrides,omitempty"`
	MaxOutputTokens  int            `yaml:"max_output_tokens,omitempty" json:"max_output_tokens,omitempty"`
	DropParameters   []string       `yaml:"drop_parameters,omitempty" json:"drop_parameters,omitempty"`
	// DropPresets names ready-made lists added to drop_parameters;
	// see dropPresets in request_policy.go.
	DropPresets []string `yaml:"drop_presets,omitempty" json:"drop_presets,omitempty"`
	// ThinkingMode is how a Chat Completions reasoning_effort
	// reaches a Claude target: budget (default: thinking enabled with a
	// token budget) or adaptive (adaptive thinking with an effort), which
	// the Claude models that removed the token budget require.
	ThinkingMode string `yaml:"thinking_mode,omitempty" json:"thinking_mode,omitempty"`
	// PromptCache places prompt cache points on a Claude target.
	PromptCache *PromptCache `yaml:"prompt_cache,omitempty" json:"prompt_cache,omitempty"`
	// MaxInputTokens (context_window_check) is the most input tokens
	// this target accepts; zero means unknown, and the target is called as
	// before. MaxInputTokensMarginPercent is how far the gateway's input
	// estimate must exceed it before the target is skipped without a call
	// (nil: DefaultInputTokensMarginPercent). See context_window.go.
	MaxInputTokens              int  `yaml:"max_input_tokens,omitempty" json:"max_input_tokens,omitempty"`
	MaxInputTokensMarginPercent *int `yaml:"max_input_tokens_margin_percent,omitempty" json:"max_input_tokens_margin_percent,omitempty"`
	resolvedFromWildcard        bool
}

// Target wire APIs of the openai protocol. TargetAPIAuto
// is not a wire API: the gateway chooses Chat Completions or Responses for
// each request translated through the canonical format, and a native
// /v1/responses request keeps the Responses API.
const (
	TargetAPIChatCompletions = "chat_completions"
	TargetAPIResponses       = "responses"
	TargetAPIAuto            = "auto"
)

// EffectiveAPI is the OpenAI wire API a target speaks for an alias that
// serves the given ingress capability. It returns TargetAPIAuto for an auto
// target: the caller decides per request (see NativeResponses).
func (t Target) EffectiveAPI(capability string) string {
	if t.API != "" {
		return t.API
	}
	if capability == "responses" {
		return TargetAPIResponses
	}
	return TargetAPIChatCompletions
}

// NativeResponses reports whether an openai-protocol target serves a
// /v1/responses request in its own dialect: api responses (the default on
// a responses alias) or auto, which never translates a request that is
// already in the Responses API.
func (t Target) NativeResponses() bool {
	api := t.EffectiveAPI("responses")
	return api == TargetAPIResponses || api == TargetAPIAuto
}

// translatedIngress reports whether the alias serves exactly one of the
// translatable ingress capabilities (messages, responses, generate_content).
func translatedIngress(m Model) bool {
	return len(m.Capabilities) == 1 && (m.Supports("messages") || m.Supports("responses") || m.Supports("generate_content"))
}

type Model struct {
	Passthrough    *PassthroughPolicy   `yaml:"passthrough,omitempty" json:"passthrough,omitempty"`
	SystemPrompt   *SystemPromptPolicy  `yaml:"system_prompt,omitempty" json:"system_prompt,omitempty"`
	Hub            *ModelHubPublication `yaml:"hub,omitempty" json:"hub,omitempty"`
	StreamTimeouts *StreamTimeouts      `yaml:"stream_timeouts,omitempty" json:"stream_timeouts,omitempty"`
	RequestTimeout string               `yaml:"request_timeout,omitempty" json:"request_timeout,omitempty"`
	// AttemptTimeout (attempt_timeouts) bounds how long each provider
	// attempt may take to start answering, so a hung target hands over to
	// the next one inside the operation's total deadline. Empty is off.
	AttemptTimeout string                `yaml:"attempt_timeout,omitempty" json:"attempt_timeout,omitempty"`
	LatencyRouting *LatencyRoutingPolicy `yaml:"latency_routing,omitempty" json:"latency_routing,omitempty"`
	// AdaptiveRouting orders targets by passive provider/key health.
	AdaptiveRouting *AdaptiveRoutingPolicy `yaml:"adaptive_routing,omitempty" json:"adaptive_routing,omitempty"`
	// Affinity keeps a session or key on the target that last answered it
	// (routing_affinity).
	Affinity *RoutingAffinityPolicy `yaml:"affinity,omitempty" json:"affinity,omitempty"`
	// Canary splits the alias between stable targets and a canary target,
	// with an optional shadow copy (canary_routing).
	Canary *CanaryPolicy `yaml:"canary,omitempty" json:"canary,omitempty"`
	// PromptCompression is opt-in structural Chat compaction.
	PromptCompression *PromptCompressionPolicy `yaml:"prompt_compression,omitempty" json:"prompt_compression,omitempty"`
	// ContextOverflow is what the alias does with a request larger than its
	// targets' windows (context_overflow).
	ContextOverflow *ContextOverflowPolicy `yaml:"context_overflow,omitempty" json:"context_overflow,omitempty"`
	Retry           *RetryPolicy           `yaml:"retry,omitempty" json:"retry,omitempty"`
	ID              string                 `yaml:"id" json:"id"`
	Targets         []Target               `yaml:"targets" json:"targets"`
	Capabilities    []string               `yaml:"capabilities" json:"capabilities,omitempty"`
	// InputModalities declares the input the alias takes (text, image,
	// audio, file); auto routing's modality routing reads it before the
	// model registry.
	InputModalities []string          `yaml:"input_modalities,omitempty" json:"input_modalities,omitempty"`
	Cache           *ExactCachePolicy `yaml:"cache,omitempty" json:"cache,omitempty"`
	AutoRoute       *AutoRoute        `yaml:"auto_route,omitempty" json:"auto_route,omitempty"`
	// SemanticCache caches chat answers.
	SemanticCache *SemanticCachePolicy `yaml:"semantic_cache,omitempty" json:"semantic_cache,omitempty"`
	// Semantic fallbacks: the alias a request goes to when the
	// provider refuses it for context length or content policy.
	ContextWindowFallback string `yaml:"context_window_fallback,omitempty" json:"context_window_fallback,omitempty"`
	ContentPolicyFallback string `yaml:"content_policy_fallback,omitempty" json:"content_policy_fallback,omitempty"`
	// RoutingStrategy orders targets: ordered (default), cost or least_busy.
	RoutingStrategy string `yaml:"routing_strategy,omitempty" json:"routing_strategy,omitempty"`
	// UnsupportedParameters is refuse (default: 422 before any call) or drop
	// (remove what a translated target declares unsupported, and say so).
	UnsupportedParameters string `yaml:"unsupported_parameters,omitempty" json:"unsupported_parameters,omitempty"`
	// StreamUsage is client (default) or inject: inject asks a Chat
	// Completions stream for its usage when the client did not, and keeps
	// it out of the client's stream (stream_usage.go).
	StreamUsage string `yaml:"stream_usage,omitempty" json:"stream_usage,omitempty"`
	// StreamSettleOnDisconnect overrides the global
	// stream_settle_on_disconnect flag for this alias: inherit (default, also
	// empty), on or off. A key's own value wins over it; read only while
	// stream_settle_overrides is on. See stream_settle.go.
	StreamSettleOnDisconnect string `yaml:"stream_settle_on_disconnect,omitempty" json:"stream_settle_on_disconnect,omitempty"`
	// Batch (provider_batches) is gateway (default, also empty: the
	// line-by-line engine) or provider: batch files of this alias go to the
	// provider's own batch API, at its batch price.
	Batch string `yaml:"batch,omitempty" json:"batch,omitempty"`
	// MaxRequestBodyMiB overrides network.max_request_body_mib for
	// this alias on every inference route; zero inherits it (request_body.go).
	MaxRequestBodyMiB int `yaml:"max_request_body_mib,omitempty" json:"max_request_body_mib,omitempty"`
	// Codex (codex_model_catalog) tunes this alias's entry in the
	// Codex CLI model catalog (codex_model.go).
	Codex *CodexModelSettings `yaml:"codex,omitempty" json:"codex,omitempty"`
	// Speech tunes how an audio_speech alias delivers its clips
	// (speech_buffer) and which voices it declares (speech_voices); see
	// speech.go.
	Speech *SpeechPolicy `yaml:"speech,omitempty" json:"speech,omitempty"`
	// FileDefaults (gemini_file_defaults) is the slice and resolution
	// a file part gets when the request names none; see file_inputs.go.
	FileDefaults *FileDefaults `yaml:"file_defaults,omitempty" json:"file_defaults,omitempty"`
	// AliasOf (model_aliases) makes this entry another client name for
	// a canonical model: it serves that model's targets and policies and
	// declares nothing else but its ID and disabled (model_aliases.go).
	AliasOf string `yaml:"alias_of,omitempty" json:"alias_of,omitempty"`
	// Follows (model_follows) makes this entry a moving alias: it
	// serves the newest declared version of a model family on one provider,
	// resolved when the configuration is validated (model_follows.go).
	Follows  *ModelFollows `yaml:"follows,omitempty" json:"follows,omitempty"`
	Disabled bool          `yaml:"disabled" json:"disabled"`
	Source   string        `yaml:"-" json:"-"`
	// followed is the canonical model a Follows entry resolved to when
	// this configuration was validated; empty when nothing qualifies.
	// followDone tells an empty answer from one never computed (a copy).
	followed   string
	followDone bool
}

// RatePolicy keeps legacy key/team/end-user minute ceilings and optional
// process-local concurrency, or a canonical model/key-model request window.
// TPM and spend require separate token/cost reservation semantics.
type RatePolicy struct {
	ModelID           string `yaml:"model_id,omitempty" json:"model_id,omitempty"`
	RequestsPerWindow int    `yaml:"requests_per_window,omitempty" json:"requests_per_window,omitempty"`
	Window            string `yaml:"window,omitempty" json:"window,omitempty"`
	ID                string `yaml:"id" json:"id"`
	Subject           string `yaml:"subject" json:"subject"` // key, team or end_user (each end user of a team)
	SubjectID         string `yaml:"subject_id" json:"subject_id"`
	// RPM is the legacy minute ceiling. Zero is unset: legacy policies need
	// MaxConcurrent; model profiles use RequestsPerWindow instead.
	RPM int `yaml:"rpm" json:"rpm"`
	// MaxConcurrent (concurrency_limits) caps the requests of the key,
	// of the team's keys or of the organization's keys (subject tenant) in
	// flight at once in this process; zero, the default, means no cap. Not
	// for end_user policies.
	MaxConcurrent int  `yaml:"max_concurrent,omitempty" json:"max_concurrent,omitempty"`
	Disabled      bool `yaml:"disabled" json:"disabled"`
	// Mode is enforce (the default, also empty) or observe
	// (features.rate_limit_observe_mode): an observed
	// policy counts its requests like an enforced one and never refuses;
	// a request past the limit is admitted and counted as would-limit.
	Mode   string `yaml:"mode,omitempty" json:"mode,omitempty"`
	Source string `yaml:"-" json:"-"`
}

// Rate policy modes.
const (
	RateModeEnforce = "enforce"
	RateModeObserve = "observe"
)

// Observed reports a policy that counts without refusing.
func (p RatePolicy) Observed() bool { return p.Mode == RateModeObserve }

// MaxRateConcurrency bounds rate_policies[].max_concurrent.
const MaxRateConcurrency = 100_000

// TeamPolicy is an additional ceiling on every key bound to a team.
// Empty lists deny that resource; absence of a policy preserves legacy access.
type TeamPolicy struct {
	Team          string   `yaml:"team" json:"team"`
	AllowedModels []string `yaml:"allowed_models" json:"allowed_models"`
	Scopes        []string `yaml:"scopes" json:"scopes"`
}

// ManualPrice records an operator-reviewed rate for one exact provider
// connection and upstream model: text-token rates, or one media
// unit price for a model no catalog prices, such as a Replicate image model.
// An effective entry wins over every automatic price for what it prices;
// it is advisory valuation data, not a billing ledger.
type ManualPrice struct {
	ProviderID       string `yaml:"provider_id" json:"provider_id"`
	ModelID          string `yaml:"model_id" json:"model_id"`
	InputPerMillion  string `yaml:"input_per_million,omitempty" json:"input_per_million,omitempty"`
	OutputPerMillion string `yaml:"output_per_million,omitempty" json:"output_per_million,omitempty"`
	// Unit, when set, makes the entry a media price instead of text rates:
	// per_image, per_character, per_audio_second or per_video_second, with
	// UnitPrice in USD per unit. It prices only an alias serving that media
	// capability, never text.
	Unit          string `yaml:"unit,omitempty" json:"unit,omitempty"`
	UnitPrice     string `yaml:"unit_price,omitempty" json:"unit_price,omitempty"`
	EffectiveFrom string `yaml:"effective_from" json:"effective_from"`
	SourceURL     string `yaml:"source_url" json:"source_url"`
	// ServiceTiers prices the tiers an answer may report, each from
	// the same source_url and effective date. An unpublished tier uses
	// the corresponding standard rate as an estimate.
	ServiceTiers map[string]ManualTierPrice `yaml:"service_tiers,omitempty" json:"service_tiers,omitempty"`
}

var Capabilities = inferenceCapabilities()
var teamID = lazyregexp.New(`^[a-z][a-z0-9_-]{1,63}$`)
var geminiModelID = lazyregexp.New(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
var priceProviderID = lazyregexp.New(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
var priceDecimal = lazyregexp.New(`^(0|[1-9][0-9]{0,8})(\.[0-9]{1,9})?$`)

// manualMediaUnit says unit is one a manual price book entry may price,
// the same units the catalogs publish for media.
func manualMediaUnit(unit string) bool {
	switch unit {
	case "per_image", "per_character", "per_audio_second", "per_video_second":
		return true
	}
	return false
}

// FeatureCatalog is the complete operational flag registry exposed to the admin UI.
var FeatureCatalog = []struct{ ID, Group, Description string }{
	{"source_ip_controls", "Security", "Boot: trusted client source resolution and explicit key/admin CIDR restrictions"},
	{"external_authorization", "Security", "Boot: one fail-closed HTTP decision per counted client request at the service of external_authorization.endpoint (the Open Policy Agent Data API shape), asked after the gateway's own authorization, concurrency caps and RPM counters admitted the request, with a typed input that holds no content; the answer can only refuse (403 external_authorization_denied) and a missing answer refuses too (503 external_authorization_unavailable); recorded in the request event"},
	{"client_ip_logging", "Observability", "Opt-in verified client address in structured request logs and OTLP; not financial persistence"},
	{"provider_key_rotation", "Security", "Boot: current and previous provider encryption keys with explicit offline re-encryption"},
	{"session_key_rotation", "Security", "Boot: current and previous session signing keys with absolute previous-key retirement"},
	{"content_key_rotation", "Security", "Boot: content-capture key rotation with an online resumable rewrap (gateway content-rewrap), per-key record counts and a startup refusal while any record still needs a key that is not configured"},
	{"managed_key_cache", "Security", "Opt-in bounded local managed-key authentication cache"},
	{"enterprise_trial", "Product", "Durable vendor-signed fourteen-day trial; requires enterprise_license and PostgreSQL"},
	{"enterprise_license", "Product", "Offline vendor-signed enterprise license availability; never grants operational flags or identity"},
	{"license_management", "Product", "Versioned enterprise license activation; requires enterprise_license, ui, PostgreSQL and control encryption"},
	{"identity_inventory", "Control plane", "Bounded server-side inventories of managed keys, teams and console users"},
	{"identity_details", "Control plane", "Authorized identity details with bounded usage, history and direct limits"},
	{"end_user_tracking", "Observability", "Record a client-declared end user (X-Gateway-End-User or OpenAI user) for filters and rankings"},
	{"request_timing", "Observability", "Record time to first response byte (TTFT for streams) per inference request"},
	{"analytics_rollups", "Observability", "Daily usage rollups rebuilt every five minutes for today and yesterday, readable by API with explicit missing days"},
	{"analytics_saved_views", "Observability", "Per-user saved analytics views and dashboards (filters, time range, up to eight widgets), versioned with compare-and-set and optionally shared read-only with one team; readers still see only their own authorized data; requires usage_analytics and storage"},
	{"analytics_store_usage", "Observability", "Usage analytics (view, comparison and status panel) reads the analytics store copy of the usage events (analytics_store block, engine clickhouse), p95 included over the whole window; PostgreSQL answers while the copy is off, behind analytics_store.copy.max_lag or unreachable, and the report names the store that answered (read_store). Copy lag at /api/v1/admin/analytics-store and on the Usage page; PostgreSQL stays the source of truth"},
	{"analytics_store_request_logs", "Observability", "Request log pages (trace, session, owner and status filters, ordering, offsets) and their CSV export read the analytics store copy of the usage events (analytics_store block, engine clickhouse); PostgreSQL answers while the copy is off, behind analytics_store.copy.max_lag, a redaction is pending or the analytics store is unreachable, and for the client address filter; responses name the store (read_store, X-Read-Store). Request lookups stay on PostgreSQL"},
	{"analytics_rollup_reads", "Observability", "Analytics over more than seven days reads complete, settled days from rollups and only the edges from raw events; P95 is then shown as unavailable"},
	{"reversible_disable", "Governance", "Disable and enable managed keys, teams and console users as the reversible action: a disabled key or every key of a disabled team stops authenticating at once and works again with the same secret when enabled; delete stays the separate tombstone action; requires identity_management and PostgreSQL"},
	{"trash_restore", "Governance", "Restore a deleted key or team, or a disabled user, from the recycle bin within trash.retention_days: global admins, and organization admins inside their organization; audited, and a restored key always gets a new secret; requires recycle_bin and reversible_disable"},
	{"recycle_bin", "Governance", "Browse read-only tombstones of deleted keys, teams and workloads with who deleted them"},
	{"end_user_budgets", "Limits", "Budget and TPM quota policies for each end user declared in X-Gateway-End-User, per team"},
	{"end_user_rate_limits", "Limits", "Requests per minute for each end user declared in X-Gateway-End-User, per team"},
	{"hierarchical_quotas", "Limits", "Per-child quota templates: one TPM, TPD or USD ceiling applied independently to every key, user or team of a parent team, project or organization, reserved atomically with the parent's cumulative ceiling"},
	{"ai_tool_budgets", "Limits", "Budgets per AI coding tool: a quota policy with a clients list counts and refuses only the requests of the listed clients that agent_recognition names (a coding agent or IDE assistant such as claude-code, codex or copilot), each client on its own counter under the policy's key, team, user, membership, project or organization, and the usage query groups requests and cost by client; the client is a label the caller asserts, so a clients policy only narrows spend and every policy without clients still applies; requires agent_recognition and budget_limits or tpm_limits"},
	{"external_usage_connectors", "Observability", "External usage connectors: read the Claude Code usage report or OpenAI organization usage with an administrative key from the environment, keep the latest report per record with corrections and withdrawals, and report usage that may have bypassed the gateway with possible-overlap labels; reporting only, never enforcement; requires usage_analytics and PostgreSQL"},
	{"optimization_insights", "Observability", "Optimization insights: exact-rate measured effects of the gateway cache, provider prompt caching and auto-routing (one effect class per request), immutable baselines that freeze approved rates, workload/sample guards and advisory recommendations that never change a policy; requires usage_analytics and PostgreSQL"},
	{"billing_connectors", "Limits", "Provider cost connectors: read the Anthropic cost report or OpenAI organization costs with an administrative credential from the environment, import only what changed (revisions as adjustments) and reconcile provider charges against gateway estimates per UTC day; requires quota_finance"},
	{"attribution_groups", "Limits", "Governed attribution groups: attribute each request to one application, harness, repository or custom group of its team from server-owned identity (team, key, model) by versioned precedence rules, with an explicit unmatched default; budgets and TPM may target a group; requires usage_analytics and PostgreSQL"},
	{"customer_portal", "Limits", "Customer portal: customer organizations, teams and members of an operator's own end customers, identified by headers that only trusted keys may send, with organization, team and member budgets (default profiles, expiring member overrides) reserved atomically with every other budget, a customer_budget_crossed alert and usage per customer; requires budget_limits, usage_analytics and PostgreSQL"},
	{"customer_budget_windows", "Limits", "Customer budget windows: a customer organization, customer team, member or budget profile carries up to four budgets with distinct periods (for example a day and a month), reserved and settled together, a refusal naming the window that ran out; requires customer_portal"},
	{"customer_self_service", "Limits", "Self-service customer view: short-lived read-only view tokens, minted by the operator's backend for one customer organization or member, that show only that scope's ceiling, committed spend and daily usage at /customer-view; requires customer_portal"},
	{"customer_portal_credentials", "Limits", "Customer portal credentials: scoped server-side secrets for an operator backend, bound to one operator team and to customer management (read or manage), with optional expiry, live revocation and audit; requires customer_portal"},
	{"attribution_requirements", "Limits", "Team and key require blocks: refuse inference requests that do not declare X-Gateway-End-User or the listed usage tags, before any provider call or quota reservation"},
	{"request_attempts", "Observability", "Record how many upstream attempts (retries and fallbacks) each request made"},
	{"session_tracking", "Observability", "Record X-Gateway-Session-Id to group and filter the requests of one conversation or agent run"},
	{"request_log_live_tail", "Observability", "Auto-refresh the first page of request logs while it is open"},
	{"client_source_metadata", "Observability", "Persist the verified client address of inference requests in a separate table with its own short retention, for authorized filtering, display, export and erasure; never in usage, financial or metric records; requires request_logs and source_ip_controls"},
	{"request_journey", "Observability", "Request detail journey: the persisted records, stages, related trace requests and explicit recording gaps of one request, with a safe console permalink"},
	{"journey_attempt_lines", "Observability", "Request journey lists each provider send of a retried or fallen-back request from its charge lines (target, outcome, status; valuation for analytics readers) instead of only the attempt count; requires request_journey and attempt_charge_lines"},
	{"span_store", "Observability", "Span store: the gateway keeps its own spans (request, routing decision, provider attempts with timing and ledger cost, cache lookups, guardrails, MCP tools, helper calls) in PostgreSQL next to the request log, written off the request path by a bounded batch writer that drops and counts when full, with head sampling, keep-always rules, daily partitions dropped after spans.retention_days and trace and session summaries; a trace drawer from the request log and the journey; requires usage_analytics and PostgreSQL"},
	{"analytics_store_spans", "Observability", "Copy the stored spans (span_store) to the analytics store's spans table with the same cursor, gap and change-log copy as the usage events, kept there for analytics_store.spans_retention_days; single-trace reads stay on PostgreSQL; requires span_store and the analytics_store block"},
	{"agent_sessions", "Observability", "Agent session graph: client-declared agent, turn and parent-session labels on session requests, kept apart from usage, and an authorized timeline that separates asserted labels from observed trace, span, helper and tool relationships"},
	{"access_groups", "Security", "Expand reusable group:<id> model sets in key allowlists and team policies"},
	{"fine_tuning", "Inference", "OpenAI-compatible /v1/fine_tuning/jobs: jobs run at the provider of the alias's first target (OpenAI protocol), with team-owned training files from /v1/files and team-isolated reads, lists, events and cancellation"},
	{"batches", "Inference", "OpenAI-compatible /v1/files and /v1/batches executed by the gateway through its own pipeline (any provider; quotas and ledger per line)"},
	{"message_batches", "Inference", "Anthropic-style /v1/messages/batches (create, retrieve, list, cancel, JSONL results, delete) executed by the gateway's batch engine through /v1/messages as the creating key, for any provider behind the alias, with budgets, quotas, customer and ledger per request; results kept 29 days; no provider-native batch discount; requires batches and anthropic_messages"},
	{"content_capture", "Governance", "Opt-in audit capture of request and response bodies for teams with a capture policy, encrypted with storage.content_encryption_key_env, read only by users with an explicit grant and every read audited; requires console_users and PostgreSQL"},
	{"content_capture_evaluation", "Governance", "One content-capture policy: a team's content_capture policy gains request_view (received as the client sent it, sent after the input guardrails masked it, or both), purposes (audit, evaluation) and operations; with the evaluation purpose, live evaluation rules judge chat, Messages, Responses and generateContent requests, streamed ones included, from the sent view and the answer, never from the received view; the separate evaluation capture policies are folded into content capture and their stored captures stay readable until they expire; the request span says whether its content was captured and for what; requires content_capture"},
	{"content_capture_media", "Governance", "Media store for captured content: the images and audio of a captured request or buffered answer are kept as attachments beside the record, encrypted under the record's own data key, bounded per record (media.max_items, media.max_item_bytes) and per team (media.max_team_bytes), expiring with the record; the record keeps a reference, the size and a hash, and a span never holds media; read through POST /api/admin/content-captures/{id}/media/{media} by readers with content_media:read, every read audited; requires content_capture"},
	{"stored_content_redaction", "Governance", "Redaction of stored content: personal data in what a team's content captures store (the request, the answer, reasoning and ingested application span content) is replaced with typed markers numbered per record, such as [BR_CPF_1] and [PERSON_1], while the provider still receives the request as sent; the essential level uses local detectors with checksums (e-mail, phone, card, IBAN, IP, CPF, CNPJ, CNS, SSN, NIF, secrets), the strict level also calls content_capture.redaction.url for names, addresses and documents; per team in the capture policy's redaction block; requires content_capture"},
	{"content_capture_reasoning", "Governance", "Reasoning as its own part of a captured record: the model's reasoning or thinking, streamed or buffered, in the Chat Completions, Messages, Responses and generateContent shapes, is kept apart from the answer, within the policy's max_bytes; shown only to readers with content_reasoning:read; a judge reads it only when its evaluator sets include_reasoning; requires content_capture"},
	{"trace_explorer", "Observability", "Trace explorer and detail: the Traces screen lists traces and spans over one query bar with lenses (overview, evaluations, feedback), facets, a time range and cursor pages, on either span engine; a trace opens as a tree, a time-ruled waterfall and an agent graph, with span tabs Span, Evaluations, Feedback, Logs (the gateway's own records) and Annotations, links both ways between request logs, traces, evaluations and judge traces, and captured content by permission, images and audio inline for readers with content_media:read; requires span_store"},
	{"agent_recognition", "Observability", "Coding-agent runs recognized from traffic alone: with nothing set up on the client, the gateway names the coding agent that made a request (rules over its User-Agent, headers and system prompt, shipped for the common clients and editable), groups the model calls of one run under the client's own run ID or a derived one, counts the turns, records the client-side tool steps the next request reports, links subagents as branches and marks where the client compacted its context; the Agent runs screen lists runs by agent, task and owner and replays one as a thread; the typed task text is kept only under agent_recognition.task_capture, off by default, and read with content_sent:read; requires agent_sessions and span_store"},
	{"agent_transcript_ingest", "Observability", "Agent transcript ingest: POST /v1/traces accepts OTLP/HTTP JSON spans in the OpenTelemetry GenAI conventions (invoke_agent, chat, execute_tool) from a client plugin that uploads the agent's own transcript, with a key that holds traces:write; the spans join the run named by gen_ai.conversation.id in the key's team and organization, adding the thread, the subagent branches and the compaction divider the traffic alone could not show; message content in the upload is discarded; requires agent_recognition"},
	{"otlp_ingest", "Observability", "OTLP ingest of application spans: POST /v1/traces accepts an application's OpenTelemetry spans (OTLP/HTTP protobuf or JSON, gzip) from a key of a team that holds traces:write; GenAI 1.37+ and OpenInference spans become app spans (agent, tool, llm, embedding, retrieval, guardrail...) in the key's team and organization, joined to the gateway's own spans of the same trace, with the non-GenAI spans that connect them kept as connectors, instrumentation issues recorded per span and message content stored only under the team's app_spans capture purpose; bounded by otlp_ingest and the key's rate policies; requires span_store"},
	{"public_trace_api", "Observability", "Public trace, evaluation and evaluator API: keys of a team read its traces and spans (traces:read, GET /v1/traces, GET /v1/traces/{trace_id}), its evaluation results (evaluations:read, GET /v1/evaluations) and its evaluators (evaluators:read), and keep evaluators as code from CI (evaluators:write, PUT /v1/evaluators/{name}, a new draft version; POST /v1/evaluators/{name}/publish, audited), and work its review queues and comment threads as one more annotator (reviews:read, reviews:write, /v1/review-queues, /v1/comments); requires span_store"},
	{"evaluation_result_retention", "Governance", "Evaluation result retention: with metadata_retention, evaluation results, dataset runs and their items older than the metadata retention window are purged in bounded batches; human annotations, results of annotated or retained traces and the datasets themselves are kept; requires metadata_retention and evals"},
	{"request_replay", "Observability", "Request replay: an operator with requests:replay and content_sent:read of the team resends the captured sent view of a Chat Completions, Messages or Responses request as a new request under their own identity and limits, with origin=replay and a link both ways to the request it replays; it spends, and it is refused with the reason when the content was not captured; requires content_capture, span_store and evaluation_tracing"},
	{"mcp_request_replay", "Observability", "Replay of MCP operations, with request_replay: an operator replays a captured MCP operation as a new request of their own through the MCP execution path, a read (tools/list, resources/list, resources/read) always and a tools/call only of a tool its server declares read-only and not destructive, both when it was called and when it is replayed (a reviewed console server: as its approved snapshot pins them); anything else is refused with the reason before it reaches the server, with no override; MCP operations are captured for it under the team's content capture policy, the sent view only; requires request_replay and mcp_execution"},
	{"topics", "Governance", "Topics: traces, sessions and agent runs clustered into named topics per facet (Intent, Sentiment, Outcome, Issues, and Signals with no model) on the operator's own models and keys: facet summaries from the masked sent view, embeddings, clustering in the gateway, named topics with stable identities, live maps assigned as traffic arrives and refitted on a schedule, snapshots of one slice, treemap, scatter and table with spend, latency, error rate and evaluation pass rate per topic, the topic term in the trace explorer and in evaluator rules, a dataset or an evaluator from a topic, the admin MCP server and the gateway topics commands; bounded by a daily budget per organization and billed as its own helper kinds; permissions topics:read and topics:manage; requires evals and span_store; see the topics block"},
	{"topics_findings", "Governance", "Topic, cost and reliability findings: spikes of a topic's share, spend, latency or error rate, a growing Issues topic, negative sentiment or a falling pass rate in a topic, and model-free detectors over stored spans (prompt prefixes billed uncached, large tool results, verbose answers, recurring tool errors, retry loops, wasted spend of failed traces), each raised once as an alert with its impact and evidence traces and reopened when it returns; the detectors need no map; requires alert_rules and span_store"},
	{"topics_custom_facets", "Governance", "Custom Topics facets: a team writes its own facet (a prompt with the summary output contract and an optional closed list of labels), versioned; a new version summarises new traffic only; requires topics"},
	{"trace_query", "Observability", "One query language and saved views: the trace explorer, the request log, evaluator rule filters and alert rules read one grammar (AND, OR, NOT, parentheses, value lists, ranges, child. and parent. terms) over one catalogue of typed fields with the gateway's own facts (fallback, canary side, cache, guardrail outcome, customer, team, prompt revision, evaluation results); facet counts of any field; full text over captured content for readers with content_sent:read, bounded and audited (trace_query.text_search_max_records); saved views per person, team or organization (saved_views:read, saved_views:save, saved_views:share); GET /api/admin/query/fields, POST /api/admin/query/validate, /api/admin/views; with the flag off the trace explorer keeps terms joined by AND; requires request_logs (the trace explorer uses it when trace_explorer is on)"},
	{CustomDashboardsFlag, "Observability", "Custom dashboards: a person builds a dashboard of widgets (a time series as lines or bars, a single figure, a Markdown note) over the usage query's metrics and dimensions and over the query language of the trace explorer, with filters, a breakdown and a live preview; a dashboard is private, a team's or an organization's, and every widget is answered with the reader's own authorization, so a shared dashboard never shows a reader more than the screens would; every save is a version that can be read and restored (the dashboards block: per_owner, total, widgets_per_dashboard, versions_kept); permissions dashboards:read, dashboards:save and dashboards:share; requires usage_analytics and storage"},
	{"review_multi_annotator", "Governance", "Human review v2: a review queue takes traces and spans as items beside requests, sessions and experiment items, and shows each as the trace view does, with the judges' results on it; several people review one item, each under their own lock (annotators_per_item, lock_timeout_seconds per queue; defaults in the review block); the item then carries each reviewer's values, the final value of every field (unanimous, majority, mean of numbers) and whether they differed, and a tie waits for someone with reviews:calibrate; items assigned to named reviewers (reviews:assign), required fields, skip, drafts, a reviewer's own list, queue export, and calibration of each judge against the reviewers (GET /api/admin/evals/calibration); permissions reviews:annotate, reviews:assign, review_queues:manage and reviews:calibrate; requires evals"},
	{"review_automations", "Governance", "Review automations: a rule in the query language fills a review queue or a dataset from live traffic, looking forward only, with a sample rate, a cap on what it adds in all (it pauses there, with the reason) and a cap per day; bounds and pace in review.automations; a dataset automation copies captured content as its owner, who must hold content_sent:read; /api/admin/automations; requires evals, trace_query and span_store"},
	{"span_structural_items", "Observability", "Structural capture items: without any content, the request span and the exported OTLP server span record the conversation's shape: message count and roles, declared tools and tool calls by name (bounded), attachment counts by type and the token split; for teams that capture no content; shown to readers with content_structure:read"},
	{"eval_capture", "Governance", "Live evaluation: per-team opt-in capture of sampled chat requests (after guardrail masking, encrypted, bounded retention), rules that judge them and annotation queues"},
	{"evals", "Governance", "Evals: score configs, scores on requests and sessions, versioned datasets, LLM-as-judge evaluators and experiment runs through the gateway"},
	{"evaluation_tracing", "Governance", "Judge calls as linked, labelled traffic: every request log row is stamped with its origin (app, evaluation, experiment, playground, helper, shadow; older rows of the gateway's own evaluation traffic are classified by a resumable background backfill), each judge run is its own trace with a judge span linked both ways to the span or trace it judged (stored links and OTLP span links), a result carries its judge trace, judge request and judge cost from the ledger, evaluators report health (ok, degraded, blocked) and 7-day cost, the request log says what a judge request judged, and origin is a usage and cost dimension; requires evaluation_results"},
	{"cost_request_insights", "Observability", "Cost per request: the Cost view and GET /valuation add the median, p95, p99 and largest known cost of one request and the most expensive requests of the selection with a link to their traces; /analytics/query gains p50_cost_usd, p95_cost_usd, p99_cost_usd, max_cost_usd and avg_cost_usd by any dimension; requires usage_valuation"},
	{"cost_price_source_label", "Observability", "Price source label: gateway_cost_usd_total carries price_source (catalog, price_book or price_book_override), so spend valued at an automatic catalog price is told apart from spend valued at an operator's price book entry on /metrics and the OTLP metrics push; requires usage_valuation"},
	{"inference_request_metrics", "Observability", "Inference request series: gateway_inference_requests_total and the gateway_inference_request_duration_seconds histogram count every finished inference request by configured provider and model, streaming (true, false) and outcome (ok, error, canceled, where canceled is a client that went away and is not an error) on /metrics and the OTLP metrics push"},
	{"pricing_coverage", "Observability", "Pricing coverage: every answered model call is counted by whether its cost could be computed, on gateway_pricing_coverage_total{provider,model,status} on /metrics and the OTLP metrics push and as the pricing_status dimension of /analytics/query: complete (a known cost, a valid zero included), partial (the final usage or a cached-token price is missing), inconsistent (the reported counters do not add up or are negative) or unavailable (no price applies); the reported cost never changes; requires usage_valuation"},
	{"session_explorer", "Observability", "Sessions: Traces → Sessions lists the sessions of a time range (the traces that share X-Gateway-Session-Id in a team) over the query language's sessions scope with traces, requests, duration, cost, tokens, end user, agents, failed evaluations and one column per session evaluator, and a session opens with its header, child sessions, its own results, the results of its traces rolled up and a transcript of one turn per trace (the user's message and the answer for a reader of the sent view); POST /v1/sessions/{id}/close lets a client make the session's evaluator runs due without waiting for evaluation.session_idle; on either span engine, within the reader's teams; requires trace_explorer and session_tracking"},
	{"agent_insights", "Observability", "Agents page: Observability -> Agents shows the agents that use the gateway (declared with X-Gateway-Agent-Id or named by a recognized run): requests over time, the recent agents with last seen, versions, p95 latency, tokens, cost (partial and unknown named), spans and error rate, the most expensive and the slowest, an agent's versions (declared with X-Gateway-Agent-Version, else a fingerprint of the request's instructions, tools and model) and a comparison of two versions (models, tools for readers of the records' structure, instructions for readers of the sent view), with links to the agent's spans and sessions; the request span records the version and hashes and a catalogue keeps tool names; on either span engine, within the reader's teams; requires trace_explorer"},
	{"end_user_pages", "Observability", "End users: Traces → Users lists the end users a client declared (X-Gateway-End-User) over a time range with sessions, traces, requests, errors, cost, tokens, failed evaluations, first and last seen, over the query language's users scope, and an end user opens with those totals and its traces, sessions and evaluations; figures are summed on read from the trace summaries, so erasing an end user removes them; on either span engine, within the reader's teams; requires trace_explorer and end_user_tracking"},
	{"tool_call_analytics", "Observability", "Tool calls view: Usage → Tools and GET /traces/tools read the tool spans the gateway stores (gateway-run MCP tools and the tools a client reported) and show per tool the calls, errors, success and error rate and average latency, with calls and errors over time, on either span engine, within the reader's teams; requires trace_explorer"},
	{"quality_kpi_cards", "Observability", "KPI cards with the previous period: the Quality view shows requests, average duration, cost and error rate of the selection beside the same figures for the period of equal length just before it, and /analytics/query takes compare=previous to answer both periods from one query; requires evaluation_metrics"},
	{"query_tool_fields", "Observability", "Tool facts as query fields: the request span records how many tools the request offered and how many tool calls the model's answer made (counts only, never names, arguments or results), so the query language's tools.available and tools.called ask for requests that offered tools and called none (tools.available>0 tools.called:0), on either span engine; requires trace_query and span_store"},
	{"query_review_queue", "Observability", "Review queue as a query field: review.queue:<queue ID> keeps the traces that are items of a review queue the reader may read (as a trace, a span, a request or a session), and review.queue:* those in any of them, in the trace explorer, the request log, monitors and saved views; requires trace_query and evals"},
	{"alias_evaluator_usage", "Governance", "Evaluators by alias: a model alias lists the evaluators that use it as their judge route, within the reader's teams (GET /models/{id}/evaluators), and deleting an alias in use warns with that count; requires evaluators"},
	{"route_experiments", "Governance", "Route experiments: a team scores the two sides of a canary alias by one of its evaluators: per side the traces, pass rate, errors, tokens, cost per trace and p95 duration from the team's own traffic, with the canary's lift over stable; with guarded rollback (an operator opt-in through the alias's canary.auto_rollback), a canary whose pass rate falls more than max_drop below stable over at least min_samples results per side is rolled back through the canary auto-rollback, as an audited routing version; route_experiments:read and route_experiments:manage; requires canary_routing, evaluators and span_store"},
	{"judge_guardrail_decision_models", "Security", "Decision-model judges in guardrails: a guardrails[].provider.type judge guardrail may run an evaluator whose judge alias is a decision model (System One), one short call that answers a probability instead of text; for a yes/no evaluator provider.score_threshold (0-1, default 0.5) is the probability from which the answer counts as yes, and the evaluator's pass criteria then decide; block or monitor mode, the same bounds, helper-call billing and results as any judge guardrail; requires judge_guardrails and systemone_decisions"},
	{"judge_guardrails", "Security", "Judge-backed guardrails: guardrails[].provider.type judge runs one of the gateway's evaluators on the request text (input) or the answer (output) before it goes on, in block or monitor mode, bounded by the guardrail's timeout, max_tokens and max_input_chars; a failing assessment blocks with guardrail_blocked, a judge that cannot answer follows on_error (block answers 503 guardrail_unavailable, allow lets it through), so nothing is blocked without a decision; the judge call is a helper call of the request's team and a child span of its trace, never itself checked by a judge guardrail, and every decision is an evaluation result on the request; requires guardrails and evaluators"},
	{"failure_insights", "Observability", "Wasted spend and failure insights: GET /insights/wasted-spend sums what a selection paid for nothing (earlier sends of retried or fallen-back requests from their charge lines, failed requests, answers that failed an evaluation), with evidence traces; GET /insights/failures groups failed provider sends and tool calls by provider, model, outcome and status (or tool) with counts, first and last seen and example traces, on either span engine, each group with a triage status (open, acknowledged, resolved, ignored) that is audited; Usage → Insights; insights:manage changes a status; requires usage_valuation and span_store"},
	{"experiment_traces", "Observability", "Experiments as traces: each item of a new experiment run is one trace whose judges are nested judge spans with their judge requests (4 items with 2 evaluators are 4 traces, not 12), the run items record their trace and the dataset item version they ran, and the item's trace says which run, dataset, item and version it is; a dataset write is one version with who made it, how and an optional note, the versions are listed with what each added, changed and removed, compared item by item and restored, and a run can pin an older version; items keep their source (manual, csv, capture, span, restore) and the trace and span they came from, and a span of a trace adds its captured request to a dataset; a past run is judged again by more evaluators with a cost estimate first; the experiment_finished alert event names the run, its dataset version, evaluator scores, item count and duration; a model alias lists the experiments whose target or judge it is; requires evaluation_tracing"},
	{"regression_suites", "Governance", "Regression suites: a team's dataset run against an alias (and an optional prompt revision) with assertions, evaluators of the team or sentences its judge alias decides, plus the items' own assertions; each item runs one to five trials and passes when at least pass_threshold of them pass every assertion, and the suite passes when its share of passing items reaches min_pass_rate; a verdict for CI through the public API (POST /v1/eval-suites/{id}/runs, GET /v1/eval-suites/runs/{run}) with documented exit semantics; requires experiment_traces"},
	{"remote_experiments", "Governance", "Remote experiments: a run whose items a team's own endpoint executes; the gateway posts each item (or a batch) to the endpoint, signed with the endpoint's secret (X-Gateway-Signature), through the outbound URL guard, with bounded timeout, retries and concurrency (evaluation.remote_experiments); the endpoint answers the outputs or posts them back with the run's token; each item becomes a trace judged like any other; requires experiment_traces"},
	{"experiment_summaries", "Governance", "Comparison summaries: a summary of two or more compared runs generated through the chat alias each team chose (no default), with its cost estimated first; the call is an experiment_summary helper call of the team, recorded and priced; it reads only the runs' figures, never captured content, and nothing is stored; requires experiment_traces"},
	{"agent_evaluations", "Governance", "Agent evaluations: a team's client-side runner (the Python client's agent evaluation runner and CLI) runs tasks against targets (models through the gateway, or agents built with the Claude Agent SDK or the OpenAI Agents SDK) for a number of trials and checks each outcome with predicate, judge and command checks on the client; POST /v1/agent-evals opens one API run per target over a team dataset, each trial is one trace whose model calls carry the runner's traceparent, POST /v1/agent-evals/{id}/results records outcomes, and the scorecard (pass rate with errors and missing trials in the denominator, pass@k, pass^k, agent and judge cost from the ledger, cost per successful task, latency, model and tool calls, failure classes) is read through the public API and in Evals; no agent code runs in the gateway; requires experiment_traces and evals_public_api"},
	{"agent_simulation", "Governance", "Agent simulation: an experiment whose dataset items are scenarios (a goal, a persona, guidelines, a success condition and a turn limit); a simulated user, a chat alias of the team, talks to the agent under test turn by turn until it reaches the goal, gives up, goes off topic or hits the turn limit; each conversation is one session of traced requests, judged by the run's evaluators over the whole transcript; requires experiment_traces and session_tracking"},
	{"evaluation_metrics", "Observability", "Evaluation metrics: every evaluation result is also a metric on /metrics and the OTLP metrics push (gateway_evaluations_total with evaluation, assessment, value, source, version, metric_type, is_feedback, scope and model; gateway_evaluation_score; gateway_evaluation_runs_total; gateway_evaluation_judge_cost_usd_total; gateway_evaluation_pending), with a bounded number of evaluation, value and version label values and an optional team label (evaluation.metrics); the analytics query gains evaluation metrics (pass_rate, mean_score, feedback_count, judge_cost_usd) and dimensions joined with the usage dimensions, and the Usage screen a Quality section; requires evaluation_results"},
	{"evaluation_monitors", "Governance", "Evaluation monitors: a team watches an evaluator's pass rate, a count of results, its judge spend, a count of spans matching a query, or an evaluator's health, over a trailing window at a fixed step, with alert and warning thresholds, a minimum count, a no-data rule, renotification, mute and a backtest over the last days; a monitor that changes state sends evaluation_monitor_alert or evaluation_monitor_recovered to its alert channels with a link to the matching traces, and raises an alert on the Alerts screen when alert_rules is on; monitors:read, monitors:manage and monitors:global; /api/admin/monitors and YAML evaluation.monitors.items; delivery needs alert_channels; requires evaluation_results"},
	{"trace_latency_monitors", "Governance", "Average-latency monitors: a monitor of type trace_latency watches the average duration of the traces that match a query (every trace with none) over a trailing window and alerts above a threshold in milliseconds, beside the span_query match count, with the same steps, warning threshold, min_count, no-data rule, channels and backtest; requires evaluation_monitors and span_store"},
	{"evaluators", "Governance", "Evaluators: an evaluator owns its live configuration (scope span, trace or session, a filter in the query language, sampling, status draft, active, paused or disabled), so the separate live rules are folded into evaluators and become read-only; a trace evaluator waits evaluation.trace_idle after the trace's last span and a session evaluator evaluation.session_idle, and the trace shows the run as pending meanwhile; every save is a version with a readable spec, two versions compare as a text diff with volume, pass rate, errors, judge cost and tokens per version, live traffic uses the published version and Restore writes an old spec as a new version; the editor tests a draft on real traffic (automatic, on recent matching targets, or manual, on a chosen target with editable variables) as origin=playground with its cost, and shows the expected weekly volume and judge cost before Publish; a daily cost ceiling per evaluator skips runs with judge_budget_refused and pauses it; requires evaluation_tracing, trace_query, span_store and eval_capture"},
	{"code_evaluators", "Governance", "Evaluators, part two: JavaScript code evaluators (function evaluate(data) over the span, trace or session as plain JSON, run in the extension runtime's QuickJS sandbox with no host operation, a fresh instance per run, under evaluation.code limits, with the built-ins similarity, jsonPath and countTokensApprox, and errors written as error results code_timeout, code_memory_limit, code_output_limit, code_error or code_invalid_result), a template library of judges, decision models, code and rules by category with fixture tests, starting from a team's own evaluator, and on-demand runs: Evaluate selection on chosen traces, spans or sessions, on a query over past traffic or on one trace, as jobs of kind on_demand with progress and cancel, capped by evaluation.max_run_targets; requires evaluators"},
	{"evaluation_results", "Governance", "Evaluation results: every score becomes an evaluation result attached to the span, trace or session it judged, with an assessment pass/fail/none, typed values including JSON, a run status ok/error/skipped with a reason, the evaluator and its version, the source (llm, code, human, api, feedback) and the judged traffic's identity; edits keep their history; judge reasoning is encrypted and shown only to content readers; the /evaluations API, POST /v1/scores targets on spans, traces and sessions with feedback, results on the request log, the trace drawer and sessions, and OTLP span events; requires evals and storage.provider_encryption_key_env"},
	{"evals_public_api", "Governance", "Public datasets and experiments API for SDKs and CI: keys with evals:read read their team's datasets and runs, keys with evals:write create runs and link item results (/v1/datasets, /v1/dataset-runs, /v1/dataset-run-items)"},
	{"vector_stores", "Inference", "Team vector stores: text ingestion and similarity search through the gateway's own embeddings route, deny-by-default per team with explicit sharing"},
	{"mcp_connect", "Control plane", "Add MCP servers at runtime or import mcp.json as drafts; executable only after an administrator approves tools from a versioned snapshot, with drift quarantine"},
	{"mcp_user_oauth", "Security", "Per-user OAuth 2.1 (PKCE, RFC 9728/8414 discovery, resource) to MCP servers declared per_user_oauth; tokens encrypted per console user, never falling back to team credentials"},
	{"organizations", "Security", "Organizations above teams: every team belongs to one (org_default by migration) and an organization model ceiling applies on every request"},
	{"organization_management", "Control plane", "Create, rename and set the model ceiling of organizations and move teams between them from the API and console; global administrators only"},
	{"access_group_management", "Control plane", "Create, edit, disable and revert access groups from the API and console"},
	{"setup_token", "Security", "First administrator from the console: while no administrator exists, the one-use secret in the variable named by admin.setup_token_env creates the first named administrator on the console's first-visit screen, then stops working; requires console_users"},
	{"user_invitations", "Security", "Invite named console users with single-use expiring links; the invitee receives the credential"},
	{"organization_model_aliases", "Catalog", "Organization model aliases: client names owned by one organization for an existing canonical gateway model, resolved only for keys of its teams before the gateway-wide aliases (shadowing one of the same name), within its model ceiling; managed by its organization admin and the global admin, or declared in YAML; requires organizations, model_aliases and PostgreSQL"},
	{"organization_admins", "Security", "Multi-tenant mode: the org_admin console role administers one organization (its teams, team-scoped users, keys and audit view), every write checked against the stored organization of its target; organization creation, ceilings, gateway-wide settings and shared provider credentials stay with the global admin; requires organizations, console_users, granular_rbac, team_scoped_console, team_admin_console and PostgreSQL"},
	{"idp_team_sync", "Security", "Map exact IdP group IDs (OIDC claim, SAML attribute or SCIM groups) to existing teams as member memberships tagged idp:<group>; a sync at sign-in or on a SCIM update adds and removes only those, never manual memberships, and never creates a team or grants a role; requires console_users, team_management, team_scoped_console, an IdP source and PostgreSQL"},
	{"invitation_email", "Security", "Send console invitations by e-mail over SMTP (STARTTLS or implicit TLS) with settings in YAML or the console; with SSO configured an invitation only pre-provisions the user, who signs in through SSO; requires user_invitations and PostgreSQL"},
	{"user_bulk_management", "Control plane", "Preview and apply bulk user imports as invitations with per-row results"},
	{"membership_roles", "Security", "Per-team admin or member role for team administrators; narrows key administration to admin memberships"},
	{"identity_ownership", "Control plane", "Team workloads and explicit human or workload key owners captured on each request"},
	{"quota_streaming", "Governance", "Quota reservations and validated terminal usage for native streams"},
	{"quota_native_protocols", "Governance", "Native Anthropic and Gemini quota profiles"},
	{"quota_embeddings", "Governance", "Quota reservations for supported embedding operations"},
	{"quota_video", "Governance", "Durable Runway text-to-video reservations and authorized observation"},
	{"quota_media", "Governance", "Approved typed-unit reservations for supported media profiles"},
	{"quota_image_tokens", "Governance", "GPT Image budgets and token limits: reserve n times the approved per-image output ceiling plus the prompt bytes and input image ceilings, settle the reported text and image tokens at the approved image token prices; requires quota_media"},
	{"quota_finance", "Governance", "Evidence-based reconciliation, provider statements and ledger retention"},
	{"quota_manual_release", "Governance", "Operator control: an administrator holding quota_reservations:release gives back the holds of an unknown reservation, one or a reviewed filtered set, with a written reason; every release is recorded in the finance trail and the audit log and states that the provider may still have charged. Nothing is released automatically. Requires quota_finance"},
	{"budget_limits", "Governance", "Shared USD budget reservations and reported-usage settlement"},
	{"single_charge_settlement", "Governance", "One charge per request: the quota settlement commits in the durable receipt's finalization transaction, the receipt and its usage event carry the reservation ID, and the durable usage recovery worker resumes receipts whose reservation stayed open; requires budget_limits or tpm_limits and PostgreSQL"},
	{"calendar_budget_periods", "Governance", "Calendar UTC week, quarter and year budget ceilings; requires budget_limits"},
	{"lifetime_budget_limits", "Governance", "Nonresetting lifetime protected USD budget ceilings; requires budget_limits"},
	{"temporary_budget_increases", "Governance", "Optional expiring additive USD ceilings; requires budget_limits"},
	{"budget_fallbacks", "Governance", "Budget fallbacks: once a budget policy's spend (settled plus in-flight reservations) reaches one of its budget_fallbacks percentages, Chat Completions, Messages, Responses and GenerateContent requests of the listed aliases are served by that tier's cheaper alias, chosen before the reservation and admitted like a model the client named; disclosed in X-Gateway-Fallback; the budget still refuses at 100%; requires budget_limits"},
	{"global_budget_limits", "Governance", "Shared installation monetary ceiling; requires budget_limits"},
	{"provider_budget_limits", "Governance", "Exact selected provider connection monetary ceiling; requires budget_limits"},
	{"tpm_limits", "Governance", "Shared minute token reservations and reported-usage settlement"},
	{"tpd_limits", "Governance", "UTC-day token ceilings (tpd) on the same reservation and settlement as TPM"},
	{"quota_management", "Control plane", "Versioned budget, TPM and approved quota-rate management"},
	{"usage_tags", "Observability", "Bounded declared usage metadata with finite allowed values"},
	{"usage_tag_defaults", "Observability", "Finite default usage tags from the authenticated team"},
	{"gemini_retries", "Inference", "A model retry policy also repeats native Gemini generateContent (JSON and SSE) on the same target before falling back, only before any byte reaches the client and never with a cached context or provider-hosted tools; requires inference_retries"},
	{"control_snapshot_metrics", "Observability", "Prometheus series for the control configuration version this replica applies, the age of its last successful refresh and its failed refreshes, to measure lag and divergence across replicas"},
	{"mcp_user_static_credentials", "MCP", "Console users store their own static MCP credential (sent as a Bearer token) for servers declared auth: per_user_static (required, no fallback) or allow_user_credential: true (preferred over the team and boot credential); encrypted at rest, never shown after save, rotated or deleted by its owner and audited, used only for calls with keys that user owns; requires mcp_user_oauth"},
	{"mcp_execution_chain", "MCP", "Seal every closed MCP execution record into a SHA-256 hash chain of the audit tamper-evidence design, verified with the audit chain (console, API, gateway audit-verify) and kept verifiable across the trail's retention through checkpoints attested in the audit log; records keep no arguments, results or credentials; requires mcp_execution_audit and audit_tamper_evidence"},
	{"mcp_boot_discovery_history", "MCP", "Discovery history of boot (YAML) MCP servers: every manual or scheduled health check records a snapshot when the listed tools changed (names, schema hashes, support, description hashes), readable and comparable in the API and console; read-only, trust and grants stay in YAML; requires mcp_health_checks"},
	{"mcp_scheduled_health", "MCP", "Background health and discovery checks of trusted MCP servers, opted in per server (console override, YAML servers[].scheduled_health) or by mcp_execution.scheduled_health.default_enabled, with interval, jitter, timeout and a PostgreSQL lease so one replica checks a server at a time; results, latency, tool count and drift against the reviewed tools are stored and shown on the registry card, drift of a console-managed server raises its review (never an approval); requires mcp_health_checks"},
	{"mcp_protocol_2026_07_28", "MCP", "MCP protocol revision 2026-07-28 (stateless Streamable HTTP, server/discover, per-request _meta, Mcp-Method/Mcp-Name/Mcp-Param headers): served by the ingress beside 2025-11-25 (mcp_execution.ingress.protocol_versions) and spoken to upstream servers per mcp_execution.protocol_version (2025-11-25, 2026-07-28 or auto, per-server override); the negotiated revision is recorded per operation; requires mcp_execution"},
	{"mcp_composition_snapshot", "MCP", "Composed MCP tools of a console-managed server name the reviewed snapshot their approval pins in _meta[\"m7gtw/snapshot_id\"]; requires mcp_composition and mcp_connect"},
	{"quota_background_responses", "Governance", "Budgets, TPM and TPD admit Responses background mode: the reservation made at create is kept in a durable row bound to the provider response, settled with the exact usage when a GET, a cancel or the background worker observes the terminal response, released when the provider shows it ended with no output and no usage, and held as unknown when it expires unobserved; any replica settles it, once; requires responses_lifecycle and budget_limits or tpm_limits"},
	{"responses_cache_options", "Governance", "Budgets, TPM and TPD admit OpenAI Responses prompt_cache_options (prewarm, comparison_response_id, mode), access_programs and, with quota_background_responses, background_options: checked for shape and sent as given, with the same input and output bounds as any Responses request"},
	{"provider_batches", "Inference", "Batch files whose lines all name aliases with batch: provider of one provider go to that provider's own batch API (OpenAI, Anthropic, Gemini API, Vertex AI, Bedrock): guardrails and capture run on each line before upload and a blocked line is never sent, the whole file's worst case is reserved at submission and a file over the remaining budget is refused before upload, a leased job polls the provider and resumes on another replica without a second upload, results are mapped back to the OpenAI or Anthropic shape and each line is valued at the batch tier and settled on its own; no fallback inside a provider batch, a failed job runs line by line only with provider_batches.on_failure gateway; requires batches"},
	{"vertex_priority_paygo", "Inference", "Vertex AI Priority PayGo: a Gemini on Vertex AI connection at the global, us or eu location that sets providers[].priority_paygo sends Google's priority request headers on its generateContent calls; the answer's trafficType (ON_DEMAND_PRIORITY, or ON_DEMAND when Google downgrades it) selects the price, and a budget reserves at the priority price"},
	{"streaming_file_uploads", "Inference", "POST /v1/files streams the file part into 1 MiB PostgreSQL chunks of one transaction, with the 50 MiB limit, UTF-8, batch and fine-tune checks run on the stream, so an upload's memory does not grow with the file; a refused upload stores nothing; requires batches"},
	{"quota_subject_lists", "Governance", "A budget, TPM or TPD policy assigned to an explicit list of up to 256 subjects (keys, teams, users, projects, memberships) with subject \"subjects\"; each listed subject has its own counter, as if the policy were written once per subject; requires budget_limits or tpm_limits"},
	{"membership_budgets", "Governance", "The membership quota subject: one user within one team (<user>/<team>), counted on its own counter for that user's attributed keys of that team; requires budget_limits or tpm_limits"},
	{"stage_denominators", "Observability", "Count inference requests at each stage (received, authenticated, admitted, responded, persisted, valued, reconciled), refusals before persistence included, with one in-memory atomic add per stage and a flush to PostgreSQL every 15 seconds; GET /api/v1/admin/analytics/stages and the analytics page show coverage per stage; requires usage_analytics"},
	{"video_job_owner", "Observability", "Keep the key owner of a video job from its creation and attribute the job's polls to it, even if the key's owner changes before the job ends; requires identity_ownership and quota_video"},
	{"usage_tag_provenance", "Observability", "Record which layer set each usage tag (team, model or key default, or the X-Gateway-Tags header) with the usage event and show it in the request journey; requires usage_tags"},
	{"usage_tag_scoped_defaults", "Observability", "Default usage tags per model alias and per key on top of the team defaults (usage_tags.defaults_by_model, defaults_by_key; precedence team, model, key, client header); requires usage_tag_defaults"},
	{"usage_tag_management", "Control plane", "Versioned management of accepted usage tag values"},
	{"metadata_retention", "Governance", "Opt-in bounded retention of finalized inference metadata"},
	{"audit_retention", "Governance", "Contractual retention of the administrative audit log: a minimum floor that refuses shorter settings, an optional maximum ceiling, bounded audited purge batches; active legal holds always block the purge"},
	{"end_user_deletion", "Governance", "Erase what is stored for one declared end user of one team: request-log and receipt attribution cleared, captured content, evaluation captures and client addresses deleted, financial records kept; dry run, durable idempotent jobs, blocked by legal holds"},
	{"audit_tamper_evidence", "Governance", "Seal every committed administrative audit row into a SHA-256 hash chain, verify it on demand (console, API, gateway audit-verify) and keep it verifiable across retention purges through recorded checkpoints"},
	{"legal_holds", "Governance", "Place and release legal holds that suspend every destructive retention purge and per-end-user deletion while active"},
	{"skill_registry", "Control plane", "Versioned, authorized UTF-8 skill distribution registry"},
	{"skill_entitlements", "Governance", "Additional team plan ceiling for scoped skill distribution reads"},
	{"skill_management", "Control plane", "Draft, publish and revert skill revisions with explicit team grants"},
	{"skill_submissions", "Control plane", "Team members submit skills, a built-in content scan runs on every submission and publication, and global admins approve (publishing the scanned revision) or reject; a failed scan blocks publication; requires skill_registry and skill_management"},
	{"skill_marketplace", "Control plane", "Authenticated plugin marketplace feed of the published skills granted to the calling key's team, with per-revision archives and SHA-256, installable by a coding-agent client; requires skill_registry and skill_marketplace.public_base_url"},
	{"skill_signing", "Governance", "Require a verified Ed25519 publisher signature (skill_signing.trusted_keys) to publish a skill revision and to deliver its bundle; removing a key revokes what it signed"},
	{"native_skills", "Inference", "Provider-native skills (Messages container.skills, run by the provider in its code-execution container) on aliases whose targets are all native Anthropic Messages targets; refused before any send otherwise; requires anthropic_messages"},
	{"prompt_json_schema", "Developer", "Bounded JSON Schema 2020-12 typed prompt inputs"},
	{"prompt_registry", "Developer", "Versioned text prompt registry with explicit content access"},
	{"prompt_scoped_read", "Security", "Read-only prompt content for active owning-team memberships"},
	{"prompt_entitlements", "Governance", "Additional team plan ceiling for scoped prompt reads"},
	{"prompt_management", "Control plane", "Versioned prompt drafts and explicit publication"},
	{"prompt_render", "Developer", "Bounded published text prompt rendering without provider calls"},
	{"prompt_api", "Developer", "Published prompt reads by an authenticated key of the owning team"},
	{"prompt_api_render", "Developer", "Published prompt rendering by an authenticated key of the owning team"},
	{"prompt_tracking", "Observability", "Prompt revision on traffic: the request log row and the request span record the registry prompt and revision a request was built from, marked rendered (the request carried the render token the published-prompt render returned, signed by the gateway for the key's team), declared (the client's X-Gateway-Prompt-Id and X-Gateway-Prompt-Revision, a claim) or system (the required system prompt the gateway applied); the prompt page shows volume, latency, cost, tokens and pass rate per revision, the linked requests and a Run experiment of a revision; query fields prompt, prompt.id, prompt.revision and prompt.source; {{prompt.variables.<name>}}, {{prompt.query}} and {{prompt.context}} in evaluators; requires prompt_registry"},
	{"prompt_events", "Observability", "Prompt events: creating a prompt, publishing a revision and deleting a prompt record prompt_created, prompt_version_published and prompt_deleted, whatever path made the change (console, admin API, team-delegated writes, the YAML file), with the prompt's team and organization; alert channels subscribe to them and alert rules of the prompts signal match them for their own team or organization; delivery needs alert_channels; requires prompt_registry"},
	{"playground_prompt_variants", "Developer", "Prompt variants in the Playground: a Prompt variants tab runs revisions of one registry prompt side by side (each column a revision and an alias, rendered for the console session, any stored revision the role reads, sent with X-Gateway-Prompt-Id and -Revision), starts an experiment of a column's revision and model in Evals, and opens a request span in the Playground with its prompt revision and the variables read back from its captured content (an audited read, needs prompt_tracking and content_sent:read); requires playground_prompts"},
	{"prompt_improve", "Developer", "Improve a prompt revision: a suggestion for the revision's messages generated through the chat alias the team chose for it (no default), shown as a diff the user accepts into a new draft, never published by itself; each call is a helper call (prompt_improve) of the team, recorded and priced like the others; requires prompt_registry and prompt_management"},
	{"prompt_labels", "Developer", "Prompt labels and Deploy to: named labels such as production and staging, each pointing at one stored revision of a prompt of the team; Deploy to moves a label to a revision or copies another label's revision (staging to production), audited, with the prompt_label_deployed event; the prompt API reads and renders a prompt by label, and with prompt_tracking a request rendered by label records it (prompt.label); requires prompt_registry and prompt_management"},
	{"durable_usage", "Observability", "Persist usage receipts before inference and reconcile incomplete attempts"},
	{"feature_plan_entitlements", "Governance", "Apply explicit tenant feature rights at admission; operator safety controls remain mandatory"},
	{"organization_plan_entitlements", "Governance", "Additional organization plan ceiling intersecting existing team rights"},
	{"plan_entitlements", "Governance", "Enforce explicit team plan rights independently of authorization"},
	{"entitlement_management", "Control plane", "Versioned plan and team entitlement management"},
	{"latency_routing", "Resilience", "Process-local passive response-header latency routing"},
	{"prompt_compression", "Inference", "Opt-in deterministic Chat prompt compaction per alias: runs of empty lines in prose (not in text with code fences, indented lines or diffs), consecutive exact repeated messages; lines never edited; system, tool, JSON, multimodal and non-text messages untouched; no summarization or model call"},
	{"shared_routing_state", "Resilience", "Share passive latency observations, in-flight counts per destination (least-busy occupancy, adaptive load and the admission max_concurrency ceiling) and routing affinity pins across replicas through PostgreSQL; a worker syncs every routing_state.sync_interval, the request path reads only its in-memory snapshot, and a slow or unreachable store falls back to local state at once"},
	{"context_overflow", "Inference", "Per-alias policy for a request larger than its targets' declared windows (context_overflow): escalate to a target that fits, truncate the oldest turns (system prompt and tool call pairs kept) or replace them with a summary from a named chat alias billed to the caller; refused otherwise; X-Gateway-Context-Overflow says what was done; Chat Completions and the Messages and Responses requests translated through it; requires context_window_check"},
	{"routing_affinity", "Resilience", "Per-alias sticky routing (affinity: mode session or key): the requests of one session header value or one key keep the target that last answered them while it stays eligible, healthy and under capacity; scoped by organization and team, bounded LRU per alias, process-local unless shared_routing_state is on"},
	{"canary_routing", "Resilience", "Per-alias canary (canary: target, percent, sticky key|session|request): a keyed digest of the key or session draws its side once, the stable side never reaches the canary or shadow target and the canary side tries the canary target first; with the flag off an alias with a policy routes only to its stable targets"},
	{"canary_shadow", "Resilience", "Shadow copies for a canary policy (canary.shadow): a sample of stateless requests is copied in the background to a shadow target, as the same key and charged to it, with its answer discarded, caches bypassed and bounded concurrency; never for files, batches, realtime or stateful calls; requires canary_routing"},
	{"canary_auto_rollback", "Resilience", "Automatic canary rollback (canary.auto_rollback): when the canary target's error rate or mean latency in the window passes its threshold, the canary percent is set to 0 on the replica at once and written as an audited routing version when the store allows; promotion stays a human action; requires canary_routing"},
	{"routing_versions", "Control plane", "Versioned routing configuration per alias: every console or API save of a model records an immutable version (the last 50 per alias), listed in the model editor and rolled back in one click as a new audited save; requires admin_model_editor and PostgreSQL"},
	{"admission_fairness", "Resilience", "Per-destination tenant fairness: a target admission policy with fairness (by team or organization, optional weights 1..100) admits the waiters of a saturated queue by weighted round robin across tenants, first in first out within one, and a full queue refuses the newest waiter of the tenant furthest over its share to admit a tenant under its share; per-tenant counters in routing status; requires destination_limits"},
	{"adaptive_routing_native", "Resilience", "Adaptive routing also orders the native Anthropic Messages, OpenAI Responses and Gemini generateContent routes of an alias with an adaptive_routing policy, with the same snapshot, cooldown, single recovery trial and destination ceilings; stateful calls keep their single target; requires adaptive_routing"},
	{"adaptive_routing", "Resilience", "Process-local adaptive target order from passive provider and key health: bounded failure history, cooldown after consecutive failures, credential pool availability, in-flight load and header latency, with a bounded decision history; no probing"},
	{"inference_retries", "Resilience", "Explicit bounded retries for selected stateless inference"},
	{"request_parameter_policy", "Resilience", "Per-target request_defaults, request_overrides, max_output_tokens and drop_parameters, and per-alias unsupported_parameters: refuse or drop, applied to every attempt before translation"},
	{"jwt_inference", "Security", "Inference JWT access tokens bound to existing managed identities"},
	{"oidc_backchannel_logout", "Security", "Revoke federated console sessions from signed IdP logout tokens"},
	{"oidc_epoch_guard", "Security", "Keep the legacy OIDC admin.oidc.session_epoch monotonic: startup records each new epoch in PostgreSQL and refuses an earlier one or a removed one, which would make retired session cookies valid again; requires oidc_login and PostgreSQL; boot"},
	{"stream_timeouts", "Resilience", "Independent stream clocks; new requests snapshot first-byte, idle, maximum duration and client-write limits"},
	{"request_timeout_header", "Resilience", "Allow X-Gateway-Timeout-Ms to lower request deadlines"},
	{"attempt_timeouts", "Resilience", "Per-alias attempt_timeout: how long each provider attempt may take to start answering before the next target is tried, inside the operation's total deadline"},
	{"boot_settings_management", "Operations", "Versioned safe HTTP settings saved for the next process restart"},
	{"log_destination_management", "Observability", "Versioned metadata delivery policy from operator-approved destination templates"},
	{"realtime_management", "Inference", "Versioned, audited policy changes for new Realtime sessions"},
	{"logging_management", "Observability", "Versioned, audited runtime minimum severity for the owned JSON and OTLP logger"},
	{"stream_timeout_management", "Resilience", "Versioned, audited override of network stream clocks for new requests"},
	{"resilience_management", "Resilience", "Versioned circuit breaker policy management"},
	{"distributed_exact_cache", "Infrastructure", "Shared exact response cache with an explicitly configured backend"},
	{"cache_backend_management", "Infrastructure", "Configure the response cache backend (memory, Redis or Memcached) from the API and console with live validation"},
	{"exact_cache", "Resilience", "Explicit private exact cache for bounded embeddings and moderations"},
	{"semantic_cache", "Resilience", "Per-alias chat answer cache: exact, or by meaning of the last user message through an embeddings alias; scoped to the key or team, shared through PostgreSQL, or through the Redis cache backend with distributed_semantic_cache"},
	{"exact_chat_cache", "Resilience", "Exact chat answer cache rules on the chat answer cache (semantic_cache): the key begins with the organization and team and covers the whole normalized request (every parameter and message, key order and whitespace normalized); a client may ask a shorter lifetime (X-Gateway-Cache-TTL or cache.ttl), capped by the alias ttl; a hit is valued as known at zero provider cost and logged"},
	{"cache_only_requests", "Resilience", "Cache-only requests on the chat answer cache (semantic_cache): Cache-Control: only-if-cached on a request, or cache_only on a key (keys[].cache_only, managed keys), answers from the cache or with 504 cache_miss_only_if_cached and never calls a provider; without the flag the directive and the key setting are ignored"},
	{"cache_groups", "Resilience", "Cache groups on the chat answer cache (semantic_cache): X-Gateway-Cache-Group on a request (or the body field cache.group), or cache_group on a key (keys[].cache_group, managed keys), stores and replays answers in a separate group inside the organization and team; a group never reads the default space or another group, and DELETE /api/v1/admin/semantic-cache?team=&group= purges one; without the flag the header, the body field and the key setting are ignored"},
	{"cache_hit_savings", "Resilience", "Savings of a chat answer cache hit (semantic_cache): an answer is stored with the tokens, the valued provider cost and the latency of the call that produced it, and a hit records them in its usage event as what it saved (saved cost with its price date and source, saved latency), apart from spend; the usage query sums them by alias, team, key and organization, and gateway_semantic_cache_saved_* count them; an answer stored without that record saves an unknown amount, never an estimate; without the flag nothing is kept or recorded"},
	{"chat_cache_cross_tenant", "Security", "Lets a chat answer cache policy share answers past the team (semantic_cache.share: organization or all); without it share is ignored and every key begins with the organization and team; requires exact_chat_cache"},
	{"distributed_semantic_cache", "Infrastructure", "Keep the chat answer cache in the configured Redis cache backend instead of PostgreSQL, shared by every replica on the same namespace"},
	{"mcp_execution", "MCP", "Execute explicitly authorized tools over pinned Streamable HTTP trust"},
	{"mcp_ingress", "MCP", "Standards-based MCP ingress: POST /v1/mcp/servers/{id}/mcp speaks MCP 2025-11-25 over Streamable HTTP (initialize, tools/list, tools/call, ping, cancellation) with sessions owned by the creating key in PostgreSQL; tools only, every call through the same grants as the REST facade; requires mcp_execution and mcp_registry"},
	{"mcp_progress_relay", "MCP", "MCP progress relay: a tools/call on the MCP ingress or composition that carries _meta.progressToken and accepts text/event-stream gets the upstream server's notifications/progress for that call under the caller's own token, ahead of the result, in a stream; the server sees only a token of the gateway's own; requires mcp_ingress"},
	{"mcp_composition", "MCP", "One MCP ingress endpoint (/v1/mcp) over the servers listed in mcp_execution.composition: tools namespaced server__tool, each call under that server's own grants; a server the key cannot use, fails or times out is left out of the listing; requires mcp_ingress"},
	{"management_mcp", "MCP", "Management MCP: the gateway serves read tools over its admin API (models, providers, flags, keys without secrets, teams, usage, request logs, MCP servers, guardrails, provider health) on the MCP ingress as server m7gtw, only to keys bound to a console user and each only where that user's role passes the admin route it wraps; with management_mcp.writes: propose, proposal tools store a key, team, budget or membership change the user confirms in the console; bounded by the management_mcp block; requires mcp_ingress, console_users and identity_ownership"},
	{"artifacts", "MCP", "Artifacts: agents publish HTML or Markdown pages through five tools of the gateway's own MCP server (artifact_publish, artifact_list, artifact_find, artifact_share, artifact_delete), only with keys bound to a console user that hold mcp:artifacts; the gateway stores each page in the database or a private object store and serves it in a sandboxed viewer behind the console sign-in, shared privately, with invited users, the team or the organization, or by a public link only with artifacts.public_links; bounded by the artifacts block; requires mcp_ingress, console_users and identity_ownership"},
	{"mcp_apps", "MCP", "MCP Apps on the MCP ingress and composition: the gateway negotiates the io.modelcontextprotocol/ui extension, keeps each tool's _meta.ui, and serves resources/list and resources/read for the ui:// HTML resources the calling key's tools name, namespaced ui://server/... on the composed endpoint, under the content policy in mcp_execution.apps (size, MIME type, declared domains, permissions); requires mcp_ingress"},
	{"mcp_submissions", "MCP", "Team administrators propose remote MCP servers for a team they administer; proposals enter the review queue as pending_review, only a global reviewer tests and approves them, and approvals can grant only the submitting team; requires mcp_connect"},
	{"mcp_session_management", "MCP", "List and terminate MCP ingress sessions: global roles for every team, team roles for their own teams; termination is audited and takes effect on the next message on every replica; requires mcp_ingress"},
	{"mcp_credential_reuse", "MCP", "Use a user's consented per-user OAuth grant of one MCP server for another that declares reuse_from it, with the same pre-registered client, audience and issuer and a subset of its scopes; each user consents per server pair and can revoke one binding; requires mcp_user_oauth"},
	{"extensions", "Security", "Sandboxed WebAssembly extension runtime: signed plugin modules (Ed25519, trusted keys in the extensions block) run in process on wazero with WASI preview 1 and no file system, environment, sockets or real clock, a fresh instance per call, per-call memory/time/output limits and per-team concurrency; versions with rollback, an inventory that never executes code, hot install and an audit row per execution"},
	{"extension_guardrails", "Guardrails", "Guardrail hook for extension plugins: a guardrail with provider type extension runs an approved plugin on the request (allow, deny or redact) and answer (allow or deny) texts; needs extensions and guardrails"},
	{"extension_submissions", "Security", "Team administrators submit plugin versions for review; only a global administrator approves them with a trusted signature, and an approved submission runs only for the submitting team; needs extensions"},
	{"extension_javascript", "Security", "JavaScript runtime for the extension sandbox: QuickJS compiled to WebAssembly, pinned by digest, on the same wazero engine and sandbox rules; runs MCP code mode and signed JavaScript guardrail plugins (with extension_guardrails); needs extensions"},
	{"mcp_code_mode", "MCP", "Code mode for MCP tools: bounded discover, schema and execute operations; a short JavaScript program loops over authorized tools in the sandbox, each step re-checked live, with step, time, output and concurrency quotas, cancellation and an audit record per run; needs extension_javascript and mcp_execution"},
	{"mcp_token_exchange", "MCP", "Workload identity for MCP servers declared auth: token_exchange: an allowed workload key presents the end user's token, the gateway verifies it was issued for the gateway and exchanges it (RFC 8693) for a token of the server's audience with explicit scopes, verified before use; requires mcp_execution"},
	{"mcp_client_credentials", "MCP", "Machine identity for MCP servers declared auth: client_credentials: the gateway mints one bearer with the OAuth 2.0 client credentials grant (client_secret_basic or client_secret_post), caches it until shortly before it expires and backs off after the authorization server refuses the client; requires mcp_execution"},
	{"mcp_aws_sigv4", "MCP", "AWS SigV4 for MCP servers declared auth: aws_sigv4: the gateway signs every request to the server with its own AWS identity from the configured credential source, for IAM-protected servers such as Amazon Bedrock AgentCore Gateway; requires mcp_execution"},
	{"mcp_discovery_history", "MCP", "Versioned discovery history of console-managed MCP servers: snapshot provenance, a diff between any two snapshots and immutable grant revisions; a re-approval must name the approved snapshot the reviewer compared against; requires mcp_connect"},
	{"mcp_execution_audit", "MCP", "Durable MCP execution trail: one PostgreSQL record per authorized tool listing and call with IDs, outcome and sizes, never arguments, results or credentials; a call is refused unsent when its record cannot be written; optional Idempotency-Key refuses a second send; requires mcp_execution"},
	{"asset_discovery", "Developer", "GET /v1/assets: one private, key-authenticated listing of the aliases, MCP servers, OpenAPI sources, tools and product skills the key may use, filtered by each registry's own rules before search, counts and pagination; discovery grants nothing"},
	{"mcp_openapi_tools", "MCP", "Import a bounded OpenAPI 3.0/3.1 document as draft API-operation tools with explicit method/path/parameter mapping; callable only after per-tool, per-team review pinned to the mapping hash; requires mcp_connect"},
	{"mcp_tool_search", "MCP", "Search the MCP tools the calling key may run, lexically or through an embeddings alias charged to that key; authorization is applied before ranking and embedding; requires mcp_execution and mcp_registry"},
	{"mcp_argument_conditions", "MCP", "Typed argument conditions on MCP tool grants: a grant restricts named top-level arguments of a call to a bounded list of exact strings or to a numeric ceiling, with no expression; a call outside them answers 403 mcp_argument_denied before anything is sent; conditions already stored stay enforced when the flag is off; requires mcp_execution"},
	{"mcp_tool_scan", "MCP", "Review-time scan of MCP tool listings: when a listing is recorded (a console test, a health check, an imported API document) each tool's name and whole description are read for injection phrasing, instructions hidden from the user, tool redirection, invisible characters, credential paths and secrets; findings are detector names shown in the review screen and decide nothing; a tool call scans nothing unless it records a schema drift; requires mcp_execution"},
	{"guardrails", "Security", "Mask or block PII, secrets and operator RE2 patterns in Chat, Messages and Responses request text before it reaches a provider"},
	{"guardrail_streaming", "Security", "Output guardrails inspect streamed Chat Completions, Messages and Responses answers in bounded windows before release (guardrail_streaming block); a finding, a failed required check or a buffer limit ends the stream with an error event"},
	{"image_input_translation", "Inference", "Image parts translated per target: data URLs become the provider's native bytes (as before), and references the provider fetches itself pass through (an https URL to Anthropic; gs:// to Gemini and Vertex and s3:// to Bedrock only under image_inputs.reference_prefixes; Gemini Files API URIs refused); a remote URL a target cannot take is refused with 400 image_url_requires_download, never dropped"},
	{"image_url_download", "Inference", "Server-side download of https image URLs for targets that need bytes (Gemini, Vertex, Bedrock), with SSRF hardening: https only, each resolved address checked and pinned for the connection, private, loopback, link-local and metadata ranges refused, every redirect checked again, a byte cap, an image content type and a timeout (image_inputs.download); requires image_input_translation"},
	{"guardrail_tool_calls", "Security", "Local guardrails read tool-call arguments: on every answer, a block blocks and a mask rewrites the arguments' JSON string values in place (holding the answer when it cannot); a finding in a streamed tool call ends the stream; the assistant's tool calls in the request history are read per guardrail (tool_calls, by default by block guardrails only); upstream error bodies pass the local output guardrails; no effect without guardrails"},
	{"guardrail_stream_responses_mask", "Security", "Masking guardrails rewrite a native OpenAI Responses stream event by event (deltas, then the done events and the terminal response carry the masked text) instead of ending it; sequence numbers and the event order are unchanged; requires guardrail_streaming"},
	{ConcurrentChecksFlag, "Security", "Provider guardrails of one stage that only block check the text at the same time, after the local guardrails masked it: the stage waits for its slowest check instead of the sum; the first block or required check that fails answers the request and cancels the checks still running, which are recorded as incomplete; a check that rewrites the text (a Presidio mask, a generic API that applies redactions) keeps its place and runs alone; monitors are unchanged; requires guardrails"},
	{PresidioMaskFlag, "Security", "Presidio guardrails mask: a guardrails[].provider.type presidio guardrail with mode mask puts [REDACTED:<ENTITY>] in place of each finding, by the character offsets the analyzer answers, in the request text, in a JSON answer and in a streamed answer window by window; a finding where no rewrite is possible withholds the answer or ends the stream; requires guardrails"},
	{ReversibleMaskFlag, "Security", "Reversible masking: a mask guardrail with reversible true writes a numbered placeholder ([EMAIL_1], [PERSON_2]) in place of each finding of a Chat Completions, Messages or Responses request, the same value always under the same placeholder, and the gateway puts the value back in the answer the client receives, streamed or not, in its visible text and its tool-call arguments; the values are kept in memory for that one request and are never stored, logged, traced or captured; a placeholder the model changed or invented, or one split where the stream cannot be rejoined, stays as it is; requires guardrails and guardrail_tool_calls"},
	{"system_prompt_leak_check", "Security", "The system_prompt_leak detector of output guardrails: an answer that recites the request's system prompt (the enforced one or the client's), exactly or near-verbatim (8 consecutive words, case and punctuation aside), is blocked, masked or logged by the guardrail's mode; requires guardrails"},
	{"generic_secret_detector", "Security", "The opt-in generic_secret detector of guardrails: a random-looking value (8 characters or more, two kinds of character, at least 3.0 bits of entropy per character) assigned to a name such as password, secret, token or api_key is masked, blocked or logged by the guardrail's mode; placeholders, environment variable names and references in code are skipped; a heuristic with false positives that only a guardrail listing it runs; requires guardrails"},
	{"guardrail_management", "Control plane", "Create, simulate, edit and disable guardrails from the API and console"},
	{"alert_digests", "Observability", "Additive durable periodic alert summaries"},
	{"alert_signing_rotation", "Observability", "Rotate a webhook signing secret with an overlap: deliveries carry a v1 signature with the new and with the previous secret until the overlap ends; requires alert_channels"},
	{"alert_webhook_headers", "Observability", "Custom webhook headers: a webhook alert channel sends up to 10 headers of its own, each with a plain value or the name of an environment variable that holds a secret one (value_env), which the API and console show by name and never read back; the gateway's own headers cannot be replaced; requires alert_channels"},
	{"event_webhooks", "Observability", "Deliver signed gateway events to operator-managed webhooks"},
	{"alert_channels", "Observability", "Deliver durable alerts to webhook, Slack or Microsoft Teams channels through a retrying outbox"},
	{"operational_alerts", "Observability", "Record operational alert events (open circuit, provider error rate, slow provider, database down, usage write, secret manager and telemetry export failures) on state transitions for subscribed alert channels; requires alert_channels"},
	{"alert_channel_management", "Control plane", "Create, test, edit and disable alert channels from the API and console"},
	{"alert_rules", "Observability", "Alert rules and the Alerts screen: rules an operator configures over the request log and the stored spans, matched as traffic arrives or by scheduled scans (cron) on one replica at a time, with severity, cooldown, deduplication and channels; open, acknowledged and resolved alerts with links to what matched; a 24-hour backtest; built-in rules for daily spikes in spend, traffic, latency and error rate and for traffic to deprecated models; alerts are also OTLP logs and metrics; delivery needs alert_channels"},
	{"console_branding", "Console", "Apply product name, accent color, logo and support link to the console"},
	{"branding_management", "Control plane", "Edit console branding from the API and console with versioned overrides"},
	{"mcp_team_credentials", "MCP", "Per-team MCP upstream credentials (BYOK), encrypted, used instead of the boot credential for that team's keys"},
	{"mcp_health_checks", "MCP", "Run explicit reachability and tool discovery checks against trusted MCP servers from the API and console"},
	{"usage_revaluation", "Observability", "Preview and recalculate historical usage estimates with proven usage and missing prices; requires usage_valuation and valuation:revalue"},
	{"usage_valuation", "Observability", "Estimated text-token cost with immutable rate snapshots and explicit persisted coverage"},
	{"budget_charge_reports", "Observability", "Show the budget charge (settled at the approved rate, or reconciled to the invoice) beside the valuation estimate in cost estimates, attribution groups, the customer portal and the ClickHouse copy, with a per-window consistency check that names the cause of each difference; requires usage_valuation and budget_limits"},
	{"attempt_charge_lines", "Observability", "One charge line per provider send of a retried or fallen-back request, each with its target, outcome and valuation; the request is valued as the sum of its lines instead of unknown as a whole; requires usage_valuation"},
	{"analytics_export", "Observability", "Export the authorized bounded analytics summary as CSV"},
	{"playground", "Developer", "Console Playground with team-scoped session inference and optional specific-key testing"},
	{"playground_streaming", "Developer", "Explicit bounded text Chat Completions streaming in the playground"},
	{"key_rotation", "Security", "Rotate managed credentials with bounded overlap and audit history"},
	{"stream_usage", "Observability", "Extract explicitly reported usage from bounded native SSE parsers"},
	{"stream_settle_on_disconnect", "Observability", "Operator control: when the client of a measured stream disconnects, keep reading the provider's answer to its end, without writing to the client, so the usage is measured and the reservation settles instead of staying unknown; bounded by the stream clocks and the reservation's size. The provider generates and bills the whole answer. Requires stream_usage"},
	{"stream_settle_overrides", "Observability", "Operator control: per key (keys[].stream_settle_on_disconnect, managed keys) and per model alias (models[].stream_settle_on_disconnect) override of stream_settle_on_disconnect: on, off or inherit; the key wins over the alias, the alias over the global flag, and on does not need the global flag. Requires stream_usage"},
	{"auto_routing", "Resilience", "Auto routing: semantic matching or complexity tiers, with optional caller-authorized classifier and bounded stall escalation"},
	{"auto_route_session_hold", "Resilience", "Session hold on semantic and complexity auto routes: auto_route.session keeps a session on the highest tier its requests reached (hold_highest) or on the first tier or route decided for it (pin_first), so it never routes down while the hold lives; holds are keyed digests in the routing state; requires auto_routing"},
	{"auto_route_tuning", "Resilience", "Tuning suggestions for a semantic or complexity auto route from the logged prompts a reader's content permissions cover: near-miss prompts proposed as route examples and keyword rules proposed from the classifier's recorded answers, with an impact replay that re-decides the same sample under a draft, makes no provider call and prices the moved requests at the route price cache; nothing is applied until the model is saved; requires auto_routing and content_capture"},
	{"request_attribute_routing", "Resilience", "Typed request conditions on target eligibility (targets[].when.request): whether the request declares tools, carries image input or streams, and its output limit above or up to a number, with no expression; read on Chat Completions, Messages and Responses, never matched elsewhere; requires conditional_routing"},
	{"tool_aware_routing", "Resilience", "Auto routing strategy trajectory: an agent's tool results (names, shell commands, result text, error flags) move its session one tier up or down across auto_route.tiers, with holds kept per key in the routing state; decided locally, with an optional judge for undecided turns; requires auto_routing"},
	{"ocr", "Inference", "Document OCR at /v1/ocr (Mistral OCR shape) through models with the ocr capability; documents by https or data URL"},
	{"emergency_stop", "Resilience", "Emergency stop engagement. Existing stops remain visible and releasable when disabled"},
	{"model_test", "Catalog", "Explicit minimal provider test from the alias catalog; spends provider credit"},
	{"provider_presets", "Catalog", "Provider form presets and integrations directory; YAML preset references remain valid"},
	{"wildcard_aliases", "Catalog", "Runtime wildcard alias resolution; declarations remain valid when disabled"},
	{"model_aliases", "Catalog", "Resolve models[].alias_of entries: another client name for a canonical model, with its targets, policies and access; declarations stay validated when disabled"},
	{"codex_model_catalog", "Catalog", "Answer GET /v1/models with the Codex CLI's own catalog shape when the request carries its client_version, so its model picker lists the Responses aliases the key may call"},
	{"docs_site", "Developer", "Documentation site, Swagger and llms.txt, retaining existing UI requirement"},
	{"realtime", "Inference", "OpenAI Realtime over WebSocket at /v1/realtime: the key and alias are checked before the upgrade, then frames pass through to the target with the provider credential"},
	{"a2a_agents", "Agents", "A2A agent gateway: /a2a/{id} JSON-RPC (message/send, message/stream, tasks) and agent cards rewritten to the gateway, per-team access, agent credentials kept server side"},
	{"ag_ui_agents", "Agents", "AG-UI agent gateway: /ag-ui/{id} takes a RunAgentInput and relays the agent's event stream, with per-team access, threads kept with the team that started them and agent credentials kept server side"},
	{"model_follows", "Catalog", "Resolve models[].follows moving aliases to the newest declared version of a model family on one provider, recording the resolved model on usage and reporting every change; requires model_aliases"},
	{"model_info", "Catalog", "GET /v1/model/info: mode, capabilities, context and advisory prices of each alias the key may call, without providers or URLs"},
	{"semantic_fallbacks", "Resilience", "Retry once on context_window_fallback or content_policy_fallback when the provider refuses a chat request for context length or content policy"},
	{"context_window_check", "Resilience", "Skip a target with targets[].max_input_tokens, before any provider call, when the request's input estimate clearly exceeds it; then the next target, context_window_fallback or 400 context_length_exceeded"},
	{"key_policies", "Security", "Prospective managed key governance"},
	{"key_metadata_tags", "Security", "Static managed key metadata tags"},
	{"scheduled_key_rotation", "Security", "Pre-issued confirmed scheduled credential activation"},
	{"key_expiry_warnings", "Security", "Explicit credential expiry notifications"},
	{"active_health_checks", "Resilience", "Read-only shared target health observations"},
	{"health_based_routing", "Resilience", "Route using fresh target health"},
	{"shared_circuit_breaker", "Resilience", "PostgreSQL shared passive circuit admission"},
	{"provider_passthrough", "Inference", "Operator-pinned opaque provider actions"},
	{"provider_passthrough_usage", "Inference", "Optional native passthrough token measurement"},
	{"provider_network", "Infrastructure", "Provider-local trust, mTLS and explicit proxy policy"},
	{"proxy_pools", "Infrastructure", "Named outbound proxy pools a provider network profile can require: ordered failover or round robin over healthy members, bounded in-flight requests and connections, passive member health, and refusal (never direct egress) when no member can connect"},
	{"system_prompt", "Developer", "Enforce a published team-owned static system prompt on Chat aliases"},
	{"conditional_routing", "Resilience", "Typed target eligibility from authenticated identity and admitted usage tags"},
	{"tag_routing", "Resilience", "Targets with tags serve only requests whose usage tags (header and team defaults) carry them; untagged targets are the general pool"},
	{"routing_strategies", "Resilience", "Per-alias routing_strategy: cost (cheapest resolved price first) or least_busy (fewest in-flight requests first); stateful calls keep the declared order"},
	{"weighted_routing", "Resilience", "Process-local weighted routing for stateless inference aliases"},
	{"destination_limits", "Resilience", "Bounded concurrency and cancellation-aware admission per destination"},
	{"price_book_management", "Catalog", "Versioned manual price book management and revision history"},
	{"gitops_source_of_truth", "Control plane", "GitOps source of truth: with gitops.source_of_truth file, objects declared in the YAML (models, providers, MCP servers, rate policies, access groups, guardrails, guardrail policies, agents, alert channels, flags and the price book) are read-only in the console and the API and their console overrides are ignored on reload; a dry-run plan shows the diff, and pruning database-only rows is the separate gitops.prune opt-in; boot"},
	{"fx_display", "Limits", "Display currency: daily ECB reference rates fetched by a background job and stored with their date and source; the console and the valuation and analytics query responses convert USD amounts to a user, organization or gateway display currency, always labelled with the rate date, and fall back to USD with a notice when the rate is missing or stale; a budget entered in another currency is converted once when set and stored in USD with the rate used. The ledger and enforcement stay in USD; requires PostgreSQL"},
	{"catalog_review", "Catalog", "Review imported catalog changes and archive approved prices and wildcard model decisions with effective dates. Requires automatic_price_catalog and PostgreSQL"},
	{"ui", "Console", "Native management console"},
	{"console_compression", "Console", "Send the console page Brotli- or gzip-encoded by Accept-Encoding, compressed once per process (4.0 MB as built, about 0.83 MB with Brotli); acts only with ui on"},
	{"console_revalidation", "Console", "Let a browser keep the console page and revalidate it (Cache-Control no-cache with an ETag of the build) so a repeat visit gets 304 instead of the whole page; acts only with ui on"},
	{"admin_viewer", "Security", "Global read-only console viewer session"},
	{"console_users", "Security", "Named, revocable console users"},
	{"prompt_scoped_write", "Security", "Explicit owner-team draft authoring and destructive prompt actions"},
	{"prompt_scoped_publish", "Security", "Explicit owner-team publication of existing prompt revisions"},
	{"prompt_delegation_management", "Security", "Manage the explicit prompt team delegation policy"},
	{"custom_roles_management", "Security", "Manage restrictive custom role definitions and assignments"},
	{"custom_roles", "Security", "Restrictive named console roles and explicit scoped key actions"},
	{"granular_rbac", "Security", "Operator and team member console roles with explicit action permissions"},
	{"oidc_group_policy", "Security", "Additional OIDC sign-in restriction by verified group claim; no role grants"},
	{"saml_login", "Security", "Explicit SAML SP-initiated login to existing local users"},
	{"federated_jit", "Security", "Create a pending local user, user role and no teams, on the first federated login of an allowlisted identity"},
	{"saml_management", "Security", "Versioned SAML trust and policy management"},
	{"saml_encrypted_assertions", "Security", "Accept a SAML EncryptedAssertion (AES-GCM or AES-CBC content, RSA-OAEP key transport; RSA 1.5 and unknown algorithms refused) decrypted with the service provider key from admin.saml_service_provider, current then previous; the response signature is verified before decryption and the decrypted assertion must be signed, as for plain assertions; requires saml_login"},
	{"saml_single_logout", "Security", "SP-initiated SAML Single Logout: console sign-out ends the local session first, then sends a signed LogoutRequest to idp_slo_url and validates the signed LogoutResponse (InResponseTo, destination, issuer) at slo_url; an IdP failure never keeps the local session; requires saml_login"},
	{"google_oidc_login", "Security", "Admit Google login through named OIDC profiles; legacy OIDC is unchanged"},
	{"microsoft_oidc_login", "Security", "Admit concrete-tenant Microsoft login through named OIDC profiles; legacy OIDC is unchanged"},
	{"federated_mfa", "Security", "Require explicit signed assurance for configured federated console providers"},
	{"local_mfa", "Security", "Native console MFA after the first factor; an enrolled or required identity never falls back to one factor"},
	{"local_totp", "Security", "Authenticator-app TOTP enrollment and verification (requires local_mfa and the provider encryption key)"},
	{"local_webauthn", "Security", "Passkey (WebAuthn) second factor for a known console identity (requires local_mfa and admin.local_mfa.webauthn trust)"},
	{"local_mfa_recovery", "Security", "One-time console MFA recovery codes (requires local_mfa)"},
	{"oidc_providers", "Security", "Named OIDC providers with isolated trusted identity bindings"},
	{"oidc_provider_management", "Security", "Manage boot-admitted named OIDC policies"},
	{"oidc_login", "Security", "Federated OIDC login bound to existing named console users"},
	{"request_guardrails", "Security", "A key adds guardrails to one Chat Completions, Messages or Responses request with the X-Gateway-Add-Guardrails header, limited to guardrails whose selectable_teams admit the key's team and that apply to the alias; a request can only add checks, never remove one"},
	{"guardrail_policies", "Security", "Group guardrails into policies attached to teams, keys or models, with inheritance, removal, templates and a simulator; a guardrail with default_on false runs only where a policy adds it"},
	{"guardrail_compliance", "Developer", "Playground Compliance tab: run prompts with an expected outcome through the configured guardrails, including provider guardrails, and count false positives and negatives"},
	{"playground_media", "Developer", "Playground types for image generation, text to speech, transcription, embeddings, video, rerank and moderation, each gated by its route flag"},
	{"playground_images", "Developer", "Attach one PNG, JPEG or WebP image (up to 512 KiB) per playground session as OpenAI image content"},
	{"playground_decisions", "Developer", "Playground Decisions tab: typed yes/no, choice and score questions to aliases with a decision capability (System One, Gemini Decisions, OpenAI Decisions) through their own routes, with probabilities, confidence, latency, request ID and cost"},
	{"playground_parameters", "Developer", "Playground Chat and Compare request parameters beyond temperature: top-p, stop sequences, seed, reasoning effort and response format (JSON object or JSON schema), sent only when set"},
	{"playground_message_cost", "Developer", "Playground cost per message from the gateway valuation: the X-Gateway-Cost-USD response header (server.response_headers.cost), else the valuation record of that request ID for roles with analytics:read; unknown with its reason, never estimated"},
	{"playground_tools", "Developer", "Playground Chat tools: user-defined function tools with a JSON schema and manual tool results, tools of the MCP servers the inference key may use and code mode, each run only on an explicit click through the gateway's MCP routes"},
	{"playground_stream_content", "Developer", "Playground stream content: tool calls and audio in Chat streams, answers spoken as audio (modalities text and audio, streamed as PCM16 or whole as WAV) and JSON answers shown with a check against the requested JSON object or schema"},
	{"playground_dialects", "Developer", "Playground Chat in the Responses (/v1/responses) and Messages (/v1/messages) dialects next to Chat Completions, for aliases with that capability and its route flag on, streamed or not, with tools, and Get code for each"},
	{"playground_prompts", "Developer", "Playground prompts: pick a prompt and revision the console role may read, fill its variables, render the published revision with the inference key (POST /v1/prompts/{id}/render) into the Chat, and Get code that renders that pinned revision before the call"},
	{"playground_request_options", "Developer", "Playground request options: add the guardrails the session's teams may select (request_guardrails), usage tags from the allowed list (usage_tags) and context retrieved from a vector store the inference key may search, to one Chat request"},
	{"playground_compare_turns", "Developer", "Playground multi-turn Compare: each column keeps its own conversation, so a follow-up goes to every model with that model's own earlier answers"},
	{"playground_agent_builder", "Developer", "Playground Agent builder: publish a system prompt, bind it to a Chat alias, test it and create a scoped key"},
	{"playground_save_session", "Developer", "Playground save session: the system prompt and text turns become a new draft revision of a prompt (or a new prompt) for roles that write prompts, or an item of an eval dataset for roles that manage evals, with the console session"},
	{"playground_realtime", "Developer", "Playground Realtime tab: a short-lived token minted with the inference key opens the gateway's realtime WebSocket for one alias; text or push-to-talk voice turns, text or spoken answers, usage per response"},
	{"playground_decision_media", "Developer", "Playground Decisions parity with the decision routes: images in OpenAI Decisions (input_image), audio, video and PDF blocks in Gemini Decisions, up to 16 files per request, and System One box questions (TypeSafe) with the returned box drawn on the image"},
	{"playground_cost_details", "Developer", "Playground cost details: next to each answer's cost, the charge line of every provider send of a retried or fallen-back request (attempt_charge_lines), read from the request's own record"},
	{"cost_optimization", "Finance", "Usage panel with what the gateway cache, provider prompt caching and the auto-router saved across all keys, by day, and the keys that saved most (needs usage_analytics)"},
	{"cost_adjustments", "Finance", "Apply provider discounts and margins (percentage or fixed fee per request) to valued usage; captured in each event's rate snapshot (cost_adjustments block, needs usage_valuation)"},
	{"durable_queues", "Infrastructure", "Generic durable PostgreSQL queues with bounded admission, idempotent committed enqueue, leased delivery with heartbeat, bounded exponential retry with jitter and dead letters an operator inspects, reprocesses and purges; log-destination batches that exhaust their in-memory retries are queued instead of dropped (durable_queues block)"},
	{"log_destinations", "Observability", "Deliver a metadata record of every request (never prompt or answer) to S3, GCS, Azure Blob, Langfuse, Datadog or an HTTP endpoint, in batches (log_destinations block)"},
	{"secret_manager", "Security", "Read a credential whose environment variable and <NAME>_FILE are empty from HashiCorp Vault (KV v2), CyberArk Conjur, AWS Secrets Manager, Google Secret Manager or Azure Key Vault, by name, refreshed in the background (secret_manager block)"},
	{"secret_files", "Security", "Read any credential environment variable from the file named by <NAME>_FILE when it is empty (Kubernetes/Docker secrets, Vault Agent, CSI); re-read every 10 seconds"},
	{"scim", "Security", "SCIM 2.0 provisioning of console users by the identity provider (never grants roles or teams)"},
	{"scim_groups", "Security", "SCIM 2.0 groups from the identity provider; a group grants member access to a team only after an administrator binds it in the console; requires scim and team_management"},
	{"oidc_rp_logout", "Security", "End the identity provider session too when a federated console user signs out (RP-initiated logout)"},
	{"team_scoped_console", "Security", "Read-only console users limited to active team memberships"},
	{"team_admin_console", "Security", "Team administrators manage keys only inside active memberships"},
	{"team_policy_enforcement", "Security", "Enforce team model and route ceilings on every key request"},
	{"team_policy_management", "Security", "Manage team model and route ceilings in the console"},
	{"boot_settings_view", "Control plane", "Read-only captured startup settings and provenance; visibility only, requires ui"},
	{"feature_management", "Control plane", "Versioned runtime feature flag overrides"},
	{"usage_analytics", "Observability", "Persisted usage and aggregate analytics"},
	{"mcp_catalog", "Catalog", "Browse the official MCP Registry live to find servers to connect"},
	{"ask_ai", "Observability", "Ask questions in plain language about the gateway's usage, answered from the console's own read endpoints"},
	{"ask_ai_actions", "Observability", "Let m7 ai propose key, team, budget and membership changes that run only after the user confirms them; requires ask_ai"},
	{"analytics_comparison", "Observability", "Compare usage with the preceding equal-length period"},
	{"analytics_status_breakdown", "Observability", "Break down inference requests by HTTP status"},
	{"request_logs", "Observability", "Filterable request log explorer"},
	{"request_log_columns", "Observability", "Selectable request log columns and server-side ordering"},
	{"request_log_status_code", "Observability", "Filter request history by exact HTTP status"},
	{"request_log_export", "Observability", "Download bounded filtered request metadata as CSV"},
	{"audit_explorer", "Governance", "Search committed administrative audit events"},
	{"audit_export", "Governance", "Download bounded filtered administrative audit as CSV"},
	{"admin_model_editor", "Control plane", "Versioned model routing editor"},
	{"model_registry_general_benchmarks", "Catalog", "Public original general ECI leaderboard"},
	{"model_registry_lifecycle", "Catalog", "Public published model lifecycle and replacements"},
	{"model_registry_history", "Catalog", "Public original source model change history"},
	{"model_registry_rss", "Catalog", "Public original source change RSS subscription"},
	{"model_registry_coding_benchmarks", "Catalog", "Public attributed coding benchmark runs"},
	{"model_registry_value_benchmarks", "Catalog", "Public source-reported same-run benchmark value"},
	{"model_registry_cost_comparison", "Catalog", "Public same-workload exact advisory cost comparison"},
	{"model_registry_compare", "Catalog", "Public selected-model comparison with optional attributed general ECI"},
	{"model_registry_providers", "Catalog", "Public source-attributed provider research and comparable offer statistics"},
	{"model_registry_filters", "Catalog", "Advanced same-offer public registry filters and exact attributed columns"},
	{"model_registry", "Catalog", "Public external-model research registry"},
	{"model_registry_management", "Catalog", "Manage public registry source and cache settings"},
	{"model_rankings", "Catalog", "Attributed general-capability rankings from Epoch AI"},
	{"model_rankings_management", "Catalog", "Manage rankings fetch and cache settings"},
	{"advisory_cost_calculator", "Catalog", "Calculate exact advisory base-rate costs without billing or inference"},
	{"public_model_hub", "Catalog", "Publish explicitly selected safe alias metadata at the public model hub"},
	{"public_hub_mcp_servers", "Catalog", "List operator-published MCP registry servers on the public hub (names, descriptions and gateway paths only)"},
	{"public_hub_agents", "Catalog", "List operator-published A2A agents on the public hub (names, descriptions and gateway paths only)"},
	{"public_hub_skills", "Catalog", "List operator-published skills on the public hub, only from a published registry revision"},
	{"chat_completions", "Inference", "Chat Completions passthrough"},
	{"stream_admission", "Limits", "Boot: bounded detached relay room releases inference slots while retaining input body and translator reservations"},
	{"preserve_chat_body", "Inference", "Opt-in original Chat Completions request bytes when the model and body are unchanged; extra validation CPU can reduce encoding allocations"},
	{"embeddings", "Inference", "Embedding inference passthrough"},
	{"image_generation", "Inference", "Image generation passthrough"},
	{"audio_speech", "Inference", "Speech generation passthrough"},
	{"speech_buffer", "Inference", "Speech buffer mode: models[].speech.delivery buffer delivers only whole clips, with their length, and answers an error for a clip the provider cut"},
	{"speech_voices", "Inference", "Voice discovery: GET /v1/audio/voices lists the voices of a speech alias per provider and model"},
	{"speech_polly", "Inference", "Amazon Polly text to speech through /v1/audio/speech (polly protocol, SigV4)"},
	{"speech_azure", "Inference", "Azure AI Speech text to speech through /v1/audio/speech (azure_speech protocol)"},
	{"speech_gemini", "Inference", "Gemini text to speech through /v1/audio/speech (audio_speech aliases on the gemini protocol)"},
	{"audio_transcriptions", "Inference", "Audio transcription passthrough"},
	{"video_generation", "Inference", "Video generation passthrough"},
	{"rerank", "Inference", "Document reranking passthrough"},
	{"openai_decisions", "Inference", "OpenAI-format decision inference"},
	{"moderations", "Inference", "Moderation inference passthrough"},
	{"anthropic_messages", "Inference", "Native Anthropic Messages passthrough"},
	{"gemini_generate_content", "Inference", "Native Gemini GenerateContent and SSE passthrough"},
	{"openai_responses", "Inference", "Native OpenAI Responses JSON and SSE passthrough"},
	{"realtime_client_secrets", "Inference", "POST /v1/realtime/client_secrets issues short-lived gateway tokens bound to one realtime model and key, usable by browsers in the WebSocket subprotocol; requires realtime"},
	{"conversations", "Inference", "OpenAI Conversations API (/v1/conversations and its items) and the conversation parameter of Responses on multi-target aliases, through signed conversation IDs owned by the key's team; requires openai_responses"},
	{"containers", "Inference", "OpenAI Containers API (/v1/containers and container files, the sandboxes of Code Interpreter) with an ownership table per team: lists show only the caller's containers, and Responses may only use, or reuse through input items, containers of the caller's owner; requires openai_responses and storage"},
	{"responses_lifecycle", "Inference", "Retrieve, delete and cancel stored Responses and continue them on multi-target aliases through signed, key-bound response IDs; enables background mode; requires openai_responses"},
	{"systemone_decisions", "Inference", "System One decisions through TypeSafe Jev or Cloudflare Clef"},
	{"gemini_decisions", "Inference", "Gemini Decisions API (gemini-decision-1) at POST /v1beta/decisions: keyed noul, choice and score questions about one shared input, with probabilities and confidence"},
	{"gemini_file_inputs", "Inference", "File parts on the translated routes to Gemini targets: a Chat Completions file part or a Responses input_file, inline or by an approved reference (file_inputs.reference_prefixes), becomes Gemini's own part with its page range, sheet, layers and resolution, in user content and in tool results; on any other target the slice fields follow unsupported_parameters. With usage valuation, a request with a typed file part is valued by modality instead of unknown, on these routes and on GenerateContent. Under a budget or a token ceiling, an inline PDF with a closed page range that names the page_image layer alone is reserved per page (file_inputs.page_tokens), on the same routes"},
	{"gemini_file_defaults", "Inference", "A default slice and resolution per alias (models[].file_defaults) for the file parts that name none, on GenerateContent, the translated routes and the Interactions API: a cost control, since only the slice is tokenized and billed"},
	{"gemini_interactions", "Inference", "Gemini Interactions API passthrough (POST /v1beta/interactions and /v1/interactions, JSON and SSE), with stored interactions retrieved, cancelled, deleted and continued through signed, key-bound interaction IDs"},
	{"gemini_interactions_agents", "Inference", "Agent interactions and remote environments on the Gemini Interactions API (agent, agent_config, environment, environment_id). They run tools and code at the provider, outside the gateway's guardrails, tool policies and egress controls, so they are refused unless this flag is on; requires gemini_interactions"},
	{"decision_translation", "Inference", "Explicit text decision conversion between OpenAI and System One contracts"},
	{"provider_credential_pools", "Resilience", "Weighted selection of explicit provider credentials for bounded pure-text Chat; other operations use the declared primary"},
	{"provider_credential_cooldowns", "Resilience", "Per-credential process-local cooldown for future weighted selection; requires provider_credential_pools"},
	{"provider_management", "Control plane", "Create, edit and remove provider connections"},
	{"provider_catalog", "Catalog", "Provider inventory in the console"},
	{"external_model_catalog", "Catalog", "Live model discovery from public provider catalogs"},
	{"automatic_price_catalog", "Catalog", "Automatically resolve published advisory rates for exact configured provider/model pairs"},
	{"price_source_cost_map", "Catalog", "Use the public community cost map as a price source. With both enabled, disagreements over 1% use the higher rate in each direction"},
	{"price_source_modelsdev", "Catalog", "Use models.dev as a price source. With both enabled, disagreements over 1% use the higher rate in each direction"},
	{"price_source_maritaca", "Catalog", "Price Maritaca AI models from the provider's published list: BRL per million tokens converted to USD at fx.price_rates.BRL, with the cached-input price, the night prices from 22:00 to 06:00 Brasilia time, and the Flex and Batch tiers, never combined; also publishes each model's context window and maximum output"},
	{"image_token_pricing", "Catalog", "Price GPT Image aliases per token by category (text and image input, image and text output) from the community cost map, valued from the usage each answer reports"},
	{"manual_price_catalog", "Catalog", "Operator-reviewed USD text-token rates, or one media unit price, for exact provider/model pairs"},
	{"authenticated_provider_catalog", "Catalog", "Discover account-visible OpenAI, Anthropic, Gemini, Groq and xAI models with configured provider credentials"},
	{"provider_model_discovery", "Catalog", "List the models each configured provider connection serves, with its own auth, and expand provider/* aliases in /v1/models"},
	{"catalog_onboarding", "Catalog", "Prepare disabled model aliases from verified catalog sources"},
	{"api_access_catalog", "Security", "Key and service account metadata inventory"},
	{"identity_management", "Security", "Create and revoke virtual keys and service accounts"},
	{"key_deletion", "Security", "Delete managed key from inventory and deny access"},
	{"team_management", "Security", "Create, list and rename teams"},
	{"team_deletion", "Security", "Delete console teams and revoke their keys"},
	{"endpoint_catalog", "Developer", "Endpoint explorer and curl examples"},
	{"mcp_registry", "Catalog", "Scoped MCP server discovery"},
	{"mcp_management", "Control plane", "Create, edit and disable MCP registry entries"},
	{"otlp_logs", "Observability", "Structured log export over OTLP"},
	{"otlp_traces", "Observability", "Distributed trace export over OTLP"},
	{"otlp_metrics", "Observability", "Metric export over OTLP: the Prometheus series pushed to a Collector"},
	{"metrics_endpoint", "Observability", "Metrics endpoint: GET /metrics in the Prometheus text format"},
	{"request_ceilings", "Governance", "Request ceilings: cap the output tokens and the reasoning effort of every request, and pick a default model for chat, Responses and Messages requests that name none, per organization, team, key and end user; inherited down the hierarchy, the tightest wins"},
	{"metrics_auth", "Observability", "Metrics authentication: GET /metrics answers only a bearer gateway key holding the metrics:read scope; requires metrics_endpoint"},
	{"provider_metrics_scrape", "Observability", "Model server metrics: scrape the Prometheus metrics of the self-hosted providers that declare metrics_path and re-export them with a provider label through /metrics and OTLP"},
	{"google_code_assist", "Inference", "Google Code Assist route: POST /code-assist/v1internal:{method}, the API the official Antigravity client (agy) calls, served only through subscription passthrough to a person's own Antigravity plan; generateContent and streamGenerateContent are measured in tokens on an alias with the code_assist capability, the client's setup calls are relayed unmetered, and nothing reaches a host other than Google's two Code Assist hosts; requires subscription_passthrough"},
	{SubscriptionPassthroughFlag, "Inference", "Subscription passthrough: a person signed in to their own provider plan in the provider's official coding client (Claude Code with a Claude plan, Codex with a ChatGPT plan) uses it through the gateway; the gateway key travels in X-Gateway-Key, the client's own request, credential included, is relayed once to the provider's official host and nothing of the credential is stored, logged, captured, cached or replayed; a connection with auth type client_subscription serves it, its usage is measured in tokens and valued as covered by the subscription, outside dollar budgets; one subscription is one person's, sharing it is not supported"},
	{"provider_static_labels", "Observability", "Provider static labels: send each Vertex AI connection's own request_labels (app: m7gtw, env: prod) on its generateContent calls, next to provider_request_labels"},
	{"provider_request_labels", "Observability", "Provider request labels: send the caller's organization, team and key ID as request labels on Vertex AI generateContent calls, so the cloud bill can be broken down by them"},
	{"local_inference", "Inference", "Local inference: register the replicas of self-hosted model servers (llama.cpp, MLX, Ollama, vLLM) as pools, health-check them, route by replica load and, where the YAML allows it, start, stop and restart them; CPU only unless the GPU flags are on"},
	{"local_inference_gpu", "Inference", "Local inference GPU use: let a pool's replicas use a GPU at all (gpu.mode metal or nvidia); off blocks the pools that ask for a GPU while CPU pools keep serving; requires local_inference"},
	{"local_inference_metal", "Inference", "Local inference Metal backend: pools with gpu.mode metal (llama.cpp with Metal, MLX) on Apple Silicon; requires local_inference_gpu"},
	{"local_inference_nvidia", "Inference", "Local inference NVIDIA backend: pools with gpu.mode nvidia (vLLM or llama.cpp bound to NVIDIA GPUs); requires local_inference_gpu"},
	{"local_inference_mig", "Inference", "Local inference MIG slices: bind one replica to each NVIDIA MIG slice by its UUID; requires local_inference_nvidia"},
	{"circuit_breaker", "Resilience", "Process-local circuit breaker per upstream destination"},
	{"rate_limit_observe_mode", "Governance", "Observe-only rate limits: a rate policy with mode observe counts requests in its window like an enforced one but never refuses: a request past the limit is admitted and counted as would-limit in gateway_rate_limit_would_limit_total, a rate_limit_would_limit log line, the request span, the policy status (current window and the last 15 minutes) and the rate_limit_would_limit alert event; requires rate_limits"},
	{"rate_limits", "Governance", "Shared per-key and per-team inference RPM ceilings"},
	{"model_rate_limits", "Governance", "Shared canonical-model inference request ceilings in fixed database-clock windows"},
	{"key_model_rate_limits", "Governance", "Shared per-key and canonical-model inference request ceilings"},
	{"long_window_rate_limits", "Governance", "Hourly and UTC-day windows for model and key-model request limits"},
	{"rate_policy_management", "Governance", "Versioned rate policy editor"},
	{"concurrency_limits", "Governance", "Per-key, per-team and per-organization caps on requests in flight at once (rate_policies[].max_concurrent), counted in each process"},
}

func KnownFeature(name string) bool {
	for _, feature := range FeatureCatalog {
		if feature.ID == name {
			return true
		}
	}
	return false
}

// FeatureOn applies the compiled edition defaults when a flag is omitted.
// Explicit false always wins; operational flags never grant permissions.
func (c *Config) FeatureOn(name string) bool {
	if enabled, ok := c.Features[name]; ok {
		return enabled
	}
	return editionDefault(name)
}

// RuntimeMutableFeature excludes flags whose resources are initialized only at
// process startup. All other flags are still checked by Config.Validate before
// a versioned override is persisted.
func RuntimeMutableFeature(name string) bool {
	return KnownFeature(name) && name != "enterprise_license" && name != "enterprise_trial" && name != "source_ip_controls" && name != "provider_key_rotation" && name != "session_key_rotation" && name != "content_key_rotation" && name != "stream_admission" && name != "membership_roles" && name != "secret_files" && name != "secret_manager" && name != "budget_limits" && name != "tpm_limits" && name != "tpd_limits" && name != "organizations" && name != "oidc_group_policy" && name != "jwt_inference" && name != "oidc_backchannel_logout" && name != "oidc_epoch_guard" && name != "mcp_execution" && name != "oidc_login" && name != "federated_jit" && name != "ui" && name != "admin_viewer" && name != "console_users" && name != "granular_rbac" && name != "team_scoped_console" && name != "team_admin_console" && name != "team_policy_enforcement" && name != "team_policy_management" && name != "feature_management" && name != "otlp_logs" && name != "otlp_traces" && name != "otlp_metrics" && name != "gitops_source_of_truth" && name != "external_authorization"
}

func (m Model) Supports(capability string) bool {
	// An alias_of or follows entry has no capabilities of its own: what it
	// serves is its canonical model's, read through Config.ResolveModel.
	if m.IsAlias() {
		return false
	}
	if len(m.Capabilities) == 0 {
		return capability == "chat"
	}
	for _, c := range m.Capabilities {
		if c == capability {
			return true
		}
	}
	return false
}

type MCPServer struct {
	ID        string   `yaml:"id" json:"id"`
	Name      string   `yaml:"name" json:"name"`
	Transport string   `yaml:"transport" json:"transport"`
	URL       string   `yaml:"url" json:"url"`
	Scopes    []string `yaml:"scopes" json:"scopes"`
	Disabled  bool     `yaml:"disabled" json:"disabled"`
	Source    string   `yaml:"-" json:"-"`
}

func Load(path string) (*Config, error) {
	f, err := os.Open(path) // #nosec G304 -- configuration path chosen by the operator (GATEWAY_CONFIG)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	raw, err := io.ReadAll(f)
	if err != nil {
		return nil, err
	}
	return LoadRaw(raw)
}

// LoadRaw shares the exact file configuration pipeline for bundled bytes. It
// still validates operator credentials/resources; embedding creates neither.
func LoadRaw(raw []byte) (*Config, error) {
	c, err := decodeConfig(raw, false)
	if err != nil {
		return nil, err
	}
	if err := c.ExpandProviderPresets(); err != nil {
		return nil, err
	}
	// Before validation: the replicas of local_inference pools are provider
	// connections like any other to every later check.
	if err := c.ExpandLocalInference(true); err != nil {
		return nil, err
	}
	if err := c.Validate(); err != nil {
		return nil, err
	}
	return c, nil
}

// decodeConfig checks the complete structural schema without resolving secrets
// or applying semantic startup configuration. The probe CLI shares this parser.
func decodeConfig(raw []byte, requireMapping bool) (*Config, error) {
	if compiledEditionError != nil {
		return nil, compiledEditionError
	}
	var doc yaml.Node
	if err := yaml.NewDecoder(bytes.NewReader(raw)).Decode(&doc); err != nil {
		return nil, errors.New("configuration YAML is invalid")
	}
	if requireMapping && (len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode) {
		return nil, errors.New("configuration YAML contains invalid fields or values")
	}
	if err := validateNamedOIDCPresence(&doc); err != nil {
		return nil, err
	}
	if err := validatePromptDelegationPresence(&doc); err != nil {
		return nil, err
	}
	if err := validateCustomRolePresence(&doc); err != nil {
		return nil, err
	}
	if err := validateKeySecurityYAML(&doc); err != nil {
		return nil, err
	}
	if err := validateYAMLIntegers(&doc); err != nil {
		return nil, err
	}
	var c Config
	d := yaml.NewDecoder(bytes.NewReader(raw))
	d.KnownFields(true)
	if err := d.Decode(&c); err != nil {
		if retired := retiredConfigKeyError(&doc); retired != nil {
			return nil, retired
		}
		return nil, errors.New("configuration YAML contains invalid fields or values")
	}
	if err := validateProviderNetworkYAML(&doc); err != nil {
		return nil, err
	}
	if err := validateSystemPromptYAML(&doc); err != nil {
		return nil, err
	}
	if err := validateTargetWhenYAML(&doc); err != nil {
		return nil, err
	}
	if err := validateQuotaTemporaryYAML(&doc); err != nil {
		return nil, err
	}
	if err := validateModelRateYAML(&doc); err != nil {
		return nil, err
	}
	if err := validateProviderCredentialYAML(&doc); err != nil {
		return nil, err
	}
	if err := validateSourceIPYAML(&doc); err != nil {
		return nil, err
	}
	if err := validateSessionKeyringYAML(&doc); err != nil {
		return nil, err
	}
	if err := validateProviderKeyringYAML(&doc); err != nil {
		return nil, err
	}
	if err := validateManagedKeyCacheYAMLPresence(&doc); err != nil {
		return nil, err
	}
	if err := validateAlertDigestYAMLPresence(&doc); err != nil {
		return nil, err
	}
	if err := validatePromptYAMLSchemaPresence(&doc, c.Prompts); err != nil {
		return nil, err
	}
	if err := d.Decode(new(any)); !errors.Is(err, io.EOF) {
		return nil, errors.New("configuration must contain exactly one YAML document")
	}
	if err := markPoolOrigins(&doc, &c); err != nil {
		return nil, err
	}
	if err := markNetworkOrigins(&doc, &c); err != nil {
		return nil, err
	}
	if err := markServerOrigins(&doc, &c); err != nil {
		return nil, err
	}
	if err := markDatabaseOrigins(&doc, &c); err != nil {
		return nil, err
	}
	if err := checkAnalyticsStoreEngineKeys(&doc, analyticsStoreEngines); err != nil {
		return nil, err
	}
	c.Quotas = CloneQuotaConfig(c.Quotas)
	// PostgreSQL is mandatory; its URL variable has a default name.
	if c.Storage.DatabaseURLEnv == "" {
		c.Storage.DatabaseURLEnv = DefaultDatabaseURLEnv
	}
	// Preserve exact declared presence before filling catalog defaults.
	c.DeclaredFeatures = make(map[string]bool, len(c.Features))
	for id := range c.Features {
		c.DeclaredFeatures[id] = true
	}
	if c.Features == nil {
		c.Features = map[string]bool{}
	}
	for id, value := range editionDefaults() {
		if _, exists := c.Features[id]; !exists {
			c.Features[id] = value
		}
	}
	suppressOmittedFeatureDefaults(c.Features, c.DeclaredFeatures)

	var money struct {
		CostAdjustments *CostAdjustments `yaml:"cost_adjustments"`
	}
	if err := doc.Decode(&money); err != nil {
		return nil, errors.New("cost policy provenance is unavailable")
	}
	c.CostAdjustmentsSource = "default"
	if money.CostAdjustments != nil {
		c.CostAdjustmentsSource = "yaml"
	}
	c.Logging.boot.originKnown = true
	if err := markCacheOrigins(&doc, &c); err != nil {
		return nil, err
	}
	c.Resiliency.markOrigins()
	if err := markDomainOrigins(&doc, &c); err != nil {
		return nil, err
	}
	return &c, nil
}

// Validate retains the boot/load credential-policy installation contract.
func (c *Config) Validate() error { return c.validate(true) }

// ValidateCandidate checks a prospective configuration using the already
// installed boot credential resolver without replacing its process policy.
// Boot-only secret settings are not changed by a control-plane candidate.
func (c *Config) ValidateCandidate() error { return c.validate(false) }

func (c *Config) validate(installCredentials bool) error {
	c.restoreRequestedFeatures()
	if c.DeclaredFeatures != nil {
		if err := ValidateEditionDependencies(c.Features); err != nil {
			return err
		}
	}
	if err := c.validateRules(installCredentials); err != nil {
		return err
	}
	// A flag turned on without the flags it needs is refused, naming both:
	// before, only the bundled profile was checked, so an
	// operator YAML loaded and the feature silently did nothing. Last, so the
	// specific messages above keep precedence; run-time overrides go through
	// ValidateCandidate and are refused the same way.
	return ValidateEditionDependencies(c.Features)
}

func (c *Config) validateRules(installCredentials bool) error {
	if compiledEditionError != nil {
		return compiledEditionError
	}
	// Before every rule that reads admin.allow_insecure_http.
	if err := c.applyInsecureHTTPEnvironment(); err != nil {
		return err
	}
	// Model aliases first: an alias entry carries no policy of its own, so
	// the per-policy checks below would otherwise report a misleading cause.
	if err := c.validateModelAliases(); err != nil {
		return err
	}
	if err := c.ValidatePassthrough(); err != nil {
		return err
	}
	if err := c.ValidateSystemPrompts(); err != nil {
		return err
	}
	if installCredentials {
		c.CaptureProviderNetworkGrants()
	}
	// Credentials below may come from <NAME>_FILE or the secret manager.
	c.deferFeatures(c.SecretManager.Kind == "", "Set secret_manager.kind and its connection settings", "operate/secret-managers/", "secret_manager")
	if c.Features["secret_manager"] && c.DeclaredFeatures != nil && !c.LicenseView(time.Now()).EnterpriseAvailable {
		if err := c.SecretManager.validate(); err != nil {
			return err
		}
		c.deferFeatures(true, "Needs an Enterprise licence", "operate/licensing/", "secret_manager")
	}
	if installCredentials {
		secretFiles.Store(c.Features["secret_files"])
		if err := configureSecretManager(c.Features["secret_manager"], c.SecretManager); err != nil {
			return err
		}
	} else if c.Features["secret_manager"] {
		if err := c.SecretManager.validate(); err != nil {
			return err
		}
	}
	c.deferMissingConfiguration()
	c.deferMissingOTLPEndpoints()
	for _, flag := range []string{"global_budget_limits", "provider_budget_limits"} {
		if c.Features[flag] && !c.Features["budget_limits"] {
			return errors.New(flag + " requires budget_limits")
		}
	}
	if c.Features["temporary_budget_increases"] && !c.Features["budget_limits"] {
		return errors.New("temporary_budget_increases requires budget_limits")
	}
	if c.Features["lifetime_budget_limits"] && !c.Features["budget_limits"] {
		return errors.New("lifetime_budget_limits requires budget_limits")
	}
	if c.Features["calendar_budget_periods"] && !c.Features["budget_limits"] {
		return errors.New("calendar_budget_periods requires budget_limits")
	}
	for _, flag := range []string{"model_rate_limits", "key_model_rate_limits", "long_window_rate_limits"} {
		if c.Features[flag] && !c.Features["rate_limits"] {
			return errors.New(flag + " requires rate_limits")
		}
	}
	if c.Features["provider_credential_cooldowns"] && !c.Features["provider_credential_pools"] {
		return errors.New("provider_credential_cooldowns requires provider_credential_pools")
	}
	if err := c.ValidateLicense(); err != nil {
		return err
	}
	if err := c.Telemetry.Validate(); err != nil {
		return err
	}
	if err := c.Server.Validate(); err != nil {
		return err
	}
	if err := c.Lifecycle.Validate(); err != nil {
		return err
	}
	if err := c.Runtime.Validate(); err != nil {
		return err
	}
	if err := c.ValidateStreamClocks(); err != nil {
		return err
	}
	if err := c.CaptureProxyPools(); err != nil {
		return err
	}
	if c.Features["proxy_pools"] && !c.Features["provider_network"] {
		return errors.New("proxy_pools requires provider_network")
	}
	if err := c.CaptureProviderNetworks(); err != nil {
		return err
	}
	if err := c.ValidateNetwork(); err != nil {
		return err
	}
	if err := c.ValidateLogDestinations(); err != nil {
		return err
	}
	if err := c.ValidateDurableQueues(); err != nil {
		return err
	}
	if err := c.ValidateChargeAccounting(); err != nil {
		return err
	}
	if err := c.ValidateProviderBatches(); err != nil {
		return err
	}
	c.DeriveSpanEngine()
	if err := c.ValidateAnalyticsStore(); err != nil {
		return err
	}
	if err := c.ValidateExtensions(); err != nil {
		return err
	}
	if err := c.ValidateGuardrailPolicies(); err != nil {
		return err
	}
	if err := c.ValidateCostAdjustments(); err != nil {
		return err
	}
	if err := c.ValidateSourceIP(); err != nil {
		return err
	}
	if err := c.Storage.Validate(); err != nil {
		return err
	}
	if err := c.ClientSourceMetadata.Validate(); err != nil {
		return err
	}
	if c.Features["client_source_metadata"] && (!c.Features["request_logs"] || !c.Features["source_ip_controls"]) {
		return errors.New("client_source_metadata requires request_logs and source_ip_controls")
	}
	if err := c.ValidateContentCapture(); err != nil {
		return err
	}
	if err := c.ValidateQuotaVideo(); err != nil {
		return err
	}
	if err := c.ValidateQuotaExtensions(); err != nil {
		return err
	}
	if err := ValidateQuotaProviderReferences(c.Quotas, c.Providers); err != nil {
		return err
	}
	if err := c.ValidateQuotas(); err != nil {
		return err
	}
	if err := c.ValidateSAML(); err != nil {
		return err
	}
	if err := c.ModelRegistry.Validate(); err != nil {
		return err
	}
	for _, flag := range []string{"model_registry_general_benchmarks", "model_registry_lifecycle", "model_registry_history", "model_registry_coding_benchmarks", "model_registry_value_benchmarks"} {
		if c.Features[flag] && !c.Features["model_registry"] {
			return errors.New(flag + " requires model_registry")
		}
	}
	if c.Features["model_registry_rss"] && !c.Features["model_registry_history"] {
		return errors.New("model_registry_rss requires model_registry_history")
	}
	if c.Features["model_registry_cost_comparison"] && !c.Features["model_registry"] {
		return errors.New("model_registry_cost_comparison requires model_registry")
	}
	if c.Features["model_registry_compare"] && !c.Features["model_registry"] {
		return errors.New("model_registry_compare requires model_registry")
	}
	if c.Features["model_registry_providers"] && !c.Features["model_registry"] {
		return errors.New("model_registry_providers requires model_registry")
	}
	if c.Features["model_registry_filters"] && !c.Features["model_registry"] {
		return errors.New("model_registry_filters requires model_registry")
	}
	if c.Features["model_registry"] && !c.Features["ui"] {
		return errors.New("model_registry requires ui")
	}
	if c.Features["model_registry_management"] && !c.Features["model_registry"] {
		return errors.New("model_registry_management requires model_registry")
	}
	if err := c.ModelRankings.Validate(); err != nil {
		return err
	}
	if err := c.TraceQuery.Validate(); err != nil {
		return err
	}
	if err := c.Topics.Validate(); err != nil {
		return err
	}
	if err := c.Dashboards.Validate(); err != nil {
		return err
	}
	if c.Features[CustomDashboardsFlag] && !c.Features["usage_analytics"] {
		return errors.New("custom_dashboards requires usage_analytics")
	}
	if err := c.Review.Validate(); err != nil {
		return err
	}
	if err := c.validateEvaluation(); err != nil {
		return err
	}
	if err := c.Spans.Validate(); err != nil {
		return err
	}
	if c.Features["model_follows"] && !c.Features["model_aliases"] {
		return errors.New("model_follows requires model_aliases")
	}
	if c.Features["organization_model_aliases"] && (!c.Features["organizations"] || !c.Features["model_aliases"]) {
		return errors.New("organization_model_aliases requires organizations and model_aliases")
	}
	if c.Features["model_rankings"] && !c.Features["external_model_catalog"] {
		return errors.New("model_rankings requires external_model_catalog")
	}
	if c.Features["model_rankings_management"] && (!c.Features["model_rankings"] || !c.Features["ui"]) {
		return errors.New("model_rankings_management requires model_rankings and ui")
	}
	if err := c.Realtime.Validate(); err != nil {
		return err
	}
	if err := ValidateUsageTagPolicy(c.UsageTags); err != nil {
		return err
	}
	if c.Features["usage_tags"] && !c.Features["usage_analytics"] {
		return errors.New("usage_tags requires usage_analytics")
	}
	if c.Features["usage_tag_management"] && (!c.Features["usage_tags"] || !c.Features["ui"]) {
		return errors.New("usage_tag_management requires usage_tags and ui")
	}
	if c.Features["usage_tag_defaults"] && !c.Features["usage_tags"] {
		return errors.New("usage_tag_defaults requires usage_tags")
	}
	if c.Features["tool_aware_routing"] && !c.Features["auto_routing"] {
		return errors.New("tool_aware_routing requires auto_routing")
	}
	if c.Features["auto_route_session_hold"] && !c.Features["auto_routing"] {
		return errors.New("auto_route_session_hold requires auto_routing")
	}
	if c.Features["auto_route_tuning"] && (!c.Features["auto_routing"] || !c.Features["content_capture"]) {
		return errors.New("auto_route_tuning requires auto_routing and content_capture")
	}
	if c.Features["request_attribute_routing"] && !c.Features["conditional_routing"] {
		return errors.New("request_attribute_routing requires conditional_routing")
	}
	if c.Features["gemini_retries"] && !c.Features["inference_retries"] {
		return errors.New("gemini_retries requires inference_retries")
	}
	if c.Features["mcp_composition_snapshot"] && (!c.Features["mcp_composition"] || !c.Features["mcp_connect"]) {
		return errors.New("mcp_composition_snapshot requires mcp_composition and mcp_connect")
	}
	if c.Features["quota_background_responses"] && (!c.Features["responses_lifecycle"] || !c.Features["budget_limits"] && !c.Features["tpm_limits"]) {
		return errors.New("quota_background_responses requires responses_lifecycle and budget_limits or tpm_limits")
	}
	if c.Features["streaming_file_uploads"] && !c.Features["batches"] {
		return errors.New("streaming_file_uploads requires batches")
	}
	for _, flag := range []string{"quota_subject_lists", "membership_budgets"} {
		if c.Features[flag] && !c.Features["budget_limits"] && !c.Features["tpm_limits"] {
			return errors.New(flag + " requires budget_limits or tpm_limits")
		}
	}
	if c.Features[AIToolBudgetsFlag] && (!c.Features["agent_recognition"] || !c.Features["budget_limits"] && !c.Features["tpm_limits"]) {
		return errors.New("ai_tool_budgets requires agent_recognition and budget_limits or tpm_limits")
	}
	if c.Features["stage_denominators"] && !c.Features["usage_analytics"] {
		return errors.New("stage_denominators requires usage_analytics")
	}
	if c.Features["video_job_owner"] && (!c.Features["identity_ownership"] || !c.Features["quota_video"]) {
		return errors.New("video_job_owner requires identity_ownership and quota_video")
	}
	if c.Features["usage_tag_provenance"] && !c.Features["usage_tags"] {
		return errors.New("usage_tag_provenance requires usage_tags")
	}
	if c.Features["usage_tag_scoped_defaults"] && !c.Features["usage_tag_defaults"] {
		return errors.New("usage_tag_scoped_defaults requires usage_tag_defaults")
	}
	if err := ValidateAttributionGroupPolicy(c.AttributionGroups); err != nil {
		return err
	}
	if c.Features["attribution_groups"] && !c.Features["usage_analytics"] {
		return errors.New("attribution_groups requires usage_analytics")
	}
	if err := ValidateQuotaGroupReferences(c.Quotas, c.AttributionGroups); err != nil {
		return err
	}
	if err := ValidateCustomerPortal(c.CustomerPortal); err != nil {
		return err
	}
	if c.Features["customer_portal"] && (!c.Features["budget_limits"] || !c.Features["usage_analytics"]) {
		return errors.New("customer_portal requires budget_limits and usage_analytics")
	}
	if c.Features["customer_budget_windows"] && !c.Features["customer_portal"] {
		return errors.New("customer_budget_windows requires customer_portal")
	}
	if c.CustomerPortal.AutoRegisterOrganizations {
		auto := c.CustomerPortal.AutoProfile()
		for _, period := range []string{auto.BudgetPeriod, auto.OrganizationBudgetPeriod} {
			if ExtendedQuotaBudgetPeriod(period) && !c.Features["calendar_budget_periods"] || LifetimeQuotaBudgetPeriod(period) && !c.Features["lifetime_budget_limits"] {
				return errors.New("customer_portal.auto_organization_profile budget_period and organization_budget_period: week, quarter and year need calendar_budget_periods; lifetime needs lifetime_budget_limits")
			}
		}
	}
	if err := ValidateBillingConnectors(c.BillingConnectors, c.Providers); err != nil {
		return err
	}
	if err := ValidateUsageConnectors(c.UsageConnectors, c.Providers); err != nil {
		return err
	}
	if c.Features["external_usage_connectors"] && !c.Features["usage_analytics"] {
		return errors.New("external_usage_connectors requires usage_analytics")
	}
	if c.Features["optimization_insights"] && !c.Features["usage_analytics"] {
		return errors.New("optimization_insights requires usage_analytics")
	}
	if c.Features["billing_connectors"] && !c.Features["quota_finance"] {
		return errors.New("billing_connectors requires quota_finance")
	}
	if err := c.ValidateMetadataRetention(); err != nil {
		return err
	}
	if err := c.AuditRetention.Validate(); err != nil {
		return err
	}
	if c.Features["skill_registry"] && !c.Features["ui"] {
		return errors.New("skill_registry requires ui")
	}
	if c.Features["skill_entitlements"] && (!c.Features["skill_registry"] || !c.Features["plan_entitlements"]) {
		return errors.New("skill_entitlements requires skill_registry and plan_entitlements")
	}
	if c.Features["skill_management"] && !c.Features["skill_registry"] {
		return errors.New("skill_management requires skill_registry")
	}
	if c.Features["native_skills"] && !c.Features["anthropic_messages"] {
		return errors.New("native_skills requires anthropic_messages")
	}
	if err := ValidateSkills(c.Skills); err != nil {
		return err
	}
	if err := c.SkillSigning.Validate(); err != nil {
		return err
	}
	if c.Features["skill_signing"] && (!c.Features["skill_registry"] || len(c.SkillSigning.TrustedKeys) == 0) {
		return errors.New("skill_signing requires skill_registry and at least one skill_signing.trusted_keys entry")
	}
	if err := c.SkillMarketplace.Validate(); err != nil {
		return err
	}
	if c.Features["skill_marketplace"] && (!c.Features["skill_registry"] || c.SkillMarketplace.PublicBaseURL == "") {
		return errors.New("skill_marketplace requires skill_registry and skill_marketplace.public_base_url")
	}
	if c.Features["skill_submissions"] && (!c.Features["skill_registry"] || !c.Features["skill_management"]) {
		return errors.New("skill_submissions requires skill_registry and skill_management")
	}
	if c.Features["skill_submissions"] {
		for _, v := range c.Skills {
			if v.Published && !ScanSkill(v).Passed {
				return fmt.Errorf("skill %q is published in YAML but fails the content scan while skill_submissions is on", v.ID)
			}
		}
	}
	if c.Features["skill_signing"] {
		for _, v := range c.Skills {
			if state, _ := c.SkillSigning.SkillSignatureState(v); v.Published && state != SkillSignatureVerified {
				return fmt.Errorf("skill %q is published in YAML without a verified signature (%s) while skill_signing is on", v.ID, state)
			}
		}
	}
	if c.Features["prompt_registry"] && !c.Features["ui"] {
		return errors.New("prompt_registry requires ui")
	}
	if (c.Features["prompt_management"] || c.Features["prompt_render"]) && !c.Features["prompt_registry"] {
		return errors.New("prompt_management and prompt_render require prompt_registry")
	}
	if c.Features["prompt_json_schema"] && !c.Features["prompt_registry"] {
		return errors.New("prompt_json_schema requires prompt_registry")
	}
	if c.Features["system_prompt"] && !c.Features["prompt_registry"] {
		return errors.New("system_prompt requires prompt_registry")
	}
	if c.Features["prompt_api"] && !c.Features["prompt_registry"] {
		return errors.New("prompt_api requires prompt_registry")
	}
	if c.Features["prompt_api_render"] && !c.Features["prompt_api"] {
		return errors.New("prompt_api_render requires prompt_api")
	}
	if c.Features["playground_prompt_variants"] && !c.Features["playground_prompts"] {
		return errors.New("playground_prompt_variants requires playground_prompts")
	}
	if c.Features[PromptLabelsFlag] && (!c.Features["prompt_registry"] || !c.Features["prompt_management"]) {
		return errors.New("prompt_labels requires prompt_registry and prompt_management")
	}
	if c.Features["prompt_improve"] && (!c.Features["prompt_registry"] || !c.Features["prompt_management"]) {
		return errors.New("prompt_improve requires prompt_registry and prompt_management")
	}
	if (c.Features[PromptTrackingFlag] || c.Features[PromptEventsFlag]) && !c.Features["prompt_registry"] {
		return errors.New("prompt_tracking and prompt_events require prompt_registry")
	}
	if err := c.PromptTracking.Validate(); err != nil {
		return err
	}
	if c.Features["prompt_scoped_read"] && (!c.Features["prompt_registry"] || !c.Features["team_scoped_console"] || !c.Features["console_users"]) {
		return errors.New("prompt_scoped_read requires prompt_registry, team_scoped_console and console_users")
	}
	if c.Features["prompt_entitlements"] && (!c.Features["plan_entitlements"] || !c.Features["prompt_scoped_read"]) {
		return errors.New("prompt_entitlements requires plan_entitlements and prompt_scoped_read")
	}
	if err := ValidatePrompts(c.Prompts); err != nil {
		return err
	}
	if err := c.ValidatePlanEntitlements(); err != nil {
		return err
	}
	if err := c.ValidateAdaptiveRouting(); err != nil {
		return err
	}
	if err := c.ValidateRoutingAffinity(); err != nil {
		return err
	}
	if err := c.ValidateCanary(); err != nil {
		return err
	}
	if err := c.ValidateSubscriptionPassthrough(); err != nil {
		return err
	}
	if err := c.ValidateTrash(); err != nil {
		return err
	}
	if err := c.ValidateFX(); err != nil {
		return err
	}
	if err := validateMaritacaTargets(c); err != nil {
		return err
	}
	if err := c.ValidateGitOps(); err != nil {
		return err
	}
	if err := c.ValidateRoutingState(); err != nil {
		return err
	}
	if err := c.ValidateProviderMetrics(); err != nil {
		return err
	}
	if err := c.ValidateRequestCeilings(); err != nil {
		return err
	}
	if err := c.ValidateProviderRequestLabels(); err != nil {
		return err
	}
	if err := c.ValidateAgentRecognition(); err != nil {
		return err
	}
	if err := c.OTLPIngest.Validate(); err != nil {
		return err
	}
	if err := c.ValidateLocalInference(); err != nil {
		return err
	}
	if err := c.ValidateImageInputs(); err != nil {
		return err
	}
	if err := c.ValidateFileInputs(); err != nil {
		return err
	}
	if err := c.ValidatePromptCompression(); err != nil {
		return err
	}
	if err := c.ValidateContextOverflow(); err != nil {
		return err
	}
	if err := c.ValidateLatencyRouting(); err != nil {
		return err
	}
	if err := c.ValidateRetries(); err != nil {
		return err
	}
	if err := c.ValidateRequestPolicies(); err != nil {
		return err
	}
	if c.Features["realtime_client_secrets"] && !c.Features["realtime"] {
		return errors.New("realtime_client_secrets requires realtime")
	}
	if c.Features["responses_lifecycle"] && !c.Features["openai_responses"] {
		return errors.New("responses_lifecycle requires openai_responses")
	}
	if c.Features["conversations"] && !c.Features["openai_responses"] {
		return errors.New("conversations requires openai_responses")
	}
	// The owner of each container lives in PostgreSQL, and containers only
	// exist to serve the Responses code interpreter.
	if c.Features["containers"] && !c.Features["openai_responses"] {
		return errors.New("containers requires openai_responses")
	}
	if c.Features["durable_usage"] && !c.Features["usage_analytics"] {
		return errors.New("durable_usage requires usage_analytics")
	}
	if err := c.ValidateJIT(); err != nil {
		return err
	}
	if err := c.validateInvitationEmail(); err != nil {
		return err
	}
	if err := c.validateIdPTeamSync(); err != nil {
		return err
	}
	if c.Features["organization_admins"] {
		if !c.Features["organizations"] || !c.Features["console_users"] || !c.Features["granular_rbac"] || !c.Features["team_scoped_console"] || !c.Features["team_admin_console"] {
			return errors.New("organization_admins requires organizations, console_users, granular_rbac, team_scoped_console and team_admin_console")
		}
		if Secret(c.Storage.DatabaseURLEnv) == "" {
			return c.Storage.DatabaseRequired()
		}
	}
	if err := c.ValidateOIDCGroups(); err != nil {
		return err
	}
	if err := c.ValidateOIDCLogout(); err != nil {
		return err
	}
	if err := c.ValidateJWTAuth(); err != nil {
		return err
	}
	if c.Features["boot_settings_management"] && (!c.Features["ui"] || Secret(c.Storage.DatabaseURLEnv) == "") {
		return errors.New("boot_settings_management requires ui and storage")
	}
	if c.Features["log_destination_management"] && (!c.Features["log_destinations"] || !c.Features["ui"] || Secret(c.Storage.DatabaseURLEnv) == "") {
		return errors.New("log_destination_management requires log_destinations, ui and storage")
	}
	if c.Features["realtime_management"] && (!c.Features["realtime"] || !c.Features["ui"] || Secret(c.Storage.DatabaseURLEnv) == "") {
		return errors.New("realtime_management requires realtime, ui and storage")
	}
	if c.Features["logging_management"] && (!c.Features["ui"] || Secret(c.Storage.DatabaseURLEnv) == "") {
		return errors.New("logging_management requires ui and storage")
	}
	if c.Features["stream_timeout_management"] && (!c.Features["stream_timeouts"] || !c.Features["ui"]) {
		return errors.New("stream_timeout_management requires stream_timeouts and ui")
	}
	if c.Features["resilience_management"] && (!c.Features["circuit_breaker"] || !c.Features["ui"]) {
		return errors.New("resilience_management requires circuit_breaker and ui")
	}

	if err := c.ValidateCacheBackend(); err != nil {
		return err
	}
	if c.Features["cache_backend_management"] {
		if !c.Features["ui"] || !c.Features["exact_cache"] || c.Storage.ProviderEncryptionKeyEnv == "" || !c.providerEncryptionKeyValid() {
			return errors.New("cache_backend_management requires ui, exact_cache and a 32-byte control-plane encryption key")
		}
	}
	if err := c.ValidateExactCache(); err != nil {
		return err
	}
	if err := c.ValidateSemanticCache(); err != nil {
		return err
	}
	if c.Features["evaluation_tracing"] && !c.Features["evaluation_results"] {
		return errors.New("evaluation_tracing requires evaluation_results")
	}
	if c.Features["evaluators"] && (!c.Features["evaluation_tracing"] || !c.Features["trace_query"] || !c.Features["span_store"] || !c.Features["eval_capture"]) {
		return errors.New("evaluators requires evaluation_tracing, trace_query, span_store and eval_capture")
	}
	if c.Features["code_evaluators"] && !c.Features["evaluators"] {
		return errors.New("code_evaluators requires evaluators")
	}
	if c.Features["experiment_traces"] && !c.Features["evaluation_tracing"] {
		return errors.New("experiment_traces requires evaluation_tracing")
	}
	if c.Features["regression_suites"] && !c.Features["experiment_traces"] {
		return errors.New("regression_suites requires experiment_traces")
	}
	if c.Features["remote_experiments"] && !c.Features["experiment_traces"] {
		return errors.New("remote_experiments requires experiment_traces")
	}
	if c.Features["experiment_summaries"] && !c.Features["experiment_traces"] {
		return errors.New("experiment_summaries requires experiment_traces")
	}
	if c.Features["agent_simulation"] && (!c.Features["experiment_traces"] || !c.Features["session_tracking"]) {
		return errors.New("agent_simulation requires experiment_traces and session_tracking")
	}
	if c.Features["agent_evaluations"] && (!c.Features["experiment_traces"] || !c.Features["evals_public_api"]) {
		return errors.New("agent_evaluations requires experiment_traces and evals_public_api")
	}
	if c.Features["evaluation_results"] && (!c.Features["evals"] || c.Storage.ProviderEncryptionKeyEnv == "") {
		return errors.New("evaluation_results requires evals and storage.provider_encryption_key_env (judge reasoning is stored encrypted)")
	}
	if c.Features["review_multi_annotator"] && !c.Features["evals"] {
		return errors.New("review_multi_annotator requires evals")
	}
	if c.Features["review_automations"] && (!c.Features["evals"] || !c.Features["trace_query"] || !c.Features["span_store"]) {
		return errors.New("review_automations requires evals, trace_query and span_store")
	}
	if c.Features["evals_public_api"] && !c.Features["evals"] {
		return errors.New("evals_public_api requires evals")
	}
	if c.Features["eval_capture"] && (!c.Features["evals"] || c.Storage.ProviderEncryptionKeyEnv == "") {
		return errors.New("eval_capture requires evals and storage.provider_encryption_key_env")
	}
	// Training files come from the gateway Files API, and job ownership lives
	// in PostgreSQL.
	if c.Features["fine_tuning"] && !c.Features["batches"] {
		return errors.New("fine_tuning requires batches")
	}
	if c.Features["message_batches"] && (!c.Features["batches"] || !c.Features["anthropic_messages"]) {
		return errors.New("message_batches requires batches and anthropic_messages")
	}
	if c.Features["evals"] && (!c.Features["ui"] || !c.Features["chat_completions"]) {
		return errors.New("evals requires ui and chat_completions")
	}
	if err := c.ValidateVectorStores(); err != nil {
		return err
	}
	if err := c.ValidateMCPExecution(); err != nil {
		return err
	}
	if err := c.validateExternalAuthorization(); err != nil {
		return err
	}
	if c.Features["usage_valuation"] && !c.Features["usage_analytics"] {
		return errors.New("usage_valuation requires usage_analytics")
	}
	if c.Features["analytics_export"] && !c.Features["usage_analytics"] {
		return errors.New("analytics_export requires usage_analytics")
	}
	if c.Features["playground"] && !c.Features["ui"] {
		return errors.New("playground requires ui")
	}
	if c.Features["preserve_chat_body"] && !c.Features["chat_completions"] {
		return errors.New("preserve_chat_body requires chat_completions")
	}
	if c.Features["playground_streaming"] && (!c.Features["playground"] || !c.Features["chat_completions"]) {
		return errors.New("playground_streaming requires playground and chat_completions")
	}
	if err := c.ValidateRouting(); err != nil {
		return err
	}
	if c.Features["key_rotation"] && !c.Features["identity_management"] {
		return errors.New("key_rotation requires identity_management")
	}
	if c.Features["price_book_management"] && (!c.Features["ui"] || !c.Features["manual_price_catalog"]) {
		return errors.New("price_book_management requires ui and manual_price_catalog")
	}
	if err := c.ValidatePromptDelegations(); err != nil {
		return err
	}
	if err := c.CustomRoles.Validate(); err != nil {
		return err
	}
	if c.Features["custom_roles_management"] && (!c.Features["ui"] || !c.Features["console_users"] || !c.Features["granular_rbac"]) {
		return errors.New("custom_roles_management requires ui, console_users and granular_rbac")
	}
	if c.Features["custom_roles"] && (!c.Features["console_users"] || !c.Features["granular_rbac"]) {
		return errors.New("custom_roles requires console_users and granular_rbac")
	}
	if err := c.ValidateKeySecurity(); err != nil {
		return err
	}
	if err := c.ValidateActiveResilience(); err != nil {
		return err
	}
	if err := c.ValidateResiliency(); err != nil {
		return err
	}

	if err := c.ValidateFederatedMFA(); err != nil {
		return err
	}
	if err := c.ValidateLocalMFA(); err != nil {
		return err
	}
	if err := c.ValidateNamedOIDCProviders(); err != nil {
		return err
	}
	if err := c.validateOIDC(); err != nil {
		return err
	}
	if c.Version != 1 {
		return errors.New("config version must be 1")
	}
	if c.Listen == "" {
		c.Listen = ":8080"
	}
	for name := range c.Features {
		if !KnownFeature(name) {
			return unknownFeatureError(name)
		}
	}
	if c.Features["decision_translation"] && !c.Features["systemone_decisions"] {
		return errors.New("decision_translation requires systemone_decisions")
	}
	if c.Features["boot_settings_view"] && !c.Features["ui"] {
		return errors.New("boot_settings_view requires ui")
	}
	if (c.Features["admin_model_editor"] || c.Features["provider_management"] || c.Features["mcp_management"] || c.Features["feature_management"] || c.Features["rate_policy_management"]) && !c.Features["ui"] {
		return errors.New("control plane editing requires ui")
	}
	if c.Features["mcp_management"] && !c.Features["mcp_registry"] {
		return errors.New("mcp_management requires mcp_registry")
	}
	if (c.Features["end_user_tracking"] || c.Features["request_timing"]) && !c.Features["usage_analytics"] {
		return errors.New("end_user_tracking and request_timing require usage_analytics")
	}
	if c.Features["mcp_health_checks"] && (!c.Features["mcp_execution"] || !c.Features["ui"]) {
		return errors.New("mcp_health_checks requires mcp_execution and ui")
	}
	for _, p := range c.RatePolicies {
		if p.Subject == "end_user" && !p.Disabled && (!c.Features["end_user_rate_limits"] || !c.Features["end_user_tracking"]) {
			return fmt.Errorf("rate policy %q with subject end_user requires end_user_rate_limits and end_user_tracking", p.ID)
		}
		if p.Subject == TenantSubject && !p.Disabled && !c.Features["organizations"] {
			return fmt.Errorf("rate policy %q with subject tenant requires organizations", p.ID)
		}
	}
	if c.Features["tpd_limits"] && !c.Features["tpm_limits"] {
		return errors.New("tpd_limits requires tpm_limits")
	}
	if c.Features["end_user_budgets"] && (!c.Features["end_user_tracking"] || !(c.Features["budget_limits"] || c.Features["tpm_limits"])) {
		return errors.New("end_user_budgets requires end_user_tracking and budget_limits or tpm_limits")
	}
	if err := c.ValidateBudgetFallbackModels(c.Quotas.Policies); err != nil {
		return err
	}
	for _, p := range c.Quotas.Policies {
		if p.Subject == "end_user" && !p.Disabled && !c.Features["end_user_budgets"] {
			return fmt.Errorf("quota policy %q with subject end_user requires end_user_budgets", p.ID)
		}
		if p.Subject == QuotaGroupSubject && !p.Disabled && !c.Features["attribution_groups"] {
			return fmt.Errorf("quota policy %q with subject group requires attribution_groups", p.ID)
		}
		if p.Subject == TenantSubject && !p.Disabled && !c.Features["organizations"] {
			return fmt.Errorf("quota policy %q with subject tenant requires organizations", p.ID)
		}
		if p.Child != nil && !p.Disabled && !c.Features["hierarchical_quotas"] {
			return fmt.Errorf("quota policy %q with a child template requires hierarchical_quotas", p.ID)
		}
	}
	if c.Features["hierarchical_quotas"] && !c.Features["budget_limits"] && !c.Features["tpm_limits"] {
		return errors.New("hierarchical_quotas requires budget_limits or tpm_limits")
	}
	if c.Features["end_user_rate_limits"] && (!c.Features["rate_limits"] || !c.Features["end_user_tracking"]) {
		return errors.New("end_user_rate_limits requires rate_limits and end_user_tracking")
	}
	if c.Features["mcp_team_credentials"] && (!c.Features["mcp_execution"] || c.Storage.ProviderEncryptionKeyEnv == "") {
		return errors.New("mcp_team_credentials requires mcp_execution and the control-plane encryption key")
	}
	if c.Features["playground_images"] && !c.Features["playground"] {
		return errors.New("playground_images requires playground")
	}
	if c.Features["guardrail_compliance"] && (!c.Features["guardrails"] || !c.Features["playground"]) {
		return errors.New("guardrail_compliance requires guardrails and playground")
	}
	if c.Server.ResponseHeaders.StreamCost && !c.Server.ResponseHeaders.Cost {
		return errors.New("server.response_headers.stream_cost requires server.response_headers.cost")
	}
	if c.Server.ResponseHeaders.BodyCost && !c.Server.ResponseHeaders.Cost {
		return errors.New("server.response_headers.body_cost requires server.response_headers.cost")
	}
	if c.Features["request_guardrails"] && !c.Features["guardrails"] {
		return errors.New("request_guardrails requires guardrails")
	}
	if c.Features["playground_decision_media"] && !c.Features["playground_decisions"] {
		return errors.New("playground_decision_media requires playground_decisions")
	}
	if c.Features["playground_media"] && !c.Features["playground"] {
		return errors.New("playground_media requires playground")
	}
	for _, flag := range []string{"playground_agent_builder", "playground_decisions", "playground_parameters", "playground_message_cost", "playground_tools", "playground_stream_content", "playground_dialects", "playground_prompts", "playground_request_options", "playground_compare_turns", "playground_save_session", "playground_realtime", "playground_decision_media", "playground_cost_details"} {
		if c.Features[flag] && !c.Features["playground"] {
			return errors.New(flag + " requires playground")
		}
	}
	if c.Features["oidc_rp_logout"] && !c.Features["oidc_login"] {
		return errors.New("oidc_rp_logout requires oidc_login")
	}
	if c.Features["recycle_bin"] && (!c.Features["identity_management"] || !c.Features["ui"]) {
		return errors.New("recycle_bin requires identity_management and ui")
	}
	if c.Features["analytics_rollup_reads"] && !c.Features["analytics_rollups"] {
		return errors.New("analytics_rollup_reads requires analytics_rollups")
	}
	if c.Features["analytics_saved_views"] && !c.Features["usage_analytics"] {
		return errors.New("analytics_saved_views requires usage_analytics")
	}
	if c.Features["analytics_rollups"] && !c.Features["usage_analytics"] {
		return errors.New("analytics_rollups requires usage_analytics")
	}
	if c.Features["request_attempts"] && !c.Features["request_logs"] {
		return errors.New("request_attempts requires request_logs")
	}
	if c.Features["session_tracking"] && !c.Features["request_logs"] {
		return errors.New("session_tracking requires request_logs")
	}
	if c.Features["request_log_live_tail"] && !c.Features["request_logs"] {
		return errors.New("request_log_live_tail requires request_logs")
	}
	if c.Features["request_journey"] && !c.Features["request_logs"] {
		return errors.New("request_journey requires request_logs")
	}
	if c.Features["agent_sessions"] && !c.Features["session_tracking"] {
		return errors.New("agent_sessions requires session_tracking")
	}
	if c.Features["request_log_columns"] && !c.Features["request_logs"] {
		return errors.New("request_log_columns requires request_logs")
	}
	if c.Features["request_logs"] && (!c.Features["ui"] || !c.Features["usage_analytics"]) {
		return errors.New("request_logs requires ui and usage_analytics")
	}
	if c.Features["analytics_comparison"] && !c.Features["usage_analytics"] {
		return errors.New("analytics_comparison requires usage_analytics")
	}
	if c.Features["analytics_status_breakdown"] && !c.Features["usage_analytics"] {
		return errors.New("analytics_status_breakdown requires usage_analytics")
	}
	if c.Features["request_log_export"] && !c.Features["request_logs"] {
		return errors.New("request_log_export requires request_logs")
	}
	if c.Features["request_log_status_code"] && !c.Features["request_logs"] {
		return errors.New("request_log_status_code requires request_logs")
	}
	if c.Features["audit_explorer"] && !c.Features["ui"] {
		return errors.New("audit_explorer requires ui")
	}
	if c.Features["audit_export"] && !c.Features["audit_explorer"] {
		return errors.New("audit_export requires audit_explorer")
	}
	if (c.Features["provider_catalog"] || c.Features["api_access_catalog"]) && !c.Features["ui"] {
		return errors.New("console catalogs require ui")
	}
	if c.Features["advisory_cost_calculator"] && !c.Features["external_model_catalog"] {
		return errors.New("advisory_cost_calculator requires external_model_catalog")
	}
	if c.Features["public_model_hub"] && !c.Features["ui"] {
		return errors.New("public_model_hub requires ui")
	}
	if c.Features["catalog_onboarding"] && (!c.Features["external_model_catalog"] || !c.Features["admin_model_editor"]) {
		return errors.New("catalog_onboarding requires external_model_catalog and admin_model_editor")
	}
	if (c.Features["price_source_cost_map"] || c.Features["price_source_modelsdev"]) && !c.Features["automatic_price_catalog"] {
		return errors.New("price_source_cost_map and price_source_modelsdev require automatic_price_catalog")
	}
	if c.Features["automatic_price_catalog"] && !c.Features["external_model_catalog"] {
		return errors.New("automatic_price_catalog requires external_model_catalog")
	}
	if c.Features["catalog_review"] && !c.Features["automatic_price_catalog"] {
		return errors.New("catalog_review requires automatic_price_catalog")
	}
	if c.Features["authenticated_provider_catalog"] && !c.Features["external_model_catalog"] {
		return errors.New("authenticated_provider_catalog requires external_model_catalog")
	}
	if (c.Features["identity_management"] || c.Features["team_management"] || c.Features["endpoint_catalog"]) && !c.Features["ui"] {
		return errors.New("identity, team and endpoint features require ui")
	}
	if c.Features["identity_management"] && !c.Features["team_management"] {
		return errors.New("identity_management requires team_management")
	}
	if c.Features["rate_policy_management"] && (!c.Features["identity_management"] || !c.Features["team_management"]) {
		return errors.New("rate_policy_management requires identity_management and team_management")
	}
	if c.Features["key_deletion"] && !c.Features["identity_management"] {
		return errors.New("key_deletion requires identity_management")
	}
	if c.Features["team_deletion"] && !c.Features["team_management"] {
		return errors.New("team_deletion requires team_management")
	}
	if c.Features["setup_token"] {
		if !c.Features["ui"] || !c.Features["console_users"] || c.Admin.SetupTokenEnv == "" {
			return errors.New("setup_token requires ui, console_users and admin.setup_token_env")
		}
		// An unset variable leaves the feature idle; a set one must be a
		// secret worth guessing against, or the start stops here.
		if token := Secret(c.Admin.SetupTokenEnv); token != "" {
			if problem := SetupTokenProblem(token); problem != "" {
				return fmt.Errorf("setup token in %s is too weak: %s; generate a random value of %d characters or more, or unset the variable", c.Admin.SetupTokenEnv, problem, SetupTokenMinLength)
			}
		}
	}
	if c.FeatureRequested("ui") {
		if raw := Secret(c.Admin.TokenSHA256Env); raw != "" {
			hash, err := hex.DecodeString(raw)
			if err != nil || len(hash) != sha256.Size {
				return errors.New("ui admin token SHA-256 secret is invalid")
			}
		}
	}
	if c.Features["ui"] {
		var sessionKeyLength int
		if c.Admin.sessionKeys != nil {
			sessionKeyLength = len(c.SessionSigningKey())
		} else {
			sessionKeyLength = len(Secret(c.Admin.SessionKeyEnv))
		}
		if sessionKeyLength < 32 {
			return errors.New("ui session key must have at least 32 bytes")
		}
		// Refuse to start rather than lock the operator out of the console:
		// OIDC and SAML both sign in existing named users, so console_users
		// is the one prerequisite of every remaining method.
		if !c.Admin.TokenLoginEnabled() && !c.Features["console_users"] {
			return errors.New("admin.token_login: false leaves no way to sign in to the console: enable console_users (named users with personal tokens, optionally with oidc_login and admin.oidc or saml_login and admin.saml), or set admin.token_login: true")
		}
	}
	if err := validateLoginLockout(c.Admin.LoginLockout); err != nil {
		return err
	}
	if c.Features["admin_viewer"] {
		if !c.Features["ui"] || c.Admin.ViewerSHA256Env == "" {
			return errors.New("admin_viewer requires ui and viewer token hash env name")
		}
		viewerHash, err := hex.DecodeString(Secret(c.Admin.ViewerSHA256Env))
		adminHash, _ := hex.DecodeString(Secret(c.Admin.TokenSHA256Env))
		if err != nil || len(viewerHash) != sha256.Size || subtle.ConstantTimeCompare(viewerHash, adminHash) == 1 {
			return errors.New("admin_viewer requires a distinct SHA-256 viewer token")
		}
	}
	if c.Features["scim_groups"] && (!c.Features["scim"] || !c.Features["team_management"]) {
		return errors.New("scim_groups requires scim and team_management")
	}
	if c.Features["scim"] {
		if !c.Features["console_users"] || !c.Features["granular_rbac"] || c.Admin.SCIMSHA256Env == "" {
			return errors.New("scim requires console_users, granular_rbac and admin.scim_token_sha256_env")
		}
		scimHash, err := hex.DecodeString(Secret(c.Admin.SCIMSHA256Env))
		adminHash, _ := hex.DecodeString(Secret(c.Admin.TokenSHA256Env))
		viewerHash, _ := hex.DecodeString(Secret(c.Admin.ViewerSHA256Env))
		if err != nil || len(scimHash) != sha256.Size || subtle.ConstantTimeCompare(scimHash, adminHash) == 1 || subtle.ConstantTimeCompare(scimHash, viewerHash) == 1 {
			return errors.New("scim requires a distinct SHA-256 provisioning token")
		}
	}
	if err := c.ValidateOwnership(); err != nil {
		return err
	}
	if c.Features["identity_details"] && !c.Features["identity_inventory"] {
		return errors.New("identity_details requires identity_inventory")
	}
	if c.Features["identity_inventory"] && (!c.Features["ui"] || !c.Features["identity_management"] || !c.Features["team_management"] || !c.Features["console_users"]) {
		return errors.New("identity_inventory requires ui, identity_management, team_management and console_users")
	}
	if c.Features["granular_rbac"] && !c.Features["console_users"] {
		return errors.New("granular_rbac requires console_users")
	}
	if c.Features["console_users"] && !c.Features["ui"] {
		return errors.New("console_users requires ui")
	}
	if c.Features["team_scoped_console"] && (!c.Features["console_users"] || !c.Features["team_management"] || !c.Features["identity_management"] || !c.Features["usage_analytics"] || !c.Features["request_logs"]) {
		return errors.New("team_scoped_console requires console_users, team_management, identity_management, usage_analytics and request_logs")
	}
	if c.Features["team_admin_console"] && !c.Features["team_scoped_console"] {
		return errors.New("team_admin_console requires team_scoped_console")
	}
	if c.Features["user_invitations"] && !c.Features["console_users"] {
		return errors.New("user_invitations requires console_users")
	}
	if c.Features["user_bulk_management"] && !c.Features["user_invitations"] {
		return errors.New("user_bulk_management requires user_invitations")
	}
	if c.Features["membership_roles"] && !c.Features["team_admin_console"] {
		return errors.New("membership_roles requires team_admin_console")
	}
	if c.Features["team_policy_enforcement"] && (!c.Features["team_management"] || !c.Features["identity_management"]) {
		return errors.New("team_policy_enforcement requires team_management and identity_management")
	}
	if c.Features["team_policy_management"] && !c.Features["team_policy_enforcement"] {
		return errors.New("team_policy_management requires team_policy_enforcement")
	}
	if c.Features["quota_management"] || c.Features["budget_limits"] || c.Features["tpm_limits"] || c.Features["usage_tags"] || c.Features["usage_tag_management"] || c.Features["metadata_retention"] || c.Features["audit_retention"] || c.Features["legal_holds"] || c.Features["audit_tamper_evidence"] || c.Features["end_user_deletion"] || c.Features["prompt_registry"] || c.Features["plan_entitlements"] || c.Features["entitlement_management"] || c.Features["resilience_management"] || c.Features["price_book_management"] || c.Features["catalog_review"] || c.Features["fx_display"] || c.Features["usage_analytics"] || c.Features["audit_explorer"] || c.Features["admin_model_editor"] || c.Features["provider_management"] || c.Features["mcp_management"] || c.Features["feature_management"] || c.Features["rate_limits"] || c.Features["rate_policy_management"] || c.Features["identity_management"] || c.Features["team_management"] || c.Features["console_users"] {
		if Secret(c.Storage.DatabaseURLEnv) == "" {
			return c.Storage.DatabaseRequired()
		}
	}
	if c.Features["provider_management"] {
		if c.Storage.ProviderEncryptionKeyEnv == "" || !c.providerEncryptionKeyValid() {
			return errors.New("provider_management requires a 32-byte encryption key in hex or base64")
		}
	}
	if len(c.Providers) == 0 && len(c.Models) == 0 && (!c.FeatureRequested("provider_management") || !c.FeatureRequested("admin_model_editor")) {
		return errors.New("empty providers and models require features.provider_management and features.admin_model_editor")
	}
	if len(c.Providers) == 0 && !c.FeatureRequested("provider_management") {
		return errors.New("providers are required unless features.provider_management is enabled")
	}
	if len(c.Models) == 0 && !c.FeatureRequested("admin_model_editor") {
		return errors.New("models are required unless features.admin_model_editor is enabled")
	}
	keys, providers, models, mcp := map[string]bool{}, map[string]string{}, map[string]bool{}, map[string]bool{}
	vertex := map[string]bool{}
	for i := range c.Keys {
		k := &c.Keys[i]
		if k.ExpiresAt != nil && !ValidKeyExpiry(*k.ExpiresAt) {
			return errors.New("invalid bootstrap key expiration")
		}
		if k.ID == "" || k.Principal == "" || keys[k.ID] {
			return fmt.Errorf("invalid or duplicate key id %q", k.ID)
		}
		if !teamID.MatchString(k.Team) {
			return fmt.Errorf("keys[%d].team is required and must be a canonical team ID (key %q)", i, k.ID)
		}
		keys[k.ID] = true
		if !ValidKeyKind(k.Kind) {
			return fmt.Errorf("key %q has invalid kind", k.ID)
		}
		if k.SHA256Env != "" {
			value := Secret(k.SHA256Env)
			if k.SHA256 != "" && k.SHA256 != value {
				return fmt.Errorf("key %q: use sha256 or sha256_env", k.ID)
			}
			k.SHA256 = value
			if value == "" {
				// The variable is unset: the key is declared without a
				// credential and authenticates nothing until it is set
				// (KeysMissingCredential). A value that is set must be a digest.
				continue
			}
		}
		b, err := hex.DecodeString(k.SHA256)
		if err != nil || len(b) != sha256.Size {
			return fmt.Errorf("key %q requires a SHA-256 digest", k.ID)
		}
	}
	for _, p := range c.Providers {
		if p.ID == "" || providers[p.ID] != "" {
			return fmt.Errorf("invalid or duplicate provider id %q", p.ID)
		}
		providers[p.ID] = p.Protocol
		if !KnownProviderProtocol(p.Protocol) {
			return fmt.Errorf("provider %q: unsupported protocol %q", p.ID, p.Protocol)
		}
		if p.Protocol == "anthropic" && p.APIVersion != "" {
			if _, err := time.Parse("2006-01-02", p.APIVersion); err != nil {
				return fmt.Errorf("provider %q: invalid api_version", p.ID)
			}
		}
		if p.Protocol == "runway" && p.APIVersion != "2024-11-06" {
			return fmt.Errorf("provider %q: Runway requires api_version 2024-11-06", p.ID)
		}
		if p.Protocol != "anthropic" && p.Protocol != "runway" && p.APIVersion != "" {
			return fmt.Errorf("provider %q: api_version is only supported for anthropic and runway", p.ID)
		}
		if err := validURL(p.BaseURL); err != nil {
			return fmt.Errorf("provider %q: %w", p.ID, err)
		}
		if p.Protocol == "gemini" || p.Protocol == "systemone" || p.Protocol == "cloudflare_ai" || p.Protocol == "runway" || p.Protocol == "elevenlabs" || p.Protocol == "deepgram" || p.Protocol == "stability" || p.Protocol == "replicate" || p.Protocol == "fal" || p.Protocol == "bfl" || p.Protocol == ProtocolPolly || p.Protocol == ProtocolAzureSpeech {
			u, _ := url.Parse(p.BaseURL)
			if u.RawQuery != "" || u.Fragment != "" {
				return fmt.Errorf("provider %q: native base_url cannot contain query or fragment", p.ID)
			}
		}
		if p.APIKeyEnv != "" && !networkEnvName.MatchString(p.APIKeyEnv) {
			return errors.New("provider api_key_env must be an environment variable name, not a credential")
		}
		if _, known := providerPresets[p.Preset]; p.Preset != "" && !known {
			return fmt.Errorf("provider %q: unknown preset %q", p.ID, p.Preset)
		}
		if err := ValidateProviderAuth(p); err != nil {
			return err
		}
		if err := validateVertexGemini(p); err != nil {
			return err
		}
		if err := validateProviderBatch(p); err != nil {
			return err
		}
		vertex[p.ID] = p.VertexGemini()
		if err := validateProviderHeaders(p); err != nil {
			return err
		}
		if err := validateHTTPVersion(p); err != nil {
			return err
		}
		if p.Protocol == "oci" && p.AuthType() != "oci_api_key" {
			return fmt.Errorf("provider %q: oci needs auth oci_api_key", p.ID)
		}
		if p.Protocol == "watsonx" && p.AuthType() != "ibm_iam" {
			return fmt.Errorf("provider %q: watsonx needs auth ibm_iam", p.ID)
		}
		if p.Protocol == "sap_ai_core" && p.AuthType() != "oauth_client_credentials" {
			return fmt.Errorf("provider %q: sap_ai_core needs auth oauth_client_credentials", p.ID)
		}
		if p.Protocol == "sagemaker" {
			u, _ := url.Parse(p.BaseURL)
			if u == nil || u.Scheme != "https" || u.Path != "" && u.Path != "/" || sagemakerHost.FindStringSubmatch(u.Hostname()) == nil || p.AuthType() != "aws_sigv4" {
				return fmt.Errorf("provider %q: sagemaker needs base_url https://runtime.sagemaker.<region>.amazonaws.com and aws_sigv4", p.ID)
			}
		}
		if err := validateBedrockEndpoint(p); err != nil {
			return err
		}
		if err := validateSpeechProvider(p); err != nil {
			return err
		}
		if err := ValidateProviderCredentialPool(p, true); err != nil {
			return err
		}
		if !p.HasCredentialPool() && p.UsesStaticSecret() {
			secret := p.APIKey
			if secret == "" {
				secret = Secret(p.APIKeyEnv)
			}
			if secret == "" {
				// A named variable that is empty does not stop the start:
				// the provider is listed without a credential and requests
				// to it are refused (ProvidersMissingCredential). No
				// reference at all is still a configuration error.
				if p.APIKeyEnv == "" {
					return fmt.Errorf("provider %q: missing environment secret reference or value", p.ID)
				}
				continue
			}
			if !ValidProviderCredentialHeaderValue(secret) {
				return fmt.Errorf("provider %q: invalid credential header value", p.ID)
			}
		}
	}
	batchProviders := map[string]Provider{}
	for _, p := range c.Providers {
		batchProviders[p.ID] = p
	}
	for _, m := range c.Models {
		// An alias declares no targets or policies; validateModelAliases
		// checks the entry and what it points to once every ID is known.
		if m.IsAlias() {
			if m.ID == "" || models[m.ID] {
				return fmt.Errorf("invalid or duplicate model %q", m.ID)
			}
			models[m.ID] = true
			continue
		}
		if err := validateModelHub(m); err != nil {
			return err
		}
		if err := validateCodexModel(m); err != nil {
			return err
		}
		if err := validateStreamUsage(m); err != nil {
			return err
		}
		if err := validateModelStreamSettle(m); err != nil {
			return err
		}
		if err := validateModelBatch(m, batchProviders); err != nil {
			return err
		}
		if err := validateSpeech(m); err != nil {
			return err
		}
		if err := validateFileDefaults(m); err != nil {
			return err
		}
		if m.MaxRequestBodyMiB != 0 && !ValidRequestBodyMiB(m.MaxRequestBodyMiB) {
			return fmt.Errorf("model %q: max_request_body_mib must be %d-%d", m.ID, MinRequestBodyMiB, MaxRequestBodyMiB)
		}
		if IsWildcardAlias(m.ID) {
			for _, t := range m.Targets {
				if t.Model != "*" {
					return fmt.Errorf("wildcard model %q needs every target model to be \"*\"", m.ID)
				}
			}
		}
		if m.ID == "" || models[m.ID] || len(m.Targets) == 0 && m.AutoRoute == nil {
			return fmt.Errorf("invalid or duplicate model %q", m.ID)
		}
		models[m.ID] = true
		if err := validateInputModalities(m); err != nil {
			return err
		}
		seen := map[string]bool{}
		for _, capability := range m.Capabilities {
			if !Capabilities[capability] || seen[capability] {
				return fmt.Errorf("model %q has invalid or duplicate capability %q", m.ID, capability)
			}
			seen[capability] = true
		}
		// The GenerateContent route carries the alias in its path, on every
		// protocol that serves it.
		if m.Supports("generate_content") && !geminiModelID.MatchString(m.ID) {
			return fmt.Errorf("model %q: generate_content needs an alias of letters, digits, dot, dash or underscore", m.ID)
		}
		// A fine-tuning job is stateful and lives at one provider: it goes to
		// the first target, which must speak the OpenAI fine-tuning API.
		if m.Supports("fine_tuning") && len(m.Targets) > 0 && providers[m.Targets[0].Provider] != "openai" {
			return fmt.Errorf("model %q: fine_tuning needs an OpenAI-protocol first target", m.ID)
		}
		for _, t := range m.Targets {
			if err := ValidateTargetWhen(t.When); err != nil {
				return err
			}
			if providers[t.Provider] == "" || t.Model == "" {
				return fmt.Errorf("model %q has invalid target", m.ID)
			}
			// Passthrough has its own opaque policy and no native adapter.
			if m.Supports("passthrough") {
				continue
			}
			protocol := providers[t.Provider]
			if protocol == "runway" && (len(m.Capabilities) != 1 || !m.Supports("video") || len(m.Targets) != 1 || m.Retry != nil || m.Cache != nil || t.Model != "gen4.5" || t.Paths["video"] != "/text_to_video") {
				return fmt.Errorf("model %q: Runway requires a single gen4.5 video target at /text_to_video without retry/cache", m.ID)
			}
			// Anthropic serves its native Messages route or, translated, Chat
			// Completions, Responses or GenerateContent;
			// one capability per alias.
			if (protocol == "anthropic" && (len(m.Capabilities) != 1 || !(m.Supports("messages") || m.Supports("chat") || translatedIngress(m)))) ||
				// Gemini serves its native GenerateContent route or, translated,
				// Chat Completions, Messages or Responses;
				// one capability per alias.
				// Vertex AI also serves embeddings (:predict).
				(protocol == "gemini" && (!geminiModelID.MatchString(t.Model) || !(len(m.Capabilities) == 0 || (len(m.Capabilities) == 1 && m.Supports("chat")) || translatedIngress(m) || (len(m.Capabilities) == 1 && m.Supports("embeddings") && vertex[t.Provider]) || (len(m.Capabilities) == 1 && m.Supports("audio_speech") && !vertex[t.Provider]) || (len(m.Capabilities) == 1 && m.Supports("gemini_decisions") && !vertex[t.Provider]) || (len(m.Capabilities) == 1 && m.Supports("interactions") && !vertex[t.Provider])))) ||
				// The Interactions API is served by the Gemini API alone:
				// Vertex AI has no such route, and no other protocol has an
				// equivalent to translate to. One capability per alias.
				(m.Supports("interactions") && (protocol != "gemini" || vertex[t.Provider] || len(m.Capabilities) != 1)) ||
				// The Gemini Decisions API is served by the Gemini API
				// alone (Vertex AI announced it as coming), one capability per alias.
				(m.Supports("gemini_decisions") && (protocol != "gemini" || vertex[t.Provider] || len(m.Capabilities) != 1)) ||
				((protocol == "systemone" || protocol == "cloudflare_ai") && !decisionCapabilities(m)) ||
				(protocol == "bedrock" && !(len(m.Capabilities) == 0 || (len(m.Capabilities) == 1 && m.Supports("chat")) || translatedIngress(m) || (len(m.Capabilities) == 1 && m.Supports("embeddings") && BedrockEmbeddingFamily(t.Model) != ""))) ||
				// Cohere v2: translated chat, /embed and its own
				// /rerank, one capability per alias; Messages, Responses and
				// GenerateContent through the canonical chat format.
				(protocol == "cohere" && !(len(m.Capabilities) == 0 || translatedIngress(m) || (len(m.Capabilities) == 1 && (m.Supports("chat") || m.Supports("embeddings") || m.Supports("rerank"))))) ||
				// ElevenLabs serves text to speech only.
				(protocol == "elevenlabs" && !(len(m.Capabilities) == 1 && m.Supports("audio_speech"))) ||
				// Amazon Polly and Azure AI Speech serve text to speech
				// only; a Polly target's model is the engine.
				((protocol == ProtocolPolly || protocol == ProtocolAzureSpeech) && !(len(m.Capabilities) == 1 && m.Supports("audio_speech"))) ||
				(protocol == ProtocolPolly && !slices.Contains(PollyEngines, t.Model)) ||
				// Deepgram serves transcription only.
				(protocol == "deepgram" && !(len(m.Capabilities) == 1 && m.Supports("audio_transcriptions"))) ||
				// Stability AI serves image generation only.
				(protocol == "stability" && !(len(m.Capabilities) == 1 && m.Supports("images"))) ||
				// Replicate serves image generation only.
				(protocol == "replicate" && !(len(m.Capabilities) == 1 && m.Supports("images"))) ||
				// Fal serves image generation only.
				(protocol == "fal" && !(len(m.Capabilities) == 1 && m.Supports("images"))) ||
				// Black Forest Labs serves image generation only.
				(protocol == "bfl" && !(len(m.Capabilities) == 1 && m.Supports("images"))) ||
				// OCI Generative AI serves chat only.
				(protocol == "oci" && !(len(m.Capabilities) == 0 || (len(m.Capabilities) == 1 && m.Supports("chat")))) ||
				// SageMaker endpoints serve chat only.
				(protocol == "sagemaker" && !(len(m.Capabilities) == 0 || (len(m.Capabilities) == 1 && m.Supports("chat")))) ||
				// SAP AI Core orchestration and Triton's generate extension
				// serve chat only; watsonx.ai chat or embeddings.
				((protocol == "sap_ai_core" || protocol == "triton") && !(len(m.Capabilities) == 0 || (len(m.Capabilities) == 1 && m.Supports("chat")))) ||
				(protocol == "watsonx" && !(len(m.Capabilities) == 0 || (len(m.Capabilities) == 1 && (m.Supports("chat") || m.Supports("embeddings"))))) ||
				// Messages and GenerateContent reach an OpenAI target through
				// the canonical chat format.
				(protocol == "openai" && m.Supports("systemone") && !decisionCapabilities(m)) {
				return fmt.Errorf("model %q target %q has incompatible protocol capabilities", m.ID, t.Provider)
			}
			if err := validateTargetAPI(m, t, protocol); err != nil {
				return err
			}
			if err := validatePromptCache(m, t, protocol); err != nil {
				return err
			}
			if err := validateTargetResponseModels(m, t); err != nil {
				return err
			}
			if err := validateContextWindow(m, t); err != nil {
				return err
			}
			if protocol == "cloudflare_ai" && t.Model != "clef" && t.Model != "clef-flash" && t.Model != "clef-omni" {
				return fmt.Errorf("model %q target %q requires clef, clef-flash or clef-omni", m.ID, t.Provider)
			}
			if (protocol == "gemini" || protocol == "cloudflare_ai" || protocol == "sagemaker" || protocol == "oci" || protocol == "watsonx" || protocol == "sap_ai_core" || protocol == "triton") && len(t.Paths) > 0 {
				return fmt.Errorf("model %q target %q cannot override generated paths", m.ID, t.Provider)
			}
			for capability, path := range t.Paths {
				if !Capabilities[capability] || !m.Supports(capability) || !strings.HasPrefix(path, "/") || strings.HasPrefix(path, "//") || strings.Contains(path, "..") || strings.ContainsAny(path, "?#\\") {
					return fmt.Errorf("model %q has invalid path for %q", m.ID, capability)
				}
			}
			for _, capability := range []string{"video", "rerank"} {
				if m.Supports(capability) && t.Paths[capability] == "" {
					return fmt.Errorf("model %q target %q requires path for %q", m.ID, t.Provider, capability)
				}
			}
		}
	}
	if err := c.validateRoutingModes(); err != nil {
		return err
	}
	if err := c.PublicHub.Validate(); err != nil {
		return err
	}
	if err := c.validateAgents(); err != nil {
		return err
	}
	if err := c.validateBranding(); err != nil {
		return err
	}
	if err := c.DocsSite.Validate(); err != nil {
		return err
	}
	if err := c.Security.ManagedKeyCachePolicy().Validate(); err != nil {
		return err
	}
	if err := c.Security.ProviderErrorPolicy().Validate(); err != nil {
		return err
	}
	if err := c.validateEventWebhooks(); err != nil {
		return err
	}
	if err := c.validateAlerting(); err != nil {
		return err
	}
	if err := c.validateGuardrails(models); err != nil {
		return err
	}
	if err := c.ValidateAskAI(); err != nil {
		return err
	}
	if err := c.ValidateAccessGroups(models); err != nil {
		return err
	}
	if err := c.validateOrganizations(models); err != nil {
		return err
	}
	if err := c.validateAttributionRequirements(); err != nil {
		return err
	}
	for _, k := range c.Keys {
		if k.CacheGroup != "" && !ValidCacheGroup(k.CacheGroup) {
			return fmt.Errorf("key %q: cache_group must be %s", k.ID, CacheGroupRule)
		}
		if err := validateKeyStreamSettle(k); err != nil {
			return err
		}
		for _, m := range k.AllowedModels {
			if _, viaWildcard := c.resolveDeclaredModel(m); m != "*" && !models[m] && !c.KnownGroupRef(m) && !viaWildcard {
				return fmt.Errorf("key %q references unknown model %q", k.ID, m)
			}
		}
	}
	policyTeams := map[string]bool{}
	validPolicyScope := func(scope string) bool {
		if scope == "route:models" || scope == "mcp:read" || scope == "mcp:execute" || scope == "vector_store:read" || scope == "vector_store:write" || scope == "scores:write" || scope == "evals:read" || scope == "evals:write" || scope == "prompts:read" || scope == "prompts:render" || scope == "batches:write" || scope == "agents:invoke" || scope == "skills:install" || scope == "traces:write" || scope == "traces:read" || scope == "evaluations:read" || scope == "evaluators:read" || scope == "evaluators:write" || scope == "reviews:read" || scope == "reviews:write" {
			return true
		}
		return strings.HasPrefix(scope, "route:") && Capabilities[strings.TrimPrefix(scope, "route:")]
	}
	for _, p := range c.TeamPolicies {
		if !teamID.MatchString(p.Team) || policyTeams[p.Team] || len(p.AllowedModels) > 100 || len(p.Scopes) > 16 {
			return fmt.Errorf("invalid or duplicate team policy %q", p.Team)
		}
		policyTeams[p.Team] = true
		seen := map[string]bool{}
		for _, model := range p.AllowedModels {
			if (!models[model] && !c.KnownGroupRef(model)) || seen["model:"+model] {
				return fmt.Errorf("team policy %q has unknown or duplicate model %q", p.Team, model)
			}
			seen["model:"+model] = true
		}
		for _, scope := range p.Scopes {
			if !validPolicyScope(scope) || seen["scope:"+scope] {
				return fmt.Errorf("team policy %q has invalid or duplicate scope %q", p.Team, scope)
			}
			seen["scope:"+scope] = true
		}
		if err := c.RoutingHelperGap(p.AllowedModels, p.Scopes); err != nil {
			return fmt.Errorf("team policy %q %w", p.Team, err)
		}
	}
	for _, s := range c.MCP {
		if s.ID == "" || s.Name == "" || len(s.Name) > 128 || strings.ContainsAny(s.Name, "\r\n\x00") || mcp[s.ID] {
			return fmt.Errorf("invalid or duplicate MCP server %q", s.ID)
		}
		mcp[s.ID] = true
		if !ValidMCPTransport(s.Transport) {
			return fmt.Errorf("MCP server %q: unsupported transport", s.ID)
		}
		if err := validURL(s.URL); err != nil {
			return fmt.Errorf("MCP server %q: %w", s.ID, err)
		}
		if len(s.Scopes) > 16 {
			return fmt.Errorf("MCP server %q: too many scopes", s.ID)
		}
		seenScopes := map[string]bool{}
		for _, scope := range s.Scopes {
			if len(scope) == 0 || len(scope) > 64 || strings.ContainsAny(scope, " \t\r\n\x00") || seenScopes[scope] || (strings.HasPrefix(scope, "team:") && !teamID.MatchString(strings.TrimPrefix(scope, "team:"))) {
				return fmt.Errorf("MCP server %q: invalid or duplicate scope", s.ID)
			}
			if IsGroupRef(scope) && !c.KnownGroupRef(scope) {
				return fmt.Errorf("MCP server %q requires unknown access group %q", s.ID, scope)
			}
			seenScopes[scope] = true
		}
	}
	if err := c.ValidateRatePolicies(); err != nil {
		return err
	}

	priceIDs := map[string]bool{}
	if len(c.PriceBook) > 10_000 {
		return errors.New("price_book exceeds 10000 entries")
	}
	for _, p := range c.PriceBook {
		id := p.ProviderID + "\x00" + p.ModelID
		if !priceProviderID.MatchString(p.ProviderID) || len(p.ModelID) == 0 || len(p.ModelID) > 200 || strings.ContainsAny(p.ModelID, " \t\r\n\x00") || priceIDs[id] {
			return fmt.Errorf("invalid or duplicate price_book entry for %q/%q", p.ProviderID, p.ModelID)
		}
		priceIDs[id] = true
		switch {
		case p.Unit == "" && p.UnitPrice != "":
			return fmt.Errorf("price_book %q/%q: unit_price requires a media unit", p.ProviderID, p.ModelID)
		case p.Unit == "" && (!priceDecimal.MatchString(p.InputPerMillion) || !priceDecimal.MatchString(p.OutputPerMillion)):
			return fmt.Errorf("price_book %q/%q requires nonnegative decimal USD rates per million text tokens", p.ProviderID, p.ModelID)
		case p.Unit != "" && !manualMediaUnit(p.Unit):
			return fmt.Errorf("price_book %q/%q: unit must be one of per_image, per_character, per_audio_second or per_video_second", p.ProviderID, p.ModelID)
		case p.Unit != "" && !priceDecimal.MatchString(p.UnitPrice):
			return fmt.Errorf("price_book %q/%q requires a nonnegative decimal USD unit_price for its media unit", p.ProviderID, p.ModelID)
		case p.Unit != "" && (p.InputPerMillion != "" || p.OutputPerMillion != "" || len(p.ServiceTiers) > 0):
			// One entry prices one unit: a media price has no text rates or tiers.
			return fmt.Errorf("price_book %q/%q: a media unit price takes no text rates or service tiers", p.ProviderID, p.ModelID)
		}
		if err := validateManualTiers(p.ServiceTiers); err != nil {
			return fmt.Errorf("price_book %q/%q: %w", p.ProviderID, p.ModelID, err)
		}
		if _, err := time.Parse(time.RFC3339, p.EffectiveFrom); err != nil {
			return fmt.Errorf("price_book %q/%q requires effective_from RFC3339", p.ProviderID, p.ModelID)
		}
		u, err := url.Parse(p.SourceURL)
		if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return fmt.Errorf("price_book %q/%q requires a public HTTPS source_url without credentials or query", p.ProviderID, p.ModelID)
		}
	}
	if installCredentials {
		if err := c.CaptureProviderKeyring(); err != nil {
			return err
		}
	} else if err := c.ValidateProviderKeyring(); err != nil {
		return err
	}
	if installCredentials {
		if err := c.CaptureSessionKeyring(); err != nil {
			return err
		}
	} else if err := c.ValidateSessionKeyring(); err != nil {
		return err
	}
	return nil
}

// A native decision target may opt in to both public contracts. Availability
// is checked per request, so disabling translation preserves latent aliases.
func decisionCapabilities(m Model) bool {
	if len(m.Capabilities) == 0 {
		return false
	}
	for _, c := range m.Capabilities {
		if c != "decisions" && c != "systemone" {
			return false
		}
	}
	return true
}

// validateBedrockEndpoint keeps a Bedrock credential on AWS unless the
// operator chose another endpoint in the YAML. The SigV4
// signature and the Bedrock API key both travel with the request, and a
// signed request can be replayed to AWS for minutes, so a custom endpoint is
// an explicit flag, https unless allow_insecure_http says otherwise (and then
// only to a local host, as validURL already requires), and never takes a
// query, fragment or user info that could smuggle a second destination.
func validateBedrockEndpoint(p Provider) error {
	if p.Protocol != "bedrock" {
		if p.CustomEndpoint || p.AllowInsecureHTTP {
			return fmt.Errorf("provider %q: custom_endpoint and allow_insecure_http are bedrock options", p.ID)
		}
		return nil
	}
	u, _ := url.Parse(p.BaseURL)
	if p.AuthType() != "aws_sigv4" && p.AuthType() != "bearer" {
		return fmt.Errorf("provider %q: bedrock needs aws_sigv4 or a Bedrock API key", p.ID)
	}
	if p.AllowInsecureHTTP && !p.CustomEndpoint {
		return fmt.Errorf("provider %q: allow_insecure_http needs custom_endpoint", p.ID)
	}
	if !p.CustomEndpoint {
		if u == nil || u.Scheme != "https" || u.Path != "" && u.Path != "/" || awsHost.FindStringSubmatch(u.Hostname()) == nil {
			return fmt.Errorf("provider %q: bedrock needs base_url https://bedrock-runtime.<region>.amazonaws.com, or custom_endpoint: true for another host", p.ID)
		}
		return nil
	}
	if u == nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(u.Path, "..") || strings.Contains(u.Path, "//") {
		return fmt.Errorf("provider %q: custom_endpoint needs an absolute base_url without user info, query or fragment", p.ID)
	}
	// A metadata or link-local address would hand the signed request to the
	// instance's own credential service (F-013).
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if ip := net.ParseIP(host); (ip != nil && (ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() || ip.Equal(net.ParseIP("fd00:ec2::254")))) ||
		host == "metadata" || host == "metadata.google.internal" || host == "metadata.goog" || host == "instance-data" || strings.HasSuffix(host, ".internal") && strings.HasPrefix(host, "metadata") {
		return fmt.Errorf("provider %q: custom_endpoint cannot be a link-local or cloud metadata address", p.ID)
	}
	switch u.Scheme {
	case "https":
	case "http":
		if !p.AllowInsecureHTTP {
			return fmt.Errorf("provider %q: custom_endpoint must be https; allow_insecure_http accepts http for local tests and mocks", p.ID)
		}
	default:
		return fmt.Errorf("provider %q: custom_endpoint must be https", p.ID)
	}
	return nil
}

// validateTargetAPI checks the OpenAI wire API of a target: only
// the openai protocol has two, and only text-generation aliases use it.
func validateTargetAPI(m Model, t Target, protocol string) error {
	if t.API == "" {
		return nil
	}
	if protocol != "openai" {
		return fmt.Errorf("model %q target %q: api is an openai-protocol option", m.ID, t.Provider)
	}
	if t.API != TargetAPIChatCompletions && t.API != TargetAPIResponses && t.API != TargetAPIAuto {
		return fmt.Errorf("model %q target %q: api must be chat_completions, responses or auto", m.ID, t.Provider)
	}
	for _, capability := range m.Capabilities {
		if capability != "chat" && capability != "messages" && capability != "responses" && capability != "generate_content" {
			return fmt.Errorf("model %q target %q: api applies only to chat, messages, responses and generate_content aliases", m.ID, t.Provider)
		}
	}
	return nil
}

func validURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return errors.New("invalid URL")
	}
	if u.Scheme == "http" && u.Hostname() != "localhost" && u.Hostname() != "127.0.0.1" && u.Hostname() != "host.docker.internal" {
		return errors.New("HTTP is allowed only for local endpoints")
	}
	return nil
}
