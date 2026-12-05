package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// Semantic fallbacks: a 400 that says the prompt is too long, or that
// a content policy refused it, is retried once on another alias. Status-based
// fallback cannot help here, since every target of the alias would refuse
// the same way.

type fallbackHopKey struct{}

var contextWindowSignals = []string{"context_length_exceeded", "maximum context length", "exceeds the available context size", "prompt is too long", "input is too long", "too many tokens", "reduce the length of the messages", "context window"}
var contentPolicySignals = []string{"content_policy_violation", "content_filter", "responsibleaipolicyviolation", "content management policy", "violates our usage policy"}

// fallbackClientHeaders are the client's attribution and cache directives.
// The second attempt is admitted as a request of its own, so it must carry
// them: without X-Gateway-End-User an end-user budget or rate limit would not
// apply at the destination, and without X-Gateway-Tags neither would a tag
// budget nor a tag-reserved target. The client's own timeout keeps
// its deadline semantics on the second attempt. The guardrails a request
// added go too: the destination admits them again, or refuses.
var fallbackClientHeaders = []string{endUserHeader, corekit.SessionHeader, feedbackKeyHeader, agentIDHeader, turnIDHeader, parentSessionHeader, "X-Gateway-Tags", "X-Gateway-Cache", timeoutHeader, requestGuardrailsHeader, promptRenderHeader, promptIDHeader, promptRevisionHeader}

// fallbackRefusalCode keeps only a gateway problem code in the response
// header; anything else is reported as a plain refusal.
var fallbackRefusalCode = lazyregexp.New(`^[a-z0-9_]{1,64}$`)

func fallbackKind(status int, body []byte) string {
	if status != http.StatusBadRequest && status != http.StatusRequestEntityTooLarge {
		return ""
	}
	text := strings.ToLower(string(body))
	for _, s := range contextWindowSignals {
		if strings.Contains(text, s) {
			return "context_window"
		}
	}
	for _, s := range contentPolicySignals {
		if strings.Contains(text, s) {
			return "content_policy"
		}
	}
	return ""
}

