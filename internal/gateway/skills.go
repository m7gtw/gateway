package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
)

func (s *Server) registerSkillRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/admin/skills", s.skillsList)
	mux.HandleFunc("GET /api/admin/skills/{id}", s.skillGet)
	mux.HandleFunc("GET /api/admin/skills/{id}/versions", s.skillVersions)
	mux.HandleFunc("GET /api/admin/skills/{id}/versions/{revision}", s.skillVersion)
	mux.HandleFunc("GET /api/admin/skills/{id}/bundle", s.skillBundle)
	mux.HandleFunc("PUT /api/admin/skills/{id}", s.skillSave)
	mux.HandleFunc("POST /api/admin/skills/{id}/publish", s.skillPublish)
	mux.HandleFunc("DELETE /api/admin/skills/{id}", s.skillRemove)
	s.registerSkillMarketplaceRoutes(mux)
	s.registerSkillSubmissionRoutes(mux)
}
func (s *Server) skillsReady(w http.ResponseWriter, r *http.Request, write bool) ([]string, bool) {
	w.Header().Set("Cache-Control", "private, no-store")
	if !s.requireSession(w, r, write) {
		return nil, false
	}
	c := s.current(r)
	if !c.Features["skill_registry"] || write && !c.Features["skill_management"] {
		problem(w, 404, "feature_disabled", "Skill registry operation is disabled")
		return nil, false
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Skill registry unavailable", errNoStorage)
		return nil, false
	}
	session, _ := s.readSession(r)
	if corekit.ScopedConsoleRole(session.Role) {
		return append([]string{}, session.TeamIDs...), true
	}
	return nil, true
}

// errSkillSignatureRequired: skill_signing is on and the revision has no
// signature verified by a boot trusted key.
var errSkillSignatureRequired = errors.New("skill signature required")

