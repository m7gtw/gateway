package quotarepo

import (
	"encoding/json"
	"github.com/m7gtw/gateway/internal/config"
	"time"
)

// OwnSubject says a counter of this subject is the caller's own (its key,
// team, user, end user or a per-child counter): its ceiling a refusal may
// name, server.response_headers.quota_remaining may report, and a request
// over its whole limit is refused as final. Any other subject's ceiling
// (global, provider, model, organization, customer, a client's) is the
// operator's, which a refusal never tells apart from a full window.
func OwnSubject(subject string, child bool) bool {
	switch subject {
	case "key", "team", "user", "end_user", config.QuotaChildSubject:
		return true
	}
	return child
}

// RateLimitExceeded names the enforced request-rate policy that refused a
// request, so the 429 answer can say which ceiling the caller hit. Limit,
// Window and ResetsAt are zero when a repository does not report them.
type RateLimitExceeded struct {
	PolicyID   string
	RetryAfter int
	Limit      int       // requests the policy admits per window
	Window     string    // "1m", "1h" or "1d" (a fixed UTC window)
	ResetsAt   time.Time // database-clock end of the refused window
	PerEndUser bool      // an end_user policy: each end user has its own counter
}

type RatePolicyCounter struct {
	ID        string `json:"id"`
	RPM       int    `json:"rpm"`
	Used      int    `json:"used"`
	Remaining int    `json:"remaining"`
}

type RatePolicyStatus struct {
	WindowStart time.Time           `json:"window_start"`
	ResetsAt    time.Time           `json:"resets_at"`
	Items       []RatePolicyCounter `json:"items"`
}

// V2 is an opt-in status projection; V1 remains the legacy minute contract.
type RatePolicyCounterV2 struct {
	ID                string    `json:"id"`
	Subject           string    `json:"subject"`
	SubjectID         string    `json:"subject_id"`
	ModelID           string    `json:"model_id,omitempty"`
	RPM               *int      `json:"rpm,omitempty"`
	RequestsPerWindow *int      `json:"requests_per_window,omitempty"`
	Window            string    `json:"window"`
	WindowStart       time.Time `json:"window_start"`
	ResetsAt          time.Time `json:"resets_at"`
	Used              int       `json:"used"`
	Remaining         int       `json:"remaining"`
	// Mode is observe for a policy that counts without refusing;
	// omitted for an enforced one. WouldLimit is how
	// many requests of the current window went past the limit, and
	// WouldLimit15m how many did in the windows that started in the last
	// 15 minutes (the current window alone for an hour or day window).
	Mode          string `json:"mode,omitempty"`
	WouldLimit    *int   `json:"would_limit,omitempty"`
	WouldLimit15m *int   `json:"would_limit_15m,omitempty"`
}
type RatePolicyStatusV2 struct {
	SchemaVersion int                   `json:"schema_version"`
	ObservedAt    time.Time             `json:"observed_at"`
	Items         []RatePolicyCounterV2 `json:"items"`
}

type QuotaCatalog struct {
	BaseCalendarPeriodsPresent   bool                 `json:"-"`
	BaseLifetimePeriodsPresent   bool                 `json:"-"`
	BaseTemporaryIncreasePresent bool                 `json:"-"`
	BaseGlobalBudgetsPresent     bool                 `json:"-"`
	BaseProviderBudgetsPresent   bool                 `json:"-"`
	Version                      int64                `json:"version"`
	BaseFingerprint              string               `json:"base_fingerprint"`
	StoredBaseFingerprint        string               `json:"stored_base_fingerprint"`
	RatesSource                  string               `json:"rates_source"`
	BaseMismatch                 bool                 `json:"base_mismatch"`
	Policies                     []config.QuotaPolicy `json:"policies"`
	Rates                        []config.QuotaRate   `json:"rates"`
	// Settings are the effective quota settings, defaults filled in, and
	// SettingsSource says whether they come from YAML or the console.
	Settings       config.QuotaSettings `json:"settings"`
	SettingsSource string               `json:"settings_source"`
}

