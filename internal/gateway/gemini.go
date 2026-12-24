package gateway

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/telemetry"
)

// geminiContent preserves the Gemini request and response contract. The public
// path contains a gateway alias; only the upstream path uses the provider model.
func (s *Server) geminiContent(w http.ResponseWriter, r *http.Request) {
	if !s.current(r).Features["gemini_generate_content"] {
		problem(w, 404, "feature_disabled", "Gemini GenerateContent is disabled")
		return
	}
	r = withDialectKey(r, "X-Goog-Api-Key")
	k := s.callerForInference(w, r, "route:generate_content")
	if k == nil {
		return
	}
	path := strings.TrimPrefix(r.URL.Path, "/v1beta/models/")
	alias, action, found := strings.Cut(path, ":")
	stream := action == "streamGenerateContent"
	if !found || alias == "" || strings.Contains(alias, "/") || (action != "generateContent" && !stream) {
		problem(w, 404, "route_not_found", "Unknown Gemini operation")
		return
	}
	// The SDKs add parameters of their own; only the ones that change the
	// answer's framing matter, and a key never travels in the URL (F-007).
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || query.Has("key") {
		problem(w, 400, "invalid_request", "Send the gateway key in the x-goog-api-key or Authorization header, not in the URL")
		return
	}
	if alt := query.Get("alt"); (stream && alt != "sse") || (!stream && alt != "" && alt != "json") {
		problem(w, 400, "invalid_request", "streamGenerateContent needs ?alt=sse (the JSON-array stream is not served); generateContent answers JSON")
		return
	}
	if !allowed(k, alias) {
		modelForbidden(w, r, k, alias)
		return
	}
	// Inference admission below bounds concurrency and buffered bodies, as
	// on the other inference routes; the 4-slot limit of administrative
	// heavy work capped this route at four requests per process (F-005).
	if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		problem(w, 415, "unsupported_media_type", "application/json required")
		return
	}
	// The alias is in the path, so its own body limit applies from the
	// first byte; an unknown alias gets the route limit and its 404
	// below.
	known, _ := s.current(r).ResolveModel(alias)
	limit := s.current(r).RequestBodyLimit(known, false)
	release, ok := s.admitInference(w, r, limit)
	if !ok {
		return
	}
	defer release()
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	payload, err := io.ReadAll(r.Body)
	if err != nil {
		problem(w, 413, "request_too_large", "Request exceeds "+mibText(limit))
		return
	}
	var body map[string]json.RawMessage
	if json.Unmarshal(payload, &body) != nil || body == nil || !validGeminiContents(body) {
		problem(w, 400, "invalid_request", "Gemini requires a JSON object with non-empty contents")
		return
	}
	// No Gemini tool names its own model; one that did would reach a
	// model nothing checked.
	if refuseToolModels(w, "generateContent", body) {
		return
	}
	model, _ := s.current(r).ResolveModel(alias)
	if model == nil || model.Disabled {
		problem(w, 404, "model_not_found", "Unknown model")
		return
	}
	alias = servedName(r, alias, model)
	// A budget tier picks the alias before anything is admitted or
	// reserved; everything below applies to it.
	var budgetOK bool
	if alias, model, budgetOK = s.applyBudgetFallback(w, r, k, alias, model, "generate_content", body, len(payload), false); !budgetOK {
		return
	}
	if !s.requireModelFeatures(w, r, k, model, "generate_content") {
		return
	}
	if s.refuseTenantProviderState(w, r, "generate_content", body) {
		return
	}
	if !s.admitModelRate(w, r, k, alias) {
		return
	}
	// Before conditional routing captures the usage tags.
	if u := usageFor(r); u != nil {
		u.operation, u.model, u.stream = "generate_content", alias, stream
	}
	if tagged, ok := s.tagTargets(w, r, model, nil); !ok {
		return
	} else {
		model = tagged
	}
	if !model.Supports("generate_content") {
		problem(w, 422, "capability_unsupported", "Model does not support Gemini GenerateContent")
		return
	}
	// A target that is not Gemini is reached through the canonical chat
	// format.
	if translatedAlias(s.current(r), model, "generate_content") {
		s.serveTranslatedIngress(w, r, k, alias, model, "generate_content", body, stream)
		return
	}
	if !s.refuseUninspectedOutput(w, r, alias, "generate_content", nil, stream) {
		return
	}
	if !s.refuseRepeatedMembers(w, r, []string{alias}, payload) {
		return
	}
	// The input guardrails read the system instruction and every part of
	// the contents. A mask re-encodes the body, which is then what is
	// reserved, valued and sent; otherwise the client's bytes go on.
	var precheck guardrailQuotaPrecheck
	if s.current(r).Features["guardrails"] {
		// Copies, so the request path captures nothing when guardrails are
		// off: the check runs before any mask re-encodes the payload.
		rw, req, priced, sized := w, r, model, payload
		precheck = func(margin time.Duration) bool {
			return s.precheckQuota(rw, req, priced, "generate_content", sized, nil, margin)
		}
	}
	read := [...]json.RawMessage{body["systemInstruction"], body["system_instruction"], body["contents"]}
	if !s.runInputGuardrails(w, r, []string{alias}, "generate_content", body, precheck) {
		return
	}
	if !bytes.Equal(read[0], body["systemInstruction"]) || !bytes.Equal(read[1], body["system_instruction"]) || !bytes.Equal(read[2], body["contents"]) {
		if payload, err = json.Marshal(body); err != nil {
			problem(w, 400, "invalid_request", "Cannot encode request")
			return
		}
		noteSentView(r, "generate_content", body)
	} else {
		// What is sent on is what came in: the content tap's sent view.
		noteSentView(r, "generate_content", nil)
	}
	noteNativeMedia(r, payload)
	s.noteStructure(r, "generate_content", body)
	s.noteAgentRun(r, "generate_content", body)
	// The request ceilings on generationConfig, before quota; the
	// payload is the same for every attempt.
	if capped, ok := s.applyNativeCeiling(w, r, k, model, "generate_content", body, &payload); !ok {
		return
	} else {
		body = capped
	}
	// The alias's default slice and resolution for the file parts
	// that name none: what is reserved, valued and sent is the body with
	// them. A repeated member could hide a part from this rewrite and not
	// from the provider, so such a body is refused.
	if defaults := fileDefaultsFor(s.current(r), model); defaults != nil {
		if repeatsMember(payload) {
			problem(w, 400, "invalid_request", "The request body repeats a member name; send each member once")
			return
		}
		rewritten, applied, untyped := withGeminiFileDefaults(payload, defaults)
		if untyped > 0 {
			problem(w, 422, "file_type_required", "A file part declares no mimeType: "+fileTypeRequired)
			return
		}
		payload = rewritten
		noteFileDefaults(w, applied)
	}
	if !s.prepareQuota(w, r, model, "generate_content", payload) {
		return
	}
	if !s.beginDurableUsage(w, r, model, "generate_content", payload) {
		return
	}
	if source := s.cacheOnlySource(r, k); source != "" {
		// Native generateContent has no answer cache to replay from.
		s.refuseCacheOnlyMiss(w, r, alias, source, stream)
		return
	}
	r, ctx, cancel, ok := s.attemptContext(w, r, model, stream)
	if !ok {
		return
	}
	defer cancel()
	// A target whose declared context window is clearly too small is
	// skipped before any call.
	window := s.contextWindowFor(r, model, body)
	// With gemini_retries, a retry policy repeats a stateless
	// generateContent on the same target before the next one, only before
	// any byte reaches the client; one send per target otherwise.
	// The canary split (canary_routing); no shadow copy on this
	// route.
	s.noteRequestParams(r, body, true)
	routingStarted := spanNow(r)
	canary := s.canaryFor(r, k, s.current(r), model, false)
	model = canary.narrow(model)
	if canary.refuse(w, model) {
		if !routingStarted.IsZero() {
			spanRouting(r, routingStarted, routingStrategyName(s.current(r), model, false, true, "generate_content", nil), 0, "", canary.sideName())
		}
		return
	}
	order := s.targetOrder(s.current(r), model, true)
	// With adaptive_routing_native, passive health orders the
	// targets as on Chat.
	order = s.adaptiveTargetOrder(s.current(r), model, "generate_content", true, order)
	order = canary.reorder(model, order)
	if !routingStarted.IsZero() {
		spanRouting(r, routingStarted, routingStrategyName(s.current(r), model, false, true, "generate_content", nil), len(order), firstTargetProvider(model, order), canary.sideName())
	}
	attempts := retryAttempts(s.current(r), model, "generate_content", geminiRetryEligible(body))
	var retryBackoff time.Duration
	skipped := -1
	// labelled is the body with the provider request labels, built
	// once per Vertex AI connection: the caller's labels are the same for
	// every attempt, a connection's static labels its own.
	labelled := map[string][]byte{}
	for _, slot := range attemptPlan(order, attempts) {
		if slot.pos == skipped {
			continue
		}
		i, targetIndex := slot.pos, slot.target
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
		if provider == nil || provider.Protocol != "gemini" {
			s.fail(w, r, 500, "invalid_configuration", "Gemini model requires Gemini provider", errors.New("Gemini target has no Gemini provider"))
			return
		}
		capturedProvider, credentialErr := primaryCredentialProvider(provider)
		if credentialErr != nil {
			if i+1 < len(model.Targets) && ctx.Err() == nil {
				skipped = i
				continue
			}
			s.upstreamFailed(w, r, ctx, target.Provider, credentialErr)
			return
		}
		provider = capturedProvider
		if networkErr := s.providerNetworkCheck(ctx, provider); networkErr != nil {
			if i+1 < len(model.Targets) && ctx.Err() == nil {
				skipped = i
				continue
			}
			// gateway:problem-policy provider-local transport admission refuses before native dispatch
			writeUpstreamProblem(w, ctx, networkErr)
			return
		}
		if s.contextWindowExceeds(ctx, r, window, target, alias, "generate_content") {
			if ctx.Err() != nil {
				s.upstreamFailed(w, r, ctx, target.Provider, ctx.Err())
				return
			}
			if i+1 < len(model.Targets) {
				skipped = i
				continue
			}
			s.refuseContextWindow(w, r, k, model, body, window, "generate_content")
			return
		}
		upstreamPath := "/models/" + target.Model + ":" + action
		if stream {
			upstreamPath += "?alt=sse"
		}
		parent := telemetry.FromContext(ctx)
		attempt := parent.Child()
		started := time.Now()
		if !s.admitTargetPrice(r, alias, target, "generate_content") {
			if i+1 < len(model.Targets) {
				skipped = i
				continue
			}
			modelPriceRequired(w, alias)
			return
		}
		releaseDestination, admissionErr := s.acquireDestination(ctx, s.current(r), target, provider)
		if admissionErr != nil {
			if i+1 < len(model.Targets) && ctx.Err() == nil {
				skipped = i
				continue
			}
			// gateway:problem-policy destination admission capacity intentionally refuses this attempt
			problem(w, 503, "destination_overloaded", "Destination admission unavailable; retry later")
			return
		}
		completeAttempt, circuitErr := s.beforeAttemptAdmission(ctx, s.current(r), target, provider, upstreamPath)
		if circuitErr != nil {
			releaseDestination()
			s.recordSkippedAttempt(ctx, r, target.Provider, alias, "generate_content", circuitSkipReason(circuitErr), "")
			if i+1 < len(model.Targets) {
				skipped = i
				continue
			}
			// gateway:problem-policy circuit policy intentionally refuses an upstream attempt
			s.attemptAdmissionFailed(w, r, circuitErr)
			return
		}
		var previousValuation *valuationAttempt
		if u := usageFor(r); u != nil {
			previousValuation = u.valuation
		}
		s.captureValuation(ctx, provider.ID, target.Model, "generate_content", payload)
		noteParameters(r, policyNotApplied(s.current(r), target))
		observeAdaptive := s.startAdaptiveAttempt(ctx, s.current(r), model, "generate_content", targetIndex)
		// Vertex AI takes the caller's hierarchy as request labels;
		// the body of another target, and what is valued and captured, stay
		// the client's bytes. The labels are the caller's, the same for
		// every attempt, so the body is rebuilt once.
		sent := payload
		if labels := s.providerRequestLabels(r, s.current(r), provider); labels != nil {
			if labelled[provider.ID] == nil {
				labelled[provider.ID] = withProviderLabels(payload, labels)
			}
			sent = labelled[provider.ID]
		}
		upstream, err := s.forward(telemetry.ContextWithSpan(ctx, attempt), provider, upstreamPath, "application/json", sent)
		if providerNotSent(err) {
			observeAdaptive(nil, err)
			if u := usageFor(r); u != nil {
				u.retractSend()
				u.valuation = previousValuation
			}
			releaseDestination()
			completeAttempt(0, err)
			if i+1 < len(model.Targets) && ctx.Err() == nil {
				skipped = i
				continue
			}
			// gateway:problem-policy native admission refused without a provider attempt
			writeUpstreamProblem(w, ctx, err)
			return
		}
		observeAdaptive(upstream, err)
		canary.record(model, targetIndex, upstream, err, started)
		if err != nil || upstream == nil {
			releaseDestination()
		} else {
			holdDestinationResponse(upstream, releaseDestination)
		}
		status, result := upstreamErrorStatus(ctx, err), upstreamResult(ctx)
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
			u.noteAttemptOutcome(status, err, false)
		}
		genai := attemptGenAI(r, provider, target.Provider, target.Model, alias, "generate_content", status, err)
		s.tracer.Record(telemetry.Span{Context: attempt, Name: attemptSpanName("POST provider.generate_content", genai), Kind: 3, Started: started, Ended: time.Now(), StatusCode: status, RequestID: parent.RequestID, GenAI: genai})
		spanAttempt(ctx, attempt, started, status, err, target.Provider, target.Model, alias, "", "generate_content", http.MethodPost, true, false)
		// Native generateContent does not apply the request parameter
		// policy; the log says so instead of looking applied.
		ida := identityAttrs(logIdentity(r))
		s.log.LogAttrs(r.Context(), slog.LevelInfo, "upstream_attempt", logAttemptAttrs([]slog.Attr{slog.String("request_id", parent.RequestID), slog.String("correlation_id", parent.RequestID), slog.String("trace_id", parent.TraceID), slog.String("span_id", attempt.SpanID), slog.String("parent_span_id", parent.SpanID), slog.String("provider", target.Provider), slog.String("model", alias), slog.String("capability", "generate_content"), slog.Int("status", status), slog.String("result", result), slog.Int64("duration_ms", time.Since(started).Milliseconds()), ida[0], ida[1], ida[2], ida[3]}, policyNotApplied(s.current(r), target))...)
		if err != nil {
			s.logAttemptFailure(telemetry.ContextWithSpan(ctx, attempt), target.Provider, alias, err)
			if retryLeft && retryableFailure(err) {
				var again bool
				if retryBackoff, again = retryWait(ctx, "", slot.try, *model.Retry); again {
					continue
				}
			}
			if i+1 < len(model.Targets) && ctx.Err() == nil {
				skipped = i
				continue
			}
			// gateway:problem-logged logAttemptFailure already owns this final upstream attempt cause
			writeUpstreamProblem(w, ctx, err)
			return
		}
		if retryLeft && retryStatus(status) {
			var again bool
			if retryBackoff, again = retryWait(ctx, upstream.Header.Get("Retry-After"), slot.try, *model.Retry); again {
				upstream.Body.Close()
				continue
			}
		}
		if (status == 429 || status >= 500) && i+1 < len(model.Targets) {
			upstream.Body.Close()
			skipped = i
			continue
		}
		s.observeDurableResponse(r, upstream, "generate_content", stream && upstream.StatusCode < 400)
		defer upstream.Body.Close()
		w.Header().Set("Content-Type", upstream.Header.Get("Content-Type"))
		w.Header().Set("X-Gateway-Provider", target.Provider)
		s.addResponseDetails(w, r, upstream, target)
		// The provider's back-off advice reaches the client (F-010).
		if retry := upstream.Header.Get("Retry-After"); retry != "" && (status == 429 || status == 503) {
			w.Header().Set("Retry-After", retry)
		}
		if u := usageFor(r); u != nil {
			u.provider = target.Provider
		}
		// The output guardrails read a whole answer; a stream an enforcing
		// one covers was refused before dispatch, and a monitor cannot read
		// Gemini's events, so it records that it did not run.
		output := s.answerGuardrails(r, alias)
		var monitors []config.Guardrail
		switch {
		case stream && status < 400:
			for _, g := range output {
				s.recordMonitor(r, g, "output", "incomplete", 0)
			}
		case status < 300 && enforcingGuardrails(output):
			usageFor(r).noteGeminiHeaderTier(upstream.Header.Values(geminiServiceTierHeader))
			s.writeGuardedAnswer(w, r, upstream, output, "generate_content", false)
			return
		case status < 300:
			monitors = output
		}
		// gateway:problem-logged forwardMethod provider_response_failed owns upstream HTTP failure metadata
		w.WriteHeader(status)
		if stream && status < 400 {
			s.copyInferenceStream(w, r, upstream.Body, "generate_content")
		} else {
			capture := newUsageCapture(usageFor(r))
			// Inline media blobs are observed empty, so the usage after a
			// generated image fits the capture.
			var source io.Reader = io.TeeReader(upstream.Body, newGeminiReducingWriter(capture))
			var tap answerTap
			if len(monitors) > 0 {
				source = io.TeeReader(source, &tap)
			}
			_, copyErr := relayCopy(w, source)
			// A JSON answer may name its tier in a header.
			usageFor(r).noteGeminiHeaderTier(upstream.Header.Values(geminiServiceTierHeader))
			capture.parseGemini(usageFor(r))
			if len(monitors) > 0 {
				s.monitorAnswer(r, monitors, "generate_content", tap.buf, copyErr == nil && !tap.overflow)
			}
		}
		return
	}
}

func validGeminiContents(body map[string]json.RawMessage) bool {
	var contents []json.RawMessage
	if json.Unmarshal(body["contents"], &contents) != nil || len(contents) == 0 {
		return false
	}
	for _, item := range contents {
		var content map[string]json.RawMessage
		if json.Unmarshal(item, &content) != nil || content == nil {
			return false
		}
	}
	return true
}

// geminiRetryEligible admits a native generateContent for repeated sends:
// a cached context lives at one provider, and hosted tools (search, code
// execution, URL context) act from it; client function declarations repeat
// safely.
func geminiRetryEligible(body map[string]json.RawMessage) bool {
	if responseFieldPresent(body["cachedContent"]) || responseFieldPresent(body["cached_content"]) {
		return false
	}
	if !responseFieldPresent(body["tools"]) {
		return true
	}
	var tools []map[string]json.RawMessage
	if json.Unmarshal(body["tools"], &tools) != nil {
		return false
	}
	for _, tool := range tools {
		for name := range tool {
			if name != "functionDeclarations" && name != "function_declarations" {
				return false
			}
		}
	}
	return true
}
