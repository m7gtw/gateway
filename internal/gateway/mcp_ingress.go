package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/lazyregexp"
	"github.com/m7gtw/gateway/internal/store"
)

// Standards-based MCP ingress (mcp_ingress). The gateway is an MCP
// server for protocol revision 2025-11-25 over Streamable HTTP, answering
// every request with one application/json message (no server-initiated
// stream: GET is 405). Scope: initialize, ping, tools/list, tools/call and
// notifications (initialized, cancelled). Resources, prompts, sampling,
// completion, logging and elicitation are not advertised and their methods
// are refused with -32601.
//
// Sessions are created by initialize and owned by the creating key, stored
// in PostgreSQL as a token hash; every message re-authenticates the key, so
// a revoked key or a session presented by another key stops at once. Each
// tools/list and tools/call runs through the REST facade's own handler with
// the same grants, quarantine, credentials, admission and execution trail;
// the ingress adds no authorization of its own.

const mcpIngressProtocol = "2025-11-25"

// JSON-RPC and MCP error codes.
const (
	rpcParseError     = -32700
	rpcInvalidRequest = -32600
	rpcMethodNotFound = -32601
	rpcInvalidParams  = -32602
	rpcInternalError  = -32603
	rpcCancelled      = -32800
	// Gateway-defined server errors (-32000 to -32099).
	rpcRefused     = -32001
	rpcUnavailable = -32002
)

type rpcMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   json.RawMessage `json:"error,omitempty"`
}

type rpcError struct {
	Code    int            `json:"code"`
	Message string         `json:"message"`
	Data    map[string]any `json:"data,omitempty"`
}

// mcpIngressServerID is the grammar a server ID must have to be served by
// the ingress. The ID is echoed in the challenge, the metadata and the
// inner path, so anything that could escape a quoted header value or a path
// segment never reaches them.
var mcpIngressServerID = lazyregexp.New(`^[A-Za-z0-9_.-]{1,128}$`)

// withIngressServer answers 404 for an ID outside the grammar.
func withIngressServer(next func(http.ResponseWriter, *http.Request, string)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if !mcpIngressServerID.MatchString(id) || id == "." || id == ".." {
			problem(w, 404, "not_found", "MCP server unavailable")
			return
		}
		next(w, r, id)
	}
}

func (s *Server) mcpIngressRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/mcp/servers/{id}/mcp", withIngressServer(s.mcpIngressPost))
	mux.HandleFunc("GET /v1/mcp/servers/{id}/mcp", withIngressServer(s.mcpIngressStream))
	mux.HandleFunc("DELETE /v1/mcp/servers/{id}/mcp", withIngressServer(s.mcpIngressDelete))
	mux.HandleFunc("GET /.well-known/oauth-protected-resource/v1/mcp/servers/{id}/mcp", withIngressServer(func(w http.ResponseWriter, r *http.Request, id string) {
		s.mcpIngressResourceMetadata(w, r, "/v1/mcp/servers/"+id+"/mcp")
	}))
	s.mcpCompositionRoutes(mux)
}

func mcpIngressPath(serverID string) string {
	if serverID == "" {
		return "/v1/mcp"
	}
	return "/v1/mcp/servers/" + serverID + "/mcp"
}

func (s *Server) mcpIngressEnabled(r *http.Request) bool {
	c := s.current(r)
	return c.Features["mcp_ingress"] && c.Features["mcp_execution"] && c.Features["mcp_registry"]
}

// mcpChallengeWriter adds the RFC 9728 challenge to a 401 answer.
type mcpChallengeWriter struct {
	http.ResponseWriter
	challenge string
}

func (w *mcpChallengeWriter) WriteHeader(status int) {
	if status == http.StatusUnauthorized {
		w.Header().Set("WWW-Authenticate", w.challenge)
	}
	// gateway:problem-logged transparent challenge wrapper; the handler that called WriteHeader owns the failure
	w.ResponseWriter.WriteHeader(status)
}

