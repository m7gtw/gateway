// Package auditretention is the Enterprise audit retention policy and legal
// holds (audit_retention), under the m7gtw Enterprise License.
package auditretention

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/lazyregexp"
	"github.com/m7gtw/gateway/internal/store"
)

type module struct{ h eehooks.Host }

type sessionView struct{ UserID, Role string }

func (m *module) session(r *http.Request) sessionView {
	id, role, _ := m.h.Session(r)
	return sessionView{UserID: id, Role: role}
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func init() {
	route := func(pattern string, handler func(*module) http.HandlerFunc) eehooks.AdminRoute {
		return eehooks.AdminRoute{Pattern: pattern, Handler: func(h eehooks.Host) http.HandlerFunc { return handler(&module{h: h}) }}
	}
	eehooks.AdminRoutes = append(eehooks.AdminRoutes,
		route("GET /api/admin/audit-retention", func(m *module) http.HandlerFunc { return m.getAuditRetention }),
		route("PUT /api/admin/audit-retention", func(m *module) http.HandlerFunc { return m.putAuditRetention }),
		route("DELETE /api/admin/audit-retention", func(m *module) http.HandlerFunc { return m.revertAuditRetention }),
		route("GET /api/admin/audit-retention/preview", func(m *module) http.HandlerFunc { return m.previewAuditRetention }),
		route("GET /api/admin/legal-holds", func(m *module) http.HandlerFunc { return m.listLegalHolds }),
		route("POST /api/admin/legal-holds", func(m *module) http.HandlerFunc { return m.placeLegalHold }),
		route("POST /api/admin/legal-holds/{id}/release", func(m *module) http.HandlerFunc { return m.releaseLegalHold }),
	)
	eehooks.BackgroundJobs = append(eehooks.BackgroundJobs, func(ctx context.Context, h eehooks.Host) { (&module{h: h}).runAuditRetention(ctx) })
}

func (m *module) auditRetentionProblem(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, store.ErrAuditRetentionContract):
		m.h.Problem(w, 400, "retention_contract", strings.TrimPrefix(err.Error(), store.ErrAuditRetentionContract.Error()+"\n"))
	case errors.Is(err, store.ErrRetentionBase):
		m.h.Problem(w, 409, "retention_base_changed", "Audit retention YAML revision changed or conflicts across replicas; publish one higher revision and reload")
	case errors.Is(err, store.ErrConflict):
		m.h.Problem(w, 409, "version_conflict", "Audit retention policy changed; reload and review")
	case errors.Is(err, store.ErrRetentionConfirmation):
		m.h.Problem(w, 400, "confirmation_required", "Explicit irreversible audit deletion confirmation required")
	case errors.Is(err, store.ErrRetentionNoOverride):
		m.h.Problem(w, 404, "not_found", "Audit retention override unavailable")
	case errors.Is(err, store.ErrTeamForbidden):
		m.h.Problem(w, 403, "role_forbidden", "Global administrator required")
	default:
		m.h.Fail(w, r, 503, "storage_unavailable", "Audit retention storage temporarily unavailable", err)
	}
}

func (m *module) getAuditRetention(w http.ResponseWriter, r *http.Request) {
	if !m.h.Governance(w, r, false, "audit_retention", "Audit retention") {
		return
	}
	ctx, cancel := m.h.AdminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	v, err := m.h.Store().AuditRetention(ctx, m.h.Config(r).AuditRetention)
	if err != nil {
		m.auditRetentionProblem(w, r, err)
		return
	}
	m.h.JSON(w, 200, v)
}

func (m *module) previewAuditRetention(w http.ResponseWriter, r *http.Request) {
	if !m.h.Governance(w, r, false, "audit_retention", "Audit retention") {
		return
	}
	if r.URL.RawQuery != "" {
		m.h.Problem(w, 400, "invalid_query", "Preview uses only the current policy, without caller-selected filters")
		return
	}
	ctx, cancel := m.h.AdminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	v, err := m.h.Store().PreviewAuditRetention(ctx, m.h.Config(r).AuditRetention)
	if err != nil {
		m.auditRetentionProblem(w, r, err)
		return
	}
	m.h.JSON(w, 200, v)
}

