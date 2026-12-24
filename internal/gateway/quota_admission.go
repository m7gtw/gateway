package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/quotarepo"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
)

type quotaRequest struct {
	async                         bool
	reservation                   *store.QuotaReservation
	responseValid                 bool
	profile                       string
	responseModel                 string
	reportedInput, reportedOutput *int64
	// measured is the whole token measurement, with the prompt-cache
	// categories inside its input.
	measured      *config.QuotaTokens
	reportedUnits *int64
	// images says the request carried images under the rate's per-image
	// ceiling: the answer's image token details are then ordinary input.
	images bool
	stream *quotaStreamObservation
	// meter is set when a protocol adapter translates the provider's answer
	//: the measurement then comes from the provider's own usage,
	// read by the adapter, not from the translated body the client sees.
	meter *providerMeter
	// requestedTier is the service tier the request asked for.
	requestedTier string
	// imageTokens marks a GPT Image reservation: the answer is
	// measured by the scanner that reads it whole, not from its prefix.
	imageTokens bool
	// background marks a Responses background create
	// (quota_background_responses): its reservation is bound to the
	// provider's response and settled when that response ends.
	background bool
}

// setTokens records a proven token measurement.
func (q *quotaRequest) setTokens(t config.QuotaTokens) {
	input, output := t.Input, t.Output
	q.reportedInput, q.reportedOutput, q.measured = &input, &output, &t
}

// tokens is the recorded token measurement.
func (q *quotaRequest) tokens() *config.QuotaTokens {
	if q.reportedInput == nil || q.reportedOutput == nil {
		return nil
	}
	if q.measured != nil {
		t := *q.measured
		return &t
	}
	return &config.QuotaTokens{Input: *q.reportedInput, Output: *q.reportedOutput}
}

