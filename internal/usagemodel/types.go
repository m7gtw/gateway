package usagemodel

import (
	"encoding/json"

	"github.com/m7gtw/gateway/internal/config"
	"time"
)

// ImageTokens splits the usage a GPT Image answer reports: text
// and image input tokens, and the output tokens, split into text and image
// only when the answer says so (OutputSplit). Without the split every
// output token is an image token.
type ImageTokens struct {
	TextInput   int64 `json:"text_input"`
	ImageInput  int64 `json:"image_input"`
	TextOutput  int64 `json:"text_output"`
	ImageOutput int64 `json:"image_output"`
	OutputSplit bool  `json:"output_split"`
}

type UsageEvent struct {
	ProjectID    string `json:"project_id,omitempty"`
	KeyCreatedBy string `json:"created_by,omitempty"`
	TimeoutKind  string `json:"timeout_kind,omitempty"`
	// InternalID is the event's stable internal_event_id, set before the
	// first write so that a write retried after a timeout is a no-op
	// when the first one did commit. Not part of the fingerprint.
	InternalID string `json:"-"`
	// Tokens is the valuation's measurement split by category (prompt
	// cache, one-hour writes), when the answer's dialect proves it; it is
	// not part of the recorded event or its fingerprint.
	Tokens *config.QuotaTokens `json:"-"`
	// EstimatedInput and EstimatedOutput count observed request and response text with a tokenizer.
	EstimatedInput, EstimatedOutput int64   `json:"-"`
	EstimatedServiceTier            string  `json:"-"`
	EstimatedMediaUnits             *string `json:"-"`
	// ImageTokens is the measurement of a token-priced image answer,
	// split as its usage reports it; like Tokens, it is not part
	// of the recorded event or its fingerprint.
	ImageTokens *ImageTokens      `json:"-"`
	Tags        map[string]string `json:"tags,omitempty"`
	// TagSources names the layer that set each tag
	// (usage_tag_provenance): team, model, key or header. Omitted when not
	// recorded, so earlier fingerprints stay stable.
	TagSources map[string]string `json:"tag_sources,omitempty"`
	At         time.Time         `json:"at"`
	RequestID  string            `json:"request_id"`
	TraceID    string            `json:"trace_id"`
	Principal  string            `json:"principal"`
	KeyID      string            `json:"key_id"`
	Team       string            `json:"team"`
	// Organization is the team's organization when the request resolved
	// it (organizations on), stored on the row so a request log line joins
	// the whole identity hierarchy; not part of the final fingerprint (the
	// team, which is, already determines it).
	Organization string `json:"organization_id,omitempty"`
	// FeedbackKey is the caller's X-Gateway-Feedback-Key: an
	// external ID (a ticket, an incident) feedback results join on. Never
	// a usage tag, a metric label or an analytics dimension.
	FeedbackKey string `json:"feedback_key,omitempty"`
	// Origin says how the request entered (evaluation_tracing):
	// app, evaluation, experiment, playground, helper, shadow or replay,
	// set by the gateway from its own call path, never from a client
	// header. Empty on rows written with the flag off or before it: read
	// as app. Not part of the fingerprints.
	Origin string `json:"origin,omitempty"`
	// HelperKind is the closed sub-kind of a helper call:
	// guardrail, classifier, summary, ask_ai, cache_embedding, tool_search
	// or vector_store. ParentRequestID is the client request a helper call
	// or a request-level fallback attempt was made for: such a row is not a
	// client request of its own and stays out of request counts. BatchID is
	// the batch of a batch line. All three are set by the gateway from its
	// own call path, empty with evaluation_tracing off, and not part of the
	// fingerprints.
	// PromptID, PromptRevision and PromptSource are the registry prompt the
	// request was built from and how the gateway knows it: rendered (a
	// render token it signed), declared (the client's headers, a claim)
	// or system (the required system prompt it applied). Written with
	// features.prompt_tracking on; not part of the fingerprints.
	PromptID       string `json:"prompt_id,omitempty"`
	PromptRevision int    `json:"prompt_revision,omitempty"`
	PromptSource   string `json:"prompt_source,omitempty"`
	// PromptLabel is the label the render resolved
	// (prompt_labels), when the prompt was rendered by label.
	PromptLabel string `json:"prompt_label,omitempty"`
	// StreamSettle is the settle-on-disconnect setting that applied to a
	// stream: on or off, and where it came from (key, alias or
	// global), as on:key. Empty for a request that is not a measured
	// stream; not part of the fingerprints.
	StreamSettle string `json:"stream_settle,omitempty"`
	// Client is the client agent_recognition named for the request
	// (ai_tool_budgets): a rule's name or "user-agent:<product>". Empty when
	// the flag is off or no client was named; a label the caller asserts,
	// not part of the fingerprints.
	Client string `json:"client,omitempty"`
	// ModelParts are the tool models the request reached, each
	// with its usage and cost, as the request log recorded them; written
	// from the valuation, not part of the event fingerprint.
	ModelParts      json.RawMessage `json:"tool_model_parts,omitempty"`
	HelperKind      string          `json:"helper_kind,omitempty"`
	ParentRequestID string          `json:"parent_request_id,omitempty"`
	BatchID         string          `json:"batch_id,omitempty"`
	Operation       string          `json:"operation"`
	Model           string          `json:"model"`
	Provider        string          `json:"provider"`
	Status          int             `json:"status"`
	DurationMS      int64           `json:"duration_ms"`
	InputTokens     *int64          `json:"input_tokens,omitempty"`
	OutputTokens    *int64          `json:"output_tokens,omitempty"`
	// Owner is captured once from the authenticated key. Empty values are
	// omitted so fingerprints of events persisted before ownership stay stable.
	OwnerKind string `json:"owner_kind,omitempty"`
	OwnerID   string `json:"owner_id,omitempty"`
	// EndUser is client-declared attribution (header or OpenAI "user"); TTFBMS
	// is time to the first response byte sent to the client. Both are omitted
	// when unknown so older fingerprints stay stable.
	EndUser string `json:"end_user,omitempty"`
	TTFBMS  *int64 `json:"ttfb_ms,omitempty"`
	// SessionID groups requests of one client-declared conversation or run.
	SessionID string `json:"session_id,omitempty"`
	// MediaUnits counts what a media answer is priced by: images
	// returned, characters spoken or seconds transcribed, as a decimal. Omitted
	// when unknown, so older fingerprints stay stable.
	MediaUnits *string `json:"media_units,omitempty"`
	// Attempts counts upstream sends including retries and fallbacks.
	Attempts *int `json:"attempts,omitempty"`
	// Savings: CacheKind and the avoided tokens describe an answer
	// served by the gateway cache; CachedInputTokens are the provider's own
	// prompt-cache reads; AutoRoute is the routed alias the client asked for
	// and AutoRouteBaseline the most expensive candidate it could have used.
	CacheKind           string `json:"cache_kind,omitempty"`
	AvoidedInputTokens  *int64 `json:"avoided_input_tokens,omitempty"`
	AvoidedOutputTokens *int64 `json:"avoided_output_tokens,omitempty"`
	CachedInputTokens   *int64 `json:"cached_input_tokens,omitempty"`
	AutoRoute           string `json:"auto_route,omitempty"`
	AutoRouteBaseline   string `json:"auto_route_baseline,omitempty"`
	// CacheSaving is what a chat answer cache hit saved, as measured on the
	// call that produced the stored answer (cache_hit_savings). Nil when the
	// flag is off, the request is not a hit or the stored answer carries no
	// record of its call; omitted then, so older fingerprints stay stable.
	CacheSaving *CacheSaving `json:"cache_saving,omitempty"`
	// AutoRouteChoice is the route or tier the router served (or default),
	// AutoRouteReason why, and AutoRouteTransition what the turn did to the
	// provider's prompt cache within its session: first, kept, switched or
	// back. Omitted when unknown, so older fingerprints stay stable.
	AutoRouteChoice     string `json:"auto_route_choice,omitempty"`
	AutoRouteReason     string `json:"auto_route_reason,omitempty"`
	AutoRouteTransition string `json:"auto_route_transition,omitempty"`
	// RequestedModel is the model alias the client sent; Model is
	// then the canonical model that served it. Omitted otherwise, so older
	// fingerprints stay stable.
	RequestedModel string `json:"requested_model,omitempty"`
	// ServiceTier is the service tier the provider reported serving the
	// answer in, as it named it; omitted when it named none, so
	// older fingerprints stay stable.
	ServiceTier string `json:"service_tier,omitempty"`
	// ErrorCode is the gateway's own problem code the client received,
	// such as rate_limited or guardrail_blocked; GuardrailBlocked
	// is the guardrail that blocked the request or its answer. Both are
	// empty on success and on a provider's own error, and omitted then, so
	// older fingerprints stay stable.
	ErrorCode        string `json:"error_code,omitempty"`
	GuardrailBlocked string `json:"guardrail_blocked,omitempty"`
	// Governed attribution, captured once from server-owned
	// identity under one immutable rule set version: the group (empty when
	// unmatched), the winning rule (empty for a team default), the version
	// and the source (rule, team_default or unmatched). Omitted when the
	// request was not evaluated, so older fingerprints stay stable.
	AttributionGroup   string `json:"attribution_group,omitempty"`
	AttributionRule    string `json:"attribution_rule,omitempty"`
	AttributionVersion int64  `json:"attribution_version,omitempty"`
	AttributionSource  string `json:"attribution_source,omitempty"`
	// Customer identity, resolved from a trusted key's headers
	// against registered customer records of the request's team; omitted
	// when absent, so older fingerprints stay stable.
	CustomerOrg    string `json:"customer_org,omitempty"`
	CustomerTeam   string `json:"customer_team,omitempty"`
	CustomerMember string `json:"customer_member,omitempty"`
	// QuotaReservationID links the event to the quota reservation its
	// request was admitted under (single_charge_settlement),
	// captured once with the durable receipt; omitted when absent, so
	// older fingerprints stay stable.
	QuotaReservationID string `json:"quota_reservation_id,omitempty"`
}

