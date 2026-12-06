package gateway

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// Composed MCP endpoint (mcp_composition): one ingress at /v1/mcp
// over the servers explicitly listed in mcp_execution.composition. Tools are
// named <server>__<tool>; the server part never contains the separator, so
// a name splits at its first "__" without ambiguity. Each server is
// discovered and called through the per-server path with that server's own
// trust, grants, approvals and quarantine, so the composition never grants
// more than the union of what the key may already run server by server: a
// server the key cannot use contributes nothing. Discovery is partial by
// design: a server that fails or exceeds discovery_timeout_seconds is left
// out of that page and named in _meta. Calls are never retried.

func (s *Server) mcpCompositionRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/mcp", func(w http.ResponseWriter, r *http.Request) { s.mcpIngressPost(w, r, "") })
	mux.HandleFunc("GET /v1/mcp", func(w http.ResponseWriter, r *http.Request) { s.mcpIngressStream(w, r, "") })
	mux.HandleFunc("DELETE /v1/mcp", func(w http.ResponseWriter, r *http.Request) { s.mcpIngressDelete(w, r, "") })
	mux.HandleFunc("GET /.well-known/oauth-protected-resource/v1/mcp", func(w http.ResponseWriter, r *http.Request) {
		if !s.current(r).Features["mcp_composition"] {
			problem(w, 404, "not_found", "No protected-resource metadata is published")
			return
		}
		s.mcpIngressResourceMetadata(w, r, "/v1/mcp")
	})
}

// composedServers are the listed servers the key can reach now, in
// configuration order; nothing else is ever composed.
func (s *Server) composedServers(r *http.Request, k *config.Key) []string {
	out := []string{}
	for _, id := range s.base.MCPExecution.Composition.Effective().Servers {
		if config.ComposableServerID(id) && s.mcpIngressReachable(r, k, id) {
			out = append(out, id)
		}
	}
	return out
}

// mcpComposedDiscoveryBudget bounds the discovery of one composed tools/list.
var mcpComposedDiscoveryBudget = 30 * time.Second

type composedCursor struct {
	Session string `json:"s"`
	After   string `json:"a"`
}