// quotaProfileWire is quotaProfile for a chat request whose wire API the
// attempt plan already chose: wire, when set, says whether the
// openai target is called with the Responses API.
func quotaProfileWire(c *config.Config, m *config.Model, capability string, payload []byte, wire *quotaWire) (store.QuotaAdmission, string) {
	a := store.QuotaAdmission{}
	if m == nil || len(m.Targets) != 1 || m.Retry != nil || m.Cache != nil {
		return a, "unsupported_operation_or_routing"
	}
	target := m.Targets[0]
	var provider *config.Provider
	for i := range c.Providers {
		if c.Providers[i].ID == target.Provider {
			provider = &c.Providers[i]
			break
		}
	}
	if provider == nil {
		return a, "unsupported_provider"
	}
	a.ProviderID, a.UpstreamModel, a.Connection = provider.ID, target.Model, config.QuotaConnection(*provider)
	a.ResponseModels = target.ResponseModels
	body, err := quotaJSONObject(payload)
	if err != nil {
		return a, "ambiguous_json"
	}
	if capability == "video" {
		return quotaVideoRequest(c, provider, body, a)
	}
	if capability == "images" || capability == "rerank" {
		return quotaMediaRequest(c, provider, capability, body, a)
	}
	// The bounded file parts of a Gemini request are set aside
	// before the profile reads the rest, and reserved below like images.
	var pageFloors []int64
	if c.Features["gemini_file_inputs"] && provider.Protocol == "gemini" {
		pageTokens := int64(c.FileInputs.EffectivePageTokens())
		switch capability {
		case "chat":
			pageFloors = quotaTakeChatFiles(body, fileDefaultsFor(c, m), pageTokens)
		case "generate_content":
			pageFloors = quotaTakeGeminiFiles(body, fileDefaultsFor(c, m), pageTokens)
		}
	}
	if capability == "interactions" && provider.Protocol == "gemini" {
		// Under its own flag: the route does not exist without it.
		pageFloors = quotaTakeInteractionFiles(body, fileDefaultsFor(c, m), int64(c.FileInputs.EffectivePageTokens()))
	}
	var estimate quotaEstimate
	var reason string
	switch capability {
	case "chat":
		if reason = quotaChatProvider(provider); reason != "" {
			return a, reason
		}
		responses := provider.Protocol == "openai" && target.EffectiveAPI("chat") == config.TargetAPIResponses
		if wire != nil {
			responses = wire.responses
			if wire.policyEffortObject {
				body = quotaResponsesEffort(body)
			}
		}
		zai := zaiConnection(provider) && !responses
		if zai {
			// Z.ai's thinking and tool_stream price nothing.
			zaiWithoutOwnFields(body)
		}
		a.OutputTokens, estimate, reason = quotaChatRequest(c, body, quotaNativeStreamUsage(provider, responses), c.Features["stream_usage"] && m.InjectsStreamUsage())
		if reason == "" && !promptCacheCarrier(provider.Protocol, target.Model) && quotaCacheMarked(body) {
			// Prompt cache marks reach only a Claude target, whose answer
			// splits writes by time to live. Elsewhere they arrive
			// only on a Chat Completions passthrough, whose writes carry no
			// time to live: a one-hour write could settle at the five-minute
			// price, so the profile keeps refusing them, as before.
			return a, "text_messages_only"
		}
		// Z.ai's max_tokens bounds the reasoning too, and the gateway sends
		// every output limit to it as max_tokens (zaiOutputLimit).
		a.ReasoningBounded = estimate.completionLimit || quotaNativeReasoningBound(provider, responses) || zai
		if reason == "" && body["reasoning_effort"] != nil && !a.ReasoningBounded {
			// An OpenAI-compatible model may reason past max_tokens.
			return a, "reasoning_requires_max_completion_tokens"
		}
		if effort, ok := body["reasoning_effort"].(string); ok && provider.Protocol == "cohere" {
			// Cohere's thinking budget is not documented inside max_tokens:
			// the reservation adds the budget the adapter asks for.
			a.OutputTokens += int64(cohereThinkingBudget[effort])
		}
	case "messages":
		if !c.Features["quota_native_protocols"] || provider.Protocol != "anthropic" {
			return a, "unsupported_provider_or_profile"
		}
		a.OutputTokens, estimate, reason = quotaMessagesRequest(c, body)
		a.ReasoningBounded = true
	case "generate_content":
		// A Code Assist call carries a GenerateContentRequest under its
		// "request" member, which is the payload measured here.
		if !c.Features["quota_native_protocols"] || provider.Protocol != "gemini" && provider.Protocol != "code_assist" {
			return a, "unsupported_provider_or_profile"
		}
		a.OutputTokens, estimate, reason = quotaGeminiRequest(body)
		// maxOutputTokens includes thought tokens (Gemini API reference).
		a.ReasoningBounded = true
	case "responses":
		// Only the native Responses API reaches here; a translated target
		// is served, and measured, as chat.
		if provider.Protocol != "openai" || !target.NativeResponses() {
			return a, "unsupported_provider"
		}
		a.OutputTokens, estimate, reason = quotaResponsesRequest(c, body)
		// max_output_tokens includes reasoning tokens (Responses API).
		a.ReasoningBounded = true
	case compactDialect:
		// POST /v1/responses/compact, on the native Responses API only.
		if provider.Protocol != "openai" || !target.NativeResponses() {
			return a, "unsupported_provider"
		}
		a.OutputTokens, estimate, reason = quotaCompactionRequest(c, target, body)
		// The compacted window is bounded by the model's own output
		// maximum, reasoning included.
		a.ReasoningBounded = true
	case "gemini_decisions":
		// Gemini Decisions: no output, so the input is the whole
		// bill. Text input is bounded by the request's bytes (shared input,
		// question instructions and criteria, each billed once); media is
		// not, as its tokens follow the provider's tiling and duration
		// rules.
		if !c.Features["quota_native_protocols"] || provider.Protocol != "gemini" || provider.VertexGemini() {
			return a, "unsupported_provider_or_profile"
		}
		if !geminiDecisionTextOnly(body) {
			return a, "media_input_not_bounded"
		}
		a.ReasoningBounded = true
	case "interactions":
		// The Gemini API alone serves the route.
		if !c.Features["quota_native_protocols"] || provider.Protocol != "gemini" || provider.VertexGemini() {
			return a, "unsupported_provider_or_profile"
		}
		a.OutputTokens, estimate, reason = quotaInteractionRequest(c, body)
		// max_output_tokens includes thought tokens, as on GenerateContent.
		a.ReasoningBounded = true
	case "embeddings":
		if !c.Features["quota_embeddings"] || !quotaEmbeddingProvider(provider, target) {
			return a, "unsupported_provider_or_profile"
		}
		estimate, reason = quotaEmbeddingRequest(body, provider.Protocol != "openai")
		a.ReasoningBounded = true
	default:
		return a, "unsupported_operation_or_routing"
	}
	if reason != "" {
		return a, reason
	}
	if capability == "chat" || capability == "responses" || capability == compactDialect {
		// The tier the request asks for decides which approved prices the
		// reservation holds.
		// quotaChatRequest and quotaResponsesRequest refused a tier that is
		// not a bounded name.
		tier, _ := requestedServiceTier(body)
		a.ServiceTier = config.RequestedPriceTier(tier)
	}
	if capability == "generate_content" {
		// quotaGeminiRequest refused a tier Gemini does not document.
		a.ServiceTier, _ = quotaGeminiRequestedTier(body)
	}
	if capability == "interactions" {
		a.ServiceTier, _ = quotaInteractionTier(body)
	}
	a.InputTokens = estimate.inputTokens(payload)
	a.Images = estimate.images
	if len(estimate.toolModels) > 0 {
		// The other models the request reaches, each at its rate.
		if a.Parts, reason = quotaToolModelParts(c, provider, a, estimate.images, estimate.toolModels); reason != "" {
			return a, reason
		}
	}
	floors, unvouched, bounded := estimate.imageFloors(quotaImageRulesFor(provider, target.Model, capability))
	if !bounded {
		return a, "media_input_not_bounded"
	}
	a.ImageFloors, a.ImageURLs = floors, unvouched
	// Each bounded page is an image of a known cost: the rate's per-image
	// ceiling approves it, and its tokens settle as image input.
	a.Images += int64(len(pageFloors))
	a.ImageFloors = append(a.ImageFloors, pageFloors...)
	// The reservation holds the input estimate and the shape to the
	// effective quota settings (input_limit, item_limit, tool_limit,
	// content_part_limit).
	a.Items, a.Tools, a.ContentParts = quotaShape(capability, body)
	return a, ""
}