func (m *module) putAuditRetention(w http.ResponseWriter, r *http.Request) {
	m.changeAuditRetention(w, r, false)
}
func (m *module) revertAuditRetention(w http.ResponseWriter, r *http.Request) {
	m.changeAuditRetention(w, r, true)
}

func (m *module) changeAuditRetention(w http.ResponseWriter, r *http.Request, revert bool) {
	if !m.h.Governance(w, r, true, "audit_retention", "Audit retention") {
		return
	}
	var in struct {
		BaseFingerprint string                       `json:"base_fingerprint"`
		Version         *int64                       `json:"version"`
		Policy          *config.AuditRetentionPolicy `json:"policy,omitempty"`
		Confirm         bool                         `json:"confirm_delete_expired_audit"`
	}
	if !m.h.DecodeJSON(w, r, &in) {
		return
	}
	if in.Version == nil || *in.Version < 0 || revert && in.Policy != nil || !revert && in.Policy == nil {
		m.h.Problem(w, 400, "invalid_retention", "Policy and nonnegative entity version are required for their operation")
		return
	}
	base := m.h.Config(r).AuditRetention
	if in.BaseFingerprint != base.Fingerprint() {
		m.h.Problem(w, 409, "retention_base_changed", "YAML audit retention base changed; reload and review")
		return
	}
	if in.Policy != nil {
		if err := in.Policy.Validate(); err != nil {
			m.h.Problem(w, 400, "invalid_retention", err.Error())
			return
		}
		if err := in.Policy.Within(base.Policy()); err != nil {
			m.h.Problem(w, 400, "retention_contract", err.Error())
			return
		}
	}
	session := m.session(r)
	ctx, cancel := m.h.AdminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	if _, err := m.h.Store().SetAuditRetention(ctx, base, in.Policy, *in.Version, in.Confirm, session.UserID, m.h.RequestID(r)); err != nil {
		m.auditRetentionProblem(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

var legalHoldID = lazyregexp.New(`^lh_[a-f0-9]{32}$`)

// governanceText bounds free text kept in holds: printable, trimmed, 1..max.

func (m *module) legalHoldProblem(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, store.ErrLegalHoldNotFound):
		m.h.Problem(w, 404, "not_found", "Active legal hold not found")
	case errors.Is(err, store.ErrLegalHoldLimit):
		m.h.Problem(w, 409, "legal_hold_limit", "At most 100 legal holds can be active; release one first")
	case errors.Is(err, store.ErrTeamForbidden):
		m.h.Problem(w, 403, "role_forbidden", "Global administrator required")
	default:
		m.h.Fail(w, r, 503, "storage_unavailable", "Legal hold storage temporarily unavailable", err)
	}
}

func (m *module) listLegalHolds(w http.ResponseWriter, r *http.Request) {
	if !m.h.Governance(w, r, false, "legal_holds", "Legal holds") {
		return
	}
	ctx, cancel := m.h.AdminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	holds, err := m.h.Store().LegalHolds(ctx, 200)
	if err != nil {
		m.legalHoldProblem(w, r, err)
		return
	}
	active := 0
	for _, h := range holds {
		if h.Active {
			active++
		}
	}
	m.h.JSON(w, 200, map[string]any{"holds": holds, "active": active})
}

func (m *module) placeLegalHold(w http.ResponseWriter, r *http.Request) {
	if !m.h.Governance(w, r, true, "legal_holds", "Legal holds") {
		return
	}
	var in struct {
		Reason    string `json:"reason"`
		Reference string `json:"reference"`
	}
	if !m.h.DecodeJSON(w, r, &in) {
		return
	}
	reason, ok := m.h.GovernanceText(in.Reason, 500, true)
	reference, okRef := m.h.GovernanceText(in.Reference, 128, false)
	if !ok || !okRef {
		m.h.Problem(w, 400, "invalid_legal_hold", "reason is required (1-500 printable characters); reference is optional (up to 128)")
		return
	}
	session := m.session(r)
	// Placing a hold waits for in-flight purge batches (each bounded to 5 s).
	ctx, cancel := m.h.AdminStoreContext(r.Context(), 15*time.Second)
	defer cancel()
	h, err := m.h.Store().PlaceLegalHold(ctx, session.UserID, reason, reference, m.h.RequestID(r))
	if err != nil {
		m.legalHoldProblem(w, r, err)
		return
	}
	m.h.JSON(w, 201, h)
}

func (m *module) releaseLegalHold(w http.ResponseWriter, r *http.Request) {
	if !m.h.Governance(w, r, true, "legal_holds", "Legal holds") {
		return
	}
	id := r.PathValue("id")
	if !legalHoldID.MatchString(id) {
		m.h.Problem(w, 404, "not_found", "Active legal hold not found")
		return
	}
	var in struct {
		Reason string `json:"reason"`
	}
	if !m.h.DecodeJSON(w, r, &in) {
		return
	}
	reason, ok := m.h.GovernanceText(in.Reason, 500, true)
	if !ok {
		m.h.Problem(w, 400, "invalid_legal_hold", "A release reason is required (1-500 printable characters)")
		return
	}
	session := m.session(r)
	ctx, cancel := m.h.AdminStoreContext(r.Context(), 15*time.Second)
	defer cancel()
	if err := m.h.Store().ReleaseLegalHold(ctx, session.UserID, id, reason, m.h.RequestID(r)); err != nil {
		m.legalHoldProblem(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (m *module) runAuditRetention(ctx context.Context) {
	c := m.h.Running()
	if !c.Features["audit_retention"] || m.h.Store() == nil {
		return
	}
	bounded, cancel := m.h.BackgroundStoreContext(store.WithAuditActor(ctx, "system:audit-retention"), 5*time.Second)
	defer cancel()
	requestID := "audit-retention-" + randomHex(16)
	run, err := m.h.Store().RunAuditRetentionBatch(bounded, c.AuditRetention, true, requestID)
	if err != nil {
		if ctx.Err() == nil {
			reason := "storage_unavailable"
			switch {
			case errors.Is(err, store.ErrRetentionBase):
				reason = "base_revision_conflict"
			case errors.Is(err, store.ErrAuditRetentionContract):
				reason = "contract_violation"
			}
			m.h.Log().ErrorContext(ctx, "audit_retention_failed", "request_id", requestID, "reason", reason, "error", err)
		}
		return
	}
	switch run.Skipped {
	case "":
		if run.DeletedIdentity+run.DeletedControl > 0 {
			m.h.Log().InfoContext(ctx, "audit_retention", "request_id", requestID, "policy_version", run.PolicyVersion, "cutoff", run.Cutoff, "deleted_identity", run.DeletedIdentity, "deleted_control", run.DeletedControl)
		}
	case "legal_hold":
		if run.NewlyHeld {
			m.h.Log().InfoContext(ctx, "audit_retention_held", "request_id", requestID, "policy_version", run.PolicyVersion)
		}
	case "chain_broken":
		if run.NewlyHeld {
			m.h.Log().ErrorContext(ctx, "audit_retention_chain_broken", "request_id", requestID, "policy_version", run.PolicyVersion, "error", store.ErrAuditChainBroken)
		}
	}
	if run.Checkpoint != nil {
		m.h.Log().InfoContext(ctx, "audit_chain_checkpoint", "request_id", requestID, "through_seq", run.Checkpoint.ThroughSeq, "chain_hash", run.Checkpoint.Hash, "purged", run.Checkpoint.Purged, "head_seq", run.Checkpoint.HeadSeq, "head_hash", run.Checkpoint.HeadHash)
	}
}