func (w *mcpChallengeWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (s *Server) mcpChallenge(serverID string) string {
	if origin := s.base.MCPExecution.Ingress.Effective().Origin(); origin != "" {
		return `Bearer resource_metadata="` + origin + "/.well-known/oauth-protected-resource" + mcpIngressPath(serverID) + `"`
	}
	return `Bearer realm="m7gtw"`
}

// mcpIngressCaller authenticates one message: flag, origin, live key,
// scopes and plan rights.
func (s *Server) mcpIngressCaller(w http.ResponseWriter, r *http.Request, serverID string) *config.Key {
	w.Header().Set("Cache-Control", "private, no-store")
	if !s.mcpIngressEnabled(r) || serverID == "" && !s.current(r).Features["mcp_composition"] {
		problem(w, 404, "feature_disabled", "The MCP ingress is disabled")
		return nil
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "MCP sessions need control storage", errNoStorage)
		return nil
	}
	// Streamable HTTP requires Origin validation against DNS rebinding.
	if !s.sameOrigin(r) {
		problem(w, 403, "origin_forbidden", "Cross-origin MCP requests are forbidden")
		return nil
	}
	cw := &mcpChallengeWriter{ResponseWriter: w, challenge: s.mcpChallenge(serverID)}
	k := s.callerFor(cw, r, "mcp:execute")
	if k == nil {
		return nil
	}
	// A missing scope or plan right is refused uncounted, as admitScope
	// refuses one on every route: the key is not allowed the request.
	if !hasScope(k, "mcp:read") {
		problem(w, 403, "scope_forbidden", "MCP discovery and execution scopes are required")
		return nil
	}
	if !s.requireEntitlement(w, r, k, "mcp_execution") || !s.requireEntitlement(w, r, k, "mcp_ingress") || serverID == "" && !s.requireEntitlement(w, r, k, "mcp_composition") {
		return nil
	}
	return k
}

func writeRPC(w http.ResponseWriter, status int, id json.RawMessage, result any, e *rpcError) {
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	msg := map[string]any{"jsonrpc": "2.0", "id": id}
	if e != nil {
		msg["error"] = e
	} else {
		msg["result"] = result
	}
	w.Header().Set("Content-Type", "application/json")
	// gateway:problem-client JSON-RPC answers carry their own error object; server failures were logged by the inner handler
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(msg)
}

// validRPCID accepts a string or integer request ID.
func validRPCID(id json.RawMessage) bool {
	_, ok := canonicalRPCID(id)
	return ok
}

// canonicalRPCID is one spelling per JSON-RPC ID (escapes decoded, numbers
// as integers), so a cancellation and the in-flight check match the same
// request whatever encoding the client used.
func canonicalRPCID(id json.RawMessage) (string, bool) {
	if len(id) == 0 || len(id) > 128 {
		return "", false
	}
	var v any
	d := json.NewDecoder(bytes.NewReader(id))
	d.UseNumber()
	if d.Decode(&v) != nil {
		return "", false
	}
	switch x := v.(type) {
	case string:
		return "s:" + x, true
	case json.Number:
		n, err := x.Int64()
		if err != nil {
			return "", false
		}
		return "n:" + strconv.FormatInt(n, 10), true
	}
	return "", false
}