type QuotaExceeded struct {
	PolicyID  string
	Dimension string
	// Child is set when a per-child template counter refused, not
	// the parent's cumulative ceiling.
	Child      bool
	RetryAfter int
	// Limit is the refusing counter's ceiling (tokens for a token
	// dimension, 10^-12 US$ units for money) and ResetsAt the end of its
	// window (zero for a lifetime budget, which never resets).
	Limit    int64
	ResetsAt time.Time
	// ExceedsLimit is set when the request's own reservation (Reserved, in
	// the same unit as Limit) is larger than the whole limit: no window
	// admits it at that limit. RetryAfter still names the window's reset;
	// the gateway decides whether the answer is final.
	ExceedsLimit bool
	Reserved     int64
	// Subject is the refusing counter's subject (key, team, global, ...):
	// only the caller's own ceilings are named in a refusal message.
	Subject           string
	TemporaryDecision *QuotaTemporaryDenial
	// Fallback is the cheaper alias a refusing customer per-model
	// allowance names; empty otherwise.
	Fallback string
}

type QuotaAdmission struct {
	// Ownership is captured by authentication or recovered from the recorded request.
	ProjectID   string
	OwnerUserID string
	// EstimatedRate is the captured fallback if the protected model has no approved rate.
	EstimatedRate                                                                       *config.QuotaRate
	Unit                                                                                string
	UnitCount                                                                           int64
	Variant                                                                             string
	ID, RequestID, TraceID, KeyID, TeamID, Model, ProviderID, UpstreamModel, Connection string
	// ResponseModels are the target's declared response models.
	ResponseModels []string
	// EndUser is the declared end user (end_user_budgets); empty when unknown.
	EndUser string
	// Client is the client agent_recognition named for the request
	// (ai_tool_budgets): a rule's name or "user-agent:<product>"; empty when
	// the request names none. It is a label the caller asserts, so it only
	// selects clients policies and never lifts another policy.
	// AIToolBudgetsEnabled is the ai_tool_budgets operator flag: without it
	// a clients policy over the request's subject refuses admission (fail
	// closed) instead of letting the tool run without its ceiling.
	Client               string
	AIToolBudgetsEnabled bool
	// AttributionGroup is the governed group the request was attributed to,
	// resolved from server-owned identity only; empty when the
	// request has none. AttributionGroupsEnabled is the operator flag.
	AttributionGroup string
	// Tenant is the organization of the key's team,
	// read on the request path with the organization model ceiling.
	Tenant                   string
	AttributionGroupsEnabled bool
	// Customer identity, resolved only from a trusted key's
	// headers against stored customer records of TeamID; empty otherwise.
	// CustomerTeam and CustomerMember are empty when the request named none.
	CustomerOrg, CustomerTeam, CustomerMember string
	// CanonicalModel is the configured model the requested alias resolves
	// to (alias_of, wildcard); a per-model customer allowance matches it as
	// well as the requested name, so another name never escapes it.
	CanonicalModel                        string
	InputTokens, OutputTokens             int64
	EnforceTPM, EnforceTPD, EnforceBudget bool
	// ReportRemaining asks the admission to return what each counter it
	// charged has left (server.response_headers.quota_remaining); off, the
	// reservation carries none and costs nothing more.
	ReportRemaining bool
	// CalendarBudgetsEnabled and LifetimeBudgetsEnabled are operator controls, never client supplied.
	TemporaryBudgetIncreasesEnabled bool
	GlobalBudgetsEnabled            bool
	ProviderBudgetsEnabled          bool
	ProviderCandidates              []string
	LifetimeBudgetsEnabled          bool
	CalendarBudgetsEnabled          bool
	// CustomerBudgetWindowsEnabled is the customer_budget_windows operator
	// flag: without it a customer level that holds several budget
	// windows refuses admission instead of enforcing only one of them.
	CustomerBudgetWindowsEnabled bool
	// HierarchicalQuotasEnabled is the hierarchical_quotas operator flag:
	// without it a matching per-child template refuses admission (fail
	// closed) instead of letting children run without their ceilings.
	HierarchicalQuotasEnabled bool
	ProfileError              string
	// Realtime prices the reservation at the highest approved token rates
	// (text or audio) and requires the rate to price audio.
	Realtime bool
	// ReasoningBounded says the output limit bounds any reasoning the
	// model does (max_completion_tokens, or a protocol whose limit counts
	// thinking); a rate marked reasoning refuses a call without it.
	ReasoningBounded bool
	// Images is how many images the request carries. Each adds the image
	// input ceiling the approved rate declares, or its floor in
	// ImageFloors when larger; without a ceiling the request is refused,
	// under a token ceiling as under a budget.
	Images int64
	// ImageFloors are the provider's documented input tokens for each
	// image, from its size or the provider's per-image maximum.
	ImageFloors []int64
	// ImageOutputs is how many images a GPT Image request asks the
	// provider to generate: each adds the approved rate's
	// image_output_tokens to the output; without them it is refused.
	ImageOutputs int64
	// ImageURLs counts image URLs the provider does not vouch to bill as
	// images; only a rate with image_urls accepts them.
	ImageURLs int64
	// Items, Tools and ContentParts are the request's shape: its messages
	// (contents, input items), function tools, and the most parts in one
	// message, held to the effective quota settings.
	Items, Tools, ContentParts int
	// ServiceTier is the service tier the request asks for: a
	// non-standard tier needs its approved prices, and reserves at the
	// higher of its price and the standard one.
	ServiceTier string
	// Parts are the worst case of what the request may bill beyond its
	// first answer of its own model: more executor iterations, and
	// each model a provider tool names (the Anthropic advisor, the OpenAI
	// image_generation tool), each held at its own approved rate.
	Parts []QuotaPart
}

