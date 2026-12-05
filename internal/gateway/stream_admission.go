package gateway

import (
	"errors"
	"io"
	"log/slog"
	"net/http"

	"github.com/m7gtw/gateway/internal/telemetry"
)

func (s *Server) copyInferenceStream(w http.ResponseWriter, r *http.Request, source io.Reader, profile string) {
	s.copyInferenceStreamFiltered(w, r, source, profile, nil)
}

// copyInferenceStreamFiltered relays a stream whose injected usage
// the filter keeps from the client. A filter is only built while
// stream_usage is on, since only the observer below can meter the usage.
func (s *Server) copyInferenceStreamFiltered(w http.ResponseWriter, r *http.Request, source io.Reader, profile string, filter *usageChunkFilter) {
	s.copyInferenceStreamGuarded(w, r, source, profile, filter, nil)
}

// copyInferenceStreamGuarded is copyInferenceStreamFiltered with the
// streaming output guardrails between the observer and the client.
// The guard needs the observed path: the observer reads every provider byte,
// so the usage stays exact when the guard ends the stream.
func (s *Server) copyInferenceStreamGuarded(w http.ResponseWriter, r *http.Request, source io.Reader, profile string, filter *usageChunkFilter, guard *streamGuard) {
	defer guard.finish()
	observed := s.current(r).Features["stream_usage"] || guard != nil
	if guard != nil {
		reserveStreamBuffer(r.Context(), guard.reservation())
	}
	if observed {
		reserveStreamBuffer(r.Context(), 2*streamUsageMaxEventBytes)
		if filter != nil {
			// The held event and the output of one read.
			reserveStreamBuffer(r.Context(), 2*streamUsageMaxEventBytes)
		}
	} else {
		filter = nil
	}
	s.relayingStream(r)
	provider := ""
	if u := usageFor(r); u != nil {
		provider = u.provider
	}
	if !observed {
		// An unobserved stream is never read past its client.
		clientLingerFrom(r.Context()).disarm()
		c := copyStreamClocked(w, source, r.Context())
		if durableStreamComplete(r) && winningClock(c.readErr) != nil {
			c.readErr = nil
		}
		if !durableStreamComplete(r) {
			noteTimeout(r.Context(), c.readErr)
		}
		noteTimeout(r.Context(), c.writeErr)
		stopCut := stoppedByPanic(r.Context()) && winningClock(c.readErr) == nil && winningClock(c.writeErr) == nil && !durableStreamComplete(r)
		if stopCut && c.readErr == nil && c.writeErr == nil {
			c.readErr = errGatewayStopped
		}
		s.logStreamCopy(r, provider, c)
		if stopCut && c.writeErr == nil {
			panic(http.ErrAbortHandler)
		}
		reportStreamInterruption(w, r, profile, c.readErr)
		return
	}
	var quota *quotaRequest
	if u := usageFor(r); u != nil {
		quota = u.quota
	}
	var valuation *valuationAttempt
	if u := usageFor(r); u != nil && u.meter == nil {
		// A translated stream is valued from its adapter's meter.
		valuation = u.valuation
	}
	var chain streamFilter
	if filter != nil {
		chain = filter
	}
	if guard != nil {
		if chain != nil {
			chain = &filterChain{first: chain, second: guard}
		} else {
			chain = guard
		}
	}
	// The in-band cost holds the final usage event last, after
	// the guard released it, until the provider's end is measured.
	var costTail *costTailFilter
	if c := s.current(r); streamCostWanted(c, r) {
		costTail = newCostTailFilter(profile, func(result streamUsageResult, observed *valuationAttempt) (string, bool) {
			return streamCostFor(c, usageFor(r), result, observed)
		})
	}
	if costTail != nil {
		reserveStreamBuffer(r.Context(), streamCostHoldBytes)
		if chain != nil {
			chain = &filterChain{first: chain, second: costTail}
		} else {
			chain = costTail
		}
	}
	result := copyStreamFiltered(r.Context(), w, source, profile, valuation, chain, quota)
	if result.Termination == "" && !durableStreamComplete(r) {
		noteTimeout(r.Context(), result.readErr)
	}
	// A delivered terminal event (even one without counters), or the existing
	// durable proof of the provider's end, survives a later stop. A failed
	// client write is still failed delivery, never proof of completion.
	// A stream read to its end after its client left is measured,
	// and its delivery still failed.
	writeFailed := result.Status == "client_write_error" || result.clientGone
	terminalDelivered := result.Termination != "" && !writeFailed
	stopCut := stoppedByPanic(r.Context()) && winningClock(result.readErr) == nil && !terminalDelivered && !durableStreamComplete(r)
	// The request event tells a cut answer from a complete one.
	switch {
	case guard.ended() && !writeFailed:
		// The output guardrails ended the answer.
		noteStreamCut(r, "gateway")
	case writeFailed:
		noteStreamCut(r, "client")
	case stopCut:
		noteStreamCut(r, "gateway")
	case !terminalDelivered && !durableStreamComplete(r) && result.readErr != nil:
		if winningClock(result.readErr) == nil && clientCanceled(r.Context()) {
			noteStreamCut(r, "client")
		} else {
			noteStreamCut(r, "provider")
		}
	}
	// A guard that ended the stream already sent its error event.
	if !stopCut && !terminalDelivered && !durableStreamComplete(r) && !guard.ended() {
		reportStreamInterruption(w, r, profile, result.readErr)
	}
	if usage := usageFor(r); usage != nil {
		usage.genai = result.genai
		if result.toolCalls != nil {
			usage.tools.called = result.toolCalls
		}
	}
	if result.Status == "reported" {
		if usage := usageFor(r); usage != nil {
			usage.inputTokens = result.InputTokens
			usage.outputTokens = result.OutputTokens
			usage.cachedInput = result.CachedInputTokens
			usage.reasoningTokens, usage.cacheWriteTokens = result.reasoning, result.cacheWrite
			usage.serviceTier = result.ServiceTier
		}
	}
	trace := telemetry.FromContext(r.Context())
	// A stream the provider cut short is a provider fault worth a warning;
	// the client leaving, or a clean end, is ordinary.
	level := slog.LevelInfo
	if result.Status == "read_error" && !clientCanceled(r.Context()) && !stoppedByPanic(r.Context()) {
		level = slog.LevelWarn
	}
	termination := result.Termination
	if stopCut {
		termination = "gateway_panic"
	}
	var timeoutAttr slog.Attr
	if u := usageFor(r); u != nil && u.timeoutKind != "" {
		timeoutAttr = slog.String("timeout_kind", u.timeoutKind)
	}
	// An injected usage is named, with what the client was spared,
	// so a measured stream the client asked nothing of is explainable.
	var injectedAttr slog.Attr
	if filter != nil {
		injectedAttr = slog.Group("usage_injected", slog.Int("chunks_removed", filter.dropped), slog.Int("members_removed", filter.stripped))
	}
	// A stream read past its client says so, with the bytes read
	// after the client left, so a settled cut answer is explainable.
	var drainedAttr slog.Attr
	if result.clientGone {
		drainedAttr = slog.Group("after_client_disconnect", slog.Int64("bytes_read", result.drained), slog.Bool("measured", result.Status == "reported"))
	}
	s.log.Log(r.Context(), level, "stream_usage", "request_id", trace.RequestID, "trace_id", trace.TraceID, "provider", provider, "profile", result.Profile, "measurement", result.Status, "termination", termination, timeoutAttr, injectedAttr, drainedAttr, streamSettleAttr(r))
	// The status/body already started: net/http must reset/close the stream,
	// not turn an administrative cut into a clean EOF or provider error frame.
	// A client write failure already has its transport/durable failure path.
	if stopCut && !writeFailed {
		panic(http.ErrAbortHandler)
	}
}

