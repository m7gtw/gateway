package gateway

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/lazyregexp"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/usagerepo"
)

type valuationAttempt struct {
	rate                     *store.RateSnapshot
	evidence                 usagerepo.EstimateEvidence
	inputBound, outputBound  int64
	inputPayload, outputText []byte
	mediaBound               *string
	batch, showLines         bool
	awaitingApproval         bool
	reason                   string
	// listReason is why a request a person's plan paid for has no
	// list price: the pricing reason, set aside so the measurement runs.
	listReason string
	attempts   int
	// profile is the wire profile of the attempt (chat, messages, responses,
	// generate_content): it says how the answer's usage splits its input.
	profile string
	// tokens is the measurement by category, once the answer proves it.
	tokens *config.QuotaTokens
	// snapshot resolves the rate of a dated snapshot of the requested model
	// from the same cached catalogs, without I/O; nil when none applies.
	snapshot func(model string) (*store.RateSnapshot, string)
	// images says the request carries images the provider bills as input
	// tokens at the input price, counted in its prompt counter.
	images bool
	// requestedTier is the service tier the request asked for. The
	// tier the answer reports prices it; a non-standard tier asked for and
	// not reported leaves the cost unknown.
	requestedTier string
	// imageTokens is a GPT Image answer's measurement, read
	// from the whole relayed answer.
	imageTokens *store.ImageTokens
	// media is the media a generateContent request sends or asks for and
	// its answer returns, which the answer's modality details
	// must price.
	media geminiMedia
	// provider and model are the send's target; outcome and status what
	// came back; notSent marks a send refused before anything
	// reached the provider.
	provider, model                       string
	responseModel                         string
	revalueEnabled                        bool
	responseModelConflict                 bool
	revalueTokens                         *config.QuotaTokens
	cacheReadReported, cacheWriteReported bool
	outcome                               string
	status                                *int
	notSent                               bool
}

// valuationSnapshot is the suffix of a dated snapshot in either provider's
// form: OpenAI's -2024-07-18 and Anthropic's -20251001 (claude-haiku-4-5
// answers as claude-haiku-4-5-20251001 on the real API).
var valuationSnapshot = lazyregexp.New(`^-(\d{4}-\d{2}-\d{2}|\d{8})$`)

// acceptModel says whether an answer from model can be valued: the
// requested model, or a dated snapshot of it (gpt-4o-mini answering as
// gpt-4o-mini-2024-07-18, claude-haiku-4-5 as claude-haiku-4-5-20251001)
// that the catalogs price on their own, at whose price the answer is then
// valued. A snapshot may cost more or less than its alias, so it is never
// valued at the alias's price.
func (v *valuationAttempt) acceptModel(model string) bool {
	if v.revalueEnabled && model != "" {
		v.responseModelConflict = v.responseModelConflict || len(model) > 256 || v.responseModel != "" && v.responseModel != model
		v.responseModel = model
	}
	if v.rate == nil || model == v.rate.ModelID || maritacaSameModel(v.rate, model) {
		return true
	}
	rest, ok := strings.CutPrefix(model, v.rate.ModelID)
	if !ok || !valuationSnapshot.MatchString(rest) || v.snapshot == nil {
		return false
	}
	rate, reason := v.snapshot(model)
	if rate == nil {
		return false
	}
	// The tool models' rates stay with the snapshot that now prices it.
	rate.PartRates = v.rate.PartRates
	v.rate, v.snapshot = rate, nil
	if reason != "" && v.reason == "" {
		v.reason = reason
	}
	return true
}

