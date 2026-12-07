package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"sort"
	"sync"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

// Public hub listings for MCP servers, agents and skills. Each entry is
// an allowlisted DTO built field by field: never a registry record, URL,
// credential, header, team, grant, approval, tool name or author. Tool names
// are not listed: they are visible only to callers granted each tool. A listing is discovery
// only; access is decided by the unchanged key, scope, team and plan checks.

type publicHubMCPServer struct {
	ID          string   `json:"id"`
	Title       string   `json:"title"`
	Description string   `json:"description"`
	Tags        []string `json:"tags"`
	Transport   string   `json:"transport"`
	ToolsPath   string   `json:"tools_path"`
	CallPath    string   `json:"call_path"`
}

type publicHubAgent struct {
	ID          string   `json:"id"`
	Title       string   `json:"title"`
	Description string   `json:"description"`
	Tags        []string `json:"tags"`
	Endpoint    string   `json:"endpoint"`
	CardPath    string   `json:"card_path"`
}

type publicHubSkill struct {
	ID          string   `json:"id"`
	Title       string   `json:"title"`
	Description string   `json:"description"`
	Tags        []string `json:"tags"`
	Revision    int      `json:"revision"`
	FilesSHA256 string   `json:"files_sha256"`
	Files       []string `json:"files"`
	BundlePath  string   `json:"bundle_path"`
}

func publicHubText(listing config.HubListing, title, description string) (string, string, []string) {
	if listing.Title != "" {
		title = listing.Title
	}
	if listing.Description != "" {
		description = listing.Description
	}
	return title, description, append([]string{}, listing.Tags...)
}

// publicHubEnabled answers the shared public-route preconditions: the page
// flag, the console flag it depends on, and the kind's own disclosure flag.
func publicHubEnabled(c *config.Config, kind string) bool {
	return c.Features["public_model_hub"] && c.Features["ui"] && c.Features[config.HubListingFeature[kind]]
}

func publicHubMCPItems(c *config.Config) []publicHubMCPServer {
	listed := c.PublicHub.Published(config.HubKindMCPServers)
	out := []publicHubMCPServer{}
	if !c.Features["mcp_registry"] {
		return out
	}
	executable := publicHubExecutableMCP(c)
	for _, server := range c.MCP {
		listing, ok := listed[server.ID]
		// Without execution trust the tool paths lead nowhere: not listed.
		if !ok || server.Disabled || !executable[server.ID] {
			continue
		}
		title, description, tags := publicHubText(listing, server.Name, "")
		escaped := url.PathEscape(server.ID)
		out = append(out, publicHubMCPServer{ID: server.ID, Title: title, Description: description, Tags: tags, Transport: server.Transport, ToolsPath: "/v1/mcp/servers/" + escaped + "/tools", CallPath: "/v1/mcp/servers/" + escaped + "/tools/call"})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// publicHubExecutableMCP names the registry servers that can run tools now.
func publicHubExecutableMCP(c *config.Config) map[string]bool {
	out := map[string]bool{}
	if !c.Features["mcp_execution"] {
		return out
	}
	for _, server := range c.MCPExecution.Servers {
		out[server.ID] = true
	}
	return out
}

// publicHubSkillCache bounds anonymous skill reads: at most one
// PostgreSQL read per TTL and listing state, never one per request. Misses
// are serialized, a failure is remembered briefly, and every skill registry
// mutation through the gateway resets it.
type publicHubSkillCache struct {
	mu         sync.Mutex
	key        string
	until      time.Time
	items      []publicHubSkill
	err        error
	filling    chan struct{}
	generation uint64
}

func (c *publicHubSkillCache) reset() {
	c.mu.Lock()
	c.generation++
	c.key, c.items, c.err = "", nil, nil
	c.mu.Unlock()
}

// cachedHubSkills returns the listing and whether a stored failure was replayed.
func (s *Server) cachedHubSkills(ctx context.Context, c *config.Config) ([]publicHubSkill, bool, error) {
	listings, _ := json.Marshal(c.PublicHub.Skills)
	policy := c.PublicHub.CachePolicy()
	// Control version and semantic policy identify a snapshot. Trial refreshes
	// may clone an unchanged config, so its address is not a cache identity.
	key := fmt.Sprintf("%d\x00%t\x00%s\x00%v", s.version.Load(), c.Features["skill_registry"], listings, policy)
	return s.hubSkills.read(ctx, key, policy, func(readCtx context.Context) ([]publicHubSkill, error) {
		return s.publicHubSkillItems(readCtx, c)
	})
}

func (cache *publicHubSkillCache) read(ctx context.Context, key string, policy config.HubCachePolicy, load func(context.Context) ([]publicHubSkill, error)) ([]publicHubSkill, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, policy.ReadTimeoutDuration())
	defer cancel()
	for {
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}
		cache.mu.Lock()
		if err := ctx.Err(); err != nil {
			cache.mu.Unlock()
			return nil, false, err
		}
		if cache.key == key && time.Now().Before(cache.until) {
			items, err := cache.items, cache.err
			cache.mu.Unlock()
			return items, err != nil, err
		}
		if flight := cache.filling; flight != nil {
			cache.mu.Unlock()
			select {
			case <-ctx.Done():
				return nil, false, ctx.Err()
			case <-flight:
				continue
			}
		}
		flight, generation := make(chan struct{}), cache.generation
		cache.filling = flight
		cache.mu.Unlock()
		defer func() {
			cache.mu.Lock()
			cache.filling = nil
			close(flight)
			cache.mu.Unlock()
		}()

		// Never hold the cache lock across I/O. A follower may cancel without
		// waiting for the first caller's database deadline.
		items, err := load(ctx)
		if callerErr := ctx.Err(); callerErr != nil {
			err = callerErr
		}
		cache.mu.Lock()
		// A canceled leader cannot cache its request failure for other callers.
		// Nor can an old fill restore content after a local registry mutation.
		if ctx.Err() == nil && !errors.Is(err, context.Canceled) && generation == cache.generation {
			cache.key, cache.items, cache.err = key, items, err
			cache.until = time.Now().Add(policy.TTLDuration())
			if err != nil {
				cache.items = nil
				cache.until = time.Now().Add(policy.ErrorDuration())
			}
		}
		cache.mu.Unlock()
		return items, false, err
	}
}