func (s *Server) mcpComposedList(r *http.Request, k *config.Key, session store.MCPIngressSession, cursor string) (any, *rpcError) {
	after := ""
	// A stateless (2026-07-28) listing has no session: its cursor is bound
	// to the key instead.
	owner := session.ID
	if owner == "" {
		owner = "k:" + k.ID
	}
	if cursor != "" {
		raw, err := base64.RawURLEncoding.DecodeString(cursor)
		var c composedCursor
		if err != nil || len(raw) > 512 || json.Unmarshal(raw, &c) != nil || c.Session != owner || c.After == "" {
			return nil, &rpcError{Code: rpcInvalidParams, Message: "Invalid cursor for this session"}
		}
		after = c.After
	}
	cfg := s.base.MCPExecution.Composition.Effective()
	servers := s.composedServers(r, k)
	type part struct {
		tools []json.RawMessage
		err   *rpcError
	}
	parts := make([]part, len(servers))
	// Servers are discovered one at a time: each inner operation shares this
	// request's state and takes one bounded MCP slot, so a composed listing
	// never holds more than one slot. The whole discovery is bounded too; a
	// server not reached within it is reported unavailable.
	// timeout-policy:outbound the composed listing discovers each MCP server in turn, each within composition.discovery_timeout_seconds; its trust read has its own admission bound
	overall, stop := context.WithTimeout(r.Context(), mcpComposedDiscoveryBudget)
	defer stop()
	for i, id := range servers {
		if overall.Err() != nil {
			parts[i].err = &rpcError{Code: rpcUnavailable, Message: "Discovery budget exhausted"}
			continue
		}
		ctx, cancel := context.WithTimeout(overall, time.Duration(cfg.DiscoveryTimeoutSeconds)*time.Second)
		result, e := s.mcpIngressList(r.WithContext(ctx), k, id, session, "")
		cancel()
		if e != nil {
			parts[i].err = e
			continue
		}
		parts[i].tools = result.(map[string]any)["tools"].([]json.RawMessage)
	}
	type entry struct {
		name string
		raw  json.RawMessage
	}
	entries := []entry{}
	count := map[string]int{}
	unavailable, omitted := []string{}, []string{}
	snapshotMeta := s.current(r).Features["mcp_composition_snapshot"]
	for i, id := range servers {
		if parts[i].err != nil {
			unavailable = append(unavailable, id)
			continue
		}
		// The reviewed snapshot a console-managed server's tools were approved
		// under; boot servers have none and carry no field.
		var snapshot int64
		if snapshotMeta {
			ctx, cancel := s.admissionStepContext(overall, "mcp_composition_trust", 2*time.Second)
			if trust := s.activeManagedTrust(ctx, r, id); trust != nil {
				snapshot = trust.Snapshot
			}
			cancel()
		}
		for _, raw := range parts[i].tools {
			// UseNumber keeps schema numbers exact.
			var tool map[string]any
			d := json.NewDecoder(bytes.NewReader(raw))
			d.UseNumber()
			if d.Decode(&tool) != nil {
				continue
			}
			original, _ := tool["name"].(string)
			name := id + config.MCPToolSeparator + original
			if !config.ValidMCPToolName(name) {
				// Too long once namespaced: never shortened, which could
				// collide; left out and reported.
				omitted = append(omitted, name)
				continue
			}
			tool["name"] = name
			meta, _ := tool["_meta"].(map[string]any)
			if meta == nil {
				meta = map[string]any{}
			}
			meta["m7gtw/server"] = id
			meta["m7gtw/tool"] = original
			if snapshot > 0 {
				meta["m7gtw/snapshot_id"] = snapshot
			}
			tool["_meta"] = meta
			out, _ := json.Marshal(tool)
			entries = append(entries, entry{name: name, raw: out})
			count[name]++
		}
	}
	unique := entries[:0]
	for _, e := range entries {
		if count[e.name] > 1 {
			// A duplicate composed name is ambiguous: neither is offered.
			omitted = append(omitted, e.name)
			continue
		}
		unique = append(unique, e)
	}
	sort.Slice(unique, func(i, j int) bool { return unique[i].name < unique[j].name })
	page := []json.RawMessage{}
	next := ""
	for _, e := range unique {
		if after != "" && e.name <= after {
			continue
		}
		if len(page) == cfg.PageSize {
			raw, _ := json.Marshal(composedCursor{Session: owner, After: lastComposedName(page)})
			next = base64.RawURLEncoding.EncodeToString(raw)
			break
		}
		page = append(page, e.raw)
	}
	result := map[string]any{"tools": page}
	if next != "" {
		result["nextCursor"] = next
	}
	if len(unavailable) > 0 || len(omitted) > 0 {
		sort.Strings(omitted)
		meta := map[string]any{}
		if len(unavailable) > 0 {
			meta["m7gtw/unavailable_servers"] = unavailable
		}
		if len(omitted) > 0 {
			meta["m7gtw/omitted_tools"] = dedupe(omitted)
		}
		result["_meta"] = meta
	}
	return result, nil
}

func lastComposedName(page []json.RawMessage) string {
	var tool struct {
		Name string `json:"name"`
	}
	_ = json.Unmarshal(page[len(page)-1], &tool)
	return tool.Name
}

func dedupe(sorted []string) []string {
	out := []string{}
	for i, v := range sorted {
		if i == 0 || sorted[i-1] != v {
			out = append(out, v)
		}
	}
	return out
}

func (s *Server) mcpComposedCall(r *http.Request, k *config.Key, session store.MCPIngressSession, name string, args json.RawMessage) (any, *rpcError) {
	server, tool, ok := strings.Cut(name, config.MCPToolSeparator)
	if !ok || tool == "" || !config.ValidMCPToolName(name) || !config.ComposableServerID(server) {
		return nil, &rpcError{Code: rpcInvalidParams, Message: "Unknown tool"}
	}
	// An unlisted server and a listed one the key cannot use answer alike,
	// so the composition list cannot be probed.
	reachable := false
	for _, id := range s.composedServers(r, k) {
		reachable = reachable || id == server
	}
	if !reachable {
		return nil, &rpcError{Code: rpcInvalidParams, Message: "Unknown tool"}
	}
	// The per-server path applies that server's trust and grants again.
	return s.mcpIngressCallServer(r, session, server, tool, args)
}