// captureValuation performs no I/O. It is called only after admission, directly
// before sending an upstream attempt. The request's immutable config is used;
// the global control version may already belong to another configuration.
func (s *Server) captureValuation(ctx context.Context, providerID, modelID, capability string, payload []byte) {
	u, _ := ctx.Value(usageContextKey{}).(*usageState)
	c, _ := ctx.Value(configContextKey{}).(*config.Config)
	// Every send passes here, so the request event counts its
	// retries and fallbacks and names the target that answered.
	u.noteSend(providerID, modelID)
	if u == nil || c == nil || !c.Features["usage_valuation"] && u.durable == nil {
		return
	}
	attempts := 1
	if u.valuation != nil {
		attempts = u.valuation.attempts + 1
	}
	var provider *config.Provider
	for i := range c.Providers {
		if c.Providers[i].ID == providerID {
			provider = &c.Providers[i]
		}
	}
	images := provider != nil && valuationImagesAsInput(provider, modelID)
	lines := c.Features["attempt_charge_lines"]
	// Past the line bound the request is unknown as a whole, as without
	// the flag: a send never goes unrecorded while the rest reads known.
	full := len(u.chargeLines) >= 99
	if prev := u.valuation; !full && prev != nil && !prev.notSent {
		// Keep each replaced send and its own pricing evidence.
		outcome := prev.outcome
		if outcome == "" {
			outcome = store.LineTransportFailure
		}
		input, output := prev.estimatedCounts()
		u.chargeLines = append(u.chargeLines, usagerepo.EstimateEarlierLine(prev.provider, prev.model, outcome, prev.status, prev.rate,
			store.UsageEvent{EstimatedInput: input, EstimatedOutput: output, EstimatedMediaUnits: prev.mediaBound,
				EstimatedServiceTier: prev.requestedTier, Tokens: prev.tokens, ImageTokens: prev.imageTokens}, prev.evidence))
	}
	if capability == "chat" && zaiConnection(provider) {
		// Z.ai's thinking and tool_stream price nothing.
		payload = zaiValuationPayload(payload)
	}
	v := &valuationAttempt{attempts: attempts, reason: valuationRequestProfile(capability, payload, images), profile: capability, provider: providerID, model: modelID, revalueEnabled: c.Features["usage_revaluation"]}
	if u.subscription != "" {
		// What stands against pricing the request (no rate, a
		// profile the catalog cannot price) only withholds its list
		// price. It must not stop the attempt from reading the provider's
		// own measurement, so it is set aside once the attempt is set up.
		defer func() { v.listReason, v.reason = v.reason, "" }()
	}
	if v.reason == "" && cacheMarksUnpriced(provider, modelID, payload) {
		v.reason = "non_text_or_stateful_profile"
	}
	if v.reason == "" && provider != nil && provider.MaritacaProvider() && maritacaBuiltInTools(payload) {
		// Billed per use apart from the tokens.
		v.reason = "built_in_tool_unpriced"
	}
	v.images = images && valuationRequestProfile(capability, payload, false) != ""
	if capability == "generate_content" && (v.reason == "non_text_or_stateful_profile" || v.reason == "non_text_modality") {
		// Inline media and media output, priced from the answer's
		// modality details.
		if reason, media := valuationGeminiMediaProfile(payload, images, c.Features["gemini_file_inputs"]); reason == "" && media.asked() {
			v.reason, v.media = "", media
			// A file read as page images bills like an image.
			v.images = images && (geminiRequestHasImage(payload) || media.fileImages)
			// The cache-mark check the refusal skipped.
			if cacheMarksUnpriced(provider, modelID, payload) {
				v.reason = "non_text_or_stateful_profile"
			}
		}
	}
	if capability == "interactions" && v.reason == "" {
		// The media an Interactions input carries, which the
		// answer's usage must count by modality.
		_, v.media = valuationInteractionProfile(payload, images)
		// A continuation's stored history may hold images the request does
		// not show; where images bill as input they are input here too.
		v.images = images && (v.media.fileImages || bytes.Contains(payload, []byte(`"previous_interaction_id"`)))
	}
	if capability == "chat" && v.reason == "non_text_or_stateful_profile" && provider != nil && provider.Protocol == "gemini" && c.Features["gemini_file_inputs"] {
		// File parts a Gemini target reads: the adapter's meter
		// reads the answer's usageMetadata, which counts them by modality.
		if reason, media, restImages := valuationChatFileProfile(payload, images); reason == "" {
			v.reason, v.media = "", media
			v.images = restImages || media.fileImages
			// The cache-mark check the refusal skipped.
			if cacheMarksUnpriced(provider, modelID, payload) {
				v.reason = "non_text_or_stateful_profile"
			}
		}
	}
	v.requestedTier = valuationRequestedTier(capability, payload)
	v.inputPayload = payload
	v.batch, v.showLines = u.providerBatch, lines
	v.mediaBound = valuationMediaBound(u, capability, payload)
	u.valuation = v
	if attempts > 1 && (full || u.chargeLinesFull) {
		u.chargeLinesFull = u.chargeLinesFull || full
		v.reason = "multiple_upstream_attempts"
	}
	// Resolve the exact rate and fallback evidence from one cache capture.
	feeds := u.valuationFeeds
	if feeds == nil {
		feeds = s.cachedValuationFeeds(c)
	}
	v.evidence = estimateEvidenceFromFeeds(c, providerID, modelID, capability, feeds)
	resolve := func(model string) (*store.RateSnapshot, string) {
		rate, reason, imagesApart := resolveValuationRate(c, u.model, providerID, model, capability, feeds)
		if u.quota != nil && u.quota.reservation != nil {
			approved := u.quota.reservation.Rate
			if approved != nil && approved.ProviderID == providerID && approved.Model == model {
				v.awaitingApproval = approved.Estimated
				v.revalueEnabled = v.revalueEnabled || approved.Estimated
				approvedRate := usagerepo.ApprovedRateSnapshot(*approved)
				if !approved.Estimated {
					v.evidence.Approved = approvedRate
				}
				if rate == nil && (approved.Unit == "" || usagerepo.MediaUnits[approvedRate.Unit]) {
					rate = approvedRate
					if approved.Estimated {
						rate.Source = "catalog_estimate"
					}
				}
			}
		}
		if v.images && imagesApart && reason == "" {
			// The catalog prices image input apart from text input.
			reason = "image_price_unresolved"
		}
		return rate, reason
	}
	rate, reason := resolve(modelID)
	v.rate = rate
	if reason != "" && v.reason == "" {
		v.reason = reason
	}
	if rate != nil && rate.Unit == store.ImageTokenUnit && v.reason == "" {
		v.reason = imageTokenRequestReason(payload)
	}

	if rate != nil && rate.Unit == "per_million_text_tokens" {
		v.snapshot = resolve
	}
	if rate != nil && len(u.toolModels) > 0 && (capability == "messages" || capability == "responses") {
		// The models the request's tools name, each at its own
		// published rate; one without a rate leaves its usage unknown.
		for _, ref := range u.toolModels {
			target, ok := toolTarget(ref.model, providerID)
			if !ok {
				continue
			}
			kind, operation := "advisor", "messages"
			if ref.kind == "image_generation" {
				kind, operation = "image_generation", "images"
			}
			if part, _, _ := resolveValuationRate(c, ref.name(), providerID, target.Model, operation, feeds); part != nil {
				rate.PartRates = append(rate.PartRates, store.PartRateSnapshot{Kind: kind, Rate: *part})
			}
		}
	}
}

