package controlrepo

import (
	"context"
	"github.com/m7gtw/gateway/internal/config"
)

// Reader returns one coherent version and complete typed snapshot.
type Reader interface {
	ControlSnapshot(context.Context) (Snapshot, error)
}

// Repository preserves the existing named operations; it exposes no SQL or generic writer.
type Repository interface {
	Reader
	SetFeatureOverride(ctx context.Context, id string, enabled *bool, expectedVersion int64, requestID string) (int64, error)
	UpsertProvider(ctx context.Context, provider config.Provider, ciphertext []byte, expectedVersion int64, requestID string) (int64, error)
	DeleteProviderOverride(ctx context.Context, id string, expectedVersion int64, requestID string) (int64, error)
	UpsertMCP(ctx context.Context, server config.MCPServer, expectedVersion int64, requestID string) (int64, error)
	DeleteMCPOverride(ctx context.Context, id string, expectedVersion int64, requestID string) (int64, error)
	UpsertModel(ctx context.Context, model config.Model, expectedVersion int64, requestID string) (int64, error)
	DeleteModelOverride(ctx context.Context, id string, expectedVersion int64, removeAlias bool, requestID string) (int64, error)
	SetBootSettings(ctx context.Context, value *config.HTTPBootPolicy, expected int64, requestID string) (int64, error)
	SetDatabaseSettings(ctx context.Context, value *config.DatabaseStepBounds, expected int64, requestID string) (int64, error)
	SetLogDestinationPolicy(ctx context.Context, value *config.LogDestinationPolicy, expected int64, requestID string) (int64, error)
	SetRealtimePolicy(ctx context.Context, value *config.RealtimePolicy, expected int64, requestID string) (int64, error)
	SetAskAISettings(ctx context.Context, value *config.AskAISettings, expected int64, requestID string) (int64, error)
	SetLogging(ctx context.Context, value *string, expected int64, requestID string) (int64, error)
	SetLicense(ctx context.Context, cipher *[]byte, expected int64, requestID string) (int64, error)
	SetCostAdjustments(ctx context.Context, value *config.CostAdjustments, expected int64, requestID string) (int64, error)
	SetUsageTagPolicy(ctx context.Context, policy config.UsageTagPolicy, override bool, expected int64, requestID string) (int64, error)
	UpsertRatePolicy(ctx context.Context, policy config.RatePolicy, expectedVersion int64, requestID string) (int64, error)
	DeleteRatePolicyOverride(ctx context.Context, id string, expectedVersion int64, requestID string) (int64, error)
	SetPriceBook(ctx context.Context, prices []config.ManualPrice, override bool, expected int64, requestID string) (int64, error)
	SetStreamClocks(ctx context.Context, value *config.StreamTimeouts, expected int64, requestID string) (int64, error)
	SetResiliency(ctx context.Context, value *config.ResiliencyConfig, expected int64, requestID string) (int64, error)
	SetCacheBackend(ctx context.Context, record *CacheBackendRecord, expected int64, requestID string) (int64, error)
	UpsertAccessGroup(ctx context.Context, group config.AccessGroup, expectedVersion int64, requestID string) (int64, error)
	DeleteAccessGroupOverride(ctx context.Context, id string, removesGroup bool, expectedVersion int64, requestID string) (int64, error)
	SetBranding(ctx context.Context, b *config.Branding, expected int64, requestID string) (int64, error)
	SetLocalInference(ctx context.Context, pools *[]config.LocalInferencePool, expected int64, requestID string) (int64, error)
	UpsertAlertChannel(ctx context.Context, r AlertChannelRecord, keepSecret bool, expected int64, requestID string) (int64, error)
	DeleteAlertChannelOverride(ctx context.Context, id string, expected int64, requestID string) (int64, error)
	UpsertGuardrail(ctx context.Context, g config.Guardrail, expected int64, requestID string) (int64, error)
	DeleteGuardrailOverride(ctx context.Context, id string, expected int64, requestID string) (int64, error)
	UpsertGuardrailPolicies(ctx context.Context, policies []config.GuardrailPolicy, guardrails []config.Guardrail, expected int64, requestID string) (int64, error)
	DeleteGuardrailPolicyOverride(ctx context.Context, id string, expected int64, requestID string) (int64, error)
	UpsertAgent(ctx context.Context, a config.Agent, expected int64, requestID string) (int64, error)
	DeleteAgentOverride(ctx context.Context, id string, expected int64, requestID string) (int64, error)
	SetPanic(ctx context.Context, engaged bool, reason, actor, requestID string) (int64, PanicState, error)
	GroupReferences(ctx context.Context, ref string) (int64, int64, error)
	RateSubjectExists(ctx context.Context, subject, id string) (bool, error)
	PriceBookHistory(ctx context.Context, before int64, limit int) ([]PriceRevision, error)
	PriceBookRevision(ctx context.Context, version int64) (PriceBookRevision, error)
	CacheBackendCurrent(ctx context.Context) (*CacheBackendRecord, error)
	AlertChannelSecrets(ctx context.Context, id string) (*AlertChannelRecord, error)
}

// Validator distinguishes historical reads from prospective typed mutations.
// A nil previous snapshot is a read; mutation inputs must be independently owned.
type Validator func(previous *Snapshot, proposed Snapshot) error