func (s *Server) mcpIngressPost(w http.ResponseWriter, r *http.Request, serverID string) {
	// The request is counted once the message is read: a cancellation
	// takes no concurrency slot.
	r = deferSlot(r)
	k := s.mcpIngressCaller(w, r, serverID)
	if k == nil || !s.decideMCPApps(w, r, k) {
		return
	}
	// A message is read up to 72 KiB before it is counted; only an
	// artifact_publish is read past that, once counted (artifacts.go).
	raw, err := readPrefix(r.Body, mcpMessageBytes)
	oversized := err == nil && len(raw) > mcpMessageBytes
	var trimmed []byte
	var msg rpcMessage
	decoded := false
	if err == nil && !oversized {
		// One JSON value and nothing after it; Unmarshal reads the message
		// in place, with no copy of its own.
		trimmed = bytes.TrimSpace(raw)
		decoded = json.Unmarshal(trimmed, &msg) == nil
	}
	// Every message counts in the key's limits, a malformed one
	// included: a slot of its concurrency caps, then one request in its
	// RPM counters. notifications/cancelled counts in RPM and takes no
	// slot: refused by a cap, it would leave the call it cancels running
	// and holding the slot that refused it.
	if decoded && msg.Method == "notifications/cancelled" && len(msg.ID) == 0 {
		if !s.countRequest(w, r, k, false) {
			return
		}
	} else if !s.countCaller(w, r, k, false) {
		return
	}
	if oversized {
		limit := s.mcpMessageLimit(r, k, serverID)
		if limit <= mcpMessageBytes || !mayPublish(raw, true, mcpPublishTool(serverID)) {
			r.Close = true
			writeRPC(w, 413, nil, nil, &rpcError{Code: rpcInvalidRequest, Message: "Message exceeds 72 KiB; only a tools/call of artifact_publish, from a key that holds mcp:artifacts and naming the tool before its arguments, may be larger"})
			return
		}
		release := s.acquireLargeBody(r, k)
		if release == nil {
			r.Close = true
			w.Header().Set("Retry-After", "1")
			writeRPC(w, http.StatusServiceUnavailable, nil, nil, &rpcError{Code: rpcUnavailable, Message: largeBodyBusy, Data: map[string]any{"code": "artifact_publish_busy", "http_status": http.StatusServiceUnavailable}})
			return
		}
		defer release()
		if raw, err = readRest(w, r, raw, limit); err != nil {
			r.Close = true
			writeRPC(w, 413, nil, nil, &rpcError{Code: rpcInvalidRequest, Message: "Message exceeds the artifact_publish bound: " + artifactBoundText(mcpMessageBytes)})
			return
		}
		trimmed = bytes.TrimSpace(raw)
		decoded = json.Unmarshal(trimmed, &msg) == nil
		if decoded && mcpOversized(trimmed, msg, serverID) {
			r.Close = true
			writeRPC(w, 413, nil, nil, &rpcError{Code: rpcInvalidRequest, Message: "Message exceeds 72 KiB; only a tools/call of artifact_publish, from a key that holds mcp:artifacts and naming the tool before its arguments, may be larger"})
			return
		}
	}
	if err != nil {
		r.Close = true
		writeRPC(w, 413, nil, nil, &rpcError{Code: rpcInvalidRequest, Message: "Message exceeds 72 KiB"})
		return
	}
	if len(trimmed) > 0 && trimmed[0] == '[' {
		writeRPC(w, 400, nil, nil, &rpcError{Code: rpcInvalidRequest, Message: "JSON-RPC batches are not supported in protocol 2025-11-25"})
		return
	}
	if !decoded {
		writeRPC(w, 400, nil, nil, &rpcError{Code: rpcParseError, Message: "Expected one JSON-RPC message"})
		return
	}
	if msg.JSONRPC != "2.0" || (msg.Method == "" && len(msg.Result) == 0 && len(msg.Error) == 0) || (len(msg.ID) > 0 && msg.Method != "" && !validRPCID(msg.ID)) {
		writeRPC(w, 400, nil, nil, &rpcError{Code: rpcInvalidRequest, Message: "Invalid JSON-RPC 2.0 message"})
		return
	}
	request := msg.Method != "" && len(msg.ID) > 0
	if s.current(r).Features["mcp_protocol_2026_07_28"] {
		// Dual-era ingress: stateless 2026-07-28 requests beside
		// 2025-11-25 sessions, each revision only when served.
		servedList := s.mcpIngressServed(r)
		if mcpModernRequest(r, msg) {
			s.mcpIngressModern(w, r, k, serverID, msg, servedList)
			return
		}
		if !served(servedList, mcpIngressProtocol) {
			requested := r.Header.Get("MCP-Protocol-Version")
			if msg.Method == "initialize" {
				var p struct {
					ProtocolVersion string `json:"protocolVersion"`
				}
				_ = json.Unmarshal(msg.Params, &p)
				requested = p.ProtocolVersion
			}
			// A modern-only server names its versions to legacy clients,
			// which have no fall-forward of their own.
			unsupportedVersion(msg.ID, w, servedList, requested)
			return
		}
	}
	if msg.Method == "initialize" {
		if !request {
			writeRPC(w, 400, nil, nil, &rpcError{Code: rpcInvalidRequest, Message: "initialize must be a request"})
			return
		}
		s.mcpIngressInitialize(w, r, k, serverID, msg)
		return
	}
	if v := r.Header.Get("MCP-Protocol-Version"); v != mcpIngressProtocol {
		writeRPC(w, 400, msg.ID, nil, &rpcError{Code: rpcInvalidRequest, Message: "Unsupported or missing MCP-Protocol-Version; this endpoint supports " + mcpIngressProtocol})
		return
	}
	token := r.Header.Get("Mcp-Session-Id")
	if token == "" {
		writeRPC(w, 400, msg.ID, nil, &rpcError{Code: rpcInvalidRequest, Message: "Mcp-Session-Id is required after initialize"})
		return
	}
	ttl := time.Duration(s.base.MCPExecution.Ingress.Effective().SessionTTLSeconds) * time.Second
	ctx, cancel := s.admissionStepContext(r.Context(), "mcp_ingress_session", 2*time.Second)
	session, err := s.store.UseMCPIngressSession(ctx, token, k.ID, serverID, ttl)
	cancel()
	if errors.Is(err, store.ErrIdentityNotFound) {
		// 404 tells a client its session is gone and it must initialize.
		writeRPC(w, 404, msg.ID, nil, &rpcError{Code: rpcInvalidRequest, Message: "Unknown or expired MCP session; initialize again"})
		return
	}
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "MCP session storage unavailable", err)
		return
	}
	if !request {
		// Notifications and client responses get 202 with no body.
		if msg.Method == "notifications/cancelled" {
			s.mcpIngressCancel(session.ID, msg.Params)
		}
		w.WriteHeader(http.StatusAccepted)
		return
	}
	switch msg.Method {
	case "ping":
		writeRPC(w, 200, msg.ID, map[string]any{}, nil)
	case "tools/list":
		var params struct {
			Cursor string `json:"cursor"`
		}
		if len(msg.Params) > 0 && json.Unmarshal(msg.Params, &params) != nil {
			writeRPC(w, 200, msg.ID, nil, &rpcError{Code: rpcInvalidParams, Message: "Invalid tools/list params"})
			return
		}
		result, e := s.mcpIngressList(r, k, serverID, session, params.Cursor)
		writeRPC(w, 200, msg.ID, result, e)
	case "tools/call":
		var params struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if json.Unmarshal(msg.Params, &params) != nil || params.Name == "" {
			writeRPC(w, 200, msg.ID, nil, &rpcError{Code: rpcInvalidParams, Message: "tools/call needs a tool name"})
			return
		}
		callCtx, stop := context.WithCancel(r.Context())
		defer stop()
		canonical, _ := canonicalRPCID(msg.ID)
		key := session.ID + "\x00" + canonical
		if _, taken := s.mcpInflight.LoadOrStore(key, stop); taken {
			writeRPC(w, 200, msg.ID, nil, &rpcError{Code: rpcInvalidRequest, Message: "A request with this ID is already in flight in this session"})
			return
		}
		defer s.mcpInflight.Delete(key)
		// A termination between the session check and the registration
		// above would miss this call: check the session again now that a
		// later termination is sure to cancel it.
		recheck, cancelRecheck := s.admissionStepContext(r.Context(), "mcp_ingress_session", 2*time.Second)
		_, err = s.store.UseMCPIngressSession(recheck, token, k.ID, serverID, ttl)
		cancelRecheck()
		if err != nil {
			writeRPC(w, 404, msg.ID, nil, &rpcError{Code: rpcInvalidRequest, Message: "Unknown or expired MCP session; initialize again"})
			return
		}
		relay := s.newMCPProgressRelay(w, r, msg.Params)
		result, e := s.mcpIngressCall(relay.request(r.WithContext(callCtx)), k, serverID, session, params.Name, params.Arguments)
		if e == nil && callCtx.Err() != nil && r.Context().Err() == nil {
			e = &rpcError{Code: rpcCancelled, Message: "Request cancelled"}
		}
		relay.finish(w, 200, msg.ID, result, e)
	case "resources/list", "resources/templates/list", "resources/read":
		if !s.mcpAppsOn(r) {
			// The flag off, or a plan without mcp_apps: as before the
			// feature existed.
			writeRPC(w, 200, msg.ID, nil, &rpcError{Code: rpcMethodNotFound, Message: "Method not supported: this endpoint serves tools only"})
			return
		}
		result, e := s.mcpIngressAppResources(r, k, serverID, session, msg.Method, msg.Params)
		writeRPC(w, 200, msg.ID, result, e)
	default:
		writeRPC(w, 200, msg.ID, nil, &rpcError{Code: rpcMethodNotFound, Message: "Method not supported: this endpoint serves tools only"})
	}
}

