package gateway

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/lazyregexp"
	"github.com/m7gtw/gateway/internal/store"
)

// The installable skills feed: the published skills granted to the
// calling key's team, in the plugin marketplace format of the coding-agent
// client that installs from a URL (marketplace.json with archive sources and
// their SHA-256). It is never anonymous: every request carries a gateway key
// with the skills:install scope, and both the catalog and each archive are
// filtered by that key's team grants at request time.

const (
	skillMarketplaceName  = "m7gtw"
	skillMarketplaceOwner = "m7gtw"
	skillMarketplacePath  = "/v1/skill-marketplace/marketplace.json"
)

// pluginName is the client's plugin name rule; other skill IDs are not
// listed (the admin preview reports them).
var pluginName = lazyregexp.New(`^[a-z0-9][a-z0-9-]{0,63}$`)

// archiveEpoch fixes every ZIP timestamp so one revision always yields the
// same bytes, and therefore the same SHA-256, on every replica.
var archiveEpoch = time.Date(1980, 1, 1, 0, 0, 0, 0, time.UTC)

func (s *Server) registerSkillMarketplaceRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET "+skillMarketplacePath, s.skillMarketplaceCatalog)
	mux.HandleFunc("GET /v1/skill-marketplace/plugins/{id}/{archive}", s.skillMarketplaceArchive)
	mux.HandleFunc("GET /api/admin/skill-marketplace", s.skillMarketplaceSettings)
}

type marketplaceEntry struct {
	Name        string            `json:"name"`
	Source      marketplaceSource `json:"source"`
	Version     string            `json:"version"`
	Description string            `json:"description"`
}
type marketplaceSource struct {
	Source string `json:"source"`
	URL    string `json:"url"`
	SHA256 string `json:"sha256"`
}
type skillArchive struct {
	id, version, description string
	revision                 int
	body                     []byte
	sha                      string
}

func skillPluginVersion(revision int, contentHash string) string {
	return fmt.Sprintf("%d.0.0+%s", revision, contentHash[:12])
}

// buildSkillArchive packages one revision as a plugin: the manifest and the
// skill's files under skills/<id>/, byte for byte, in sorted order.
func buildSkillArchive(g store.GrantedSkill) (skillArchive, error) {
	v := g.Skill
	a := skillArchive{id: v.ID, revision: g.Revision, version: skillPluginVersion(g.Revision, g.ContentHash), description: v.Description}
	if a.description == "" {
		a.description = v.Name
	}
	manifest, err := json.Marshal(map[string]string{"name": v.ID, "version": a.version, "description": a.description})
	if err != nil {
		return a, err
	}
	files := append([]config.SkillFile{}, v.Files...)
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	add := func(name string, content []byte) error {
		h := &zip.FileHeader{Name: name, Method: zip.Deflate, Modified: archiveEpoch}
		h.SetMode(0o644)
		f, err := w.CreateHeader(h)
		if err == nil {
			_, err = f.Write(content)
		}
		return err
	}
	if err = add(".claude-plugin/plugin.json", manifest); err != nil {
		return a, err
	}
	for _, f := range files {
		if err = add("skills/"+v.ID+"/"+f.Path, []byte(f.Content)); err != nil {
			return a, err
		}
	}
	if err = w.Close(); err != nil {
		return a, err
	}
	a.body = buf.Bytes()
	sum := sha256.Sum256(a.body)
	a.sha = hex.EncodeToString(sum[:])
	return a, nil
}

// skillMarketplaceKey admits a feed request: the flag, a key with the
// skills:install scope (plan rights are checked by callerFor), a team and
// storage.
func (s *Server) skillMarketplaceKey(w http.ResponseWriter, r *http.Request) *config.Key {
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	c := s.current(r)
	if !c.Features["skill_registry"] || !c.Features["skill_marketplace"] {
		problem(w, 404, "feature_disabled", "The skills marketplace is disabled")
		return nil
	}
	if r.URL.RawQuery != "" {
		problem(w, 400, "invalid_request", "The skills marketplace takes no query parameters")
		return nil
	}
	k := s.callerFor(w, r, "skills:install")
	if k == nil {
		return nil
	}
	if k.Team == "" {
		problem(w, 403, "team_required", "The skills marketplace requires a key of an active team")
		return nil
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Skill registry unavailable", errNoStorage)
		return nil
	}
	return k
}

