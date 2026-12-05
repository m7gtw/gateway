package quotarepo

import (
	"context"
	"github.com/m7gtw/gateway/internal/config"
	"time"
)

// Repository is the current named financial contract, without driver transactions or a generic writer.
type Repository interface {
	AcknowledgeQuotaAlert(ctx context.Context, id, request string) error
	AdmitRPM(ctx context.Context, policies []config.RatePolicy) error
	AdoptQuotaBase(ctx context.Context, base config.QuotaConfig, version int64, fingerprint, requestID string) (int64, error)
	ArchiveQuotaLedger(ctx context.Context, in QuotaLedgerRetention, confirmation, request string) (QuotaLedgerRetention, error)
	BindQuotaVideoReservation(ctx context.Context, j QuotaVideoJob, reservation string) (QuotaVideoJob, error)
	ClaimQuotaVideo(ctx context.Context, id, key, team, lease string, version int64) (QuotaVideoJob, error)
	CreateQuotaVideoIntent(ctx context.Context, j QuotaVideoJob, idem, requestHash string) (QuotaVideoJob, bool, error)
	CurrentRPM(ctx context.Context, policies []config.RatePolicy) (RatePolicyStatus, error)
	DeleteQuotaPolicy(ctx context.Context, base config.QuotaConfig, id string, version int64, fingerprint, requestID string) (int64, error)
	ImportQuotaBilling(ctx context.Context, v config.QuotaBillingImport, expected int64, requestID string) (QuotaFinanceImportResult, error)
	PruneQuotaCounters(ctx context.Context) (int64, error)
	PruneRPM(ctx context.Context) error
	QuotaAccounts(ctx context.Context) ([]QuotaAccount, error)
	QuotaAlert(ctx context.Context, id string) (QuotaAlert, error)
	QuotaAlerts(ctx context.Context, limit, offset int) ([]QuotaAlert, error)
	QuotaApplies(ctx context.Context, base config.QuotaConfig, a QuotaAdmission) (bool, error)
	QuotaAttributions(ctx context.Context) ([]QuotaAttribution, error)
	QuotaCatalog(ctx context.Context, base config.QuotaConfig) (QuotaCatalog, error)
	QuotaFinanceEvidence(ctx context.Context, id string) (map[string]any, error)
	QuotaFinanceReport(ctx context.Context, importID string, limit, offset int) (map[string]any, error)
	QuotaLedger(ctx context.Context, limit, offset int) ([]QuotaReservation, error)
	QuotaLedgerArchive(ctx context.Context, limit, offset int) ([]map[string]any, error)
	QuotaLedgerRetention(ctx context.Context, days, limit int) (QuotaLedgerRetention, error)
	QuotaMeasurement(ctx context.Context, id string) (QuotaMeasurement, string, error)
	QuotaStatus(ctx context.Context, base config.QuotaConfig, tpm, budget bool) (QuotaStatus, error)
	QuotaSubjectExists(ctx context.Context, subject, id string) (bool, error)
	QuotaVideoJob(ctx context.Context, id, key, team string) (QuotaVideoJob, error)
	QuotaVideoJobs(ctx context.Context, key, team string, models []string, limit, offset int) ([]QuotaVideoJob, error)
	ReconcileQuotaCharge(ctx context.Context, in QuotaChargeReconcileInput, request string) (map[string]any, error)
	ReconcileQuotaReservation(ctx context.Context, in QuotaReconcileInput, requestID string) (QuotaReconcileResult, error)
	RecordQuotaMeasurement(ctx context.Context, id string, input, output *int64, unit string, count *int64, responseModel ...string) error
	RecordQuotaProviderReceipt(ctx context.Context, id, native string) error
	RecordQuotaTokenMeasurement(ctx context.Context, id string, t config.QuotaTokens, unit string, count *int64, responseModel ...string) error
	ReplaceQuotaRates(ctx context.Context, base config.QuotaConfig, rates []config.QuotaRate, version int64, fingerprint, requestID string) (int64, error)
	ReplaceQuotaSettings(ctx context.Context, base config.QuotaConfig, settings config.QuotaSettings, version int64, fingerprint, requestID string) (int64, error)
	ReserveQuota(ctx context.Context, base config.QuotaConfig, a QuotaAdmission) (*QuotaReservation, error)
	RevertQuotaRates(ctx context.Context, base config.QuotaConfig, version int64, fingerprint, requestID string) (int64, error)
	RevertQuotaSettings(ctx context.Context, base config.QuotaConfig, version int64, fingerprint, requestID string) (int64, error)
	SettleQuota(ctx context.Context, id string, input, output *int64, known, noAttempt bool) error
	SettleQuotaRealtime(ctx context.Context, id string, t config.QuotaRealtimeTokens) error
	SettleQuotaTokens(ctx context.Context, id string, t *config.QuotaTokens, known, noAttempt bool) error
	SettleQuotaUnits(ctx context.Context, id, unit string, count *int64, known, noAttempt bool) error
	UpdateQuotaVideo(ctx context.Context, j QuotaVideoJob, state, providerID, proof string) (QuotaVideoJob, error)
	UpsertQuotaPolicy(ctx context.Context, base config.QuotaConfig, p config.QuotaPolicy, version int64, fingerprint, requestID string) (int64, error)
	WriteQuotaAccount(ctx context.Context, v QuotaAccount, request string) (QuotaAccount, error)
	WriteQuotaAttribution(ctx context.Context, v QuotaAttribution, request string) (QuotaAttribution, error)
}

// Prechecker is an optional Repository capability: a read-only answer to
// whether ReserveQuota is certain to refuse any reservation at least as
// large as the admission (PostgreSQL store). The gateway asks it before a
// moderation guardrail's check; an adapter without it simply
// runs the check, and its normal admission answers as before.
type Prechecker interface {
	PrecheckQuota(ctx context.Context, base config.QuotaConfig, a QuotaAdmission, margin time.Duration) error
}

// ModelRateLimiter is explicit adapter support for the new model/key-model
// windows. A Repository without it must not silently treat the policy as RPM.
type ModelRateLimiter interface {
	AdmitModelRates(ctx context.Context, policies []config.RatePolicy) error
}

// BudgetUseReader is the adapter support for budget fallbacks
// (budget_fallbacks): what the budget policies with fallback tiers that
// apply to an admission have used of their current window, without
// reserving or changing anything.
type BudgetUseReader interface {
	QuotaBudgetUse(ctx context.Context, base config.QuotaConfig, a QuotaAdmission) ([]QuotaBudgetUse, error)
}

// QuotaBudgetUse is one budget policy's counter as a budget fallback reads
// it: Used holds settled requests plus open reservations of the window, in
// the same micro-units as Limit (the effective budget, temporary increase
// included).
type QuotaBudgetUse struct {
	PolicyID  string
	Subject   string
	SubjectID string
	Period    string
	Used      int64
	Limit     int64
	Fallbacks []config.QuotaBudgetFallback
}

// ObservingRateLimiter is the adapter support for observe-mode rate
// policies (features.rate_limit_observe_mode): the same admission as
// AdmitRPM and AdmitModelRates, which also returns the observed policies
// whose limit this request went past. Without it the gateway refuses to
// admit through an observed policy rather than enforce it.
type ObservingRateLimiter interface {
	AdmitRPMObserved(ctx context.Context, policies []config.RatePolicy) ([]string, error)
	AdmitModelRatesObserved(ctx context.Context, policies []config.RatePolicy) ([]string, error)
}
