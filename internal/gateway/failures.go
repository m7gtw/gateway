package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"

	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/telemetry"
)

// errNoStorage is the cause logged when a route that needs the database runs
// on a gateway configured without one.
var errNoStorage = evaltypes.ErrNoStorage

// errNoUsageContext is the cause logged when a handler runs without the
// per-request state the root handler installs (a wiring defect).
var errNoUsageContext = errors.New("request usage state missing")

// requestIDOf is the one way to read the current request ID: the root handler
// puts it on the request span, together with the trace. The X-Request-Id
// response header carries the same value to the client.
func requestIDOf(r *http.Request) string {
	if r == nil {
		return ""
	}
	return requestIDFrom(r.Context())
}

// requestIDFrom is requestIDOf for code that only holds the context.
func requestIDFrom(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	return telemetry.FromContext(ctx).RequestID
}

// clientCanceled says that the request failed because its caller went away:
// the client disconnected, or the batch or run that issued an internal call
// was cancelled. That is not a failure of the gateway nor of the provider. A
// deadline the gateway set is not a cancellation and stays a 5xx.
func clientCanceled(ctx context.Context) bool {
	// A cancellation whose cause is a deadline (a lingering stream context
	// relays its parent's end as a cause) is not the client's.
	return ctx != nil && errors.Is(ctx.Err(), context.Canceled) && !stoppedByPanic(ctx) && clockCause(ctx) == nil && !errors.Is(context.Cause(ctx), context.DeadlineExceeded)
}

// fail answers a request the gateway could not serve and logs the cause once,
// with the request's correlation fields (the context handler adds them).
// 5xx is logged at Error, anything lower at Warn. A failure caused by the
// client going away is logged at Info and recorded as 499. The log carries
// the error and the route pattern only: never a payload, header or secret.
// Callers whose lower layer already logged the cause use problem instead.
func (s *Server) fail(w http.ResponseWriter, r *http.Request, status int, code, detail string, err error) {
	s.failAs(w, r, "request_failed", status, code, detail, err)
}

// failAs is fail with a specific event name, for call sites whose log name
// is already searched for (dashboards, runbooks).
func (s *Server) failAs(w http.ResponseWriter, r *http.Request, event string, status int, code, detail string, err error, extra ...slog.Attr) {
	s.failWith(w, r.Context(), r.Pattern, event, status, code, detail, err, extra...)
}

// failCtx is fail for helpers that hold the request's context but not the
// request (mutation helpers shared by several handlers).
func (s *Server) failCtx(w http.ResponseWriter, ctx context.Context, status int, code, detail string, err error) {
	s.failWith(w, ctx, "", "request_failed", status, code, detail, err)
}

func (s *Server) failWith(w http.ResponseWriter, ctx context.Context, route, event string, status int, code, detail string, err error, extra ...slog.Attr) {
	if stoppedByPanic(ctx) {
		// gateway:problem-policy operator emergency stop intentionally refuses new work
		problem(w, http.StatusServiceUnavailable, "gateway_panic", "The gateway is stopped by an administrator")
		return
	}
	if err != nil && clientCanceled(ctx) {
		s.clientClosedCtx(w, ctx, code, err)
		return
	}
	level := slog.LevelWarn
	if status >= 500 {
		level = slog.LevelError
	}
	attrs := make([]slog.Attr, 0, len(extra)+4)
	for _, attr := range extra {
		switch attr.Key {
		case "", "status", "code", "route", "error", "request_id", "trace_id", "span_id":
			continue // owned by the failure boundary and request context
		}
		attrs = append(attrs, attr)
	}
	attrs = append(attrs, slog.Int("status", status), slog.String("code", code))
	if route != "" {
		attrs = append(attrs, slog.String("route", route))
	}
	if err != nil {
		attrs = append(attrs, slog.Any("error", err))
	}
	s.log.LogAttrs(ctx, level, event, attrs...)
	// gateway:problem-logged failWith emits the contextual failure cause immediately before serialization
	problem(w, status, code, detail)
}

// logRemoteResponse records only finite HTTP failure metadata. Provider/agent
// error bodies and headers are deliberately not inspected for logging.
func (s *Server) logRemoteResponse(ctx context.Context, event, kind, id string, status int, upstreamStatus ...int) {
	if status < 400 {
		return
	}
	level := slog.LevelWarn
	if status >= 500 {
		level = slog.LevelError
	}
	original := status
	if len(upstreamStatus) != 0 {
		original = upstreamStatus[0]
	}
	s.log.LogAttrs(ctx, level, event,
		slog.String(kind, id), slog.Int("status", status), slog.Int("upstream_status", original),
		slog.String("code", "upstream_http_error"),
		slog.String("error", fmt.Sprintf("remote service returned HTTP %d", status)))
}

// clientClosed records a request abandoned by its caller: Info, not Error,
// and 499, not the 5xx the failure would otherwise have produced.
func (s *Server) clientClosed(w http.ResponseWriter, r *http.Request, code string, err error) {
	s.clientClosedCtx(w, r.Context(), code, err)
}

func (s *Server) clientClosedCtx(w http.ResponseWriter, ctx context.Context, code string, err error) {
	attrs := []slog.Attr{slog.String("code", code)}
	if err != nil {
		attrs = append(attrs, slog.Any("error", err))
	}
	s.log.LogAttrs(ctx, slog.LevelInfo, "client_closed_request", attrs...)
	// gateway:problem-client client cancellation records only the bounded 499 status
	problem(w, corekit.StatusClientClosedRequest, "client_closed_request", "The client closed the request")
}