// cacheMarksUnpriced reports a request with prompt cache marks to a target
// that is not Claude. A mark is priced by time to live from a Claude answer;
// on any other target it arrives only through a Chat Completions
// passthrough, whose writes carry no time to live, so a one-hour write
// would be valued as a five-minute one.
func cacheMarksUnpriced(provider *config.Provider, modelID string, payload []byte) bool {
	if provider == nil || promptCacheCarrier(provider.Protocol, modelID) || !bytes.Contains(payload, []byte(`"cache_control"`)) {
		return false
	}
	var body any
	if json.Unmarshal(payload, &body) != nil {
		return true
	}
	// Any dialect: a mark on a chat part, a Responses input item, anywhere.
	var marked func(v any, depth int) bool
	marked = func(v any, depth int) bool {
		if depth > 32 {
			return true
		}
		switch x := v.(type) {
		case map[string]any:
			for key, item := range x {
				if key == "cache_control" && item != nil || marked(item, depth+1) {
					return true
				}
			}
		case []any:
			for _, item := range x {
				if marked(item, depth+1) {
					return true
				}
			}
		}
		return false
	}
	return marked(body, 0)
}

// resolveValuationRate resolves the frozen rate of one exact connection and model
// from the cached feeds, with the reason it cannot be valued as given and
// whether the source prices image input apart from text input.
func resolveValuationRate(c *config.Config, alias, providerID, modelID, capability string, feeds map[string]pricingFeed) (*store.RateSnapshot, string, bool) {
	return resolveValuationRateAt(c, alias, providerID, modelID, capability, feeds, time.Now())
}