// semanticFallback answers the request through the fallback alias when the
// refusal matches. It inspects at most 64 KiB of the refusal and, when it
// does not answer, puts the whole body back so the caller sees it unchanged.
//
// The destination is admitted like any client request of the same key: the
// key's allowed models, team policy and organization ceiling, the model's
// flags and plan entitlements, rate limits and budgets/TPM all apply to the
// fallback alias. When the destination refuses before any provider
// answers, the client gets the original provider refusal, which names the
// real cause, plus X-Gateway-Fallback-Refused with the destination's code.
func (s *Server) semanticFallback(w http.ResponseWriter, r *http.Request, k *config.Key, model *config.Model, upstream *http.Response, body map[string]json.RawMessage) bool {
	if model.ContextWindowFallback == "" && model.ContentPolicyFallback == "" || !s.current(r).Features["semantic_fallbacks"] || r.Context().Value(fallbackHopKey{}) != nil || shadowCall(r) || providerBatchPass(r) {
		return false
	}
	if upstream.StatusCode != http.StatusBadRequest && upstream.StatusCode != http.StatusRequestEntityTooLarge {
		return false
	}
	raw, _ := io.ReadAll(io.LimitReader(upstream.Body, 64<<10))
	upstream.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(raw), upstream.Body), upstream.Body}
	kind := fallbackKind(upstream.StatusCode, raw)
	target := map[string]string{"context_window": model.ContextWindowFallback, "content_policy": model.ContentPolicyFallback}[kind]
	if target == "" {
		return false
	}
	// Never widens access: the key, after its team policy and organization
	// ceiling, must be allowed the fallback alias. The inner call checks it
	// again together with everything else.
	if !allowed(k, target) {
		s.refuseFallback(w, r, kind, "model_forbidden")
		return false
	}
	if model.SystemPrompt != nil {
		destination, _ := s.current(r).ResolveModel(target)
		if destination == nil || !config.EqualSystemPromptPolicy(model.SystemPrompt, destination.SystemPrompt) {
			s.refuseFallback(w, r, kind, "system_prompt_unavailable")
			return false
		}
	}
	retry := map[string]json.RawMessage{}
	for key, value := range body {
		retry[key] = value
	}
	if original, ok := pristineFallbackMessages(r); ok {
		retry["messages"] = original
	}
	retry["model"], _ = json.Marshal(target)
	payload, _ := json.Marshal(retry)
	var headers []string
	for _, name := range fallbackClientHeaders {
		if values := r.Header.Values(name); len(values) == 1 {
			headers = append(headers, name, values[0])
		}
	}
	ctx := r.Context()
	// The destination is checked for the key's and team's attribution
	// requirements like a client request: it carries the client's
	// headers, so the same end user and tags satisfy it. Only for a client
	// request: the fallback of the gateway's own in-process call (an
	// evaluation, a batch line, a routing classifier) is exempt like the call
	// itself, having no client headers to carry.
	fallbackCtx := contextWithHop(ctx)
	if caller, _ := ctx.Value(internalCallerKey{}).(*config.Key); caller == nil {
		fallbackCtx = withAttributionCheck(fallbackCtx)
	}
	s.metrics.Fallback(metricModel(s.current(r), model.ID), kind, 1)
	// A fallback attempt: the caller's origin, linked to
	// this request, out of its request counts.
	rec := s.internalCall(asFallbackAttempt(fallbackCtx, r), http.MethodPost, "/v1/chat/completions", payload, k, requestIDOf(r)+".fallback", headers...)
	// An error without a provider answer is the gateway refusing the
	// destination (model, team, organization, plan, rate limit, budget,
	// guardrail, unavailable quota or policy storage) or no provider answering
	// it (unreachable, timed out): no second answer exists, so the first
	// refusal stands.
	if rec.Code >= 400 && rec.Header().Get("X-Gateway-Provider") == "" {
		s.refuseFallback(w, r, kind, corekit.ProblemCodeOf(rec.Body.Bytes()))
		return false
	}
	upstream.Body.Close()
	// The opt-in response details describe the fallback's own answer.
	relayed := append([]string{"Content-Type", "X-Gateway-Provider", "Retry-After", servedModelHeader, attemptsHeader}, config.ProviderRateLimitHeaders...)
	for _, h := range relayed {
		if v := rec.Header().Get(h); v != "" {
			w.Header().Set(h, v)
		}
	}
	// The client's request took the refused send too.
	if inner, err := strconv.Atoi(rec.Header().Get(attemptsHeader)); err == nil && inner > 0 {
		w.Header().Set(attemptsHeader, strconv.Itoa(inner+providerSends(usageFor(r))))
	}
	w.Header().Set("X-Gateway-Fallback", kind+":"+target)
	if u := usageFor(r); u != nil {
		u.fallbackServed = true
	}
	// gateway:problem-logged the internal gateway handler owns its replayed failure cause
	w.WriteHeader(rec.Code)
	_, _ = w.Write(rec.Body.Bytes())
	return true
}

// refuseFallback reports why the configured fallback was not used. It names
// the kind and the destination's refusal code, never the destination alias,
// which the key may not be allowed to know.
func (s *Server) refuseFallback(w http.ResponseWriter, r *http.Request, kind, code string) {
	if !fallbackRefusalCode.MatchString(code) {
		code = "refused"
	}
	w.Header().Set("X-Gateway-Fallback-Refused", kind+":"+code)
	s.log.LogAttrs(r.Context(), slog.LevelInfo, "semantic_fallback_refused", slog.String("request_id", requestIDOf(r)), slog.String("kind", kind), slog.String("code", code))
}

func contextWithHop(ctx context.Context) context.Context {
	return context.WithValue(ctx, fallbackHopKey{}, true)
}
