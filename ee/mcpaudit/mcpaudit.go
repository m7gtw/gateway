// Package mcpaudit is the Enterprise durable MCP execution trail
// (mcp_execution_audit), under the m7gtw Enterprise License.
//
// Every authorized operation gets a record before anything is sent; a tool
// call is marked dispatched immediately before its upstream request and
// closed after it. Arguments, results, credentials and upstream session IDs
// never reach the record, only their sizes. The MCP proxy of the gateway
// opens and closes the record through eehooks.
package mcpaudit

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/store"
)

const flag = "mcp_execution_audit"

var errNoStorage = errors.New("no database configured")

type module struct{ h eehooks.MCPAuditHost }

func init() {
	eehooks.MCPAuditRoutes = append(eehooks.MCPAuditRoutes, eehooks.MCPAuditRoute{
		Pattern: "GET /api/admin/mcp/executions",
		Handler: func(h eehooks.MCPAuditHost) http.HandlerFunc { return (&module{h: h}).listExecutions },
	})
	eehooks.BeginMCPExecution = func(h eehooks.MCPAuditHost, w http.ResponseWriter, r *http.Request, start eehooks.MCPExecutionStart) (eehooks.MCPExecutionRecord, bool) {
		return (&module{h: h}).begin(w, r, start)
	}
}

// record is the open record of one operation.
type record struct {
	m           *module
	id          string
	requestID   string
	call        bool
	sent        bool
	credential  string
	toolError   *bool
	dispatchErr error
	// subjectIssuer/subject name the end user of a delegated call.
	subjectIssuer, subject string
	// upstreamProtocol is the revision negotiated with the server.
	upstreamProtocol string
}

func (a *record) SetUpstreamProtocol(version string) {
	if version == config.MCPProtocolLegacy || version == config.MCPProtocolModern {
		a.upstreamProtocol = version
	}
}

// Dispatch records that the call is about to be sent. When it cannot be
// written the call must not be sent: a later reader could not tell it
// happened.
func (a *record) Dispatch(ctx context.Context, schemaSHA256 string) error {
	if !a.call {
		return nil
	}
	write, cancel := a.m.h.AdmissionStepContext(context.WithoutCancel(ctx), "mcp_audit_dispatch", 2*time.Second)
	defer cancel()
	if err := a.m.h.Store().DispatchMCPExecution(write, a.id, schemaSHA256); err != nil {
		a.dispatchErr = err
		return err
	}
	a.sent = true
	return nil
}

func (a *record) SetCredential(source string) { a.credential = source }

func (a *record) SetSubject(issuer, subject string) {
	if len(issuer) <= 2048 && len(subject) <= 256 {
		a.subjectIssuer, a.subject = issuer, subject
	}
}

func (a *record) SetToolError(isError bool) { a.toolError = &isError }

// idempotencyKey validates the optional Idempotency-Key of a call.
func idempotencyKey(r *http.Request) (string, bool) {
	raw := r.Header.Get("Idempotency-Key")
	if raw == "" {
		return "", true
	}
	if len(r.Header.Values("Idempotency-Key")) != 1 || len(raw) > 128 {
		return "", false
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] < 0x21 || raw[i] > 0x7e {
			return "", false
		}
	}
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:]), true
}

func serverKind(trust *config.MCPExecutionServer) string {
	switch {
	case trust.Kind == "openapi":
		return "openapi"
	case trust.Kind == config.MCPKindGateway:
		return "gateway"
	case trust.Managed:
		return "managed"
	}
	return "boot"
}

func validTraceHex(v string) bool {
	if len(v) != 32 {
		return false
	}
	_, err := hex.DecodeString(v)
	return err == nil && strings.ToLower(v) == v
}

