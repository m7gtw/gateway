package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/lazyregexp"
	"github.com/m7gtw/gateway/internal/telemetry"
)

func (s *Server) chat(w http.ResponseWriter, r *http.Request) {
	if !s.inferenceEnabled(w, r, "chat") {
		return
	}
	k := s.callerForInference(w, r, "route:chat")
	if k == nil {
		return
	}
	// The model is in the body, so the body is read up to the largest limit
	// an alias may have, and the named model's own limit applies once it is
	// known.
	ceiling := s.current(r).RequestBodyCeiling(true)
	tooLarge := "Chat requests are limited to " + mibText(ceiling)
	release, ok := s.admitInference(w, r, ceiling)
	if !ok {
		return
	}
	defer release()
	r.Body = http.MaxBytesReader(w, r.Body, ceiling)
	quotas := s.current(r).Features["budget_limits"] || s.current(r).Features["tpm_limits"]
	raw, readErr := readRequestBody(r.Body, r.ContentLength, ceiling)
	if readErr != nil && quotas {
		bodyProblem(w, readErr, tooLarge)
		return
	}
	// Keep the original bytes for guardrail/quota ambiguity checks even
	// when preserving them upstream is disabled.
	quotaPayload := raw
	var body map[string]json.RawMessage
	// The common case, one valid object, decodes in one pass over the bytes
	// already read. Anything else replays the same bytes, and the same read
	// error after them, through the streaming decoder, so every refusal is
	// the one a client got when the decoder read the body directly.
	if readErr != nil || json.Unmarshal(raw, &body) != nil {
		body = nil
		var source io.Reader = bytes.NewReader(raw)
		if readErr != nil {
			source = io.MultiReader(source, errorReader{readErr})
		}
		decoder := json.NewDecoder(source)
		if err := decoder.Decode(&body); err != nil {
			bodyProblem(w, err, tooLarge)
			return
		}
		if body != nil {
			var trailing any
			if decoder.Decode(&trailing) != io.EOF {
				problem(w, 400, "invalid_request", "Expected a single JSON object")
				return
			}
		}
	}
	if body == nil {
		problem(w, 400, "invalid_request", "JSON object required")
		return
	}
	// A request that names no model takes its default model, then
	// is resolved and checked like one that named it.
	if changed, ok := s.applyDefaultModel(w, r, k, body); !ok {
		return
	} else if changed {
		if encoded, err := marshalUnescaped(body); err == nil {
			raw, quotaPayload = encoded, encoded
		}
	}
	var original *clientBody
	if s.current(r).Features["preserve_chat_body"] {
		original = newClientBody(raw, body)
	}
	var alias string
	if err := json.Unmarshal(body["model"], &alias); err != nil || alias == "" {
		problem(w, 400, "invalid_model", "model is required")
		return
	}
	if !allowed(k, alias) {
		modelForbidden(w, r, k, alias)
		return
	}
	model, resolved := s.resolveProbeModel(w, r, alias)
	if !resolved {
		return
	}
	if model == nil || model.Disabled {
		problem(w, 404, "model_not_found", "Unknown model")
		return
	}
	if !s.withinModelBodyLimit(w, r, model, true, len(raw)) {
		return
	}
	alias = servedName(r, alias, model)
	if !s.requireModelFeatures(w, r, k, model, "chat") {
		return
	}
	// Chat Completions has no provider tool that names its own model:
	// one that does would reach a model nothing checked.
	if refuseToolModels(w, "Chat Completions", body) {
		return
	}
	if !s.admitModelRate(w, r, k, alias) {
		return
	}
	// Before a routing helper can call a model on this request's behalf:
	// the helper's own call inherits the cache-only mode.
	r, _ = s.markCacheOnly(r, k)
	if model.AutoRoute != nil {
		// Customer trust is checked before a routing helper can
		// call a provider for this request.
		if !s.captureCustomer(w, r) {
			return
		}
		var ok bool
		if alias, model, ok = s.routeAutoModel(w, r, k, model, "chat", body); !ok {
			return
		}
		// The chosen alias serves the request, so its limit applies too.
		if !s.withinModelBodyLimit(w, r, model, true, len(raw)) {
			return
		}
	}
	// A budget tier picks the alias before anything is admitted or
	// reserved; everything below applies to it.
	if alias, model, ok = s.applyBudgetFallback(w, r, k, alias, model, "chat", body, len(raw), true); !ok {
		return
	}
	if !s.requireModelFeatures(w, r, k, model, "chat") {
		return
	}
	if !s.admitModelRate(w, r, k, alias) {
		return
	}
	// The served alias is known before conditional routing captures the
	// usage tags, so its model-alias defaults apply.
	if u := usageFor(r); u != nil {
		u.operation, u.model = "chat", alias
	}
	if tagged, ok := s.tagTargets(w, r, model, requestConditionAttributes(model, "chat", body)); !ok {
		return
	} else {
		model = tagged
	}
	if u := usageFor(r); u != nil {
		s.captureBodyEndUser(r, body)
	}
	// Before guardrails and routing helpers call the gateway on this
	// request's behalf, so they inherit its attribution.
	if !s.captureAttribution(w, r) {
		return
	}
	if !model.Supports("chat") {
		problem(w, 422, "capability_unsupported", "Model does not support chat")
		return
	}
	if s.refuseTenantProviderState(w, r, "chat", body) {
		return
	}
	var stream bool
	if raw, ok := body["stream"]; ok {
		if err := json.Unmarshal(raw, &stream); err != nil {
			problem(w, 400, "invalid_request", "stream must be boolean")
			return
		}
	}
	var messages []json.RawMessage
	if err := json.Unmarshal(body["messages"], &messages); err != nil || len(messages) == 0 {
		problem(w, 400, "invalid_request", "messages must be a non-empty array")
		return
	}
	s.serveChat(w, r, k, chatCall{alias: alias, model: model, body: body, stream: stream, messages: messages, quotaPayload: quotaPayload, ingress: "chat", original: original, clientRaw: raw})
}

// canonicalFieldName matches the canonical field names an encoder refusal
// can mention.
var canonicalFieldName = lazyregexp.New(`\b(reasoning_effort|max_completion_tokens|max_tokens|stop|user|parallel_tool_calls|response_format|temperature|top_p|seed|presence_penalty|frequency_penalty|tool_choice|tools)\b`)

// chatCall is one Chat Completions request in the canonical format, from
// the chat route or decoded from another ingress.
type chatCall struct {
	alias        string
	model        *config.Model
	body         map[string]json.RawMessage
	stream       bool
	messages     []json.RawMessage
	quotaPayload []byte
	// ingress is the route capability the client called: chat, or
	// messages, responses and generate_content translated through here.
	ingress string
	// fieldNames renames canonical fields to the client's own in a
	// provider encoder's refusal (F-011).
	fieldNames map[string]string
	// original is the body as the client sent it, forwarded as is to a
	// target of the same protocol while nothing changed it.
	original *clientBody
	// lossy is what the ingress decoder approximated or left out; each
	// attempt reports it with its own removals.
	lossy lossNotes
	// clientRaw is the Chat Completions body as the client sent it, the
	// one a shadow copy repeats; nil on a translated ingress.
	clientRaw []byte
}

// clientFields rewrites the canonical field names of an encoder message
// into the names the client sent.
func (c chatCall) clientFields(message string) string {
	if len(c.fieldNames) == 0 {
		return message
	}
	return canonicalFieldName.ReplaceAllStringFunc(message, func(name string) string {
		if client, ok := c.fieldNames[name]; ok {
			return client
		}
		return name
	})
}