func publicHubAgentItems(c *config.Config) []publicHubAgent {
	listed := c.PublicHub.Published(config.HubKindAgents)
	out := []publicHubAgent{}
	if !c.Features["a2a_agents"] {
		return out
	}
	for _, agent := range c.Agents {
		listing, ok := listed[agent.ID]
		// An agent no team may invoke is not advertised. The hub lists A2A
		// agents: its entries carry a card path, which only they have.
		if !ok || agent.Disabled || len(agent.Teams) == 0 || agent.EffectiveProtocol() != config.AgentProtocolA2A {
			continue
		}
		title, description, tags := publicHubText(listing, agent.Name, agent.Description)
		escaped := url.PathEscape(agent.ID)
		out = append(out, publicHubAgent{ID: agent.ID, Title: title, Description: description, Tags: tags, Endpoint: "/a2a/" + escaped, CardPath: "/a2a/" + escaped + "/.well-known/agent-card.json"})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func (s *Server) publicHubSkillItems(ctx context.Context, c *config.Config) ([]publicHubSkill, error) {
	listed := c.PublicHub.Published(config.HubKindSkills)
	out := []publicHubSkill{}
	if !c.Features["skill_registry"] || len(listed) == 0 {
		return out, nil
	}
	if s.store == nil {
		return nil, errNoStorage
	}
	ids := make([]string, 0, len(listed))
	for id := range listed {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	skills, err := s.store.PublishedSkillsForHub(ctx, c.Skills, ids)
	if err != nil {
		return nil, err
	}
	for _, skill := range skills {
		listing, ok := listed[skill.ID]
		if !ok {
			continue
		}
		title, description, tags := publicHubText(listing, skill.Name, skill.Description)
		out = append(out, publicHubSkill{ID: skill.ID, Title: title, Description: description, Tags: tags, Revision: skill.Revision, FilesSHA256: skill.FilesSHA256, Files: append([]string{}, skill.Files...), BundlePath: "/api/v1/admin/skills/" + url.PathEscape(skill.ID) + "/bundle"})
	}
	return out, nil
}

func (s *Server) publicHubList(kind string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		c := s.current(r)
		if !publicHubEnabled(c, kind) {
			problem(w, 404, "feature_disabled", "This public hub listing is disabled")
			return
		}
		var data any
		switch kind {
		case config.HubKindMCPServers:
			data = publicHubMCPItems(c)
		case config.HubKindAgents:
			data = publicHubAgentItems(c)
		default:
			items, replayed, err := s.cachedHubSkills(r.Context(), c)
			if err != nil {
				// Reuse the service failure, never another request's telemetry.
				s.failAs(w, r, "request_failed", 503, "hub_unavailable", "Public skill listing unavailable", err, slog.Bool("cache_replayed", replayed))
				return
			}
			data = items
		}
		corekit.WriteManagedJSON(w, http.StatusOK, map[string]any{"data": data})
	}
}

func (s *Server) publicHubSettingsReady(w http.ResponseWriter, r *http.Request, write bool) bool {
	if !s.requireSession(w, r, write) {
		return false
	}
	if !s.current(r).Features["public_model_hub"] {
		problem(w, 404, "feature_disabled", "Public hub management is disabled")
		return false
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Configuration storage unavailable", errNoStorage)
		return false
	}
	w.Header().Set("Cache-Control", "private, no-store")
	return true
}

type publicHubCandidate struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Status string `json:"status"`
}

// publicHubCandidateNote explains an incomplete candidate list.
type publicHubCandidateNote struct {
	Reason    string `json:"reason"`
	Total     int    `json:"total"`
	Truncated bool   `json:"truncated"`
}

// publicHubCandidateLimit caps the skill candidates read for the console.
var publicHubCandidateLimit = 100

// getPublicHubListings returns the effective listings, their source, the
// kind flags, the registry items that could be listed and the exact public
// preview each public endpoint would return now.
func (s *Server) getPublicHubListings(w http.ResponseWriter, r *http.Request) {
	if !s.publicHubSettingsReady(w, r, false) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), s.current(r).PublicHub.CachePolicy().ReadTimeoutDuration())
	defer cancel()
	if err := s.RefreshControl(ctx); err != nil {
		s.fail(w, r, 503, "configuration_unavailable", "Configuration refresh failed", err)
		return
	}
	s.controlMu.Lock()
	c, version := s.config.Load(), s.version.Load()
	s.controlMu.Unlock()
	if !c.Features["public_model_hub"] {
		problem(w, 404, "feature_disabled", "Public hub management is disabled")
		return
	}
	source := c.PublicHubSource
	if source == "" {
		source = "yaml"
		base := s.base.PublicHub
		if len(base.MCPServers)+len(base.Agents)+len(base.Skills) == 0 && base.Cache == nil {
			source = "default"
		}
	}
	candidates := map[string][]publicHubCandidate{config.HubKindMCPServers: {}, config.HubKindAgents: {}, config.HubKindSkills: {}}
	status := func(disabled bool) string {
		if disabled {
			return "disabled"
		}
		return "active"
	}
	if c.Features["mcp_registry"] {
		executable := publicHubExecutableMCP(c)
		for _, server := range c.MCP {
			state := status(server.Disabled)
			if state == "active" && !executable[server.ID] {
				state = "not_executable"
			}
			candidates[config.HubKindMCPServers] = append(candidates[config.HubKindMCPServers], publicHubCandidate{server.ID, server.Name, state})
		}
	}
	a2aAgents := 0
	for _, agent := range c.Agents {
		if agent.EffectiveProtocol() == config.AgentProtocolA2A {
			a2aAgents++
		}
	}
	notes := map[string]publicHubCandidateNote{config.HubKindMCPServers: {Total: len(candidates[config.HubKindMCPServers])}, config.HubKindAgents: {Total: a2aAgents}, config.HubKindSkills: {}}
	if c.Features["a2a_agents"] {
		for _, agent := range c.Agents {
			if agent.EffectiveProtocol() == config.AgentProtocolA2A {
				candidates[config.HubKindAgents] = append(candidates[config.HubKindAgents], publicHubCandidate{agent.ID, agent.Name, status(agent.Disabled)})
			}
		}
	}
	skills, skillErr := []publicHubSkill{}, error(nil)
	if c.Features["skill_registry"] {
		page, err := s.store.SkillInventory(ctx, c.Skills, nil, store.SkillFilter{Limit: publicHubCandidateLimit}, nil)
		switch {
		case errors.Is(err, store.ErrTeamForbidden):
			notes[config.HubKindSkills] = publicHubCandidateNote{Reason: "skills_unreadable_for_role"}
		case err != nil:
			notes[config.HubKindSkills] = publicHubCandidateNote{Reason: "skills_unavailable"}
		default:
			notes[config.HubKindSkills] = publicHubCandidateNote{Total: page.Total, Truncated: page.Truncated}
			for _, item := range page.Items {
				state := "unpublished"
				switch {
				case item.Disabled || item.Deleted:
					state = "disabled"
				case item.PublishedRevision != nil:
					state = "published"
				}
				candidates[config.HubKindSkills] = append(candidates[config.HubKindSkills], publicHubCandidate{item.ID, item.Name, state})
			}
		}
		if publicHubEnabled(c, config.HubKindSkills) {
			skills, _, skillErr = s.cachedHubSkills(ctx, c)
			if skillErr != nil {
				s.fail(w, r, 503, "hub_unavailable", "Public skill listing unavailable", skillErr)
				return
			}
		}
	}
	features := map[string]bool{}
	for kind := range config.HubListingFeature {
		features[kind] = publicHubEnabled(c, kind)
	}
	preview := map[string]any{
		config.HubKindMCPServers: []publicHubMCPServer{},
		config.HubKindAgents:     []publicHubAgent{},
		config.HubKindSkills:     []publicHubSkill{},
	}
	if features[config.HubKindMCPServers] {
		preview[config.HubKindMCPServers] = publicHubMCPItems(c)
	}
	if features[config.HubKindAgents] {
		preview[config.HubKindAgents] = publicHubAgentItems(c)
	}
	if features[config.HubKindSkills] {
		preview[config.HubKindSkills] = skills
	}
	adminJSONResponse(w, map[string]any{
		"version":          version,
		"source":           source,
		"listings":         c.PublicHub.Clone(),
		"declared":         s.base.PublicHub.Clone(),
		"features":         features,
		"candidates":       candidates,
		"candidate_notes":  notes,
		"preview":          preview,
		"cache_defaults":   (config.HubCachePolicy{}).Effective(),
		"restart_required": false,
	})
}

