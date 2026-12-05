package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/telemetry"
)

func retryStatus(code int) bool { return code == 429 || code == 502 || code == 503 || code == 504 }

// Retry-After is a floor, never a hint to retry earlier. Delays outside the
// operator's ceiling or remaining request budget preserve the original response.
func retryDelay(header string, attempt int, p config.RetryPolicy, now time.Time) (time.Duration, bool) {
	initial, maximum := p.Settings()
	ceiling := initial * time.Duration(1<<min(attempt, 4))
	if ceiling > maximum {
		ceiling = maximum
	}
	delay := time.Duration(rand.Int64N(int64(ceiling) + 1)) // #nosec G404 -- retry jitter, not a secret
	if header != "" {
		var floor time.Duration
		if n, err := strconv.ParseInt(header, 10, 64); err == nil {
			if n < 0 || n > int64(maximum/time.Second) {
				return 0, false
			}
			floor = time.Duration(n) * time.Second
		} else if date, err := http.ParseTime(header); err == nil {
			floor = date.Sub(now)
			if floor < 0 {
				floor = 0
			}
		} else {
			return 0, false
		}
		if floor > maximum {
			return 0, false
		}
		if floor > delay {
			delay = floor
		}
	}
	return delay, true
}

// retryWait is the wait before the next send on the same target, and whether
// that send may happen at all: the request must still be live and the wait
// must end before the operation deadline, or the gateway keeps the answer it
// has instead of sleeping into a timeout.
func retryWait(ctx context.Context, header string, attempt int, p config.RetryPolicy) (time.Duration, bool) {
	if ctx.Err() != nil {
		return 0, false
	}
	delay, ok := retryDelay(header, attempt, p, time.Now())
	if !ok {
		return 0, false
	}
	if deadline, has := ctx.Deadline(); has && time.Until(deadline) <= delay {
		return 0, false
	}
	return delay, true
}

func waitRetry(ctx context.Context, delay time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		// A ready timer must not beat an already observable cancellation.
		return ctx.Err()
	}
}

// attemptSlot is one planned send: the target's position in the order, its
// index among the alias targets and the attempt number on that target.
type attemptSlot struct{ pos, target, try int }

// attemptPlan gives every target its own attempts, in order: a retry stays
// on the target that failed, and the alias falls back to the next target only
// when that target's attempts are spent or cannot be repeated.
func attemptPlan(order []int, attempts int) []attemptSlot {
	attempts = max(attempts, 1)
	plan := make([]attemptSlot, 0, len(order)*attempts)
	for pos, target := range order {
		for try := range attempts {
			plan = append(plan, attemptSlot{pos: pos, target: target, try: try})
		}
	}
	return plan
}

// retryAttempts is the number of sends each target of the alias gets for
// this request: the policy's attempts when the flag, the policy, the
// capability and the request all allow a repeat, otherwise one.
func retryAttempts(c *config.Config, m *config.Model, capability string, eligible bool) int {
	if !eligible || !c.Features["inference_retries"] || m.Retry == nil || !config.RetryCapability(capability) {
		return 1
	}
	// Gemini generateContent, native or translated, repeats only with its
	// own flag.
	if capability == "generate_content" && !c.Features["gemini_retries"] {
		return 1
	}
	return m.Retry.MaxAttempts
}

// Unknown native extensions that could select streams, tools or state are
// preserved upstream but never inherit permission to replay.
func retryRequestEligible(body map[string]json.RawMessage) bool {
	for _, field := range []string{"stream", "tools", "tool_choice", "functions", "function_call", "previous_response_id", "conversation", "background"} {
		if _, present := body[field]; present {
			return false
		}
	}
	return true
}

