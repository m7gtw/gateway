package gateway

import (
	"context"
	"errors"
	"net/http"
	"slices"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

func (s *Server) keyTeamAction(r *http.Request, team, action string) bool {
	if session, ok := s.readSession(r); ok && !customPermission(session, action) {
		return false
	}
	session, ok := s.readSession(r)
	if !ok {
		return false
	}
	if session.Role == "admin" {
		return true
	}
	if slices.Contains(corekit.KeyAdminTeams(s.current(r), session), team) {
		return true
	}
	return slices.Contains(s.memberKeyActions(r, session)[team], action)
}
func (s *Server) keyTeamFeature(r *http.Request, team, feature string) bool {
	c := s.current(r)
	if !c.Features[feature] || !keyPolicyLicenseAvailable(c, feature) {
		return false
	}
	if !c.Features["feature_plan_entitlements"] {
		return true
	}
	access, _ := r.Context().Value(scopedFeatureKey{}).(*scopedFeatureRights)
	if access != nil {
		if rights, member := access.teams[team]; member {
			return rights[feature]
		}
		// A team outside the session: what it recorded in an organization
		// administrator's organization is under that organization's plan.
		session, _ := r.Context().Value(adminSessionContextKey{}).(adminSession)
		return access.organizationFeature(session, team, feature)
	}
	reader, ok := s.identityRepository().(corekit.ScopedFeatureReader)
	if !ok {
		return false
	}
	ctx, cancel := context.WithTimeout(r.Context(), s.config.Load().EffectiveKeySecurity().KeyLifecycle.StateTimeoutDuration())
	defer cancel()
	r = r.WithContext(ctx)
	rows, err := reader.TeamFeatureAccess(ctx, c.EntitlementPolicy(), []string{team})
	return err == nil && slices.Contains(rows[team], feature)
}
func (s *Server) getKeyTags(w http.ResponseWriter, r *http.Request) {
	if !s.identityEnabled(w, r, "identity_management", false) {
		return
	}
	id := r.PathValue("id")
	if !corekit.SafeIdentityID.MatchString(id) {
		problem(w, 400, "invalid_key", "Invalid managed key ID")
		return
	}
	session, _ := s.readSession(r)
	var teams []string
	if corekit.ScopedConsoleRole(session.Role) {
		teams = append([]string{}, session.TeamIDs...)
	}
	ctx, cancel := context.WithTimeout(r.Context(), s.config.Load().EffectiveKeySecurity().KeyLifecycle.StateTimeoutDuration())
	defer cancel()
	r = r.WithContext(ctx)
	v, err := s.store.ManagedKeyTags(ctx, id, teams)
	if err != nil {
		if s.keyLifecycleProblem(w, r, err) {
			return
		}
		s.fail(w, r, 503, "storage_unavailable", "Key metadata unavailable", err)
		return
	}
	adminJSONResponse(w, map[string]any{"key_id": v.KeyID, "version": v.Version, "tags": v.Tags, "access": map[string]bool{"write": s.keyTeamAction(r, v.Team, "keys:rotate") && s.keyTeamFeature(r, v.Team, "key_metadata_tags")}})
}
func (s *Server) putKeyTags(w http.ResponseWriter, r *http.Request) {
	if !s.identityEnabled(w, r, "identity_management", true) {
		return
	}
	id := r.PathValue("id")
	if !corekit.SafeIdentityID.MatchString(id) {
		problem(w, 400, "invalid_key", "Invalid managed key ID")
		return
	}
	raw, ok := readAdminJSONObject(w, r, 4096)
	if !ok {
		return
	}
	fields, err := strictManagedCacheFields(raw)
	if err != nil || len(fields) != 2 || fields["version"] == nil || fields["tags"] == nil {
		problem(w, 400, "invalid_key_tags", "Send current version and a complete tags object")
		return
	}
	var in struct {
		Version *int64            `json:"version"`
		Tags    map[string]string `json:"tags"`
	}
	if !decodeAdminJSONBytes(w, raw, &in) {
		return
	}
	if in.Version == nil || *in.Version < 0 || in.Tags == nil || config.ValidateKeyTags(in.Tags) != nil {
		problem(w, 400, "invalid_key_tags", "Invalid key tags or version")
		return
	}
	ctx, cancel, ok := s.keySecurityWriteContext(w, r)
	if !ok {
		return
	}
	defer cancel()
	r = r.WithContext(ctx)
	session, _ := s.readSession(r)
	v, err := s.store.SetManagedKeyTags(ctx, id, in.Tags, *in.Version, session.UserID, requestIDOf(r))
	if err != nil {
		if s.keyLifecycleProblem(w, r, err) {
			return
		}
		s.fail(w, r, 503, "storage_unavailable", "Key metadata update unavailable", err)
		return
	}
	s.forgetUnknownKeys()
	adminJSONResponse(w, map[string]any{"key_id": v.KeyID, "version": v.Version, "tags": v.Tags, "access": map[string]bool{"write": s.keyTeamAction(r, v.Team, "keys:rotate") && s.keyTeamFeature(r, v.Team, "key_metadata_tags")}})
}
func lowerHex64(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, v := range s {
		if !(v >= '0' && v <= '9' || v >= 'a' && v <= 'f') {
			return false
		}
	}
	return true
}
func (s *Server) keyLifecycleProblem(w http.ResponseWriter, r *http.Request, err error) bool {
	switch {
	case err == nil:
		return false
	case s.keyPolicyProblem(w, r, err):
		return true
	case errors.Is(err, store.ErrIdentityNotFound):
		problem(w, 404, "key_not_found", "Managed key not found")
	case errors.Is(err, store.ErrTeamForbidden), errors.Is(err, store.ErrKeyPlanForbidden):
		problem(w, 403, "scope_forbidden", "Current team rights do not permit this key action")
	case errors.Is(err, store.ErrEntitlementLicense):
		problem(w, 403, "license_read_only", "This key feature is read only under the current license")
	case errors.Is(err, store.ErrOwnerInvalid):
		problem(w, 400, "invalid_owner", "Key owner must be active and valid for its team before issuance or rotation")
	case errors.Is(err, store.ErrKeyExpiry):
		problem(w, 400, "invalid_expiry", "Explicit expiry must be future and within the optional policy maximum")
	case errors.Is(err, store.ErrKeyPolicy):
		problem(w, 422, "key_policy_violation", "Key metadata or explicit expiry does not satisfy the current prospective policy")
	case errors.Is(err, store.ErrKeyFeatureDisabled):
		problem(w, 403, "feature_disabled", "This key feature is disabled")
	case errors.Is(err, store.ErrKeySchedulePending):
		problem(w, 409, "schedule_pending", "Cancel or complete the existing rotation schedule first")
	case errors.Is(err, store.ErrKeyScheduleState), errors.Is(err, store.ErrKeyConfirmation):
		problem(w, 409, "schedule_conflict", "Schedule state or confirmation changed; reload before retrying")
	case errors.Is(err, store.ErrKeyScheduleInput):
		problem(w, 400, "invalid_schedule", "Invalid rotation schedule")
	case errors.Is(err, store.ErrRotationInactive):
		problem(w, 409, "key_inactive", "Only an active managed key can rotate")
	default:
		return false
	}
	return true
}
