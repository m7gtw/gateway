package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/m7gtw/gateway/internal/config"
)

// Pre-dispatch context window check. A target that declares
// max_input_tokens is skipped, with no provider call, when the request's
// input estimate (context_window_estimate.go, a floor of the real count)
// exceeds that limit by more than the target's margin. The next eligible
// target is tried; when none is left, the request goes to the alias's
// context_window_fallback as if the provider had refused it, or the client
// gets the context-window error a provider gives. The provider's own
// refusal stays the backstop for everything the estimate cannot see.

// contextWindow is one request's check: the estimate is computed once, on
// the first target that declares a limit.
type contextWindow struct {
	body map[string]json.RawMessage
	// members is the estimate of each top-level member, so a target's
	// drop_parameters can take out what it will not receive.
	members  map[string]int64
	computed bool
	// estimate and limit describe the last skip, for the error: limit is
	// the largest limit among the skipped targets.
	estimate int64
	limit    int
}

// contextWindowFor returns the check of a request to model, or nil when
// the flag is off or no target declares a limit: then nothing changes.
func (s *Server) contextWindowFor(r *http.Request, model *config.Model, body map[string]json.RawMessage) *contextWindow {
	if model == nil || body == nil || !s.current(r).Features["context_window_check"] || !model.HasInputTokenLimit() {
		return nil
	}
	return &contextWindow{body: body}
}

// contextWindowExceeds reports that t's declared window is clearly too
// small for the request, and records the target as skipped: the reason in
// the log and the trace, with the estimate and the limit (counts, never
// content).
func (s *Server) contextWindowExceeds(ctx context.Context, r *http.Request, cw *contextWindow, t config.Target, alias, capability string) bool {
	if cw == nil || t.MaxInputTokens <= 0 {
		return false
	}
	if !cw.computed {
		cw.members, cw.computed = estimateInputMembers(cw.body), true
	}
	// A member the target's request parameter policy drops never reaches
	// it. Leaving it out whenever it is listed keeps the floor even when
	// the policy flag is off.
	estimate := inputEstimateFor(cw.members, cw.body, t)
	if !t.ContextWindowExceeded(estimate) {
		return false
	}
	cw.estimate, cw.limit = max(cw.estimate, estimate), max(cw.limit, t.MaxInputTokens)
	s.recordSkippedAttempt(ctx, r, t.Provider, alias, capability, "context_window_exceeded", "")
	s.log.LogAttrs(r.Context(), slog.LevelInfo, "context_window_exceeded", slog.String("request_id", requestIDOf(r)), slog.String("provider", t.Provider), slog.String("model", alias), slog.String("capability", capability),
		slog.Int64("estimated_input_tokens", estimate), slog.Int("max_input_tokens", t.MaxInputTokens), slog.Int("margin_percent", t.InputTokensMargin()))
	return true
}

// contextWindowFallback offers a chat-pipeline request to the alias's
// context_window_fallback after a later target failed (no answer, or 429
// or 5xx) once an earlier one had been skipped for its window: without the
// skip, that earlier target's provider would have refused the request for
// context and the fallback would have answered. It reports whether the
// fallback answered; otherwise the caller writes its own error.
func (s *Server) contextWindowFallback(w http.ResponseWriter, r *http.Request, k *config.Key, model *config.Model, body map[string]json.RawMessage, cw *contextWindow) bool {
	if cw == nil || cw.limit == 0 || model.ContextWindowFallback == "" {
		return false
	}
	return s.semanticFallback(w, r, k, model, contextWindowResponse(cw), body)
}

// contextWindowResponse is the provider-shaped refusal the semantic
// fallback reads, as if the skipped target's provider had answered.
func contextWindowResponse(cw *contextWindow) *http.Response {
	return &http.Response{StatusCode: http.StatusBadRequest, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(bytes.NewReader(contextWindowOpenAIBody(cw)))}
}

// contextWindowOpenAIBody is the OpenAI provider error, not a gateway
// problem: a translated ingress re-encodes it in its own dialect, as it
// does the provider's.
func contextWindowOpenAIBody(cw *contextWindow) []byte {
	b, _ := json.Marshal(map[string]any{"error": map[string]any{"message": contextWindowMessage(cw), "type": "invalid_request_error", "param": "messages", "code": "context_length_exceeded"}})
	return b
}

// contextWindowMessage words the refusal like the providers do, so a
// client, and the semantic fallback, recognize a context-length error
// ("prompt is too long", "maximum context length", "reduce the length of
// the messages").
func contextWindowMessage(cw *contextWindow) string {
	return "prompt is too long: the input has at least " + strconv.FormatInt(cw.estimate, 10) + " tokens by the gateway's estimate, above this model's maximum context length of " +
		strconv.Itoa(cw.limit) + " tokens; reduce the length of the messages"
}

// refuseContextWindow answers a request no target could take. On the chat
// pipeline (dialect chat: Chat Completions and every ingress translated
// through it, whose writer re-encodes the error) the alias's
// context_window_fallback answers it when configured, exactly as after a
// provider's refusal. Otherwise the client gets 400 with code
// context_length_exceeded, in the error shape of the route it called: the
// native routes have no semantic fallback.
func (s *Server) refuseContextWindow(w http.ResponseWriter, r *http.Request, k *config.Key, model *config.Model, body map[string]json.RawMessage, cw *contextWindow, dialect string) {
	message := contextWindowMessage(cw)
	refusal := contextWindowOpenAIBody(cw)
	if dialect == "chat" && s.semanticFallback(w, r, k, model, contextWindowResponse(cw), body) {
		return
	}
	switch dialect {
	case "messages":
		refusal = (&messagesCodec{}).upstreamError(http.StatusBadRequest, message, "")
	case "responses":
		refusal = (&responsesCodec{}).upstreamError(http.StatusBadRequest, message, "context_length_exceeded")
	case "generate_content":
		refusal = (&geminiCodec{}).upstreamError(http.StatusBadRequest, message, "")
	}
	noteProblemCode(w, "context_length_exceeded")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusBadRequest)
	_, _ = w.Write(refusal)
}
