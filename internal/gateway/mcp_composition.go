package gateway

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"slices"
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
		var e *rpcError
		if after, e = composedCursorAfter(cursor, owner); e != nil {
			return nil, e
		}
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
	unavailable := []string{}
	omitted := map[string]bool{}
	// A client that declared MCP Apps also calls a tool by its server's own
	// name, but an own name that reads as a composed one goes to that
	// server (mcpComposedCall). Such a tool is still listed and called by
	// its composed name; the listing names it in shadowed, so the host knows
	// its own name reaches another server.
	ownNames := session.Apps && s.mcpAppsOn(r)
	shadowed := []string{}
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
				omitted[name] = true
				continue
			}
			if _, _, other := composedReading(servers, original); ownNames && other {
				shadowed = append(shadowed, name)
			}
			tool["name"] = name
			meta, _ := tool["_meta"].(map[string]any)
			if meta == nil {
				meta = map[string]any{}
			}
			// The app resource a tool names is offered under this
			// endpoint's own URI for it (mcp_apps).
			namespaceToolUI(meta, id)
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
			omitted[e.name] = true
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
			next = composedCursorFor(owner, lastComposedName(page))
			break
		}
		page = append(page, e.raw)
	}
	result := map[string]any{"tools": page}
	if next != "" {
		result["nextCursor"] = next
	}
	if len(unavailable) > 0 || len(omitted) > 0 || len(shadowed) > 0 {
		meta := map[string]any{}
		if len(unavailable) > 0 {
			meta["m7gtw/unavailable_servers"] = unavailable
		}
		if len(omitted) > 0 {
			names := make([]string, 0, len(omitted))
			for name := range omitted {
				names = append(names, name)
			}
			sort.Strings(names)
			meta["m7gtw/omitted_tools"] = names
		}
		if len(shadowed) > 0 {
			// A duplicate is offered under no name, so it shadows nothing.
			listed := shadowed[:0]
			for _, name := range shadowed {
				if !omitted[name] {
					listed = append(listed, name)
				}
			}
			if len(listed) > 0 {
				sort.Strings(listed)
				meta["m7gtw/shadowed_own_names"] = listed
			}
		}
		if len(meta) > 0 {
			result["_meta"] = meta
		}
	}
	return result, nil
}

// composedCursorFor is the cursor after the entry named after, bound to its
// owner: the session, or the key of a stateless listing.
func composedCursorFor(owner, after string) string {
	raw, _ := json.Marshal(composedCursor{Session: owner, After: after})
	return base64.RawURLEncoding.EncodeToString(raw)
}

// composedCursorAfter reads a cursor of this owner back.
func composedCursorAfter(cursor, owner string) (string, *rpcError) {
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	var c composedCursor
	// A composed resource URI is longer than a tool name: up to 1024 bytes
	// of the server's address, its server segment and a slash, which JSON
	// may write with six-byte escapes (<, >, &). 8 KiB holds the longest.
	if err != nil || len(raw) > 8<<10 || json.Unmarshal(raw, &c) != nil || c.Session != owner || c.After == "" {
		return "", &rpcError{Code: rpcInvalidParams, Message: "Invalid cursor for this session"}
	}
	return c.After, nil
}

func lastComposedName(page []json.RawMessage) string {
	var tool struct {
		Name string `json:"name"`
	}
	_ = json.Unmarshal(page[len(page)-1], &tool)
	return tool.Name
}

// composedReading splits a composed name into a server among servers and
// its tool; ok is false when the name has no such reading.
func composedReading(servers []string, name string) (server, tool string, ok bool) {
	server, tool, ok = strings.Cut(name, config.MCPToolSeparator)
	ok = ok && tool != "" && config.ValidMCPToolName(name) && config.ComposableServerID(server) && slices.Contains(servers, server)
	return server, tool, ok
}

func (s *Server) mcpComposedCall(r *http.Request, k *config.Key, session store.MCPIngressSession, name string, args json.RawMessage) (any, *rpcError) {
	// An unlisted server and a listed one the key cannot use answer alike,
	// so the composition list cannot be probed.
	servers := s.composedServers(r, k)
	if server, tool, ok := composedReading(servers, name); ok {
		// A composed name goes to its server alone, for every client: the
		// per-server path applies that server's trust and grants again, and
		// what it answers (an unknown tool, a server that failed, a
		// connection the user must make) is the answer.
		return s.mcpIngressCallServer(r, session, server, tool, args)
	}
	if session.Apps && s.mcpAppsOn(r) && config.ValidMCPToolName(name) {
		// A name with no composed reading may be a server's own name, as
		// the HTML of an app calls it (mcp_apps.go).
		return s.mcpComposedOwnName(r, k, session, servers, name, args)
	}
	return nil, &rpcError{Code: rpcInvalidParams, Message: "Unknown tool"}
}
