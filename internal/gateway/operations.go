package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
)

type operation struct {
	capability string
	path       string
	multipart  bool
	// eitherBody accepts JSON or multipart/form-data, decided per request
	// by its Content-Type (the Images edit route).
	eitherBody bool
	// compact is POST /v1/responses/compact: a Responses call that answers
	// one JSON compaction of the context window it is sent
	// (https://developers.openai.com/api/docs/guides/compaction). Every
	// rule of the Responses route applies; only the upstream path, the
	// answer's shape and what the call cannot do (stream, background)
	// differ.
	compact bool
}

// compactDialect names the compaction body in the steps that read its
// fields: request ceilings, the request parameter policy and the budget
// profile (quotaCompactionRequest, quotaCompactionMeasurement).
const compactDialect = "responses_compact"

var operations = []operation{
	{capability: "messages", path: "/messages"},
	{capability: "responses", path: "/responses"},
	{capability: "responses", path: "/responses/compact", compact: true},
	{capability: "embeddings", path: "/embeddings"},
	{capability: "images", path: "/images/generations"},
	{capability: "image_edits", path: "/images/edits", eitherBody: true},
	{capability: "audio_speech", path: "/audio/speech"},
	{capability: "audio_transcriptions", path: "/audio/transcriptions", multipart: true},
	{capability: "video"},
	{capability: "rerank"},
	{capability: "decisions", path: "/decisions"},
	{capability: "systemone", path: "/systemone"},
	{capability: "gemini_decisions", path: "/decisions"},
	{capability: "interactions", path: "/interactions"},
	{capability: "moderations", path: "/moderations"},
	{capability: "ocr", path: "/ocr"},
}