// QuotaPart is one more priced part of a reservation. Kind is
// executor (more iterations of the request's own model, at its rate),
// advisor or image_generation. Images are input images the part may read,
// each at its rate's image_input_tokens ceiling, and ImageOutputs images
// it may generate, each at its image_output_tokens ceiling.
type QuotaPart struct {
	Kind                                  string
	ProviderID, UpstreamModel, Connection string
	InputTokens, OutputTokens             int64
	Images, ImageOutputs                  int64
}

// QuotaPartRate is the approved rate a reservation captured for one part,
// which prices that part's measured usage at settlement.
type QuotaPartRate struct {
	Kind       string            `json:"kind"`
	ProviderID string            `json:"provider_id"`
	Model      string            `json:"model"`
	Rate       *config.QuotaRate `json:"rate,omitempty"`
}

type QuotaProfileLimit struct{ Reason string }

type QuotaReservation struct {
	Unit                string            `json:"unit,omitempty"`
	Variant             string            `json:"variant,omitempty"`
	ReservedMeasurement int64             `json:"reserved_measurement,omitempty"`
	ActualMeasurement   *int64            `json:"actual_measurement,omitempty"`
	Attribution         *QuotaAttribution `json:"attribution,omitempty"`
	ID                  string            `json:"id"`
	RequestID           string            `json:"request_id"`
	TraceID             string            `json:"trace_id"`
	KeyID               string            `json:"key_id"`
	TeamID              string            `json:"team_id"`
	Model               string            `json:"model"`
	ProviderID          string            `json:"provider_id"`
	UpstreamModel       string            `json:"upstream_model"`
	State               string            `json:"state"`
	ReservedTokens      int64             `json:"reserved_tokens"`
	ReservedUSD         string            `json:"reserved_usd"`
	// ReservedUnits is ReservedUSD in exact 1e-12 USD, for comparing a
	// settlement against the reservation.
	ReservedUnits int64 `json:"-"`
	// OverrunUSD is how much the settled amount exceeded the reserved one:
	// debited in full, and shown so the bound can be reviewed.
	OverrunUSD    string `json:"overrun_usd,omitempty"`
	BudgetApplied bool   `json:"budget_applied"`
	InputTokens   *int64 `json:"input_tokens,omitempty"`
	// OverrunTokens is how many settled tokens exceeded the reservation:
	// debited in full, and shown so the bound can be reviewed.
	OverrunTokens int64             `json:"overrun_tokens,omitempty"`
	OutputTokens  *int64            `json:"output_tokens,omitempty"`
	ActualUSD     *string           `json:"actual_usd,omitempty"`
	CreatedAt     time.Time         `json:"created_at"`
	SettledAt     *time.Time        `json:"settled_at,omitempty"`
	Rate          *config.QuotaRate `json:"-"`
	// ResponseModels are the target's declared response models, captured
	// at admission; they prove the answer of a token-only reservation.
	ResponseModels []string `json:"response_models,omitempty"`
	// PartRates are the rates of the parts of a request that reaches more
	// than one model; empty otherwise.
	PartRates []QuotaPartRate `json:"part_rates,omitempty"`
	// Remaining is, with QuotaAdmission.ReportRemaining, each counter the
	// reservation charged, read in the admission's own transaction after
	// the charge; nil otherwise.
	Remaining []QuotaRemaining `json:"-"`
}