// flagQuotaOverrun logs a measurement above its reservation, in tokens or
// in USD (a budget without a token ceiling overruns only in money). The
// settlement debits the excess in full and records the alert event in its
// own transaction (quotaOverrunAlertTx), so a burst loses none.
func (s *Server) flagQuotaOverrun(r *http.Request, res *store.QuotaReservation, t config.QuotaTokens) {
	measured := t.Input + t.Output
	var cost int64
	if res.Rate != nil {
		cost, _ = config.QuotaTokenCost(*res.Rate, t)
	}
	if measured <= res.ReservedTokens && (res.Rate == nil || cost <= res.ReservedUnits) {
		return
	}
	var reservedUSD, measuredUSD string
	if res.Rate != nil {
		reservedUSD, measuredUSD = res.ReservedUSD, config.QuotaUSD(cost)
	}
	s.log.WarnContext(r.Context(), "quota_reservation_overrun", "reservation_id", res.ID, "model", res.Model, "reserved_tokens", res.ReservedTokens, "measured_tokens", measured, "reserved_usd", reservedUSD, "measured_usd", measuredUSD)
}

// guardedQuotaPayload is the request the reservation is estimated from:
// with input guardrails on, the body as they left it, since a mask rewrites
// a match into a placeholder that can be longer than the match ("x" becomes
// "[REDACTED:<name>]"), and the provider bills what it receives. The other
// rewrites before the call (the target's model ID, the adapter's framing)
// change no billed text: framing is in the per-item allowance.
func guardedQuotaPayload(c *config.Config, body map[string]json.RawMessage, payload []byte) []byte {
	if !c.Features["guardrails"] || body == nil {
		return payload
	}
	sent, err := json.Marshal(body)
	if err != nil || len(sent) < len(payload) {
		// Keep the larger of the two: re-encoding drops the client's own
		// spacing, which the bound may as well keep.
		return payload
	}
	return sent
}

func (s *Server) prepareQuota(w http.ResponseWriter, r *http.Request, m *config.Model, capability string, payload []byte) bool {
	return s.prepareQuotaWire(w, r, m, capability, payload, nil)
}

// prepareQuotaWire is prepareQuota with the chat attempt's wire API
// (quotaProfileWire).
func (s *Server) prepareQuotaWire(w http.ResponseWriter, r *http.Request, m *config.Model, capability string, payload []byte, wire *quotaWire) bool {
	c := s.current(r)
	if !c.Features["budget_limits"] && !c.Features["tpm_limits"] {
		return true
	}
	if guardrailModerationCall(r, capability) {
		return true
	}
	u := usageFor(r)
	if u == nil || s.quotaRepository() == nil {
		s.fail(w, r, 503, "quota_unavailable", "Quota admission unavailable", errNoStorage)
		return false
	}
	if u.quota != nil {
		return true
	}
	if !s.captureAttribution(w, r) {
		return false
	}
	if call := providerBatchCallOf(r.Context()); call != nil && !call.stage {
		// A provider batch line's result settles the hold staged
		// for it; it is never admitted again, since the provider already
		// ran it.
		s.adoptProviderBatchHold(r, u, m, capability, payload, wire, call.hold)
		return true
	}
	background := capability == "responses" && backgroundResponsesEnabled(c) && responsesBackgroundRequested(payload) ||
		capability == "interactions" && backgroundInteractionsEnabled(c) && interactionBackground(payload)
	if background && s.backgroundResponses() == nil {
		problem(w, 422, "quota_profile_unsupported", "Protected background responses need the PostgreSQL store (reason: background_tracking_unavailable)")
		return false
	}
	a := s.quotaAdmission(r, u, m, capability, payload, wire)
	reason := a.ProfileError
	ctx, cancel := s.admissionContext(r.Context())
	reservation, e := s.quotaRepository().ReserveQuota(ctx, c.Quotas, a)
	cancel()
	if e != nil {
		var exceeded *store.QuotaExceeded
		switch {
		case errors.As(e, &exceeded):
			s.logQuotaTemporaryDenial(r.Context(), exceeded)
			if exceeded.Fallback != "" {
				if u.allowanceFallback != nil && u.allowanceFallback(exceeded.Fallback) {
					return false
				}
				if u.allowanceFallback == nil {
					s.refuseFallback(w, r, "allowance", "ingress_unsupported")
				}
			}
			s.quotaExceeded(w, r, exceeded)
		case customerQuotaError(w, e):
		case errors.Is(e, store.ErrQuotaProfile):
			if reason == "" && a.ProviderID != "" && a.EstimatedRate == nil &&
				!targetPriceable(c, u.model, config.Target{Provider: a.ProviderID, Model: a.UpstreamModel}, capability, s.cachedValuationFeeds(c)) {
				modelPriceRequired(w, u.model)
				return false
			}
			// The reason names the field family that left the profile, so an
			// agent author can see what to drop; it never echoes the body.
			var limit *store.QuotaProfileLimit
			if errors.As(e, &limit) {
				reason = limit.Reason
			}
			if reason == "" {
				reason = "approved_rate_or_bounds_required"
				if a.Images > 0 {
					reason = "image_ceiling_not_approved_or_exceeded"
				} else if !a.ReasoningBounded {
					reason = "approved_rate_missing_or_requires_max_completion_tokens"
				}
			}
			problem(w, 422, "quota_profile_unsupported", "Protected requests require an enabled bounded protocol profile, a single target, explicit output limit where applicable and an approved exact rate (reason: "+reason+")")
		default:
			s.failAs(w, r, "quota_admission_failed", 503, "quota_unavailable", "Quota state unavailable or base changed; provider was not called", e)
		}
		return false
	}
	if reservation != nil {
		u.quota = &quotaRequest{reservation: reservation, profile: capability, images: a.Images > 0, requestedTier: a.ServiceTier, imageTokens: a.ImageOutputs > 0, background: background}
		w.Header().Set("X-Gateway-Quota-Reservation", reservation.ID)
		setQuotaRemaining(w.Header(), reservation)
	}
	return true
}

