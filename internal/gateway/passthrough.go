package gateway

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/telemetry"
)

// Run before ServeMux can clean or redirect a path into another native action.
func passthroughRequestPathSafe(r *http.Request) bool {
	escaped := r.URL.EscapedPath()
	if !strings.HasPrefix(r.URL.Path, "/v1/passthrough") && !strings.HasPrefix(escaped, "/v1/passthrough") {
		return true
	}
	if escaped != r.URL.Path || strings.Contains(r.URL.Path, "//") {
		return false
	}
	for _, part := range strings.Split(r.URL.Path, "/") {
		if part == "." || part == ".." {
			return false
		}
	}
	return true
}
func passthroughQuery(raw string, p *config.PassthroughPolicy) (string, error) {
	if len(raw) > config.PassthroughQueryMaxBytes {
		return "", errPassthroughQuery
	}
	if raw == "" {
		return "", nil
	}
	allowed := map[string]bool{}
	for _, name := range p.AllowedQueryParams {
		allowed[name] = true
	}
	seen := map[string]bool{}
	for _, pair := range strings.Split(raw, "&") {
		if pair == "" || strings.Contains(pair, ";") {
			return "", errPassthroughQuery
		}
		name, value, _ := strings.Cut(pair, "=")
		n, e := url.QueryUnescape(name)
		v, f := url.QueryUnescape(value)
		if e != nil || f != nil || !allowed[n] || !config.ValidPassthroughQueryName(n) || seen[n] || len(v) > config.PassthroughQueryValueMaxBytes || !utf8.ValidString(v) {
			return "", errPassthroughQuery
		}
		for _, b := range v {
			if b < 32 || b == 127 {
				return "", errPassthroughQuery
			}
		}
		seen[n] = true
	}
	return raw, nil
}

var errPassthroughQuery = errors.New("invalid passthrough query")