// QuotaRemaining is one charged counter after a reservation: its policy,
// subject, dimension, ceiling (tokens or 1e-12 US$ units) and what it holds
// now, this reservation included.
type QuotaRemaining struct {
	PolicyID, Subject, Dimension string
	Limit, Used                  int64
}

type QuotaAttribution struct {
	KeyID          string `json:"key_id"`
	UserID         string `json:"user_id"`
	ProjectID      string `json:"project_id"`
	OrganizationID string `json:"organization_id"`
	Version        int64  `json:"version"`
	Disabled       bool   `json:"disabled"`
}

type QuotaAlert struct {
	ID             string     `json:"id"`
	PolicyID       string     `json:"policy_id"`
	Subject        string     `json:"subject"`
	SubjectID      string     `json:"subject_id"`
	Dimension      string     `json:"dimension"`
	WindowStart    time.Time  `json:"window_start"`
	Threshold      int        `json:"threshold"`
	CommittedUSD   string     `json:"committed_usd"`
	BudgetUSD      string     `json:"budget_usd"`
	Basis          string     `json:"basis"`
	RequestID      string     `json:"request_id"`
	TraceID        string     `json:"trace_id"`
	CreatedAt      time.Time  `json:"created_at"`
	AcknowledgedAt *time.Time `json:"acknowledged_at,omitempty"`
	AcknowledgedBy *string    `json:"acknowledged_by,omitempty"`
}

type QuotaStatusItem struct {
	ID        string `json:"id"`
	Subject   string `json:"subject"`
	SubjectID string `json:"subject_id"`
	// Client is the client of a clients policy's row: one row per
	// listed client, each with its own counter.
	Client          string     `json:"client,omitempty"`
	TPM             int64      `json:"tpm,omitempty"`
	TokensUsed      *int64     `json:"tokens_used,omitempty"`
	TokensRemaining *int64     `json:"tokens_remaining,omitempty"`
	MinuteResetsAt  *time.Time `json:"minute_resets_at,omitempty"`
	BudgetUSD       string     `json:"budget_usd,omitempty"`
	BudgetPeriod    string     `json:"budget_period,omitempty"`
	SoftBudget      bool       `json:"soft_budget,omitempty"`
	AlertThresholds []int      `json:"alert_thresholds,omitempty"`
	// BudgetFallbacks are the policy's budget tiers.
	BudgetFallbacks    []config.QuotaBudgetFallback `json:"budget_fallbacks,omitempty"`
	CommittedUSD       *string                      `json:"committed_usd,omitempty"`
	RemainingUSD       *string                      `json:"remaining_usd,omitempty"`
	BudgetResetsAt     *time.Time                   `json:"budget_resets_at,omitempty"`
	TPD                int64                        `json:"tpd,omitempty"`
	TokensDayUsed      *int64                       `json:"tokens_day_used,omitempty"`
	TokensDayRemaining *int64                       `json:"tokens_day_remaining,omitempty"`
	DayResetsAt        *time.Time                   `json:"day_resets_at,omitempty"`
}