// grantedArchives builds the archives of every installable skill for the
// key's team. Skills whose ID the client cannot use as a plugin name, and,
// under skill_signing, revisions without a verified signature, are left out.
func (s *Server) grantedArchives(w http.ResponseWriter, r *http.Request, k *config.Key, only string) ([]skillArchive, bool) {
	c := s.current(r)
	var policy *config.PlanEntitlementsConfig
	if c.Features["skill_entitlements"] || c.Features["feature_plan_entitlements"] {
		p := c.EntitlementPolicy()
		policy = &p
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	granted, err := s.store.GrantedSkillsForTeam(ctx, c.Skills, k.Team, policy)
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Skill registry temporarily unavailable", err)
		return nil, false
	}
	out := make([]skillArchive, 0, len(granted))
	for _, g := range granted {
		if !pluginName.MatchString(g.Skill.ID) || (only != "" && g.Skill.ID != only) {
			continue
		}
		// With submissions on, content that fails the scan is not delivered,
		// even if it was published before the flag was turned on.
		if c.Features["skill_submissions"] && !config.ScanSkill(g.Skill).Passed {
			continue
		}
		if c.Features["skill_signing"] {
			if state, _ := c.SkillSigning.SkillSignatureState(g.Skill); state != config.SkillSignatureVerified {
				continue
			}
		}
		a, err := buildSkillArchive(g)
		if err != nil {
			s.fail(w, r, 500, "archive_failed", "Skill archive could not be built", err)
			return nil, false
		}
		out = append(out, a)
	}
	return out, true
}

func (s *Server) skillMarketplaceCatalog(w http.ResponseWriter, r *http.Request) {
	k := s.skillMarketplaceKey(w, r)
	if k == nil {
		return
	}
	archives, ok := s.grantedArchives(w, r, k, "")
	if !ok {
		return
	}
	base := s.current(r).SkillMarketplace.Base()
	plugins := make([]marketplaceEntry, 0, len(archives))
	for _, a := range archives {
		plugins = append(plugins, marketplaceEntry{Name: a.id, Version: a.version, Description: a.description, Source: marketplaceSource{Source: "archive", URL: base + "/v1/skill-marketplace/plugins/" + a.id + "/" + a.sha + ".zip", SHA256: a.sha}})
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"name": skillMarketplaceName, "owner": map[string]string{"name": skillMarketplaceOwner}, "plugins": plugins})
}

// skillMarketplaceArchive serves an archive only while its SHA-256 is the
// current one for the key's team: an archive of a superseded, unpublished,
// revoked or ungranted revision answers 404, so a client never installs
// stale content under a current name.
func (s *Server) skillMarketplaceArchive(w http.ResponseWriter, r *http.Request) {
	k := s.skillMarketplaceKey(w, r)
	if k == nil {
		return
	}
	id, archive := r.PathValue("id"), r.PathValue("archive")
	sha, found := strings.CutSuffix(archive, ".zip")
	if !pluginName.MatchString(id) || !found || len(sha) != 64 || strings.Trim(sha, "0123456789abcdef") != "" {
		problem(w, 404, "archive_not_found", "Skill archive not found")
		return
	}
	archives, ok := s.grantedArchives(w, r, k, id)
	if !ok {
		return
	}
	for _, a := range archives {
		if a.id == id && a.sha == sha {
			w.Header().Set("Content-Type", "application/zip")
			w.Header().Set("Content-Disposition", `attachment; filename="`+id+`.zip"`)
			w.Header().Set("Content-Length", fmt.Sprint(len(a.body)))
			_, _ = w.Write(a.body)
			return
		}
	}
	problem(w, 404, "archive_not_found", "Skill archive not found")
}

// skillMarketplaceSettings is the read-only admin view of the feed: whether
// it is on, its URL, its YAML source and the client settings snippet with a
// placeholder key. It never lists any team's skills.
func (s *Server) skillMarketplaceSettings(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.skillsReady(w, r, false); !ok {
		return
	}
	c := s.current(r)
	base := c.SkillMarketplace.Base()
	url := ""
	if base != "" {
		url = base + skillMarketplacePath
	}
	adminJSONResponse(w, map[string]any{
		"enabled": c.Features["skill_marketplace"],
		// The skill_marketplace block under its own name.
		"skill_marketplace": map[string]any{"public_base_url": base},
		"marketplace_url":   url,
		"marketplace_name":  skillMarketplaceName,
		"source":            "yaml",
		"restart_required":  true,
		"key_scope":         "skills:install",
		"plugin_name_rule":  pluginName.String(),
		"signing_required":  c.Features["skill_signing"],
	})
}