// mcpIngressCancel cancels an in-flight request of the same session in this
// process. A request on another replica is not reachable and keeps running
// to its bound; a cancelled call that was already sent is recorded uncertain.
func (s *Server) mcpIngressCancel(sessionID string, params json.RawMessage) {
	var p struct {
		RequestID json.RawMessage `json:"requestId"`
	}
	if json.Unmarshal(params, &p) != nil {
		return
	}
	canonical, ok := canonicalRPCID(bytes.TrimSpace(p.RequestID))
	if !ok {
		return
	}
	if stop, ok := s.mcpInflight.Load(sessionID + "\x00" + canonical); ok {
		stop.(context.CancelFunc)()
	}
}

func boundedClientText(v string) string {
	out := strings.Map(func(r rune) rune {
		if r > unicode.MaxASCII || !unicode.IsPrint(r) {
			return -1
		}
		return r
	}, v)
	if len(out) > 64 {
		out = out[:64]
	}
	return out
}

func (s *Server) mcpIngressInitialize(w http.ResponseWriter, r *http.Request, k *config.Key, serverID string, msg rpcMessage) {
	if r.Header.Get("Mcp-Session-Id") != "" {
		writeRPC(w, 400, msg.ID, nil, &rpcError{Code: rpcInvalidRequest, Message: "initialize starts a new session; send it without Mcp-Session-Id"})
		return
	}
	var params struct {
		ProtocolVersion string `json:"protocolVersion"`
		ClientInfo      struct {
			Name    string `json:"name"`
			Version string `json:"version"`
		} `json:"clientInfo"`
		Capabilities json.RawMessage `json:"capabilities"`
	}
	if json.Unmarshal(msg.Params, &params) != nil || params.ProtocolVersion == "" {
		writeRPC(w, 200, msg.ID, nil, &rpcError{Code: rpcInvalidParams, Message: "initialize needs protocolVersion"})
		return
	}
	if !s.mcpIngressReachable(r, k, serverID) {
		writeRPC(w, 404, msg.ID, nil, &rpcError{Code: rpcUnavailable, Message: "MCP server unavailable"})
		return
	}
	cfg := s.base.MCPExecution.Ingress.Effective()
	session := store.MCPIngressSession{KeyID: k.ID, TeamID: k.Team, ServerID: serverID, ProtocolVersion: mcpIngressProtocol, ClientName: boundedClientText(params.ClientInfo.Name), ClientVersion: boundedClientText(params.ClientInfo.Version), RequestID: requestIDOf(r)}
	// What the client declared is kept with the session: the 2025-11-25
	// revision sends capabilities once, and app-only tools follow them.
	session.Apps = s.mcpAppsOn(r) && declaresApps(params.Capabilities)
	if len(session.RequestID) > 128 {
		session.RequestID = ""
	}
	if k.Owner != nil && k.Owner.Kind == config.OwnerKindUser {
		session.UserID = k.Owner.ID
	}
	ctx, cancel := s.admissionStepContext(r.Context(), "mcp_ingress_initialize", 3*time.Second)
	defer cancel()
	opened, token, err := s.store.CreateMCPIngressSession(ctx, session, time.Duration(cfg.SessionTTLSeconds)*time.Second, cfg.MaxSessionsPerKey)
	if errors.Is(err, store.ErrMCPSessionLimit) {
		writeRPC(w, 429, msg.ID, nil, &rpcError{Code: rpcRefused, Message: "This key has too many open MCP sessions; close one (DELETE) or wait for expiry"})
		return
	}
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "MCP session storage unavailable", err)
		return
	}
	s.pruneMCPIngressSessions()
	w.Header().Set("Mcp-Session-Id", token)
	// The server answers with the one revision it supports; a client that
	// cannot speak it disconnects (protocol version negotiation).
	writeRPC(w, 200, msg.ID, map[string]any{
		"protocolVersion": mcpIngressProtocol,
		"capabilities":    s.mcpIngressCapabilities(r),
		"serverInfo":      map[string]any{"name": "m7gtw", "title": "m7gtw", "version": "1"},
		"instructions":    "Tools are filtered to what this key may run; calls are never retried. Session " + opened.ID + ".",
	}, nil)
}