func (s *Server) putPublicHubListings(w http.ResponseWriter, r *http.Request) {
	s.writePublicHubListings(w, r, false)
}

func (s *Server) revertPublicHubListings(w http.ResponseWriter, r *http.Request) {
	s.writePublicHubListings(w, r, true)
}

func (s *Server) writePublicHubListings(w http.ResponseWriter, r *http.Request, revert bool) {
	if !s.publicHubSettingsReady(w, r, true) {
		return
	}
	raw, ok := readAdminJSONObject(w, r, 256<<10)
	if !ok {
		return
	}
	if publicHubDuplicateMember(raw) {
		problem(w, 400, "invalid_public_hub", "Public hub fields must not repeat")
		return
	}
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(raw, &fields)
	for name := range fields {
		if name != "version" && (revert || name != "listings") {
			problem(w, 400, "invalid_public_hub", "Public hub fields must use exact canonical names for this mutation")
			return
		}
	}
	var input struct {
		Version  *int64                    `json:"version"`
		Listings *config.PublicHubListings `json:"listings"`
	}
	if !decodeAdminJSONBytes(w, raw, &input) {
		return
	}
	if input.Version == nil || *input.Version < 0 || !revert && input.Listings == nil {
		problem(w, 400, "invalid_public_hub", "Version required; PUT requires complete listings; DELETE accepts version only")
		return
	}
	if input.Listings != nil {
		if err := input.Listings.Validate(); err != nil {
			problem(w, 400, "invalid_public_hub", err.Error())
			return
		}
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	if err := s.RefreshControl(ctx); err != nil {
		s.fail(w, r, 503, "configuration_unavailable", "Configuration refresh failed", err)
		return
	}
	s.controlMu.Lock()
	base, version := s.config.Load(), s.version.Load()
	s.controlMu.Unlock()
	if !base.Features["public_model_hub"] {
		problem(w, 404, "feature_disabled", "Public hub management is disabled")
		return
	}
	if version != *input.Version {
		problem(w, 409, "version_conflict", "Configuration changed; reload before saving")
		return
	}
	candidate, err := cloneConfig(base)
	if err != nil {
		s.fail(w, r, 500, "internal_error", "Cannot copy configuration", err)
		return
	}
	if input.Listings != nil {
		candidate.PublicHub = input.Listings.Clone()
	} else {
		candidate.PublicHub = s.base.PublicHub.Clone()
	}
	if err = candidate.ValidateCandidate(); err != nil {
		problem(w, 400, "invalid_public_hub", "Public hub listings are not valid within configuration")
		return
	}
	actor, _ := s.readSession(r)
	version, err = s.store.SetPublicHubListings(store.WithAuditActor(ctx, actor.UserID), input.Listings, *input.Version, requestIDOf(r))
	if errors.Is(err, store.ErrConflict) {
		problem(w, 409, "version_conflict", "Configuration changed; reload before saving")
		return
	}
	if errors.Is(err, store.ErrPublicHubOverrideNotFound) {
		problem(w, 404, "not_found", "No public hub override exists")
		return
	}
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Configuration update unavailable", err)
		return
	}
	if err = s.RefreshControl(ctx); err != nil {
		s.fail(w, r, 503, "configuration_sync_pending", "Update committed; refresh configuration before retrying", err)
		return
	}
	s.log.InfoContext(r.Context(), "admin_public_hub_updated", "revert", revert, "version", version)
	adminJSONResponse(w, map[string]any{"version": version})
}

// publicHubDuplicateMember reports a repeated top-level member, which the
// standard decoder would silently resolve to the last value.
func publicHubDuplicateMember(raw []byte) bool {
	d := json.NewDecoder(bytes.NewReader(raw))
	if t, err := d.Token(); err != nil || t != json.Delim('{') {
		return false
	}
	seen := map[string]bool{}
	for d.More() {
		t, err := d.Token()
		key, ok := t.(string)
		if err != nil || !ok {
			return false
		}
		if seen[key] {
			return true
		}
		seen[key] = true
		var skip json.RawMessage
		if err = d.Decode(&skip); err != nil {
			return false
		}
	}
	_, err := d.Token()
	return err != nil && !errors.Is(err, io.EOF)
}