func (s *Server) operation(declared operation) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		op := declared
		// dialect is the body's own profile for the steps that read or
		// write its fields (request ceilings, the parameter policy,
		// the budget profile): a compaction has no output limit,
		// sampling or reasoning settings to cap or set.
		dialect := op.capability
		if op.compact {
			dialect = compactDialect
		}
		if op.eitherBody {
			media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
			op.multipart = media == "multipart/form-data"
		}
		if op.capability == "messages" {
			r = withAnthropicBeta(r)
			var ok bool
			if r, ok = s.withSubscriptionCredential(w, r, op.capability); !ok {
				return
			}
			r = withDialectKey(r, "X-Api-Key")
		}
		if op.capability == "responses" {
			var ok bool
			if r, ok = s.withSubscriptionCredential(w, r, op.capability); !ok {
				return
			}
		}
		if op.capability == "systemone" {
			r = withTypeSafeOptIns(r)
		}
		if op.capability == "gemini_decisions" || op.capability == "interactions" {
			// The Gemini SDKs send the key in x-goog-api-key, never in the URL.
			if query, err := url.ParseQuery(r.URL.RawQuery); err != nil || query.Has("key") {
				problem(w, 400, "invalid_request", "Send the gateway key in the x-goog-api-key or Authorization header, not in the URL")
				return
			}
			r = withDialectKey(r, "X-Goog-Api-Key")
		}
		if !s.inferenceEnabled(w, r, op.capability) {
			return
		}
		k := s.callerForInference(w, r, "route:"+op.capability)
		if k == nil {
			return
		}
		// Read up to the largest limit an alias may have; the named
		// model's own limit applies once it is known.
		ceiling := s.current(r).RequestBodyCeiling(false)
		release, ok := s.admitInference(w, r, ceiling)
		if !ok {
			return
		}
		defer release()
		r.Body = http.MaxBytesReader(w, r.Body, ceiling)
		payload, err := io.ReadAll(r.Body)
		if err != nil {
			problem(w, 413, "request_too_large", "Request exceeds "+mibText(ceiling))
			return
		}
		var alias string
		var body map[string]json.RawMessage
		agentCall := false
		// guardedInteractionStream: the client asked for a stream on an
		// alias whose output guardrails need the whole answer first.
		guardedInteractionStream := false
		if op.multipart {
			media, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
			if err != nil || media != "multipart/form-data" || params["boundary"] == "" {
				problem(w, 400, "invalid_request", "multipart/form-data required")
				return
			}
			reader := multipart.NewReader(bytes.NewReader(payload), params["boundary"])
			for {
				part, err := reader.NextPart()
				if err == io.EOF {
					break
				}
				if err != nil {
					problem(w, 400, "invalid_request", "Invalid multipart body")
					return
				}
				if part.FormName() == "model" {
					value, err := io.ReadAll(io.LimitReader(part, 256))
					if err != nil {
						problem(w, 400, "invalid_model", "Invalid model field")
						return
					}
					alias = string(value)
					break
				}
			}
		} else {
			if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
				problem(w, 415, "unsupported_media_type", "application/json required")
				return
			}
			if err := json.Unmarshal(payload, &body); err != nil || body == nil {
				problem(w, 400, "invalid_request", "JSON object required")
				return
			}
			if op.capability == "interactions" && !responseFieldPresent(body["model"]) && responseFieldPresent(body["agent"]) {
				// An agent interaction names an agent instead of a model:
				// the alias is looked up by that name, and the
				// target's model is the provider's agent.
				body["model"] = body["agent"]
				agentCall = true
			}
			if op.capability == "responses" || op.capability == "messages" {
				// A request that names no model takes its default model,
				// resolved and checked like a named one.
				if changed, ok := s.applyDefaultModel(w, r, k, body); !ok {
					return
				} else if changed {
					if encoded, err := json.Marshal(body); err == nil {
						payload = encoded
					}
				}
			}
			if err := json.Unmarshal(body["model"], &alias); err != nil {
				problem(w, 400, "invalid_model", "model is required")
				return
			}
			if (op.capability == "gemini_decisions" || op.capability == "image_edits" || op.capability == "interactions") && repeatsMember(payload) {
				// These routes refuse references to the shared provider
				// account; a repeated member could hide one from the
				// gateway's decoder (it keeps the last) and not from the
				// provider's. Refused whatever the policies.
				problem(w, 400, "invalid_request", "The request body repeats a member name; send each member once")
				return
			}
			if op.capability == "gemini_decisions" {
				if reason := validGeminiDecision(body); reason == "file_uri_unsupported" {
					// A Files API URI names a file in the provider project
					// every team shares.
					problem(w, 422, reason, "Gemini decisions accept inline data or public https URLs, not Files API URIs")
					return
				} else if reason != "" {
					problem(w, 400, "invalid_decision", geminiDecisionProblems[reason])
					return
				}
			}
			if op.capability == "decisions" && !validDecision(body) {
				problem(w, 400, "invalid_decision", "Decisions require input and 1-400 typed questions")
				return
			}
			if op.capability == "systemone" {
				images := typeSafeOptIn(r.Context(), "images")
				if hasSystemOneMedia(body) && !(images && validSystemOneAssets(body)) {
					problem(w, 422, "unsupported_media", "System One images require TypeSafe-Danger-Zone-Images: true and assets of base64 PNG or JPEG images")
					return
				}
				if !validSystemOneQuestions(body, images) {
					problem(w, 400, "invalid_systemone", "System One requires state and 1-64 named noul, choice or score questions")
					return
				}
			}
			if op.capability == "messages" && !validAnthropicMessages(body) {
				problem(w, 400, "invalid_messages", "Messages require max_tokens, a non-empty messages array, and an optional boolean stream")
				return
			}
			if op.capability == "ocr" && !validOCRDocument(body["document"]) {
				problem(w, 400, "invalid_document", "document must be {type: document_url, document_url} or {type: image_url, image_url} with an https or data URL")
				return
			}
			if op.capability == "responses" && !validOpenAIResponse(body, s.responsesLifecycleEnabled(r)) {
				problem(w, 422, "unsupported_response_mode", "Responses require a boolean stream and synchronous execution; background mode is not available")
				return
			}
			if op.compact && (isStream(body) || jsonTrue(body["background"])) {
				// The provider answers a compaction as one JSON object.
				problem(w, 422, "unsupported_response_mode", "A compaction answers one JSON object: send no stream and no background")
				return
			}
		}
		var edit imageEditRequest
		if op.capability == "image_edits" {
			var reason string
			if edit, reason = parseImageEdit(payload, r.Header.Get("Content-Type")); reason == "file_id_unsupported" {
				// A file ID names a file in the provider account every team
				// shares; the gateway owns no such file for this caller.
				problem(w, 422, reason, "Image edits accept image_url references or uploaded files, not file_id")
				return
			} else if reason != "" {
				problem(w, 400, "invalid_image_edit", imageEditProblems[reason])
				return
			}
		}
		if alias == "" {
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
		requestedModel := model
		if !s.withinModelBodyLimit(w, r, model, false, len(payload)) {
			return
		}
		alias = servedName(r, alias, model)
		if !s.requireModelFeatures(w, r, k, model, op.capability) {
			return
		}
		// Before the router can call a model on this request's behalf.
		r, cacheOnly := s.markCacheOnly(r, k)
		if model.AutoRoute != nil {
			// The router picks the alias that serves; everything below
			// applies to that alias.
			var ok bool
			if alias, model, ok = s.routeAutoIngress(w, r, k, alias, model, op.capability, body, len(payload)); !ok {
				return
			}
		}
		if op.capability == "messages" || op.capability == "responses" {
			// A budget tier picks the alias before anything is
			// admitted or reserved; everything below applies to it.
			var ok bool
			if alias, model, ok = s.applyBudgetFallback(w, r, k, alias, model, op.capability, body, len(payload), false); !ok {
				return
			}
		}
		// An alias paid by the person's own provider plan is served
		// to its official client only, and never moved to or from a key.
		if admitted, ok := s.admitSubscription(w, r, requestedModel, model); !ok {
			return
		} else {
			r = admitted
		}
		if u := usageFor(r); u != nil {
			u.operation, u.model, u.stream = op.capability, alias, isStream(body)
			if op.compact {
				u.compaction, u.compactedItems = true, compactionInputItems(body["input"])
			}
		}
		if op.capability == "responses" && !translatedAlias(s.current(r), model, "responses") {
			r = deferHealthForOwnership(r)
		}
		if tagged, ok := s.tagTargets(w, r, model, requestConditionAttributes(model, op.capability, body)); !ok {
			return
		} else {
			model = tagged
		}
		if body != nil {
			s.captureBodyEndUser(r, body)
		}
		// The request ceilings on a native Messages or Responses
		// body, before guardrails, quota and caches.
		if (op.capability == "messages" || op.capability == "responses") && !op.multipart {
			var ok bool
			if body, ok = s.applyNativeCeiling(w, r, k, model, dialect, body, &payload); !ok {
				return
			}
		}
		if op.capability == "responses" && !s.requireResponseBodyFeatures(w, r, k, body) {
			return
		}
		if op.capability == "video" && !s.current(r).Features["quota_video"] {
			for _, target := range model.Targets {
				for _, provider := range s.current(r).Providers {
					if provider.ID == target.Provider && provider.Protocol == "runway" {
						problem(w, 404, "feature_disabled", "Runway video jobs require quota_video")
						return
					}
				}
			}
		}
		if !model.Supports(op.capability) {
			problem(w, 422, "capability_unsupported", "Model does not support this operation")
			return
		}
		if op.capability == "interactions" {
			// Agents and remote environments run tools and code at the
			// provider, outside every control of the gateway: their own
			// flag, off by default (https://m7gtw.com/docs/security/threat-model/).
			if (agentCall || interactionRunsRemotely(body)) && !s.current(r).Features["gemini_interactions_agents"] {
				problem(w, 422, "agents_disabled", interactionProblems["agents_disabled"])
				return
			}
			if !agentCall && responseFieldPresent(body["agent"]) {
				problem(w, 400, "invalid_interaction", "An interaction names a model or an agent, not both")
				return
			}
			// Output guardrails read the whole answer. An enforcing
			// one also needs the answer to exist nowhere else, so the
			// interaction is not stored; a streamed answer is asked for
			// whole, checked, and then sent as the stream's events.
			var guarded bool
			if !interactionSnakeCase(body) {
				problem(w, 400, "member_spelling", interactionProblems["member_spelling"])
				return
			}
			if body, guarded, ok = s.guardedInteraction(w, r, alias, body); !ok {
				return
			}
			guardedInteractionStream = guarded && isStream(body)
			if reason := validInteraction(body, len(model.Targets)); reason == "invalid_interaction" || reason == "member_spelling" {
				problem(w, 400, reason, interactionProblems[reason])
				return
			} else if reason != "" {
				problem(w, 422, reason, interactionProblems[reason])
				return
			}
		}
		if s.refuseTenantProviderState(w, r, op.capability, body) {
			return
		}
		// A tool that names its own model is a second model the
		// request reaches: resolved and checked like the top-level one,
		// before the model rate counter, quota, guardrails and any send.
		var toolPlan *toolModelPlan
		if !op.multipart && body != nil {
			if op.capability == "messages" || op.capability == "responses" {
				var admitted bool
				if toolPlan, admitted = s.admitToolModels(w, r, k, model, op.capability, body); !admitted {
					return
				}
			} else if refuseToolModels(w, "this route", body) {
				return
			}
		}
		// Provider-native skills are decided before the model
		// rate counter and the dialect: a refused request spends no slot, and
		// a translated alias gets this refusal rather than a lossy drop.
		if op.capability == "messages" && !s.admitNativeSkills(w, r, k, model, body) {
			return
		}
		if !s.admitModelRate(w, r, k, alias) {
			return
		}
		// An alias with a target that does not speak this dialect goes
		// through the canonical chat format; stored state,
		// containers and the native SSE profiles apply only natively.
		if (op.capability == "messages" || op.capability == "responses") && translatedAlias(s.current(r), model, op.capability) {
			if op.compact {
				// The chat format has no compaction to translate to.
				problem(w, 422, "capability_unsupported", "Compaction is served only by an alias whose targets speak the Responses API natively")
				return
			}
			s.serveTranslatedIngress(w, r, k, alias, model, op.capability, body, false)
			return
		}
		// A conversation that went through Gemini earlier carries the thought
		// signature in its tool call IDs; native targets refuse it.
		if (op.capability == "messages" || op.capability == "responses") && body != nil {
			body = withoutGeminiSignaturesNative(op.capability, body)
		}
		// A signed previous_response_id names the provider holding the
		// state, so the continuation goes there even on a multi-target alias.
		continuationProvider := ""
		if op.capability == "responses" && s.responsesLifecycleEnabled(r) {
			provider, found, ok := s.continuationTarget(body, k.ID, healthReferenceModel(r, model), s.rawResponseIDsAllowed(r))
			if found && !ok {
				problem(w, 404, "response_not_found", "previous_response_id is unknown for this key or model")
				return
			}
			continuationProvider = provider
		}
		// A signed previous_interaction_id works the same way; the
		// IDs are always signed, so a raw one passes only with one tenant.
		if op.capability == "interactions" {
			provider, found, ok := s.interactionContinuation(body, k.ID, healthReferenceModel(r, model), s.rawResponseIDsAllowed(r))
			if found && !ok {
				problem(w, 404, "interaction_not_found", "previous_interaction_id is unknown for this key or model")
				return
			}
			if found && provider == "" && len(model.Targets) > 1 {
				problem(w, 422, "stateful_route_requires_one_target", "Continuing an interaction by the provider's own ID requires a model alias with one target")
				return
			}
			continuationProvider = provider
			// The alias's default slice and resolution for the blocks that
			// name none: what is valued and sent is the body with them.
			defaulted, applied, untyped := withInteractionFileDefaults(body, fileDefaultsFor(s.current(r), model))
			if untyped > 0 {
				problem(w, 422, "file_type_required", "A document, image or video block declares no mime_type: "+fileTypeRequired)
				return
			}
			body = defaulted
			noteFileDefaults(w, applied)
		}
		// A conversation lives at one provider too. With the
		// flag on only the caller's own gateway IDs are usable: a raw conv_
		// ID could name another tenant's conversation in the shared project.
		if op.capability == "responses" && s.conversationsEnabled(r) && responseFieldPresent(body["conversation"]) {
			provider, ok := s.conversationTarget(body, k, healthReferenceModel(r, model))
			if !ok {
				problem(w, 404, "conversation_not_found", "conversation is unknown for this key or model")
				return
			}
			if continuationProvider != "" && continuationProvider != provider {
				problem(w, 422, "conflicting_state", "previous_response_id and conversation live at different providers")
				return
			}
			continuationProvider = provider
		}
		// Containers hold a team's files and code state at one provider
		//: with the flag on, only the caller owner's containers
		// are usable, named by a tool or reused from an input item, and the
		// call goes to the provider holding them.
		if op.capability == "responses" && s.containersEnabled(r) {
			provider, ok := s.containerTarget(w, r, body, k, healthReferenceModel(r, model))
			if !ok {
				return
			}
			if provider != "" && continuationProvider != "" && continuationProvider != provider {
				problem(w, 422, "conflicting_state", "The containers and the stored state of this request live at different providers")
				return
			}
			if provider != "" {
				continuationProvider = provider
			}
		}
		if !healthTargetsRemain(w, model) {
			return
		}
		if continuationProvider != "" && !healthPinnedAvailable(w, model, continuationProvider) {
			return
		}
		if op.capability == "responses" && continuationProvider == "" && len(model.Targets) > 1 && (responseFieldPresent(body["previous_response_id"]) || responseFieldPresent(body["conversation"])) {
			problem(w, 422, "stateful_route_requires_one_target", "Stateful Responses require a model alias with one target")
			return
		}
		if op.capability == "video" {
			for _, target := range model.Targets {
				for _, provider := range s.current(r).Providers {
					if provider.ID == target.Provider && provider.Protocol == "runway" {
						// The prompt passes the input guardrails before the
						// job exists: what a mask leaves is what the job
						// sends, and what its request hash binds.
						prompt, promptText := body["prompt"], body["promptText"]
						if !s.applyInputGuardrails(w, r, []string{alias}, op.capability, body, nil) {
							return
						}
						if !bytes.Equal(prompt, body["prompt"]) || !bytes.Equal(promptText, body["promptText"]) {
							if payload, err = json.Marshal(body); err != nil {
								problem(w, 400, "invalid_request", "Cannot encode request")
								return
							}
						}
						s.quotaVideoCreatePrepared(w, r, k, payload)
						return
					}
				}
			}
		}
		if !op.multipart && !s.refuseRepeatedMembers(w, r, []string{alias}, payload) {
			return
		}
		if (op.capability == "messages" || op.capability == "responses") && !s.refuseUninspectedOutput(w, r, alias, op.capability, body, isStream(body)) {
			return
		}
		// The stored-stream rule on the body every target would
		// be sent after its request policy, before any guardrail call,
		// reservation or send: a guarded stream is refused when any target
		// would store it, whatever the order the targets are tried in.
		if op.capability == "responses" && !op.multipart && isStream(body) {
			for _, target := range model.Targets {
				attempt, _ := nativeAttemptParameters(s.current(r), target, "responses", body)
				if !s.storedGuardedStreamAllowed(w, r, alias, attempt) {
					return
				}
			}
		}
		// The payload prepareQuota estimates below, taken before the
		// guardrails rewrite the body (precheckQuota reads only what they
		// cannot change).
		precheck := func(margin time.Duration) bool {
			c := s.current(r)
			return s.precheckQuota(w, r, model, dialect, quotaPolicyPayload(c, model, dialect, true, body, guardedQuotaPayload(c, body, payload)), nil, margin)
		}
		if !op.multipart && !s.applyInputGuardrails(w, r, []string{alias}, op.capability, body, precheck) {
			return
		}
		// A multipart image edit or transcription: its prompt, and a
		// transcription's stream, are read from the form.
		if op.multipart && !s.guardMultipartInput(w, r, alias, op.capability, &payload, precheck) {
			return
		}
		// A native Messages or Responses request larger than the alias's
		// windows (context_overflow): after the input guardrails, so
		// a summary reads only what they let through, and before quota and
		// caches.
		if !op.multipart && !s.applyNativeContextOverflow(w, r, k, alias, model, op.capability, body, &payload) {
			return
		}
		if !s.enforceCacheEntitlement(w, r, k, model, op.capability, payload) {
			return
		}
		quotaPayload := payload
		if !op.multipart {
			quotaPayload = guardedQuotaPayload(s.current(r), body, payload)
			quotaPayload = quotaPolicyPayload(s.current(r), model, dialect, true, body, quotaPayload)
		}
		if !s.prepareQuota(w, r, model, dialect, quotaPayload) {
			return
		}
		receiptPayload := quotaPayload
		if op.capability == "image_edits" {
			receiptPayload = edit.summary()
		}
		if !s.beginDurableUsage(w, r, model, dialect, receiptPayload) {
			return
		}
		cacheStarted := spanNow(r)
		cacheSession, cacheHit := s.prepareExactCache(r, model, op.capability, payload)
		if cacheSession != nil && !cacheStarted.IsZero() {
			spanCache(r, cacheStarted, "exact", cacheHit, 0)
		}
		if cacheSession != nil {
			cacheSession.responseHeaders(w)
			if cacheHit {
				s.serveExactCacheHit(w, r, cacheSession)
				return
			}
		}
		if cacheOnly != "" {
			// A cache-only request on a route served natively: admitted
			// like any other, and with nothing to replay it ends here.
			s.refuseCacheOnlyMiss(w, r, alias, cacheOnly, isStream(body))
			return
		}
		streams := op.capability == "messages" || op.capability == "responses" || op.capability == "interactions"
		// wireStream: the provider is asked for a stream. A guarded
		// Interactions stream is asked for whole instead, and delivered as
		// events once checked; the client's request stays a stream for
		// everything decided from it (the budget profile, the deadline).
		wireStream := isStream(body) && !guardedInteractionStream
		r, ctx, cancel, ok := s.attemptContext(w, r, model, streams && isStream(body))
		if !ok {
			return
		}
		defer cancel()
		// The canary split (canary_routing) narrows the candidates
		// to the request's side before anything is planned per target; a
		// continuation keeps every target but the shadow.
		s.noteRequestParams(r, body, false)
		routingStarted := spanNow(r)
		canary := s.canaryFor(r, k, s.current(r), model, continuationProvider != "")
		candidates := model
		model = canary.narrow(model)
		if canary.refuse(w, model) {
			if !routingStarted.IsZero() {
				spanRouting(r, routingStarted, routingStrategyName(s.current(r), model, false, false, op.capability, body), 0, "", canary.sideName())
			}
			return
		}
		// Preflight every translated target before issuing any provider request.
		// A fallback cannot discover an unsupported conversion after a paid call.
		type decisionPlan struct {
			body   map[string]json.RawMessage
			bridge *decisionBridge
			wire   string
		}
		plans := make([]decisionPlan, len(model.Targets))
		if op.capability == "decisions" || op.capability == "systemone" {
			for i, target := range model.Targets {
				protocol, direct := "", false
				for _, p := range s.current(r).Providers {
					if p.ID == target.Provider {
						protocol, direct = p.Protocol, typeSafeDirect(&p)
					}
				}
				wire := decisionWireCapability(op.capability, protocol)
				// Images and box questions exist only on TypeSafe; any other
				// target would drop them or fail after the first call.
				if op.capability == "systemone" && !direct && (hasSystemOneMedia(body) || hasSystemOneBox(body)) {
					problem(w, 422, "unsupported_media", "Images and box questions are served only by TypeSafe targets")
					return
				}
				if wire != op.capability && !s.current(r).Features["decision_translation"] {
					problem(w, 422, "decision_translation_disabled", "Cross-protocol decisions require decision_translation")
					return
				}
				converted, bridge, err := prepareDecisionBridge(body, op.capability, wire)
				if err != nil {
					problem(w, 422, "decision_translation_unsupported", err.Error())
					return
				}
				plans[i] = decisionPlan{body: converted, bridge: bridge, wire: wire}
			}
		}
		// A stateless Responses request falls back and retries like the
		// other routes; one that continues or creates provider state
		// keeps a single send at the provider holding it.
		fallback := op.capability != "responses" || (continuationProvider == "" && responsesReplayable(body))
		if op.capability == "interactions" {
			// A stored or continued interaction is one send at one provider.
			fallback = interactionStateless(body)
		}
		// Native skills run code at the provider: one send at one
		// target, never repeated at the next one.
		if requested, _ := nativeSkillsRequested(body); op.capability == "messages" && requested {
			fallback = false
		}
		// A sampled stateless request is copied to the shadow.
		if !op.multipart {
			canary.dispatchShadow(r, k, op.capability, fallback && continuationProvider == "", candidates, payload)
		}
		// A pinned session or key (routing_affinity) keeps its
		// target while it is still eligible; a continuation keeps its own.
		affinity := s.affinityFor(r, k, s.current(r), model, op.capability, fallback && continuationProvider == "")
		pinnedOrder := affinity.order(model, op.capability)
		order := pinnedOrder
		if order == nil {
			order = s.targetOrder(s.current(r), model, fallback)
		}
		if continuationProvider != "" {
			pinned := order[:0:0]
			for _, i := range order {
				if model.Targets[i].Provider == continuationProvider {
					pinned = append(pinned, i)
				}
			}
			order = pinned
			if len(order) == 0 {
				// Nothing may answer without a provider call: the provider
				// holding the state is not a candidate of this request.
				problem(w, 409, "continuation_target_unavailable", "The provider holding this state is not a target of this request")
				return
			}
		}
		if pinnedOrder == nil {
			order = s.latencyTargetOrder(s.current(r), model, op.capability, body, order)
			order = s.adaptiveTargetOrder(s.current(r), model, op.capability, fallback, order)
		}
		order = canary.reorder(model, order)
		if !routingStarted.IsZero() {
			spanRouting(r, routingStarted, routingStrategyName(s.current(r), model, pinnedOrder != nil, fallback, op.capability, body), len(order), firstTargetProvider(model, order), canary.sideName())
		}
		// A retry repeats a send on the same target before the alias falls
		// back to the next one.
		eligible := retryRequestEligible(body)
		switch op.capability {
		case "messages":
			eligible = messagesRetryEligible(body)
		case "responses":
			eligible = fallback
		}
		attempts := retryAttempts(s.current(r), model, op.capability, eligible)
		var retryBackoff time.Duration
		skipped := -1
		// Native Messages and Responses skip a target whose declared context
		// window is clearly too small, before any call.
		var window *contextWindow
		if op.capability == "messages" || op.capability == "responses" {
			window = s.contextWindowFor(r, model, body)
		}
		for _, slot := range attemptPlan(order, attempts) {
			if slot.pos == skipped {
				continue
			}
			i, targetIndex := slot.pos, slot.target
			nextTarget := fallback && i+1 < len(order)
			retryLeft := slot.try+1 < attempts
			if slot.try > 0 {
				if err := waitRetry(ctx, retryBackoff); err != nil {
					s.fail(w, r, 504, "request_timeout", "Request ended before retry admission", err)
					return
				}
			}
			target := model.Targets[targetIndex]
			var provider *config.Provider
			for j := range s.current(r).Providers {
				if s.current(r).Providers[j].ID == target.Provider {
					provider = &s.current(r).Providers[j]
					break
				}
			}
			if provider == nil {
				s.fail(w, r, 500, "invalid_configuration", "Missing provider", fmt.Errorf("target provider %q is not configured", target.Provider))
				return
			}
			capturedProvider, credentialErr := primaryCredentialProvider(provider)
			if credentialErr != nil {
				if nextTarget && ctx.Err() == nil {
					skipped = i
					continue
				}
				s.upstreamFailed(w, r, ctx, target.Provider, credentialErr)
				return
			}
			provider = capturedProvider
			if s.contextWindowExceeds(ctx, r, window, target, alias, op.capability) {
				if ctx.Err() != nil {
					s.upstreamFailed(w, r, ctx, target.Provider, ctx.Err())
					return
				}
				if nextTarget {
					skipped = i
					continue
				}
				// The native routes have no semantic fallback: the client
				// gets the provider-shaped refusal, without the paid call.
				s.refuseContextWindow(w, r, k, model, body, window, op.capability)
				return
			}
			wireCapability := op.capability
			requestBody := body
			policyDialect := dialect
			// A native /v1/responses request to an openai target is the
			// Responses API, whatever its api says.
			nativeWire := wirePlan{openai: op.capability == "responses" && provider.Protocol == "openai", responses: true}
			if plans[targetIndex].wire != "" {
				wireCapability, requestBody = plans[targetIndex].wire, plans[targetIndex].body
				policyDialect = wireCapability
			}
			// Native Messages and Responses carry the target's request
			// parameter policy in their own field names.
			var parameters parameterReport
			if !op.multipart {
				requestBody, parameters = nativeAttemptParameters(s.current(r), target, policyDialect, requestBody)
				if parameters.err != nil {
					problem(w, 422, "invalid_request", parameters.err.Error())
					return
				}
				// The request ceilings again after the target's policy.
				if wireCapability == "messages" || wireCapability == "responses" {
					requestBody = attemptNativeCeiling(s.current(r), s.attemptCeiling(r), target, policyDialect, requestBody)
				}
				// The models tools name, as this target's provider calls them.
				if requestBody, err = toolPlan.forTarget(target.Provider, requestBody); err != nil {
					problem(w, 422, "tool_model_unavailable", err.Error())
					return
				}
				setDroppedHeader(w, parameters, nil)
				// A target declared thinking_mode: adaptive names a Claude
				// model that refuses a thinking token budget. A
				// native Messages request is never rewritten, so the
				// budget shape is refused here, before the send: the
				// provider would answer 400 after it, and under a budget
				// that call's reservation would stay held (pi).
				if wireCapability == "messages" && target.AdaptiveThinking() && messagesThinkingBudget(requestBody) {
					problem(w, 422, "unsupported_on_provider", "thinking.type \"enabled\" (a thinking token budget) is not accepted by this target (thinking_mode: adaptive); send thinking.type \"adaptive\" and output_config.effort")
					return
				}
			}
			// The stored-stream rule, checked for every target
			// before dispatch, holds again for the body this attempt sends.
			if op.capability == "responses" && wireCapability == "responses" && !op.multipart && !s.storedGuardedStreamAllowed(w, r, alias, requestBody) {
				return
			}
			path := target.Paths[wireCapability]
			if op.compact && path != "" {
				// A target's own Responses path gains the compaction
				// suffix; one that does not end in /responses names
				// no compaction route.
				if path = compactPath(path); path == "" {
					problem(w, 422, "capability_unsupported", "Target "+target.Provider+" declares a Responses path without a compaction route")
					return
				}
			}
			if wireCapability == "systemone" && provider.Protocol == "cloudflare_ai" {
				path = "/ai/run/@cf/cloudflare/" + target.Model
			}
			if wireCapability == "systemone" && path == "" {
				path = systemOneProviderPath(provider)
			}
			if path == "" {
				path = op.path
				if wireCapability != op.capability {
					path = "/" + wireCapability
				}
			}
			if path == "" {
				s.fail(w, r, 500, "invalid_configuration", "Missing upstream path", errors.New("selected operation has no upstream path"))
				return
			}
			var upstreamPayload []byte
			var contentType string
			if op.multipart {
				upstreamPayload, contentType, err = rewriteMultipart(payload, r.Header.Get("Content-Type"), target.Model)
			} else {
				requestBody["model"], _ = json.Marshal(target.Model)
				if agentCall {
					// The provider takes an agent or a model, never both.
					requestBody = maps.Clone(requestBody)
					requestBody["agent"] = requestBody["model"]
					delete(requestBody, "model")
				}
				if guardedInteractionStream {
					requestBody = maps.Clone(requestBody)
					requestBody["stream"] = json.RawMessage("false")
				}
				upstreamPayload, err = json.Marshal(requestBody)
				contentType = "application/json"
			}
			if err != nil {
				problem(w, 400, "invalid_request", "Cannot encode request")
				return
			}
			if networkErr := s.providerNetworkCheck(ctx, provider); networkErr != nil {
				if nextTarget && ctx.Err() == nil {
					skipped = i
					continue
				}
				// gateway:problem-policy provider-local transport admission is known not sent
				writeUpstreamProblem(w, ctx, networkErr)
				return
			}
			parent := telemetry.FromContext(ctx)
			attempt := parent.Child()
			started := time.Now()
			if !s.admitTargetPrice(r, alias, target, op.capability) {
				if nextTarget {
					skipped = i
					continue
				}
				modelPriceRequired(w, alias)
				return
			}
			releaseDestination, admissionErr := s.acquireDestination(ctx, s.current(r), target, provider)
			if admissionErr != nil {
				if nextTarget && ctx.Err() == nil {
					skipped = i
					continue
				}
				// gateway:problem-policy destination admission capacity intentionally refuses this attempt
				problem(w, 503, "destination_overloaded", "Destination admission unavailable; retry later")
				return
			}
			completeAttempt, circuitErr := s.beforeAttemptAdmission(ctx, s.current(r), target, provider, path)
			if circuitErr != nil {
				releaseDestination()
				s.recordSkippedAttempt(ctx, r, target.Provider, alias, op.capability, circuitSkipReason(circuitErr), "")
				if nextTarget && ctx.Err() == nil {
					skipped = i
					continue
				}
				// gateway:problem-policy circuit policy intentionally refuses an upstream attempt
				s.attemptAdmissionFailed(w, r, circuitErr)
				return
			}
			if op.capability == "image_edits" {
				// Priced like a generation of the model, from its scalar options.
				s.captureValuation(ctx, provider.ID, target.Model, "images", edit.summary())
			} else {
				s.captureValuation(ctx, provider.ID, target.Model, op.capability, upstreamPayload)
			}
			noteParameters(r, parameters)
			noteWireAPI(r, nativeWire.api())
			if u := usageFor(r); u != nil && op.capability == "audio_speech" {
				u.mediaUnits = speechCharacters(requestBody)
			}
			observeLatency := s.startLatencyAttempt(ctx, s.current(r), model, op.capability, body, targetIndex)
			observeAdaptive := s.startAdaptiveAttempt(ctx, s.current(r), model, op.capability, targetIndex)
			var upstream *http.Response
			// adapted marks an answer an adapter rebuilt: its body
			// names the alias, not what the provider reported.
			adapted := true
			deepgramFormat, deepgramLanguage, stabilityImage, replicateImage, falImage, bflImage := "", "", false, false, false, false
			// The speech adapters (speech_adapters.go).
			speechProvider, speechFlag := "", ""
			if wireCapability == "audio_speech" {
				speechProvider, speechFlag = speechAdapter(provider)
			}
			geminiSpeechFormat, geminiSpeech := "", &geminiSpeechUsage{}
			if provider.Protocol == "bedrock" && wireCapability == "embeddings" {
				// InvokeModel per model family instead of /embeddings; the
				// translated answer joins the pipeline unchanged.
				plan, planErr := planBedrockEmbeddings(requestBody, target.Model)
				if planErr != nil {
					releaseDestination()
					completeAttempt(0, errAttemptNotSent)
					usageFor(r).retractSend()
					problem(w, 422, "unsupported_on_provider", planErr.Error())
					return
				}
				spanCtx := telemetry.ContextWithSpan(ctx, attempt)
				upstream, err = plan.run(spanCtx, func(ctx context.Context, path string, payload []byte) (*http.Response, error) {
					return s.forward(ctx, provider, path, "application/json", payload)
				}, clientModel(r, alias), s.adapterMeter(r, target.Model))
			} else if provider.Protocol == "watsonx" && wireCapability == "embeddings" {
				// The text embeddings API; vectors return in OpenAI form.
				project := ""
				if provider.Auth != nil {
					project = provider.Auth.Project
				}
				plan, planErr := planWatsonxEmbeddings(requestBody, target.Model, project)
				if planErr != nil {
					releaseDestination()
					completeAttempt(0, errAttemptNotSent)
					usageFor(r).retractSend()
					problem(w, 422, "unsupported_on_provider", planErr.Error())
					return
				}
				upstream, err = plan.run(telemetry.ContextWithSpan(ctx, attempt), func(ctx context.Context, path string, payload []byte) (*http.Response, error) {
					return s.forward(ctx, provider, path, "application/json", payload)
				}, clientModel(r, alias), s.adapterMeter(r, target.Model))
			} else if provider.Protocol == "cohere" && wireCapability == "embeddings" {
				// Native /embed; the vectors come back in OpenAI form.
				plan, planErr := planCohereEmbeddings(requestBody, target.Model)
				if planErr != nil {
					releaseDestination()
					completeAttempt(0, errAttemptNotSent)
					usageFor(r).retractSend()
					problem(w, 422, "unsupported_on_provider", planErr.Error())
					return
				}
				upstream, err = plan.run(telemetry.ContextWithSpan(ctx, attempt), func(ctx context.Context, path string, payload []byte) (*http.Response, error) {
					return s.forward(ctx, provider, path, "application/json", payload)
				}, clientModel(r, alias), s.adapterMeter(r, target.Model))
			} else if provider.Protocol == "fal" && wireCapability == "images" {
				// Fal's synchronous fal.run endpoint.
				plan, planErr := planFalImage(requestBody, target.Model)
				if planErr != nil {
					releaseDestination()
					completeAttempt(0, errAttemptNotSent)
					usageFor(r).retractSend()
					problem(w, 422, "unsupported_on_provider", planErr.Error())
					return
				}
				falImage = true
				upstream, err = s.forward(telemetry.ContextWithSpan(ctx, attempt), provider, plan.path, "application/json", plan.payload)
			} else if provider.Protocol == "bfl" && wireCapability == "images" {
				// Black Forest Labs: submit, then poll the task.
				plan, planErr := planBFLImage(requestBody, target.Model)
				if planErr != nil {
					releaseDestination()
					completeAttempt(0, errAttemptNotSent)
					usageFor(r).retractSend()
					problem(w, 422, "unsupported_on_provider", planErr.Error())
					return
				}
				bflImage = true
				upstream, err = s.forward(telemetry.ContextWithSpan(ctx, attempt), provider, plan.path, "application/json", plan.payload)
			} else if provider.Protocol == "replicate" && wireCapability == "images" {
				// Replicate predictions with Prefer: wait.
				plan, planErr := planReplicateImage(requestBody, target.Model)
				if planErr != nil {
					releaseDestination()
					completeAttempt(0, errAttemptNotSent)
					usageFor(r).retractSend()
					problem(w, 422, "unsupported_on_provider", planErr.Error())
					return
				}
				replicateImage = true
				upstream, err = s.forward(telemetry.ContextWithSpan(ctx, attempt), provider, plan.path, "application/json", plan.payload)
			} else if provider.Protocol == "stability" && wireCapability == "images" {
				// Stability stable-image/generate; the PNG comes back as b64_json.
				plan, planErr := planStabilityImage(requestBody, target.Model)
				if planErr != nil {
					releaseDestination()
					completeAttempt(0, errAttemptNotSent)
					usageFor(r).retractSend()
					problem(w, 422, "unsupported_on_provider", planErr.Error())
					return
				}
				stabilityImage = true
				upstream, err = s.forward(telemetry.ContextWithSpan(ctx, attempt), provider, plan.path, plan.contentType, plan.payload)
			} else if arkConnection(provider) && op.capability == "image_edits" {
				// Ark edits an image through /images/generations; the
				// answer is already in the Images API's shape.
				arkPayload, planErr := planArkImageEdit(requestBody, payload, r.Header.Get("Content-Type"), target.Model)
				if planErr != nil {
					releaseDestination()
					completeAttempt(0, errAttemptNotSent)
					usageFor(r).retractSend()
					problem(w, 422, "unsupported_on_provider", planErr.Error())
					return
				}
				adapted = false
				upstream, err = s.forward(telemetry.ContextWithSpan(ctx, attempt), provider, arkImagesPath, "application/json", arkPayload)
			} else if provider.Protocol == "deepgram" && wireCapability == "audio_transcriptions" {
				// Deepgram /v1/listen with the raw audio.
				plan, planErr := planDeepgramTranscription(payload, r.Header.Get("Content-Type"), target.Model)
				if planErr != nil {
					releaseDestination()
					completeAttempt(0, errAttemptNotSent)
					usageFor(r).retractSend()
					problem(w, 422, "unsupported_on_provider", planErr.Error())
					return
				}
				deepgramFormat, deepgramLanguage = plan.format, plan.language
				upstream, err = s.forward(telemetry.ContextWithSpan(ctx, attempt), provider, plan.path, plan.contentType, plan.audio)
			} else if speechProvider != "" {
				// Amazon Polly, Azure AI Speech and Gemini text to speech,
				// each behind its own flag.
				if !s.current(r).Features[speechFlag] {
					releaseDestination()
					completeAttempt(0, errAttemptNotSent)
					usageFor(r).retractSend()
					problem(w, http.StatusNotFound, "feature_disabled", "This speech provider is disabled ("+speechFlag+")")
					return
				}
				plan, planErr := planSpeech(speechProvider, requestBody, target.Model)
				if planErr != nil {
					releaseDestination()
					completeAttempt(0, errAttemptNotSent)
					usageFor(r).retractSend()
					problem(w, 422, "unsupported_on_provider", planErr.Error())
					return
				}
				geminiSpeechFormat = plan.gemini
				if u := usageFor(r); u != nil && plan.gemini != "" {
					// Gemini bills a clip by the tokens its end reports,
					// not by the characters of the request.
					u.mediaUnits = nil
				}
				upstream, err = s.forward(withUpstreamHeaders(telemetry.ContextWithSpan(ctx, attempt), plan.headers), provider, plan.path, plan.contentType, plan.payload)
			} else if provider.Protocol == "elevenlabs" && wireCapability == "audio_speech" {
				// ElevenLabs text to speech: the audio passes through.
				plan, planErr := planElevenLabsSpeech(requestBody, target.Model)
				if planErr != nil {
					releaseDestination()
					completeAttempt(0, errAttemptNotSent)
					usageFor(r).retractSend()
					problem(w, 422, "unsupported_on_provider", planErr.Error())
					return
				}
				upstream, err = s.forward(telemetry.ContextWithSpan(ctx, attempt), provider, plan.path, "application/json", plan.payload)
			} else if provider.VertexGemini() && wireCapability == "embeddings" {
				// :predict on the publisher model; validation admits embeddings
				// on the gemini protocol only for Vertex AI.
				plan, planErr := planVertexEmbeddings(requestBody, target.Model)
				if planErr != nil {
					releaseDestination()
					completeAttempt(0, errAttemptNotSent)
					usageFor(r).retractSend()
					problem(w, 422, "unsupported_on_provider", planErr.Error())
					return
				}
				upstream, err = plan.run(telemetry.ContextWithSpan(ctx, attempt), func(ctx context.Context, path string, payload []byte) (*http.Response, error) {
					return s.forward(ctx, provider, path, "application/json", payload)
				}, clientModel(r, alias), s.adapterMeter(r, target.Model))
			} else {
				adapted = false
				upstream, err = s.forward(telemetry.ContextWithSpan(ctx, attempt), provider, path, contentType, subscriptionBody(ctx, provider, payload, upstreamPayload))
			}
			if providerNotSent(err) {
				usageFor(r).retractSend()
				releaseDestination()
				completeAttempt(0, err)
				if nextTarget && ctx.Err() == nil {
					skipped = i
					continue
				}
				// gateway:problem-policy provider-local admission refuses without a send
				writeUpstreamProblem(w, ctx, err)
				return
			}
			observeLatency(upstream, err)
			observeAdaptive(upstream, err)
			// A paid image the provider accepted (an async job with a task
			// id, or a synchronous answer that already rendered it) is billed
			// whatever happens next. A later poll or normalization error must
			// not send the same request to another target: that buys the
			// image twice for one answer.
			paidJobAccepted := (falImage || bflImage || replicateImage || stabilityImage) && err == nil && upstream != nil && upstream.StatusCode < 400
			responseInvalid := false
			if err == nil && upstream != nil && wireCapability == "systemone" && provider.Protocol == "cloudflare_ai" && upstream.StatusCode < 400 {
				upstream, err = normalizeCloudflareSystemOne(upstream)
				responseInvalid = err != nil
			}
			if err == nil && upstream != nil && falImage && upstream.StatusCode < 400 {
				upstream, err = normalizeFal(upstream)
				responseInvalid = err != nil
			}
			if err == nil && upstream != nil && bflImage && upstream.StatusCode < 400 {
				upstream, err = s.pollBFL(telemetry.ContextWithSpan(ctx, attempt), provider, upstream)
				responseInvalid = err != nil && ctx.Err() == nil
			}
			if err == nil && upstream != nil && replicateImage && upstream.StatusCode < 400 {
				upstream, err = normalizeReplicate(upstream)
				responseInvalid = err != nil
			}
			if err == nil && upstream != nil && stabilityImage && upstream.StatusCode < 400 {
				upstream, err = normalizeStability(upstream)
				responseInvalid = err != nil
			}
			if err == nil && upstream != nil && deepgramFormat != "" && upstream.StatusCode < 400 {
				upstream, err = normalizeDeepgram(upstream, deepgramFormat, deepgramLanguage)
				responseInvalid = err != nil
			}
			if err == nil && upstream != nil && geminiSpeechFormat != "" && upstream.StatusCode < 300 {
				// Reads up to the first audio: a refusal or a failure before
				// it is an error answer, with the status that says whose.
				upstream = geminiSpeechResponse(upstream, geminiSpeechFormat, geminiSpeech)
			}
			if err == nil && upstream != nil && plans[targetIndex].bridge != nil && upstream.StatusCode < 400 {
				upstream, err = plans[targetIndex].bridge.normalizeResponse(upstream)
				responseInvalid = err != nil
			}
			// With a retry policy, a stream is held until its first byte, so
			// a provider that fails before its first event can be retried:
			// the client has seen nothing yet.
			if err == nil && upstream != nil && attempts > 1 && (retryLeft || nextTarget) && streams && wireStream && upstream.StatusCode < 300 {
				if err = awaitFirstByte(upstream); err != nil {
					upstream = nil
				}
			}
			// The pin follows an answer that survived normalization and, with
			// a retry policy, its first byte (routing_affinity).
			if !responseInvalid {
				affinity.record(model, targetIndex, upstream, err)
				canary.record(model, targetIndex, upstream, err, started)
			}
			// The destination slot is held until the final answer is closed,
			// not the submit answer: the BFL poll closes that one at once and
			// then keeps working against the provider for up to two minutes.
			if err != nil || upstream == nil {
				releaseDestination()
			} else {
				holdDestinationResponse(upstream, releaseDestination)
			}
			status, result := upstreamErrorStatus(ctx, err), upstreamResult(ctx)
			if responseInvalid {
				result = "invalid_response"
			}
			if upstream != nil {
				status, result = upstream.StatusCode, "response"
			}
			completeAttempt(status, attemptOutcome(status, err, upstream != nil))
			s.metrics.Attempt(target.Provider, alias, result, time.Since(started))
			s.metrics.ProviderError(target.Provider, alias, providerErrorClass(result, status))
			s.noteFirstChoice(r, s.current(r), model, targetIndex)
			s.armProviderCut(r, completeAttempt, status, err == nil && upstream != nil, target.Provider, alias)
			if u := usageFor(r); u != nil {
				u.attempts++
				u.answerTranslated = adapted
				u.noteAttemptOutcome(status, err, responseInvalid)
			}
			genai := attemptGenAI(r, provider, target.Provider, target.Model, alias, op.capability, status, err)
			s.tracer.Record(telemetry.Span{Context: attempt, Name: attemptSpanName("POST provider."+op.capability, genai), Kind: 3, Started: started, Ended: time.Now(), StatusCode: status, RequestID: parent.RequestID, WireAPI: nativeWire.api(), GenAI: genai})
			spanAttempt(ctx, attempt, started, status, err, target.Provider, target.Model, alias, nativeWire.api(), op.capability, http.MethodPost, true, !parameters.empty())
			ida := identityAttrs(logIdentity(r))
			s.log.LogAttrs(r.Context(), slog.LevelInfo, "upstream_attempt", retryAttemptAttrs(logAttemptAttrs(nativeWire.attrs([]slog.Attr{slog.String("request_id", parent.RequestID), slog.String("correlation_id", parent.RequestID), slog.String("trace_id", parent.TraceID), slog.String("span_id", attempt.SpanID), slog.String("parent_span_id", parent.SpanID), slog.String("provider", target.Provider), slog.String("model", alias), slog.String("capability", op.capability), slog.Int("status", status), slog.String("result", result), slog.Int64("duration_ms", time.Since(started).Milliseconds()), ida[0], ida[1], ida[2], ida[3]}), parameters), attempts, slot.try)...)
			if err != nil {
				s.logAttemptFailure(telemetry.ContextWithSpan(ctx, attempt), target.Provider, alias, err)
				// An answer that arrived but could not be read was served;
				// only a failure before any answer is sent again.
				if !paidJobAccepted && !responseInvalid && retryLeft && retryableFailure(err) {
					var again bool
					if retryBackoff, again = retryWait(ctx, "", slot.try, *model.Retry); again {
						continue
					}
				}
				if !paidJobAccepted && nextTarget && ctx.Err() == nil {
					skipped = i
					continue
				}
				// gateway:problem-logged logAttemptFailure already owns this final upstream attempt cause
				writeUpstreamProblem(w, ctx, err)
				return
			}
			if retryLeft && retryStatus(status) && !strings.HasPrefix(strings.ToLower(upstream.Header.Get("Content-Type")), "text/event-stream") {
				var again bool
				if retryBackoff, again = retryWait(ctx, upstream.Header.Get("Retry-After"), slot.try, *model.Retry); again {
					upstream.Body.Close()
					continue
				}
			}
			if nextTarget && (status == 429 || status >= 500) {
				upstream.Body.Close()
				skipped = i
				continue
			}
			if u := usageFor(r); op.capability == "responses" && (u == nil || u.subscription == "") {
				// On a person's own plan the IDs in the answer are that
				// person's and reach the official client as the provider
				// sent them.
				s.wrapResponseBody(upstream, s.stateRewrite(r, target.Provider, k))
			}
			if op.capability == "interactions" {
				// An answer the rewrite withheld is a failed provider
				// answer for the client and for every record of the call.
				if s.wrapInteractionBody(upstream, target.Provider, k.ID); upstream.StatusCode != status {
					status = upstream.StatusCode
					if u := usageFor(r); u != nil {
						u.noteAttemptOutcome(status, nil, true)
					}
				}
			}
			cacheSession.wrapResponse(upstream)
			s.observeDurableResponse(r, upstream, op.capability, streams && wireStream && status < 400)
			defer upstream.Body.Close()
			w.Header().Set("Content-Type", upstream.Header.Get("Content-Type"))
			w.Header().Set("X-Gateway-Provider", target.Provider)
			s.addResponseDetails(w, r, upstream, target)
			if value := upstream.Header.Get("Retry-After"); value != "" && (status == 429 || status == 503) {
				w.Header().Set("Retry-After", value)
			}
			if u := usageFor(r); u != nil {
				u.provider = target.Provider
			}
			var monitors []config.Guardrail
			// A transcript in text, srt or vtt is read as one text.
			answerCapability := op.capability
			if op.capability == "audio_transcriptions" && !strings.Contains(strings.ToLower(upstream.Header.Get("Content-Type")), "json") {
				answerCapability = "audio_transcriptions_text"
			}
			if (op.capability == "messages" || op.capability == "responses" || op.capability == "interactions" || op.capability == "audio_transcriptions" || op.capability == "ocr") && !wireStream && status < 300 {
				output := s.answerGuardrails(r, alias)
				if guardedInteractionStream {
					// Checked whole, then delivered as the events of the
					// stream the client asked for. A sampled monitor may
					// have drawn itself out since the request was sent
					// unstreamed: the answer is a stream either way.
					held := newHeldAnswer()
					if len(output) > 0 {
						s.writeGuardedAnswer(held, r, upstream, output, op.capability, jsonFalse(requestBody["store"]))
					} else {
						capture := newUsageCapture(usageFor(r))
						_, _ = io.Copy(io.MultiWriter(held, capture), io.LimitReader(upstream.Body, guardedAnswerLimit))
						capture.parse(usageFor(r))
					}
					held.deliverInteractionStream(w)
					return
				}
				if enforcingGuardrails(output) {
					// A compaction is stateless: nothing of it is stored
					// at the provider.
					s.writeGuardedAnswer(w, r, upstream, output, answerCapability, op.compact || jsonFalse(requestBody["store"]))
					return
				}
				monitors = output
			}
			if op.capability == "audio_speech" && status < 300 {
				// A clip is relayed as it arrives, or whole.
				u := usageFor(r)
				if billed := pollyCharacters(upstream.Header); u != nil && billed != nil && speechProvider == "polly" {
					u.mediaUnits = billed
				}
				abort, relayErr := s.relaySpeech(w, r, upstream, model, target.Provider)
				if u != nil && geminiSpeechFormat != "" {
					u.noteGeminiSpeech(geminiSpeech, relayErr == nil)
				}
				cacheSession.complete(relayErr)
				if abort {
					// Part of the clip is out: the client must not read
					// its end as the clip's.
					panic(http.ErrAbortHandler)
				}
				return
			}
			// An error body goes to the client like an answer.
			s.guardErrorBody(w, r, upstream, alias, op.capability)
			// gateway:problem-logged forwardMethod provider_response_failed owns upstream HTTP failure metadata
			w.WriteHeader(status)
			if op.capability == "interactions" && wireStream && status < 400 {
				// Refused above on a guarded alias: there is no guard to run.
				s.copyInferenceStream(w, r, upstream.Body, op.capability)
			} else if (op.capability == "messages" || op.capability == "responses") && wireStream && status < 400 {
				s.copyInferenceStreamGuarded(w, r, upstream.Body, op.capability, nil, s.newStreamGuard(r, alias, op.capability))
			} else {
				capture := newUsageCapture(usageFor(r))
				// The provider's read error is kept apart from a client
				// write error, so a body the provider cut is recorded as
				// one instead of a plain success.
				fault := &readFault{Reader: upstream.Body}
				var source io.Reader = io.TeeReader(fault, capture)
				var tap answerTap
				if len(monitors) > 0 {
					source = io.TeeReader(source, &tap)
				}
				// A GPT Image answer's usage follows its images: read the
				// whole answer for it, keeping no image byte.
				// A GPT Image budget settles from the same reading.
				var imageUsage *imageUsageScanner
				u := usageFor(r)
				valueImage := u != nil && status < 300 && imageOperation(op.capability) && u.valuation != nil && u.valuation.reason == "" && u.valuation.rate != nil && u.valuation.rate.Unit == store.ImageTokenUnit
				budgetImage := u != nil && imageOperation(op.capability) && u.quota != nil && u.quota.imageTokens
				if valueImage || budgetImage && status < 300 {
					imageUsage = &imageUsageScanner{}
					source = io.TeeReader(source, imageUsage)
				}
				copied, copyErr := relayCopy(w, source)
				if fault.err != nil {
					s.logStreamCopy(r, target.Provider, streamCopy{bytes: copied, readErr: fault.err})
				}
				capture.parse(u)
				if (op.capability == "responses" || op.capability == "interactions") && copyErr == nil {
					s.trackBackgroundResponse(r, status, capture.body, target.Provider)
				}
				if valueImage {
					u.valuation.observeImageTokens(imageUsage, copyErr)
				}
				if budgetImage {
					if imageUsage != nil {
						u.quota.observeImageTokens(imageUsage, copyErr)
					} else {
						// An error answer proves no image measurement.
						u.quota.responseValid = false
					}
				}
				if len(monitors) > 0 {
					s.monitorAnswer(r, monitors, answerCapability, tap.buf, copyErr == nil && !tap.overflow)
				}
				if u := usageFor(r); u != nil && status < 300 && (imageOperation(op.capability) || op.capability == "audio_transcriptions") {
					u.mediaUnits = capture.mediaUnits(imagePricingCapability(op.capability))
				}
				cacheSession.complete(copyErr)
			}
			return
		}
	}
}