// quotaAdmission is the admission this request reserves: the profile of its
// payload, with ProfileError naming why it fits none, and the caller's
// identity and enforced dimensions.
func (s *Server) quotaAdmission(r *http.Request, u *usageState, m *config.Model, capability string, payload []byte, wire *quotaWire) store.QuotaAdmission {
	c := s.current(r)
	a, reason := quotaProfileWire(c, m, capability, payload, wire)
	if capability == "image_edits" {
		a, reason = quotaImageEditProfile(c, m, payload, r.Header.Get("Content-Type"))
	}
	if capability == "audio_transcriptions" {
		a, reason = quotaMultipartProfile(c, m, payload, r.Header.Get("Content-Type"))
	}
	if capability == "realtime" {
		// A session has no body to estimate and no output ceiling, and its
		// audio tokens have no measurement contract: it cannot be reserved.
		reason = "realtime_session_not_reservable"
	}
	if capability == "generate_content" && strings.Contains(r.URL.Path, ":streamGenerateContent") && (!c.Features["quota_streaming"] || !c.Features["stream_usage"]) {
		reason = "stream_profile_not_supported"
	}
	if a.ProviderID == "" && m != nil {
		seen := map[string]bool{}
		for _, target := range m.Targets {
			if !seen[target.Provider] {
				seen[target.Provider] = true
				a.ProviderCandidates = append(a.ProviderCandidates, target.Provider)
			}
		}
	}
	if providerBatchStaging(r) {
		// A provider batch line is held at the batch tier's approved
		// prices, and at least the standard one. Token-per-minute
		// and per-day ceilings protect the provider's synchronous capacity,
		// which a provider batch does not use: only budgets hold it.
		a.ServiceTier = config.BatchServiceTier
	}
	a.ProfileError = reason
	a.ID = corekit.RandomHex(16)
	s.quotaIdentity(r, u, m, &a)
	if providerBatchStaging(r) {
		a.EnforceTPM, a.EnforceTPD = false, false
	}
	if u != nil && u.subscription != "" {
		// A person's own plan pays, so no dollar budget counts the
		// request; token ceilings still do.
		a.EnforceBudget = false
	}
	s.captureBudgetEstimate(c, &a, capability)
	return a
}

// quotaIdentity fills the caller's identity and the enforced dimensions of
// an admission: what a policy is matched against.
func (s *Server) quotaIdentity(r *http.Request, u *usageState, m *config.Model, a *store.QuotaAdmission) {
	c := s.current(r)
	span := telemetry.FromContext(r.Context())
	a.RequestID = span.RequestID
	a.TraceID = span.TraceID
	a.KeyID = u.keyID
	a.TeamID = u.team
	a.ProjectID = u.projectID
	if u.ownerKind == config.OwnerKindUser {
		a.OwnerUserID = u.ownerID
	}
	if c.Features["end_user_budgets"] {
		a.EndUser = u.endUser
	}
	a.Client = requestClient(c, r, u)
	a.Model = u.model
	a.AttributionGroupsEnabled = c.Features["attribution_groups"]
	a.AttributionGroup = u.attribution.Group
	a.Tenant = u.organization
	a.CustomerOrg, a.CustomerTeam, a.CustomerMember = u.customer.Org, u.customer.Team, u.customer.Member
	if m != nil {
		a.CanonicalModel = m.ID
	}
	applyQuotaFlags(c, a)
	a.ReportRemaining = c.Server.ResponseHeaders.QuotaRemaining
}

