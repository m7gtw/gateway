package gateway

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// Token counting endpoints: Anthropic's /v1/messages/count_tokens (Claude
// Code calls it through a gateway) and OpenAI's /v1/responses/input_tokens.
// Both are free at the provider and generate nothing, so they authorize like
// the operation they size but take no quota, budget or ledger entry; the
// request is routed to the alias's first target of the right protocol.
func (s *Server) tokenCount(capability, protocol, path string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.inferenceEnabled(w, r, capability) {
			return
		}
		if capability == "messages" {
			// The Anthropic clients send the gateway key in x-api-key, or
			// in X-Gateway-Key beside their own plan credential.
			var ok bool
			if r, ok = s.withSubscriptionCredential(w, r, capability); !ok {
				return
			}
			r = withDialectKey(r, "X-Api-Key")
		}
		k := s.callerForInference(w, r, "route:"+capability)
		if k == nil {
			return
		}
		r = withAnthropicBeta(r)
		// A body the operation accepts can be counted: the same ceiling,
		// then the named model's limit.
		ceiling := s.current(r).RequestBodyCeiling(false)
		r.Body = http.MaxBytesReader(w, r.Body, ceiling)
		raw, err := io.ReadAll(r.Body)
		var body map[string]json.RawMessage
		if err != nil {
			bodyProblem(w, err, "Request exceeds "+mibText(ceiling))
			return
		}
		if json.Unmarshal(raw, &body) != nil {
			problem(w, 400, "invalid_request", "Invalid JSON")
			return
		}
		var alias string
		if json.Unmarshal(body["model"], &alias) != nil || alias == "" {
			problem(w, 400, "invalid_model", "model is required")
			return
		}
		if !allowed(k, alias) {
			modelForbidden(w, r, k, alias)
			return
		}
		c := s.current(r)
		model, _ := c.ResolveModel(alias)
		if model == nil || model.Disabled || !model.Supports(capability) {
			problem(w, 404, "model_not_found", "Unknown model for this operation")
			return
		}
		if !s.withinModelBodyLimit(w, r, model, false, len(raw)) {
			return
		}
		if admitted, ok := s.admitSubscription(w, r, model, model); !ok {
			return
		} else {
			r = admitted
		}
		if u := usageFor(r); u != nil {
			u.model = servedName(r, alias, model)
		}
		if capability == "responses" {
			r = deferHealthForOwnership(r)
		}
		if filtered, ok := s.tagTargets(w, r, model, nil); !ok {
			return
		} else {
			model = filtered
		}
		alias = servedName(r, alias, model)
		if !s.admitModelRate(w, r, k, alias) {
			return
		}
		if capability == "responses" && !s.requireResponseBodyFeatures(w, r, k, body) {
			return
		}
		// Counting a conversation's tokens reads its items, so it follows
		// the same ownership and provider pinning as Responses.
		pinned := ""
		if capability == "responses" && s.conversationsEnabled(r) && responseFieldPresent(body["conversation"]) {
			var ok bool
			if pinned, ok = s.conversationTarget(body, k, healthReferenceModel(r, model)); !ok {
				problem(w, 404, "conversation_not_found", "conversation is unknown for this key or model")
				return
			}
		}
		if s.refuseTenantProviderState(w, r, capability, body) {
			return
		}
		// The prompt is sent to the provider to be counted, so the input
		// guardrails of the operation it sizes apply: a block refuses the
		// count and a mask counts the masked text. A repeated member could
		// hide text from the guardrails and not from the provider.
		if s.inputGuardrailsApply(r, []string{alias}) && repeatsMember(raw) {
			problem(w, 400, "invalid_request", "The request body repeats a member name; send each member once")
			return
		}
		if !s.runInputGuardrails(w, r, []string{alias}, capability, body, nil) {
			return
		}
		// In multi-tenant mode a counted previous_response_id must be one of
		// the key's own signed IDs too: a raw one could read the size
		// of another organization's stored response.
		if capability == "responses" && s.responsesLifecycleEnabled(r) && !s.rawResponseIDsAllowed(r) {
			provider, found, ok := s.continuationTarget(body, k.ID, healthReferenceModel(r, model), false)
			switch {
			case found && !ok:
				problem(w, 404, "response_not_found", "previous_response_id is unknown for this key or model")
				return
			case provider != "" && pinned != "" && provider != pinned:
				problem(w, 422, "conflicting_state", "previous_response_id and conversation live at different providers")
				return
			case provider != "":
				pinned = provider
			}
		}
		if !healthTargetsRemain(w, model) {
			return
		}
		if pinned != "" && !healthPinnedAvailable(w, model, pinned) {
			return
		}
		var provider *config.Provider
		var target config.Target
		for _, t := range model.Targets {
			for i := range c.Providers {
				if c.Providers[i].ID == t.Provider && c.Providers[i].Protocol == protocol && provider == nil && (pinned == "" || t.Provider == pinned) {
					provider, target = &c.Providers[i], t
				}
			}
		}
		if provider == nil {
			problem(w, 422, "capability_unsupported", "No target of this alias counts tokens natively")
			return
		}
		body = withoutGeminiSignaturesNative(capability, body)
		body["model"], _ = json.Marshal(target.Model)
		payload, _ := json.Marshal(body)
		if u := usageFor(r); u != nil {
			u.operation, u.model, u.provider = capability+"_token_count", alias, provider.ID
		}
		ctx, cancel := context.WithTimeout(r.Context(), c.Network.TotalTimeout())
		defer cancel()
		upstream, err := s.forward(ctx, provider, path, "application/json", subscriptionBody(ctx, provider, raw, payload))
		if err != nil {
			s.upstreamFailed(w, r, ctx, provider.ID, err)
			return
		}
		defer upstream.Body.Close()
		s.relaySubscriptionResponse(w, r, upstream)
		w.Header().Set("Content-Type", upstream.Header.Get("Content-Type"))
		w.Header().Set("X-Gateway-Provider", provider.ID)
		// gateway:problem-logged forwardMethod provider_response_failed owns upstream HTTP failure metadata
		w.WriteHeader(upstream.StatusCode)
		s.relayStream(w, r, upstream.Body, provider.ID)
	}
}

// anthropic-beta opts a request into API features (Claude Code sends eight,
// and fields such as context_management are refused without them). It
// carries feature names, never credentials, so a well-formed value is
// passed to Anthropic targets as the client sent it.
type anthropicBetaKey struct{}

var anthropicBetaValue = lazyregexp.New(`^[a-z0-9][a-z0-9.-]*(,\s*[a-z0-9][a-z0-9.-]*)*$`)

func withAnthropicBeta(r *http.Request) *http.Request {
	beta := strings.TrimSpace(r.Header.Get("anthropic-beta"))
	if beta == "" || len(beta) > 1024 || !anthropicBetaValue.MatchString(beta) {
		return r
	}
	return r.WithContext(context.WithValue(r.Context(), anthropicBetaKey{}, beta))
}

func anthropicBetaFrom(ctx context.Context) string {
	beta, _ := ctx.Value(anthropicBetaKey{}).(string)
	return beta
}
