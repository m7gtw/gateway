package gateway

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/store"
)

var routeScopes = map[string]bool{
	"route:*": true, "route:models": true, "route:chat": true, "route:responses": true, "route:messages": true, "route:generate_content": true,
	"route:embeddings": true, "route:images": true, "route:audio_speech": true,
	"route:audio_transcriptions": true, "route:video": true, "route:rerank": true,
	"route:decisions": true, "route:systemone": true, "route:moderations": true, "route:realtime": true, "route:ocr": true, "route:code_assist": true,
	"mcp:read":    true,
	"mcp:execute": true,
	// Team-scoped like the stores themselves, so team administrators may grant them.
	"vector_store:read":  true,
	"vector_store:write": true,
	"scores:write":       true,
	// Upload an agent transcript to the team's runs.
	"traces:write": true,
	// Read the team's traces and evaluation
	// results, and keep its evaluators as code.
	"traces:read":      true,
	"evaluations:read": true,
	"evaluators:read":  true,
	"evaluators:write": true,
	// The team's review queues and comments.
	"reviews:read":   true,
	"reviews:write":  true,
	"evals:read":     true,
	"prompts:read":   true,
	"prompts:render": true,
	"evals:write":    true,
	"batches:write":  true,
	"agents:invoke":  true,
	// Read the team's installable skills feed.
	"skills:install": true,
}

// Every inference capability is a grantable route scope; deriving it keeps
// a new capability (ocr, realtime) from being unusable on managed keys.
func init() {
	for capability := range config.Capabilities {
		routeScopes["route:"+capability] = true
	}
}

func (s *Server) identityEnabled(w http.ResponseWriter, r *http.Request, feature string, write bool) bool {
	if !s.requireSession(w, r, write) {
		return false
	}
	if !s.current(r).Features[feature] {
		problem(w, 404, "feature_disabled", "Feature is disabled")
		return false
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Identity storage unavailable", errNoStorage)
		return false
	}
	return true
}

func decodeIdentity(w http.ResponseWriter, r *http.Request, dst any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if d.Decode(dst) != nil || d.Decode(new(any)) != io.EOF {
		problem(w, 400, "invalid_request", "Invalid JSON body")
		return false
	}
	return true
}

func (s *Server) listTeams(w http.ResponseWriter, r *http.Request) {
	if !s.identityEnabled(w, r, "team_management", false) {
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 3*time.Second)
	defer cancel()
	session, ok := s.readSession(r)
	if !ok {
		s.refuseSession(w, r, "Admin session required")
		return
	}
	var items []store.Team
	var err error
	if corekit.ScopedConsoleRole(session.Role) {
		items, err = s.store.ListTeamsInScope(ctx, session.TeamIDs)
	} else {
		items, err = s.store.ListTeams(ctx)
	}
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Teams unavailable", err)
		return
	}
	for i := range items {
		withYAMLRequire(s.current(r), &items[i])
	}
	if s.current(r).Features["team_policy_enforcement"] {
		ids := make([]string, len(items))
		for i := range items {
			ids[i] = items[i].ID
		}
		overrides, err := s.store.TeamPolicyOverrides(ctx, ids)
		if err != nil {
			s.fail(w, r, 503, "storage_unavailable", "Team policies unavailable", err)
			return
		}
		for i := range items {
			policy := baseTeamPolicy(s.current(r), items[i].ID)
			source := "default"
			if policy != nil {
				source = "yaml"
			}
			if override, ok := overrides[items[i].ID]; ok {
				policy = &override
				source = "console"
			}
			view := &store.TeamPolicyView{AllowedModels: []string{}, Scopes: []string{}, Source: source}
			if policy != nil {
				view.AllowedModels = append(view.AllowedModels, policy.AllowedModels...)
				view.Scopes = append(view.Scopes, policy.Scopes...)
			}
			items[i].Policy = view
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"data": items})
}