// serveChat runs the chat pipeline from the guardrails on: quota, cache,
// target order, the per-protocol encoder and the answer.
func (s *Server) serveChat(w http.ResponseWriter, r *http.Request, k *config.Key, call chatCall) {
	// Decided before any step that calls the gateway on this request's
	// behalf (a summary, an allowance fallback), which inherit it.
	r, cacheOnly := s.markCacheOnly(r, k)
	// The request's cache group, decided as early for the same reason: a
	// name outside the rule, or another group than the key's, is refused
	// here, before any lookup.
	r, cacheGroup, ok := s.markCacheGroup(w, r, k, call.body)
	if !ok {
		return
	}
	// Preserve ambiguity checks on the client bytes before replacing messages.
	if config.ModelHasSystemPrompt(call.model) {
		raw := call.quotaPayload
		if call.original != nil {
			raw = call.original.raw
		}
		if len(raw) > 0 && repeatsMember(raw) {
			problem(w, 400, "invalid_request", "The request body repeats a member name; send each member once")
			return
		}
		if !s.applySystemPrompt(w, r, k, &call) {
			return
		}
	}
	// After the mandatory system prompt, which compression leaves alone,
	// and before guardrails, quota and caches.
	s.applyPromptCompression(w, r, &call)
	// The request ceilings before guardrails, quota and caches, so
	// each of them sees the capped request.
	if !s.applyChatCeiling(w, r, k, &call) {
		return
	}
	alias, model, body, stream, messages, quotaPayload := call.alias, call.model, call.body, call.stream, call.messages, call.quotaPayload
	if u := usageFor(r); u != nil {
		u.stream = stream
	}
	// Prompt compression runs on the native Chat ingress only: a
	// translated ingress never uses it, so it never needs its right.
	checked := model
	if call.ingress != "chat" && model.PromptCompression != nil {
		copied := *model
		copied.PromptCompression = nil
		checked = &copied
	}
	if !s.requireModelFeatures(w, r, k, checked, "chat") {
		return
	}
	// Every ingress through the canonical format falls back, Responses
	// included: its decoder already refused stored state, background mode,
	// prompt templates and hosted tools, so what reaches here is stateless.
	fallback := true
	clientBytes := quotaPayload
	if call.original != nil {
		clientBytes = call.original.raw
	}
	if !s.refuseRepeatedMembers(w, r, []string{alias}, clientBytes) {
		return
	}
	if !s.refuseUninspectedOutput(w, r, alias, "chat", body, stream) {
		return
	}
	// The same payload the reservation below is estimated from, taken
	// before the guardrails rewrite the body (precheckQuota reads only what
	// they cannot change).
	precheck := func(margin time.Duration) bool {
		c := s.current(r)
		return s.precheckQuota(w, r, model, "chat", quotaPolicyPayload(c, model, call.ingress, false, body, guardedQuotaPayload(c, body, quotaPayload)), quotaChatWire(c, model, call.ingress, body), margin)
	}
	asSent := body["messages"]
	if !s.applyChatGuardrails(w, r, alias, body, precheck) {
		return
	}
	// What follows reads the messages the guardrails let through: a mask
	// hides a value from the answer cache's key and from the embedding
	// provider as it does from the model. The guardrails replace the field
	// only when they rewrote it, so a request they left alone decodes
	// nothing here.
	if masked := body["messages"]; len(masked) > 0 && (len(asSent) == 0 || &masked[0] != &asSent[0]) {
		var items []json.RawMessage
		if json.Unmarshal(masked, &items) == nil {
			call.messages = items
		}
	}
	// A request larger than the alias's windows (context_overflow):
	// after the input guardrails, so a summary reads only what they let
	// through, and before quota and caches, so they see what is sent.
	if call.model.ContextOverflow != nil && s.current(r).Features["context_overflow"] && !s.requireFeatureRight(w, r, k, "context_overflow") {
		return
	}
	if !s.applyContextOverflow(w, r, k, &call) {
		return
	}
	messages, quotaPayload = call.messages, call.quotaPayload
	// Live evaluation capture is decided before the call so the answer is
	// buffered only for sampled requests.
	capturePolicy, capture := s.captureTarget(r, k, alias)
	if capture {
		spanMarkEvaluated(r)
	}
	if u := usageFor(r); u != nil {
		// An exhausted per-model customer allowance with a fallback alias
		// is answered there on every ingress of the chat
		// pipeline: Chat Completions and the Messages and Responses requests
		// translated through it, whose writer re-encodes the fallback's
		// answer in the client's dialect, exactly as for the semantic
		// fallbacks. Native routes have no fallback and keep the 429.
		u.allowanceFallback = func(target string) bool {
			return s.customerAllowanceFallback(w, r, k, model, body, target)
		}
	}
	if s.current(r).Features["budget_limits"] || s.current(r).Features["tpm_limits"] {
		if !s.prepareQuotaWire(w, r, model, "chat", quotaPolicyPayload(s.current(r), model, call.ingress, false, body, guardedQuotaPayload(s.current(r), body, quotaPayload)), quotaChatWire(s.current(r), model, call.ingress, body)) {
			return
		}
	}
	if !s.beginDurableUsage(w, r, model, "chat", quotaPayload) {
		return
	}
	// Validate the optional control header before any cache lookup/embedding,
	// but keep the established provider-operation start after cache preparation.
	cacheLimit, validTimeout := s.clientTimeout(r)
	if !validTimeout {
		problem(w, 400, "invalid_request", timeoutHeader+" must be a whole number of milliseconds from 1 to 86400000")
		return
	}
	cacheStarted := spanNow(r)
	cached := s.prepareSemanticCache(r, k, alias, model, body, messages, cacheOnly != "", cacheGroup)
	if cacheGroup != "" && (cached != nil || cacheOnly != "") {
		// The group the lookup ran in, on a hit, a miss and a cache-only
		// refusal alike; the cache key itself is never shown.
		w.Header().Set(cacheGroupHeader, cacheGroup)
	}
	if cached != nil && !cacheStarted.IsZero() {
		kind := "semantic"
		if cached.hit != nil && cached.exact {
			kind = "exact"
		}
		spanCache(r, cacheStarted, kind, cached.hit != nil, cached.score)
	}
	if cached != nil && cached.hit != nil {
		if s.current(r).Features["stream_timeouts"] || cacheLimit > 0 {
			var cancel context.CancelFunc
			var ok bool
			r, _, cancel, ok = s.attemptContext(w, r, model, stream)
			if !ok {
				return
			}
			defer cancel()
		}
		s.serveSemanticHit(w, r, cached, stream, includeUsageOf(body))
		return
	}
	if cacheOnly != "" {
		// Nothing to replay, with or without a cache policy on the alias:
		// the request ends here, before any target, retry or fallback.
		s.refuseCacheOnlyMiss(w, r, alias, cacheOnly, stream)
		return
	}
	if cached != nil {
		w.Header().Set("X-Gateway-Cache", "miss")
	}
	r, ctx, cancel, ok := s.attemptContext(w, r, model, stream)
	if !ok {
		return
	}
	defer cancel()
	// The canary split (canary_routing) narrows the candidates to
	// the request's side before any strategy chooses; a sampled request is
	// copied in the background to the shadow target.
	s.noteRequestParams(r, body, false)
	routingStarted := spanNow(r)
	canary := s.canaryFor(r, k, s.current(r), model, false)
	if call.ingress == "chat" {
		canary.dispatchShadow(r, k, "chat", fallback, model, call.clientRaw)
	}
	model = canary.narrow(model)
	if canary.refuse(w, model) {
		if !routingStarted.IsZero() {
			spanRouting(r, routingStarted, routingStrategyName(s.current(r), model, false, fallback, "chat", body), 0, "", canary.sideName())
		}
		return
	}
	// A pinned session or key (routing_affinity) keeps its target
	// while it is still eligible; otherwise the strategies choose.
	affinity := s.affinityFor(r, k, s.current(r), model, "chat", fallback)
	order := affinity.order(model, "chat")
	pinned := order != nil
	if order == nil {
		order = s.targetOrder(s.current(r), model, fallback)
		order = s.latencyTargetOrder(s.current(r), model, "chat", body, order)
		order = s.adaptiveTargetOrder(s.current(r), model, "chat", fallback, order)
	}
	order = canary.reorder(model, order)
	if !routingStarted.IsZero() {
		spanRouting(r, routingStarted, routingStrategyName(s.current(r), model, pinned, fallback, "chat", body), len(order), firstTargetProvider(model, order), canary.sideName())
	}
	// A retry policy repeats a send on the same target before the
	// alias falls back to the next one, and only before the first byte
	// reaches the client. The policy is per ingress: chat, messages and
	// responses translated through here.
	attempts := retryAttempts(s.current(r), model, call.ingress, chatRetryEligible(body))
	// stream_usage: inject asks every attempt for the usage the
	// client left out, and keeps it out of the client's stream. A translated
	// provider streams its usage anyway: its translator then emits the usage
	// chunk the observer meters, as if the client had asked.
	injectUsage := streamUsageInjection(s.current(r), model, call.ingress, stream, body)
	translatedUsage := includeUsageOf(body) || injectUsage
	var refusals []targetRefusal
	// Image refusals: when every target refused an image the client
	// can fix, the answer is 400 with the image's own code.
	var imageRefusal *imageInputError
	imageRefusals := 0
	var images *imageFetcher
	var retryBackoff time.Duration
	skipped := -1
	// A target whose declared context window is clearly too small is
	// skipped before any call.
	window := s.contextWindowFor(r, model, body)
	for _, slot := range attemptPlan(order, attempts) {
		if slot.pos == skipped {
			continue
		}
		i, targetIndex := slot.pos, slot.target
		// nextTarget: a failure here can still move to another target.
		// retryLeft: this target has another send in the plan.
		nextTarget := fallback && i+1 < len(order)
		retryLeft := slot.try+1 < attempts
		if slot.try > 0 {
			if err := waitRetry(ctx, retryBackoff); err != nil {
				s.fail(w, r, 504, "request_timeout", "Request ended before retry admission", err)
				return
			}
		}
		t := model.Targets[targetIndex]
		var provider *config.Provider
		for j := range s.current(r).Providers {
			if s.current(r).Providers[j].ID == t.Provider {
				provider = &s.current(r).Providers[j]
				break
			}
		}
		if provider == nil {
			s.fail(w, r, 500, "invalid_configuration", "Missing provider", fmt.Errorf("target provider %q is not configured", t.Provider))
			return
		}
		if s.contextWindowExceeds(ctx, r, window, t, alias, "chat") {
			refusals = append(refusals, targetRefusal{provider: t.Provider, message: "the input exceeds this target's max_input_tokens"})
			if ctx.Err() != nil {
				s.upstreamFailed(w, r, ctx, t.Provider, ctx.Err())
				return
			}
			if nextTarget {
				skipped = i
				continue
			}
			s.refuseContextWindow(w, r, k, model, body, window, "chat")
			return
		}
		// The target's request parameter policy builds this
		// attempt's own body; the next target starts from the client's. An
		// openai target can speak the Responses API instead, by
		// configuration or, with api: auto, per request.
		policyBody, parameters, wire := planChatAttempt(s.current(r), model, t, provider.Protocol, call.ingress, body)
		responsesAPI := wire.responses
		if parameters.err != nil {
			// Under a ceiling the client's output limit must be readable;
			// refused before any provider call, like an encoder refusal.
			problem(w, 422, "invalid_request", call.clientFields(parameters.err.Error()))
			return
		}
		// The request ceilings again, after the target's own policy, so
		// neither an override nor a fallback raises them.
		if ceiling := s.attemptCeiling(r); ceiling.caps() {
			capped, err := attemptChatCeiling(s.current(r), ceiling, t, provider.Protocol, policyBody)
			if err != nil {
				problem(w, 422, "invalid_request", call.clientFields(err.Error()))
				return
			}
			policyBody = capped
		}
		// The slice fields of a file part exist on Gemini only: any
		// other target drops or refuses them by the alias's policy.
		policyBody, fileSliceErr := planFileSlices(s.current(r), model, provider.Protocol, policyBody, &parameters)
		// The alias's default slice and resolution, written into the
		// canonical body before it is valued and encoded; the report is this
		// attempt's own, so a fallback to another target clears it.
		w.Header().Del(fileDefaultsHeader)
		if files := fileOptionsFor(s.current(r), model); files.enabled && provider.Protocol == "gemini" {
			var applied int
			policyBody, applied = withChatFileDefaults(policyBody, files.defaults)
			noteFileDefaults(w, applied)
		}
		setDroppedHeader(w, parameters, call.fieldNames)
		setTranslationLossy(w, call.lossy, wire.cacheDropped)
		// The target's automatic prompt cache points, placed by the
		// Messages and Converse encoders when the client placed none.
		promptCache := promptCacheFor(provider.Protocol, t)
		// A Gemini thought signature rides inside a tool call ID; any other
		// provider refuses such an ID, so this attempt sends it bare.
		attemptBody := policyBody
		if provider.Protocol != "gemini" {
			if bare, changed := withoutGeminiSignatures(policyBody); changed {
				attemptBody = bare
			}
		}
		// An openai target, on Chat Completions or the Responses API, keeps
		// no stored original of an answer the output guardrails may rewrite;
		// the other protocols refuse store true themselves.
		if provider.Protocol == "openai" {
			attemptBody = s.unstoredForRewrites(r, alias, attemptBody)
		}
		// The bodies a provider reads as Chat Completions carry the option
		// itself: openai on Chat Completions, SageMaker (forwarded) and OCI
		// (its encoder maps it to isIncludeUsage).
		if injectUsage && (provider.Protocol == "openai" && !responsesAPI || provider.Protocol == "sagemaker" || provider.Protocol == "oci") {
			attemptBody = withInjectedStreamUsage(attemptBody)
		}
		upstreamModel, _ := json.Marshal(t.Model)
		payload := call.original.forward(attemptBody, upstreamModel)
		if payload == nil {
			attemptBody["model"] = upstreamModel
			var err error
			if payload, err = json.Marshal(attemptBody); err != nil {
				problem(w, 400, "invalid_request", "Cannot encode request")
				return
			}
		}
		path := t.Paths["chat"]
		if path == "" {
			path = "/chat/completions"
		}
		// The circuit breaker keys a destination by its chat path, before
		// any protocol translation picks the wire path.
		breakerPath := path
		// Valuation reads the canonical chat body, whatever the wire format.
		chatPayload := payload
		// The request is expressed in the target's protocol before any
		// admission or send: a target that cannot express it is skipped,
		// with no provider call, and the next target is tried.
		translateErr := fileSliceErr
		// image_input_translation: references the provider fetches
		// pass through; with image_url_download, URLs a bytes-only target
		// cannot take are downloaded once per request and sent inline.
		imageOpts := imageOptions{refs: s.current(r).Features["image_input_translation"], protocol: provider.Protocol, prefixes: s.current(r).ImageInputs.ReferencePrefixes, files: fileOptionsFor(s.current(r), model)}
		if translateErr == nil && imageOpts.refs && s.current(r).Features["image_url_download"] && needsImageBytes(provider.Protocol) {
			if images == nil {
				images = s.newImageFetcher(s.current(r))
			}
			source := attemptBody
			if provider.Protocol == "gemini" {
				source = policyBody
			}
			if inlined, changed, err := images.inlineImages(ctx, source["messages"], provider.Protocol, imageOpts.prefixes); err != nil {
				translateErr = err
			} else if changed {
				policyBody, attemptBody = withMessages(policyBody, inlined), withMessages(attemptBody, inlined)
			}
		}
		if translateErr == nil && responsesAPI {
			if payload, translateErr = responsesChatRequestWith(attemptBody, t.Model, stream, parameters.effortObject); translateErr == nil {
				path = responsesWirePath(t, wire)
			}
		}
		switch protocol := provider.Protocol; {
		case translateErr != nil:
			// A download refusal: the encoder does not run.
		// Converse, generateContent or Messages instead of Chat
		// Completions; the answer is translated back below, so the rest of
		// the pipeline is unchanged.
		case protocol == "bedrock":
			payload, path, translateErr = bedrockRequestImages(attemptBody, t.Model, stream, promptCache, imageOpts, t.AdaptiveThinking())
		case protocol == "gemini":
			payload, path, translateErr = geminiChatRequestImages(policyBody, t.Model, stream, imageOpts)
		case protocol == "cohere":
			payload, path, translateErr = cohereChatRequest(attemptBody, t.Model, stream)
		case protocol == "sagemaker":
			payload, path, translateErr = sagemakerChatRequest(attemptBody, t.Model, stream)
		case protocol == "watsonx":
			project := ""
			if provider.Auth != nil {
				project = provider.Auth.Project
			}
			payload, path, translateErr = watsonxChatRequest(attemptBody, t.Model, project, stream)
		case protocol == "sap_ai_core":
			payload, path, translateErr = sapChatRequest(attemptBody, t.Model, stream)
		case protocol == "triton":
			payload, path, translateErr = s.tritonChatRequest(ctx, provider, attemptBody, t.Model, stream)
		case protocol == "oci":
			var compartment string
			if compartment, translateErr = s.ociCompartment(ctx, provider); translateErr == nil {
				payload, path, translateErr = ociChatRequest(attemptBody, t.Model, compartment, stream)
			}
		case protocol == "anthropic":
			payload, path, translateErr = anthropicChatRequestImages(attemptBody, t.Model, stream, promptCache, imageOpts, t.AdaptiveThinking())
			if translateErr == nil && parameters.thinkingSummary {
				payload = anthropicThinkingSummary(payload)
			}
		}
		if translateErr != nil {
			// The client's request failed here, not the provider.
			refusal := call.clientFields(translateErr.Error())
			refusals = append(refusals, targetRefusal{provider: t.Provider, message: refusal})
			if ie := (*imageInputError)(nil); errors.As(translateErr, &ie) {
				imageRefusal, imageRefusals = ie, imageRefusals+1
			}
			s.recordSkippedAttempt(ctx, r, t.Provider, alias, "chat", "translation_refused", refusedField(translateErr.Error()))
			if ctx.Err() != nil {
				s.upstreamFailed(w, r, ctx, t.Provider, ctx.Err())
				return
			}
			if nextTarget {
				skipped = i
				continue
			}
			if s.contextWindowFallback(w, r, k, model, body, window) {
				return
			}
			if imageRefusal != nil && imageRefusals == len(refusals) {
				problem(w, 400, imageRefusal.code, refusalMessage(refusals))
				return
			}
			problem(w, 422, "unsupported_on_provider", refusalMessage(refusals))
			return
		}
		// Vertex AI takes the caller's hierarchy as request labels.
		payload = withProviderLabels(payload, s.providerRequestLabels(r, s.current(r), provider))
		// Z.ai ignores max_completion_tokens; its output limit is max_tokens.
		if !responsesAPI && zaiConnection(provider) {
			payload = zaiOutputLimit(payload)
		}
		// OpenAI's current chat models refuse max_tokens; its name there
		// is max_completion_tokens.
		if !responsesAPI && openaiConnection(provider) {
			payload = openaiOutputLimit(payload)
		}
		parent := telemetry.FromContext(ctx)
		attempt := parent.Child()
		attemptStart := time.Now()
		if !s.admitTargetPrice(r, alias, t, "chat") {
			if nextTarget {
				skipped = i
				continue
			}
			modelPriceRequired(w, alias)
			return
		}
		releaseDestination, admissionErr := s.acquireDestination(ctx, s.current(r), t, provider)
		if admissionErr != nil {
			if nextTarget && ctx.Err() == nil {
				skipped = i
				continue
			}
			if ctx.Err() == nil && s.contextWindowFallback(w, r, k, model, body, window) {
				return
			}
			// gateway:problem-policy destination admission capacity intentionally refuses this attempt
			problem(w, 503, "destination_overloaded", "Destination admission unavailable; retry later")
			return
		}
		sendContext := telemetry.ContextWithSpan(ctx, attempt)
		if call.ingress == "chat" && !responsesAPI && (provider.Protocol == "openai" && path == "/chat/completions" || provider.Protocol == "anthropic" || provider.Protocol == "gemini" && !provider.VertexGemini()) {
			sendContext = credentialChatContext(sendContext)
		}
		var dispatchProvider *config.Provider
		var credentialReceipt *providerCredentialReceipt
		var credentialErr error
		completeAttempt := func(int, error) {}
		selectDispatch := func() {
			dispatchProvider, credentialReceipt, credentialErr = s.selectProviderCredential(sendContext, provider, payload)
			if credentialErr == nil {
				credentialErr = s.providerNetworkCheck(sendContext, dispatchProvider)
			}
			if credentialReceipt != nil {
				sendContext = context.WithValue(sendContext, selectedCredentialContextKey{}, credentialReceipt)
			}
		}
		sharedCircuit := s.current(r).Features["shared_circuit_breaker"] && s.current(r).Features["circuit_breaker"]
		if sharedCircuit {
			selectDispatch()
		}
		if credentialErr != nil {
			releaseDestination()
			completeAttempt(0, errAttemptNotSent)
			if providerNotSent(credentialErr) && nextTarget && ctx.Err() == nil {
				skipped = i
				continue
			}
			// gateway:problem-policy credential availability refuses before send accounting
			writeUpstreamProblem(w, ctx, credentialErr)
			return
		}
		breakerProvider, breakerContext := provider, ctx
		if sharedCircuit {
			breakerProvider, breakerContext = dispatchProvider, sendContext
		}
		var circuitErr error
		completeAttempt, circuitErr = s.beforeAttemptAdmission(breakerContext, s.current(r), t, breakerProvider, breakerPath)
		if circuitErr != nil {
			releaseDestination()
			s.recordSkippedAttempt(ctx, r, t.Provider, alias, "chat", circuitSkipReason(circuitErr), "")
			if nextTarget {
				skipped = i
				continue
			}
			if s.contextWindowFallback(w, r, k, model, body, window) {
				return
			}
			// gateway:problem-policy circuit policy intentionally refuses an upstream attempt
			s.attemptAdmissionFailed(w, r, circuitErr)
			return
		}
		if !sharedCircuit {
			selectDispatch()
		}
		if credentialErr != nil {
			releaseDestination()
			completeAttempt(0, errAttemptNotSent)
			if providerNotSent(credentialErr) && nextTarget && ctx.Err() == nil {
				skipped = i
				continue
			}
			// gateway:problem-policy credential availability refuses before send accounting
			writeUpstreamProblem(w, ctx, credentialErr)
			return
		}
		s.captureValuation(ctx, provider.ID, t.Model, "chat", chatPayload)
		noteParameters(r, parameters)
		noteWireAPI(r, wire.api())
		observeLatency := s.startLatencyAttempt(ctx, s.current(r), model, "chat", body, targetIndex)
		observeAdaptive := s.startAdaptiveAttempt(ctx, s.current(r), model, "chat", targetIndex)
		upstream, err := s.forward(sendContext, dispatchProvider, path, "application/json", payload)
		// A transport failure, before any answer, may be retried; an answer
		// the gateway could not translate was already served and charged.
		transportFailure := retryableFailure(err)
		// A provider that answers a stream request with a buffered JSON body
		// is refused before the client's stream starts (F-015). That answer
		// was served, so it is never retried on the same target.
		didNotStream := false
		if err == nil && upstream != nil && stream && upstream.StatusCode < 300 && (responsesAPI || provider.Protocol == "anthropic" || provider.Protocol == "gemini" || provider.Protocol == "cohere" || provider.Protocol == "bedrock" || provider.Protocol == "watsonx" || provider.Protocol == "sap_ai_core" || provider.Protocol == "triton") &&
			strings.HasPrefix(upstream.Header.Get("Content-Type"), "application/json") {
			upstream, didNotStream = providerDidNotStream(upstream), true
		}
		// Under a budget, a translated answer is measured from the
		// provider's own usage, which its adapter reads (providerMeter).
		var meter *providerMeter
		if responsesAPI || provider.Protocol != "openai" {
			meter = s.adapterMeter(r, t.Model)
		}
		if err == nil && upstream != nil && responsesAPI {
			upstream, err = responsesChatResponse(upstream, clientModel(r, alias), stream, translatedUsage, meter)
		}
		if err == nil && upstream != nil && provider.Protocol == "bedrock" {
			upstream, err = bedrockResponse(upstream, clientModel(r, alias), stream, translatedUsage, meter)
		}
		if err == nil && upstream != nil && provider.Protocol == "gemini" {
			upstream, err = geminiChatResponse(upstream, clientModel(r, alias), stream, translatedUsage, meter)
		}
		if err == nil && upstream != nil && provider.Protocol == "anthropic" {
			upstream, err = anthropicChatResponse(upstream, clientModel(r, alias), stream, translatedUsage, meter)
		}
		if err == nil && upstream != nil && provider.Protocol == "cohere" {
			upstream, err = cohereChatResponse(upstream, clientModel(r, alias), stream, translatedUsage, meter)
		}
		if err == nil && upstream != nil && provider.Protocol == "sagemaker" {
			upstream, err = sagemakerChatResponse(upstream, clientModel(r, alias), stream)
		}
		if err == nil && upstream != nil && provider.Protocol == "oci" {
			upstream, err = ociChatResponse(upstream, clientModel(r, alias), stream, translatedUsage)
		}
		if err == nil && upstream != nil && provider.Protocol == "watsonx" {
			upstream, err = watsonxChatResponse(upstream, clientModel(r, alias), stream, translatedUsage)
		}
		if err == nil && upstream != nil && provider.Protocol == "sap_ai_core" {
			upstream, err = sapChatResponse(upstream, clientModel(r, alias), stream, translatedUsage)
		}
		if err == nil && upstream != nil && provider.Protocol == "triton" {
			upstream, err = tritonChatResponse(upstream, clientModel(r, alias), stream, translatedUsage)
		}
		// The zai preset's own finish reasons become the canonical ones.
		if err == nil && upstream != nil && !responsesAPI && zaiConnection(provider) {
			upstream = zaiFinishResponse(upstream, stream)
		}
		// With a retry policy, a stream is held until its first byte: a
		// provider that fails before its first event is retried like a
		// transport failure, since the client has seen nothing.
		if err == nil && upstream != nil && attempts > 1 && (retryLeft || nextTarget) && stream && upstream.StatusCode < 300 {
			if err = awaitFirstByte(upstream); err != nil {
				upstream, transportFailure = nil, retryableFailure(err)
			}
		}
		// A native provider error leaves in the canonical error shape, so
		// every client reads the provider's message the same way.
		if err == nil && upstream != nil && upstream.StatusCode >= 400 && provider.Protocol != "openai" {
			upstream = canonicalUpstreamError(upstream)
		}
		if providerNotSent(err) {
			usageFor(r).retractSend()
			releaseDestination()
			completeAttempt(0, err)
			if nextTarget && ctx.Err() == nil {
				skipped = i
				continue
			}
			// gateway:problem-policy credential availability refuses a send, not a provider attempt
			writeUpstreamProblem(w, ctx, err)
			return
		}
		observeLatency(upstream, err)
		observeAdaptive(upstream, err)
		affinity.record(model, targetIndex, upstream, err)
		canary.record(model, targetIndex, upstream, err, attemptStart)
		if err != nil || upstream == nil {
			releaseDestination()
		} else {
			holdDestinationResponse(upstream, releaseDestination)
		}
		status := upstreamErrorStatus(ctx, err)
		result := upstreamResult(ctx)
		if upstream != nil {
			status = upstream.StatusCode
			result = "response"
		}
		completeAttempt(status, attemptOutcome(status, err, upstream != nil))
		s.metrics.Attempt(t.Provider, alias, result, time.Since(attemptStart))
		s.metrics.ProviderError(t.Provider, alias, providerErrorClass(result, status))
		s.noteFirstChoice(r, s.current(r), model, targetIndex)
		s.armProviderCut(r, completeAttempt, status, err == nil && upstream != nil, t.Provider, alias)
		if u := usageFor(r); u != nil {
			u.attempts++
			u.noteAttemptOutcome(status, err, didNotStream)
			// Translated answers name the alias (clientModel), not the
			// provider's model; the server span then omits response identity.
			u.answerTranslated = responsesAPI || provider.Protocol != "openai"
		}
		// Without a trace exporter or request events nothing reads the
		// attempt's GenAI attributes.
		if s.attemptGenAIConsumed() {
			genai := attemptGenAI(r, provider, t.Provider, t.Model, alias, "chat", status, err)
			s.tracer.Record(telemetry.Span{Context: attempt, Name: attemptSpanName("POST provider.chat", genai), Kind: 3, Started: attemptStart, Ended: time.Now(), StatusCode: status, RequestID: parent.RequestID, TimeoutKind: timeoutKindOf(ctx, err), WireAPI: wire.api(), GenAI: genai})
		}
		spanAttempt(ctx, attempt, attemptStart, status, err, t.Provider, t.Model, alias, wire.api(), "chat", http.MethodPost, true, !parameters.empty())
		ida := identityAttrs(logIdentity(r))
		s.log.LogAttrs(r.Context(), slog.LevelInfo, "upstream_attempt", retryAttemptAttrs(promptCacheAttrs(logAttemptAttrs(wire.attrs([]slog.Attr{slog.String("request_id", parent.RequestID), slog.String("correlation_id", parent.RequestID), slog.String("trace_id", parent.TraceID), slog.String("span_id", attempt.SpanID), slog.String("parent_span_id", parent.SpanID), slog.String("provider", t.Provider), slog.String("model", alias), slog.Int("status", status), slog.String("result", result), slog.Int64("duration_ms", time.Since(attemptStart).Milliseconds()), ida[0], ida[1], ida[2], ida[3]}), parameters), promptCache), attempts, slot.try)...)
		if err != nil {
			s.logAttemptFailure(telemetry.ContextWithSpan(ctx, attempt), t.Provider, alias, err)
			if transportFailure && retryLeft {
				var again bool
				if retryBackoff, again = retryWait(ctx, "", slot.try, *model.Retry); again {
					continue
				}
			}
			if nextTarget && ctx.Err() == nil {
				skipped = i
				continue
			}
			if ctx.Err() == nil && s.contextWindowFallback(w, r, k, model, body, window) {
				return
			}
			// gateway:problem-logged logAttemptFailure already owns this final upstream attempt cause
			writeUpstreamProblem(w, ctx, err)
			return
		}
		if retryLeft && !didNotStream && retryStatus(upstream.StatusCode) {
			var again bool
			if retryBackoff, again = retryWait(ctx, upstream.Header.Get("Retry-After"), slot.try, *model.Retry); again {
				upstream.Body.Close()
				continue
			}
		}
		if fallback && (upstream.StatusCode == 429 || upstream.StatusCode >= 500) && nextTarget {
			upstream.Body.Close()
			skipped = i
			continue
		}
		if !stream || upstream.StatusCode >= 400 {
			if s.semanticFallback(w, r, k, model, upstream, body) {
				return
			}
			// The last target failed after an earlier one was skipped for
			// its window: the request is the one a provider would have
			// refused for context, so the context fallback may answer it.
			if (upstream.StatusCode == 429 || upstream.StatusCode >= 500) && s.contextWindowFallback(w, r, k, model, body, window) {
				upstream.Body.Close()
				return
			}
		}
		s.observeDurableResponse(r, upstream, "chat", stream && upstream.StatusCode < 400)
		defer upstream.Body.Close()
		w.Header().Set("Content-Type", upstream.Header.Get("Content-Type"))
		w.Header().Set("X-Gateway-Provider", t.Provider)
		s.addResponseDetails(w, r, upstream, t)
		// The provider's own back-off advice reaches the client (F-010).
		if retry := upstream.Header.Get("Retry-After"); retry != "" && (upstream.StatusCode == 429 || upstream.StatusCode == 503) {
			w.Header().Set("Retry-After", retry)
		}
		if u := usageFor(r); u != nil {
			u.provider = t.Provider
		}
		var monitors []config.Guardrail
		if !stream && upstream.StatusCode < 300 {
			output := s.answerGuardrails(r, alias)
			if enforcingGuardrails(output) {
				// The cache keeps the answer as the client saw it, after masking.
				if guarded := s.writeGuardedAnswer(w, r, upstream, output, "chat", false); guarded != nil && upstream.StatusCode == 200 && r.Context().Err() == nil {
					s.completeSemanticCache(cached, t.Provider, guarded)
				}
				return
			}
			monitors = output
		}
		// An error body goes to the client like an answer.
		s.guardErrorBody(w, r, upstream, alias, "chat")
		// gateway:problem-logged forwardMethod provider_response_failed owns upstream HTTP failure metadata
		w.WriteHeader(upstream.StatusCode)
		if stream && upstream.StatusCode < 400 {
			// A streamed answer populates the cache only where no output
			// guardrail applies: streams are not masked, and the entry may
			// later be served as JSON.
			var source io.Reader = upstream.Body
			var assembled *streamAssembler
			if cached != nil && !cached.noStore && upstream.StatusCode == 200 && len(s.outputGuardrails(r, alias)) == 0 {
				assembled = newStreamAssembler()
				reserveStreamBuffer(r.Context(), streamAssemblerLimit)
				source = io.TeeReader(upstream.Body, assembled)
			}
			var filter *usageChunkFilter
			if injectUsage {
				filter = newUsageChunkFilter()
			}
			// Every chat stream reaches here as canonical chunks, whatever
			// the provider or the ingress.
			s.copyInferenceStreamGuarded(w, r, source, "chat", filter, s.newStreamGuard(r, alias, "chat"))
			if assembled != nil && r.Context().Err() == nil {
				if body := assembled.completion(); body != nil {
					s.completeSemanticCache(cached, t.Provider, body)
				}
			}
		} else {
			usageCopy := newUsageCapture(usageFor(r))
			var answer boundedBuffer
			var stored semanticBuffer
			// The answer is kept only for the consumers this request has: a
			// semantic cache session and a sampled live evaluation capture.
			source := io.TeeReader(upstream.Body, usageCopy)
			if capture {
				source = io.TeeReader(source, &answer)
			}
			if cached != nil {
				source = io.TeeReader(source, &stored)
			}
			var tap answerTap
			if len(monitors) > 0 {
				source = io.TeeReader(source, &tap)
			}
			copied := copyAnswer(w, source)
			s.logStreamCopy(r, t.Provider, copied)
			usageCopy.parse(usageFor(r))
			if len(monitors) > 0 {
				s.monitorAnswer(r, monitors, "chat", tap.buf, copied.readErr == nil && copied.writeErr == nil && !tap.overflow)
			}
			if copied.readErr == nil && copied.writeErr == nil && !stored.overflow && upstream.StatusCode == 200 && r.Context().Err() == nil {
				s.completeSemanticCache(cached, t.Provider, stored.Bytes())
			}
			if capture && upstream.StatusCode == 200 {
				// Saved after the answer, so it outlives the request; bounded,
				// and awaited on shutdown.
				team, requestID, facts, messages, response := k.Team, requestIDOf(r), captureFactsOf(r), body["messages"], answer.Bytes()
				// The capture records the organization the request was
				// admitted under, as its request log row does.
				organization := ""
				if u := usageFor(r); u != nil {
					organization = u.organization
				}
				s.goCapture(func() { s.saveCapture(team, organization, alias, requestID, capturePolicy, facts, messages, response) })
			}
		}
		return
	}
}