// applyQuotaFlags sets the enforced dimensions and the operator controls of
// an admission from the configuration: one place for the live admission
// and the backfill of an off period.
func applyQuotaFlags(c *config.Config, a *store.QuotaAdmission) {
	a.EnforceTPM = c.Features["tpm_limits"]
	a.EnforceTPD = c.Features["tpd_limits"] && c.Features["tpm_limits"]
	a.EnforceBudget = c.Features["budget_limits"]
	a.CalendarBudgetsEnabled = c.Features["calendar_budget_periods"]
	a.LifetimeBudgetsEnabled = c.Features["lifetime_budget_limits"]
	a.CustomerBudgetWindowsEnabled = c.Features["customer_budget_windows"]
	a.HierarchicalQuotasEnabled = c.Features["hierarchical_quotas"]
	a.AIToolBudgetsEnabled = c.Features[config.AIToolBudgetsFlag]
	a.TemporaryBudgetIncreasesEnabled = c.Features["temporary_budget_increases"]
	a.GlobalBudgetsEnabled = c.Features["global_budget_limits"]
	a.ProviderBudgetsEnabled = c.Features["provider_budget_limits"]
}

// quotaExceeded answers a reservation over a quota policy, naming the
// policy, its ceiling and when its window resets, and records the refusal
// on the request span and in the refusal metric. A request whose own
// reservation is larger than the whole limit of one of the caller's own
// ceilings is final (quotaFinal): it is answered 422
// quota_request_exceeds_limit with no Retry-After, so a client SDK does not
// retry it; 429 quota_exceeded is for a request that does not fit now.
func (s *Server) quotaExceeded(w http.ResponseWriter, r *http.Request, exceeded *store.QuotaExceeded) {
	s.quotaRefused(w, r, exceeded, quotaRefusalMessage(exceeded))
}

// quotaRefused is quotaExceeded with the message the caller built.
func (s *Server) quotaRefused(w http.ResponseWriter, r *http.Request, exceeded *store.QuotaExceeded, message string) {
	spanQuotaRefusal(r, exceeded)
	s.countQuotaRefusal(exceeded)
	if exceeded.RetryAfter > 0 && !quotaFinal(exceeded) {
		w.Header().Set("Retry-After", strconv.Itoa(exceeded.RetryAfter))
	}
	w.Header().Set("X-Gateway-Quota-Policy", exceeded.PolicyID)
	w.Header().Set("X-Gateway-Quota-Dimension", exceeded.Dimension)
	if exceeded.Child {
		// A per-child template counter refused, not the parent total.
		w.Header().Set("X-Gateway-Quota-Scope", "child")
	}
	if exceeded.Subject == config.QuotaClientSubject {
		// A clients policy's own counter refused: this tool's
		// ceiling, not the subject's total.
		w.Header().Set("X-Gateway-Quota-Scope", "client")
	}
	if quotaFinal(exceeded) {
		problem(w, 422, quotaRequestExceedsLimit, message)
		return
	}
	problem(w, 429, "quota_exceeded", message)
}

// quotaFinal says a refusal is final: the request's own reservation is
// larger than the whole limit of one of the caller's own ceilings (its key,
// team, user, end user or a per-child counter), so it is answered 422
// quota_request_exceeds_limit with no Retry-After. Over another subject's
// whole limit (global, provider, model, organization, customer, a client's)
// the answer is the ordinary 429 quota_exceeded with the window's
// Retry-After and no limit: a boundary between the two would let a key
// holder bisect max_tokens, for free, to learn a ceiling the operator does
// not disclose. Every answer, span event and metric asks this, never
// ExceedsLimit alone.
func quotaFinal(exceeded *store.QuotaExceeded) bool {
	return exceeded.ExceedsLimit && ownQuotaSubject(exceeded)
}

// quotaRequestExceedsLimit is the code of the final refusal of a request
// whose reservation alone is larger than a policy's whole limit.
const quotaRequestExceedsLimit = "quota_request_exceeds_limit"

// quotaRefusalReason is a refusal's error code, the reason its span event
// and gateway_quota_refusals_total carry.
func quotaRefusalReason(exceeded *store.QuotaExceeded) string {
	if quotaFinal(exceeded) {
		return quotaRequestExceedsLimit
	}
	return "quota_exceeded"
}

func (s *Server) countQuotaRefusal(exceeded *store.QuotaExceeded) {
	if s.metrics != nil {
		s.metrics.QuotaRefusal(exceeded.Dimension, quotaRefusalReason(exceeded))
	}
}

// quotaWindowText describes a quota dimension's window for a message.
func quotaWindowText(dimension string) string {
	switch dimension {
	case "tokens":
		return "per minute"
	case "tokens_day":
		return "per UTC day"
	case "day", "week", "month", "quarter", "year":
		return "per UTC calendar " + dimension
	case "lifetime":
		return "for the policy's lifetime"
	}
	return "per window"
}

// quotaLimitText is a refusing counter's ceiling: exact US$ for money,
// tokens for a token dimension. A soft budget's internal ceiling (the
// largest counter) is never a real limit and reaches no message.
//
// Only the caller's own ceilings are disclosed (its key, team, user, end
// user or a per-child counter): a global, provider, model, organization or
// customer ceiling belongs to the operator's financial inventory, which a
// tenant does not see, so its refusal names the policy and the reset only.
func quotaLimitText(exceeded *store.QuotaExceeded) string {
	if exceeded.Limit <= 0 || exceeded.Limit == math.MaxInt64 || !ownQuotaSubject(exceeded) {
		return ""
	}
	if quotarepo.TokenDimension(exceeded.Dimension) {
		return strconv.FormatInt(exceeded.Limit, 10) + " tokens"
	}
	return "US$" + config.QuotaUSD(exceeded.Limit)
}