func (s *Server) createTeam(w http.ResponseWriter, r *http.Request) {
	if !s.identityEnabled(w, r, "team_management", true) {
		return
	}
	var input struct {
		Name           string
		OrganizationID string `json:"organization_id"`
	}
	if !decodeIdentity(w, r, &input) {
		return
	}
	input.Name = strings.TrimSpace(input.Name)
	if len(input.Name) < 2 || len(input.Name) > 128 || strings.ContainsAny(input.Name, "\r\n\x00") {
		problem(w, 400, "invalid_team", "Team name is invalid")
		return
	}
	org := config.DefaultOrganizationID
	if session, _ := s.readSession(r); session.OrganizationID != "" {
		// An organization admin creates teams only in its own
		// organization; naming another one is refused, never followed.
		if input.OrganizationID != "" && input.OrganizationID != session.OrganizationID {
			problem(w, 403, "organization_forbidden", "An organization admin creates teams only in its own organization")
			return
		}
		input.OrganizationID = ""
		org = session.OrganizationID
	}
	if input.OrganizationID != "" {
		// Choosing the organization is moving a team between tenants, so it
		// needs the same permission as the move itself.
		if !s.current(r).Features["organization_management"] || !organizationRef.MatchString(input.OrganizationID) {
			problem(w, 400, "invalid_team", "organization_id requires organization_management and a valid organization")
			return
		}
		if session, _ := s.readSession(r); !consolePermissions(session.Role)["organizations:manage"] {
			problem(w, 403, "forbidden", "Choosing the organization requires organizations:manage")
			return
		}
		org = input.OrganizationID
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 3*time.Second)
	defer cancel()
	team, err := s.store.CreateTeamInOrganization(ctx, input.Name, org, requestIDOf(r))
	if errors.Is(err, store.ErrIdentityNotFound) {
		problem(w, 404, "organization_not_found", "Organization not found")
		return
	}
	if errors.Is(err, store.ErrIdentityExists) {
		problem(w, 409, "team_exists", "Generated team ID collision; retry")
		return
	}
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Team could not be created", err)
		return
	}
	withYAMLRequire(s.current(r), &team)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(201)
	_ = json.NewEncoder(w).Encode(team)
}

func (s *Server) updateTeam(w http.ResponseWriter, r *http.Request) {
	if !s.identityEnabled(w, r, "team_management", true) {
		return
	}
	id := r.PathValue("id")
	if !corekit.SafeIdentityID.MatchString(id) {
		problem(w, 400, "invalid_team", "Invalid team ID")
		return
	}
	var input struct {
		Name    string `json:"name"`
		Version *int64 `json:"version"`
	}
	if !decodeIdentity(w, r, &input) {
		return
	}
	input.Name = strings.TrimSpace(input.Name)
	if len(input.Name) < 2 || len(input.Name) > 128 || strings.ContainsAny(input.Name, "\r\n\x00") || input.Version == nil || *input.Version < 0 {
		problem(w, 400, "invalid_team", "Team name or version is invalid")
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 3*time.Second)
	defer cancel()
	team, err := s.store.UpdateTeam(ctx, id, input.Name, *input.Version, requestIDOf(r))
	switch {
	case errors.Is(err, store.ErrIdentityDeclared):
		problem(w, 409, "yaml_owned", "YAML teams must be changed by the operator")
	case errors.Is(err, store.ErrConflict):
		problem(w, 409, "version_conflict", "Team changed; reload before saving")
	case errors.Is(err, store.ErrIdentityNotFound):
		problem(w, 404, "team_not_found", "Team not found")
	case err != nil:
		s.fail(w, r, 503, "storage_unavailable", "Team could not be updated", err)
	default:
		withYAMLRequire(s.current(r), &team)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(team)
	}
}

func (s *Server) deleteTeam(w http.ResponseWriter, r *http.Request) {
	if !s.identityEnabled(w, r, "team_deletion", true) {
		return
	}
	id := r.PathValue("id")
	if !corekit.SafeIdentityID.MatchString(id) {
		problem(w, 400, "invalid_team", "Invalid team ID")
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 3*time.Second)
	defer cancel()
	err := s.store.DeleteTeam(ctx, id, requestIDOf(r))
	if errors.Is(err, store.ErrIdentityDeclared) {
		problem(w, 409, "yaml_owned", "YAML teams must be changed by the operator")
		return
	}
	if errors.Is(err, store.ErrIdentityNotFound) {
		problem(w, 404, "team_not_found", "Team not found")
		return
	}
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Team could not be deleted", err)
		return
	}
	s.forgetUnknownKeys()
	w.WriteHeader(204)
}