// This existing proof concerns the provider's end, not client delivery. It
// only prevents a late stop from revoking a finished receipt's known outcome;
// write failures keep their separate incomplete-delivery semantics above.
func durableStreamComplete(r *http.Request) bool {
	u := usageFor(r)
	return u != nil && u.durable != nil && u.durable.complete()
}

// streamInterruptionMessage is what a client reads when the provider stream
// stops before its end; the cause stays in the gateway log.
const streamInterruptionMessage = "The provider stream was interrupted before the answer was complete"

// streamInterruption is the terminal error event of a stream profile, in
// that dialect's own shape. It starts with a blank line so a provider event
// cut in the middle cannot swallow it.
func streamInterruption(profile string) []byte {
	switch profile {
	case "chat":
		return []byte("\n\ndata: {\"error\":{\"message\":\"" + streamInterruptionMessage + "\",\"type\":\"server_error\",\"param\":null,\"code\":\"stream_interrupted\"}}\n\n")
	case "messages":
		return []byte("\n\nevent: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"api_error\",\"message\":\"" + streamInterruptionMessage + "\"}}\n\n")
	case "responses":
		return []byte("\n\nevent: error\ndata: {\"type\":\"error\",\"code\":\"stream_interrupted\",\"message\":\"" + streamInterruptionMessage + "\",\"param\":null}\n\n")
	case "generate_content":
		return []byte("\n\ndata: {\"error\":{\"code\":502,\"message\":\"" + streamInterruptionMessage + "\",\"status\":\"UNAVAILABLE\"}}\n\n")
	}
	return nil
}

// reportStreamInterruption ends a stream the provider broke (a cut
// connection, a translator failure, the gateway's own deadline) with the
// client dialect's error event, unless the client left or a translator
// already sent one: a truncated answer never ends like a complete one
// (F-002).
func reportStreamInterruption(w http.ResponseWriter, r *http.Request, profile string, readErr error) {
	var reported streamErrorReported
	if readErr == nil || winningClock(readErr) == nil && (clientCanceled(r.Context()) || stoppedByPanic(r.Context())) || errors.As(readErr, &reported) {
		return
	}
	event := streamInterruption(profile)
	if event == nil {
		return
	}
	if _, err := newWriteStall(w, r.Context()).write(w, event); err != nil {
		panic(http.ErrAbortHandler)
	}
}

// Bounds are shared with the actual scanner/frame checks, so reservations do
// not drift from the retained translator buffers.
const (
	translatorLineLimit   = 8 << 20
	ociLineLimit          = 1 << 20
	eventStreamFrameLimit = 16 << 20
)

func reserveTranslatorBuffer(resp *http.Response, n int64) {
	if resp != nil && resp.Request != nil {
		reserveStreamBuffer(resp.Request.Context(), 2*n)
	}
}