func ownQuotaSubject(exceeded *store.QuotaExceeded) bool {
	return quotarepo.OwnSubject(exceeded.Subject, exceeded.Child)
}

// quotaRefusalMessage tells the client which policy refused, what it allows
// and when it resets. Everything in it is operator configuration or the
// database clock (the policy id is already in X-Gateway-Quota-Policy). A
// final refusal (quotaFinal) of a model request names its reservation and
// the output limit to lower.
func quotaRefusalMessage(exceeded *store.QuotaExceeded) string {
	return quotaRefusalMessageFor(exceeded, quotaRequestReservation)
}

// quotaRefusalMessageFor is quotaRefusalMessage with what the request's
// reservation is made of, for a final refusal.
func quotaRefusalMessageFor(exceeded *store.QuotaExceeded, made quotaReservation) string {
	if quotaFinal(exceeded) {
		return quotaOverWholeLimitMessage(exceeded, made)
	}
	kind := "Budget"
	if quotarepo.TokenDimension(exceeded.Dimension) {
		kind = "Token"
	}
	msg := kind + " limit exceeded"
	if exceeded.PolicyID != "" {
		msg += ": policy " + exceeded.PolicyID
		if exceeded.Child {
			msg += " (per child)"
		}
	}
	if limit := quotaLimitText(exceeded); limit != "" {
		msg += " allows " + limit + " " + quotaWindowText(exceeded.Dimension)
	}
	switch {
	case !exceeded.ResetsAt.IsZero():
		msg += "; it resets at " + exceeded.ResetsAt.UTC().Format(time.RFC3339)
	case exceeded.Dimension == "lifetime":
		msg += "; a lifetime budget never resets"
	}
	return msg
}

// quotaReservation is what a final refusal's reservation is made of and how
// the caller can make the request fit.
type quotaReservation struct{ madeOf, hint string }

// A model request reserves its input estimate plus its output limit, set by
// a field of the request (or of a realtime session or response); a priced
// call (quota_calls.go) its approved per-call price, which no request field
// lowers.
var (
	quotaRequestReservation  = quotaReservation{" for its input estimate plus its output limit", "lower max_tokens (or max_output_tokens), or use a model whose target sets a smaller max_output_tokens"}
	quotaRealtimeReservation = quotaReservation{" for its input estimate plus its output limit", "lower max_output_tokens (or max_response_output_tokens) in the session or the response"}
	quotaCallReservation     = quotaReservation{" at its approved per-call rate", "lower the call's approved rate"}
)

// quotaOverWholeLimitMessage explains a final refusal: the request's own
// reservation (at least this much when the guardrail precheck refused it)
// is larger than the whole limit. The limit is named only when it is the
// caller's own (quotaLimitText). No window admits the request at that
// limit, but a raised limit can, a temporary budget increase included, so
// the message says so instead of promising it never fits.
func quotaOverWholeLimitMessage(exceeded *store.QuotaExceeded, made quotaReservation) string {
	kind, reserved, raised := "budget", "US$"+config.QuotaUSD(exceeded.Reserved), "unless the limit is raised (a temporary budget increase included)"
	if quotarepo.TokenDimension(exceeded.Dimension) {
		kind, reserved, raised = "token", strconv.FormatInt(exceeded.Reserved, 10)+" tokens", "unless the policy's limit is raised"
	}
	msg := "Request exceeds the " + kind + " limit: policy " + exceeded.PolicyID
	if exceeded.Child {
		msg += " (per child)"
	}
	if limit := quotaLimitText(exceeded); limit != "" {
		msg += " allows " + limit + " " + quotaWindowText(exceeded.Dimension) + ", and this request reserves at least " + reserved
	} else {
		msg += " has a smaller limit than this request reserves (at least " + reserved + ")"
	}
	return msg + made.madeOf + ", so no window can admit it " + raised + "; " + made.hint
}

// guardrailQuotaPrecheck runs right before a moderation guardrail's first
// check; margin is how long the guardrails left may still take. It returns
// false when it answered the request.
type guardrailQuotaPrecheck func(margin time.Duration) bool

