package gateway

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

// Workload and owner endpoints require identity_ownership plus the base key
// lifecycle flag. Reads are global console reads; team roles stay denied until
// a scoped contract is reviewed. Mutations are global administrator actions.
func (s *Server) ownershipEnabled(w http.ResponseWriter, r *http.Request, write bool) bool {
	if !s.identityEnabled(w, r, "identity_management", write) {
		return false
	}
	if !s.current(r).Features["identity_ownership"] {
		problem(w, 404, "feature_disabled", "Identity ownership is disabled")
		return false
	}
	return true
}

func (s *Server) workloadProblem(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, store.ErrIdentityNotFound):
		problem(w, 404, "workload_not_found", "Workload or team not found")
	case errors.Is(err, store.ErrIdentityDeclared):
		problem(w, 409, "yaml_owned", "YAML workloads must be changed by the operator")
	case errors.Is(err, store.ErrConflict):
		problem(w, 409, "version_conflict", "Workload changed; reload before saving")
	case errors.Is(err, store.ErrWorkloadInUse):
		problem(w, 409, "workload_in_use", "Revoke or rebind the workload's active keys before deleting it")
	case errors.Is(err, store.ErrOwnerInvalid):
		problem(w, 400, "invalid_responsible", "Responsible must be an active console user")
	case errors.Is(err, store.ErrIdentityExists):
		problem(w, 409, "workload_exists", "Generated workload ID collision; retry")
	case errors.Is(err, store.ErrInventoryFilter):
		problem(w, 400, "invalid_workload", "Invalid workload input")
	default:
		s.fail(w, r, 503, "storage_unavailable", "Workload storage unavailable", err)
	}
}

// decodeCanonical rejects case-insensitive aliases such as "Disabled" and
// explicit nulls before encoding/json maps them onto Go zero values: a null
// disabled flag must never re-enable a workload. Only owner may be null.
func decodeCanonical(w http.ResponseWriter, r *http.Request, dst any, allowed map[string]map[string]bool) bool {
	return decodeCanonicalLimit(w, r, dst, allowed, 16<<10)
}