// clientTools reports whether every declared tool runs at the client: the
// model only asks for a call, so a second send repeats no effect. A hosted
// tool (search, code execution, a remote MCP server, a computer) runs at the
// provider, and its effects or charges could happen twice. untyped admits a
// tool without a type, which is the client tool of the Messages API.
func clientTools(raw json.RawMessage, untyped bool) bool {
	if !responseFieldPresent(raw) {
		return true
	}
	var tools []struct {
		Type *string `json:"type"`
	}
	if json.Unmarshal(raw, &tools) != nil {
		return false
	}
	for _, tool := range tools {
		switch {
		case tool.Type == nil:
			if !untyped {
				return false
			}
		case *tool.Type == "function" || *tool.Type == "custom":
		default:
			return false
		}
	}
	return true
}

// chatRetryEligible decides whether a canonical chat request may be sent
// again. Chat Completions holds no conversation state at the provider: the
// client resends the history. Function tools are executed by the client;
// only a hosted tool keeps the request from being repeated: a hosted tool
// type, or web_search_options, which runs a paid search at the provider.
func chatRetryEligible(body map[string]json.RawMessage) bool {
	return !responseFieldPresent(body["web_search_options"]) && clientTools(body["tools"], false)
}

// messagesRetryEligible is chatRetryEligible for a native Messages request:
// a code-execution container and remote MCP servers run at the provider.
func messagesRetryEligible(body map[string]json.RawMessage) bool {
	return !responseFieldPresent(body["container"]) && !responseFieldPresent(body["mcp_servers"]) && clientTools(body["tools"], true)
}

// responsesReplayable reports whether a native Responses request may be sent
// again, to the same target or to the next one. A request that continues or
// creates provider state stays on one send at one provider: a previous
// response, a conversation, a stored prompt, a referenced item, background
// mode and hosted tools (containers, search, MCP) all live at, or act from,
// one provider. store: true does not count: it stores the answer of the send
// that succeeded, the only ID the client ever sees; a failed send stores
// nothing the client can reference.
func responsesReplayable(body map[string]json.RawMessage) bool {
	for _, field := range []string{"previous_response_id", "conversation", "prompt"} {
		if responseFieldPresent(body[field]) {
			return false
		}
	}
	if raw := body["background"]; responseFieldPresent(raw) && strings.TrimSpace(string(raw)) != "false" {
		return false
	}
	if !clientTools(body["tools"], false) {
		return false
	}
	var items []struct {
		Type             string          `json:"type"`
		EncryptedContent json.RawMessage `json:"encrypted_content"`
		Content          json.RawMessage `json:"content"`
	}
	if raw := body["input"]; responseFieldPresent(raw) && json.Unmarshal(raw, &items) == nil {
		for _, item := range items {
			// A referenced item, or a reasoning item carried by ID instead
			// of its encrypted content, lives at the provider that made it.
			if item.Type == "item_reference" || item.Type == "reasoning" && !responseFieldPresent(item.EncryptedContent) {
				return false
			}
			var parts []struct {
				FileID json.RawMessage `json:"file_id"`
			}
			if json.Unmarshal(item.Content, &parts) == nil {
				for _, part := range parts {
					// A file stored at one provider; another cannot read it.
					if responseFieldPresent(part.FileID) {
						return false
					}
				}
			}
		}
	}
	return true
}

// retryableFailure is a send that failed before any answer. A stream clock
// that fired (first byte, idle, duration) is not one: the provider accepted
// the request and was still working on it, so a second send would pay for
// the same generation twice. Such a failure still falls back.
func retryableFailure(err error) bool {
	var timeout *streamTimeout
	return err != nil && !providerNotSent(err) && !errors.As(err, &timeout)
}

// errNoFirstByte is a streamed answer that ended before its first byte: the
// provider failed before the client could see anything.
var errNoFirstByte = errors.New("the provider ended the stream before its first event")

