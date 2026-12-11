package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

// Discovery history of boot (YAML) MCP servers
// (mcp_boot_discovery_history). Health checks record what the server listed;
// the console reads and compares it. It is evidence only: boot trust and
// grants stay in YAML and nothing here approves or changes them.

func (s *Server) mcpBootHistoryRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/admin/mcp/boot-servers/{id}/snapshots", s.listMCPBootSnapshots)
	mux.HandleFunc("GET /api/admin/mcp/boot-servers/{id}/snapshots/diff", s.diffMCPBootSnapshots)
}

// recordBootSnapshot keeps the listing of a successful check of a boot
// server, with descriptions reduced to hashes. A storage failure never
// fails the check.
func (s *Server) recordBootSnapshot(ctx context.Context, c *config.Config, trust *config.MCPExecutionServer, listed []store.MCPSnapshotTool, source, protocol, requestID string) {
	if !c.Features["mcp_boot_discovery_history"] || s.store == nil || trust == nil || trust.Managed || listed == nil {
		return
	}
	tools := make([]store.MCPSnapshotTool, len(listed))
	for i, t := range listed {
		tools[i] = store.MCPSnapshotTool{Name: t.Name, SchemaSHA256: t.SchemaSHA256, Unsupported: t.Unsupported, Findings: t.Findings}
		if t.Description != "" {
			sum := sha256.Sum256([]byte(t.Description))
			tools[i].DescriptionSHA256 = hex.EncodeToString(sum[:])
		}
	}
	// A console test (source "test") writes as the console's step, a
	// scheduled check as background work.
	step := s.adminStoreContext
	if source == "scheduled" {
		step = s.backgroundStoreContext
	}
	write, cancel := step(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	if _, _, err := s.store.RecordMCPBootSnapshot(write, trust.ID, trust.EndpointURL, tools, source, protocol, requestID); err != nil {
		s.log.WarnContext(ctx, "mcp_boot_snapshot_failed", "request_id", requestID, "server_id", trust.ID, "error", "snapshot could not be recorded")
	}
}

// mcpBootHistoryReady checks the flags, the session and that the ID is a
// boot server with execution trust in the registry.
func (s *Server) mcpBootHistoryReady(w http.ResponseWriter, r *http.Request) (*config.MCPExecutionServer, bool) {
	if !s.mcpHealthEnabled(w, r, false) {
		return nil, false
	}
	if !s.current(r).Features["mcp_boot_discovery_history"] {
		problem(w, 404, "feature_disabled", "Boot MCP discovery history is disabled")
		return nil, false
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Discovery history needs control storage", errNoStorage)
		return nil, false
	}
	id := r.PathValue("id")
	if !safeMCPID.MatchString(id) {
		problem(w, 400, "invalid_mcp_server", "Invalid MCP server ID")
		return nil, false
	}
	trust := s.mcpHealthTrust(s.current(r), id)
	if trust == nil {
		problem(w, 404, "not_found", "No boot MCP server with execution trust has this ID")
		return nil, false
	}
	return trust, true
}

func (s *Server) listMCPBootSnapshots(w http.ResponseWriter, r *http.Request) {
	trust, ok := s.mcpBootHistoryReady(w, r)
	if !ok {
		return
	}
	before, okBefore := positiveQuery(r, "before", 1<<62)
	limit, okLimit := positiveQuery(r, "limit", 100)
	if !okBefore || !okLimit {
		problem(w, 400, "invalid_filter", "before must be a snapshot ID and limit 1-100")
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 3*time.Second)
	defer cancel()
	items, err := s.store.ListMCPBootSnapshots(ctx, trust.ID, before, int(limit))
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Discovery history unavailable", err)
		return
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{"data": items, "trust": "boot", "limit_per_server": store.MCPBootSnapshotLimit})
}

// diffMCPBootSnapshots compares from (default: the parent of to) with to
// (default: the latest snapshot). missing_grants lists the boot grants the
// to snapshot does not offer in the validated profile.
func (s *Server) diffMCPBootSnapshots(w http.ResponseWriter, r *http.Request) {
	trust, ok := s.mcpBootHistoryReady(w, r)
	if !ok {
		return
	}
	from, okFrom := positiveQuery(r, "from", 1<<62)
	to, okTo := positiveQuery(r, "to", 1<<62)
	if !okFrom || !okTo {
		problem(w, 400, "invalid_filter", "from and to must be snapshot IDs")
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 3*time.Second)
	defer cancel()
	after, parent, err := s.store.GetMCPBootSnapshot(ctx, trust.ID, to)
	if errors.Is(err, store.ErrIdentityNotFound) {
		problem(w, 404, "not_found", "Snapshot not found")
		return
	}
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Discovery history unavailable", err)
		return
	}
	explicit := from != 0
	if !explicit {
		from = parent
	}
	var before []store.MCPSnapshotTool
	if from != 0 {
		prev, _, err := s.store.GetMCPBootSnapshot(ctx, trust.ID, from)
		switch {
		case errors.Is(err, store.ErrIdentityNotFound) && explicit:
			problem(w, 404, "not_found", "Snapshot not found")
			return
		case errors.Is(err, store.ErrIdentityNotFound):
			// The parent left the bounded history: compare with nothing.
			from = 0
		case err != nil:
			s.fail(w, r, 503, "storage_unavailable", "Discovery history unavailable", err)
			return
		default:
			before = prev.Tools
		}
	}
	changes, unchanged := store.DiffMCPSnapshots(before, after.Tools)
	live := map[string]store.MCPSnapshotTool{}
	for _, t := range after.Tools {
		live[t.Name] = t
	}
	missing := []string{}
	for _, g := range trust.Tools {
		if t, ok := live[g.Name]; !ok || t.Unsupported {
			missing = append(missing, g.Name)
		}
	}
	body := map[string]any{"to": after.ID, "changes": changes, "unchanged": unchanged, "missing_grants": missing}
	if from != 0 {
		body["from"] = from
	}
	corekit.WriteManagedJSON(w, 200, body)
}
