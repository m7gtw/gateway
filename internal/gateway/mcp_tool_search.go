package gateway

import (
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
)

// Authorized MCP tool search. The candidate set is built from the
// same grants that admit a call (registry scopes, boot trust grants or
// console approvals, access-group toolsets) before anything is ranked or
// embedded: a tool the key cannot run never enters a score, a count or an
// embeddings input. Discovery grants nothing; a call still goes through the
// execution route and its own live checks.

// toolDoc is one searchable tool the caller may run.
type toolDoc struct {
	ServerID     string `json:"server_id"`
	ServerName   string `json:"server_name"`
	Tool         string `json:"tool"`
	Description  string `json:"description"`
	Source       string `json:"source"`
	SnapshotID   int64  `json:"approved_snapshot_id,omitempty"`
	SchemaSHA256 string `json:"schema_sha256,omitempty"`
}

// authorizedMCPTools lists the tools k may call, mirroring mcpExecutionAccess
// and the per-tool checks of mcpExecute. It never contacts an upstream.
func (s *Server) authorizedMCPTools(ctx context.Context, r *http.Request, k *config.Key) ([]toolDoc, error) {
	c := s.current(r)
	out := []toolDoc{}
	claimed := map[string]bool{}
	for _, b := range s.base.MCP {
		claimed[b.ID] = true
	}
	for _, b := range s.base.MCPExecution.Servers {
		claimed[b.ID] = true
	}
	for _, registry := range c.MCP {
		if registry.Disabled || registry.Transport != "streamable_http" {
			continue
		}
		permitted := true
		for _, scope := range registry.Scopes {
			permitted = permitted && mcpScopeAllowed(c, k, registry.ID, scope)
		}
		if !permitted {
			continue
		}
		for i := range s.base.MCPExecution.Servers {
			trusted := &s.base.MCPExecution.Servers[i]
			if trusted.ID != registry.ID || trusted.EndpointURL != registry.URL {
				continue
			}
			name := registry.Name
			if name == "" {
				name = registry.ID
			}
			for _, grant := range trusted.Tools {
				if mcpToolAllowed(grant, k) && c.GroupToolAllowed(k.GroupRefs, registry.Scopes, trusted.ID, grant.Name) {
					out = append(out, toolDoc{ServerID: trusted.ID, ServerName: name, Tool: grant.Name, Description: grant.Description, Source: "boot"})
				}
			}
		}
	}
	if c.Features["mcp_connect"] && s.store != nil {
		approved, err := s.store.ListMCPApprovedTools(ctx)
		if err != nil {
			return nil, err
		}
		for _, a := range approved {
			// A console server is trusted only when no boot entry claims its
			// ID, and execution refuses it when an enabled registry entry with
			// that ID has a scope the key fails; a quarantined tool answers 409.
			if claimed[a.ServerID] || a.Quarantined || !registryScopesAdmit(c, k, a.ServerID) || a.Kind == "openapi" && !c.Features["mcp_openapi_tools"] {
				continue
			}
			grant := config.MCPToolGrant{Name: a.Name, AllowedTeamIDs: a.AllowedTeamIDs}
			if mcpToolAllowed(grant, k) && c.GroupToolAllowed(k.GroupRefs, s.mcpRegistryScopes(r, a.ServerID), a.ServerID, a.Name) {
				out = append(out, toolDoc{ServerID: a.ServerID, ServerName: a.ServerName, Tool: a.Name, Description: a.Description, Source: "managed", SnapshotID: a.SnapshotID, SchemaSHA256: a.SchemaSHA256})
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].ServerID != out[j].ServerID {
			return out[i].ServerID < out[j].ServerID
		}
		return out[i].Tool < out[j].Tool
	})
	return out, nil
}

// registryScopesAdmit mirrors the first loop of mcpExecutionAccess: every
// enabled streamable_http registry entry with this ID must admit the key.
func registryScopesAdmit(c *config.Config, k *config.Key, id string) bool {
	for _, registry := range c.MCP {
		if registry.ID != id || registry.Disabled || registry.Transport != "streamable_http" {
			continue
		}
		for _, scope := range registry.Scopes {
			if !mcpScopeAllowed(c, k, registry.ID, scope) {
				return false
			}
		}
	}
	return true
}

// searchTokens lowercases and splits on non-alphanumerics and camelCase, so
// "listOpenIssues" and "list_open_issues" share tokens.
func searchTokens(text string) []string {
	var tokens []string
	var cur []rune
	flush := func() {
		if len(cur) > 1 {
			tokens = append(tokens, strings.ToLower(string(cur)))
		}
		cur = cur[:0]
	}
	var prev rune
	for _, r := range text {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			if unicode.IsUpper(r) && unicode.IsLower(prev) {
				flush()
			}
			cur = append(cur, r)
		default:
			flush()
		}
		prev = r
		if len(tokens) >= 256 {
			break
		}
	}
	flush()
	return tokens
}