// awaitFirstByte holds a streamed answer until its first byte, so a provider
// that fails before its first event can still be retried: nothing has
// reached the client yet. The bytes read stay in front of the body. Without
// a retry policy the stream is relayed at once, as before.
func awaitFirstByte(resp *http.Response) error {
	prefix := make([]byte, 4<<10)
	n, err := 0, error(nil)
	for n == 0 && err == nil {
		n, err = resp.Body.Read(prefix)
	}
	if n == 0 {
		_ = resp.Body.Close()
		if err == io.EOF {
			return errNoFirstByte
		}
		return err
	}
	var rest io.Reader = resp.Body
	if err == io.EOF {
		rest = bytes.NewReader(nil)
	} else if err != nil {
		rest = errorReader{err}
	}
	resp.Body = &prefixedBody{Reader: io.MultiReader(bytes.NewReader(prefix[:n]), rest), closer: resp.Body}
	return nil
}

// retryAttemptAttrs numbers the sends of a request under a retry policy, so
// the log shows which attempt on the target each record is. Without a
// policy the record keeps its established shape.
func retryAttemptAttrs(attrs []slog.Attr, attempts, try int) []slog.Attr {
	if attempts < 2 {
		return attrs
	}
	return append(attrs, slog.Int("attempt", try+1), slog.Int("max_attempts", attempts))
}

// targetRefusal is one target that could not express the request in its
// protocol: nothing was sent to it.
type targetRefusal struct{ provider, message string }

// refusalMessage is the 422 a client receives when no target accepted the
// request. One refusal keeps the encoder's own message; several name the
// first and the last, so the client sees why each end of the order refused.
func refusalMessage(refusals []targetRefusal) string {
	if len(refusals) == 1 {
		return refusals[0].message
	}
	first, last := refusals[0], refusals[len(refusals)-1]
	return "No target of this model accepted the request. First refusal (" + first.provider + "): " + first.message + "; last refusal (" + last.provider + "): " + last.message
}

// knownChatFields are the Chat Completions request members a refusal may
// name in the log. Anything else in a refusal message is client text.
var knownChatFields = map[string]bool{"logprobs": true, "top_logprobs": true, "n": true, "logit_bias": true, "store": true, "metadata": true,
	"service_tier": true, "prediction": true, "modalities": true, "audio": true, "web_search_options": true, "verbosity": true, "seed": true,
	"response_format": true, "functions": true, "function_call": true, "tools": true, "tool_choice": true, "stop": true, "temperature": true,
	"top_p": true, "presence_penalty": true, "frequency_penalty": true, "reasoning_effort": true, "max_tokens": true, "max_completion_tokens": true,
	"parallel_tool_calls": true, "user": true, "messages": true, "stream_options": true, "safety_identifier": true, "prompt_cache_key": true}

// refusedField is the Chat Completions member an encoder refusal starts
// with ("logprobs is not supported by ..."), or "" when the message names
// something else; only a known member name ever reaches the log.
func refusedField(message string) string {
	name, _, _ := strings.Cut(message, " ")
	if knownChatFields[name] {
		return name
	}
	return ""
}

// recordSkippedAttempt logs and traces a target the request skipped before
// any send, with the reason, so the attempt order stays visible. field is a
// known request member, never client text.
func (s *Server) recordSkippedAttempt(ctx context.Context, r *http.Request, provider, model, capability, reason, field string) {
	parent := telemetry.FromContext(ctx)
	attempt := parent.Child()
	now := time.Now()
	s.tracer.Record(telemetry.Span{Context: attempt, Name: "provider." + capability + ".skipped", Kind: 1, Started: now, Ended: now, RequestID: parent.RequestID, Provider: provider, Model: model})
	spanSkippedAttempt(ctx, attempt, provider, model, capability, reason)
	s.log.LogAttrs(r.Context(), slog.LevelInfo, "upstream_attempt_skipped", slog.String("request_id", parent.RequestID), slog.String("correlation_id", parent.RequestID), slog.String("trace_id", parent.TraceID), slog.String("span_id", attempt.SpanID), slog.String("parent_span_id", parent.SpanID), slog.String("provider", provider), slog.String("model", model), slog.String("capability", capability), slog.String("reason", reason), slog.String("field", field))
}