func resolveValuationRateAt(c *config.Config, alias, providerID, modelID, capability string, feeds map[string]pricingFeed, at time.Time) (*store.RateSnapshot, string, bool) {
	targetConfig := *c
	targetConfig.Models = []config.Model{{ID: alias, Targets: []config.Target{{Provider: providerID, Model: modelID}}}}
	if _, media := mediaRates[capability]; media {
		// The operation, not the alias, says a media unit prices it (ADR
		// 0166); resolvePrices keeps a token-priced speech target
		// on its text rates.
		targetConfig.Models[0].Capabilities = []string{capability}
	}
	prices := resolvePrices(&targetConfig, feeds, at)
	if len(prices) != 1 || prices[0].Status != "available" {
		return nil, "", false
	}
	p := prices[0]
	if p.Stale {
		return nil, "", false
	}
	imagesApart := valuationImagePriced(p.PublishedPricing)
	var rate *store.RateSnapshot
	for _, provider := range c.Providers {
		if provider.ID == providerID {
			connection := sha256.Sum256([]byte(provider.Protocol + "\x00" + provider.BaseURL + "\x00" + provider.APIVersion))
			// A manual rate over a catalog disagreement already had a snapshot
			// identity before the disagreeing rates themselves became available.
			override := p.Override && (!p.SourcesDisagree || catalogReviewOn(c))
			rate = &store.RateSnapshot{ProviderID: providerID, ModelID: modelID, Connection: hex.EncodeToString(connection[:]), Currency: "USD", Unit: "per_million_text_tokens", InputPerMillion: p.InputPerMillion, OutputPerMillion: p.OutputPerMillion, Source: p.Source, SourceURL: p.SourceURL, FetchedAt: p.FetchedAt, EffectiveFrom: p.EffectiveFrom, Manual: p.Manual, Override: override}
			if p.Confidence == higherOfDisagreeing {
				rate.Confidence = p.Confidence
			}
			if p.Unit != "" {
				// A media rate: one price per unit, no token rates.
				rate.Unit, rate.UnitPrice, rate.InputPerMillion, rate.OutputPerMillion = p.Unit, p.UnitPrice, "", ""
			}
			if p.Unit == store.ImageTokenUnit && p.ImageTokens != nil {
				// Token prices by category.
				t := p.ImageTokens
				rate.InputPerMillion, rate.OutputPerMillion, rate.ImageInputPerMillion, rate.ImageOutputPerMillion = t.TextInputPerMillion, t.TextOutputPerMillion, t.ImageInputPerMillion, t.ImageOutputPerMillion
			}
			break
		}
	}
	if rate != nil {
		rate.DiscountPercent, rate.MarginPercent, rate.MarginFixedUSD = c.CostAdjustmentsFor(providerID)
		if p.Unit == "" {
			rate.ServiceTiers = snapshotServiceTiers(p.ServiceTiers)
		}
	}
	// A manual entry is the whole price: the catalog's cache, media-token
	// and long-context prices are not mixed into it.
	reason := ""
	if rate != nil && !rate.Manual && p.Unit == "" {
		reason = p.applyTextPriceEvidence(rate)
	}
	if p.Unit == "" && !p.Manual {
		maritacaSnapshot(p, rate)
	}
	return rate, reason, imagesApart
}

// valuationImagesAsInput says the provider bills image input as input tokens
// at the text input price, counted in the prompt counter of its answer:
// OpenAI (https://developers.openai.com/api/docs/guides/images-vision,
// "Calculating costs"), Anthropic, Claude on Bedrock and Claude through
// Anthropic's OpenAI-compatible endpoint
// (https://platform.claude.com/docs/en/build-with-claude/vision, "Resolution
// and token cost"), Gemini, on the Gemini API and Vertex AI
// (https://ai.google.dev/gemini-api/docs/tokens), and Amazon Nova on
// Bedrock (https://docs.aws.amazon.com/nova/latest/userguide/modalities-image.html,
// "Image to tokens conversion"). Only on those providers' own hosts: a
// third-party host speaking the same protocol bills by its own rules.
// Elsewhere how an image bills is unknown.
func valuationImagesAsInput(p *config.Provider, model string) bool {
	switch p.Protocol {
	case "openai":
		return sameCatalogBase(p.BaseURL, "https://api.openai.com/v1") || sameCatalogBase(p.BaseURL, "https://api.anthropic.com/v1") || sameCatalogBase(p.BaseURL, "https://generativelanguage.googleapis.com/v1beta/openai")
	case "anthropic":
		return sameCatalogBase(p.BaseURL, "https://api.anthropic.com") || sameCatalogBase(p.BaseURL, "https://api.anthropic.com/v1")
	case "gemini":
		// Validation holds a Vertex publisher path to the official Vertex
		// host of its location.
		return p.VertexGemini() || sameCatalogBase(p.BaseURL, "https://generativelanguage.googleapis.com") || sameCatalogBase(p.BaseURL, "https://generativelanguage.googleapis.com/v1beta") || sameCatalogBase(p.BaseURL, "https://generativelanguage.googleapis.com/v1")
	case "bedrock":
		// Without custom_endpoint, validation holds the base URL to the
		// official regional bedrock-runtime host.
		return !p.CustomEndpoint && (strings.Contains(model, "anthropic.claude") || strings.Contains(model, "amazon.nova-"))
	}
	return false
}