type QuotaStatus struct {
	ObservedAt    time.Time         `json:"observed_at"`
	Items         []QuotaStatusItem `json:"items"`
	TPMEnabled    bool              `json:"tpm_enabled"`
	BudgetEnabled bool              `json:"budget_enabled"`
}

type QuotaStatusItemV2 struct {
	QuotaStatusItem
	BudgetWindowStart *time.Time `json:"budget_window_start,omitempty"`
}
type QuotaStatusV2 struct {
	SchemaVersion                int                 `json:"schema_version"`
	Version                      int64               `json:"version"`
	BaseFingerprint              string              `json:"base_fingerprint"`
	ObservedAt                   time.Time           `json:"observed_at"`
	TPMEnabled                   bool                `json:"tpm_enabled"`
	BudgetEnabled                bool                `json:"budget_enabled"`
	CalendarBudgetPeriodsEnabled bool                `json:"calendar_budget_periods_enabled"`
	Items                        []QuotaStatusItemV2 `json:"items"`
}

type QuotaMeasurement struct {
	ResponseModel string `json:"response_model,omitempty"`
	ID            string `json:"id"`
	ProviderID    string `json:"provider_id"`
	UpstreamModel string `json:"upstream_model"`
	Connection    string `json:"connection"`
	InputTokens   int64  `json:"input_tokens"`
	OutputTokens  int64  `json:"output_tokens"`
	Unit          string `json:"unit,omitempty"`
	Variant       string `json:"variant,omitempty"`
	UnitCount     int64  `json:"unit_count,omitempty"`
	// Prompt-cache reads and writes are part of InputTokens; omitted when
	// zero, so proofs without them keep their checksum.
	CacheReadTokens    int64 `json:"cache_read_tokens,omitempty"`
	CacheWriteTokens   int64 `json:"cache_write_tokens,omitempty"`
	CacheWrite1hTokens int64 `json:"cache_write_1h_tokens,omitempty"`
	// OverrunTokens is how many tokens the provider billed above the
	// reservation; omitted when within it, so proofs keep their checksum.
	OverrunTokens int64 `json:"overrun_tokens,omitempty"`
	// OverrunUSD is how much the measurement's cost exceeded the reserved
	// amount; omitted when within it.
	OverrunUSD string `json:"overrun_usd,omitempty"`
	// ServiceTier is the service tier the provider reported, which
	// selects the approved price set; omitted when it reported none, so
	// earlier proofs keep their checksum.
	ServiceTier string `json:"service_tier,omitempty"`
	// ImageInputTokens and ImageOutputTokens are the image tokens inside
	// InputTokens and OutputTokens of a GPT Image answer,
	// priced at the rate's image token prices; omitted when zero, so
	// earlier proofs keep their checksum.
	ImageInputTokens  int64 `json:"image_input_tokens,omitempty"`
	ImageOutputTokens int64 `json:"image_output_tokens,omitempty"`
	// ModelParts are the other models the request reached through a
	// provider tool, each priced at the rate its reservation
	// captured, so a settlement from this proof (an operator's
	// reconciliation, the recovery of an interrupted charge) charges them
	// as the request path does; omitted when none, so earlier
	// proofs keep their checksum.
	ModelParts []QuotaMeasurementPart `json:"model_parts,omitempty"`
}

// QuotaMeasurementPart is one other model's measured usage in a
// measurement proof.
type QuotaMeasurementPart struct {
	Kind               string `json:"kind"`
	Model              string `json:"model"`
	InputTokens        int64  `json:"input_tokens"`
	OutputTokens       int64  `json:"output_tokens"`
	CacheReadTokens    int64  `json:"cache_read_tokens,omitempty"`
	CacheWriteTokens   int64  `json:"cache_write_tokens,omitempty"`
	CacheWrite1hTokens int64  `json:"cache_write_1h_tokens,omitempty"`
	ServiceTier        string `json:"service_tier,omitempty"`
	ImageInputTokens   int64  `json:"image_input_tokens,omitempty"`
	ImageOutputTokens  int64  `json:"image_output_tokens,omitempty"`
	// Audio and video tokens are kept so a settlement from the proof
	// refuses them as the request path does, never prices them as text.
	AudioInputTokens  int64 `json:"audio_input_tokens,omitempty"`
	VideoInputTokens  int64 `json:"video_input_tokens,omitempty"`
	AudioOutputTokens int64 `json:"audio_output_tokens,omitempty"`
}