// mcpIngressReachable applies the REST facade's server admission without
// contacting the upstream, so initialize cannot reveal servers the key may
// not use.
func (s *Server) mcpIngressReachable(r *http.Request, k *config.Key, serverID string) bool {
	if serverID == "" {
		// The composed endpoint opens only for a key that can use at least
		// one composed server.
		return s.current(r).Features["mcp_composition"] && len(s.composedServers(r, k)) > 0
	}
	inner := r.Clone(r.Context())
	inner.SetPathValue("id", serverID)
	key, trust := s.mcpExecutionAccess(newMCPCapture(), inner)
	return key != nil && trust != nil && key.ID == k.ID
}

// mcpCapture records an inner REST answer in memory.
type mcpCapture struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func newMCPCapture() *mcpCapture { return &mcpCapture{header: http.Header{}} }

func (c *mcpCapture) Header() http.Header { return c.header }
func (c *mcpCapture) WriteHeader(status int) {
	if c.status == 0 {
		c.status = status
	}
}
func (c *mcpCapture) Write(b []byte) (int, error) {
	if c.status == 0 {
		c.status = http.StatusOK
	}
	if c.body.Len()+len(b) > 4<<20 {
		return 0, errors.New("inner MCP answer exceeds the capture bound")
	}
	return c.body.Write(b)
}