func decodeCanonicalLimit(w http.ResponseWriter, r *http.Request, dst any, allowed map[string]map[string]bool, limit int64) bool {
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	raw, err := io.ReadAll(r.Body)
	var fields map[string]json.RawMessage
	if err != nil || json.Unmarshal(raw, &fields) != nil || fields == nil {
		problem(w, 400, "invalid_request", "Invalid JSON body")
		return false
	}
	for key, value := range fields {
		nested, ok := allowed[key]
		isNull := bytes.Equal(bytes.TrimSpace(value), []byte("null"))
		if !ok || (isNull && key != "owner") {
			problem(w, 400, "invalid_request", "Fields must use exact canonical names and non-null values")
			return false
		}
		if nested != nil && !isNull {
			var inner map[string]json.RawMessage
			if json.Unmarshal(value, &inner) != nil || inner == nil {
				problem(w, 400, "invalid_request", "Nested value must be an object")
				return false
			}
			for k := range inner {
				if !nested[k] {
					problem(w, 400, "invalid_request", "Fields must use exact canonical names")
					return false
				}
			}
		}
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(dst) != nil || d.Decode(new(any)) != io.EOF {
		problem(w, 400, "invalid_request", "Invalid JSON body")
		return false
	}
	return true
}

var workloadFields = map[string]map[string]bool{"team": nil, "name": nil, "description": nil, "responsible": nil, "disabled": nil, "version": nil}
var ownerFields = map[string]map[string]bool{"owner": {"kind": true, "id": true}, "version": nil}

type workloadBody struct {
	Team        string `json:"team"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Responsible string `json:"responsible"`
	Disabled    bool   `json:"disabled"`
	Version     *int64 `json:"version"`
}

func (b *workloadBody) input() (store.WorkloadInput, bool) {
	in := store.WorkloadInput{Name: strings.TrimSpace(b.Name), Description: strings.TrimSpace(b.Description), Responsible: b.Responsible, Disabled: b.Disabled}
	if !config.ValidWorkloadText(in.Name, in.Description) || (in.Responsible != "" && !config.ValidConsoleUserID(in.Responsible)) {
		return in, false
	}
	return in, true
}

func (s *Server) listWorkloads(w http.ResponseWriter, r *http.Request) {
	if !s.ownershipEnabled(w, r, false) {
		return
	}
	q := r.URL.Query()
	f := store.WorkloadFilter{Team: q.Get("team"), Status: q.Get("status"), Search: q.Get("search"), Limit: 50}
	if f.Status == "" {
		f.Status = "active"
	}
	for name, dst := range map[string]*int{"limit": &f.Limit, "offset": &f.Offset} {
		if raw := q.Get(name); raw != "" {
			v, err := strconv.Atoi(raw)
			if err != nil {
				problem(w, 400, "invalid_filter", "Invalid pagination")
				return
			}
			*dst = v
		}
	}
	if store.ValidateWorkloadFilter(f) != nil {
		problem(w, 400, "invalid_filter", "Invalid workload filter")
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 3*time.Second)
	defer cancel()
	page, err := s.store.ListWorkloads(ctx, f)
	if err != nil {
		s.workloadProblem(w, r, err)
		return
	}
	corekit.WriteJSON(w, 200, page)
}

func (s *Server) getWorkload(w http.ResponseWriter, r *http.Request) {
	if !s.ownershipEnabled(w, r, false) {
		return
	}
	id := r.PathValue("id")
	if !config.ValidWorkloadID(id) {
		problem(w, 400, "invalid_workload", "Invalid workload ID")
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 3*time.Second)
	defer cancel()
	workload, keys, err := s.store.Workload(ctx, id, nil)
	if err != nil {
		s.workloadProblem(w, r, err)
		return
	}
	declared := []store.ManagedKey{}
	for _, k := range s.current(r).Keys {
		if k.Owner != nil && k.Owner.Kind == config.OwnerKindWorkload && k.Owner.ID == id {
			declared = append(declared, store.ManagedKey{ID: k.ID, Alias: k.ID, Kind: k.Kind, Principal: k.Principal, Team: k.Team, AllowedModels: k.AllowedModels, Scopes: k.Scopes, Source: "yaml", Owner: config.CloneKeyOwner(k.Owner)})
		}
	}
	corekit.WriteJSON(w, 200, map[string]any{"workload": workload, "managed_keys": keys, "declared_keys": declared, "keys_note": "Up to 100 most recent managed keys, including revoked ones. Ownership is attribution only and grants no model or route."})
}

func (s *Server) createWorkload(w http.ResponseWriter, r *http.Request) {
	if !s.ownershipEnabled(w, r, true) {
		return
	}
	var body workloadBody
	if !decodeCanonical(w, r, &body, workloadFields) {
		return
	}
	in, ok := body.input()
	if !ok || !corekit.SafeIdentityID.MatchString(body.Team) || body.Version != nil {
		problem(w, 400, "invalid_workload", "Workload team, name, description or responsible is invalid")
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 3*time.Second)
	defer cancel()
	workload, err := s.store.CreateWorkload(ctx, "wl_"+corekit.RandomHex(12), body.Team, in, requestIDOf(r))
	if err != nil {
		s.workloadProblem(w, r, err)
		return
	}
	corekit.WriteJSON(w, 201, workload)
}

func (s *Server) updateWorkload(w http.ResponseWriter, r *http.Request) {
	if !s.ownershipEnabled(w, r, true) {
		return
	}
	id := r.PathValue("id")
	var body workloadBody
	if !config.ValidWorkloadID(id) || !decodeCanonical(w, r, &body, workloadFields) {
		if !config.ValidWorkloadID(id) {
			problem(w, 400, "invalid_workload", "Invalid workload ID")
		}
		return
	}
	in, ok := body.input()
	// Team is immutable: keys already bound to the workload belong to that team.
	if !ok || body.Team != "" || body.Version == nil || *body.Version < 0 {
		problem(w, 400, "invalid_workload", "Workload name, description, responsible or version is invalid; team cannot change")
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 3*time.Second)
	defer cancel()
	workload, err := s.store.UpdateWorkload(ctx, id, in, *body.Version, requestIDOf(r))
	if err != nil {
		s.workloadProblem(w, r, err)
		return
	}
	s.forgetUnknownKeys()
	corekit.WriteJSON(w, 200, workload)
}

func (s *Server) deleteWorkload(w http.ResponseWriter, r *http.Request) {
	if !s.ownershipEnabled(w, r, true) {
		return
	}
	id := r.PathValue("id")
	if !config.ValidWorkloadID(id) {
		problem(w, 400, "invalid_workload", "Invalid workload ID")
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 3*time.Second)
	defer cancel()
	if err := s.store.DeleteWorkload(ctx, id, requestIDOf(r)); err != nil {
		s.workloadProblem(w, r, err)
		return
	}
	s.forgetUnknownKeys()
	w.WriteHeader(204)
}

func (s *Server) revokeWorkloadKeys(w http.ResponseWriter, r *http.Request) {
	if !s.ownershipEnabled(w, r, true) {
		return
	}
	id := r.PathValue("id")
	if !config.ValidWorkloadID(id) {
		problem(w, 400, "invalid_workload", "Invalid workload ID")
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	revoked, err := s.store.RevokeWorkloadKeys(ctx, id, requestIDOf(r))
	if err != nil {
		s.workloadProblem(w, r, err)
		return
	}
	declared := []string{}
	for _, k := range s.current(r).Keys {
		if k.Owner != nil && k.Owner.Kind == config.OwnerKindWorkload && k.Owner.ID == id {
			declared = append(declared, k.ID)
		}
	}
	s.forgetUnknownKeys()
	corekit.WriteJSON(w, 200, map[string]any{"revoked_key_ids": revoked, "declared_key_ids": declared, "note": "Managed keys were revoked in one transaction. YAML keys stay active until the operator removes them from configuration."})
}

// gatewayToolScopesRefused are the scopes a key may not hold for the
// session to rebind or rotate it: those that let a key act as its owner on
// the gateway's own tools (gatewayToolScopes), which only a global
// administrator without a custom role grants, and so only one rebinds or
// rotates such a key (setKeyOwner, and the rotation routes through
// serverHost.GatewayToolScopesRefused). None for that administrator. The
// store refuses them after the session's reach (store.GatewayToolScopeError),
// so a key outside it answers 404 whatever it holds.
func (s *Server) gatewayToolScopesRefused(r *http.Request) []string {
	if session, _ := s.readSession(r); session.Role == "admin" && session.CustomRoleID == "" {
		return nil
	}
	return gatewayToolScopes
}

func (s *Server) setKeyOwner(w http.ResponseWriter, r *http.Request) {
	if !s.ownershipEnabled(w, r, true) {
		return
	}
	id := r.PathValue("id")
	if len(id) > 64 || !(strings.HasPrefix(id, "vk_") || strings.HasPrefix(id, "sa_")) {
		problem(w, 400, "invalid_key", "Invalid managed key ID")
		return
	}
	var body struct {
		Owner   *config.KeyOwner `json:"owner"`
		Version *int64           `json:"version"`
	}
	if !decodeCanonical(w, r, &body, ownerFields) {
		return
	}
	if body.Version == nil || *body.Version < 0 || config.ValidateOwnerShape(body.Owner) != nil {
		problem(w, 400, "invalid_owner", "Send owner (user:<id>, workload:<id> or null) and the current owner_version")
		return
	}
	ctx, cancel, ok := s.keySecurityWriteContext(w, r)
	if !ok {
		return
	}
	defer cancel()
	// A key's scopes never change after it is made. One that holds
	// mcp:management or mcp:artifacts acts as its owner on the gateway's own
	// tools: rebinding it to another user is a global administrator's
	// decision.
	k, err := s.store.SetManagedKeyOwner(ctx, id, body.Owner, *body.Version, s.gatewayToolScopesRefused(r), requestIDOf(r))
	var refused *store.GatewayToolScopeError
	if errors.As(err, &refused) {
		problem(w, 403, "owner_forbidden", "Only global administrators change the owner of a key that holds "+refused.Scope)
		return
	}
	if errors.Is(err, store.ErrKeyPolicy) || errors.Is(err, store.ErrKeyFeatureDisabled) || errors.Is(err, store.ErrKeyPlanForbidden) || errors.Is(err, store.ErrEntitlementLicense) {
		s.keyLifecycleProblem(w, r, err)
		return
	}
	switch {
	case errors.Is(err, store.ErrIdentityNotFound):
		problem(w, 404, "key_not_found", "Managed key not found")
	case errors.Is(err, store.ErrConflict):
		problem(w, 409, "version_conflict", "Key owner changed; reload before saving")
	case errors.Is(err, store.ErrOwnerInvalid):
		problem(w, 400, "invalid_owner", "Owner must be an active user allowed in this team or an active workload of this team")
	case err != nil:
		s.fail(w, r, 503, "storage_unavailable", "Key owner could not be changed", err)
	default:
		s.forgetUnknownKeys()
		corekit.WriteJSON(w, 200, k)
	}
}
