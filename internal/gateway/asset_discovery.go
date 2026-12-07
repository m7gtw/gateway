package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
)

// Private asset discovery: one key-authenticated listing of the
// configured aliases, MCP servers, tools, OpenAPI sources and product skills
// the calling key may use. Each kind is read from its authoritative registry
// with that registry's own rules, and only after the kind's flags and the
// key's scopes admit it; the query, the counts and the pages are computed
// over that authorized set only. A result is a reference: it grants nothing,
// and every use still goes through the asset's own route and checks. The
// anonymous /registry research and the published /hub stay separate.

type assetItem struct {
	Kind        string `json:"kind"`
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Owner       string `json:"owner"`
	Source      string `json:"source"`
	Version     string `json:"version,omitempty"`
	Lifecycle   string `json:"lifecycle"`
	Ref         string `json:"ref"`
}

var assetKinds = []string{"model", "mcp_server", "api", "tool", "skill"}

// authorizedAssets collects every asset k may use, kind by kind; a kind the
// key or the operator has not enabled contributes nothing (and no error).
func (s *Server) authorizedAssets(ctx context.Context, r *http.Request, k *config.Key, kinds map[string]bool) ([]assetItem, error) {
	c := s.current(r)
	out := []assetItem{}
	plan, err := s.assetPlan(ctx, c, k)
	if err != nil {
		return nil, err
	}
	if kinds["model"] && (hasScope(k, "route:models") || hasScope(k, "route:*")) {
		for _, m := range declaredModels(r, c, k) {
			source := m.model.Source
			if source == "" {
				source = "yaml"
			}
			out = append(out, assetItem{Kind: "model", ID: m.id, Name: m.id, Description: strings.Join(m.model.Capabilities, ", "), Owner: "operator", Source: source, Lifecycle: "active", Ref: "/v1/models/" + url.PathEscape(m.id)})
		}
	}
	if (kinds["mcp_server"] || kinds["api"]) && c.Features["mcp_registry"] && hasScope(k, "mcp:read") && plan("mcp_registry") {
		servers, err := s.visibleMCPServers(r, k)
		if err != nil {
			return nil, err
		}
		for _, v := range servers {
			kind, source, owner := "mcp_server", "yaml", "operator"
			if v.Source == "console" {
				source, owner = "console", "console"
			}
			if v.Kind == "openapi" {
				kind, source = "api", "openapi"
			}
			if !kinds[kind] {
				continue
			}
			item := assetItem{Kind: kind, ID: v.ID, Name: v.Name, Owner: owner, Source: source, Lifecycle: "active", Ref: "/v1/mcp/servers/" + url.PathEscape(v.ID) + "/tools"}
			if v.Snapshot > 0 {
				item.Version = "snapshot " + strconv.FormatInt(v.Snapshot, 10)
			}
			out = append(out, item)
		}
	}
	if kinds["tool"] && c.Features["mcp_execution"] && c.Features["mcp_registry"] && hasScope(k, "mcp:read") && hasScope(k, "mcp:execute") && plan("mcp_registry") && plan("mcp_execution") {
		tools, err := s.authorizedMCPTools(ctx, r, k)
		if err != nil {
			return nil, err
		}
		for _, t := range tools {
			item := assetItem{Kind: "tool", ID: t.ServerID + "/" + t.Tool, Name: t.Tool, Description: t.Description, Owner: "operator", Source: t.Source, Lifecycle: "approved", Ref: "/v1/mcp/servers/" + url.PathEscape(t.ServerID) + "/tools/call"}
			if t.Source == "boot" {
				item.Lifecycle = "granted"
			}
			if t.SnapshotID > 0 {
				item.Version = "snapshot " + strconv.FormatInt(t.SnapshotID, 10)
			}
			out = append(out, item)
		}
	}
	// Skills are listed only where the skills feed would deliver them: its
	// flags, scope, plan rights and plugin-name rule.
	if kinds["skill"] && c.Features["skill_registry"] && c.Features["skill_marketplace"] && hasScope(k, "skills:install") && k.Team != "" && s.store != nil && plan("skill_registry") && plan("skill_marketplace") {
		var policy *config.PlanEntitlementsConfig
		if c.Features["skill_entitlements"] || c.Features["feature_plan_entitlements"] {
			p := c.EntitlementPolicy()
			policy = &p
		}
		granted, err := s.store.GrantedSkillsForTeam(ctx, c.Skills, k.Team, policy)
		if err != nil {
			return nil, err
		}
		for _, g := range granted {
			if !pluginName.MatchString(g.Skill.ID) {
				continue
			}
			// The same delivery rules as the skills feed: content that fails
			// the scan, or an unverified signature, is not offered.
			if c.Features["skill_submissions"] && !config.ScanSkill(g.Skill).Passed {
				continue
			}
			if c.Features["skill_signing"] {
				if state, _ := c.SkillSigning.SkillSignatureState(g.Skill); state != config.SkillSignatureVerified {
					continue
				}
			}
			ref := skillMarketplacePath
			out = append(out, assetItem{Kind: "skill", ID: g.Skill.ID, Name: g.Skill.Name, Description: g.Skill.Description, Owner: "team:" + g.Skill.Team, Source: "registry", Version: "revision " + strconv.Itoa(g.Revision), Lifecycle: "published", Ref: ref})
		}
	}
	return out, nil
}

