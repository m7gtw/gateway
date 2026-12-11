package gateway

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/mcpclient"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
)

// Scheduled MCP health and discovery (flag mcp_scheduled_health). One
// bounded worker per process checks the servers that opted in, one at a
// time, never on a request path and outside the request admission slots.
// A PostgreSQL lease on the database clock makes one replica check a server
// per interval. Drift is measured against the reviewed tool set: the
// approved snapshot of a console-managed server (a change records a
// "scheduled" snapshot and, when an approved tool changed, sets the
// server's drift review, which quarantines it until an administrator
// approves again; nothing is ever approved here), or the previous scheduled
// result of a boot server, whose trust is reviewed in YAML.

// mcpScheduledTick is how often the worker looks for due servers.
var mcpScheduledTick = 15 * time.Second

// mcpScheduledResult is the stored result: the console view plus the tool
// hashes that are the next check's baseline.
type mcpScheduledResult struct {
	mcpHealthResult
	Source  string            `json:"source"`
	Managed bool              `json:"managed"`
	Schemas map[string]string `json:"schemas,omitempty"`
}

type mcpScheduledTarget struct {
	trust   *config.MCPExecutionServer
	managed bool
	network mcpclient.NetworkPolicy
}

// StartMCPScheduledHealth owns the background worker; the channel closes
// when it stops.
func (s *Server) StartMCPScheduledHealth(ctx context.Context) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer corekit.RecoverWorker(s.log, "StartMCPScheduledHealth")
		defer close(done)
		ticker := time.NewTicker(mcpScheduledTick)
		defer ticker.Stop()
		for {
			if ctx.Err() != nil {
				return
			}
			if !s.Panicked() {
				s.runMCPScheduledHealth(ctx)
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return done
}

func mcpScheduledEnabled(c *config.Config) bool {
	return c.Features["mcp_scheduled_health"] && c.Features["mcp_health_checks"] && c.Features["mcp_execution"] && c.Features["mcp_registry"]
}

// mcpScheduledTargets lists the servers a background check may contact:
// enabled boot servers with execution trust, and active console-managed
// servers (not generated API sources). Servers whose calls need a user's
// own credential are never checked in the background.
func (s *Server) mcpScheduledTargets(ctx context.Context, c *config.Config) []mcpScheduledTarget {
	x := s.base.MCPExecution
	boot := mcpclient.NetworkPolicy{AllowedOrigins: x.AllowedOrigins, AllowedPrivateCIDRs: x.AllowedPrivateCIDRs, AllowLoopbackHTTP: x.AllowLoopbackHTTP}
	out := []mcpScheduledTarget{}
	claimed := map[string]bool{}
	for _, m := range s.base.MCP {
		claimed[m.ID] = true
	}
	for i := range x.Servers {
		claimed[x.Servers[i].ID] = true
		if trust := s.mcpHealthTrust(c, x.Servers[i].ID); trust != nil && trust.Auth == "" {
			out = append(out, mcpScheduledTarget{trust: trust, network: boot})
		}
	}
	if !c.Features["mcp_connect"] || s.store == nil {
		return out
	}
	list, err := s.store.ListMCPManaged(ctx)
	if err != nil {
		s.log.WarnContext(ctx, "mcp_scheduled_health_list_failed", "error", "managed servers unavailable")
		return out
	}
	for _, m := range list {
		if m.Status != "active" || m.Kind == "openapi" || m.Auth == config.MCPAuthPerUserOAuth || claimed[m.ID] {
			continue
		}
		trust := managedTrust(m)
		out = append(out, mcpScheduledTarget{trust: trust, managed: true, network: s.managedPolicy(trust.EndpointURL)})
	}
	return out
}

// mcpScheduledChoice is a server's effective schedule and where it came
// from: console, yaml or default.
func (s *Server) mcpScheduledChoice(trust *config.MCPExecutionServer, override *bool) (bool, string) {
	if override != nil {
		return *override, "console"
	}
	if trust != nil && trust.Managed {
		return s.base.MCPExecution.ScheduledHealthDefaults.DefaultEnabled, "default"
	}
	return s.base.MCPExecution.ScheduledHealth(trust)
}

func (s *Server) runMCPScheduledHealth(ctx context.Context) {
	c := s.config.Load()
	if !mcpScheduledEnabled(c) || s.store == nil {
		return
	}
	cfg := s.base.MCPExecution.ScheduledHealthDefaults.Effective()
	listCtx, cancel := s.backgroundStoreContext(ctx, 5*time.Second)
	rows, err := s.store.ListMCPScheduledHealth(listCtx)
	targets := s.mcpScheduledTargets(listCtx, c)
	cancel()
	if err != nil {
		s.log.WarnContext(ctx, "mcp_scheduled_health_list_failed", "error", "schedule storage unavailable")
		return
	}
	overrides := map[string]*bool{}
	for _, row := range rows {
		overrides[row.ServerID] = row.Enabled
	}
	started := 0
	for _, t := range targets {
		if ctx.Err() != nil || started >= cfg.MaxPerTick {
			return
		}
		if on, _ := s.mcpScheduledChoice(t.trust, overrides[t.trust.ID]); !on {
			continue
		}
		token := corekit.RandomHex(16)
		lease := time.Duration(cfg.TimeoutSeconds)*time.Second + 15*time.Second
		claimCtx, cancel := s.backgroundStoreContext(ctx, 3*time.Second)
		prev, err := s.store.ClaimMCPScheduledHealth(claimCtx, t.trust.ID, token, lease)
		cancel()
		if errors.Is(err, store.ErrMCPHealthNotDue) {
			continue
		}
		if err != nil {
			s.log.WarnContext(ctx, "mcp_scheduled_health_claim_failed", "server_id", t.trust.ID, "error", "schedule storage unavailable")
			continue
		}
		started++
		s.runMCPScheduledCheck(ctx, c, t, prev, token, cfg)
	}
}

func jitter(max int) time.Duration {
	if max <= 0 {
		return 0
	}
	n, err := rand.Int(rand.Reader, big.NewInt(int64(max)+1))
	if err != nil {
		return 0
	}
	return time.Duration(n.Int64()) * time.Second
}

func (s *Server) runMCPScheduledCheck(ctx context.Context, c *config.Config, t mcpScheduledTarget, prev json.RawMessage, token string, cfg config.MCPScheduledHealthConfig) {
	requestID := "mcp-health-" + corekit.RandomHex(16)
	span := telemetry.NewRoot("")
	span.RequestID = requestID
	checkCtx, cancel := context.WithTimeout(telemetry.ContextWithSpan(ctx, span), time.Duration(cfg.TimeoutSeconds)*time.Second)
	mode := s.base.MCPExecution.UpstreamProtocol(c.Features["mcp_protocol_2026_07_28"], t.trust)
	result, listed := s.probeMCPWith(checkCtx, t.trust, t.network, !t.managed, mode, requestID, span.Traceparent())
	cancel()
	stored := mcpScheduledResult{mcpHealthResult: result, Source: "scheduled", Managed: t.managed, Schemas: result.schemas}
	var baseline mcpScheduledResult
	hasBaseline := len(prev) > 0 && json.Unmarshal(prev, &baseline) == nil && (baseline.Baseline || baseline.Schemas != nil)
	if hasBaseline && baseline.Schemas == nil {
		// A server that listed no tools has an empty baseline, not none.
		baseline.Schemas = map[string]string{}
	}
	if stored.Schemas == nil && result.Reachable {
		stored.Schemas = map[string]string{}
	}
	// A check that outlived its lease writes nothing: another replica may
	// have recorded a newer listing meanwhile.
	leaseCtx, cancelLease := s.backgroundStoreContext(context.WithoutCancel(ctx), 2*time.Second)
	held := s.store.HoldsMCPScheduledLease(leaseCtx, t.trust.ID, token)
	cancelLease()
	switch {
	case !result.Reachable:
		// A failed check keeps the last known tools as the baseline.
		if hasBaseline {
			stored.Schemas = baseline.Schemas
		}
	case t.managed:
		if held {
			s.mcpScheduledManagedDrift(ctx, t.trust, listed, &stored, requestID)
		}
	case hasBaseline:
		stored.AddedTools, stored.RemovedTools, stored.ChangedTools = toolDrift(baseline.Schemas, stored.Schemas)
	}
	if result.Reachable && !t.managed && held {
		s.recordBootSnapshot(ctx, c, t.trust, listed, "scheduled", result.ProtocolVersion, requestID)
	}
	stored.Baseline = stored.Schemas != nil
	drift := len(stored.AddedTools)+len(stored.RemovedTools)+len(stored.ChangedTools) > 0
	outcome := "reachable"
	switch {
	case !result.Reachable:
		outcome = result.ErrorClass
	case drift:
		outcome = "drift"
	}
	raw, _ := json.Marshal(stored)
	finishCtx, cancelFinish := s.backgroundStoreContext(context.WithoutCancel(ctx), 3*time.Second)
	defer cancelFinish()
	next := time.Duration(cfg.IntervalSeconds)*time.Second + jitter(cfg.JitterSeconds)
	if err := s.store.FinishMCPScheduledHealth(finishCtx, t.trust.ID, token, raw, next); err != nil {
		// The lease expired (or storage failed): another replica may have
		// checked since, so this result is dropped, not written over it.
		outcome = "lost_lease"
	}
	s.metrics.MCPScheduled(outcome)
	s.metrics.MCPHealth(t.trust.ID, map[bool]string{true: "reachable", false: result.ErrorClass}[result.Reachable])
	s.log.InfoContext(ctx, "mcp_scheduled_health_check", "request_id", requestID, "trace_id", span.TraceID, "server_id", t.trust.ID, "reachable", result.Reachable, "tool_count", result.ToolCount, "error_class", result.ErrorClass, "latency_ms", result.LatencyMS, "drift", drift, "outcome", outcome)
	if !result.Reachable && outcome != "lost_lease" {
		s.recordAlertEvent(c, "mcp_health_failed", t.trust.ID, map[string]string{"error_class": result.ErrorClass}, 10*time.Minute)
	}
	if drift && outcome != "lost_lease" {
		s.recordAlertEvent(c, "mcp_tool_drift", t.trust.ID, map[string]string{"summary": driftSummary(stored.mcpHealthResult)}, time.Hour)
	}
}

func driftSummary(r mcpHealthResult) string {
	parts := []string{}
	for _, p := range []struct {
		label string
		names []string
	}{{"added", r.AddedTools}, {"removed", r.RemovedTools}, {"changed", r.ChangedTools}} {
		if len(p.names) > 0 {
			names := p.names
			if len(names) > 5 {
				names = append(append([]string(nil), names[:5]...), "…")
			}
			parts = append(parts, p.label+": "+strings.Join(names, ", "))
		}
	}
	return strings.Join(parts, "; ")
}

// mcpScheduledManagedDrift compares a managed server's live tools with its
// approved snapshot. A difference records a "scheduled" snapshot; when an
// approved tool is missing, unsupported or changed, the server's drift
// review is raised (its calls of that tool are already quarantined by the
// execution path). Nothing is approved.
func (s *Server) mcpScheduledManagedDrift(ctx context.Context, trust *config.MCPExecutionServer, listed []store.MCPSnapshotTool, stored *mcpScheduledResult, requestID string) {
	readCtx, cancel := s.backgroundStoreContext(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	var reviewed []store.MCPSnapshotTool
	if trust.Snapshot != 0 {
		snap, err := s.store.GetMCPSnapshot(readCtx, trust.ID, trust.Snapshot)
		if err != nil {
			s.log.WarnContext(ctx, "mcp_scheduled_health_snapshot_failed", "request_id", requestID, "server_id", trust.ID, "error", "approved snapshot unavailable")
			return
		}
		reviewed = snap.Tools
	}
	changes, _ := store.DiffMCPSnapshots(reviewed, listed)
	for _, ch := range changes {
		switch ch.Change {
		case "added":
			stored.AddedTools = append(stored.AddedTools, ch.Name)
		case "removed":
			stored.RemovedTools = append(stored.RemovedTools, ch.Name)
		case "schema_changed", "support_changed", "description_changed":
			stored.ChangedTools = append(stored.ChangedTools, ch.Name)
		}
	}
	sort.Strings(stored.AddedTools)
	sort.Strings(stored.RemovedTools)
	sort.Strings(stored.ChangedTools)
	// A tool whose scan findings alone differ (findings_changed) is not
	// drift: the server lists what it listed. Its snapshot is still
	// recorded, so the findings reach the review screen, but no tool is
	// reported changed and no drift alert is raised: the scan is advice.
	if len(stored.AddedTools)+len(stored.RemovedTools)+len(stored.ChangedTools) == 0 && !slices.ContainsFunc(changes, func(ch store.MCPSnapshotChange) bool { return ch.Change == "findings_changed" }) {
		return
	}
	live := map[string]store.MCPSnapshotTool{}
	for _, t := range listed {
		live[t.Name] = t
	}
	approvedDrift := false
	for name, hash := range trust.ApprovedSchemas {
		if t, ok := live[name]; !ok || t.Unsupported || t.SchemaSHA256 != hash {
			approvedDrift = true
		}
	}
	if _, err := s.store.RecordMCPSnapshotSource(readCtx, trust.ID, listed, approvedDrift, "scheduled", requestID); err != nil {
		s.log.WarnContext(ctx, "mcp_scheduled_health_snapshot_failed", "request_id", requestID, "server_id", trust.ID, "error", "snapshot could not be recorded")
	}
}

// putMCPScheduledHealth stores the console override of one server's
// schedule: {"enabled": true|false|null}; null returns it to YAML or the
// gateway default.
func (s *Server) putMCPScheduledHealth(w http.ResponseWriter, r *http.Request) {
	if !s.mcpHealthEnabled(w, r, true) {
		return
	}
	if !s.current(r).Features["mcp_scheduled_health"] {
		problem(w, 404, "feature_disabled", "Scheduled MCP health checks are disabled")
		return
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Scheduled checks need control storage", errNoStorage)
		return
	}
	id := r.PathValue("id")
	if !safeMCPID.MatchString(id) {
		problem(w, 400, "invalid_mcp_server", "Invalid MCP server ID")
		return
	}
	var in struct {
		Enabled *bool `json:"enabled"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<10)
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if d.Decode(&in) != nil {
		problem(w, 400, "invalid_request", "Expected {\"enabled\": true, false or null}")
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 3*time.Second)
	defer cancel()
	if !s.mcpScheduledKnown(ctx, r, id) {
		problem(w, 404, "not_found", "Background checks run only for trusted servers that need no user credential")
		return
	}
	if err := s.store.SetMCPScheduledHealth(ctx, id, in.Enabled, requestIDOf(r)); err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Schedule storage unavailable", err)
		return
	}
	s.listMCPScheduledHealth(w, r)
}

func (s *Server) mcpScheduledKnown(ctx context.Context, r *http.Request, id string) bool {
	for _, t := range s.mcpScheduledTargets(ctx, s.current(r)) {
		if t.trust.ID == id {
			return true
		}
	}
	return false
}

// listMCPScheduledHealth serves GET /api/v1/admin/mcp/scheduled-health: the
// effective schedule and last result of every server a background check may
// contact. Reading never contacts a server.
func (s *Server) listMCPScheduledHealth(w http.ResponseWriter, r *http.Request) {
	if !s.mcpHealthEnabled(w, r, false) {
		return
	}
	c := s.current(r)
	if !c.Features["mcp_scheduled_health"] {
		problem(w, 404, "feature_disabled", "Scheduled MCP health checks are disabled")
		return
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Scheduled checks need control storage", errNoStorage)
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	rows, err := s.store.ListMCPScheduledHealth(ctx)
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Schedule storage unavailable", err)
		return
	}
	byID := map[string]store.MCPScheduledHealth{}
	for _, row := range rows {
		byID[row.ServerID] = row
	}
	cfg := s.base.MCPExecution.ScheduledHealthDefaults.Effective()
	items := []map[string]any{}
	for _, t := range s.mcpScheduledTargets(ctx, c) {
		row := byID[t.trust.ID]
		on, source := s.mcpScheduledChoice(t.trust, row.Enabled)
		item := map[string]any{"server_id": t.trust.ID, "managed": t.managed, "enabled": on, "enabled_source": source, "checking": row.Leased}
		if row.NextDueAt != nil && on {
			item["next_due_at"] = row.NextDueAt
		}
		if len(row.Result) > 0 {
			var result mcpScheduledResult
			if json.Unmarshal(row.Result, &result) == nil {
				result.Stale = row.CheckedAt != nil && time.Since(*row.CheckedAt) > 2*time.Duration(cfg.IntervalSeconds)*time.Second
				result.Schemas = nil
				item["result"] = result
			}
		}
		items = append(items, item)
	}
	w.Header().Set("Cache-Control", "private, no-store")
	corekit.WriteJSON(w, 200, map[string]any{"items": items, "scheduled_health": cfg})
}