func (s *Server) forward(ctx context.Context, p *config.Provider, path, contentType string, payload []byte) (*http.Response, error) {
	return s.forwardMethod(ctx, http.MethodPost, p, path, contentType, payload)
}

// forwardMethod is forward for the read and delete calls of stored
// provider resources (Responses lifecycle); a nil payload sends no body.
func (s *Server) forwardMethod(ctx context.Context, method string, p *config.Provider, path, contentType string, payload []byte) (*http.Response, error) {
	return s.forwardMethodProfile(ctx, method, p, path, contentType, payload, nil)
}

// forwardMethodProfile shares authentication, immutable transports and no-send
// accounting. An explicit raw header profile disables native version rewriting.
func (s *Server) forwardMethodProfile(ctx context.Context, method string, p *config.Provider, path, contentType string, payload []byte, rawHeaders http.Header) (*http.Response, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// A provider batch line stops at, or resumes from, this call.
	if call := providerBatchCallOf(ctx); call != nil {
		if resp, handled := s.interceptProviderBatch(ctx, call, p, method, path, payload); handled {
			return resp, nil
		}
	}
	captured, credentialReceipt, credentialErr := s.selectProviderCredential(ctx, p, payload)
	if credentialErr != nil {
		return nil, credentialErr
	}
	p = captured
	if prior, ok := ctx.Value(selectedCredentialContextKey{}).(*providerCredentialReceipt); ok && prior.handle == p {
		credentialReceipt = prior
	}

	base := strings.TrimRight(p.BaseURL, "/")
	// Anthropic's API lives under /v1. The preset once declared the bare
	// host, so /messages went to https://api.anthropic.com/messages (404);
	// discovery already tolerated both forms, inference now does too.
	if rawHeaders == nil && p.Protocol == "anthropic" && !strings.HasSuffix(base, "/v1") && !strings.HasPrefix(path, "/v1/") {
		base += "/v1"
	}
	// Same trap on Gemini: the preset base is the bare host and the API
	// lives under /v1beta (discovery already appended it).
	// Vertex AI carries its version in the publisher path.
	if rawHeaders == nil && p.Protocol == "gemini" && !strings.HasSuffix(base, "/v1beta") && !strings.HasSuffix(base, "/v1") && !p.VertexGemini() {
		base += "/v1beta"
	}
	u := base + path
	var reader io.Reader
	if payload != nil {
		reader = bytes.NewReader(payload)
	}
	ctx, cancelAttempt := context.WithCancelCause(ctx)
	req, err := http.NewRequestWithContext(ctx, method, u, reader) // #nosec G704 -- upstream URL is the operator's provider base URL, not client input
	if err != nil {
		cancelAttempt(err)
		return nil, err
	}
	if payload != nil {
		req.Header.Set("Content-Type", contentType)
	}
	if rawHeaders != nil {
		for name, values := range rawHeaders {
			req.Header[name] = append([]string(nil), values...)
		}
	}
	// Fixed headers an adapter needs on this call (the output format
	// of Azure AI Speech). The credential set below always wins.
	if extra, ok := ctx.Value(upstreamHeadersKey{}).(http.Header); ok && rawHeaders == nil {
		for name, values := range extra {
			req.Header[name] = append([]string(nil), values...)
		}
	}
	// A nil Idempotency-Key is never sent, but it lets net/http replay the
	// POST when a reused keep-alive connection was already closed by the
	// provider before the request went out (llama.cpp does this after
	// streams). Without it that race surfaced as a 502 to the client.
	if rawHeaders == nil {
		req.Header["X-Idempotency-Key"] = nil
	} else {
		req.GetBody = nil
	}
	if err := s.authorizeUpstream(ctx, req, p, payload); err != nil {
		cancelAttempt(err)
		return nil, err
	}
	// Priority PayGo on Gemini on Vertex AI: after the fixed
	// headers, so the connection's mode wins; gcp_adc signs no header.
	if mode := vertexPriorityMode(s.configOf(ctx), p); rawHeaders == nil && mode != config.PriorityPayGoOff && vertexGenerationPath(path) {
		setVertexPriorityHeaders(req, mode)
	}
	if rawHeaders != nil && (req.Body == nil || req.Body == http.NoBody) {
		_, idempotency := req.Header["Idempotency-Key"]
		_, xIdempotency := req.Header["X-Idempotency-Key"]
		if req.Method == http.MethodGet || req.Method == http.MethodHead || idempotency || xIdempotency {
			// Mirror Go's final replayable subset, after authorization/fixed
			// headers. A distinct EOF body fences ambiguous replay, while an
			// ordinary unmarked POST keeps its original zero-length framing.
			req.Body = io.NopCloser(bytes.NewReader(nil))
		}
	}
	if rawHeaders != nil && req.Header.Get("Accept-Encoding") == "" {
		// Any explicit encoding prevents Transport from transparently decoding.
		// Keep an operator's authorized header intact; default only absence.
		req.Header.Set("Accept-Encoding", "identity")
	}
	if p.Protocol == "anthropic" && subscriptionGranted(ctx, p) {
		// Anthropic-version and anthropic-beta are the client's own,
		// already on the request as it sent them, the whole list in its
		// order. Only a missing version gets the default.
		if req.Header.Get("anthropic-version") == "" {
			req.Header.Set("anthropic-version", "2023-06-01")
		}
	} else if p.Protocol == "anthropic" {
		version := p.APIVersion
		if version == "" {
			version = "2023-06-01"
		}
		req.Header.Set("anthropic-version", version)
		if beta := anthropicBetaFrom(ctx); beta != "" {
			req.Header.Set("anthropic-beta", beta)
		}
	}
	if typeSafeDirect(p) {
		for name, header := range typeSafeOptInHeaders {
			if typeSafeOptIn(ctx, name) {
				req.Header.Set(header, "true")
			}
		}
	}
	span := telemetry.FromContext(ctx)
	if span.TraceID != "" {
		req.Header.Set("traceparent", span.Traceparent())
		req.Header.Set("X-Request-Id", span.RequestID)
	}
	// A provider response cannot authorize a second destination for the client's
	// prompt or credentials. Copy the client to avoid mutating shared state.
	selectedClient, releaseNetwork, networkErr := s.providerNetworkClient(ctx, p)
	if networkErr != nil {
		cancelAttempt(networkErr)
		return nil, networkErr
	}
	client := *selectedClient
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	if err := ctx.Err(); err != nil {
		releaseNetwork()
		cancelAttempt(err)
		return nil, err
	}
	// From here the provider may bill. With stream_settle_on_disconnect
	// a measured stream's call survives its client leaving; it is given up
	// again (and the client's disconnect takes effect) unless the attempt
	// ends in a stream to read.
	lingering, keepLingering := armStreamAttempt(ctx), false
	defer func() {
		if !keepLingering {
			lingering.disarm()
		}
	}()
	if err := ctx.Err(); err != nil {
		// The client left while an earlier answer was being given up.
		releaseNetwork()
		cancelAttempt(err)
		return nil, err
	}
	s.durableAttemptStarted(ctx)
	stopAttemptClock := startAttemptClock(ctx, p.ID, cancelAttempt)
	resp, err := client.Do(req) // #nosec G704 -- configured provider origin
	if fired := stopAttemptClock(); fired != nil {
		// The attempt timeout won: headers that arrived at the same moment
		// are not an answer, because the request is already cancelled.
		if err == nil {
			_ = resp.Body.Close()
		}
		resp, err = nil, fired
	}
	if err != nil {
		releaseNetwork()
	} else {
		holdProviderNetwork(resp, releaseNetwork)
	}
	if err == nil {
		s.observeProviderCredential(ctx, credentialReceipt, resp)
	}
	if err != nil {
		cancelAttempt(err)
		return nil, err
	}
	if clocks, streamed := streamClocksFrom(ctx); streamed && resp.StatusCode >= 200 && resp.StatusCode < 300 {
		if err := watchStreamBody(ctx, resp, clocks, cancelAttempt); err != nil {
			return nil, err
		}
	} else {
		resp.Body = cancelOnClose{resp.Body, cancelAttempt}
	}

	upstreamStatus := resp.StatusCode
	// A 304 answers the conditional request of a client signed in to its
	// own plan (the Codex model catalog): no Location, nothing to
	// follow; it goes back to that client as sent.
	if resp.StatusCode >= 300 && resp.StatusCode < 400 && (resp.StatusCode != http.StatusNotModified || !subscriptionGranted(ctx, p)) {
		redirected := providerRedirect(resp)
		s.logRemoteResponse(ctx, "provider_response_failed", "provider", p.ID, redirected.StatusCode, upstreamStatus)
		return redirected, nil
	}
	if resp.StatusCode >= 400 && p.AuthType() == "aws_sigv4" {
		resp = scrubAWSCredentialEcho(resp)
	}
	if resp.StatusCode >= 400 {
		// Every route relays provider errors from here: no quote of the
		// connection's credential reaches the client. The scrubber
		// is given the credential headers only, never the client's request:
		// below a window too long to guess its decisions do not depend on the
		// credential, so a provider that reflects request text cannot be used
		// as an echo oracle.
		resp = scrubProviderError(resp, p.Protocol, sentCredentials(req.Header, p), s.providerErrorNames)
	}
	s.logRemoteResponse(ctx, "provider_response_failed", "provider", p.ID, resp.StatusCode, upstreamStatus)
	keepLingering = resp.StatusCode >= 200 && resp.StatusCode < 300
	return resp, nil
}

