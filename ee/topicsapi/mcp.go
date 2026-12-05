package topicsapi

import (
	"bytes"
	"encoding/json"
	"github.com/m7gtw/gateway/internal/corekit"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
)

// The admin MCP server of Topics: POST /api/admin/topics/mcp
// speaks the Model Context Protocol over Streamable HTTP in its stateless
// form (one JSON-RPC request, one JSON response), so an assistant or a
// coding agent reads Topics with an administrator's own credential: the
// console session, or the admin API's Bearer token. Every tool is a read.
// A tool call runs the same handler as the admin route of the same name,
// with the caller's session: the same permission, the same team and
// organization scope, the same content rule for summary text.

const topicsMCPProtocol = "2025-06-18"

// topicsMCPTool maps a tool to the admin read it runs.
type topicsMCPTool struct {
	name, description string
	// params are the tool's arguments: name to description; required lists
	// the ones a call must carry.
	params   map[string]string
	required []string
	// route builds the read from the arguments: the route pattern, its
	// path values and its query.
	route func(args map[string]string) (pattern string, path map[string]string, query url.Values)
	run   func(s *module) http.HandlerFunc
}

// topicsQuery copies tool arguments into the query of the read; map_id
// and topic_id are the routes' map and topic.
func topicsQuery(args map[string]string, names ...string) url.Values {
	q := url.Values{}
	for _, name := range names {
		v := args[name]
		if v == "" {
			continue
		}
		switch name {
		case "map_id":
			q.Set("map", v)
		case "topic_id":
			q.Set("topic", v)
		default:
			q.Set(name, v)
		}
	}
	return q
}

var topicsMCPTools = []topicsMCPTool{
	{name: "list_topic_facets", description: "The facets Topics describes units by: Intent, Sentiment, Outcome, Issues, Signals (no model) and the teams' own, with their prompts and labels.",
		route: func(map[string]string) (string, map[string]string, url.Values) {
			return "GET /api/admin/topics/facets", nil, nil
		},
		run: func(s *module) http.HandlerFunc { return s.listTopicFacets }},
	{name: "list_topic_maps", description: "The Topics maps the caller sees: live maps of production traffic and snapshots of one slice, with their filter, sampling, facets and state.",
		route: func(map[string]string) (string, map[string]string, url.Values) {
			return "GET /api/admin/topics/maps", nil, nil
		},
		run: func(s *module) http.HandlerFunc { return s.listTopicMaps }},
	{name: "list_topics", description: "The topics of one map and facet with their figures in a window: units and share, spend, p50 and p95 duration, errors, tokens, evaluation pass rate, and the same figures of the previous window.",
		params: map[string]string{"map_id": "the map", "facet": "a facet of the map (default: its first)", "from": "RFC 3339 start (default: 7 days ago)", "to": "RFC 3339 end"}, required: []string{"map_id"},
		route: func(a map[string]string) (string, map[string]string, url.Values) {
			return "GET /api/admin/topics/maps/{id}/topics", map[string]string{"id": a["map_id"]}, topicsQuery(a, "facet", "from", "to")
		},
		run: func(s *module) http.HandlerFunc { return s.listTopicsOfMap }},
	{name: "get_topic", description: "One topic: name, description, figures, trend per day, representative summaries (text only for a caller who may read the team's content) and its model deployments.",
		params: map[string]string{"topic_id": "the topic", "from": "RFC 3339 start", "to": "RFC 3339 end"}, required: []string{"topic_id"},
		route: func(a map[string]string) (string, map[string]string, url.Values) {
			return "GET /api/admin/topics/{id}", map[string]string{"id": a["topic_id"]}, topicsQuery(a, "from", "to")
		},
		run: func(s *module) http.HandlerFunc { return s.getTopic }},
	{name: "list_topic_summaries", description: "The facet summaries of a map's units, newest first, with each unit's topic: all, those of one topic, or the outliers (assignment=outlier). Summary text is returned only for teams whose content the caller may read.",
		params: map[string]string{"map_id": "the map", "facet": "a facet of the map", "topic_id": "one topic", "assignment": "outlier", "limit": "1-200 (default 50)", "cursor": "next_cursor of the previous page"}, required: []string{"map_id", "facet"},
		route: func(a map[string]string) (string, map[string]string, url.Values) {
			return "GET /api/admin/topics/summaries", nil, topicsQuery(a, "map_id", "facet", "topic_id", "assignment", "limit", "cursor")
		},
		run: func(s *module) http.HandlerFunc { return s.listTopicSummaries }},
	{name: "list_topic_assignments", description: "The units of a map with the topic each was assigned, the distance to its centroid and whether a fit or the live assignment placed it; no text.",
		params: map[string]string{"map_id": "the map", "facet": "a facet of the map", "topic_id": "one topic", "assignment": "outlier", "limit": "1-1000 (default 100)", "cursor": "next_cursor of the previous page"}, required: []string{"map_id"},
		route: func(a map[string]string) (string, map[string]string, url.Values) {
			return "GET /api/admin/topics/assignments", nil, topicsQuery(a, "map_id", "facet", "topic_id", "assignment", "limit", "cursor")
		},
		run: func(s *module) http.HandlerFunc { return s.listTopicAssignments }},
}

type mcpRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

func (s *module) mcpResult(w http.ResponseWriter, id json.RawMessage, result any) {
	s.JSON(w, 200, map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
}

func (s *module) mcpError(w http.ResponseWriter, id json.RawMessage, code int, message string) {
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	s.JSON(w, 200, map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": code, "message": message}})
}

func (s *module) topicsMCP(w http.ResponseWriter, r *http.Request) {
	// The session gate, the flag and the plan are the routes' own: the
	// endpoint itself needs topics:read.
	if _, ok := s.topicsReady(w, r, false); !ok {
		return
	}
	raw, ok := s.ReadAdminJSON(w, r, 64<<10)
	if !ok {
		return
	}
	var req mcpRequest
	if json.Unmarshal(raw, &req) != nil || req.JSONRPC != "2.0" || req.Method == "" {
		s.mcpError(w, nil, -32600, "Invalid JSON-RPC request")
		return
	}
	switch req.Method {
	case "initialize":
		s.mcpResult(w, req.ID, map[string]any{"protocolVersion": topicsMCPProtocol, "capabilities": map[string]any{"tools": map[string]any{"listChanged": false}},
			"serverInfo":   map[string]any{"name": "gateway-topics", "title": "Topics", "version": "1"},
			"instructions": "Read-only tools over the gateway's Topics: start with list_topic_maps, then list_topics for a map and facet. Answers are scoped to the caller's teams and organization."})
	case "notifications/initialized", "notifications/cancelled":
		w.WriteHeader(http.StatusAccepted)
	case "ping":
		s.mcpResult(w, req.ID, map[string]any{})
	case "tools/list":
		tools := make([]map[string]any, 0, len(topicsMCPTools))
		for _, t := range topicsMCPTools {
			props := map[string]any{}
			for name, about := range t.params {
				props[name] = map[string]any{"type": "string", "description": about}
			}
			schema := map[string]any{"type": "object", "properties": props, "additionalProperties": false}
			if len(t.required) > 0 {
				schema["required"] = t.required
			}
			tools = append(tools, map[string]any{"name": t.name, "description": t.description, "inputSchema": schema, "annotations": map[string]any{"readOnlyHint": true, "openWorldHint": false}})
		}
		s.mcpResult(w, req.ID, map[string]any{"tools": tools})
	case "tools/call":
		var call struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		if json.Unmarshal(req.Params, &call) != nil {
			s.mcpError(w, req.ID, -32602, "Invalid tool call")
			return
		}
		for _, t := range topicsMCPTools {
			if t.name != call.Name {
				continue
			}
			args := map[string]string{}
			for name, v := range call.Arguments {
				if _, known := t.params[name]; !known {
					s.mcpError(w, req.ID, -32602, "Unknown argument "+strconv.Quote(corekit.BoundText(name, 40)))
					return
				}
				switch x := v.(type) {
				case string:
					args[name] = x
				case float64:
					args[name] = strconv.FormatFloat(x, 'f', -1, 64)
				default:
					s.mcpError(w, req.ID, -32602, "Argument "+name+" takes a string")
					return
				}
			}
			for _, name := range t.required {
				if args[name] == "" {
					s.mcpError(w, req.ID, -32602, "Argument "+name+" is required")
					return
				}
			}
			pattern, path, query := t.route(args)
			// The read runs as the caller: the same request context
			// (session, plan rights), another route.
			inner := r.Clone(r.Context())
			inner.Method, inner.Body, inner.Pattern = "GET", http.NoBody, pattern
			inner.URL = &url.URL{Path: r.URL.Path, RawQuery: query.Encode()}
			for name, value := range path {
				inner.SetPathValue(name, value)
			}
			rec := httptest.NewRecorder()
			t.run(s)(rec, inner)
			body := bytes.TrimSpace(rec.Body.Bytes())
			s.mcpResult(w, req.ID, map[string]any{"content": []any{map[string]any{"type": "text", "text": string(body)}}, "isError": rec.Code >= 400})
			return
		}
		s.mcpError(w, req.ID, -32602, "Unknown tool "+strconv.Quote(corekit.BoundText(call.Name, 60)))
	default:
		s.mcpError(w, req.ID, -32601, "Method not found")
	}
}