func (s *Server) listKeys(w http.ResponseWriter, r *http.Request) {
	if !s.identityEnabled(w, r, "identity_management", false) {
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 3*time.Second)
	defer cancel()
	session, _ := s.readSession(r)
	var items []store.ManagedKey
	var err error
	if r.URL.Query().Get("source") != "yaml" {
		if corekit.ScopedConsoleRole(session.Role) {
			items, err = s.store.ListManagedKeysInScope(store.WithOrganizationScope(ctx, session.OrganizationID), readerScope(session))
		} else {
			items, err = s.store.ListManagedKeys(ctx)
		}
	} else {
		items = []store.ManagedKey{}
	}
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Keys unavailable", err)
		return
	}
	var declared []store.ManagedKey
	for _, k := range s.current(r).Keys {
		declared = append(declared, store.ManagedKey{ID: k.ID, CreatedBy: "yaml", ProjectID: k.ProjectID, Reason: k.Reason, Tags: config.CloneUsageTags(k.Tags), Alias: k.ID, Kind: k.Kind, Principal: k.Principal, Team: k.Team, AllowedModels: k.AllowedModels, Scopes: k.Scopes, ExpiresAt: k.ExpiresAt, Source: "yaml", AllowedSourceCIDRs: append([]string{}, k.AllowedSourceCIDRs...), Owner: config.CloneKeyOwner(k.Owner), Require: k.Require.Clone()})
	}
	yamlKeys, err := s.store.DeclaredKeyOwnership(store.WithOrganizationScope(ctx, session.OrganizationID), declared, readerScope(session))
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Declared keys unavailable", err)
		return
	}
	items = append(items, yamlKeys...)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"data": items})
}