// providerDidNotStream turns a buffered answer to a stream request into a
// 502 that says so.
func providerDidNotStream(resp *http.Response) *http.Response {
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	_ = resp.Body.Close()
	body, _ := json.Marshal(map[string]any{"error": map[string]any{"message": "The provider did not stream: it answered a stream request with a JSON body", "type": "upstream_error", "param": nil, "code": "provider_did_not_stream"}})
	return &http.Response{StatusCode: http.StatusBadGateway, Status: "502 Bad Gateway", Proto: resp.Proto, ProtoMajor: resp.ProtoMajor, ProtoMinor: resp.ProtoMinor,
		Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(bytes.NewReader(body)), ContentLength: int64(len(body)), Request: resp.Request}
}

// providerRedirect turns a provider redirect, which is never followed with
// the gateway's credential, into a 502 that says so; the Location is not
// relayed (F-008).
func providerRedirect(resp *http.Response) *http.Response {
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	_ = resp.Body.Close()
	body, _ := json.Marshal(map[string]any{"error": map[string]any{"message": fmt.Sprintf("The provider answered with a redirect (%d), which the gateway does not follow", resp.StatusCode), "type": "upstream_error", "param": nil, "code": "provider_redirect"}})
	out := &http.Response{StatusCode: http.StatusBadGateway, Status: "502 Bad Gateway", Proto: resp.Proto, ProtoMajor: resp.ProtoMajor, ProtoMinor: resp.ProtoMinor,
		Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(bytes.NewReader(body)), ContentLength: int64(len(body)), Request: resp.Request}
	return out
}