// SetReadDeadline lets the inner handler bound a body that is already in
// memory.
func (c *mcpCapture) SetReadDeadline(time.Time) error { return nil }

// mcpInnerCall is a tools/call the ingress hands to the REST facade
// handler already decoded, in the inner request's context: the handler
// reads no body for it.
type mcpInnerCall struct {
	name string
	args json.RawMessage
	// sent is the size of the arguments as the client sent them, before
	// they were compacted: what the REST facade's body bound counts.
	sent int
}

type mcpInnerCallKey struct{}

// mcpInnerCallBytes is the size of the REST facade body that carries the
// same call as the client sent it, {"name":...,"arguments":...}: the bound
// an inner call keeps. A tool name is plain ASCII
// (config.ValidMCPToolName), so it needs no escape.
func mcpInnerCallBytes(call *mcpInnerCall) int {
	return len(`{"name":"","arguments":}`) + len(call.name) + max(call.sent, len(call.args))
}

// mcpInnerCallOf is the decoded call of an inner request, or nil.
func mcpInnerCallOf(ctx context.Context) *mcpInnerCall {
	call, _ := ctx.Value(mcpInnerCallKey{}).(*mcpInnerCall)
	return call
}

// mcpIngressInner runs the REST facade handler for one operation of the
// session, with the session as its audited surface; call is the decoded
// tools/call of a call operation.
func (s *Server) mcpIngressInner(r *http.Request, session store.MCPIngressSession, serverID string, op mcpOp, call *mcpInnerCall) *mcpCapture {
	// A client that declared the extension renders apps. App-only tools
	// reach it on the endpoint of their own server: the extension allows
	// an app to call them on its own server's connection only, and the
	// composed endpoint is one connection to several servers.
	// composed_app_only_tools: allow lifts that for /v1/mcp.
	apps := session.Apps && s.mcpAppsOn(r)
	appOnly := apps && (session.ServerID != "" || s.mcpAppsPolicy(r).ComposedAppOnlyTools == config.MCPAppsComposedAllow)
	ctx := context.WithValue(r.Context(), mcpSurfaceKey{}, mcpSurface{Surface: "mcp", SessionID: session.ID, ProtocolVersion: session.ProtocolVersion, Apps: apps, AppOnly: appOnly})
	var outcome string
	if op.resources() {
		ctx = context.WithValue(ctx, appOutcomeKey{}, &outcome)
	}
	inner := r.Clone(ctx)
	inner.Header = r.Header.Clone()
	for _, h := range []string{"Mcp-Session-Id", "MCP-Protocol-Version", "Content-Length", "Accept", "Mcp-Method", "Mcp-Name"} {
		inner.Header.Del(h)
	}
	for name := range inner.Header {
		// Mirrored parameters travel in the context, checked against the
		// tool's annotations; they never reach the REST handler as headers.
		if strings.HasPrefix(name, "Mcp-Param-") {
			inner.Header.Del(name)
		}
	}
	inner.Header.Set("Content-Type", "application/json")
	if op.kind == mcpCallTool {
		inner = inner.WithContext(context.WithValue(inner.Context(), mcpInnerCallKey{}, call))
		inner.Method = http.MethodPost
		inner.URL.Path = "/v1/mcp/servers/" + serverID + "/tools/call"
		inner.Pattern = "POST /v1/mcp/servers/{id}/tools/call"
		inner.Body = http.NoBody
		inner.ContentLength = 0
	} else {
		// A listing, and the resource operations of MCP Apps, which have
		// no REST route of their own: the request only carries the server
		// and the caller, and the operation says what runs.
		inner.Method = http.MethodGet
		inner.URL.Path = "/v1/mcp/servers/" + serverID + "/tools"
		inner.Pattern = "GET /v1/mcp/servers/{id}/tools"
		inner.Body = http.NoBody
		inner.ContentLength = 0
		inner.Header.Del("Idempotency-Key")
	}
	inner.URL.RawQuery = ""
	inner.SetPathValue("id", serverID)
	out := newMCPCapture()
	s.mcpExecute(out, inner, op)
	if op.resources() {
		// Counted once, here, whether the operation was served, refused
		// by the policy or ended before it reached the server's resources.
		if outcome == "" {
			outcome = appEarlyOutcome(out)
		}
		if (outcome == "upstream_failed" || outcome == "refused") && clientCanceled(r.Context()) {
			// The client went away: whatever failed after that failed
			// because of it.
			outcome = "cancelled"
		}
		operation := "list"
		if op.kind == mcpReadAppResource {
			operation = "read"
		}
		s.metrics.MCPAppResource(operation, outcome)
	}
	return out
}

