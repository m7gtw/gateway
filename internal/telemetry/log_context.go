package telemetry

import (
	"context"
	"log/slog"
)

// Correlation fields the ContextHandler adds to every record logged with a
// request context. They are the same names the request log line uses, so a
// search by any one of them finds the whole journey.
const (
	LogRequestID    = "request_id"
	LogTraceID      = "trace_id"
	LogSpanID       = "span_id"
	LogKeyID        = "key_id"
	LogPrincipal    = "principal"
	LogTeam         = "team"
	LogOrganization = "organization_id"
	LogProject      = "project_id"
	LogKeyCreator   = "created_by"
	LogOwnerKind    = "owner_kind"
	LogOwnerID      = "owner_id"
)

// ContextHandler adds the request ID, trace ID and span ID of the span in
// the record's context (see ContextWithSpan) to every record, so a log
// written with InfoContext/ErrorContext on a request path is correlatable
// without each call site repeating the IDs. A field the record or the
// logger already carries is kept as is: a caller that logs a derived span
// (an upstream attempt) keeps its own span_id. A context without a span
// (startup, background workers) adds nothing.
type ContextHandler struct {
	inner slog.Handler
	// bound is what WithAttrs already attached, so it is not added twice.
	bound map[string]bool
}

// NewContextHandler wraps inner; wrapping a ContextHandler again returns it.
func NewContextHandler(inner slog.Handler) slog.Handler {
	if h, ok := inner.(*ContextHandler); ok {
		return h
	}
	return &ContextHandler{inner: inner}
}

// WithContextLogger returns log with a ContextHandler, or the default
// logger's when log is nil.
func WithContextLogger(log *slog.Logger) *slog.Logger {
	if log == nil {
		log = slog.Default()
	}
	if _, ok := log.Handler().(*ContextHandler); ok {
		return log
	}
	return slog.New(NewContextHandler(log.Handler()))
}

func (h *ContextHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.inner.Enabled(ctx, level)
}

func (h *ContextHandler) Handle(ctx context.Context, r slog.Record) error {
	if ctx == nil {
		return h.inner.Handle(ctx, r)
	}
	span := FromContext(ctx)
	if span.RequestID == "" && span.TraceID == "" {
		return h.inner.Handle(ctx, r)
	}
	// Flags instead of a set: this runs for every record on the request
	// path, and the call sites that log the most already carry every ID,
	// so nothing is added and the record is not copied.
	var hasRequest, hasTrace, hasSpan, hasKey, hasPrincipal, hasTeam, hasOrganization bool
	var hasProject, hasCreator, hasOwnerKind, hasOwnerID bool
	r.Attrs(func(a slog.Attr) bool {
		switch a.Key {
		case LogRequestID:
			hasRequest = true
		case LogTraceID:
			hasTrace = true
		case LogSpanID:
			hasSpan = true
		case LogKeyID:
			hasKey = true
		case LogPrincipal:
			hasPrincipal = true
		case LogTeam:
			hasTeam = true
		case LogOrganization:
			hasOrganization = true
		case LogProject:
			hasProject = true
		case LogKeyCreator:
			hasCreator = true
		case LogOwnerKind:
			hasOwnerKind = true
		case LogOwnerID:
			hasOwnerID = true
		}
		return true
	})
	var extra [11]slog.Attr
	n := 0
	add := func(key, value string, present bool) {
		if value != "" && !present && !h.bound[key] {
			extra[n] = slog.String(key, value)
			n++
		}
	}
	add(LogRequestID, span.RequestID, hasRequest)
	add(LogTraceID, span.TraceID, hasTrace)
	add(LogSpanID, span.SpanID, hasSpan)
	// The identity hierarchy, once authentication resolved it, so every
	// line of a request joins key, principal, team and organization.
	if id := span.Identity; id != nil {
		add(LogKeyID, id.KeyID, hasKey)
		add(LogPrincipal, id.Principal, hasPrincipal)
		add(LogTeam, id.Team, hasTeam)
		add(LogOrganization, id.Organization, hasOrganization)
		add(LogProject, id.ProjectID, hasProject)
		add(LogKeyCreator, id.KeyCreatedBy, hasCreator)
		add(LogOwnerKind, id.OwnerKind, hasOwnerKind)
		add(LogOwnerID, id.OwnerID, hasOwnerID)
	}
	if n == 0 {
		return h.inner.Handle(ctx, r)
	}
	r = r.Clone()
	r.AddAttrs(extra[:n]...)
	return h.inner.Handle(ctx, r)
}

func (h *ContextHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	bound := make(map[string]bool, len(h.bound)+len(attrs))
	for k := range h.bound {
		bound[k] = true
	}
	for _, a := range attrs {
		bound[a.Key] = true
	}
	return &ContextHandler{inner: h.inner.WithAttrs(attrs), bound: bound}
}

func (h *ContextHandler) WithGroup(name string) slog.Handler {
	return &ContextHandler{inner: h.inner.WithGroup(name), bound: h.bound}
}
