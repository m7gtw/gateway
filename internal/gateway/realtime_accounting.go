package gateway

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
	"github.com/m7gtw/gateway/internal/tokenestimate"
	"github.com/m7gtw/gateway/internal/usagerepo"
)

// Realtime accounting: every response of a session is admitted
// on its own, like an HTTP request: RPM, then the quota reservation, then
// the durable receipt. It settles on response.done with the provider's
// usage; a response still in flight when the session ends keeps its
// reservation and its receipt becomes indeterminate.

const (
	// realtimeAudioTokensPerSecond converts user audio to input tokens for
	// the reservation. The provider documents about one token per 100 ms of
	// user audio; twice that keeps the estimate above it.
	realtimeAudioTokensPerSecond = 20
	// realtimeInputOverhead covers what the provider adds to each response's
	// input that the gateway does not see (default instructions, tools,
	// formatting), as the HTTP estimate does.
	realtimeInputOverhead = 4096
	// realtimeMaxInputEstimate is the protected profile's input ceiling.
	realtimeMaxInputEstimate = 2_000_000
	// pcm16 at 24 kHz mono, the provider's default input format.
	realtimeDefaultAudioBytesPerSecond = 48000
	// G.711 is 8 kHz, one byte per sample: the fewest bytes per second of
	// any format, so an unknown format is converted as if it were G.711.
	realtimeG711BytesPerSecond = 8000
	// realtimeLeaseWriteTimeout bounds the session lease heartbeat and its
	// release. They run in the session loop and on close, not for an
	// admission: a slow database must not stall drain or close for as long
	// as storage.database.admission_timeout allows (up to 30s). A heartbeat
	// that misses it is logged and retried at the next renewal.
	realtimeLeaseWriteTimeout = 2 * time.Second
)

// rtResponse is one response of the session, from its admission to its
// settlement.
type rtResponse struct {
	seq     int
	id      string // provider response ID; empty while pending
	eventID string // client event_id of response.create, to match an error
	started time.Time
	// mark is the session's cumulative new-input estimate when the response
	// was admitted: input appended after it belongs to the next response.
	mark        int64
	internalID  string // usage event and durable receipt ID
	reservation *store.QuotaReservation
	valuation   *valuationAttempt
	durable     *durableReceipt
	sent        bool
	// refused: the gateway refused a response the provider started on its
	// own and asked the provider to cancel it. Its usage is recorded, but
	// nothing was reserved for it.
	refused       bool
	refusedStatus int
}

// rtRefusal is the reason a response was not admitted, sent to the client
// as an error event.
type rtRefusal struct {
	code, message string
	retryAfter    int
	server        bool // a gateway failure rather than a limit the client hit
}

// rtUsage is a validated response.done usage block.
type rtUsage struct {
	input, output int64
	cached        *int64
	split         config.QuotaRealtimeTokens
	// priceable: the split is complete; a category the gateway cannot
	// price (image input) leaves the reservation held.
	priceable bool
}

type rtUsageJSON struct {
	InputTokens  *int64 `json:"input_tokens"`
	OutputTokens *int64 `json:"output_tokens"`
	TotalTokens  *int64 `json:"total_tokens"`
	InputDetails *struct {
		CachedTokens *int64 `json:"cached_tokens"`
		TextTokens   *int64 `json:"text_tokens"`
		AudioTokens  *int64 `json:"audio_tokens"`
		ImageTokens  *int64 `json:"image_tokens"`
	} `json:"input_token_details"`
	OutputDetails *struct {
		TextTokens  *int64 `json:"text_tokens"`
		AudioTokens *int64 `json:"audio_tokens"`
	} `json:"output_token_details"`
}

func rtCount(v *int64) (int64, bool) {
	if v == nil {
		return 0, true
	}
	return *v, *v >= 0 && *v <= 100_000_000
}