// lexicalScores ranks documents with BM25 (k1 1.2, b 0.75); the tool name
// counts twice so a name match outranks an incidental description word. The
// server name is left out: it would match every tool of that server.
func lexicalScores(query string, docs []toolDoc) []float64 {
	q := map[string]bool{}
	for _, t := range searchTokens(query) {
		q[t] = true
	}
	terms := make([]map[string]int, len(docs))
	lengths := make([]int, len(docs))
	df := map[string]int{}
	total := 0
	for i, d := range docs {
		name := searchTokens(d.Tool)
		tokens := append(append(append([]string{}, name...), name...), searchTokens(d.Description)...)
		terms[i] = map[string]int{}
		for _, t := range tokens {
			terms[i][t]++
		}
		for t := range terms[i] {
			df[t]++
		}
		lengths[i] = len(tokens)
		total += len(tokens)
	}
	scores := make([]float64, len(docs))
	if len(docs) == 0 || len(q) == 0 {
		return scores
	}
	avg := float64(total) / float64(len(docs))
	if avg == 0 {
		avg = 1
	}
	n := float64(len(docs))
	for i := range docs {
		for t := range q {
			f := float64(terms[i][t])
			if f == 0 {
				continue
			}
			idf := math.Log(1 + (n-float64(df[t])+0.5)/(float64(df[t])+0.5))
			scores[i] += idf * f * 2.2 / (f + 1.2*(0.25+0.75*float64(lengths[i])/avg))
		}
	}
	return scores
}

// toolVectorCache is a bounded process-local LRU of unit vectors. Keys
// include the caller's team, so one team's cached texts never shorten or
// reveal another team's embedding work.
type toolVectorCache struct {
	mu    sync.Mutex
	order *list.List
	items map[string]*list.Element
	bytes int
}

// toolVectorCacheBytes bounds the cache by memory as well as by entries:
// 65536 vectors of a large model would otherwise hold gigabytes.
const toolVectorCacheBytes = 64 << 20

type cachedVector struct {
	key    string
	vector []float32
}

func (v *toolVectorCache) get(key string) ([]float32, bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.items == nil {
		return nil, false
	}
	e, ok := v.items[key]
	if !ok {
		return nil, false
	}
	v.order.MoveToFront(e)
	return e.Value.(*cachedVector).vector, true
}

func (v *toolVectorCache) remove(key string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if e, ok := v.items[key]; ok {
		v.bytes -= 4 * len(e.Value.(*cachedVector).vector)
		v.order.Remove(e)
		delete(v.items, key)
	}
}

