package topicsapi

import (
	"context"
	"net/http"
	"time"

	"github.com/m7gtw/gateway/internal/store"
)

// "Run now": the worker's two passes can be asked for at once by
// whoever configures Topics, instead of waiting for worker_interval or the
// findings interval. Each is the worker's own pass, with the settings in
// force now, one at a time on a replica; a map is still worked by one
// replica under its lease, so asking twice works nothing twice. Each
// answers what it did and leaves a line in the audit log.

// runTopicsNow makes one worker pass: POST /api/admin/topics/run.
func (s *module) runTopicsNow(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.topicsReady(w, r, true); !ok {
		return
	}
	// The pass outlives a caller that gives up: a map it claimed is
	// released at the pass's end.
	ctx := context.WithoutCancel(r.Context())
	s.forgetTopicSettings()
	set := s.topicSettings(ctx).Applied
	st := s.st()
	st.passMu.Lock()
	maps := s.topicsTick(ctx, s.Config(r), set)
	st.passMu.Unlock()
	if !s.auditRunNow(w, r, "topics.run") {
		return
	}
	s.JSON(w, 200, map[string]any{"maps_worked": maps})
}

// runTopicFindingsNow makes one findings pass: POST
// /api/admin/topics/findings/run.
func (s *module) runTopicFindingsNow(w http.ResponseWriter, r *http.Request) {
	c := s.Config(r)
	if !c.Features[topicsFindingsFlag] || !c.Features["alert_rules"] {
		s.Problem(w, 404, "feature_disabled", "Topics findings are disabled (topics_findings, alert_rules)")
		return
	}
	if s.Store() == nil {
		s.Fail(w, r, 503, "storage_unavailable", "Topics storage unavailable", errNoStorage)
		return
	}
	if !s.RequireSession(w, r, true) {
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	ctx := context.WithoutCancel(r.Context())
	s.forgetTopicSettings()
	set := s.topicSettings(ctx).Applied
	st := s.st()
	st.passMu.Lock()
	st.mu.Lock()
	st.findingsAt = time.Now()
	st.mu.Unlock()
	found, monitors := s.runTopicFindings(ctx, c, set)
	st.passMu.Unlock()
	if !s.auditRunNow(w, r, "topics.findings.run") {
		return
	}
	s.JSON(w, 200, map[string]any{"findings": found, "monitors": monitors})
}

// auditRunNow leaves the audit line of a pass an administrator asked for.
func (s *module) auditRunNow(w http.ResponseWriter, r *http.Request, action string) bool {
	actor, _, _ := s.Session(r)
	if err := s.Store().AuditRunNow(store.WithAuditActor(r.Context(), actor), action, "topics", s.RequestID(r)); err != nil {
		s.topicsProblem(w, r, err)
		return false
	}
	return true
}