// parseRealtimeUsage validates the usage of a response.done. Without a
// valid total the response is not settled (its reservation stays held).
// Without a category split, input and output are priced at the higher of
// their text and audio rates, so a missing split never lowers the charge.
func parseRealtimeUsage(raw json.RawMessage, rate *config.QuotaRate) (*rtUsage, bool) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, false
	}
	var u rtUsageJSON
	if json.Unmarshal(raw, &u) != nil || u.InputTokens == nil || u.OutputTokens == nil {
		return nil, false
	}
	in, okIn := rtCount(u.InputTokens)
	out, okOut := rtCount(u.OutputTokens)
	if !okIn || !okOut {
		return nil, false
	}
	if u.TotalTokens != nil && *u.TotalTokens != in+out {
		return nil, false
	}
	result := &rtUsage{input: in, output: out, priceable: true}
	audioFirst := func(text, audio string) bool {
		if rate == nil || !config.QuotaRateHasAudio(*rate) {
			return true
		}
		t, _ := config.QuotaDecimalUnits(text)
		a, _ := config.QuotaDecimalUnits(audio)
		return a >= t
	}
	if d := u.InputDetails; d != nil && (d.TextTokens != nil || d.AudioTokens != nil) {
		text, ok1 := rtCount(d.TextTokens)
		audio, ok2 := rtCount(d.AudioTokens)
		image, ok3 := rtCount(d.ImageTokens)
		if !ok1 || !ok2 || !ok3 || text+audio+image != in {
			return nil, false
		}
		result.split.TextInput, result.split.AudioInput = text, audio
		result.priceable = image == 0
	} else if rate != nil && !audioFirst(rate.InputUSDPerMillion, rate.AudioInputUSDPerMillion) {
		result.split.TextInput = in
	} else {
		result.split.AudioInput = in
	}
	if d := u.InputDetails; d != nil && d.CachedTokens != nil {
		cached, ok := rtCount(d.CachedTokens)
		if !ok || cached > in {
			return nil, false
		}
		result.cached = &cached
	}
	if d := u.OutputDetails; d != nil && (d.TextTokens != nil || d.AudioTokens != nil) {
		text, ok1 := rtCount(d.TextTokens)
		audio, ok2 := rtCount(d.AudioTokens)
		if !ok1 || !ok2 || text+audio != out {
			return nil, false
		}
		result.split.TextOutput, result.split.AudioOutput = text, audio
	} else if rate != nil && !audioFirst(rate.OutputUSDPerMillion, rate.AudioOutputUSDPerMillion) {
		result.split.TextOutput = out
	} else {
		result.split.AudioOutput = out
	}
	return result, true
}

// rtOutputLimit reads a max output setting: a number, "inf", or absent.
// It reports set=false when absent; value nil means "inf" (the configured
// default applies). A value the provider would reject counts as "inf".
func rtOutputLimit(raw json.RawMessage) (value *int64, set bool) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, false
	}
	var n int64
	if json.Unmarshal(raw, &n) == nil && n >= 1 {
		return &n, true
	}
	return nil, true
}

// rtAudioRate reads an input audio format, beta ("pcm16", "g711_ulaw") or
// GA ({"type": "audio/pcm", "rate": 24000}), as bytes per second.
func rtAudioRate(raw json.RawMessage) (int64, bool) {
	if len(raw) == 0 || string(raw) == "null" {
		return 0, false
	}
	var name string
	if json.Unmarshal(raw, &name) == nil {
		switch name {
		case "pcm16":
			return realtimeDefaultAudioBytesPerSecond, true
		case "g711_ulaw", "g711_alaw":
			return realtimeG711BytesPerSecond, true
		}
		return realtimeG711BytesPerSecond, true
	}
	var f struct {
		Type string `json:"type"`
		Rate int64  `json:"rate"`
	}
	if json.Unmarshal(raw, &f) == nil && f.Type == "audio/pcm" {
		if f.Rate >= 8000 && f.Rate <= 48000 {
			return f.Rate * 2, true
		}
		return realtimeDefaultAudioBytesPerSecond, true
	}
	return realtimeG711BytesPerSecond, true
}