// assetPlan answers whether the key's team plan includes a right, the way
// the asset's own route would ask (feature plans or legacy plan rights), so
// a kind outside the plan is left out instead of failing the listing.
func (s *Server) assetPlan(ctx context.Context, c *config.Config, k *config.Key) (func(string) bool, error) {
	switch {
	case c.Features["feature_plan_entitlements"]:
		access, err := s.readFeatureAdmission(ctx, c, k)
		if err != nil {
			return nil, err
		}
		return func(right string) bool { return access != nil && access.rights[right] }, nil
	case c.Features["plan_entitlements"]:
		// Legacy plans gate only what the routes pass to requireEntitlement:
		// mcp_execution for tools. Skills follow GrantedSkillsForTeam.
		repo := s.identityRepository()
		if repo == nil || k.Team == "" {
			return func(right string) bool { return right != "mcp_execution" }, nil
		}
		lookup, cancel := s.admissionStepContext(ctx, "mcp_asset_plan", 2*time.Second)
		execution, err := repo.TeamEntitled(lookup, c.EntitlementPolicy(), k.Team, "mcp_execution")
		cancel()
		if err != nil {
			return nil, err
		}
		return func(right string) bool { return right != "mcp_execution" || execution }, nil
	}
	return func(string) bool { return true }, nil
}

// assetCursor binds a page offset to the exact query, kinds and key, so a
// cursor cannot be replayed against another listing.
type assetCursor struct {
	Offset int    `json:"o"`
	Bind   string `json:"b"`
}

func assetBinding(k *config.Key, query string, kinds []string) string {
	sum := sha256.Sum256([]byte(k.ID + "\x00" + query + "\x00" + strings.Join(kinds, ",")))
	return hex.EncodeToString(sum[:8])
}