// precheckQuota refuses a guarded request, before a moderation guardrail
// calls its provider, when the quota admission that follows the guardrails
// is certain to refuse it. A provider that bills moderation
// would otherwise charge a check for a request already bound to answer 429.
//
// The admission estimates the request as the guardrails leave it, and a
// mask can make the text longer or shorter, so the precheck asks about a
// lower bound that no rewrite can lower: the fixed input allowance every
// token estimate carries (quotaInputAllowance) instead of the text, and
// what guardrails never touch as it is (the output ceiling, the images and
// the shape: a mask replaces strings, never parts or items). The store
// refuses that bound only where every larger reservation is refused too,
// counting neither open reservations nor a window that may end first
// (store.PrecheckQuota), so a request the admission would admit is never
// refused here; the answer is the admission's 429 for that policy. Everything else (no applicable policy, a profile or settings
// refusal, storage trouble, an adapter without the precheck) lets the
// guardrails run and leaves the answer to the admission, as before.
func (s *Server) precheckQuota(w http.ResponseWriter, r *http.Request, m *config.Model, capability string, payload []byte, wire *quotaWire, margin time.Duration) bool {
	c := s.current(r)
	if !c.Features["budget_limits"] && !c.Features["tpm_limits"] {
		return true
	}
	u := usageFor(r)
	prechecker, ok := s.quotaRepository().(quotarepo.Prechecker)
	if u == nil || u.quota != nil || !ok {
		return true
	}
	if !s.captureAttribution(w, r) {
		return false
	}
	a := s.quotaAdmission(r, u, m, capability, payload, wire)
	a.InputTokens = quotaInputAllowance
	ctx, cancel := s.admissionContext(r.Context())
	e := prechecker.PrecheckQuota(ctx, c.Quotas, a, margin)
	if errors.Is(e, quotarepo.ErrQuotaGlobalDisabled) || errors.Is(e, quotarepo.ErrQuotaProviderDisabled) {
		cancel()
		s.fail(w, r, 503, "quota_unavailable", "Applicable monetary scope is disabled", e)
		return false
	}
	if errors.Is(e, quotarepo.ErrQuotaLifetimeDisabled) {
		cancel()
		s.fail(w, r, 503, "quota_unavailable", "Lifetime budget period is disabled", e)
		return false
	}
	if errors.Is(e, quotarepo.ErrQuotaCalendarDisabled) {
		cancel()
		s.fail(w, r, 503, "quota_unavailable", "Calendar budget period is disabled", e)
		return false
	}

	cancel()
	var exceeded *store.QuotaExceeded
	if !errors.As(e, &exceeded) {
		return true
	}
	s.logQuotaTemporaryDenial(r.Context(), exceeded)
	if s.log != nil {
		s.log.InfoContext(r.Context(), "quota_precheck_refused", "request_id", requestIDOf(r), "policy_id", exceeded.PolicyID, "dimension", exceeded.Dimension)
	}
	s.quotaExceeded(w, r, exceeded)
	return false
}

// guardrailModerationCall reports the gateway's own call to a moderation
// guardrail. It is exempt from budget and token
// admission (no reservation, no refusal and nothing counted against the
// caller's budget, TPM or TPD) and from the caller's RPM. Moderation has no
// quota profile, so admitting it would refuse the check under every covering
// policy and, with on_error: block, every guarded request; counting it for
// RPM refused it under a tight rpm and, with on_error: allow, let the
// guarded request through unchecked. The check is the operator's, not the
// caller's; the guarded request itself is still counted, reserved and
// settled as usual, and the call stays in the request log (internal) and
// the usage ledger.
//
// Both halves of the marker are set only in process: the context key type
// is unexported, so only internalCall can set it, and GuardrailCall is never
// configured or serialized, so only checkModeration sets it. A client
// calling /v1/moderations, and every other internal call, is admitted as
// before.
func guardrailModerationCall(r *http.Request, capability string) bool {
	k, _ := r.Context().Value(internalCallerKey{}).(*config.Key)
	return capability == "moderations" && k != nil && k.GuardrailCall
}

