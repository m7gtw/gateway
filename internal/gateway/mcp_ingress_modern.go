package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/mcpclient"
	"github.com/m7gtw/gateway/internal/store"
)

// MCP protocol revision 2026-07-28 on the ingress (flag
// mcp_protocol_2026_07_28). The ingress is dual-era: an initialize request
// or a request bound to a session keeps the 2025-11-25 behavior; a request
// carrying io.modelcontextprotocol/protocolVersion in _meta (or no session
// and no 2025-11-25 header) is served statelessly. Each stateless request is
// authenticated, authorized and audited on its own, exactly as a session
// message is; the execution record names the revision the client spoke.

const (
	metaProtocolVersion    = "io.modelcontextprotocol/protocolVersion"
	metaClientCapabilities = "io.modelcontextprotocol/clientCapabilities"
	metaServerInfo         = "io.modelcontextprotocol/serverInfo"
)

// Gateway error codes of the stateless revision: application codes outside
// the JSON-RPC reserved range, which 2026-07-28 asks new codes to use
// (-32002 in particular is reserved there).
const (
	rpcModernRefused     = -31001
	rpcModernUnavailable = -31002
)

// mcpParamHeadersKey carries the Mcp-Param-* headers of a stateless
// tools/call into the execution handler, which checks them against the
// tool's x-mcp-header annotations once it knows the tool.
type mcpParamHeadersKey struct{}

func (s *Server) mcpIngressServed(r *http.Request) []string {
	return s.base.MCPExecution.Ingress.Served(s.current(r).Features["mcp_protocol_2026_07_28"])
}