// valuationImagePriced says a published price names image input apart
// (a per-image or image-token price), which the text input price then
// does not cover.
func valuationImagePriced(raw json.RawMessage) bool {
	var prices map[string]any
	if json.Unmarshal(raw, &prices) != nil {
		return false
	}
	for key, value := range prices {
		if strings.Contains(strings.ToLower(key), "image") && nonzeroValuationDetail(value) {
			return true
		}
	}
	return false
}

// valuationInputs is what an event is valued with, on the plain and the
// durable recording paths alike: the frozen rate, the reason it cannot be
// valued, and the measurement by category, a translated answer's taken
// from its adapter's meter.
// imageTokenRequestReason is why a GPT Image request cannot be valued from
// its answer's usage: a stream answers in events this profile
// does not read, and a service tier other than the default is a price the
// catalog row does not hold.
func imageTokenRequestReason(payload []byte) string {
	var body map[string]json.RawMessage
	if json.Unmarshal(payload, &body) != nil {
		return "non_json_request"
	}
	if raw, ok := body["stream"]; ok && strings.TrimSpace(string(raw)) != "false" && strings.TrimSpace(string(raw)) != "null" {
		return "image_stream_unpriced"
	}
	if raw, ok := body["service_tier"]; ok {
		var tier string
		if json.Unmarshal(raw, &tier) != nil || !config.StandardServiceTier(tier) {
			return "billing_tier_unresolved"
		}
	}
	return ""
}

// valuationImageTokens is the measurement of a GPT Image answer, nil for
// any other answer.
func (u *usageState) valuationImageTokens() *store.ImageTokens {
	if u == nil || u.valuation == nil {
		return nil
	}
	return u.valuation.imageTokens
}

// observeImageTokens records what the scanner read from a relayed GPT
// Image answer; an answer cut short is not valued.
func (v *valuationAttempt) observeImageTokens(scanner *imageUsageScanner, copyErr error) {
	if v == nil || v.reason != "" {
		return
	}
	if copyErr != nil {
		v.reason = "image_usage_unresolved"
		return
	}
	tokens, reason := scanner.result()
	v.imageTokens, v.reason = tokens, reason
}

func (u *usageState) valuationInputs() (*store.RateSnapshot, string, *config.QuotaTokens) {
	return u.inputsFor(u.valuation)
}

// inputsFor is valuationInputs for an attempt: the request's own, or a copy
// a stream's in-band cost is worked out on before the request has it
// (streamCostFor), so both value the same answer the same way.
func (u *usageState) inputsFor(v *valuationAttempt) (*store.RateSnapshot, string, *config.QuotaTokens) {
	rate, reason, tokens := u.observedValuationInputs(v)
	if u.durable == nil || reason == cacheHitZeroCost {
		return rate, reason, tokens
	}
	attempts, _, _ := u.durable.snapshot()
	if attempts == 0 || v != nil && v.notSent {
		return nil, providerErrorNotBilled, nil
	}
	if u.durable.indeterminate() {
		if v != nil && v.status != nil && usagerepo.RefusedBeforeWork(*v.status) {
			return nil, providerErrorNotBilled, nil
		}
		if u.subscription != "" {
			return nil, subscriptionCoveredIndeterminate, tokens
		}
		reason = usagerepo.IndeterminateValuationReason(reason)
	}
	return rate, reason, tokens
}

func (u *usageState) observedValuationInputs(v *valuationAttempt) (*store.RateSnapshot, string, *config.QuotaTokens) {
	if v != nil && v.reason == cacheHitZeroCost {
		return nil, cacheHitZeroCost, nil
	}
	if u.subscription != "" {
		// Paid by the person's own plan. The measured token split
		// is recorded when the answer proved one; the rate, when one
		// applies and nothing stands against it, only works out the list
		// price shown beside the covered state.
		if v == nil {
			return nil, subscriptionCoveredUnpriced, nil
		}
		if v.rate == nil || v.reason != "" || v.listReason != "" {
			return nil, subscriptionCoveredUnpriced, v.tokens
		}
		if v.tokens != nil && valuationTierCacheMissing(v.rate, v.tokens.ServiceTier, v.cacheReadReported, v.cacheWriteReported) {
			return nil, subscriptionCoveredUnpriced, v.tokens
		}
		return v.rate, subscriptionCovered, v.tokens
	}
	if v == nil || v.notSent {
		return nil, "attempt_unobserved", nil
	}
	v.useMeter(u.meter)
	if u.providerBatch && v.tokens == nil && v.reason == "" && v.rate != nil {
		// Some batch answers, such as embeddings, report totals only.
		rate, reason := v.rate.ForServiceTier(config.BatchServiceTier)
		if reason != "" {
			return v.rate, reason, nil
		}
		if valuationTierCacheMissing(v.rate, config.BatchServiceTier, v.cacheReadReported, v.cacheWriteReported) {
			return v.rate, "cache_usage_unreported", nil
		}
		return rate, "", nil
	}
	if u.providerBatch && v.tokens != nil && config.StandardServiceTier(v.tokens.ServiceTier) {
		// Served by the provider's batch API: priced at its tier.
		t := *v.tokens
		t.ServiceTier = config.BatchServiceTier
		v.tokens = &t
	}
	if v.reason == "" && v.tokens != nil && v.tokens.ServiceTier == "" && !config.StandardServiceTier(v.requestedTier) {
		// A tier asked for and not reported: neither price is proven.
		return v.rate, "service_tier_unreported", v.tokens
	}
	if v.reason == "" && v.rate != nil && v.tokens != nil && valuationTierCacheMissing(v.rate, v.tokens.ServiceTier, v.cacheReadReported, v.cacheWriteReported) {
		return v.rate, "cache_usage_unreported", v.tokens
	}
	return v.rate, v.reason, v.tokens
}