type rtSessionFields struct {
	MaxResponseOutputTokens json.RawMessage `json:"max_response_output_tokens"`
	MaxOutputTokens         json.RawMessage `json:"max_output_tokens"`
	InputAudioFormat        json.RawMessage `json:"input_audio_format"`
	Audio                   *struct {
		Input *struct {
			Format json.RawMessage `json:"format"`
		} `json:"input"`
	} `json:"audio"`
}

func (f rtSessionFields) outputLimit() (*int64, bool) {
	if v, set := rtOutputLimit(f.MaxOutputTokens); set {
		return v, true
	}
	return rtOutputLimit(f.MaxResponseOutputTokens)
}

func (f rtSessionFields) audioRate() (int64, bool) {
	if f.Audio != nil && f.Audio.Input != nil {
		if r, ok := rtAudioRate(f.Audio.Input.Format); ok {
			return r, true
		}
	}
	return rtAudioRate(f.InputAudioFormat)
}

// applySession updates the session's accounting parameters. What the
// provider confirms (session.created, session.updated) replaces them; what
// the client asks (session.update) applies at once only when it makes the
// estimate larger, since the provider may still refuse it.
func (rs *rtSession) applySession(raw json.RawMessage, confirmed bool) {
	var f rtSessionFields
	if len(raw) == 0 || json.Unmarshal(raw, &f) != nil {
		return
	}
	rs.mu.Lock()
	defer rs.mu.Unlock()
	if confirmed {
		rs.confirmCap(f)
	}
	if limit, set := f.outputLimit(); set {
		if confirmed || rs.outputLimit(limit) > rs.outputLimit(rs.maxOutput) {
			rs.maxOutput = limit
		}
	}
	if rate, set := f.audioRate(); set && (confirmed || rate < rs.audioBytesPerSecond) {
		rs.audioBytesPerSecond = rate
	}
}

// outputLimit resolves a limit to tokens; "inf" or absent is the default.
// Under an output ceiling no response can produce more than the
// cap, so the reservation is never larger. Caller holds rs.mu or owns rs.
func (rs *rtSession) outputLimit(v *int64) int64 {
	n := rs.cfg.Realtime.MaxOutputTokens()
	if v != nil {
		n = *v
	}
	if rs.capped != nil && rs.capped.maxOutput > 0 && n > int64(rs.capped.maxOutput) {
		n = int64(rs.capped.maxOutput)
	}
	return n
}

// addAudio counts appended audio (base64) as estimated input tokens.
func (rs *rtSession) addAudio(encodedLen int) {
	if encodedLen <= 0 {
		return
	}
	bytes := int64(base64.StdEncoding.DecodedLen(encodedLen))
	rs.mu.Lock()
	rate := rs.audioBytesPerSecond
	// Round up: a fraction of a second still costs tokens.
	rs.newInput += (bytes*realtimeAudioTokensPerSecond + rate - 1) / rate
	rs.mu.Unlock()
}

// addText counts text the client added as one token per byte, the same
// upper bound the HTTP estimate uses.
func (rs *rtSession) addText(n int) {
	rs.mu.Lock()
	rs.newInput += int64(n)
	rs.mu.Unlock()
}

// addItem counts a conversation item: audio parts by their duration, the
// rest by its encoded size.
func (rs *rtSession) addValuationText(raw json.RawMessage) {
	count := tokenestimate.Count(rs.quotaBase.UpstreamModel, string(valuationText(nil, raw)))
	rs.mu.Lock()
	rs.estimatedTextInput = min(rs.estimatedTextInput+count, 100_000_000)
	rs.mu.Unlock()
}

func (rs *rtSession) addItem(raw json.RawMessage) {
	rs.addValuationText(raw)
	var item struct {
		Content []json.RawMessage `json:"content"`
	}
	if json.Unmarshal(raw, &item) != nil {
		rs.addText(len(raw))
		return
	}
	rest := len(raw)
	for _, part := range item.Content {
		var p struct {
			Audio string `json:"audio"`
		}
		if json.Unmarshal(part, &p) == nil && p.Audio != "" {
			rs.addAudio(len(p.Audio))
			rest -= len(p.Audio)
		}
	}
	rs.addText(max(rest, 0))
}