// quotaOutcome says whether any provider attempt started and whether the
// measurement is known. It is known when the provider proved the end of a
// valid answer; the client side (a failed write, or a disconnect that
// cancels the request right after the terminal event) does not change what
// the provider served and billed, so it does not hold the reservation.
func quotaOutcome(u *usageState, status int) (noAttempt, known bool) {
	if u.durable == nil {
		return true, false
	}
	attempts, _, _ := u.durable.snapshot()
	return attempts == 0, u.quota.responseValid && status >= 200 && status < 300 && u.durable.complete()
}
func observeQuotaResponse(u *usageState, payload []byte) {
	if u == nil || u.quota == nil {
		return
	}
	q := u.quota
	q.responseValid = false
	if q.meter != nil {
		// A translated answer is measured by its adapter (providerMeter).
		return
	}
	body, err := quotaJSONObject(payload)
	if err != nil {
		return
	}
	if q.reservation.Unit != "" {
		count, valid := quotaMediaResponse(q, body)
		if valid {
			zero := int64(0)
			q.responseValid = true
			q.reportedInput, q.reportedOutput = &zero, &zero
			q.reportedUnits = &count
		}
		return
	}
	rate := config.QuotaResponseModelRate(q.reservation.Rate, q.reservation.UpstreamModel, q.reservation.ResponseModels)
	var tokens config.QuotaTokens
	var valid bool
	if q.profile == compactDialect {
		tokens, valid = quotaCompactionMeasurement(q.reservation.UpstreamModel, body, rate)
	} else {
		tokens, valid = quotaJSONResponse(q.profile, q.reservation.UpstreamModel, body, rate, q.images)
	}
	if valid && q.profile == "generate_content" {
		// The header tier of a usage that names none; one that
		// contradicts the usage proves neither price.
		valid = u.geminiHeader.apply(&tokens, body["usageMetadata"]) == ""
	}
	if valid {
		q.responseValid = true
		field := "model"
		if q.profile == "generate_content" {
			field = "modelVersion"
		}
		q.responseModel, _ = body[field].(string)
		q.setTokens(tokens)
	}
}
func (s *Server) finishQuota(r *http.Request, status int) {
	u := usageFor(r)
	if u == nil || u.quota == nil || s.quotaRepository() == nil {
		return
	}
	if u.quota.async {
		return
	}
	if call := providerBatchCallOf(r.Context()); call != nil && !call.stage && !call.served {
		// A replay that stopped before the provider's answer: its
		// caller decides the hold from what the provider did.
		return
	}
	q := u.quota
	if q.meter != nil {
		q.useMeter()
	}
	noAttempt, known := quotaOutcome(u, status)
	tokens := q.tokens()
	if tokens != nil && providerBatchReplay(r) && config.StandardServiceTier(tokens.ServiceTier) {
		// Served by the provider's batch API.
		tokens.ServiceTier = config.BatchServiceTier
	}
	if known && tokens != nil {
		s.flagQuotaOverrun(r, q.reservation, *tokens)
	}
	if known && q.reservation.Unit == "" && !quotaPriced(q.reservation.Rate, tokens) {
		// A category the captured rate does not price (a cache read without
		// a cache price), or a service tier it does not approve, keeps the
		// reservation instead of becoming input at the standard price.
		known = false
	}
	if known && q.reservation.Rate != nil && tokens != nil && tokens.ServiceTier == "" && !config.StandardServiceTier(q.requestedTier) {
		// A tier asked for and not reported proves neither price.
		known = false
	}
	u.quotaProven = known && !noAttempt
	charge := store.ChargeSettlement{ReservationID: q.reservation.ID, Tokens: tokens, Known: known, NoAttempt: noAttempt, ResponseModel: q.responseModel}
	if q.reservation.Unit != "" {
		charge.Tokens = nil
		if q.reportedInput != nil && q.reportedOutput != nil {
			charge.Tokens = &config.QuotaTokens{Input: *q.reportedInput, Output: *q.reportedOutput}
		}
		charge.Unit, charge.Units = q.reservation.Unit, q.reportedUnits
	}
	if u.durable != nil && u.chargeReservation != "" && u.chargeReservation == q.reservation.ID {
		// The single charge: the receipt's finalization commits
		// this decision; nothing is written here.
		u.pendingCharge = &charge
		return
	}
	s.settleQuotaSeparately(r, charge)
}

// settleQuotaSeparately writes the quota decision in its own transactions:
// the measurement, then the settlement. It is the path without
// single_charge_settlement, and the fallback of a decided single charge
// whose usage event was never recorded.
func (s *Server) settleQuotaSeparately(r *http.Request, c store.ChargeSettlement) {
	ctx, cancel := s.admissionContext(context.Background())
	var e error
	if c.Known {
		if c.Unit != "" {
			var input, output *int64
			if c.Tokens != nil {
				input, output = &c.Tokens.Input, &c.Tokens.Output
			}
			e = s.quotaRepository().RecordQuotaMeasurement(ctx, c.ReservationID, input, output, c.Unit, c.Units, c.ResponseModel)
		} else {
			e = s.quotaRepository().RecordQuotaTokenMeasurement(ctx, c.ReservationID, *c.Tokens, "", nil, c.ResponseModel)
		}
	}
	known := c.Known
	if e != nil {
		u := usageFor(r)
		if u != nil && u.chargeReservation == c.ReservationID {
			// The fallback of a single charge: its receipt links the
			// reservation, and the recovery worker settles it from a
			// measurement that commits later, or holds it.
			cancel()
			u.quotaProven = false
			s.log.ErrorContext(r.Context(), "quota_settlement_failed", "reservation_id", c.ReservationID, "error", e)
			return
		}
		// Nothing would ever settle it later: the call has ended and its
		// usage is unproven, so the reservation is held as unknown
		//, never left "reserved" as if the call were running.
		s.log.WarnContext(r.Context(), "quota_measurement_failed", "reservation_id", c.ReservationID, "error", e)
		known = false
		cancel()
		ctx, cancel = s.admissionContext(context.Background())
	}
	if c.Unit != "" {
		e = s.quotaRepository().SettleQuotaUnits(ctx, c.ReservationID, c.Unit, c.Units, known, c.NoAttempt)
	} else {
		e = s.quotaRepository().SettleQuotaTokens(ctx, c.ReservationID, c.Tokens, known, c.NoAttempt)
	}
	cancel()
	if e != nil || known != c.Known {
		if u := usageFor(r); u != nil {
			u.quotaProven = false
		}
	}
	if e != nil {
		s.log.ErrorContext(r.Context(), "quota_settlement_failed", "reservation_id", c.ReservationID, "error", e)
	}
}