func (s *Server) assetDiscovery(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	c := s.current(r)
	if !c.Features["asset_discovery"] {
		problem(w, 404, "feature_disabled", "Asset discovery is disabled")
		return
	}
	if !s.sameOrigin(r) {
		problem(w, 403, "origin_forbidden", "Cross-origin asset discovery is forbidden")
		return
	}
	k := s.caller(w, r)
	if k == nil {
		return
	}
	// The search asks for no scope of its own (each kind checks the scope
	// that lists it), so it is counted here: one request in the key's
	// concurrency caps and RPM counters, like every other key route.
	if !s.countCaller(w, r, k, false) {
		return
	}
	// The caller may bind the request to its organization's aliases.
	c = s.current(r)
	if !s.requireEntitlement(w, r, k, "asset_discovery") {
		return
	}
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		problem(w, 400, "invalid_request", "The query string is malformed")
		return
	}
	for name, values := range q {
		if len(values) != 1 || (name != "q" && name != "kind" && name != "limit" && name != "cursor") {
			problem(w, 400, "invalid_request", "Query parameters are q, kind, limit and cursor, each at most once")
			return
		}
	}
	query := strings.TrimSpace(q.Get("q"))
	if !utf8.ValidString(query) || utf8.RuneCountInString(query) > 256 || strings.ContainsRune(query, 0) {
		problem(w, 400, "invalid_request", "q is at most 256 characters")
		return
	}
	selected := map[string]bool{}
	kindList := []string{}
	if raw := q.Get("kind"); raw != "" {
		for _, kind := range strings.Split(raw, ",") {
			known := false
			for _, k := range assetKinds {
				known = known || k == kind
			}
			if !known || selected[kind] {
				problem(w, 400, "invalid_request", "kind is a comma-separated list of model, mcp_server, api, tool and skill")
				return
			}
			selected[kind] = true
		}
	} else {
		for _, kind := range assetKinds {
			selected[kind] = true
		}
	}
	for _, kind := range assetKinds {
		if selected[kind] {
			kindList = append(kindList, kind)
		}
	}
	limit := 20
	if raw := q.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 100 {
			problem(w, 400, "invalid_request", "limit must be 1-100")
			return
		}
		limit = n
	}
	bind := assetBinding(k, query, kindList)
	offset := 0
	if raw := q.Get("cursor"); raw != "" {
		var cur assetCursor
		if len(raw) > 128 {
			problem(w, 400, "invalid_cursor", "The cursor does not belong to this listing")
			return
		}
		decoded, err := base64.RawURLEncoding.DecodeString(raw)
		if err != nil || json.Unmarshal(decoded, &cur) != nil || cur.Bind != bind || cur.Offset < 1 || cur.Offset > 100000 {
			problem(w, 400, "invalid_cursor", "The cursor does not belong to this listing")
			return
		}
		offset = cur.Offset
	}
	// Each listing reads several registries: it shares the bounded slots of
	// MCP operations and tool search.
	// timeout-policy:local the wait for a heavy-operation slot, an in-process semaphore
	admit := time.NewTimer(mcpAdmissionWait)
	defer admit.Stop()
	select {
	case s.heavyLimit <- struct{}{}:
		defer func() { <-s.heavyLimit }()
	case <-admit.C:
		// gateway:problem-policy bounded admission intentionally refuses concurrent work
		problem(w, 503, "mcp_busy", "Discovery capacity is exhausted")
		return
	case <-r.Context().Done():
		return
	}
	ctx, cancel := s.admissionStepContext(r.Context(), "mcp_asset_discovery", 10*time.Second)
	defer cancel()
	items, err := s.authorizedAssets(ctx, r, k, selected)
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "An asset registry is unavailable", err)
		return
	}
	// Rank only the authorized set; without a query, a stable order by kind.
	if query != "" {
		docs := make([]toolDoc, len(items))
		for i, it := range items {
			docs[i] = toolDoc{Tool: it.Name + " " + strings.ReplaceAll(it.ID, "/", " "), Description: it.Description}
		}
		scores := lexicalScores(query, docs)
		type scored struct {
			item  assetItem
			score float64
		}
		ranked := []scored{}
		for i, it := range items {
			if scores[i] > 0 {
				ranked = append(ranked, scored{it, scores[i]})
			}
		}
		sort.SliceStable(ranked, func(i, j int) bool {
			if ranked[i].score != ranked[j].score {
				return ranked[i].score > ranked[j].score
			}
			if ranked[i].item.Kind != ranked[j].item.Kind {
				return ranked[i].item.Kind < ranked[j].item.Kind
			}
			return ranked[i].item.ID < ranked[j].item.ID
		})
		items = items[:0]
		for _, r := range ranked {
			items = append(items, r.item)
		}
	} else {
		order := map[string]int{}
		for i, kind := range assetKinds {
			order[kind] = i
		}
		sort.SliceStable(items, func(i, j int) bool {
			if items[i].Kind != items[j].Kind {
				return order[items[i].Kind] < order[items[j].Kind]
			}
			return items[i].ID < items[j].ID
		})
	}
	counts := map[string]int{}
	for _, kind := range kindList {
		counts[kind] = 0
	}
	for _, it := range items {
		counts[it.Kind]++
	}
	total := len(items)
	page := []assetItem{}
	if offset < total {
		page = items[offset:min(total, offset+limit)]
	}
	body := map[string]any{"data": page, "total": total, "counts": counts}
	if offset+limit < total {
		raw, _ := json.Marshal(assetCursor{Offset: offset + limit, Bind: bind})
		body["next_cursor"] = base64.RawURLEncoding.EncodeToString(raw)
	}
	s.log.InfoContext(r.Context(), "asset_discovery", "request_id", requestIDOf(r), "key_id", k.ID, "team_id", k.Team, "kinds", strings.Join(kindList, ","), "total", total, "returned", len(page))
	corekit.WriteJSON(w, 200, body)
}
