package gateway

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

// MCP discovery and grant history (mcp_discovery_history): the
// versioned snapshots of a managed server with their provenance, a diff
// between any two, and the immutable grant revisions. With the flag on, a
// re-approval must name the approved snapshot the reviewer compared against.

func (s *Server) mcpDiscoveryHistoryRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/admin/mcp/managed-servers/{id}/snapshots", s.listMCPSnapshots)
	mux.HandleFunc("GET /api/admin/mcp/managed-servers/{id}/snapshots/diff", s.diffMCPSnapshots)
	mux.HandleFunc("GET /api/admin/mcp/managed-servers/{id}/grant-revisions", s.listMCPGrantRevisions)
}

func (s *Server) mcpHistoryReady(w http.ResponseWriter, r *http.Request) bool {
	if _, ok := s.mcpManagedReady(w, r, false); !ok {
		return false
	}
	if !s.current(r).Features["mcp_discovery_history"] {
		problem(w, 404, "feature_disabled", "MCP discovery history is disabled")
		return false
	}
	return true
}

func positiveQuery(r *http.Request, name string, max int64) (int64, bool) {
	raw := r.URL.Query().Get(name)
	if raw == "" {
		return 0, true
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	return n, err == nil && n >= 1 && n <= max
}

func (s *Server) listMCPSnapshots(w http.ResponseWriter, r *http.Request) {
	if !s.mcpHistoryReady(w, r) {
		return
	}
	before, okBefore := positiveQuery(r, "before", 1<<62)
	limit, okLimit := positiveQuery(r, "limit", 100)
	if !okBefore || !okLimit {
		problem(w, 400, "invalid_filter", "before must be a snapshot ID and limit 1-100")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	items, err := s.store.ListMCPSnapshots(ctx, r.PathValue("id"), before, int(limit))
	if err != nil {
		s.managedProblem(w, r, err)
		return
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{"data": items})
}

// diffMCPSnapshots compares from (default: the approved snapshot; none for a
// never-approved server, so every tool is added) with to (default: the
// latest snapshot).
func (s *Server) diffMCPSnapshots(w http.ResponseWriter, r *http.Request) {
	if !s.mcpHistoryReady(w, r) {
		return
	}
	from, okFrom := positiveQuery(r, "from", 1<<62)
	to, okTo := positiveQuery(r, "to", 1<<62)
	if !okFrom || !okTo {
		problem(w, 400, "invalid_filter", "from and to must be snapshot IDs")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	id := r.PathValue("id")
	m, err := s.store.GetMCPManaged(ctx, id)
	if err != nil {
		s.managedProblem(w, r, err)
		return
	}
	if to == 0 {
		if m.LatestSnapshot == nil {
			problem(w, 404, "not_found", "The server has no snapshot yet")
			return
		}
		to = m.LatestSnapshot.ID
	}
	after, err := s.store.GetMCPSnapshot(ctx, id, to)
	if err != nil {
		s.managedProblem(w, r, err)
		return
	}
	if from == 0 && m.ApprovedSnapshot != nil {
		from = *m.ApprovedSnapshot
	}
	var before []store.MCPSnapshotTool
	if from != 0 {
		prev, err := s.store.GetMCPSnapshot(ctx, id, from)
		if err != nil {
			s.managedProblem(w, r, err)
			return
		}
		before = prev.Tools
	}
	changes, unchanged := store.DiffMCPSnapshots(before, after.Tools)
	// Approved tools that would not run against to: missing, outside the
	// validated profile, or with a schema other than the approved hash.
	live := map[string]store.MCPSnapshotTool{}
	for _, t := range after.Tools {
		live[t.Name] = t
	}
	affected := []string{}
	for _, a := range m.Approvals {
		if t, ok := live[a.Name]; !ok || t.Unsupported || t.SchemaSHA256 != a.SchemaSHA256 {
			affected = append(affected, a.Name)
		}
	}
	body := map[string]any{"to": to, "changes": changes, "unchanged": unchanged, "affected_approvals": affected}
	if from != 0 {
		body["from"] = from
	}
	corekit.WriteManagedJSON(w, 200, body)
}

func (s *Server) listMCPGrantRevisions(w http.ResponseWriter, r *http.Request) {
	if !s.mcpHistoryReady(w, r) {
		return
	}
	limit, ok := positiveQuery(r, "limit", 100)
	if !ok {
		problem(w, 400, "invalid_filter", "limit must be 1-100")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	items, err := s.store.ListMCPGrantRevisions(ctx, r.PathValue("id"), int(limit))
	if err != nil {
		s.managedProblem(w, r, err)
		return
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{"data": items})
}

// mcpApprovalReview is the explicit review an approval carries while the
// history flag is on.
func (s *Server) mcpApprovalReview(r *http.Request, base *int64) store.MCPApprovalReview {
	if !s.current(r).Features["mcp_discovery_history"] {
		// Off: the field is ignored, as before the feature existed.
		return store.MCPApprovalReview{}
	}
	return store.MCPApprovalReview{Required: true, Base: base, Record: true}
}

func isReviewBase(err error) bool { return errors.Is(err, store.ErrMCPReviewBase) }