// estimate is the reservation of the next response: the provider bills the
// whole conversation again on every response, so the last response's input
// and output, plus what was added since, plus the fixed overhead. Caller
// holds rs.mu.
func (rs *rtSession) estimate(override *int64, overrideSet bool) (int64, int64) {
	in := rs.prevInput + rs.prevOutput + (rs.newInput - rs.doneMark) + realtimeInputOverhead
	out := rs.outputLimit(rs.maxOutput)
	if overrideSet {
		out = rs.outputLimit(override)
	}
	return in, out
}

// admit runs the per-response admission. Nothing here holds rs.mu across
// database I/O.
func (rs *rtSession) admit(override *int64, overrideSet bool, eventID string) (*rtResponse, *rtRefusal) {
	rs.mu.Lock()
	if rs.closing {
		rs.mu.Unlock()
		return nil, &rtRefusal{code: "session_closing", message: "The session is closing; no new response is admitted", server: true}
	}
	in, out := rs.estimate(override, overrideSet)
	textInput := rs.estimatedTextInput
	rs.seq++
	resp := &rtResponse{seq: rs.seq, eventID: eventID, started: time.Now(), mark: rs.newInput, internalID: corekit.RandomHex(16)}
	rs.mu.Unlock()
	c := rs.s.config.Load()
	s := rs.s
	if c.Features["usage_valuation"] || rs.cfg.Features["durable_usage"] {
		provider, model := rs.quotaBase.ProviderID, rs.quotaBase.UpstreamModel
		pricingConfig := c
		feeds := s.cachedValuationFeeds(c)
		if rs.usage != nil && !targetPriceable(c, rs.quotaBase.Model, config.Target{Provider: provider, Model: model}, "realtime", feeds) && rs.usage.valuationFeeds != nil {
			pricingConfig, feeds = rs.cfg, rs.usage.valuationFeeds
		}
		rate, reason, _ := resolveValuationRate(pricingConfig, rs.quotaBase.Model, provider, model, "realtime", feeds)
		resp.valuation = &valuationAttempt{rate: rate, reason: reason, provider: provider, model: model, inputBound: textInput,
			evidence: estimateEvidenceFromFeeds(pricingConfig, provider, model, "realtime", feeds)}
	}

	ctx, cancel := rs.s.admissionContext(context.Background())
	defer cancel()
	ctx = telemetry.ContextWithSpan(ctx, telemetry.FromContext(rs.r.Context()))
	if refusal := rs.featurePlanRefusal(ctx, c); refusal != nil {
		return nil, refusal
	}
	// RPM first, as on an HTTP request: each response counts once.
	if policies := rpmPolicies(c, rs.key, rs.usage); len(policies) > 0 {
		rs.setEnforced()
		if s.quotaRepository() == nil {
			return nil, &rtRefusal{code: "rate_limit_unavailable", message: "Rate limit storage unavailable", server: true}
		}
		observed, err := s.admitRPMObserving(ctx, policies)
		if err == nil {
			s.reportWouldLimit(ctx, c, nil, policies, observed)
		}
		if err != nil {
			var exceeded *store.RateLimitExceeded
			if errors.As(err, &exceeded) {
				return nil, &rtRefusal{code: "rate_limit_exceeded", message: rateRefusalMessage(exceeded), retryAfter: exceeded.RetryAfter}
			}
			s.log.ErrorContext(rs.r.Context(), "realtime_rate_limit_failed", "realtime_session_id", rs.id, "error", err)
			return nil, &rtRefusal{code: "rate_limit_unavailable", message: "Rate limit storage unavailable", server: true}
		}
	}
	// A fresh response gets its own model admission; session-owned usage
	// must never suppress response two. The legacy group above stays spent
	// if a model/key-model window now refuses the response.
	rateAlias := rs.usage.model
	if model, _ := c.ResolveModel(rateAlias); model != nil {
		rateAlias = model.ID
	}
	if len(modelRatePolicies(c, rs.key, rateAlias)) > 0 {
		rs.setEnforced()
	}
	if err := s.admitModelRateGroup(ctx, c, rs.key, rateAlias, nil); err != nil {
		var exceeded *store.RateLimitExceeded
		if errors.As(err, &exceeded) {
			return nil, &rtRefusal{code: "rate_limit_exceeded", message: rateRefusalMessage(exceeded), retryAfter: exceeded.RetryAfter}
		}
		s.log.ErrorContext(rs.r.Context(), "realtime_model_rate_limit_failed", "realtime_session_id", rs.id, "error", err)
		return nil, &rtRefusal{code: "rate_limit_unavailable", message: "Model request rate storage unavailable", server: true}
	}
	if c.Features["budget_limits"] || c.Features["tpm_limits"] {
		if s.quotaRepository() == nil {
			return nil, &rtRefusal{code: "quota_unavailable", message: "Quota admission unavailable", server: true}
		}
		a := rs.quotaBase
		a.ID = corekit.RandomHex(16)
		a.InputTokens, a.OutputTokens = in, out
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
		if in > realtimeMaxInputEstimate {
			a.ProfileError = "input_limit"
		}
		s.captureBudgetEstimate(c, &a, "realtime")
		reservation, err := s.quotaRepository().ReserveQuota(ctx, c.Quotas, a)
		if err != nil {
			rs.setEnforced()
			var exceeded *store.QuotaExceeded
			switch {
			case errors.As(err, &exceeded):
				rs.s.logQuotaTemporaryDenial(rs.r.Context(), exceeded)
				rs.s.countQuotaRefusal(exceeded)
				if quotaFinal(exceeded) {
					// No window can admit it: a final refusal, no retry_after.
					return nil, &rtRefusal{code: quotaRequestExceedsLimit, message: quotaRefusalMessageFor(exceeded, quotaRealtimeReservation)}
				}
				code := "budget_exceeded"
				switch exceeded.Dimension {
				case "tokens":
					code = "tpm_exceeded"
				case "tokens_day":
					code = "tpd_exceeded"
				}
				return nil, &rtRefusal{code: code, message: "Quota policy " + exceeded.PolicyID + " has no room for this response", retryAfter: exceeded.RetryAfter}
			case errors.Is(err, store.ErrQuotaProfile):
				return nil, &rtRefusal{code: "quota_profile_unsupported", message: "This response cannot be reserved under the applicable quota policy"}
			default:
				s.log.ErrorContext(rs.r.Context(), "realtime_quota_admission_failed", "realtime_session_id", rs.id, "error", err)
				return nil, &rtRefusal{code: "quota_unavailable", message: "Quota state unavailable; the response was not sent", server: true}
			}
		}
		if reservation != nil {
			if resp.valuation != nil && reservation.Rate != nil {
				resp.valuation.awaitingApproval = reservation.Rate.Estimated
			}
			if resp.valuation != nil && reservation.Rate != nil && !reservation.Rate.Estimated {
				resp.valuation.evidence.Approved = usagerepo.ApprovedRateSnapshot(*reservation.Rate)
			}
			rs.setEnforced()
			resp.reservation = reservation
		}
	}
	if rs.cfg.Features["durable_usage"] {
		e := rs.event(resp, 0)
		var err error = errNoStorage
		recoveryEstimate := resp.valuation.recoveryEstimate()
		if recoveryEstimate == nil {
			rs.releaseReservation(resp)
			return nil, &rtRefusal{code: "model_price_required", message: "The model alias requires a price before the response can be sent"}
		}
		if s.usageRepository() != nil {
			err = s.usageRepository().BeginDurableUsage(ctx, resp.internalID, e, recoveryEstimate)
		}
		if err != nil {
			s.log.ErrorContext(rs.r.Context(), "durable_receipt_failed", "realtime_session_id", rs.id, "error", err)
			rs.releaseReservation(resp)
			return nil, &rtRefusal{code: "durable_usage_unavailable", message: "Durable receipt unavailable; the response was not sent", server: true}
		}
		resp.durable = &durableReceipt{requestContext: context.Background(), release: s.durableLeases.hold(rs.r.Context(), resp.internalID), recoveryEstimate: recoveryEstimate}
	}
	return resp, nil
}