// awsCredentialEcho marks an AWS error body that repeats signed material:
// on a signature mismatch AWS returns the canonical request it expected,
// session token included (F-004).
var awsCredentialEcho = []string{"x-amz-security-token", "credential=", "signature=", "canonical string", "string-to-sign", "string to sign"}

var awsCredentialErrors = []string{"InvalidSignatureException", "IncompleteSignatureException", "UnrecognizedClientException", "ExpiredTokenException", "InvalidClientTokenId", "MissingAuthenticationToken"}

// scrubAWSCredentialEcho replaces an AWS authentication error with a fixed
// message, so no credential material reaches the API client on any route;
// the provider status stays.
func scrubAWSCredentialEcho(resp *http.Response) *http.Response {
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	_ = resp.Body.Close()
	lower := strings.ToLower(string(raw))
	echo := false
	for _, marker := range awsCredentialEcho {
		echo = echo || strings.Contains(lower, marker)
	}
	errorType := resp.Header.Get("X-Amzn-Errortype")
	for _, name := range awsCredentialErrors {
		echo = echo || strings.HasPrefix(errorType, name) || strings.Contains(string(raw), name)
	}
	if echo {
		raw, _ = json.Marshal(map[string]string{"message": "The provider rejected the gateway's credentials (" + strings.SplitN(errorType, ":", 2)[0] + "); the gateway log has the request ID"})
		resp.Header.Del("X-Amzn-Errortype")
		resp.Header.Set("Content-Type", "application/json")
	}
	resp.Body = io.NopCloser(bytes.NewReader(raw))
	resp.ContentLength = int64(len(raw))
	resp.Header.Del("Content-Length")
	return resp
}