func (s *Server) createKey(w http.ResponseWriter, r *http.Request) {
	if !s.identityEnabled(w, r, "identity_management", true) {
		return
	}
	var input struct {
		AllowedSourceCIDRs json.RawMessage   `json:"allowed_source_cidrs"`
		Alias              string            `json:"alias"`
		Kind               string            `json:"kind"`
		Principal          string            `json:"principal"`
		Team               string            `json:"team"`
		AllowedModels      []string          `json:"allowed_models"`
		Scopes             []string          `json:"scopes"`
		ExpiresAt          json.RawMessage   `json:"expires_at"`
		ExpiresIn          json.RawMessage   `json:"expires_in"`
		Tags               map[string]string `json:"tags"`
		OrganizationID     string            `json:"organization_id"`
		ProjectID          string            `json:"project_id"`
		Reason             string            `json:"reason"`
		Owner              *config.KeyOwner  `json:"owner"`
		// Require adds to the team's attribution requirement.
		Require *config.AttributionRequirement `json:"require"`
	}
	raw, ok := readAdminJSONObject(w, r, 16<<10)
	if !ok {
		return
	}
	var fields map[string]json.RawMessage
	err := json.Unmarshal(raw, &fields)
	if err != nil {
		problem(w, 400, "invalid_request", "Key fields must be unique canonical names")
		return
	}
	for name := range fields {
		if name != "expires_at" && name != "expires_in" && string(fields[name]) == "null" {
			problem(w, 400, "invalid_request", "Non-null key fields required")
			return
		}
		if name != "alias" && name != "kind" && name != "principal" && name != "team" && name != "allowed_models" && name != "scopes" && name != "expires_at" && name != "expires_in" && name != "tags" && name != "owner" && name != "require" && name != "allowed_source_cidrs" && name != "organization_id" && name != "project_id" && name != "reason" {
			problem(w, 400, "invalid_request", "Unexpected key field")
			return
		}
	}
	if !decodeAdminJSONBytes(w, raw, &input) {
		return
	}
	cidrs := []string{}
	if input.AllowedSourceCIDRs != nil {
		cidrs, err = decodeSourceCIDRArray(input.AllowedSourceCIDRs)
		if err != nil {
			problem(w, 400, "invalid_source_cidrs", "Source CIDRs must be up to 64 valid unique prefixes")
			return
		}
	}
	input.Alias, input.Principal = strings.TrimSpace(input.Alias), strings.TrimSpace(input.Principal)
	if len(input.Alias) < 2 || len(input.Alias) > 128 || len(input.Principal) < 2 || len(input.Principal) > 128 || strings.ContainsAny(input.Alias+input.Principal, "\r\n\x00") || !corekit.SafeIdentityID.MatchString(input.Team) || !config.ValidKeyKind(input.Kind) || len(input.Scopes) == 0 || len(input.Scopes) > 16 || len(input.AllowedModels) == 0 || len(input.AllowedModels) > 100 {
		problem(w, 400, "invalid_key", "Invalid key metadata")
		return
	}
	if !config.ValidKeyReason(input.Reason) {
		problem(w, 400, "invalid_reason", "Reason must be at most 512 UTF-8 bytes")
		return
	}
	validModels := map[string]bool{}
	s.controlMu.Lock()
	modelSnapshot, modelVersion := s.config.Load(), s.version.Load()
	s.controlMu.Unlock()
	for _, m := range modelSnapshot.Models {
		if !m.Disabled {
			validModels[m.ID] = true
		}
	}
	seen := map[string]bool{}
	for _, model := range input.AllowedModels {
		if (!validModels[model] && model != "*" && !(modelSnapshot.Features["access_groups"] && modelSnapshot.KnownGroupRef(model))) || seen["model:"+model] {
			problem(w, 400, "invalid_models", "Unknown or duplicate model")
			return
		}
		seen["model:"+model] = true
	}
	session, ok := s.readSession(r)
	if !ok {
		s.refuseSession(w, r, "Admin session required")
		return
	}
	if session.Role == "team_admin" && seen["model:*"] {
		problem(w, 403, "scope_forbidden", "Team administrators must select explicit models")
		return
	}
	for _, scope := range input.Scopes {
		// metrics:read reads every team's series: global admins only.
		if scope == metricsReadScope && !seen["scope:"+scope] {
			if session.Role != "admin" {
				problem(w, 403, "scope_forbidden", "Only global administrators grant metrics:read")
				return
			}
			seen["scope:"+scope] = true
			continue
		}
		// mcp:management and mcp:artifacts let the key act as its owner on
		// the gateway's own tools: global admins only, without a custom
		// role's ceiling.
		if slices.Contains(gatewayToolScopes, scope) && !seen["scope:"+scope] {
			if session.Role != "admin" || session.CustomRoleID != "" {
				problem(w, 403, "scope_forbidden", "Only global administrators grant "+scope)
				return
			}
			seen["scope:"+scope] = true
			continue
		}
		if !routeScopes[scope] || seen["scope:"+scope] {
			problem(w, 400, "invalid_scopes", "Unknown or duplicate scope")
			return
		}
		seen["scope:"+scope] = true
	}
	if session.Role == "team_admin" && (seen["scope:route:*"] || seen["scope:mcp:read"] || seen["scope:mcp:execute"]) {
		problem(w, 403, "scope_forbidden", "Team administrators must select explicit inference routes")
		return
	}
	if input.Owner == nil && modelSnapshot.Features["identity_ownership"] && config.ValidConsoleUserID(session.UserID) {
		input.Owner = &config.KeyOwner{Kind: config.OwnerKindUser, ID: session.UserID}
	}
	if input.Owner != nil {
		if !modelSnapshot.Features["identity_ownership"] {
			problem(w, 400, "ownership_disabled", "Key ownership is disabled")
			return
		}
		if config.ValidateOwnerShape(input.Owner) != nil {
			problem(w, 400, "invalid_owner", "Owner must be user:<id> or workload:<id>")
			return
		}
		if session.Role != "admin" && (input.Owner.Kind != config.OwnerKindUser || input.Owner.ID != session.UserID) {
			problem(w, 403, "owner_forbidden", "Only global administrators assign another key owner")
			return
		}
	}
	require := config.AttributionRequirement{}.Clone()
	if input.Require != nil {
		require = input.Require.Clone()
		if err := modelSnapshot.AttributionRequirementUsable(require); err != nil {
			problem(w, 400, "invalid_require", "Invalid require: "+err.Error())
			return
		}
	}
	if !s.keyWithinTeamCeiling(w, r, modelSnapshot, input.Team, input.AllowedModels, input.Scopes) {
		return
	}
	if !s.keyWithinOrganizationCeiling(w, r, input.Team, input.AllowedModels) {
		return
	}
	expiry, expiresIn, err := decodeKeyExpiry(fields)
	if err != nil {
		problem(w, 400, "invalid_expiry", "Choose Never, a positive duration, or an absolute RFC3339 expiry")
		return
	}
	if rawTags, present := fields["tags"]; present {
		if len(rawTags) == 0 || string(rawTags) == "null" || len(input.Tags) > 16 {
			problem(w, 400, "invalid_key_tags", "Tags must be an object of up to 16 slug pairs")
			return
		}
		for name, value := range input.Tags {
			if !config.ValidUsageTagToken(name) || !config.ValidUsageTagToken(value) {
				problem(w, 400, "invalid_key_tags", "Tags must be 1–64 byte slug pairs")
				return
			}
		}
	}
	ctx, cancel, ok := s.keySecurityWriteContext(w, r)
	if !ok {
		return
	}
	defer cancel()
	idPrefix := "vk_"
	if input.Kind == "service_account" {
		idPrefix = "sa_"
	}
	id := idPrefix + corekit.RandomHex(12)
	secret := "gw_" + corekit.RandomHex(32)
	digest := sha256.Sum256([]byte(secret))
	k := store.ManagedKey{ID: id, OrganizationID: input.OrganizationID, ProjectID: input.ProjectID, Reason: input.Reason, Source: "console", Alias: input.Alias, Kind: input.Kind, Principal: input.Principal, Team: input.Team, AllowedModels: input.AllowedModels, Scopes: input.Scopes, ExpiresAt: expiry, Tags: input.Tags, Owner: input.Owner, CreatedAt: time.Now().UTC().Truncate(time.Microsecond), Require: require, AllowedSourceCIDRs: cidrs}
	scopedUser := session.UserID
	k, err = s.store.CreateManagedKeyResolved(ctx, k, digest[:], requestIDOf(r), modelVersion, scopedUser, baseTeamPolicy(modelSnapshot, k.Team), modelSnapshot.Features["team_policy_enforcement"], expiresIn)
	// Even a timed-out call may have committed: the new secret must work at once.
	s.forgetUnknownKeys()
	if err != nil {
		if errors.Is(err, store.ErrKeyExpiry) || errors.Is(err, store.ErrKeyPolicy) || errors.Is(err, store.ErrKeyFeatureDisabled) || errors.Is(err, store.ErrKeyPlanForbidden) || errors.Is(err, store.ErrEntitlementLicense) {
			s.keyLifecycleProblem(w, r, err)
			return
		}
		if errors.Is(err, store.ErrTeamPolicyRequired) {
			problem(w, 403, "team_policy_required", "Configure a policy for this team before issuing keys")
			return
		}
		if notDelegated(w, err) {
			return
		}
		if errors.Is(err, store.ErrTeamForbidden) {
			problem(w, 403, "team_forbidden", "This team is outside the session membership")
			return
		}
		if errors.Is(err, store.ErrQuotaGovernanceInvalid) {
			problem(w, 422, "invalid_project", "Choose an active project in this team")
			return
		}
		if errors.Is(err, store.ErrOwnerInvalid) {
			problem(w, 400, "invalid_owner", "Owner must be an active user allowed in this team or an active workload of this team")
			return
		}
		if errors.Is(err, store.ErrConflict) {
			problem(w, 409, "version_conflict", "Configuration changed; reload before creating key")
			return
		}
		if errors.Is(err, store.ErrIdentityNotFound) {
			problem(w, 400, "invalid_team", "Choose an active team")
			return
		}
		if errors.Is(err, store.ErrIdentityExists) {
			problem(w, 409, "key_exists", "Key ID collision; retry")
			return
		}
		s.fail(w, r, 503, "storage_unavailable", "Key could not be created", err)
		return
	}
	// Lifecycle events never carry the secret.
	s.recordAlertEvent(s.current(r), "key_created", k.ID, map[string]string{"team": k.Team, "alias": k.Alias, "actor": corekit.ConsoleActor(session), "request_id": requestIDOf(r)}, time.Minute)
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(201)
	_ = json.NewEncoder(w).Encode(map[string]any{"key": k, "secret": secret})
}