func (rs *rtSession) setEnforced() {
	rs.mu.Lock()
	rs.enforced = true
	rs.mu.Unlock()
}

func (rs *rtSession) releaseReservation(resp *rtResponse) {
	if resp.reservation == nil || rs.s.quotaRepository() == nil {
		return
	}
	ctx, cancel := rs.s.admissionContext(context.Background())
	defer cancel()
	if err := rs.s.quotaRepository().SettleQuota(ctx, resp.reservation.ID, nil, nil, false, true); err != nil {
		rs.s.log.ErrorContext(rs.r.Context(), "quota_settlement_failed", "reservation_id", resp.reservation.ID, "error", err)
	}
}

// event is the usage event of one response. Identity fields match the
// durable receipt begun at admission; RequestID and TraceID are the
// session's, so every response of a session is found from the upgrade's
// request ID.
func (rs *rtSession) event(resp *rtResponse, status int) store.UsageEvent {
	span := telemetry.FromContext(rs.r.Context())
	u := rs.usage
	e := store.UsageEvent{At: resp.started, RequestID: span.RequestID, TraceID: span.TraceID, Principal: u.principal, KeyID: u.keyID, Team: u.team, Organization: u.organization, ProjectID: u.projectID, KeyCreatedBy: u.keyCreatedBy, Operation: "realtime", Model: u.model, Provider: u.provider, Status: status, DurationMS: time.Since(resp.started).Milliseconds(), Tags: config.CloneUsageTags(u.tags), TagSources: config.CloneUsageTags(u.tagSources), OwnerKind: u.ownerKind, OwnerID: u.ownerID, EndUser: u.endUser, SessionID: u.sessionID, FeedbackKey: u.feedbackKey, RequestedModel: u.requestedModel}
	applyAttribution(&e, u)
	applyOriginLinks(&e, rs.cfg, rs.r, u)
	return e
}