// streamCopy is what relaying a provider body to the client did: the bytes
// that reached the client writer and the error that stopped it, if any.
type streamCopy struct {
	bytes    int64
	readErr  error // from the provider body; io.EOF is a normal end
	writeErr error // from the client connection
}

// copyBuffers holds the 32 KiB relay buffers. A fresh one per answer was two
// thirds of every byte the chat path allocated, and the collector ran about
// every 400 requests to reclaim them; io.Writer must not retain p, so a
// buffer is free again as soon as the copy returns.
var copyBuffers = sync.Pool{New: func() any { b := make([]byte, 32<<10); return &b }}

// readFault remembers the error, other than the end, its reader failed
// with: relayCopy's own error does not say whether the provider or the
// client broke the copy.
type readFault struct {
	io.Reader
	err error
}

func (f *readFault) Read(p []byte) (int, error) {
	n, err := f.Reader.Read(p)
	if err != nil && err != io.EOF {
		f.err = err
	}
	return n, err
}

// relayCopy is io.Copy with a pooled buffer, for a provider answer relayed
// in one piece.
func relayCopy(w io.Writer, src io.Reader) (int64, error) {
	pooled := copyBuffers.Get().(*[]byte)
	defer copyBuffers.Put(pooled)
	return io.CopyBuffer(w, src, *pooled)
}

