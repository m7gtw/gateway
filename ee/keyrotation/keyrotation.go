// Package keyrotation is the Enterprise rotation of managed credentials
// (key_rotation, scheduled_key_rotation), under the m7gtw Enterprise License:
// rotating a key with a bounded overlap, its credential history,
// retiring a previous credential, and the pre-issued, confirmed schedule of
// a later activation. The key lifecycle worker that activates a due schedule
// also sends the expiry warnings and stays in the core.
package keyrotation

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
)

type module struct{ h eehooks.KeyRotationHost }

func init() {
	route := func(pattern string, handler func(*module) http.HandlerFunc) eehooks.KeyRotationRoute {
		return eehooks.KeyRotationRoute{Pattern: pattern, Handler: func(h eehooks.KeyRotationHost) http.HandlerFunc { return handler(&module{h: h}) }}
	}
	eehooks.KeyRotationRoutes = append(eehooks.KeyRotationRoutes,
		route("POST /api/admin/keys/{id}/rotate", func(m *module) http.HandlerFunc { return m.rotateKey }),
		route("GET /api/admin/keys/{id}/credentials", func(m *module) http.HandlerFunc { return m.keyCredentials }),
		route("POST /api/admin/keys/{id}/credentials/{credential_id}/retire", func(m *module) http.HandlerFunc { return m.retireKeyCredential }),
		route("GET /api/admin/keys/{id}/rotation-schedule", func(m *module) http.HandlerFunc { return m.getKeyRotationSchedule }),
		route("POST /api/admin/keys/{id}/rotation-schedule", func(m *module) http.HandlerFunc { return m.prepareKeyRotationSchedule }),
		route("POST /api/admin/keys/{id}/rotation-schedule/confirm", func(m *module) http.HandlerFunc { return m.confirmKeyRotationSchedule }),
		route("DELETE /api/admin/keys/{id}/rotation-schedule", func(m *module) http.HandlerFunc { return m.cancelKeyRotationSchedule }),
	)
}