// compactionInputItems is the size of the window a compaction is sent:
// its input items, 1 for a string input, 0 for none.
func compactionInputItems(raw json.RawMessage) int {
	var items []json.RawMessage
	if json.Unmarshal(raw, &items) == nil {
		return len(items)
	}
	if responseFieldPresent(raw) {
		return 1
	}
	return 0
}

// compactPath is a target's Responses path with the compaction suffix
// before its query, or "" when the path does not end in /responses.
func compactPath(path string) string {
	route, query, hasQuery := strings.Cut(path, "?")
	if !strings.HasSuffix(route, "/responses") {
		return ""
	}
	if hasQuery {
		return route + "/compact?" + query
	}
	return route + "/compact"
}

func responseFieldPresent(raw json.RawMessage) bool {
	return len(raw) > 0 && strings.TrimSpace(string(raw)) != "null"
}

// validOpenAIResponse accepts background mode only when the lifecycle
// routes exist to fetch and cancel the result.
func validOpenAIResponse(body map[string]json.RawMessage, backgroundAllowed bool) bool {
	if raw, ok := body["stream"]; ok && strings.TrimSpace(string(raw)) != "null" {
		var stream bool
		if json.Unmarshal(raw, &stream) != nil {
			return false
		}
	}
	if raw, ok := body["background"]; ok && strings.TrimSpace(string(raw)) != "null" {
		var requested bool
		if json.Unmarshal(raw, &requested) != nil || (requested && !backgroundAllowed) {
			return false
		}
	}
	return true
}