type QuotaFinanceImportResult struct {
	ID          string `json:"id"`
	Fingerprint string `json:"fingerprint"`
	Version     int64  `json:"version"`
	Lines       int    `json:"lines"`
	Matched     int    `json:"matched"`
	Unmatched   int    `json:"unmatched"`
	Aggregate   int    `json:"aggregate"`
	Idempotent  bool   `json:"idempotent"`
}

type QuotaReconcileInput struct {
	ID                     string `json:"id"`
	ReservationID          string `json:"reservation_id"`
	MeasurementFingerprint string `json:"measurement_fingerprint"`
	Version                int64  `json:"version"`
}

type QuotaReconcileResult struct {
	ID                  string `json:"id"`
	ReservationID       string `json:"reservation_id"`
	State               string `json:"state"`
	Version             int64  `json:"version"`
	EvidenceFingerprint string `json:"evidence_fingerprint"`
	Idempotent          bool   `json:"idempotent"`
}

type QuotaChargeReconcileInput struct {
	ID           string `json:"id"`
	ImportID     string `json:"import_id"`
	LineID       string `json:"line_id"`
	SourceSHA256 string `json:"source_sha256"`
	Version      int64  `json:"version"`
	Confirmation string `json:"confirmation"`
}

type QuotaLedgerRetention struct {
	Version           int64     `json:"version"`
	RetainDays        int       `json:"retain_days"`
	Limit             int       `json:"limit"`
	Cutoff            time.Time `json:"cutoff"`
	Fingerprint       string    `json:"fingerprint"`
	Eligible          int       `json:"eligible"`
	Archived          int64     `json:"archived"`
	UnknownPreserved  int64     `json:"unknown_preserved"`
	ReservedPreserved int64     `json:"reserved_preserved"`
	ArchiveTotal      int64     `json:"archive_total"`
	Confirmation      string    `json:"confirmation"`
}