func (s *Server) deleteKey(w http.ResponseWriter, r *http.Request) {
	if !s.identityEnabled(w, r, "key_deletion", true) {
		return
	}
	id := r.PathValue("id")
	if len(id) > 64 || !(strings.HasPrefix(id, "vk_") || strings.HasPrefix(id, "sa_")) {
		problem(w, 400, "invalid_key", "Invalid managed key ID")
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 3*time.Second)
	defer cancel()
	session, ok := s.readSession(r)
	if !ok {
		s.refuseSession(w, r, "Admin session required")
		return
	}
	scopedUser := session.UserID
	err := s.store.DeleteManagedKey(ctx, id, requestIDOf(r), scopedUser)
	if notDelegated(w, err) {
		return
	}
	if errors.Is(err, store.ErrIdentityNotFound) {
		problem(w, 404, "key_not_found", "Managed key not found")
		return
	}
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Key could not be deleted", err)
		return
	}
	s.forgetUnknownKeys()
	s.recordAlertEvent(s.current(r), "key_deleted", id, map[string]string{"actor": corekit.ConsoleActor(session), "request_id": requestIDOf(r)}, time.Minute)
	w.WriteHeader(204)
}

func (s *Server) revokeKey(w http.ResponseWriter, r *http.Request) {
	if !s.identityEnabled(w, r, "identity_management", true) {
		return
	}
	id := r.PathValue("id")
	if len(id) > 64 || !(strings.HasPrefix(id, "vk_") || strings.HasPrefix(id, "sa_")) {
		problem(w, 400, "invalid_key", "Invalid managed key ID")
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 3*time.Second)
	defer cancel()
	session, ok := s.readSession(r)
	if !ok {
		s.refuseSession(w, r, "Admin session required")
		return
	}
	scopedUser := session.UserID
	err := s.store.RevokeManagedKey(ctx, id, requestIDOf(r), scopedUser)
	if notDelegated(w, err) {
		return
	}
	if errors.Is(err, store.ErrIdentityNotFound) {
		problem(w, 404, "key_not_found", "Active managed key not found")
		return
	}
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Key could not be revoked", err)
		return
	}
	s.forgetUnknownKeys()
	s.recordAlertEvent(s.current(r), "key_revoked", id, map[string]string{"actor": corekit.ConsoleActor(session), "request_id": requestIDOf(r)}, time.Minute)
	w.WriteHeader(204)
}