func copyStream(w http.ResponseWriter, src io.Reader) streamCopy {
	return copyStreamClocked(w, src, context.Background())
}

func copyStreamClocked(w http.ResponseWriter, src io.Reader, ctx context.Context) streamCopy {
	stall := newWriteStall(w, ctx)
	var result streamCopy
	pooled := copyBuffers.Get().(*[]byte)
	defer copyBuffers.Put(pooled)
	buf := *pooled
	for {
		n, err := src.Read(buf)
		if n > 0 {
			written, writeErr := stall.write(w, buf[:n])
			result.bytes += int64(written)
			if writeErr != nil {
				result.writeErr = writeErr
				return result
			}
		}
		if err != nil {
			if err != io.EOF {
				result.readErr = err
			}
			return result
		}
	}
}

// copyAnswer copies a non-streaming answer and tells, like copyStream, which
// side stopped it: io.Copy alone returns one error for both, and a client
// that left is not a provider failure.
func copyAnswer(w io.Writer, src io.Reader) streamCopy {
	cw := &answerWriter{w: w}
	_, err := relayCopy(cw, src)
	c := streamCopy{bytes: cw.n, writeErr: cw.err}
	if err != nil && cw.err == nil {
		c.readErr = err
	}
	return c
}

type answerWriter struct {
	w   io.Writer
	n   int64
	err error
}

