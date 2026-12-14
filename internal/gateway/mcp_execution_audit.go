package gateway

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/telemetry"
)

// Durable MCP execution trail (mcp_execution_audit). Every
// authorized operation gets a record before anything is sent; a tool call is
// marked dispatched immediately before its upstream request and closed after
// it. Arguments, results, credentials and upstream session IDs never reach
// the record, only their sizes. The record, its route and its retention are
// the Enterprise module's (ee/mcpaudit); the MCP proxy calls it here.

// mcpSurfaceKey carries the client surface of an operation: the REST facade
// by default, the MCP ingress with its owned session.
type mcpSurfaceKey struct{}

type mcpSurface struct {
	Surface   string
	SessionID string
	// ProtocolVersion is the revision the ingress client spoke.
	ProtocolVersion string
	// Apps is whether the ingress client declared the MCP Apps extension
	// under a request whose decision on MCP Apps is on: it renders apps, so
	// it gets each tool's _meta.ui. What the server is told does not depend
	// on it (mcp_apps.go).
	Apps bool
	// AppOnly is whether app-only tools, and the resources only they name,
	// reach this client: a client that declared the extension, on its
	// server's own endpoint or on /v1/mcp with composed_app_only_tools:
	// allow.
	AppOnly bool
}

func mcpSurfaceOf(ctx context.Context) mcpSurface {
	if v, ok := ctx.Value(mcpSurfaceKey{}).(mcpSurface); ok {
		return v
	}
	return mcpSurface{Surface: "rest"}
}

type mcpAuditKey struct{}

// mcpAuditRecord is the open record of one operation. A nil record means the
// trail is off (or optional and unavailable): every method is then a no-op.
type mcpAuditRecord struct{ rec eehooks.MCPExecutionRecord }

func (a *mcpAuditRecord) setUpstreamProtocol(version string) {
	if a != nil {
		a.rec.SetUpstreamProtocol(version)
	}
}

func mcpAuditFrom(ctx context.Context) *mcpAuditRecord {
	rec, _ := ctx.Value(mcpAuditKey{}).(*mcpAuditRecord)
	return rec
}

// dispatch records that the call is about to be sent. When it cannot be
// written the call must not be sent: a later reader could not tell it
// happened.
func (a *mcpAuditRecord) dispatch(ctx context.Context, schemaSHA256 string) error {
	if a == nil {
		return nil
	}
	return a.rec.Dispatch(ctx, schemaSHA256)
}

func (a *mcpAuditRecord) setCredential(source string) {
	if a != nil {
		a.rec.SetCredential(source)
	}
}

func (a *mcpAuditRecord) setSubject(issuer, subject string) {
	if a != nil {
		a.rec.SetSubject(issuer, subject)
	}
}

func (a *mcpAuditRecord) setToolError(isError bool) {
	if a != nil {
		a.rec.SetToolError(isError)
	}
}

// finish closes the record from what the operation answered.
func (a *mcpAuditRecord) finish(ctx context.Context, w *mcpAuditWriter) {
	if a != nil {
		a.rec.Finish(ctx, w.status, w.bytes, w.code)
	}
}

// beginMCPAudit opens the record of an authorized operation. It returns the
// request to continue with (carrying the record) and false when it already
// answered: a refused duplicate, or an unavailable required trail.
func (s *Server) beginMCPAudit(w http.ResponseWriter, r *http.Request, k *config.Key, trust *config.MCPExecutionServer, operation, tool string, argsBytes int) (*http.Request, *mcpAuditRecord, bool) {
	if eehooks.BeginMCPExecution == nil || !s.current(r).Features["mcp_execution_audit"] || s.store == nil {
		// The header is ignored, and not validated, while the trail is off.
		return r, nil, true
	}
	surface := mcpSurfaceOf(r.Context())
	opened, ok := eehooks.BeginMCPExecution(serverHost{s}, w, r, eehooks.MCPExecutionStart{Key: k, Server: trust, Operation: operation, Tool: tool, ArgumentsBytes: argsBytes, Surface: surface.Surface, SessionID: surface.SessionID, ProtocolVersion: surface.ProtocolVersion, TraceID: telemetry.FromContext(r.Context()).TraceID})
	if !ok || opened == nil {
		return r, nil, ok
	}
	rec := &mcpAuditRecord{rec: opened}
	return r.WithContext(context.WithValue(r.Context(), mcpAuditKey{}, rec)), rec, true
}

// mcpAuditWriter captures the status, problem code and size of the response
// the operation writes, without reading its body.
type mcpAuditWriter struct {
	http.ResponseWriter
	status int
	bytes  int
	code   string
}

func (w *mcpAuditWriter) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
	// gateway:problem-logged transparent capture wrapper; the MCP handler that called WriteHeader owns the failure
	w.ResponseWriter.WriteHeader(status)
}

func (w *mcpAuditWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	n, err := w.ResponseWriter.Write(b)
	w.bytes += n
	return n, err
}

func (w *mcpAuditWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// mcpToolErrorOf reads the isError flag of a bounded tools/call result.
func mcpToolErrorOf(result json.RawMessage) (bool, bool) {
	var envelope struct {
		IsError *bool `json:"isError"`
	}
	if json.Unmarshal(result, &envelope) != nil {
		return false, false
	}
	return envelope.IsError != nil && *envelope.IsError, true
}