// mcpInnerError maps the REST problem onto a JSON-RPC error; the message is
// the gateway's own fixed text, never upstream content.
func mcpInnerError(c *mcpCapture, call bool) *rpcError {
	var p struct {
		Error struct {
			Code       string `json:"code"`
			Message    string `json:"message"`
			ConnectURL string `json:"connect_url"`
		} `json:"error"`
	}
	_ = json.Unmarshal(c.body.Bytes(), &p)
	status := c.status
	if status == 0 {
		status = 499
	}
	code := rpcInternalError
	guardrail, stage := "", ""
	switch {
	case p.Error.Code == "guardrail_blocked" || p.Error.Code == "guardrail_blocked_output":
		// A guardrail of the server blocked the arguments (nothing was
		// sent) or the answer (the tool ran; its answer is withheld).
		code, guardrail, stage = rpcSessionGuardrailBlocked, blockedGuardrail(p.Error.Message), "input"
		if p.Error.Code == "guardrail_blocked_output" {
			stage = "output"
		}
	case status == 400 || status == 404 && call:
		code = rpcInvalidParams
	case status == 404:
		code = rpcUnavailable
	case status == 401 || status == 403 || status == 409 || status == 429 || p.Error.Code == "mcp_busy" || p.Error.Code == "mcp_audit_unavailable" || p.Error.Code == "quota_profile_unsupported" || p.Error.Code == quotaRequestExceedsLimit:
		// Refused before anything was sent; data keeps the code and the
		// status, which tell a final refusal (422) from one to retry later.
		code = rpcRefused
	case strings.HasPrefix(p.Error.Code, "mcp_app_"):
		// The content policy refused an app document (mcp_execution.apps):
		// nothing of it is served.
		code = rpcRefused
	case status == 499:
		code = rpcCancelled
	}
	message := p.Error.Message
	if message == "" {
		message = "MCP operation failed"
	}
	data := map[string]any{"http_status": status}
	if p.Error.Code != "" {
		data["code"] = p.Error.Code
	}
	if id := c.header.Get("X-MCP-Execution-Id"); id != "" {
		data["execution_id"] = id
	}
	if p.Error.ConnectURL != "" {
		data["connect_url"] = p.Error.ConnectURL
	}
	if guardrail != "" {
		data["guardrail"] = guardrail
	}
	if stage != "" {
		data["stage"] = stage
	}
	return &rpcError{Code: code, Message: message, Data: data}
}

func (s *Server) mcpIngressList(r *http.Request, k *config.Key, serverID string, session store.MCPIngressSession, cursor string) (any, *rpcError) {
	if serverID == "" {
		return s.mcpComposedList(r, k, session, cursor)
	}
	if cursor != "" {
		return nil, &rpcError{Code: rpcInvalidParams, Message: "Unknown cursor: this server's tools fit one page"}
	}
	c := s.mcpIngressInner(r, session, serverID, mcpOp{kind: mcpListTools}, nil)
	if c.status != http.StatusOK {
		return nil, mcpInnerError(c, false)
	}
	var listed struct {
		Data []json.RawMessage `json:"data"`
	}
	if json.Unmarshal(c.body.Bytes(), &listed) != nil {
		return nil, &rpcError{Code: rpcInternalError, Message: "MCP tool listing failed"}
	}
	if listed.Data == nil {
		listed.Data = []json.RawMessage{}
	}
	return map[string]any{"tools": listed.Data}, nil
}

func (s *Server) mcpIngressCall(r *http.Request, k *config.Key, serverID string, session store.MCPIngressSession, name string, args json.RawMessage) (any, *rpcError) {
	if serverID == "" {
		return s.mcpComposedCall(r, k, session, name, args)
	}
	return s.mcpIngressCallServer(r, session, serverID, name, args)
}

func (s *Server) mcpIngressCallServer(r *http.Request, session store.MCPIngressSession, serverID, name string, args json.RawMessage) (any, *rpcError) {
	if !config.ValidMCPToolName(name) {
		return nil, &rpcError{Code: rpcInvalidParams, Message: "Unknown tool"}
	}
	call := &mcpInnerCall{name: name, sent: len(args)}
	if len(args) > 0 && string(args) != "null" {
		// The arguments as the REST facade's body carried them, compacted:
		// one copy, where re-encoding the body and reading it back made
		// four of a page's size.
		compact := bytes.NewBuffer(make([]byte, 0, len(args)))
		if json.Compact(compact, args) != nil {
			return nil, &rpcError{Code: rpcInvalidParams, Message: "Invalid tools/call arguments"}
		}
		call.args = compact.Bytes()
	}
	c := s.mcpIngressInner(r, session, serverID, mcpOp{kind: mcpCallTool}, call)
	if c.status != http.StatusOK {
		return nil, mcpInnerError(c, true)
	}
	var called struct {
		Result json.RawMessage `json:"result"`
	}
	if json.Unmarshal(c.body.Bytes(), &called) != nil || len(called.Result) == 0 {
		return nil, &rpcError{Code: rpcInternalError, Message: "MCP tool call failed; it was not retried"}
	}
	return called.Result, nil
}