// upstreamCause describes a transport error to a provider without the parts
// of the URL that can carry a credential or client data: user info, query
// and fragment are dropped (some providers take the API key as a query
// parameter). The scheme, host and path stay, since they name the target.
func upstreamCause(err error) string {
	if err == nil {
		return ""
	}
	var proxyPrivate *providerProxyTransportError
	if errors.As(err, &proxyPrivate) {
		return proxyPrivate.Error()
	}
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		// The cause may itself quote a URL (a transport or proxy error).
		return fmt.Sprintf("%s %s: %s", urlErr.Op, redactedURL(urlErr.URL), upstreamCause(urlErr.Err))
	}
	return err.Error()
}

func redactedURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return "<invalid url>"
	}
	u.User, u.RawQuery, u.ForceQuery, u.Fragment, u.RawFragment = nil, "", false, "", ""
	return u.String()
}

// upstreamFailed answers a transport failure to a provider and logs its cause
// once, naming the provider. Paths that already logged the attempt with its
// cause (chat, Gemini, operations) answer with writeUpstreamProblem.
func (s *Server) upstreamFailed(w http.ResponseWriter, r *http.Request, ctx context.Context, provider string, err error) {
	if providerNotSent(err) && ctx.Err() == nil {
		s.log.InfoContext(ctx, "provider_credential_selection", "provider", provider, "credential_id", "", "result", "unavailable")
		// gateway:problem-policy named credential selection is unavailable before transport; no paid send
		writeUpstreamProblem(w, ctx, err)
		return
	}

	status := upstreamErrorStatus(ctx, err)
	level := slog.LevelError
	if status == corekit.StatusClientClosedRequest || stoppedByPanic(ctx) {
		level = slog.LevelInfo
	}
	s.log.LogAttrs(r.Context(), level, "upstream_transport_failure", slog.String("provider", provider), slog.Int("status", status), slog.String("error", upstreamCause(err)))
	// gateway:problem-logged upstream_transport_failure records this contextual transport cause immediately above
	writeUpstreamProblem(w, ctx, err)
}

// logAttemptFailure logs one failed attempt to a provider with its cause,
// on the paths that may fall back to the next target: the final answer is
// then written by writeUpstreamProblem, without a second log. A caller that
// went away is Info, not a provider fault.
func (s *Server) logAttemptFailure(ctx context.Context, provider, model string, err error) {
	level := slog.LevelWarn
	if clientCanceled(ctx) || stoppedByPanic(ctx) {
		level = slog.LevelInfo
	}
	s.log.LogAttrs(ctx, level, "upstream transport failure", slog.String("provider", provider), slog.String("model", model), slog.String("result", upstreamResult(ctx)), slog.String("error", upstreamCause(err)))
}

// errTranslatorPanic ends a translated stream whose translator panicked.
var errTranslatorPanic = errors.New("stream translator failed")

// translateInBackground runs a stream translator (provider events in, OpenAI
// chunks out through the pipe) in its own goroutine. A panic there, on an
// event shape nobody anticipated, would kill the whole process: net/http
// only recovers the handler's goroutine. It becomes an error on the pipe
// instead, so the client sees a cut stream, and the panic is logged with
// its stack. The upstream body is closed whatever happens.
// providerStreamError is an error event a provider sent after the first
// byte. Its message and kind reach the client (F-014); a cut connection
// gets the generic interruption instead.
type providerStreamError struct {
	base          error
	kind, message string
}

func (e *providerStreamError) Error() string { return e.base.Error() + ": " + e.kind }
func (e *providerStreamError) Unwrap() error { return e.base }

// providerError reads the type and message of a provider error event.
func providerError(base error, kind, message string) error {
	if len(message) > 512 {
		message = message[:512]
	}
	if message == "" {
		message = "The provider reported an error during the stream"
	}
	if kind == "" {
		kind = "provider_error"
	}
	return &providerStreamError{base: base, kind: kind, message: message}
}

// chunk is the error as an in-band Chat Completions chunk.
func (e *providerStreamError) chunk() []byte {
	b, _ := json.Marshal(map[string]any{"error": map[string]any{"message": e.message, "type": e.kind, "param": nil, "code": e.kind}})
	return append(append([]byte("\n\ndata: "), b...), "\n\n"...)
}

// streamErrorReported wraps a translator error once the client already got
// an in-band error event for it, so the relay does not add a second one.
type streamErrorReported struct{ err error }

func (e streamErrorReported) Error() string { return e.err.Error() }
func (e streamErrorReported) Unwrap() error { return e.err }

// translateChatInBackground is translateInBackground for translators that
// write Chat Completions chunks. A failure after the first byte (a provider
// error event, a cut connection, a missing end marker) ends the stream with
// an in-band error chunk, as OpenAI does, and no [DONE]: an SDK raises
// instead of returning a silently truncated answer (F-001).
func translateChatInBackground(upstream io.Closer, writer *io.PipeWriter, name string, translate func() error) {
	translateInBackground(upstream, writer, name, func() error {
		err := translate()
		if err == nil || errors.Is(err, io.ErrClosedPipe) {
			return err
		}
		event := streamInterruption("chat")
		var provider *providerStreamError
		if errors.As(err, &provider) {
			event = provider.chunk()
		}
		if _, writeErr := writer.Write(event); writeErr != nil {
			return err
		}
		return streamErrorReported{err}
	})
}

func translateInBackground(upstream io.Closer, writer *io.PipeWriter, name string, translate func() error) {
	go func() {
		err := errTranslatorPanic
		defer func() {
			if p := recover(); p != nil {
				slog.Default().Error("stream_translator_panic", "translator", name, "error", fmt.Sprint(p), "stack", corekit.PanicStack())
			}
			_ = upstream.Close()
			_ = writer.CloseWithError(err)
		}()
		err = translate()
	}()
}