func valuationTierCacheMissing(rate *store.RateSnapshot, tier string, read, write bool) bool {
	priced, ok := rate.ServiceTiers[tier]
	return ok && (priced.CacheReadCounterRequired && !read || priced.CacheWriteCounterRequired && !write)
}

// requestValuation is the valuation the usage ledger records for e: the
// final send valued, then composed with the request's earlier sends
// (attempt_charge_lines). Every surface that shows a request's cost reads
// it from here, so none shows a value the ledger does not hold.
func valuationMediaBound(u *usageState, capability string, payload []byte) *string {
	if u.quota != nil && u.quota.reservation != nil && u.quota.reservation.Unit != "" {
		// The reservation stores millionths of a physical unit.
		units := config.QuotaUSD(u.quota.reservation.ReservedMeasurement * 1_000_000)
		return &units
	}
	var fields map[string]json.RawMessage
	switch capability {
	case "images", "image_edits", "video", "audio_speech":
		if json.Unmarshal(payload, &fields) != nil {
			return nil
		}
	default:
		return nil
	}
	switch capability {
	case "audio_speech":
		return speechCharacters(fields)
	case "images", "image_edits":
		var n int64
		if json.Unmarshal(fields["n"], &n) == nil && n > 0 {
			value := strconv.FormatInt(n, 10)
			return &value
		}
	case "video":
		raw := strings.Trim(string(fields["seconds"]), "\"")
		if num, err := strconv.ParseInt(raw, 10, 64); err == nil && num > 0 {
			return &raw
		}
	}
	return nil
}

type valuationEstimate struct {
	evidence         usagerepo.EstimateEvidence
	enabled          bool
	awaitingApproval bool
	recovery         *store.UsageValuation
}

// prepareEstimate freezes the evidence needed for valuation without retaining
// the request or response text when the event writer values it later.
func (v *valuationAttempt) prepareEstimate(e store.UsageEvent, reason string) (store.UsageEvent, valuationEstimate) {
	if v == nil || reason == cacheHitZeroCost || reason == providerErrorNotBilled ||
		reason == subscriptionCovered || reason == subscriptionCoveredUnpriced || reason == subscriptionCoveredIndeterminate {
		return e, valuationEstimate{}
	}
	cause := strings.TrimPrefix(reason, usagerepo.DurableOutcomeIndeterminate+": ")
	if e.Tokens == nil || !e.Tokens.Valid() {
		if cause == "specialized_usage_unresolved" || cause == "response_model_mismatch" {
			e.InputTokens, e.OutputTokens, e.CachedInputTokens = nil, nil, nil
		}
		e.EstimatedInput, e.EstimatedOutput = v.estimatedCounts()
	}
	e.EstimatedMediaUnits = v.mediaBound
	if v.batch {
		e.EstimatedServiceTier = config.BatchServiceTier
	} else if cause == "service_tier_unreported" || (usagerepo.IsIndeterminateValuation(reason) &&
		e.ServiceTier == "" && (e.Tokens == nil || e.Tokens.ServiceTier == "")) {
		e.EstimatedServiceTier = v.requestedTier
	}
	evidence := v.evidence
	evidence.MediaHint = [5]bool{v.media.imageIn, v.media.imageOut || v.media.imageReturned, v.media.audioIn, v.media.audioOut || v.media.audioReturned, v.media.videoIn}
	return e, valuationEstimate{evidence: evidence, enabled: true, awaitingApproval: v.awaitingApproval}
}