func (s *Server) skillFailure(w http.ResponseWriter, r *http.Request, e error) {
	switch {
	case errors.Is(e, store.ErrSkillScanFailed):
		problem(w, 409, "scan_failed", "skill_submissions is on: the revision fails the built-in content scan and cannot be published")
	case errors.Is(e, errSkillSignatureRequired):
		problem(w, 409, "signature_required", "skill_signing is on: the revision needs a signature verified by a trusted publisher key")
	case errors.Is(e, store.ErrSkillNotFound):
		problem(w, 404, "skill_not_found", "Skill or published revision not found")
	case errors.Is(e, store.ErrTeamForbidden):
		problem(w, 403, "role_forbidden", "Current role or memberships do not allow this operation")
	case errors.Is(e, store.ErrSkillBaseChanged):
		problem(w, 409, "base_changed", "Skill YAML changed; review the current base fingerprint")
	case errors.Is(e, store.ErrConflict):
		problem(w, 409, "version_conflict", "Skill version, owner or content changed; reload before retrying")
	case errors.Is(e, store.ErrIdentityNotFound):
		problem(w, 409, "team_inactive", "Skill owner and every granted team must be active")
	case errors.Is(e, store.ErrSkillUnavailable):
		problem(w, 409, "skill_unavailable", "Skill is disabled, unpublished or has inactive references")
	case errors.Is(e, store.ErrSkillCapacity):
		problem(w, 409, "skill_capacity", "Skill or revision capacity reached; history was retained")
	case errors.Is(e, store.ErrSkillIntegrity):
		s.fail(w, r, 409, "skill_integrity_failed", "The stored skill revision does not match its recorded hashes and is not served", e)
	case errors.Is(e, store.ErrInventoryFilter):
		problem(w, 400, "invalid_filter", "Invalid skill inventory filters")
	default:
		s.fail(w, r, 503, "storage_unavailable", "Skill registry temporarily unavailable", e)
	}
}
func skillID(w http.ResponseWriter, r *http.Request) (string, bool) {
	id := r.PathValue("id")
	if !config.ValidPromptID(id) {
		problem(w, 400, "invalid_id", "Invalid skill ID")
		return "", false
	}
	return id, true
}
func skillQuery(r *http.Request, list bool) (store.SkillFilter, error) {
	f := store.SkillFilter{Limit: 25}
	q, e := url.ParseQuery(r.URL.RawQuery)
	if e != nil {
		return f, store.ErrInventoryFilter
	}
	for key, v := range q {
		if !list || (key != "search" && key != "team" && key != "limit" && key != "offset") || len(v) != 1 {
			return f, store.ErrInventoryFilter
		}
	}
	f.Search = q.Get("search")
	f.Team = q.Get("team")
	if f.Team != "" && !corekit.SafeIdentityID.MatchString(f.Team) {
		return f, store.ErrInventoryFilter
	}
	for name, target := range map[string]*int{"limit": &f.Limit, "offset": &f.Offset} {
		if v, ok := q[name]; ok {
			if v[0] == "" {
				return f, store.ErrInventoryFilter
			}
			for _, c := range v[0] {
				if c < '0' || c > '9' {
					return f, store.ErrInventoryFilter
				}
			}
			n, e := strconv.Atoi(v[0])
			if e != nil {
				return f, store.ErrInventoryFilter
			}
			*target = n
		}
	}
	if f.Limit < 1 || f.Limit > 100 || f.Offset < 0 || f.Offset > 10000 || len(f.Search) > 128 || strings.ContainsRune(f.Search, 0) {
		return f, store.ErrInventoryFilter
	}
	return f, nil
}
func (s *Server) skillsList(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.skillsReady(w, r, false)
	if !ok {
		return
	}
	f, e := skillQuery(r, true)
	if e != nil {
		s.skillFailure(w, r, e)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	v, e := s.store.SkillInventory(ctx, s.current(r).Skills, scope, f, s.skillEntitlementPolicy(r))
	if e != nil {
		s.skillFailure(w, r, e)
		return
	}
	adminJSONResponse(w, v)
}
func (s *Server) skillGet(w http.ResponseWriter, r *http.Request)    { s.skillRead(w, r, false) }
func (s *Server) skillBundle(w http.ResponseWriter, r *http.Request) { s.skillRead(w, r, true) }
func (s *Server) skillRead(w http.ResponseWriter, r *http.Request, bundle bool) {
	scope, ok := s.skillsReady(w, r, false)
	if !ok {
		return
	}
	id, ok := skillID(w, r)
	if !ok {
		return
	}
	if _, e := skillQuery(r, false); e != nil {
		s.skillFailure(w, r, e)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	v, e := s.store.SkillDetail(ctx, s.current(r).Skills, scope, id, -1, s.skillEntitlementPolicy(r))
	if e != nil {
		s.skillFailure(w, r, e)
		return
	}
	c := s.current(r)
	v.SignatureStatus, v.SignatureKeyID = c.SkillSigning.SkillSignatureState(v.Skill)
	v.SigningRequired = c.Features["skill_signing"]
	if bundle {
		if v.Entry.Disabled || v.Entry.Deleted || v.Entry.BaseChanged || !v.Entry.ReferencesActive {
			s.skillFailure(w, r, store.ErrSkillUnavailable)
			return
		}
		if v.SigningRequired && v.SignatureStatus != config.SkillSignatureVerified {
			s.skillFailure(w, r, errSkillSignatureRequired)
			return
		}
		if c.Features["skill_submissions"] && !config.ScanSkill(v.Skill).Passed {
			s.skillFailure(w, r, store.ErrSkillScanFailed)
			return
		}
		// Synchronization: the ETag is the revision content hash, so a client
		// holding the current publication revalidates without a new download
		// and any change (files, metadata, grants, signature) is a new tag.
		etag := `"` + v.Entry.ContentHash + `"`
		w.Header().Set("ETag", etag)
		if etagMatches(r.Header.Get("If-None-Match"), etag) {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("Content-Disposition", `attachment; filename="`+id+`.skill.json"`)
		w.Header().Set("X-Content-Type-Options", "nosniff")
	}
	adminJSONResponse(w, v)
}
func (s *Server) skillVersions(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.skillsReady(w, r, false)
	if !ok {
		return
	}
	id, ok := skillID(w, r)
	if !ok {
		return
	}
	if _, e := skillQuery(r, false); e != nil {
		s.skillFailure(w, r, e)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	v, e := s.store.SkillVersions(ctx, s.current(r).Skills, scope, id, s.skillEntitlementPolicy(r))
	if e != nil {
		s.skillFailure(w, r, e)
		return
	}
	adminJSONResponse(w, v)
}
func (s *Server) skillVersion(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.skillsReady(w, r, false)
	if !ok {
		return
	}
	id, ok := skillID(w, r)
	if !ok {
		return
	}
	if _, e := skillQuery(r, false); e != nil {
		s.skillFailure(w, r, e)
		return
	}
	raw := r.PathValue("revision")
	if raw == "" {
		problem(w, 400, "invalid_revision", "Revision must be 0–100")
		return
	}
	for _, c := range raw {
		if c < '0' || c > '9' {
			problem(w, 400, "invalid_revision", "Revision must be 0–100")
			return
		}
	}
	revision, e := strconv.Atoi(raw)
	if e != nil || revision > config.MaxSkillRevisions {
		problem(w, 400, "invalid_revision", "Revision must be 0–100")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	v, e := s.store.SkillVersion(ctx, s.current(r).Skills, scope, id, revision, s.skillEntitlementPolicy(r))
	if e != nil {
		s.skillFailure(w, r, e)
		return
	}
	adminJSONResponse(w, v)
}
func (s *Server) skillSave(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.skillsReady(w, r, true); !ok {
		return
	}
	id, ok := skillID(w, r)
	if !ok {
		return
	}
	if _, e := skillQuery(r, false); e != nil {
		s.skillFailure(w, r, e)
		return
	}
	var in struct {
		Version         *int64                  `json:"version"`
		BaseFingerprint *string                 `json:"base_fingerprint"`
		Skill           *config.SkillDefinition `json:"skill"`
	}
	raw, valid := readSkillMutationJSONObject(w, r, config.MaxSkillJSONBytes, "skill")
	if !valid || !decodeAdminJSONBytes(w, raw, &in) {
		return
	}
	var object map[string]json.RawMessage
	_ = json.Unmarshal(raw, &object)
	parsed, parseErr := config.DecodeSkillJSON(object["skill"])
	if parseErr != nil {
		problem(w, 400, "invalid_skill_shape", "Skill fields must match the required UTF-8 JSON schema")
		return
	}
	in.Skill = &parsed
	if in.Version == nil || *in.Version < 0 || in.BaseFingerprint == nil || in.Skill == nil || in.Skill.ID != id {
		problem(w, 400, "invalid_request", "Skill, matching ID, version and base fingerprint are required")
		return
	}
	if e := config.ValidateSkill(*in.Skill); e != nil || in.Skill.Published {
		problem(w, 422, "invalid_skill", "A bounded valid UTF-8 skill draft with published=false is required")
		return
	}
	// Unsigned drafts are allowed; a signature that is present must verify
	// while skill_signing is on, so a bad one is caught at save, not publish.
	if c := s.current(r); c.Features["skill_signing"] && in.Skill.Signature != nil {
		if state, _ := c.SkillSigning.SkillSignatureState(*in.Skill); state != config.SkillSignatureVerified {
			problem(w, 422, "invalid_skill_signature", "The signature does not verify with a trusted publisher key ("+state+")")
			return
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	v, e := s.store.SaveSkill(ctx, s.current(r).Skills, *in.Skill, *in.Version, *in.BaseFingerprint, telemetry.FromContext(r.Context()).RequestID)
	if e != nil {
		s.skillFailure(w, r, e)
		return
	}
	s.hubSkills.reset()
	adminJSONResponse(w, v)
}
func (s *Server) skillPublish(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.skillsReady(w, r, true); !ok {
		return
	}
	id, ok := skillID(w, r)
	if !ok {
		return
	}
	if _, e := skillQuery(r, false); e != nil {
		s.skillFailure(w, r, e)
		return
	}
	var in struct {
		Version         *int64  `json:"version"`
		BaseFingerprint *string `json:"base_fingerprint"`
		Revision        *int    `json:"revision"`
	}
	raw, valid := readSkillMutationJSONObject(w, r, 16<<10, "revision")
	if !valid || !decodeAdminJSONBytes(w, raw, &in) {
		return
	}

	if in.Version == nil || *in.Version < 0 || in.BaseFingerprint == nil || in.Revision == nil || *in.Revision < 0 || *in.Revision > config.MaxSkillRevisions {
		problem(w, 400, "invalid_request", "Version, base fingerprint and revision 0–100 are required")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	v, e := s.store.PublishSkillChecked(ctx, s.current(r).Skills, id, *in.Version, *in.BaseFingerprint, *in.Revision, telemetry.FromContext(r.Context()).RequestID, s.skillScanGate(r))
	if e != nil {
		s.skillFailure(w, r, e)
		return
	}
	s.hubSkills.reset()
	adminJSONResponse(w, v)
}
func (s *Server) skillRemove(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.skillsReady(w, r, true); !ok {
		return
	}
	id, ok := skillID(w, r)
	if !ok {
		return
	}
	if _, e := skillQuery(r, false); e != nil {
		s.skillFailure(w, r, e)
		return
	}
	var in struct {
		Version         *int64  `json:"version"`
		BaseFingerprint *string `json:"base_fingerprint"`
		Mode            string  `json:"mode"`
	}
	raw, valid := readSkillMutationJSONObject(w, r, 16<<10, "mode")
	if !valid || !decodeAdminJSONBytes(w, raw, &in) {
		return
	}

	if in.Version == nil || *in.Version < 0 || in.BaseFingerprint == nil || (in.Mode != "disable" && in.Mode != "revert") {
		problem(w, 400, "invalid_request", "Version, base fingerprint and mode disable|revert are required")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	v, e := s.store.RemoveSkill(ctx, s.current(r).Skills, id, *in.Version, *in.BaseFingerprint, in.Mode, telemetry.FromContext(r.Context()).RequestID)
	if e != nil {
		s.skillFailure(w, r, e)
		return
	}
	s.hubSkills.reset()
	adminJSONResponse(w, v)
}

// Plan rights intersect the granted team memberships; they never create a grant.
// Global readers remain governed by their global resource permissions.
func (s *Server) skillEntitlementPolicy(r *http.Request) *config.PlanEntitlementsConfig {
	c := s.current(r)
	session, _ := s.readSession(r)
	if (!c.Features["skill_entitlements"] && !c.Features["feature_plan_entitlements"]) || !corekit.ScopedConsoleRole(session.Role) {
		return nil
	}
	policy := c.EntitlementPolicy()
	return &policy
}

// Skill control values must use exact JSON property names. Case-insensitive
// struct matching must not replace a reviewed version, fingerprint or mode.
func readSkillMutationJSONObject(w http.ResponseWriter, r *http.Request, maxBytes int64, resource string) ([]byte, bool) {
	raw, ok := readAdminJSONObject(w, r, maxBytes)
	if !ok {
		return nil, false
	}
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(raw, &fields)
	for name := range fields {
		if name != "version" && name != "base_fingerprint" && name != resource {
			problem(w, 400, "invalid_request", "Skill mutation fields must use exact canonical names")
			return nil, false
		}
	}
	return raw, true
}

// skillPublicationGate is checked inside the publish transaction against the
// exact revision being published.
func (s *Server) skillPublicationGate(r *http.Request) func(config.SkillDefinition) error {
	c := s.current(r)
	if !c.Features["skill_signing"] {
		return nil
	}
	signing := c.SkillSigning.Clone()
	return func(v config.SkillDefinition) error {
		if state, _ := signing.SkillSignatureState(v); state != config.SkillSignatureVerified {
			return errSkillSignatureRequired
		}
		return nil
	}
}

// etagMatches applies If-None-Match: a list of tags, weak comparison, or *.
func etagMatches(header, etag string) bool {
	for _, tag := range strings.Split(header, ",") {
		tag = strings.TrimPrefix(strings.TrimSpace(tag), "W/")
		if tag == "*" || tag == etag {
			return true
		}
	}
	return false
}
