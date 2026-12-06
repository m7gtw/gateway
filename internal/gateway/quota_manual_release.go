package gateway

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
)

// Audited manual release of an unknown reservation
// (features.quota_manual_release, permission quota_reservations:release).
//
// The gateway never releases an unknown reservation by itself. These routes
// let a named administrator do it, one reservation or a reviewed filtered
// set at a time, with a written reason; the store records every release in
// the finance trail and the audit log. The global administrator holds the
// permission for every organization and the organization admin for its own,
// where the store confines it to reservations of its teams that hold no
// ceiling set from above.
const (
	permQuotaReservationsRelease = "quota_reservations:release"
	quotaManualReleaseFlag       = "quota_manual_release"
)

func (s *Server) registerQuotaManualReleaseRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/admin/quota-finance/unknown-reservations", s.quotaUnknownReservations)
	mux.HandleFunc("GET /api/admin/quota-finance/manual-releases", s.quotaManualReleases)
	mux.HandleFunc("POST /api/admin/quota-finance/release-unknown", s.quotaReleaseUnknown)
}

func (s *Server) quotaManualReleaseReady(w http.ResponseWriter, r *http.Request, write bool) bool {
	if !s.quotaFinanceReady(w, r, write) {
		return false
	}
	if !s.current(r).Features[quotaManualReleaseFlag] {
		problem(w, 404, "feature_disabled", "Manual release of unknown reservations is disabled")
		return false
	}
	return true
}

func (s *Server) quotaManualReleaseError(w http.ResponseWriter, r *http.Request, e error) {
	switch {
	case errors.Is(e, store.ErrQuotaReleaseState):
		problem(w, 409, "reservation_not_unknown", "A named reservation is not held as unknown, or does not exist in your scope; nothing was released")
	case errors.Is(e, store.ErrQuotaReleaseMeasured):
		problem(w, 409, "measurement_available", "A named reservation has a validated measurement: settle it with the measurement reconciliation; nothing was released")
	case errors.Is(e, store.ErrQuotaReleaseCharged):
		problem(w, 409, "charge_reconciled", "A named reservation already carries an attested provider charge, which is its budget; nothing was released")
	case errors.Is(e, store.ErrQuotaReleaseCount):
		problem(w, 409, "release_count_mismatch", "The filter no longer selects the expected number of unknown reservations (at most 100 per release); review the list again")
	case errors.Is(e, store.ErrOrganizationScope):
		problem(w, 403, "organization_forbidden", "A reservation is outside your organization, or also holds a ceiling set above it (a tenant ceiling, a global or provider budget in force, a group, a subject list or an account); the global administrator releases it")
	default:
		s.quotaFinanceError(w, r, e)
	}
}

// quotaWiderBudgets reads, from the effective quota catalog, the global and
// provider budgets in force: an organization admin does not release a
// reservation that holds one.
func (s *Server) quotaWiderBudgets(ctx context.Context, r *http.Request) (store.QuotaWiderBudgets, error) {
	catalog, err := s.store.QuotaCatalog(ctx, s.current(r).Quotas)
	if err != nil {
		return store.QuotaWiderBudgets{}, err
	}
	return store.QuotaWiderBudgetsOf(catalog.Policies), nil
}

func quotaUnknownFilterFrom(r *http.Request) (store.QuotaUnknownFilter, bool) {
	q := r.URL.Query()
	f := store.QuotaUnknownFilter{OrganizationID: q.Get("organization_id"), TeamID: q.Get("team_id"), KeyID: q.Get("key_id"), ProviderID: q.Get("provider_id"), Model: q.Get("model")}
	for name, target := range map[string]**time.Time{"created_after": &f.CreatedAfter, "created_before": &f.CreatedBefore} {
		if raw := q.Get(name); raw != "" {
			at, err := time.Parse(time.RFC3339, raw)
			if err != nil {
				return f, false
			}
			*target = &at
		}
	}
	return f, true
}

func (s *Server) quotaUnknownReservations(w http.ResponseWriter, r *http.Request) {
	if !s.quotaManualReleaseReady(w, r, false) {
		return
	}
	limit, offset, ok := financePage(w, r)
	if !ok {
		return
	}
	filter, ok := quotaUnknownFilterFrom(r)
	if !ok {
		problem(w, 400, "invalid_filter", "created_after and created_before are RFC 3339 timestamps")
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 8*time.Second)
	defer cancel()
	wider, e := s.quotaWiderBudgets(ctx, r)
	if e != nil {
		s.quotaManualReleaseError(w, r, e)
		return
	}
	page, e := s.store.QuotaUnknownReservations(ctx, filter, wider, limit, offset)
	if e != nil {
		s.quotaManualReleaseError(w, r, e)
		return
	}
	adminJSONResponse(w, map[string]any{"items": page.Items, "total": page.Total, "limit": page.Limit, "offset": page.Offset, "version": page.Version, "confirmation": store.QuotaManualReleaseConfirmation, "max_per_release": store.QuotaManualReleaseMax, "notice": store.QuotaManualReleaseNotice})
}

func (s *Server) quotaManualReleases(w http.ResponseWriter, r *http.Request) {
	if !s.quotaManualReleaseReady(w, r, false) {
		return
	}
	limit, offset, ok := financePage(w, r)
	if !ok {
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 8*time.Second)
	defer cancel()
	items, e := s.store.QuotaManualReleases(ctx, r.URL.Query().Get("organization_id"), limit, offset)
	if e != nil {
		s.quotaManualReleaseError(w, r, e)
		return
	}
	adminJSONResponse(w, map[string]any{"items": items, "limit": limit, "offset": offset, "notice": store.QuotaManualReleaseNotice})
}

func (s *Server) quotaReleaseUnknown(w http.ResponseWriter, r *http.Request) {
	if !s.quotaManualReleaseReady(w, r, true) {
		return
	}
	var in store.QuotaManualReleaseInput
	if !decodeFinanceVersioned(w, r, &in, 16<<10) {
		return
	}
	if in.Confirmation != store.QuotaManualReleaseConfirmation {
		problem(w, 422, "confirmation_required", "Repeat the confirmation "+store.QuotaManualReleaseConfirmation+": the provider may still have charged for a released reservation")
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 15*time.Second)
	defer cancel()
	wider, e := s.quotaWiderBudgets(ctx, r)
	if e != nil {
		s.quotaManualReleaseError(w, r, e)
		return
	}
	out, e := s.store.ReleaseUnknownQuotaReservations(ctx, in, wider, telemetry.FromContext(r.Context()).RequestID)
	if e != nil {
		s.quotaManualReleaseError(w, r, e)
		return
	}
	if !out.Idempotent && s.log != nil {
		// Identities and amounts only: the written reason stays in the
		// finance trail.
		s.log.InfoContext(r.Context(), "quota_reservations_released_manually", "request_id", telemetry.FromContext(r.Context()).RequestID, "operation_id", out.ID, "reservations", len(out.Released), "finance_version", out.Version)
	}
	adminJSONResponse(w, out)
}