func validAnthropicMessages(body map[string]json.RawMessage) bool {
	var maxTokens int64
	if len(body["max_tokens"]) == 0 || string(body["max_tokens"]) == "null" || json.Unmarshal(body["max_tokens"], &maxTokens) != nil || maxTokens < 0 {
		return false
	}
	var messages []json.RawMessage
	if json.Unmarshal(body["messages"], &messages) != nil || len(messages) == 0 {
		return false
	}
	if raw, ok := body["stream"]; ok {
		var stream bool
		if json.Unmarshal(raw, &stream) != nil {
			return false
		}
	}
	return true
}

func isStream(body map[string]json.RawMessage) bool {
	var stream bool
	_ = json.Unmarshal(body["stream"], &stream)
	return stream
}

func validDecision(body map[string]json.RawMessage) bool {
	var input any
	if err := json.Unmarshal(body["input"], &input); err != nil || input == nil {
		return false
	}
	switch v := input.(type) {
	case string:
		if v == "" {
			return false
		}
	case map[string]any:
		if len(v) == 0 {
			return false
		}
	case []any:
		if len(v) == 0 {
			return false
		}
	default:
		return false
	}
	var questions []map[string]json.RawMessage
	if err := json.Unmarshal(body["questions"], &questions); err != nil || len(questions) == 0 || len(questions) > 400 {
		return false
	}
	for _, q := range questions {
		var typ, instructions string
		if json.Unmarshal(q["type"], &typ) != nil {
			return false
		}
		if json.Unmarshal(q["instructions"], &instructions) != nil {
			var parts []map[string]json.RawMessage
			if json.Unmarshal(q["instructions"], &parts) != nil || len(parts) == 0 {
				return false
			}
		} else if strings.TrimSpace(instructions) == "" {
			return false
		}
		switch typ {
		case "predicate":
		case "choice":
			var choices []map[string]json.RawMessage
			if json.Unmarshal(q["choices"], &choices) != nil || len(choices) < 2 || len(choices) > 255 {
				return false
			}
			seen := map[string]bool{}
			for _, choice := range choices {
				var value any
				if json.Unmarshal(choice["value"], &value) != nil {
					return false
				}
				switch value.(type) {
				case string, bool:
				default:
					return false
				}
				canonical, _ := json.Marshal(value)
				key := string(canonical)
				if seen[key] {
					return false
				}
				seen[key] = true
			}
		case "score":
			var levels []map[string]json.RawMessage
			if json.Unmarshal(q["levels"], &levels) != nil || len(levels) < 2 || len(levels) > 10 {
				return false
			}
			for _, level := range levels {
				var label string
				if json.Unmarshal(level["label"], &label) != nil || label == "" {
					return false
				}
			}
		default:
			return false
		}
	}
	return true
}