type Summary struct {
	Requests         int64   `json:"requests"`
	Success          int64   `json:"success"`
	Errors           int64   `json:"errors"`
	AverageLatencyMS float64 `json:"average_latency_ms"`
	P95LatencyMS     float64 `json:"p95_latency_ms"`
	// P95Unavailable is set when complete days came from rollups, where a
	// percentile cannot be merged; the value is then absent, never estimated.
	P95Unavailable bool  `json:"p95_unavailable,omitempty"`
	InputTokens    int64 `json:"input_tokens"`
	OutputTokens   int64 `json:"output_tokens"`
	TokenReports   int64 `json:"token_reports"`
	// Calls counts every row of the selection, helper calls and fallback
	// attempts included: the rows the token sums and TokenReports are read
	// from. Token coverage is TokenReports over Calls, never over Requests,
	// which leaves those rows out.
	Calls int64 `json:"calls"`
}

type AuditEvent struct {
	KeyOwnership json.RawMessage `json:"key_ownership,omitempty"`
	At           time.Time       `json:"at"`
	Source       string          `json:"source"`
	Action       string          `json:"action"`
	TargetID     string          `json:"target_id"`
	Actor        string          `json:"actor"`
	RequestID    string          `json:"request_id"`
	Version      *int64          `json:"version,omitempty"`
}