func (a *answerWriter) Write(p []byte) (int, error) {
	n, err := a.w.Write(p)
	a.n += int64(n)
	if err != nil && a.err == nil {
		a.err = err
	}
	return n, err
}

// relayStream copies a provider body to the client and logs, once, a copy
// that stopped early. The status line is already out by then, so the log is
// the only trace of a truncated answer. It reports whether the copy
// reached the end of the body.
func (s *Server) relayStream(w http.ResponseWriter, r *http.Request, src io.Reader, provider string) bool {
	c := copyStream(w, src)
	s.logStreamCopy(r, provider, c)
	return c.readErr == nil && c.writeErr == nil
}

// logStreamCopy logs a copy interrupted by the provider at Warn, and one
// interrupted by the client or administrative stop at Info: these are not
// provider faults. The stop has its own bounded side/cause, never client blame.
func (s *Server) logStreamCopy(r *http.Request, provider string, c streamCopy) {
	if c.readErr == nil && c.writeErr == nil {
		return
	}
	level, side, cause := slog.LevelWarn, "provider", c.readErr
	if stoppedByPanic(r.Context()) && winningClock(c.readErr) == nil && winningClock(c.writeErr) == nil {
		level, side, cause = slog.LevelInfo, "gateway", errGatewayStopped
	} else if c.writeErr != nil || clientCanceled(r.Context()) {
		level, side = slog.LevelInfo, "client"
		if c.writeErr != nil {
			cause = c.writeErr
		}
	}
	noteStreamCut(r, side)
	s.log.LogAttrs(r.Context(), level, "stream_copy_failed", slog.String("provider", provider), slog.String("side", side), slog.Int64("bytes_sent", c.bytes), slog.String("error", upstreamCause(cause)), slog.String("timeout_kind", timeoutKindOf(r.Context(), cause)))
}

// bodyProblem answers 413 when the body went over its limit, as the other
// endpoints do, and 400 for anything else the reader or decoder rejected.
func bodyProblem(w http.ResponseWriter, err error, limit string) {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		problem(w, 413, "request_too_large", limit)
		return
	}
	problem(w, 400, "invalid_request", "Invalid JSON")
}