func served(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// mcpModernRequest decides the era of one POST. It is modern when its _meta
// names a protocol version, or when it has no session and no 2025-11-25
// header and is not initialize.
func mcpModernRequest(r *http.Request, msg rpcMessage) bool {
	if msg.Method == "initialize" {
		return false
	}
	if _, ok := metaOf(msg.Params)[metaProtocolVersion]; ok {
		return true
	}
	return r.Header.Get("Mcp-Session-Id") == "" && r.Header.Get("MCP-Protocol-Version") != mcpIngressProtocol
}

func metaOf(params json.RawMessage) map[string]json.RawMessage {
	var p struct {
		Meta map[string]json.RawMessage `json:"_meta"`
	}
	if len(params) == 0 || json.Unmarshal(params, &p) != nil {
		return nil
	}
	return p.Meta
}

func unsupportedVersion(id json.RawMessage, w http.ResponseWriter, servedList []string, requested string) {
	if len(requested) > 64 {
		requested = requested[:64]
	}
	writeRPC(w, 400, id, nil, &rpcError{Code: mcpclient.CodeUnsupportedProtocolVersion, Message: "Unsupported protocol version", Data: map[string]any{"supported": servedList, "requested": boundedClientText(requested)}})
}

// mcpIngressModern serves one stateless request.
func (s *Server) mcpIngressModern(w http.ResponseWriter, r *http.Request, k *config.Key, serverID string, msg rpcMessage, servedList []string) {
	request := msg.Method != "" && len(msg.ID) > 0
	if msg.Method == "" {
		// Clients send no JSON-RPC responses in this revision.
		writeRPC(w, 400, nil, nil, &rpcError{Code: rpcInvalidRequest, Message: "Clients do not send JSON-RPC responses in protocol 2026-07-28"})
		return
	}
	if !request {
		// The revision defines no client notification over Streamable HTTP;
		// closing a response stream is the cancellation.
		w.WriteHeader(http.StatusAccepted)
		return
	}
	meta := metaOf(msg.Params)
	var version string
	if raw, ok := meta[metaProtocolVersion]; !ok || json.Unmarshal(raw, &version) != nil || version == "" || meta[metaClientCapabilities] == nil {
		writeRPC(w, 400, msg.ID, nil, &rpcError{Code: rpcInvalidParams, Message: "Every request needs _meta " + metaProtocolVersion + " and " + metaClientCapabilities})
		return
	}
	var capabilities map[string]json.RawMessage
	if json.Unmarshal(meta[metaClientCapabilities], &capabilities) != nil {
		writeRPC(w, 400, msg.ID, nil, &rpcError{Code: rpcInvalidParams, Message: metaClientCapabilities + " must be an object"})
		return
	}
	if values := r.Header.Values("MCP-Protocol-Version"); len(values) != 1 || values[0] != version {
		writeRPC(w, 400, msg.ID, nil, &rpcError{Code: mcpclient.CodeHeaderMismatch, Message: "Header mismatch: MCP-Protocol-Version must be present and equal the _meta protocol version"})
		return
	}
	if version != config.MCPProtocolModern || !served(servedList, config.MCPProtocolModern) {
		unsupportedVersion(msg.ID, w, servedList, version)
		return
	}
	if values := r.Header.Values("Mcp-Method"); len(values) != 1 || values[0] != msg.Method {
		writeRPC(w, 400, msg.ID, nil, &rpcError{Code: mcpclient.CodeHeaderMismatch, Message: "Header mismatch: Mcp-Method must equal the request method"})
		return
	}
	s.metrics.MCPProtocol("ingress", config.MCPProtocolModern, "")
	// A stateless request carries its client capabilities itself.
	session := store.MCPIngressSession{KeyID: k.ID, TeamID: k.Team, ServerID: serverID, ProtocolVersion: config.MCPProtocolModern, Apps: s.mcpAppsOn(r) && declaresApps(meta[metaClientCapabilities])}
	switch msg.Method {
	case "server/discover":
		if !s.mcpIngressReachable(r, k, serverID) {
			writeRPC(w, 404, msg.ID, nil, &rpcError{Code: rpcModernUnavailable, Message: "MCP server unavailable"})
			return
		}
		writeRPC(w, 200, msg.ID, map[string]any{
			"resultType":        "complete",
			"supportedVersions": servedList,
			"capabilities":      s.mcpIngressCapabilities(r),
			"instructions":      "Tools are filtered to what this key may run; calls are never retried.",
			"ttlMs":             0,
			"cacheScope":        "private",
			"_meta":             modernServerMeta(),
		}, nil)
	case "tools/list":
		var params struct {
			Cursor string `json:"cursor"`
		}
		if json.Unmarshal(msg.Params, &params) != nil {
			writeRPC(w, 200, msg.ID, nil, &rpcError{Code: rpcInvalidParams, Message: "Invalid tools/list params"})
			return
		}
		if !s.mcpIngressReachable(r, k, serverID) {
			writeRPC(w, 404, msg.ID, nil, &rpcError{Code: rpcModernUnavailable, Message: "MCP server unavailable"})
			return
		}
		result, e := s.mcpIngressList(r, k, serverID, session, params.Cursor)
		if e != nil {
			writeModernError(w, msg.ID, e)
			return
		}
		out, _ := result.(map[string]any)
		if out == nil {
			out = map[string]any{}
		}
		out["resultType"] = "complete"
		// Tools are filtered per key: no shared intermediary may cache them,
		// and the gateway gives no freshness beyond this answer.
		out["ttlMs"] = 0
		out["cacheScope"] = "private"
		meta := modernServerMeta()
		if existing, ok := out["_meta"].(map[string]any); ok {
			for k, v := range existing {
				meta[k] = v
			}
		}
		out["_meta"] = meta
		writeRPC(w, 200, msg.ID, out, nil)
	case "tools/call":
		var params struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if json.Unmarshal(msg.Params, &params) != nil || params.Name == "" {
			writeRPC(w, 200, msg.ID, nil, &rpcError{Code: rpcInvalidParams, Message: "tools/call needs a tool name"})
			return
		}
		names := r.Header.Values("Mcp-Name")
		if len(names) != 1 {
			writeRPC(w, 400, msg.ID, nil, &rpcError{Code: mcpclient.CodeHeaderMismatch, Message: "Header mismatch: Mcp-Name is required for tools/call"})
			return
		}
		if name, ok := mcpclient.DecodeHeaderValue(names[0]); !ok || name != params.Name {
			writeRPC(w, 400, msg.ID, nil, &rpcError{Code: mcpclient.CodeHeaderMismatch, Message: "Header mismatch: Mcp-Name does not match params.name"})
			return
		}
		mirrored := http.Header{}
		for name, values := range r.Header {
			if strings.HasPrefix(http.CanonicalHeaderKey(name), "Mcp-Param-") {
				mirrored[http.CanonicalHeaderKey(name)] = values
			}
		}
		ctx := context.WithValue(r.Context(), mcpParamHeadersKey{}, mirrored)
		relay := s.newMCPProgressRelay(w, r, msg.Params)
		result, e := s.mcpIngressCall(relay.request(r.WithContext(ctx)), k, serverID, session, params.Name, params.Arguments)
		if e != nil && !relay.streaming() {
			writeModernError(w, msg.ID, e)
			return
		}
		if e != nil {
			relay.finish(w, 200, msg.ID, nil, e)
			return
		}
		relay.finish(w, 200, msg.ID, modernResult(result), nil)
	case "resources/list", "resources/templates/list", "resources/read":
		if !s.mcpAppsOn(r) {
			// The flag off, or a plan without mcp_apps: as before the
			// feature existed.
			writeRPC(w, 404, msg.ID, nil, &rpcError{Code: rpcMethodNotFound, Message: "Method not found: this endpoint serves server/discover, tools/list and tools/call"})
			return
		}
		if msg.Method == "resources/read" {
			// A read mirrors its URI in Mcp-Name, as a call its tool name
			// (SEP-2243); a read without a URI is refused further on.
			var params struct {
				URI string `json:"uri"`
			}
			if json.Unmarshal(msg.Params, &params) == nil && params.URI != "" {
				names := r.Header.Values("Mcp-Name")
				if len(names) != 1 {
					s.metrics.MCPAppResource("read", "header_mismatch")
					writeRPC(w, 400, msg.ID, nil, &rpcError{Code: mcpclient.CodeHeaderMismatch, Message: "Header mismatch: Mcp-Name is required for resources/read"})
					return
				}
				if uri, ok := mcpclient.DecodeHeaderValue(names[0]); !ok || uri != params.URI {
					s.metrics.MCPAppResource("read", "header_mismatch")
					writeRPC(w, 400, msg.ID, nil, &rpcError{Code: mcpclient.CodeHeaderMismatch, Message: "Header mismatch: Mcp-Name does not match params.uri"})
					return
				}
			}
		}
		if !s.mcpIngressReachable(r, k, serverID) {
			// Counted as a resource the key cannot read, as on the
			// composed endpoint of either revision.
			if operation, counted := appOperation(msg.Method); counted {
				s.metrics.MCPAppResource(operation, "not_found")
			}
			writeRPC(w, 404, msg.ID, nil, &rpcError{Code: rpcModernUnavailable, Message: "MCP server unavailable"})
			return
		}
		result, e := s.mcpIngressAppResources(r, k, serverID, session, msg.Method, msg.Params)
		if e != nil {
			if e.Code == rpcUnavailable && e.Data["code"] == "not_found" {
				// -32002 is reserved in this revision: an unknown
				// resource is an invalid parameter of the read.
				e.Code = rpcInvalidParams
			}
			writeModernError(w, msg.ID, e)
			return
		}
		result["resultType"] = "complete"
		// Resources are filtered per key and read live: nothing here may
		// be cached by a shared intermediary.
		result["ttlMs"] = 0
		result["cacheScope"] = "private"
		answerMeta := modernServerMeta()
		if existing, ok := result["_meta"].(map[string]any); ok {
			for name, value := range existing {
				answerMeta[name] = value
			}
		}
		result["_meta"] = answerMeta
		writeRPC(w, 200, msg.ID, result, nil)
	default:
		// ping, logging/setLevel, prompts, subscriptions/listen and the
		// rest: this endpoint serves tools, and app resources with
		// mcp_apps.
		writeRPC(w, 404, msg.ID, nil, &rpcError{Code: rpcMethodNotFound, Message: "Method not found: this endpoint serves server/discover, tools/list and tools/call"})
	}
}

func modernServerMeta() map[string]any {
	return map[string]any{metaServerInfo: map[string]any{"name": "m7gtw", "title": "m7gtw", "version": "1"}}
}

// modernResult adds resultType and the server identity to a relayed
// CallToolResult, keeping the upstream's own _meta keys.
func modernResult(result any) any {
	raw, err := json.Marshal(result)
	if err != nil {
		return result
	}
	var out map[string]json.RawMessage
	if json.Unmarshal(raw, &out) != nil || out == nil {
		return result
	}
	out["resultType"] = json.RawMessage(`"complete"`)
	meta := map[string]json.RawMessage{}
	if existing, ok := out["_meta"]; ok {
		_ = json.Unmarshal(existing, &meta)
	}
	info, _ := json.Marshal(modernServerMeta()[metaServerInfo])
	meta[metaServerInfo] = info
	encoded, _ := json.Marshal(meta)
	out["_meta"] = encoded
	return out
}

// writeModernError maps the gateway codes onto the stateless revision: a
// header mismatch found by the execution handler is -32020 with 400, and the
// gateway's legacy-range codes move outside the reserved range.
func writeModernError(w http.ResponseWriter, id json.RawMessage, e *rpcError) {
	if e.Data != nil && e.Data["code"] == "mcp_header_mismatch" {
		writeRPC(w, 400, id, nil, &rpcError{Code: mcpclient.CodeHeaderMismatch, Message: "Header mismatch: Mcp-Param headers do not match the arguments", Data: e.Data})
		return
	}
	out := *e
	switch out.Code {
	case rpcRefused:
		out.Code = rpcModernRefused
	case rpcUnavailable:
		out.Code = rpcModernUnavailable
	case rpcSessionGuardrailBlocked:
		out.Code = rpcGuardrailBlocked
	}
	writeRPC(w, 200, id, nil, &out)
}

// mcpCheckParamHeaders applies the stateless ingress check of Mcp-Param-*
// headers to the tool about to be called; nil when the request is not a
// stateless ingress call.
func mcpCheckParamHeaders(ctx context.Context, tool mcpclient.Tool, args json.RawMessage) error {
	headers, ok := ctx.Value(mcpParamHeadersKey{}).(http.Header)
	if !ok {
		return nil
	}
	return mcpclient.ValidateParamHeaders(tool, args, headers)
}

// mcpProtocolView is the read-only effective protocol policy for the
// console: the revisions the ingress serves and the policy toward each boot
// server (console-managed servers use the gateway value).
func (s *Server) mcpProtocolView(r *http.Request) map[string]any {
	flag := s.current(r).Features["mcp_protocol_2026_07_28"]
	servers := map[string]string{}
	for i := range s.base.MCPExecution.Servers {
		trust := &s.base.MCPExecution.Servers[i]
		servers[trust.ID] = s.base.MCPExecution.UpstreamProtocol(flag, trust)
	}
	return map[string]any{
		"enabled":          flag,
		"ingress_versions": s.base.MCPExecution.Ingress.Served(flag),
		"upstream_default": s.base.MCPExecution.UpstreamProtocol(flag, nil),
		"upstream_servers": servers,
	}
}

// mcpExecutionServerView is what GET /config says about one boot server. It
// is a closed list of non-trust fields: the endpoint URL, OAuth and token
// exchange profiles, tool grants and credential names stay in the YAML
// (https://m7gtw.com/docs/reference/configuration-parity/, trust is set at boot), so a new field on
// MCPExecutionServer is not served until someone adds it here on purpose.
type mcpExecutionServerView struct {
	ID                  string `json:"id"`
	Auth                string `json:"auth,omitempty"`
	ProtocolVersion     string `json:"protocol_version,omitempty"`
	AllowUserCredential bool   `json:"allow_user_credential"`
	ScheduledHealth     *bool  `json:"scheduled_health,omitempty"`
}

// mcpExecutionView is the mcp_execution block of GET /config under its YAML
// names: effective boot values, read-only. The old top-level
// mcp_tool_search, mcp_openapi, mcp_audit, mcp_ingress and mcp_composition
// keys echoed the same blocks under other names.
// mcpExecutionView serves the safe half of the boot block. c is the live
// configuration, whose console branding the client identity may follow.
func (s *Server) mcpExecutionView(c *config.Config) map[string]any {
	x := s.base.MCPExecution
	protocol := x.ProtocolVersion
	if protocol == "" {
		protocol = config.MCPProtocolLegacy
	}
	servers := make([]mcpExecutionServerView, 0, len(x.Servers))
	for _, srv := range x.Servers {
		servers = append(servers, mcpExecutionServerView{ID: srv.ID, Auth: srv.Auth, ProtocolVersion: srv.ProtocolVersion, AllowUserCredential: srv.AllowUserCredential, ScheduledHealth: srv.ScheduledHealth})
	}
	return map[string]any{
		"protocol_version": protocol,
		"tool_search":      x.ToolSearch.Effective(),
		"openapi":          x.OpenAPI.Effective(),
		"audit":            x.Audit.Effective(),
		"ingress":          x.Ingress.Effective(),
		"composition":      x.Composition.Effective(),
		"apps":             c.MCPExecution.Apps.Effective(),
		"scheduled_health": x.ScheduledHealthDefaults.Effective(),
		"servers":          servers,
		// Public by design: the metadata document URL is the client_id
		// every authorization server and authorization request sees.
		"client_identity": x.EffectiveClientIdentity(c.Branding, c.Features["console_branding"]),
	}
}
