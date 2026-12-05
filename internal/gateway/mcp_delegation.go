package gateway

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

// Delegated MCP administration.
//
// MCP submissions (mcp_submissions): a team administrator proposes a remote MCP
// server for one administered team; it lands in the global review queue as
// pending_review. Only a global reviewer tests and approves it, approvals of
// a submission can grant only the submitting team, and network trust stays
// the boot egress policy limited to the server's own origin.
//
// Session management (mcp_session_management): MCP ingress sessions are listed and
// terminated by their owners' administrators - global roles for every team,
// team roles for their own teams - with an audit row; termination is
// immediate on every replica (the next message answers 404) and cancels the
// session's calls on this replica.

func (s *Server) mcpDelegationRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/admin/mcp/submissions", s.listMCPSubmissions)
	mux.HandleFunc("POST /api/admin/mcp/submissions", s.submitMCPServer)
	mux.HandleFunc("DELETE /api/admin/mcp/submissions/{id}", s.withdrawMCPSubmission)
	mux.HandleFunc("GET /api/admin/mcp/sessions", s.listMCPSessions)
	mux.HandleFunc("POST /api/admin/mcp/sessions/{id}/terminate", s.terminateMCPSession)
}

// globalMCPRole reads every team.
func globalMCPRole(role string) bool {
	return role == "admin" || role == "viewer" || role == "operator"
}

// submissionTeams is nil for a global administrator (all teams) and the
// administered teams of a team administrator.
func (s *Server) submissionTeams(r *http.Request, session adminSession) []string {
	if session.Role == "admin" {
		return nil
	}
	return corekit.KeyAdminTeams(s.current(r), session)
}

func (s *Server) submissionsReady(w http.ResponseWriter, r *http.Request, write bool) (adminSession, bool) {
	if !s.requireSession(w, r, write) {
		return adminSession{}, false
	}
	c := s.current(r)
	if !c.Features["mcp_submissions"] || !c.Features["mcp_connect"] || !c.Features["mcp_execution"] {
		problem(w, 404, "feature_disabled", "MCP submissions are disabled")
		return adminSession{}, false
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Control storage unavailable", errNoStorage)
		return adminSession{}, false
	}
	session, _ := s.readSession(r)
	return session, true
}

func (s *Server) listMCPSubmissions(w http.ResponseWriter, r *http.Request) {
	session, ok := s.submissionsReady(w, r, false)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	items, err := s.store.ListMCPSubmissions(ctx, s.submissionTeams(r, session))
	if err != nil {
		s.managedProblem(w, r, err)
		return
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{"data": items})
}

