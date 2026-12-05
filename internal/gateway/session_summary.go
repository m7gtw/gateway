package gateway

import (
	"context"
	"net/http"
	"time"

	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/store"
)

// sessionSummary aggregates one session within the authorized team scope and
// the usual 90-day range. It never reveals another team's requests.
func (s *Server) sessionSummary(w http.ResponseWriter, r *http.Request) {
	if !s.requireSession(w, r, false) {
		return
	}
	c := s.current(r)
	if !c.Features["session_tracking"] || !c.Features["request_logs"] {
		problem(w, 404, "feature_disabled", "Session tracking is disabled")
		return
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Log storage unavailable", errNoStorage)
		return
	}
	id := r.PathValue("id")
	if !corekit.ValidEndUser(id) {
		problem(w, 400, "invalid_session_id", "Session ID must be 1–128 printable characters")
		return
	}
	session, _ := s.readSession(r)
	team, ok := scopedTeam(w, session, r.URL.Query().Get("team"))
	if !ok {
		return
	}
	from, to, err := parseAdminRange(r)
	if err != nil {
		problem(w, 400, "invalid_range", "Range must be valid and within 90 days")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	summary, err := s.store.SessionSummary(ctx, id, team, from, to)
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Session summary unavailable", err)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	// The session's evaluation results: results on the session
	// and on its requests, in the summary's team.
	var teams []string
	if team != "" {
		teams = []string{team}
	}
	results, err := s.resultsFor(r, session, teams, store.EvaluationFilter{SessionID: id})
	if err != nil {
		s.log.WarnContext(r.Context(), "session_evaluations_unavailable", "session_id", id, "error", err)
	}
	if results == nil {
		corekit.WriteJSON(w, 200, summary)
		return
	}
	corekit.WriteJSON(w, 200, struct {
		store.SessionSummary
		Evaluations []evaltypes.EvaluationView `json:"evaluations"`
	}{summary, results})
}