func (m *module) rotateKey(w http.ResponseWriter, r *http.Request) {
	if !m.h.IdentityEnabled(w, r, "key_rotation", true) {
		return
	}
	keyID := r.PathValue("id")
	if !m.h.ValidIdentityID(keyID) {
		m.h.Problem(w, 400, "invalid_key", "Invalid key identifier")
		return
	}
	var input struct {
		Version        *int64          `json:"version"`
		OverlapSeconds *int            `json:"overlap_seconds"`
		ExpiresAt      json.RawMessage `json:"expires_at"`
		ExpiresIn      json.RawMessage `json:"expires_in"`
	}
	raw, ok := m.h.ReadAdminJSON(w, r, 4096)
	if !ok {
		return
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return
	}
	for name := range fields {
		if name != "version" && name != "overlap_seconds" && name != "expires_at" && name != "expires_in" {
			m.h.Problem(w, 400, "invalid_rotation", "Unexpected rotation field")
			return
		}
	}
	if !m.h.DecodeJSONBytes(w, raw, &input) {
		return
	}
	expiry, expiresIn, err := m.h.KeyExpiry(fields)
	if err != nil || input.Version == nil || *input.Version < 0 || input.OverlapSeconds == nil || *input.OverlapSeconds < 0 || *input.OverlapSeconds > 86400 {
		m.h.Problem(w, 400, "invalid_rotation", "Version and an overlap from 0 to 86400 seconds are required; expiry is optional")
		return
	}
	userID, _, ok := m.h.Session(r)
	if !ok {
		m.h.Problem(w, 401, "unauthorized", "Console session required")
		return
	}
	secret := "gw_" + corekit.RandomHex(32)
	digest := sha256.Sum256([]byte(secret))
	ctx, cancel, ready := m.h.KeySecurityWriteContext(w, r)
	if !ready {
		return
	}
	defer cancel()
	expiresAt := time.Time{}
	if expiry != nil {
		expiresAt = *expiry
	}
	result, err := m.h.Store().RotateManagedKey(ctx, store.RotateManagedKeyInput{KeyID: keyID, Version: *input.Version, OverlapSeconds: *input.OverlapSeconds, ExpiresAt: expiresAt, ExpiresIn: expiresIn, Digest: digest[:], UserID: userID, RequestID: m.h.RequestID(r), BasePolicies: m.h.Config(r).TeamPolicies, PolicyEnabled: m.h.Config(r).Features["team_policy_enforcement"], RefuseScopes: m.h.GatewayToolScopesRefused(r)})
	m.h.ForgetUnknownKeys()
	if m.rotationProblem(w, r, err) {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(map[string]any{"rotation": result, "secret": secret})
}

func (m *module) keyCredentials(w http.ResponseWriter, r *http.Request) {
	if !m.h.IdentityEnabled(w, r, "key_rotation", false) {
		return
	}
	keyID := r.PathValue("id")
	if !m.h.ValidIdentityID(keyID) {
		m.h.Problem(w, 400, "invalid_key", "Invalid key identifier")
		return
	}
	limit := 50
	var before *int64
	query := r.URL.Query()
	if raw, exists := query["limit"]; exists {
		if len(raw) != 1 {
			m.h.Problem(w, 400, "invalid_page", "Invalid credential page")
			return
		}
		n, err := strconv.Atoi(raw[0])
		if err != nil || n < 1 || n > 100 {
			m.h.Problem(w, 400, "invalid_page", "Limit must be 1–100")
			return
		}
		limit = n
	}
	if raw, exists := query["before_version"]; exists {
		if len(raw) != 1 {
			m.h.Problem(w, 400, "invalid_page", "Invalid credential page")
			return
		}
		n, err := strconv.ParseInt(raw[0], 10, 64)
		if err != nil || n < 0 {
			m.h.Problem(w, 400, "invalid_page", "Invalid credential cursor")
			return
		}
		before = &n
	}
	_, role, ok := m.h.Session(r)
	if !ok {
		m.h.Problem(w, 401, "unauthorized", "Console session required")
		return
	}
	var teams []string
	if m.h.ScopedConsoleRole(role) {
		teams = m.h.SessionTeams(r)
	}
	ctx, cancel := m.h.AdminStoreContext(r.Context(), 3*time.Second)
	defer cancel()
	result, err := m.h.Store().ManagedKeyCredentials(ctx, keyID, teams, limit, before)
	if m.rotationProblem(w, r, err) {
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(result)
}

func (m *module) retireKeyCredential(w http.ResponseWriter, r *http.Request) {
	if !m.h.IdentityEnabled(w, r, "key_rotation", true) {
		return
	}
	keyID, credentialID := r.PathValue("id"), r.PathValue("credential_id")
	if !m.h.ValidIdentityID(keyID) || !m.h.ValidIdentityID(credentialID) {
		m.h.Problem(w, 400, "invalid_credential", "Invalid key or credential identifier")
		return
	}
	var input struct {
		Version *int64 `json:"version"`
	}
	if !m.h.DecodeJSON(w, r, &input) {
		return
	}
	if input.Version == nil || *input.Version < 0 {
		m.h.Problem(w, 400, "invalid_rotation", "Current version is required")
		return
	}
	userID, _, ok := m.h.Session(r)
	if !ok {
		m.h.Problem(w, 401, "unauthorized", "Console session required")
		return
	}
	ctx, cancel := m.h.AdminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	if m.rotationProblem(w, r, m.h.Store().RetireManagedCredential(ctx, keyID, credentialID, *input.Version, userID, m.h.RequestID(r))) {
		return
	}
	m.h.ForgetUnknownKeys()
	w.WriteHeader(http.StatusNoContent)
}

// scopeRefused answers a rotation of a key that holds a scope only a
// global administrator grants (store.GatewayToolScopeError) with 403
// rotation_forbidden; false for any other error.
func (m *module) scopeRefused(w http.ResponseWriter, err error) bool {
	var refused *store.GatewayToolScopeError
	if !errors.As(err, &refused) {
		return false
	}
	m.h.Problem(w, http.StatusForbidden, "rotation_forbidden", "Only global administrators rotate a key that holds "+refused.Scope)
	return true
}

func (m *module) rotationProblem(w http.ResponseWriter, r *http.Request, err error) bool {
	if m.scopeRefused(w, err) {
		return true
	}
	if errors.Is(err, store.ErrOwnerInvalid) || errors.Is(err, store.ErrKeySchedulePending) || errors.Is(err, store.ErrKeyExpiry) || errors.Is(err, store.ErrKeyPolicy) || errors.Is(err, store.ErrKeyFeatureDisabled) || errors.Is(err, store.ErrKeyPlanForbidden) || errors.Is(err, store.ErrEntitlementLicense) {
		return m.h.KeyLifecycleProblem(w, r, err)
	}
	switch {
	case err == nil:
		return false
	case m.h.NotDelegated(w, err):
	case errors.Is(err, store.ErrIdentityNotFound):
		m.h.Problem(w, 404, "key_not_found", "Key or credential not found")
	case errors.Is(err, store.ErrTeamForbidden):
		m.h.Problem(w, 403, "scope_forbidden", "Credential grants exceed team administrator permissions or the current team policy")
	case errors.Is(err, store.ErrTeamPolicyRequired):
		m.h.Problem(w, 403, "team_policy_required", "A current team policy is required before rotating credentials")
	case errors.Is(err, store.ErrConflict):
		m.h.Problem(w, 409, "version_conflict", "Credential generation changed; reload before retrying")
	case errors.Is(err, store.ErrRotationPending):
		m.h.Problem(w, 409, "rotation_pending", "Retire the previous credential or wait for its overlap to end")
	case errors.Is(err, store.ErrRotationInactive):
		m.h.Problem(w, 409, "key_inactive", "Only an active unexpired managed key can rotate")
	case errors.Is(err, store.ErrRotationPrimary):
		m.h.Problem(w, 409, "current_credential", "Revoke the key identity to disable its current credential")
	case errors.Is(err, store.ErrRotationInput):
		m.h.Problem(w, 400, "invalid_rotation", "Expiry must be in the future when supplied, within the applicable optional maximum; overlap must be 0–86400 seconds")
	case errors.Is(err, store.ErrIdentityExists):
		m.h.Problem(w, 409, "credential_collision", "Generated credential collision; retry")
	default:
		m.h.Fail(w, r, 503, "storage_unavailable", "Credential storage unavailable", err)
	}
	return true
}
func (m *module) getKeyRotationSchedule(w http.ResponseWriter, r *http.Request) {
	if !m.h.IdentityEnabled(w, r, "identity_management", false) {
		return
	}
	id := r.PathValue("id")
	if !m.h.ValidIdentityID(id) {
		m.h.Problem(w, 400, "invalid_key", "Invalid managed key ID")
		return
	}
	if r.URL.RawQuery != "" {
		m.h.Problem(w, 400, "invalid_request", "Rotation schedule accepts no query parameters")
		return
	}
	_, role, _ := m.h.Session(r)
	var teams []string
	if m.h.ScopedConsoleRole(role) {
		teams = append([]string{}, m.h.SessionTeams(r)...)
	}
	ctx, cancel := context.WithTimeout(r.Context(), m.h.Running().EffectiveKeySecurity().KeyLifecycle.StateTimeoutDuration())
	defer cancel()
	r = r.WithContext(ctx)
	v, err := m.h.Store().ManagedKeyRotationSchedule(ctx, id, teams)
	if err != nil {
		if m.h.KeyLifecycleProblem(w, r, err) {
			return
		}
		m.h.Fail(w, r, 503, "storage_unavailable", "Rotation schedule unavailable", err)
		return
	}
	action := m.h.KeyTeamAction(r, v.Team, "keys:rotate")
	scheduled := action && m.h.Config(r).Features["key_rotation"] && m.h.KeyTeamFeature(r, v.Team, "scheduled_key_rotation")
	m.h.AdminJSON(w, map[string]any{"key_id": v.KeyID, "version": v.Version, "credential_version": v.CredentialVersion, "schedule": v.Schedule, "access": map[string]bool{"prepare": scheduled, "confirm": scheduled, "cancel": action}})
}
func (m *module) prepareKeyRotationSchedule(w http.ResponseWriter, r *http.Request) {
	if !m.h.IdentityEnabled(w, r, "identity_management", true) {
		return
	}
	id := r.PathValue("id")
	if !m.h.ValidIdentityID(id) {
		m.h.Problem(w, 400, "invalid_key", "Invalid managed key ID")
		return
	}
	raw, ok := m.h.ReadAdminJSON(w, r, 4096)
	if !ok {
		return
	}
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(raw, &fields)
	for key := range fields {
		if key != "version" && key != "credential_version" && key != "activate_at" && key != "overlap_seconds" && key != "expires_at" && key != "expires_in" {
			m.h.Problem(w, 400, "invalid_schedule", "Unexpected schedule field")
			return
		}
	}
	var in struct {
		Version           *int64          `json:"version"`
		CredentialVersion *int64          `json:"credential_version"`
		ActivateAt        string          `json:"activate_at"`
		Overlap           *int            `json:"overlap_seconds"`
		ExpiresAt         json.RawMessage `json:"expires_at"`
		ExpiresIn         json.RawMessage `json:"expires_in"`
	}
	if !m.h.DecodeJSONBytes(w, raw, &in) {
		return
	}
	at, err := time.Parse(time.RFC3339Nano, in.ActivateAt)
	expiry, relative, expiryErr := m.h.KeyExpiry(fields)
	if err != nil || !config.ValidKeyExpiry(at) || expiryErr != nil || in.Version == nil || *in.Version < 0 || in.CredentialVersion == nil || *in.CredentialVersion < 0 || in.Overlap == nil || *in.Overlap < 0 || *in.Overlap > 86400 {
		m.h.Problem(w, 400, "invalid_schedule", "Current versions, absolute activation time and valid optional expiry are required")
		return
	}
	ctx, cancel, ok := m.h.KeySecurityWriteContext(w, r)
	if !ok {
		return
	}
	defer cancel()
	r = r.WithContext(ctx)
	userID, _, _ := m.h.Session(r)
	secret := "gw_" + corekit.RandomHex(32)
	nonce := corekit.RandomHex(32)
	digest := sha256.Sum256([]byte(secret))
	confirmation := sha256.Sum256([]byte(nonce))
	expiresAt := time.Time{}
	if expiry != nil {
		expiresAt = *expiry
	}
	v, err := m.h.Store().PrepareManagedKeyRotation(ctx, store.PrepareManagedKeyRotationInput{KeyID: id, Version: *in.Version, CredentialVersion: *in.CredentialVersion, ActivateAt: at.UTC(), OverlapSeconds: *in.Overlap, ExpiresAt: expiresAt, ExpiresIn: relative, Digest: digest[:], ConfirmationDigest: confirmation[:], UserID: userID, RequestID: m.h.RequestID(r), TraceID: telemetry.FromContext(r.Context()).TraceID, SpanID: telemetry.FromContext(r.Context()).SpanID, RefuseScopes: m.h.GatewayToolScopesRefused(r)})
	if err != nil {
		if m.scopeRefused(w, err) || m.h.KeyLifecycleProblem(w, r, err) {
			return
		}
		m.h.Fail(w, r, 503, "storage_unavailable", "Rotation preparation unavailable; reload before restaging", err)
		return
	}
	m.h.ForgetUnknownKeys()
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(201)
	_ = json.NewEncoder(w).Encode(map[string]any{"schedule": v, "secret": secret, "confirmation_nonce": nonce})
}
func (m *module) confirmKeyRotationSchedule(w http.ResponseWriter, r *http.Request) {
	m.changeKeyRotationSchedule(w, r, false)
}
func (m *module) cancelKeyRotationSchedule(w http.ResponseWriter, r *http.Request) {
	m.changeKeyRotationSchedule(w, r, true)
}
func (m *module) changeKeyRotationSchedule(w http.ResponseWriter, r *http.Request, cancelSchedule bool) {
	if !m.h.IdentityEnabled(w, r, "identity_management", true) {
		return
	}
	id := r.PathValue("id")
	if !m.h.ValidIdentityID(id) {
		m.h.Problem(w, 400, "invalid_key", "Invalid managed key ID")
		return
	}
	raw, ok := m.h.ReadAdminJSON(w, r, 4096)
	if !ok {
		return
	}
	fields, err := m.h.StrictFields(raw)
	if err != nil {
		m.h.Problem(w, 400, "invalid_schedule", "Canonical non-null schedule fields required")
		return
	}
	for name := range fields {
		if name != "version" && (cancelSchedule || name != "confirmation_nonce") {
			m.h.Problem(w, 400, "invalid_schedule", "Unexpected schedule field")
			return
		}
	}
	var in struct {
		Version *int64 `json:"version"`
		Nonce   string `json:"confirmation_nonce"`
	}
	if !m.h.DecodeJSONBytes(w, raw, &in) {
		return
	}
	if in.Version == nil || *in.Version < 0 || !cancelSchedule && (len(in.Nonce) != 64 || !lowerHex64(in.Nonce)) {
		m.h.Problem(w, 400, "invalid_schedule", "Current schedule version and confirmation nonce are required")
		return
	}
	ctx, cancel, ok := m.h.KeySecurityWriteContext(w, r)
	if !ok {
		return
	}
	defer cancel()
	r = r.WithContext(ctx)
	userID, _, _ := m.h.Session(r)
	var result any
	if cancelSchedule {
		result, err = m.h.Store().CancelManagedKeyRotation(ctx, id, *in.Version, userID, m.h.RequestID(r), telemetry.FromContext(r.Context()).TraceID)
	} else {
		// Arming a schedule is a rotation to come; cancelling one rotates
		// nothing.
		digest := sha256.Sum256([]byte(in.Nonce))
		result, err = m.h.Store().ConfirmManagedKeyRotation(ctx, store.ConfirmManagedKeyRotationInput{KeyID: id, Version: *in.Version, Digest: digest[:], UserID: userID, RequestID: m.h.RequestID(r), TraceID: telemetry.FromContext(r.Context()).TraceID, SpanID: telemetry.FromContext(r.Context()).SpanID, RefuseScopes: m.h.GatewayToolScopesRefused(r)})
	}
	if err != nil {
		if m.scopeRefused(w, err) || m.h.KeyLifecycleProblem(w, r, err) {
			return
		}
		m.h.Fail(w, r, 503, "storage_unavailable", "Rotation schedule update unavailable; reload before retrying", err)
		return
	}
	m.h.ForgetUnknownKeys()
	m.h.AdminJSON(w, result)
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