func passthroughProfile(profile string) string {
	switch profile {
	case "openai_chat":
		return "chat"
	case "openai_responses":
		return "responses"
	case "anthropic_messages":
		return "messages"
	case "gemini_generate_content":
		return "generate_content"
	}
	return ""
}
func (s *Server) passthroughGuarded(r *http.Request, alias string) bool {
	c := s.current(r)
	if !c.Features["guardrails"] {
		return false
	}
	runs := s.policyFilter(r, c, []string{alias})
	for _, g := range c.Guardrails {
		if g.AppliesTo(alias) && runs(g) && (g.RunsAt("input") || g.RunsAt("output")) {
			return true
		}
	}
	return false
}
func (s *Server) passthrough(w http.ResponseWriter, r *http.Request) {
	if !s.inferenceEnabled(w, r, "passthrough") {
		return
	}
	k := s.callerForInference(w, r, "route:passthrough")
	if k == nil {
		return
	}
	// Passthrough forwards the client's bytes unchanged, so it cannot be
	// capped: refused under an output or effort ceiling.
	if s.refuseUncappable(w, r, k, "native passthrough") {
		return
	}
	alias := r.PathValue("alias")
	if !config.ValidPassthroughAlias(alias) {
		problem(w, 400, "invalid_model", "Passthrough requires a canonical alias segment")
		return
	}
	if !allowed(k, alias) {
		modelForbidden(w, r, k, alias)
		return
	}
	c := s.current(r)
	m, _ := c.ResolveModel(alias)
	if m == nil || m.Disabled {
		problem(w, 404, "model_not_found", "Unknown model")
		return
	}
	if !m.Supports("passthrough") || m.Passthrough == nil {
		problem(w, 422, "capability_unsupported", "Model does not support passthrough")
		return
	}
	if config.ValidateModelPassthrough(*m) != nil {
		problem(w, 422, "passthrough_policy_unsupported", "Opaque requests cannot apply this model policy")
		return
	}
	alias = servedName(r, alias, m)
	if !s.requireModelFeatures(w, r, k, m, "passthrough") {
		return
	}
	if u := usageFor(r); u != nil {
		u.operation, u.model = "passthrough", alias
	}
	if !s.admitModelRate(w, r, k, alias) {
		return
	}
	if tagged, ok := s.tagTargets(w, r, m, nil); !ok {
		return
	} else {
		m = tagged
	}
	policy := m.Passthrough
	if r.Method != policy.Method {
		w.Header().Set("Allow", policy.Method)
		problem(w, 405, "method_not_allowed", "Method does not match the configured action")
		return
	}
	if r.Header.Get("Upgrade") != "" || r.Header.Get("Trailer") != "" || len(r.Trailer) > 0 {
		problem(w, 422, "passthrough_protocol_unsupported", "Upgrades and request trailers are not supported")
		return
	}
	suffix := r.PathValue("suffix")
	if (suffix != "" || strings.HasSuffix(r.URL.Path, "/")) && !policy.IncludeSubpath {
		problem(w, 404, "passthrough_path_not_found", "This action has no subpath")
		return
	}
	path := policy.UpstreamPath
	if suffix == "" && strings.HasSuffix(r.URL.Path, "/") {
		path = strings.TrimRight(path, "/") + "/"
	}
	if suffix != "" {
		if len(suffix) > config.PassthroughPathMaxBytes || len(strings.Split(suffix, "/")) > config.PassthroughSuffixMaxSegments || !config.ValidPassthroughPath("/"+suffix) {
			problem(w, 400, "invalid_passthrough_path", "Subpath must be canonical and bounded")
			return
		}
		path = strings.TrimRight(path, "/") + "/" + suffix
	}
	query, err := passthroughQuery(r.URL.RawQuery, policy)
	if err != nil {
		problem(w, 400, "invalid_passthrough_query", "Query names and values must match the configured allowlist")
		return
	}
	if query != "" {
		path += "?" + query
	}
	if policy.EffectiveUsageProfile() != "none" && !c.Features["provider_passthrough_usage"] {
		// gateway:problem-policy configured optional metering is disabled
		problem(w, 503, "passthrough_usage_disabled", "Configured passthrough usage measurement is disabled")
		return
	}
	if s.passthroughGuarded(r, alias) {
		problem(w, 422, "passthrough_policy_unsupported", "An applicable guardrail cannot inspect opaque passthrough data")
		return
	}
	release, ok := s.admitInference(w, r, c.RequestBodyCeiling(false))
	if !ok {
		return
	}
	defer release()
	r.Body = http.MaxBytesReader(w, r.Body, c.RequestBodyCeiling(false))
	payload, err := readRequestBody(r.Body, r.ContentLength, c.RequestBodyCeiling(false))
	if err != nil {
		problem(w, 413, "request_too_large", "Request exceeds the configured body limit")
		return
	}
	if !s.withinModelBodyLimit(w, r, m, false, len(payload)) {
		return
	}
	if code, message := s.passthroughProviderStateRefusal(r, passthroughProfile(policy.EffectiveUsageProfile()), suffix, payload); code != "" {
		problem(w, 422, code, message)
		return
	}
	// A tool that names its own model would reach a model the
	// gateway neither authorized nor priced, and passthrough forwards the
	// bytes unchanged: refused on every passthrough alias, before the send.
	if passthroughToolModel(payload) {
		problem(w, 422, "tool_model_unsupported", "A tool in this body names a model; native passthrough cannot authorize, rewrite or price it. Use the native route for the protocol instead")
		return
	}
	profile := passthroughProfile(policy.EffectiveUsageProfile())
	if !s.prepareQuota(w, r, m, "passthrough", payload) {
		return
	}
	target := m.Targets[0]
	if !s.admitTargetPrice(r, alias, target, profile) {
		modelPriceRequired(w, alias)
		return
	}
	if !s.beginDurableUsage(w, r, m, profile, payload) {
		return
	}
	var provider *config.Provider
	for i := range c.Providers {
		if c.Providers[i].ID == target.Provider {
			provider = &c.Providers[i]
			break
		}
	}
	if provider == nil {
		s.fail(w, r, 503, "provider_unavailable", "Configured provider unavailable", errors.New("missing passthrough provider"))
		return
	}
	provider, err = primaryCredentialProvider(provider)
	if err != nil {
		s.upstreamFailed(w, r, r.Context(), target.Provider, err)
		return
	}
	// Opaque actions can stream even without an inspectable stream member. One
	// operation owns the configured stream clocks; no retries or replay follow.
	var ctx context.Context
	var cancel context.CancelFunc
	r, ctx, cancel, ok = s.attemptContext(w, r, m, true)
	if !ok {
		return
	}
	defer cancel()
	if err = s.providerNetworkCheck(ctx, provider); err != nil {
		// gateway:problem-policy provider-local transport admission is known not sent
		writeUpstreamProblem(w, ctx, err)
		return
	}
	releaseDestination, err := s.acquireDestination(ctx, c, target, provider)
	if err != nil {
		// gateway:problem-policy bounded destination capacity intentionally refuses this attempt
		problem(w, 503, "destination_overloaded", "Destination admission unavailable")
		return
	}
	defer releaseDestination()
	complete, circuitErr := s.beforeAttemptAdmission(ctx, c, target, provider, policy.UpstreamPath)
	if circuitErr != nil {
		s.recordSkippedAttempt(ctx, r, target.Provider, alias, "passthrough", circuitSkipReason(circuitErr), "")
		// gateway:problem-policy circuit admission refuses without dispatch
		s.attemptAdmissionFailed(w, r, circuitErr)
		return
	}
	headers := make(http.Header)
	for _, name := range []string{"Content-Type", "Content-Encoding", "Accept"} {
		values := r.Header.Values(name)
		if len(values) > 1 {
			complete(0, errAttemptNotSent)
			problem(w, 400, "invalid_passthrough_headers", "Opaque content headers must occur at most once")
			return
		}
		if len(values) == 1 {
			headers[name] = append([]string(nil), values...)
		}
	}
	parent := telemetry.FromContext(ctx)
	attempt := parent.Child()
	started := time.Now()
	s.captureValuation(ctx, target.Provider, target.Model, profile, payload)
	if u := usageFor(r); profile == "" && u != nil && u.valuation != nil {
		u.valuation.reason = "answer_not_measured"
	}
	resp, err := s.forwardMethodProfile(telemetry.ContextWithSpan(ctx, attempt), r.Method, provider, path, "", payload, headers)
	if providerNotSent(err) {
		if u := usageFor(r); u != nil {
			u.retractSend()
		}
		complete(0, err)
		// gateway:problem-policy provider-local admission refuses without a send
		writeUpstreamProblem(w, ctx, err)
		return
	}
	status, result := upstreamErrorStatus(ctx, err), upstreamResult(ctx)
	if resp != nil {
		status, result = resp.StatusCode, "response"
	}
	complete(status, attemptOutcome(status, err, resp != nil))
	if u := usageFor(r); u != nil {
		u.attempts++
		u.provider = target.Provider
		u.noteAttemptOutcome(status, err, false)
	}
	s.metrics.Attempt(target.Provider, alias, result, time.Since(started))
	s.metrics.ProviderError(target.Provider, alias, providerErrorClass(result, status))
	s.armProviderCut(r, complete, status, err == nil && resp != nil, target.Provider, alias)
	// An opaque native call: the operation is the gateway's own name and
	// the span keeps its passthrough name.
	genai := attemptGenAI(r, provider, target.Provider, target.Model, alias, "passthrough", status, err)
	s.tracer.Record(telemetry.Span{Context: attempt, Name: r.Method + " provider.passthrough", Kind: 3, Started: started, Ended: time.Now(), StatusCode: status, RequestID: parent.RequestID, GenAI: genai})
	spanAttempt(ctx, attempt, started, status, err, target.Provider, target.Model, alias, "", "passthrough", r.Method, false, false)
	s.log.LogAttrs(r.Context(), slog.LevelInfo, "upstream_attempt", slog.String("provider", target.Provider), slog.String("model", alias), slog.String("capability", "passthrough"), slog.String("span_id", attempt.SpanID), slog.String("parent_span_id", parent.SpanID), slog.Int("status", status), slog.String("result", result))
	if err != nil {
		s.upstreamFailed(w, r, ctx, target.Provider, err)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode == 101 {
		s.fail(w, r, 502, "passthrough_protocol_unsupported", "Provider upgrade is not supported", errors.New("unexpected provider protocol upgrade"))
		return
	}
	media, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	stream := media == "text/event-stream"
	s.observeDurableResponse(r, resp, profile, stream && profile != "")
	for _, name := range []string{"Content-Type", "Content-Encoding", "Content-Language"} {
		if value := resp.Header.Get(name); value != "" {
			w.Header().Set(name, value)
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	// gateway:problem-logged shared forwardMethodProfile owns upstream HTTP errors
	w.WriteHeader(resp.StatusCode)
	if r.Method == "HEAD" {
		_, _ = io.Copy(io.Discard, resp.Body)
		return
	}
	if stream {
		meter := profile != "" && c.Features["stream_usage"] && resp.StatusCode < 300 && resp.Header.Get("Content-Encoding") == ""
		if meter {
			reserveStreamBuffer(r.Context(), 2*streamUsageMaxEventBytes)
		}
		s.relayingStream(r)
		if meter {
			var valuation *valuationAttempt
			if u := usageFor(r); u != nil {
				valuation = u.valuation
			}
			result := copyStreamWithUsage(ctx, w, resp.Body, profile, valuation)
			if result.Status == "reported" {
				if u := usageFor(r); u != nil {
					u.inputTokens, u.outputTokens, u.cachedInput = result.InputTokens, result.OutputTokens, result.CachedInputTokens
					u.reasoningTokens, u.cacheWriteTokens = result.reasoning, result.cacheWrite
				}
			}
			s.log.InfoContext(r.Context(), "passthrough_usage", "provider", target.Provider, "profile", profile, "measurement", result.Status)
			// The provider's own cut is recorded as one before the
			// abort below, which would otherwise read as the gateway's.
			if result.readErr != nil && result.Status != "client_write_error" && !clientCanceled(r.Context()) && !stoppedByPanic(r.Context()) {
				noteStreamCut(r, "provider")
			}
			if result.readErr != nil || result.Status == "client_write_error" {
				markDurableIncomplete(r)
				panic(http.ErrAbortHandler)
			}
		} else {
			result := copyStreamClocked(w, resp.Body, ctx)
			s.logStreamCopy(r, target.Provider, result)
			if result.readErr != nil || result.writeErr != nil {
				markDurableIncomplete(r)
				panic(http.ErrAbortHandler)
			}
		}
		return
	}
	capture := newUsageCapture(usageFor(r))
	// The provider's read error is told apart from a client write error,
	// so the abort below is recorded as the provider's cut.
	fault := &readFault{Reader: resp.Body}
	source := io.Reader(fault)
	if profile != "" && resp.StatusCode < 300 && media == "application/json" && resp.Header.Get("Content-Encoding") == "" {
		source = io.TeeReader(source, capture)
	}
	copied, copyErr := relayCopy(w, source)
	if copyErr == nil && copied <= config.PassthroughJSONMaxBytes && len(capture.body) > 0 {
		if profile == "generate_content" {
			usageFor(r).noteGeminiHeaderTier(resp.Header.Values(geminiServiceTierHeader))
			capture.parseGemini(usageFor(r))
		} else {
			capture.parse(usageFor(r))
		}
	}
	if fault.err != nil {
		s.logStreamCopy(r, target.Provider, streamCopy{bytes: copied, readErr: fault.err})
	}
	if copyErr != nil {
		markDurableIncomplete(r)
		panic(http.ErrAbortHandler)
	}
}