func (v *toolVectorCache) put(key string, vector []float32, limit int) {
	if limit <= 0 || 4*len(vector) > toolVectorCacheBytes {
		return
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.items == nil {
		v.items = map[string]*list.Element{}
		v.order = list.New()
	}
	if e, ok := v.items[key]; ok {
		cached := e.Value.(*cachedVector)
		v.bytes += 4 * (len(vector) - len(cached.vector))
		cached.vector = vector
		v.order.MoveToFront(e)
	} else {
		v.items[key] = v.order.PushFront(&cachedVector{key: key, vector: vector})
		v.bytes += 4 * len(vector)
	}
	for v.order.Len() > limit || v.bytes > toolVectorCacheBytes {
		last := v.order.Back()
		v.order.Remove(last)
		cached := last.Value.(*cachedVector)
		v.bytes -= 4 * len(cached.vector)
		delete(v.items, cached.key)
	}
}

func toFloat32(v []float64) []float32 {
	out := make([]float32, len(v))
	for i, x := range v {
		out[i] = float32(x)
	}
	return out
}

func vectorKey(team, space, text string) string {
	h := sha256.New()
	for _, part := range []string{team, space, text} {
		h.Write([]byte(part))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

func toolEmbeddingText(d toolDoc) string {
	return d.ServerName + ": " + d.Tool + "\n" + d.Description
}

type toolSearchHit struct {
	toolDoc
	Score    float64 `json:"score"`
	Embedded bool    `json:"embedded"`
}

type toolSearchRanking struct {
	Method              string `json:"method"`
	EmbeddingModel      string `json:"embedding_model,omitempty"`
	Candidates          int    `json:"candidates"`
	EmbeddedInputs      int    `json:"embedded_inputs"`
	CachedVectors       int    `json:"cached_vectors"`
	UnembeddedCandidate int    `json:"unembedded_candidates"`
}

// errToolSearchEmbedding carries the status of the refused embeddings call.
type errToolSearchEmbedding struct{ status int }

func (e errToolSearchEmbedding) Error() string { return "tool search embedding refused" }

// rankTools orders the authorized candidates. In embedding mode, at most
// MaxEmbeddingInputs texts (query included) are sent through the caller's
// own key; candidates left unembedded rank after embedded ones, by their
// lexical score, and are counted in the response.
func (s *Server) rankTools(ctx context.Context, r *http.Request, k *config.Key, query string, docs []toolDoc, settings config.MCPToolSearchConfig) ([]toolSearchHit, toolSearchRanking, error) {
	ranking := toolSearchRanking{Method: settings.Mode, Candidates: len(docs)}
	lexical := lexicalScores(query, docs)
	hits := make([]toolSearchHit, len(docs))
	for i, d := range docs {
		hits[i] = toolSearchHit{toolDoc: d, Score: lexical[i]}
	}
	if settings.Mode == config.MCPToolSearchEmbedding && len(docs) > 0 {
		ranking.EmbeddingModel = settings.EmbeddingModel
		c := s.current(r)
		model, ok := c.ResolveModel(settings.EmbeddingModel)
		if !ok || model == nil || model.Disabled {
			return nil, ranking, errToolSearchEmbedding{status: http.StatusServiceUnavailable}
		}
		// The vector space is the alias as it resolves now plus its provider
		// connections: repointing the alias never reuses old vectors.
		spaceRaw, _ := json.Marshal(model)
		spaceSum := sha256.Sum256(append(append(spaceRaw, 0), targetConnections(c, model)...))
		space := hex.EncodeToString(spaceSum[:])
		owner := "team:" + k.Team
		if k.Team == "" {
			owner = "key:" + k.ID
		}
		// The query is never cached: every search makes one embeddings call
		// as this key, so the alias permission, its limits and its budget are
		// checked and charged each time, and no key learns which queries a
		// teammate ran. Only reviewed tool texts are cached, per team.
		vectors := make([][]float32, len(docs))
		keys := make([]string, len(docs))
		misses := []int{}
		for i, d := range docs {
			keys[i] = vectorKey(owner, space, toolEmbeddingText(d))
			if v, ok := s.toolSearchVectors.get(keys[i]); ok {
				vectors[i] = v
				continue
			}
			misses = append(misses, i)
		}
		// The budget goes to the most lexically relevant misses first.
		sort.SliceStable(misses, func(a, b int) bool { return lexical[misses[a]] > lexical[misses[b]] })
		misses = misses[:min(len(misses), settings.MaxEmbeddingInputs-1)]
		inputs := []string{query}
		for _, i := range misses {
			inputs = append(inputs, toolEmbeddingText(docs[i]))
		}
		embedded, err := s.embedAs(withCountedParent(asHelper(ctx, helperToolSearch, requestIDOf(r)), r), k, settings.EmbeddingModel, inputs, requestIDOf(r)+".tool-search")
		if err != nil {
			var refused embeddingStatusError
			if errors.As(err, &refused) {
				return nil, ranking, errToolSearchEmbedding{status: refused.status}
			}
			return nil, ranking, errToolSearchEmbedding{status: http.StatusBadGateway}
		}
		ranking.EmbeddedInputs = len(inputs)
		queryVector := toFloat32(embedded[0])
		for j, i := range misses {
			vectors[i] = toFloat32(embedded[j+1])
			s.toolSearchVectors.put(keys[i], vectors[i], *settings.CacheEntries)
		}
		for i := range hits {
			v := vectors[i]
			if v == nil {
				ranking.UnembeddedCandidate++
				continue
			}
			if len(v) != len(queryVector) {
				// The model behind the alias changed dimensions: drop the
				// stale vector so the next search embeds the text again.
				s.toolSearchVectors.remove(keys[i])
				ranking.UnembeddedCandidate++
				continue
			}
			if !slices.Contains(misses, i) {
				ranking.CachedVectors++
			}
			dot := 0.0
			for j := range v {
				dot += float64(v[j]) * float64(queryVector[j])
			}
			hits[i].Score, hits[i].Embedded = dot, true
		}
	}
	filtered := hits[:0]
	for _, h := range hits {
		// Lexical candidates need a matching term; embedded ones always
		// carry a similarity.
		if h.Embedded || h.Score > 0 {
			filtered = append(filtered, h)
		}
	}
	sort.SliceStable(filtered, func(i, j int) bool {
		a, b := filtered[i], filtered[j]
		if a.Embedded != b.Embedded {
			return a.Embedded
		}
		if a.Score != b.Score {
			return a.Score > b.Score
		}
		if a.ServerID != b.ServerID {
			return a.ServerID < b.ServerID
		}
		return a.Tool < b.Tool
	})
	for i := range filtered {
		filtered[i].Score = math.Round(filtered[i].Score*1e6) / 1e6
	}
	return filtered, ranking, nil
}

func (s *Server) mcpToolSearch(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	c := s.current(r)
	if !c.Features["mcp_tool_search"] || !c.Features["mcp_execution"] || !c.Features["mcp_registry"] {
		problem(w, 404, "feature_disabled", "MCP tool search is disabled")
		return
	}
	if !s.sameOrigin(r) {
		problem(w, 403, "origin_forbidden", "Cross-origin MCP tool search is forbidden")
		return
	}
	k := s.callerFor(w, r, "mcp:execute")
	if k == nil {
		return
	}
	if !s.requireEntitlement(w, r, k, "mcp_execution") || !s.requireEntitlement(w, r, k, "mcp_tool_search") {
		return
	}
	if !hasScope(k, "mcp:read") {
		problem(w, 403, "scope_forbidden", "MCP discovery and execution scopes are required")
		return
	}
	settings := s.base.MCPExecution.ToolSearch.Effective()
	var body struct {
		Query string `json:"query"`
		Limit int    `json:"limit"`
	}
	// 4096 four-byte characters, JSON-escaped, fit in 64 KiB.
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if decoder.Decode(&body) != nil || decoder.Decode(new(any)) != io.EOF {
		problem(w, 400, "invalid_request", "Invalid JSON body")
		return
	}
	body.Query = strings.TrimSpace(body.Query)
	if body.Query == "" || !utf8.ValidString(body.Query) || utf8.RuneCountInString(body.Query) > settings.MaxQueryChars || strings.ContainsRune(body.Query, 0) {
		problem(w, 400, "invalid_request", "query must be 1 to max_query_chars characters")
		return
	}
	if body.Limit == 0 {
		body.Limit = settings.MaxResults
	}
	if body.Limit < 1 || body.Limit > settings.MaxResults {
		problem(w, 400, "invalid_request", "limit must be between 1 and max_results")
		return
	}
	// Search shares the bounded MCP operation slots: each request reads every
	// approval and may embed, so it must not run unbounded beside calls.
	// timeout-policy:local waits for one of the process's MCP operation slots, with no I/O
	admit := time.NewTimer(mcpAdmissionWait)
	defer admit.Stop()
	select {
	case s.heavyLimit <- struct{}{}:
		defer func() { <-s.heavyLimit }()
	case <-admit.C:
		// gateway:problem-policy bounded MCP admission intentionally refuses concurrent work
		problem(w, 503, "mcp_busy", "MCP operation capacity is exhausted")
		return
	case <-r.Context().Done():
		return
	}
	ctx, cancel := s.admissionStepContext(r.Context(), "mcp_tool_search", 20*time.Second)
	defer cancel()
	started := time.Now()
	docs, err := s.authorizedMCPTools(ctx, r, k)
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "MCP approvals are unavailable", err)
		return
	}
	hits, ranking, err := s.rankTools(ctx, r, k, body.Query, docs, settings)
	status := 200
	defer func() {
		// The query text is never logged; only its shape and outcome.
		s.log.InfoContext(r.Context(), "mcp_tool_search", "request_id", requestIDOf(r), "key_id", k.ID, "team_id", k.Team, "method", ranking.Method, "candidates", ranking.Candidates, "embedded_inputs", ranking.EmbeddedInputs, "returned", min(len(hits), body.Limit), "http_status", status, "duration_ms", time.Since(started).Milliseconds())
	}()
	if err != nil {
		var refused errToolSearchEmbedding
		errors.As(err, &refused)
		switch refused.status {
		case http.StatusTooManyRequests:
			status = 429
			// gateway:problem-client the embeddings call of the caller's own key was rate limited or over budget
			problem(w, status, "tool_search_embedding_limited", "The embeddings call of this key was refused by its limits or budget")
		case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusPaymentRequired:
			status = 403
			// gateway:problem-client the caller's key cannot use the configured embeddings alias
			problem(w, status, "tool_search_embedding_forbidden", "This key cannot use the embeddings alias configured for tool search")
		default:
			status = 503
			s.failAs(w, r, "mcp_tool_search_failed", status, "tool_search_embedding_unavailable", "Tool search embeddings are unavailable; nothing was ranked", err)
		}
		return
	}
	if len(hits) > body.Limit {
		hits = hits[:body.Limit]
	}
	corekit.WriteJSON(w, 200, map[string]any{"data": hits, "ranking": ranking})
}
