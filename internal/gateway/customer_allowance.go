package gateway

import (
	"encoding/json"
	"net/http"
	"strconv"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

// Per-model customer allowances. A customer level may hold a
// hard USD allowance for one model alias, reserved in the same quota
// transaction as its other budgets. When the reservation refuses because an
// allowance is exhausted and the allowance names a cheaper fallback alias,
// a Chat Completions request is answered through that alias with the
// semantic fallback machinery, on every ingress of the chat
// pipeline (Chat Completions, and Messages and Responses translated through
// it): one hop, the destination admitted
// like a client request of the same key (allowed models, team policy,
// flags, the customer's budgets and the destination's own allowance), and
// the original refusal kept when the destination refuses before a provider
// answers.

// customerAllowanceFallback answers the request through target. It reports
// whether it answered; when it did not, it may have set
// X-Gateway-Fallback-Refused and the caller writes the original refusal.
func (s *Server) customerAllowanceFallback(w http.ResponseWriter, r *http.Request, k *config.Key, model *config.Model, body map[string]json.RawMessage, target string) bool {
	const kind = "allowance"
	if r.Context().Value(fallbackHopKey{}) != nil || k == nil || model == nil || shadowCall(r) {
		return false
	}
	if !allowed(k, target) {
		s.refuseFallback(w, r, kind, "model_forbidden")
		return false
	}
	destination, _ := s.current(r).ResolveModel(target)
	if destination == nil || !destination.Supports("chat") {
		s.refuseFallback(w, r, kind, "model_unavailable")
		return false
	}
	if model.SystemPrompt != nil && !config.EqualSystemPromptPolicy(model.SystemPrompt, destination.SystemPrompt) {
		s.refuseFallback(w, r, kind, "system_prompt_unavailable")
		return false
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
	ctx := contextWithHop(r.Context())
	if caller, _ := r.Context().Value(internalCallerKey{}).(*config.Key); caller == nil {
		ctx = withAttributionCheck(ctx)
	}
	s.metrics.Fallback(metricModel(s.current(r), model.ID), kind, 1)
	// The inner call inherits the client request's resolved customer, so
	// the fallback alias is charged to the same organization, team and
	// member, under its own allowance if it has one.
	rec := s.internalCall(asFallbackAttempt(ctx, r), http.MethodPost, "/v1/chat/completions", payload, k, requestIDOf(r)+".fallback", headers...)
	if rec.Code >= 400 && rec.Header().Get("X-Gateway-Provider") == "" {
		s.refuseFallback(w, r, kind, corekit.ProblemCodeOf(rec.Body.Bytes()))
		return false
	}
	relayed := append(append([]string{"Content-Type", "X-Gateway-Provider", "Retry-After", servedModelHeader, attemptsHeader, "X-Gateway-Quota-Reservation"}, config.ProviderRateLimitHeaders...), quotaRemainingHeaders[:]...)
	for _, h := range relayed {
		if v := rec.Header().Get(h); v != "" {
			w.Header().Set(h, v)
		}
	}
	if inner, err := strconv.Atoi(rec.Header().Get(attemptsHeader)); err == nil && inner > 0 {
		w.Header().Set(attemptsHeader, strconv.Itoa(inner))
	}
	w.Header().Set("X-Gateway-Fallback", kind+":"+target)
	if u := usageFor(r); u != nil {
		u.fallbackServed = true
		// The answer is recorded once, on the inner request (<id>.fallback)
		// with the customer; the outer event names none, so customer usage
		// never counts the request twice.
		u.customer = store.CustomerIdentity{}
	}
	// gateway:problem-logged the internal gateway handler owns its replayed failure cause
	w.WriteHeader(rec.Code)
	_, _ = w.Write(rec.Body.Bytes())
	return true
}
