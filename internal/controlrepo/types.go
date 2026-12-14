// Package controlrepo defines typed, engine-neutral control-plane contracts.
package controlrepo

import (
	"encoding/json"
	"github.com/m7gtw/gateway/internal/config"
	"time"
)

type ProviderOverride struct {
	CredentialSecrets map[string][]byte

	Provider config.Provider
	Secret   []byte
}

type OIDCProviderSnapshot struct {
	BaseFingerprint string
	Overrides       map[string]config.OIDCProviderPolicy
}

type FederatedMFASnapshot struct{ Override *[]config.FederatedMFAPolicy }

type Snapshot struct {
	FederatedMFA    *FederatedMFASnapshot
	OIDCProviders   *OIDCProviderSnapshot
	KeySecurity     *config.KeySecurityPolicyOverride
	ManagedKeyCache *config.ManagedKeyCacheOverride
	LocalMFA        *config.LocalMFAOverride
	SAML            *config.SAMLSettings
	BootSettings    *config.HTTPBootPolicy
	// DatabaseStepBounds is the console override of the database step
	// bounds, adopted at the next restart. DatabaseStepBoundsIgnored says a
	// stored override did not validate here (a later release widened a
	// range, say): it is left out, the YAML applies, and the rest of the
	// snapshot still applies.
	DatabaseStepBounds        *config.DatabaseStepBounds
	DatabaseStepBoundsIgnored bool
	LogDestinationPolicy      *config.LogDestinationPolicy
	ModelRegistry             *config.ModelRegistryPolicy
	ModelRankings             *config.ModelRankingsPolicy
	// SpanStore is the span store's runtime policy override.
	SpanStore *config.SpanStorePolicy
	// OTLPIngest is the OTLP ingest policy override.
	OTLPIngest *config.OTLPIngestPolicy
	// MCPApps is the runtime policy of mcp_execution.apps.
	MCPApps *config.MCPAppsPolicy
	// ManagementMCP is the runtime policy of management_mcp.
	ManagementMCP *config.ManagementMCPPolicy
	// Artifacts is the runtime policy of artifacts.
	Artifacts *config.ArtifactsPolicy
	// ResponseHeaders is the runtime policy of server.response_headers.
	ResponseHeaders *config.ResponseHeadersPolicy
	RealtimePolicy  *config.RealtimePolicy
	// AskAI is m7 ai's model settings override.
	AskAI             *config.AskAISettings
	LoggingLevel      *string
	LicenseCiphertext *[]byte
	CostAdjustments   *config.CostAdjustments
	UsageTags         *config.UsageTagPolicy
	PublicHub         *config.PublicHubListings
	Version           int64
	Models            map[string]config.Model
	Providers         map[string]ProviderOverride
	MCP               map[string]config.MCPServer
	Features          map[string]bool
	RatePolicies      map[string]config.RatePolicy
	PriceBook         *[]config.ManualPrice
	// CatalogArchive is the approved catalog archive in effect and
	// scheduled (catalog_review); nil when the store has none.
	CatalogArchive []config.CatalogApproval
	StreamClocks   *config.StreamTimeouts
	Resiliency     *config.ResiliencyConfig
	CacheBackend   *CacheBackendRecord
	AccessGroups   map[string]config.AccessGroup
	Branding       *config.Branding
	// LocalInference is the pool list written through the admin API;
	// nil when the YAML's own list is in force.
	LocalInference *[]config.LocalInferencePool
	AlertChannels  map[string]config.AlertChannel
	Guardrails     map[string]config.Guardrail
	Policies       map[string]config.GuardrailPolicy
	Agents         map[string]config.Agent
	Panic          PanicState
}

type CacheBackendRecord struct {
	Body          json.RawMessage
	URLCiphertext []byte
	KeyCiphertext []byte
}

type PanicState struct {
	Engaged bool      `json:"engaged"`
	Reason  string    `json:"reason"`
	Actor   string    `json:"actor"`
	At      time.Time `json:"at"`
}

type AlertChannelRecord struct {
	Channel          config.AlertChannel
	URLCiphertext    []byte
	SecretCiphertext []byte
	// PreviousSecretCiphertext and PreviousSecretUntil are read back while a
	// rotated signing secret still overlaps its replacement; an
	// expired overlap reads as nil.
	PreviousSecretCiphertext []byte
	PreviousSecretUntil      *time.Time
	// RotateSecret, on a write with a new SecretCiphertext, keeps the stored
	// secret as the previous one for RotateOverlap (database clock).
	// EndOverlap drops a previous secret now. Any other change of the
	// signing secret also drops it.
	RotateSecret  bool
	RotateOverlap time.Duration
	EndOverlap    bool
}

type PriceRevision struct {
	Version   int64     `json:"version"`
	At        time.Time `json:"at"`
	Actor     string    `json:"actor"`
	RequestID string    `json:"request_id"`
	Source    string    `json:"source"`
	Entries   int       `json:"entry_count"`
}

type PriceBookRevision struct {
	PriceRevision
	Prices []config.ManualPrice `json:"prices"`
}