func rewriteMultipart(payload []byte, contentType, model string) ([]byte, string, error) {
	_, params, err := mime.ParseMediaType(contentType)
	if err != nil {
		return nil, "", err
	}
	reader := multipart.NewReader(bytes.NewReader(payload), params["boundary"])
	var out bytes.Buffer
	writer := multipart.NewWriter(&out)
	foundModel := false
	for {
		part, err := reader.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, "", err
		}
		copyPart, err := writer.CreatePart(part.Header)
		if err != nil {
			return nil, "", err
		}
		if part.FormName() == "model" {
			foundModel = true
			if _, err = io.Copy(copyPart, strings.NewReader(model)); err != nil {
				return nil, "", err
			}
			_, err = io.Copy(io.Discard, part)
		} else {
			_, err = io.Copy(copyPart, part)
		}
		if err != nil {
			return nil, "", err
		}
	}
	if !foundModel {
		return nil, "", io.ErrUnexpectedEOF
	}
	if err := writer.Close(); err != nil {
		return nil, "", err
	}
	return out.Bytes(), writer.FormDataContentType(), nil
}

// validOCRDocument accepts the Mistral OCR document shape. The provider, not
// the gateway, fetches an https URL; a data URL carries the file inline.
func validOCRDocument(raw json.RawMessage) bool {
	var d struct {
		Type        string `json:"type"`
		DocumentURL string `json:"document_url"`
		ImageURL    string `json:"image_url"`
	}
	if json.Unmarshal(raw, &d) != nil {
		return false
	}
	url := map[string]string{"document_url": d.DocumentURL, "image_url": d.ImageURL}[d.Type]
	return strings.HasPrefix(url, "https://") || strings.HasPrefix(url, "data:")
}
