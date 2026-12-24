package gateway

import (
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

func (s *Server) keyProjects(w http.ResponseWriter, r *http.Request) {
	if !s.identityEnabled(w, r, "identity_management", false) {
		return
	}
	session, _ := s.readSession(r)
	ctx, cancel := s.adminStoreContext(store.WithOrganizationScope(r.Context(), session.OrganizationID), 3*time.Second)
	defer cancel()
	items, err := s.store.KeyProjects(ctx, readerScope(session))
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Projects unavailable", err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	adminJSONResponse(w, map[string]any{"items": items})
}

func (s *Server) writeProject(w http.ResponseWriter, r *http.Request) {
	if !s.identityEnabled(w, r, "identity_management", true) {
		return
	}
	session, _ := s.readSession(r)
	if session.Role != "admin" || session.OrganizationID != "" || session.CustomRoleID != "" {
		problem(w, 403, "project_forbidden", "Global team management access required")
		return
	}
	var input struct {
		config.Project
		Version *int64 `json:"version"`
	}
	if !decodeQuotaGovernanceJSON(w, r, &input, 4096) {
		return
	}
	if input.Version == nil || r.Method == http.MethodPost && *input.Version != 0 ||
		r.Method == http.MethodPut && (*input.Version <= 0 || input.TeamID != r.PathValue("team") || input.ID != r.PathValue("id")) ||
		!config.ValidProject(input.Project) {
		problem(w, 400, "invalid_project", "Provide a valid project, matching team and current version")
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 3*time.Second)
	defer cancel()
	item, err := s.store.WriteProject(ctx, store.Project{Project: input.Project, Version: *input.Version}, requestIDOf(r))
	switch {
	case errors.Is(err, store.ErrIdentityNotFound):
		problem(w, 404, "project_not_found", "Project or team not found")
	case errors.Is(err, store.ErrIdentityDeclared):
		problem(w, 409, "yaml_owned", "Change the project's YAML declaration")
	case errors.Is(err, store.ErrConflict):
		problem(w, 409, "version_conflict", "Project changed; reload before saving")
	case errors.Is(err, store.ErrTeamForbidden):
		problem(w, 403, "project_forbidden", "Project cannot be changed")
	case errors.Is(err, store.ErrQuotaGovernanceInvalid):
		problem(w, 422, "invalid_project", "Project limit reached")
	case err != nil:
		s.fail(w, r, 503, "storage_unavailable", "Project could not be saved", err)
	default:
		adminJSONResponse(w, item)
	}
}

func (s *Server) editKeyOwnership(w http.ResponseWriter, r *http.Request) {
	if !s.identityEnabled(w, r, "identity_management", true) {
		return
	}
	session, _ := s.readSession(r)
	// Use the same authority as the existing owner-rebinding endpoint.
	if session.Role != "admin" || session.CustomRoleID != "" {
		problem(w, 403, "owner_forbidden", "Global key ownership access required")
		return
	}
	var input store.EditKeyOwnershipInput
	raw, ok := readAdminJSONObject(w, r, 16<<10)
	if !ok || !decodeAdminJSONBytes(w, raw, &input) {
		return
	}
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(raw, &fields)
	_, input.OwnerPresent = fields["owner"]
	if _, versionProvided := fields["updated_at"]; !versionProvided {
		problem(w, 400, "invalid_version", "Provide the key's updated_at value")
		return
	}
	if !corekit.SafeIdentityID.MatchString(r.PathValue("id")) || (input.Reason != nil && !config.ValidKeyReason(*input.Reason)) ||
		(input.OwnerPresent && (!s.current(r).Features["identity_ownership"] || config.ValidateOwnerShape(input.Owner) != nil)) {
		problem(w, 400, "invalid_key", "Invalid key ownership metadata")
		return
	}
	ctx, cancel, ok := s.keySecurityWriteContext(w, r)
	if !ok {
		return
	}
	defer cancel()
	k, err := s.store.EditKeyOwnership(ctx, r.PathValue("id"), input, requestIDOf(r))
	switch {
	case errors.Is(err, store.ErrIdentityNotFound):
		problem(w, 404, "key_not_found", "Key not found")
	case errors.Is(err, store.ErrConflict):
		problem(w, 409, "version_conflict", "Key changed; reload before saving")
	case errors.Is(err, store.ErrTeamForbidden):
		problem(w, 403, "team_forbidden", "Key ownership cannot be changed")
	case errors.Is(err, store.ErrOwnerInvalid), errors.Is(err, store.ErrQuotaGovernanceInvalid):
		problem(w, 422, "invalid_key_ownership", "Select an owner and project in the key's team")
	case errors.Is(err, store.ErrKeyPolicy), errors.Is(err, store.ErrKeyFeatureDisabled), errors.Is(err, store.ErrKeyPlanForbidden):
		s.keyLifecycleProblem(w, r, err)
	case err != nil:
		s.fail(w, r, 503, "storage_unavailable", "Key could not be updated", err)
	default:
		s.forgetUnknownKeys()
		adminJSONResponse(w, k)
	}
}