// CacheSaving is what one chat answer cache hit saved. Every field is a
// measurement of the provider call that produced the stored answer, kept
// with the answer, or the difference between that call and the hit; none
// is priced or estimated when the hit is served. A nil field is unknown,
// never zero. It is not spend: no budget, quota, allowance or charge reads
// it.
type CacheSaving struct {
	// CostUSD is the provider cost of the original call as it was valued
	// when it ran: nil when that valuation was not a known amount.
	CostUSD *string `json:"cost_usd,omitempty"`
	// Currency is the currency of CostUSD, set with it.
	Currency string `json:"currency,omitempty"`
	// PricedAt is when the original call was valued and PriceSource the
	// price source of the rate that valued it; both set with CostUSD.
	PricedAt    *time.Time `json:"priced_at,omitempty"`
	PriceSource string     `json:"price_source,omitempty"`
	// CachedInputTokens and ReasoningTokens are the original call's
	// provider prompt-cache reads and reasoning tokens, when it reported
	// them. Its input and output tokens are the event's avoided tokens.
	CachedInputTokens *int64 `json:"cached_input_tokens,omitempty"`
	ReasoningTokens   *int64 `json:"reasoning_tokens,omitempty"`
	// LatencyMS is the original call's time to complete minus the hit's
	// own, and TTFBMS the same for the time to the first byte; neither is
	// negative, and TTFBMS is nil when either side did not measure it.
	LatencyMS *int64 `json:"latency_ms,omitempty"`
	TTFBMS    *int64 `json:"ttfb_ms,omitempty"`
}