// begin opens the record of an authorized operation; ok is false when it
// already answered: a refused duplicate, or an unavailable required trail.
func (m *module) begin(w http.ResponseWriter, r *http.Request, start eehooks.MCPExecutionStart) (eehooks.MCPExecutionRecord, bool) {
	c := m.h.Config(r)
	k, trust := start.Key, start.Server
	idempotency := ""
	call := start.Operation == "tools/call"
	if call {
		var valid bool
		if idempotency, valid = idempotencyKey(r); !valid {
			m.h.Problem(w, 400, "invalid_idempotency_key", "Idempotency-Key must be one header of 1-128 visible ASCII characters")
			return nil, false
		}
	}
	e := store.MCPExecution{RequestID: m.h.RequestID(r), TraceID: start.TraceID, Surface: start.Surface, SessionID: start.SessionID, Operation: start.Operation, ServerID: trust.ID, ServerKind: serverKind(trust), KeyID: k.ID, TeamID: k.Team, CredentialSource: "none", ArgumentsBytes: start.ArgumentsBytes}
	if start.ProtocolVersion == config.MCPProtocolLegacy || start.ProtocolVersion == config.MCPProtocolModern {
		e.ProtocolVersion = start.ProtocolVersion
	}
	if !validTraceHex(e.TraceID) {
		e.TraceID = ""
	}
	if call {
		e.ToolName = start.Tool
	} else {
		idempotency = ""
	}
	if k.Owner != nil && k.Owner.Kind == config.OwnerKindUser {
		e.UserID = k.Owner.ID
	}
	ctx, cancel := m.h.AdmissionStepContext(context.WithoutCancel(r.Context()), "mcp_audit_begin", 2*time.Second)
	defer cancel()
	opened, err := m.h.Store().BeginMCPExecution(ctx, e, idempotency)
	switch {
	case errors.Is(err, store.ErrMCPCallAttempted):
		w.Header().Set("X-MCP-Execution-Id", opened.ID)
		// gateway:problem-client a repeated idempotency key is refused so an uncertain call is never sent twice
		m.h.Problem(w, 409, "mcp_call_already_attempted", "A call with this Idempotency-Key was already attempted (state "+opened.State+"); it was not sent again")
		return nil, false
	case err != nil && (idempotency != "" || c.MCPExecution.Audit.Required()):
		// An idempotent call is never sent without its record: the record
		// is what proves the key was not used before.
		m.h.Fail(w, r, 503, "mcp_audit_unavailable", "The MCP execution record could not be written; nothing was sent", err)
		return nil, false
	case err != nil:
		m.h.Log().WarnContext(r.Context(), "mcp_audit_record_skipped", "request_id", m.h.RequestID(r), "server_id", trust.ID, "error", "execution record unavailable; require_record is false")
		return nil, true
	}
	w.Header().Set("X-MCP-Execution-Id", opened.ID)
	return &record{m: m, id: opened.ID, requestID: m.h.RequestID(r), call: call}, true
}

// Finish closes the record from what the operation answered. A sent call
// that did not succeed is uncertain unless the upstream refused the
// credential, which proves the tool did not run.
func (a *record) Finish(ctx context.Context, status, bytes int, code string) {
	if status == 0 {
		status = corekit.StatusClientClosedRequest
	}
	o := store.MCPExecutionOutcome{HTTPStatus: status, ErrorCode: code, ToolError: a.toolError, SubjectIssuer: a.subjectIssuer, Subject: a.subject, UpstreamProtocolVersion: a.upstreamProtocol}
	if len(o.ErrorCode) > 64 || strings.Trim(o.ErrorCode, "abcdefghijklmnopqrstuvwxyz0123456789_") != "" {
		o.ErrorCode = ""
	}
	if status < 100 || status > 599 {
		o.HTTPStatus = 0
	}
	switch {
	case status == http.StatusOK:
		o.State = "succeeded"
		size := bytes
		o.ResultBytes = &size
	case a.sent && code == "mcp_upstream_unauthorized":
		o.State = "failed"
	case a.sent:
		o.State = "uncertain"
	case a.call:
		o.State = "refused"
	default:
		o.State = "failed"
	}
	write, cancel := a.m.h.AdmissionStepContext(context.WithoutCancel(ctx), "mcp_audit_finish", 2*time.Second)
	defer cancel()
	if err := a.m.h.Store().FinishMCPExecutionWith(write, a.id, o, a.credential); err != nil {
		// The record stays open; readers see a dispatched call as uncertain.
		a.m.h.Log().ErrorContext(ctx, "mcp_audit_finish_failed", "request_id", a.requestID, "execution_id", a.id, "error", "execution record could not be closed")
	}
	a.m.prune()
}

var lastPrune atomic.Int64