// keyWithinOrganizationCeiling refuses, for every role, a key that names a
// model its team's organization does not allow: its model ceiling and its
// alias grants, narrowed as the request path narrows every request of the
// key (authenticate in auth.go). "*" and prefix entries stay, narrowed on
// each request, as under a team ceiling. Without organizations, or with an
// unrestricted organization, every model passes.
func (s *Server) keyWithinOrganizationCeiling(w http.ResponseWriter, r *http.Request, team string, models []string) bool {
	k := &config.Key{Team: team, AllowedModels: models}
	org, ok := s.readKeyOrganization(w, r, k)
	if !ok || !org.read {
		return ok
	}
	c := s.current(r)
	requested := models
	if c.ExpandsModels(requested) {
		requested = c.ExpandModels(requested)
	}
	kept := &config.Key{Team: team, AllowedModels: requested}
	if org.restricted {
		kept = restrictKeyToOrganization(kept, c.ExpandModels(org.models))
	}
	if eehooks.WithoutUngrantedOrganizationAliases != nil {
		kept = eehooks.WithoutUngrantedOrganizationAliases(c, kept)
	}
	if outside := excludedByCeiling(requested, kept.AllowedModels); len(outside) > 0 {
		problem(w, 403, "outside_organization_policy", "Outside the organization ceiling: "+strings.Join(outside, ", "))
		return false
	}
	return true
}

// keyWithinTeamCeiling refuses, for every role, a key the team policy would
// leave unable to use what it names: the same intersection the data plane
// applies on each request (restrictKeyToTeamPolicy). "*" and wildcard entries
// stay allowed; they mean "whatever the team allows".
func (s *Server) keyWithinTeamCeiling(w http.ResponseWriter, r *http.Request, c *config.Config, team string, models, scopes []string) bool {
	if !c.Features["team_policy_enforcement"] {
		return true
	}
	if s.identityRepository() == nil {
		s.fail(w, r, 503, "team_policy_unavailable", "Team policy storage unavailable", errNoStorage)
		return false
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 2*time.Second)
	policy, _, err := s.teamCeiling(ctx, c, team)
	cancel()
	if err != nil {
		s.failAs(w, r, "team_policy_lookup_failed", 503, "team_policy_unavailable", "Team policy storage unavailable", err)
		return false
	}
	if policy == nil {
		problem(w, 403, "team_policy_required", "Configure a policy for this team before issuing keys")
		return false
	}
	requested := &config.Key{AllowedModels: models, Scopes: scopes}
	if c.ExpandsModels(models) {
		requested.AllowedModels = c.ExpandModels(models)
	}
	kept := restrictKeyToTeamPolicy(requested, policy)
	outside := excludedByCeiling(requested.AllowedModels, kept.AllowedModels)
	for _, scope := range scopes {
		if scope != "route:*" && !hasScope(kept, scope) {
			outside = append(outside, scope)
		}
	}
	if len(outside) > 0 {
		problem(w, 403, "outside_team_policy", "Outside the team policy: "+strings.Join(outside, ", "))
		return false
	}
	return true
}