type QuotaVideoJob struct {
	ID            string     `json:"id"`
	KeyID         string     `json:"-"`
	TeamID        string     `json:"team_id"`
	Model         string     `json:"model"`
	ProviderID    string     `json:"provider_id"`
	UpstreamModel string     `json:"-"`
	Connection    string     `json:"-"`
	ReservationID string     `json:"reservation_id,omitempty"`
	ProviderJobID string     `json:"-"`
	State         string     `json:"state"`
	Seconds       int        `json:"seconds"`
	Variant       string     `json:"variant"`
	Version       int64      `json:"version"`
	RequestID     string     `json:"request_id"`
	TraceID       string     `json:"trace_id"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
	LastPolledAt  *time.Time `json:"last_polled_at,omitempty"`
	TerminalProof string     `json:"terminal_proof,omitempty"`
	Lease         string     `json:"-"`
	// OwnerKind and OwnerID are the key owner captured when the job was
	// created (video_job_owner); its polls are attributed to it.
	OwnerKind string `json:"owner_kind,omitempty"`
	OwnerID   string `json:"owner_id,omitempty"`
}

type Charge struct {
	Subject   string    `json:"subject"`
	SubjectID string    `json:"subject_id"`
	Dimension string    `json:"dimension"`
	Window    time.Time `json:"window"`
	Reserved  int64     `json:"reserved"`
}

type OverrunSettings struct {
	TolerancePercent int `json:"tolerance_percent"`
	DedupeSeconds    int `json:"dedupe_seconds"`
}

type ArchiveCandidate struct {
	ID   string
	Body json.RawMessage
}

type QuotaStatusItemV3 struct {
	QuotaStatusItem
	BudgetWindowStart *time.Time `json:"budget_window_start"`
	BudgetResetsAt    *time.Time `json:"budget_resets_at"`
}
type QuotaStatusV3 struct {
	SchemaVersion                int                 `json:"schema_version"`
	Version                      int64               `json:"version"`
	BaseFingerprint              string              `json:"base_fingerprint"`
	ObservedAt                   time.Time           `json:"observed_at"`
	TPMEnabled                   bool                `json:"tpm_enabled"`
	BudgetEnabled                bool                `json:"budget_enabled"`
	CalendarBudgetPeriodsEnabled bool                `json:"calendar_budget_periods_enabled"`
	LifetimeBudgetLimitsEnabled  bool                `json:"lifetime_budget_limits_enabled"`
	Items                        []QuotaStatusItemV3 `json:"items"`
}

// QuotaTemporaryPolicyContext is the narrow historical financial context,
// not proof of the presence/absence of an entire policy or an effective grant.
type QuotaTemporaryPolicyContext struct {
	ID                      string                               `json:"id"`
	Subject                 string                               `json:"subject"`
	SubjectID               string                               `json:"subject_id"`
	BudgetUSD               string                               `json:"budget_usd"`
	BudgetPeriod            string                               `json:"budget_period"`
	Disabled                bool                                 `json:"disabled"`
	TemporaryBudgetIncrease *config.QuotaTemporaryBudgetIncrease `json:"temporary_budget_increase"`
}

// QuotaTemporaryDenial is private log provenance, never a public quota DTO.
type QuotaTemporaryDenial struct {
	ObservedAt         time.Time
	EffectiveBudgetUSD string
	Applied            bool
	Enabled            bool
	QuotaVersion       int64
	BaseFingerprint    string
}

type QuotaStatusItemV4 struct {
	QuotaStatusItemV3
	TemporaryBudgetIncrease  *config.QuotaTemporaryBudgetIncrease `json:"temporary_budget_increase"`
	EffectiveBudgetUSD       *string                              `json:"effective_budget_usd"`
	TemporaryIncreaseApplied bool                                 `json:"temporary_increase_applied"`
	TemporaryIncreaseState   string                               `json:"temporary_increase_state"`
}
type QuotaStatusV4 struct {
	SchemaVersion                   int                 `json:"schema_version"`
	Version                         int64               `json:"version"`
	BaseFingerprint                 string              `json:"base_fingerprint"`
	ObservedAt                      time.Time           `json:"observed_at"`
	TPMEnabled                      bool                `json:"tpm_enabled"`
	BudgetEnabled                   bool                `json:"budget_enabled"`
	CalendarBudgetPeriodsEnabled    bool                `json:"calendar_budget_periods_enabled"`
	LifetimeBudgetLimitsEnabled     bool                `json:"lifetime_budget_limits_enabled"`
	TemporaryBudgetIncreasesEnabled bool                `json:"temporary_budget_increases_enabled"`
	Items                           []QuotaStatusItemV4 `json:"items"`
}

type QuotaStatusV5 struct {
	SchemaVersion                   int                 `json:"schema_version"`
	Version                         int64               `json:"version"`
	BaseFingerprint                 string              `json:"base_fingerprint"`
	ObservedAt                      time.Time           `json:"observed_at"`
	TPMEnabled                      bool                `json:"tpm_enabled"`
	BudgetEnabled                   bool                `json:"budget_enabled"`
	CalendarBudgetPeriodsEnabled    bool                `json:"calendar_budget_periods_enabled"`
	LifetimeBudgetLimitsEnabled     bool                `json:"lifetime_budget_limits_enabled"`
	TemporaryBudgetIncreasesEnabled bool                `json:"temporary_budget_increases_enabled"`
	GlobalBudgetLimitsEnabled       bool                `json:"global_budget_limits_enabled"`
	ProviderBudgetLimitsEnabled     bool                `json:"provider_budget_limits_enabled"`
	Items                           []QuotaStatusItemV4 `json:"items"`
}