// prune deletes one bounded batch past retention at most every ten minutes
// per process, after the operation answered.
func (m *module) prune() {
	now := time.Now().Unix()
	last := lastPrune.Load()
	if now-last < 600 || !lastPrune.CompareAndSwap(last, now) {
		return
	}
	days := m.h.Base().MCPExecution.Audit.Effective().RetentionDays
	db, log := m.h.Store(), m.h.Log()
	chained := m.h.Running().Features["mcp_execution_chain"]
	// One bounded batch in the background: the answer and its admission
	// slot never wait for retention.
	go func() {
		prune, cancel := m.h.BackgroundStoreContext(context.Background(), 5*time.Second)
		defer cancel()
		var err error
		if chained {
			// Only a verified sealed prefix leaves, with an attested anchor.
			_, err = db.PruneMCPExecutionChain(prune, time.Duration(days)*24*time.Hour, 1000, "mcp-retention-"+corekit.RandomHex(16))
		} else {
			_, err = db.PruneMCPExecutions(prune, time.Duration(days)*24*time.Hour, 1000)
		}
		if errors.Is(err, store.ErrAuditChainBroken) {
			log.Error("mcp_execution_chain_tampered", "error", "the oldest sealed MCP records do not verify; nothing was purged")
		} else if err != nil {
			log.Warn("mcp_audit_prune_failed", "error", "retention batch could not be deleted")
		}
	}()
}

// listExecutions serves GET /api/admin/mcp/executions.
func (m *module) listExecutions(w http.ResponseWriter, r *http.Request) {
	if !m.h.RequireSession(w, r, false) {
		return
	}
	c := m.h.Config(r)
	if !c.Features[flag] || !c.Features["mcp_execution"] {
		m.h.Problem(w, 404, "feature_disabled", "The MCP execution trail is disabled")
		return
	}
	if m.h.Store() == nil {
		m.h.Fail(w, r, 503, "storage_unavailable", "Control storage unavailable", errNoStorage)
		return
	}
	q := r.URL.Query()
	f := store.MCPExecutionFilter{ServerID: q.Get("server_id"), TeamID: q.Get("team_id"), KeyID: q.Get("key_id"), ToolName: q.Get("tool"), State: q.Get("state"), RequestID: q.Get("request_id"), Surface: q.Get("surface"), SessionID: q.Get("session_id"), Cursor: q.Get("cursor")}
	for _, v := range []string{f.ServerID, f.TeamID, f.KeyID, f.ToolName, f.RequestID, f.SessionID} {
		if len(v) > 128 || strings.ContainsAny(v, "\r\n\x00") {
			m.h.Problem(w, 400, "invalid_filter", "Filters are at most 128 characters")
			return
		}
	}
	switch f.State {
	case "", "started", "dispatched", "succeeded", "failed", "refused", "uncertain":
	default:
		m.h.Problem(w, 400, "invalid_filter", "state must be started, dispatched, succeeded, failed, refused or uncertain")
		return
	}
	if f.Surface != "" && f.Surface != "rest" && f.Surface != "mcp" && f.Surface != "code_mode" {
		m.h.Problem(w, 400, "invalid_filter", "surface must be rest, mcp or code_mode")
		return
	}
	if raw := q.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 200 {
			m.h.Problem(w, 400, "invalid_filter", "limit must be 1-200")
			return
		}
		f.Limit = n
	}
	for name, target := range map[string]**time.Time{"from": &f.From, "to": &f.To} {
		if raw := q.Get(name); raw != "" {
			t, err := time.Parse(time.RFC3339, raw)
			if err != nil {
				m.h.Problem(w, 400, "invalid_filter", name+" must be an RFC 3339 time")
				return
			}
			*target = &t
		}
	}
	ctx, cancel := m.h.AdminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	items, next, err := m.h.Store().ListMCPExecutions(ctx, f, eehooks.MCPAuditOpenAfter)
	if errors.Is(err, store.ErrInvalidCursor) {
		m.h.Problem(w, 400, "invalid_cursor", "The cursor is not valid")
		return
	}
	if err != nil {
		m.h.Fail(w, r, 503, "storage_unavailable", "MCP execution records unavailable", err)
		return
	}
	body := map[string]any{"data": items, "retention_days": m.h.Base().MCPExecution.Audit.Effective().RetentionDays}
	if next != "" {
		body["next_cursor"] = next
	}
	m.h.JSON(w, 200, body)
}