func (v valuationEstimate) evaluate(e store.UsageEvent, rate *store.RateSnapshot, reason string) store.UsageValuation {
	var value store.UsageValuation
	if v.enabled {
		value = usagerepo.EvaluateUsageWithEvidence(e, rate, reason, v.evidence)
	} else {
		value = evaluateUsage(e, rate, reason)
	}
	if value.AmountUSD == nil && v.recovery != nil && usagerepo.IsIndeterminateValuation(reason) {
		value = *v.recovery
		value.Basis = append(slices.Clone(value.Basis), "Final observation could not value the request: "+reason)
	}
	if v.awaitingApproval && value.AmountUSD != nil {
		value.State, value.Reason = usagerepo.ValuationEstimated, "awaiting_approval"
		value.Basis = append(value.Basis, "awaiting_approval: provisional catalog or price book rate")
	}
	return value
}

func (v *valuationAttempt) evaluate(e store.UsageEvent, rate *store.RateSnapshot, reason string) store.UsageValuation {
	e, estimate := v.prepareEstimate(e, reason)
	return estimate.evaluate(e, rate, reason)
}

func (u *usageState) sendValuation(e store.UsageEvent, rate *store.RateSnapshot, reason string) store.UsageValuation {
	e, estimate := u.prepareValuation(u.valuation, e, reason)
	return estimate.evaluate(e, rate, reason)
}

func (u *usageState) prepareValuation(v *valuationAttempt, e store.UsageEvent, reason string) (store.UsageEvent, valuationEstimate) {
	e, estimate := v.prepareEstimate(e, reason)
	if u.durable != nil && usagerepo.IsIndeterminateValuation(reason) {
		estimate.recovery = u.durable.recoveryEstimate
	}
	return e, estimate
}

func (u *usageState) requestValuation(e store.UsageEvent, rate *store.RateSnapshot, reason string) store.UsageValuation {
	return u.composeLines(e, u.sendValuation(e, rate, reason))
}

// useMeter values a translated answer from the provider's own usage, read
// by its adapter (providerMeter): the translated body names the alias and
// folds the cache into the prompt, so it proves neither the billed model
// nor the categories.
func (v *valuationAttempt) useMeter(m *providerMeter) {
	if m == nil || v.reason != "" {
		return
	}
	model, tokens, ok := m.result()
	switch {
	case !ok:
		v.reason = "provider_usage_unproven"
	case !v.acceptModel(model):
		if v.revalueEnabled {
			v.revalueTokens = &tokens
		}
		v.reason = "response_model_mismatch"
	default:
		v.tokens = &tokens
		// Media the request carried must be counted by the usage the
		// adapter read, as on the native route.
		v.proveMedia()
	}
}

// recordUsage writes a request's usage event, once its realtime alert
// rules have seen it. A retry of the write (the deferred writer) calls
// writeUsage: the rules see each request once, not once per attempt.
func (s *Server) recordUsage(ctx context.Context, e store.UsageEvent, u *usageState, c *config.Config) error {
	// Realtime alert rules see the request as it is recorded,
	// whatever becomes of the write: memory only, never a wait.
	s.observeAlertUsage(&e)
	return s.writeUsage(ctx, e, u, c)
}

// writeUsage is the usage write itself, idempotent on the event's
// internal ID.
func (s *Server) writeUsage(ctx context.Context, e store.UsageEvent, u *usageState, c *config.Config) error {
	if handled, err := s.recordDurableUsage(ctx, e, u, c); handled {
		return err
	}
	if s.usageRepository() == nil {
		return errNoStorage
	}
	if !c.Features["usage_valuation"] || unvaluedOperation(e.Operation) {
		// An MCP execution has no provider charge to value: it is "not
		// valued", never a known or unknown cost.
		e.InternalID = u.internalEventID
		return s.usageRepository().Record(ctx, e)
	}
	rate, reason, tokens := u.valuationInputs()
	e.Tokens = tokens
	value := u.requestValuation(e, rate, reason)
	u.keepRevaluationProof(e, c, &value)
	return s.usageRepository().RecordValuedUsage(ctx, u.internalEventID, e, value)
}

// usageRecordRefused is the error code and the valuation reason of the
// accounting-only row that keeps a usage record the database refused for
// good.
const usageRecordRefused = "usage_record_refused"