// rtOutcome is how a response ended.
type rtOutcome struct {
	status int
	usage  *rtUsage // nil: usage unknown
	ended  bool     // the provider proved the end (response.done or an error)
	// released: the provider never started it (it refused the request, or
	// the request never reached it), so its reservation goes back.
	released bool
	reason   string
}

// settle finishes one response: the quota reservation, the durable receipt
// and the usage event. It runs once per response; the caller removed the
// response from the session's tables first.
func (rs *rtSession) settle(resp *rtResponse, o rtOutcome) {
	if resp.durable != nil {
		defer resp.durable.releaseLease()
	}
	s := rs.s
	ctx, cancel := rs.s.admissionContext(context.Background())
	defer cancel()
	if resp.reservation != nil && s.quotaRepository() != nil {
		var err error
		switch {
		case o.released:
			err = s.quotaRepository().SettleQuota(ctx, resp.reservation.ID, nil, nil, false, true)
		case o.usage != nil && o.usage.priceable:
			err = s.quotaRepository().SettleQuotaRealtime(ctx, resp.reservation.ID, o.usage.split)
		default:
			// Sent, outcome or price unknown: the provider may have billed
			// it, so the reservation stays held.
			err = s.quotaRepository().SettleQuota(ctx, resp.reservation.ID, nil, nil, false, false)
		}
		if err != nil {
			s.log.ErrorContext(rs.r.Context(), "quota_settlement_failed", "reservation_id", resp.reservation.ID, "error", err)
		}
	}
	if d := resp.durable; d != nil {
		// A provider error tied to response.create can prove the response
		// never started, even though the frame was sent.
		if resp.sent && !o.released {
			d.attemptStarted()
		}
		switch {
		case o.ended:
			d.markEnded(o.usage != nil || o.released)
		case resp.sent:
			d.markUncertain()
		}
	}
	e := rs.event(resp, o.status)
	if o.usage != nil {
		in, out := o.usage.input, o.usage.output
		e.InputTokens, e.OutputTokens, e.CachedInputTokens = &in, &out, o.usage.cached
	}
	c := rs.cfg
	s.logs.offer(c, e, nil, telemetry.FromContext(rs.r.Context()))
	if s.usageRepository() != nil && (resp.durable != nil || c.Features["usage_analytics"]) {
		// The usage write has its own bound: the quota settlement above
		// may have spent the admission context's.
		ru := &usageState{durable: resp.durable, internalEventID: resp.internalID}
		if resp.sent {
			ru.valuation = resp.valuation
			if ru.valuation != nil && o.usage != nil {
				audio := o.usage.split
				ru.valuation.tokens = &config.QuotaTokens{Input: o.usage.input, Output: o.usage.output, Media: config.QuotaMediaTokens{InputAudio: audio.AudioInput, OutputAudio: audio.AudioOutput}}
			}
		}
		wctx, wcancel := s.usageWriteContext(context.Background())
		wcancel = s.watchStep(wctx, "usage_write", wcancel)
		err := s.recordUsage(wctx, e, ru, c)
		wcancel()
		if err != nil {
			s.metrics.UsageWriteFailure()
			s.log.ErrorContext(rs.r.Context(), "usage_record_failed", "realtime_session_id", rs.id, "error", err)
			if !errors.Is(err, errNoStorage) {
				// A measured response is not lost to a slow database: the
				// deferred writer writes it later, keyed on the response's
				// internal ID, or keeps the receipt's recovery estimate.
				charge := resp.sent || o.usage != nil || resp.reservation != nil || resp.durable != nil
				s.usageRetries().addUsage(e.RequestID, charge, func(ctx context.Context) error {
					wctx, wcancel := s.usageWriteContext(ctx)
					defer wcancel()
					return s.writeUsage(wctx, e, ru, c)
				}, s.keepRefusedUsage(e, ru, c), err)
			}
		}
	}
	attrs := []any{"realtime_session_id", rs.id, "response_seq", resp.seq, "response_id", resp.id, "outcome", o.reason, "status", o.status, "duration_ms", e.DurationMS}
	if resp.reservation != nil {
		attrs = append(attrs, "reservation_id", resp.reservation.ID)
	}
	if o.usage != nil {
		attrs = append(attrs, "input_tokens", o.usage.input, "output_tokens", o.usage.output, "input_text_tokens", o.usage.split.TextInput, "input_audio_tokens", o.usage.split.AudioInput, "output_text_tokens", o.usage.split.TextOutput, "output_audio_tokens", o.usage.split.AudioOutput)
		if o.usage.cached != nil {
			attrs = append(attrs, "cached_input_tokens", *o.usage.cached)
		}
	}
	level := slog.LevelInfo
	if !o.ended && resp.sent {
		level = slog.LevelWarn
	}
	s.log.Log(rs.r.Context(), level, "realtime_response", attrs...)
}

// responseStatus maps the provider's response status to the status of the
// response's usage event.
func responseStatus(status string) int {
	switch strings.ToLower(status) {
	case "completed", "incomplete":
		return 200
	case "cancelled":
		return corekit.StatusClientClosedRequest
	case "failed":
		return 502
	}
	return 200
}

// Every response reads current rights; a handshake grant is never reused here.
func (rs *rtSession) featurePlanRefusal(ctx context.Context, c *config.Config) *rtRefusal {
	access, err := rs.s.readFeatureAdmission(ctx, c, rs.key)
	if err != nil {
		rs.setEnforced()
		rs.s.log.ErrorContext(rs.r.Context(), "realtime_entitlement_failed", "error", err)
		return &rtRefusal{code: "entitlement_unavailable", message: "Plan admission unavailable", server: true}
	}
	if access != nil && !access.rights["realtime"] {
		rs.setEnforced()
		return &rtRefusal{code: "entitlement_forbidden", message: "Current plan does not include realtime"}
	}
	return nil
}