// mcpIngressStream answers GET: this server opens no server-initiated
// stream, which Streamable HTTP allows with 405.
func (s *Server) mcpIngressStream(w http.ResponseWriter, r *http.Request, serverID string) {
	// No concurrency slot: the answer is always 405 and no work is done,
	// and MCP clients send this GET beside their first request when they
	// connect.
	r = deferSlot(r)
	k := s.mcpIngressCaller(w, r, serverID)
	if k == nil || !s.countRequest(w, r, k, false) {
		return
	}
	w.Header().Set("Allow", "POST, DELETE")
	// gateway:problem-client no server-initiated stream is offered, as Streamable HTTP allows
	problem(w, 405, "method_not_allowed", "This MCP endpoint answers each request with JSON and opens no event stream")
}

func (s *Server) mcpIngressDelete(w http.ResponseWriter, r *http.Request, serverID string) {
	// No concurrency slot: ending a session stops the key's own work, and
	// must not be refused by the slot that work holds.
	r = deferSlot(r)
	k := s.mcpIngressCaller(w, r, serverID)
	if k == nil || !s.countRequest(w, r, k, false) {
		return
	}
	token := r.Header.Get("Mcp-Session-Id")
	if token == "" {
		problem(w, 400, "invalid_request", "Mcp-Session-Id is required")
		return
	}
	ctx, cancel := s.admissionStepContext(r.Context(), "mcp_ingress_delete", 2*time.Second)
	defer cancel()
	ended, err := s.store.TerminateMCPIngressSessionByToken(ctx, token, k.ID, serverID)
	if errors.Is(err, store.ErrIdentityNotFound) {
		problem(w, 404, "not_found", "Unknown or expired MCP session")
		return
	}
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "MCP session storage unavailable", err)
		return
	}
	s.cancelMCPSession(ended.ID)
	w.WriteHeader(http.StatusNoContent)
}

// mcpIngressResourceMetadata publishes RFC 9728 protected-resource metadata
// when mcp_execution.ingress.public_url names the gateway's origin. The
// bearer is a gateway key; no authorization server is advertised.
func (s *Server) mcpIngressResourceMetadata(w http.ResponseWriter, r *http.Request, path string) {
	origin := s.base.MCPExecution.Ingress.Effective().Origin()
	if !s.mcpIngressEnabled(r) || origin == "" || path == "/v1/mcp" && !s.current(r).Features["mcp_composition"] {
		problem(w, 404, "not_found", "No protected-resource metadata is published")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "public, max-age=300")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"resource":                 origin + path,
		"bearer_methods_supported": []string{"header"},
		"resource_name":            "m7gtw MCP ingress",
	})
}

// cancelMCPSession cancels the calls of an ended session that run in this
// process; a call already sent is recorded uncertain.
func (s *Server) cancelMCPSession(sessionID string) {
	prefix := sessionID + "\x00"
	s.mcpInflight.Range(func(key, stop any) bool {
		if strings.HasPrefix(key.(string), prefix) {
			stop.(context.CancelFunc)()
		}
		return true
	})
}

var mcpSessionLastPrune atomic.Int64

// pruneMCPIngressSessions deletes one bounded batch of ended sessions past
// retention, at most every ten minutes per process, in the background.
func (s *Server) pruneMCPIngressSessions() {
	now := time.Now().Unix()
	last := mcpSessionLastPrune.Load()
	if now-last < 600 || !mcpSessionLastPrune.CompareAndSwap(last, now) {
		return
	}
	days := s.base.MCPExecution.Ingress.Effective().SessionRetentionDays
	db := s.store
	go func() {
		ctx, cancel := s.backgroundStoreContext(context.Background(), 2*time.Second)
		defer cancel()
		if _, err := db.PruneMCPIngressSessions(ctx, time.Duration(days)*24*time.Hour, 1000); err != nil {
			s.log.Warn("mcp_session_prune_failed", "error", "retention batch could not be deleted")
		}
	}()
}