// keepRefusedUsage returns the write that keeps a request whose usage
// record the database refused for good (a constraint, a receipt that
// retention removed): unknown usage or cost is not zero, and a record
// that carries a charge is never dropped silently. It writes an
// accounting-only row: the request's identity, operation, model,
// provider, status and tokens, error code usage_record_refused and, with
// usage_valuation, the resolved cost and its basis; the fields that
// can be refused (tags, attribution, links, the rate and charge lines) are
// left out. The row is keyed on the event's internal ID (one derived from
// the request when that ID is itself what was refused), so a repeat adds
// nothing and a request already recorded is never recorded twice. A
// durable record whose receipt still exists needs no row: recovery records
// the indeterminate outcome and its estimate, and the reservation stays held.
func (s *Server) keepRefusedUsage(e store.UsageEvent, u *usageState, c *config.Config) func(context.Context, error) error {
	id := u.internalEventID
	if !internalUsageID.MatchString(id) {
		sum := sha256.Sum256([]byte("usage_record_refused\x00" + e.RequestID + "\x00" + e.TraceID + "\x00" + e.At.UTC().Format(time.RFC3339Nano)))
		id = hex.EncodeToString(sum[:16])
	}
	kept := store.UsageEvent{At: e.At, RequestID: e.RequestID, TraceID: e.TraceID, Principal: e.Principal, KeyID: e.KeyID, Team: e.Team, Organization: e.Organization, ProjectID: e.ProjectID, KeyCreatedBy: e.KeyCreatedBy, OwnerKind: e.OwnerKind, OwnerID: e.OwnerID, Operation: e.Operation, Model: e.Model, Provider: e.Provider, Status: e.Status, DurationMS: e.DurationMS, InputTokens: e.InputTokens, OutputTokens: e.OutputTokens, ErrorCode: usageRecordRefused, InternalID: id}
	valued := c.Features["usage_valuation"] && !unvaluedOperation(e.Operation)
	durable := u.durable != nil
	var fallback store.UsageValuation
	if valued || durable {
		rate, reason, tokens := u.valuationInputs()
		valued = valued || u.durableValuationRequired(reason)
		if valued {
			kept.Tokens = tokens
			fallback = u.requestValuation(kept, rate, reason)
			fallback.Rate, fallback.Lines, fallback.ModelParts = nil, nil, nil
		}
	}
	return func(ctx context.Context, cause error) error {
		if durable && !errors.Is(cause, store.ErrDurableReceiptNotFound) {
			return nil
		}
		repo := s.usageRepository()
		if repo == nil {
			return errNoStorage
		}
		ctx, cancel := s.usageWriteContext(ctx)
		defer cancel()
		if !valued {
			return repo.Record(ctx, kept)
		}
		return repo.RecordValuedUsage(ctx, id, kept, fallback)
	}
}

// internalUsageID is the shape of a usage event's internal ID.
var internalUsageID = lazyregexp.New(`^[a-f0-9]{32}$`)

// noteAttemptOutcome records what came back from the latest send, for its
// charge line: no answer, an answer the gateway could not
// measure, a provider error or an answer.
func (u *usageState) noteAttemptOutcome(status int, err error, unmeasured bool) {
	if u == nil || u.valuation == nil {
		return
	}
	v := u.valuation
	switch {
	case err != nil:
		v.outcome = store.LineTransportFailure
	case unmeasured:
		v.outcome = store.LineUnmeasured
	case status >= 400:
		v.outcome = store.LineProviderError
	default:
		v.outcome = store.LineAnswered
	}
	v.status = nil
	if err == nil && status >= 100 && status <= 599 {
		code := status
		v.status = &code
	}
}

// composeLines values a request with earlier sends as the sum of its
// charge lines; a request with one send is valued as before.
func (u *usageState) composeLines(e store.UsageEvent, v store.UsageValuation) store.UsageValuation {
	if len(u.chargeLines) == 0 || u.valuation == nil {
		return v
	}
	v = store.ComposeAttempts(v, u.chargeLines, u.finalLine(e))
	if !u.valuation.showLines {
		v.Lines = nil
		v.InputAmountUSD, v.OutputAmountUSD, v.BaseAmountUSD = nil, nil, nil
	}
	return v
}

// finalLine is the charge line of the request's last send, before it is
// valued.
func (u *usageState) finalLine(e store.UsageEvent) store.ChargeLine {
	last := u.valuation
	outcome := last.outcome
	if outcome == "" {
		outcome = store.LineAnswered
	}
	return store.ChargeLine{Provider: last.provider, Model: last.model, Outcome: outcome, Status: last.status, InputTokens: e.InputTokens, OutputTokens: e.OutputTokens, Rate: last.rate}
}
