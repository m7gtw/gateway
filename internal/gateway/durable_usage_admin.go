package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"time"

	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

func (s *Server) adminDurableUsage(w http.ResponseWriter, r *http.Request) {
	if !s.requireSession(w, r, false) {
		return
	}
	if !s.current(r).Features["durable_usage"] {
		problem(w, 404, "feature_disabled", "Durable usage is disabled")
		return
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Durable usage unavailable", errNoStorage)
		return
	}
	session, _ := s.readSession(r)
	// A team of the session, or for an organization administrator any
	// team, read as the receipts of the requests it made in that
	// organization (a receipt records none: the request log answers).
	team := r.URL.Query().Get("team")
	var scope []string
	if corekit.ScopedConsoleRole(session.Role) {
		if _, named := readerTeamScope(session, team); team == "" || !named {
			var ok bool
			if team, ok = scopedTeam(w, session, team); !ok {
				return
			}
		}
		scope, _ = readerTeamScope(session, team)
	}
	f, ok := analyticsFilter(w, r, team)
	if !ok {
		return
	}
	if !s.applyUsageTagFilters(w, r, &f, false) {
		return
	}
	q := r.URL.Query()
	state := q.Get("state")
	if len(q["request_id"]) > 1 || len(q["internal_event_id"]) > 1 || (q.Get("request_id") != "" && !safeRequestID.MatchString(q.Get("request_id"))) || (q.Get("internal_event_id") != "" && !durableEventID.MatchString(q.Get("internal_event_id"))) {
		problem(w, 400, "invalid_id", "A single valid request or internal event ID is required")
		return
	}
	if len(q["state"]) > 1 || (state != "" && state != "pending" && state != "completed" && state != "indeterminate") {
		problem(w, 400, "invalid_state", "State must be pending, completed or indeterminate")
		return
	}
	offset := 0
	var err error
	if raw := q.Get("offset"); raw != "" {
		offset, err = strconv.Atoi(raw)
	}
	if err != nil || len(q["offset"]) > 1 || offset < 0 || offset > 10000 {
		problem(w, 400, "invalid_offset", "Offset must be 0–10000")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	singleCharge := s.current(r).Features["single_charge_settlement"]
	report, err := s.store.DurableUsage(ctx, store.DurableUsageFilter{Filter: f, Scope: scope, State: state, RequestID: q.Get("request_id"), InternalEventID: q.Get("internal_event_id"), Offset: offset, Limit: 50, Charges: singleCharge})
	if err != nil {
		s.failAs(w, r, "durable_usage_query_failed", 503, "storage_unavailable", "Durable usage temporarily unavailable", err)
		return
	}
	settings := s.current(r).ChargeAccounting.Effective()
	report.ChargeAccounting = store.ChargeAccountingSettings{RecoveryBatch: settings.RecoveryBatch, RecoveryGraceSeconds: settings.RecoveryGraceSeconds, BackgroundPollSeconds: settings.BackgroundPollSeconds, BackgroundMaxAgeSeconds: settings.BackgroundMaxAgeSeconds}
	if st := s.backgroundResponses(); st != nil && backgroundResponsesEnabled(s.current(r)) {
		// In multi-tenant mode a team-scoped session counts only its team's
		// background responses, like the rest of this view; the
		// single-tenant summary stays installation-wide.
		summaryTeam := ""
		if corekit.ScopedConsoleRole(session.Role) && corekit.OrganizationAdminsEnabled(s.current(r)) {
			summaryTeam = team
		}
		summary, err := st.BackgroundResponseSummary(ctx, summaryTeam)
		if err != nil {
			s.failAs(w, r, "durable_usage_query_failed", 503, "storage_unavailable", "Durable usage temporarily unavailable", err)
			return
		}
		report.Background = &store.BackgroundResponsesStatus{BackgroundResponseSummary: summary}
	}
	// A receipt linked while the flag was on keeps showing its link after
	// it is turned off; others carry none, as before.
	if !s.current(r).Features["usage_tags"] {
		for i := range report.Items {
			report.Items[i].Tags = nil
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "private, no-store")
	_ = json.NewEncoder(w).Encode(report)
}