func (s *Server) submitMCPServer(w http.ResponseWriter, r *http.Request) {
	session, ok := s.submissionsReady(w, r, true)
	if !ok {
		return
	}
	var in struct {
		ID          string `json:"id"`
		Name        string `json:"name"`
		EndpointURL string `json:"endpoint_url"`
		TeamID      string `json:"team_id"`
		Notes       string `json:"notes"`
	}
	if !decodeIdentity(w, r, &in) {
		return
	}
	if utf8.RuneCountInString(in.Notes) > 500 || strings.ContainsAny(in.Notes, "\x00") {
		problem(w, 400, "invalid_mcp_server", "Notes are limited to 500 characters")
		return
	}
	teams := s.submissionTeams(r, session)
	if in.TeamID == "" || teams != nil && !slices.Contains(teams, in.TeamID) {
		problem(w, 403, "team_forbidden", "Submit only for a team you administer")
		return
	}
	// The same endpoint and ID rules as the reviewer's own drafts; auth is
	// none, so a submission never brings a credential.
	if !s.validManaged(w, in.ID, in.Name, in.EndpointURL, "none") {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	m, err := s.store.SubmitMCPServer(ctx, in.ID, in.Name, in.EndpointURL, in.TeamID, corekit.ConsoleActor(session), in.Notes, requestIDOf(r))
	if err != nil {
		s.managedProblem(w, r, err)
		return
	}
	corekit.WriteManagedJSON(w, 201, m)
}

func (s *Server) withdrawMCPSubmission(w http.ResponseWriter, r *http.Request) {
	session, ok := s.submissionsReady(w, r, true)
	if !ok {
		return
	}
	version, _, ok := s.versionBody(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	if err := s.store.WithdrawMCPSubmission(ctx, r.PathValue("id"), s.submissionTeams(r, session), version, corekit.ConsoleActor(session), requestIDOf(r)); err != nil {
		s.managedProblem(w, r, err)
		return
	}
	w.WriteHeader(204)
}

// sessionTeams is nil for global roles and the session's teams otherwise;
// manage narrows team administrators to their administered teams.
func (s *Server) sessionTeams(r *http.Request, session adminSession, manage bool) []string {
	if globalMCPRole(session.Role) {
		return nil
	}
	if manage {
		return corekit.KeyAdminTeams(s.current(r), session)
	}
	return append([]string{}, session.TeamIDs...)
}

func (s *Server) sessionsReady(w http.ResponseWriter, r *http.Request, write bool) (adminSession, bool) {
	if !s.requireSession(w, r, write) {
		return adminSession{}, false
	}
	c := s.current(r)
	if !c.Features["mcp_session_management"] || !c.Features["mcp_ingress"] {
		problem(w, 404, "feature_disabled", "MCP session management is disabled")
		return adminSession{}, false
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Control storage unavailable", errNoStorage)
		return adminSession{}, false
	}
	session, _ := s.readSession(r)
	return session, true
}

func (s *Server) listMCPSessions(w http.ResponseWriter, r *http.Request) {
	session, ok := s.sessionsReady(w, r, false)
	if !ok {
		return
	}
	q := r.URL.Query()
	f := store.MCPSessionFilter{KeyID: q.Get("key_id"), TeamID: q.Get("team_id"), ServerID: q.Get("server_id"), Open: q.Get("open") == "true", Cursor: q.Get("cursor"), TeamIDs: s.sessionTeams(r, session, false)}
	for _, v := range []string{f.KeyID, f.TeamID, f.ServerID} {
		if len(v) > 128 || strings.ContainsAny(v, "\r\n\x00") {
			problem(w, 400, "invalid_filter", "Filters are at most 128 characters")
			return
		}
	}
	if raw := q.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 200 {
			problem(w, 400, "invalid_filter", "limit must be 1-200")
			return
		}
		f.Limit = n
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	items, next, err := s.store.ListMCPIngressSessions(ctx, f)
	if errors.Is(err, store.ErrInvalidCursor) {
		problem(w, 400, "invalid_cursor", "The cursor is not valid")
		return
	}
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "MCP sessions unavailable", err)
		return
	}
	body := map[string]any{"data": items}
	if next != "" {
		body["next_cursor"] = next
	}
	corekit.WriteManagedJSON(w, 200, body)
}

func (s *Server) terminateMCPSession(w http.ResponseWriter, r *http.Request) {
	session, ok := s.sessionsReady(w, r, true)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if len(id) != 28 || !strings.HasPrefix(id, "mcs_") {
		problem(w, 404, "not_found", "MCP session not found")
		return
	}
	reason := "team_administrator"
	if session.Role == "admin" || session.Role == "operator" {
		reason = "administrator"
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	ended, err := s.store.TerminateMCPIngressSessionAudited(ctx, id, s.sessionTeams(r, session, true), corekit.ConsoleActor(session), reason, requestIDOf(r))
	if errors.Is(err, store.ErrIdentityNotFound) {
		problem(w, 404, "not_found", "MCP session not found or already ended")
		return
	}
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "MCP sessions unavailable", err)
		return
	}
	s.cancelMCPSession(ended.ID)
	corekit.WriteManagedJSON(w, 200, ended)
}
