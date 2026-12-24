package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/lazyregexp"
	"github.com/m7gtw/gateway/internal/mcpclient"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
)

// Console-managed MCP servers. A server enters as a draft, an
// administrator tests it (initialize + tools/list through the egress guard)
// which records a versioned snapshot, then approves tools of that snapshot
// with team grants. Only approved tools whose live schema still matches run.

func (s *Server) mcpManagedRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/admin/mcp/managed-servers", s.listMCPManaged)
	mux.HandleFunc("POST /api/admin/mcp/managed-servers", s.createMCPManaged)
	mux.HandleFunc("POST /api/admin/mcp/managed-servers/import", s.importMCPManaged)
	mux.HandleFunc("PUT /api/admin/mcp/managed-servers/{id}", s.updateMCPManaged)
	mux.HandleFunc("DELETE /api/admin/mcp/managed-servers/{id}", s.deleteMCPManaged)
	mux.HandleFunc("POST /api/admin/mcp/managed-servers/{id}/test", s.testMCPManaged)
	mux.HandleFunc("POST /api/admin/mcp/managed-servers/{id}/approve", s.approveMCPManaged)
	mux.HandleFunc("POST /api/admin/mcp/managed-servers/{id}/reject", s.rejectMCPManaged)
	mux.HandleFunc("POST /api/admin/mcp/managed-servers/{id}/disable", s.disableMCPManaged)
	s.mcpOpenAPIRoutes(mux)
	s.mcpDiscoveryHistoryRoutes(mux)
	s.mcpBootHistoryRoutes(mux)
	s.mcpDelegationRoutes(mux)
	s.durableQueueRoutes(mux)
	s.analyticsStoreRoutes(mux)
	s.extensionRoutes(mux)
}

var managedID = lazyregexp.New(`^[a-z][a-z0-9_-]{1,63}$`)

func originOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

// managedTrust turns an approved row into execution trust. The approvals are
// the grants; ApprovedSchemas pins every tool to the reviewed schema hash.
func managedTrust(m store.MCPManagedServer) *config.MCPExecutionServer {
	t := &config.MCPExecutionServer{ID: m.ID, EndpointURL: m.EndpointURL, Managed: true, ApprovedSchemas: map[string]string{}, Kind: m.Kind}
	if m.Auth == config.MCPAuthPerUserOAuth && m.Kind != "openapi" {
		t.Auth = config.MCPAuthPerUserOAuth
	}
	if m.ApprovedSnapshot != nil {
		t.Snapshot = *m.ApprovedSnapshot
	}
	for _, a := range m.Approvals {
		t.Tools = append(t.Tools, config.MCPToolGrant{Name: a.Name, AllowedTeamIDs: a.AllowedTeamIDs, Arguments: a.Arguments})
		t.ApprovedSchemas[a.Name] = a.SchemaSHA256
	}
	return t
}

// managedPolicy reaches only this server's origin; the guard still refuses
// private, special and (unless the boot policy allows it) loopback addresses
// at dial time, which also defeats DNS rebinding.
func (s *Server) managedPolicy(endpoint string) mcpclient.NetworkPolicy {
	x := s.base.MCPExecution
	return mcpclient.NetworkPolicy{AllowedOrigins: []string{originOf(endpoint)}, AllowedPrivateCIDRs: x.AllowedPrivateCIDRs, AllowLoopbackHTTP: x.AllowLoopbackHTTP}
}

// activeManagedTrust is consulted only when no boot trust matches the ID.
func (s *Server) activeManagedTrust(ctx context.Context, r *http.Request, id string) *config.MCPExecutionServer {
	if !s.current(r).Features["mcp_connect"] || s.store == nil {
		return nil
	}
	if s.mcpBootOwnsServer(id) {
		return nil
	}
	m, err := s.store.GetMCPManaged(ctx, id)
	if err != nil || m.Status != "active" || m.Kind == "openapi" && !s.current(r).Features["mcp_openapi_tools"] {
		return nil
	}
	return managedTrust(m)
}

func (s *Server) mcpBootOwnsServer(id string) bool {
	// A boot entry always owns its ID: a managed server registered before
	// YAML claimed the same ID never becomes its trust.
	for _, b := range s.base.MCP {
		if b.ID == id {
			return true
		}
	}
	for _, b := range s.base.MCPExecution.Servers {
		if b.ID == id {
			return true
		}
	}
	return false
}

func schemaHash(raw json.RawMessage) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// snapshotOf is the listing as a snapshot keeps it. With mcp_tool_scan the
// scan reads each tool's whole description before it is cut to what the
// snapshot stores, so text past the cut still leaves its findings.
func (s *Server) snapshotOf(tools, unsupported []mcpclient.Tool) []store.MCPSnapshotTool {
	scan := s.config.Load().Features["mcp_tool_scan"]
	out := make([]store.MCPSnapshotTool, 0, len(tools)+len(unsupported))
	add := func(t mcpclient.Tool, unsupported bool) {
		desc := t.Description
		if utf8.RuneCountInString(desc) > 300 {
			desc = string([]rune(desc)[:300])
		}
		// The annotations are there only when the session read them
		// (mcp_request_replay); the snapshot of a session without them is
		// what it was before.
		hints := t.Hints()
		tool := store.MCPSnapshotTool{Name: t.Name, Description: desc, SchemaSHA256: schemaHash(t.InputSchema), Unsupported: unsupported, ReadOnlyHint: hintValue(hints.ReadOnly), DestructiveHint: hintValue(hints.Destructive)}
		if scan {
			tool.Findings = mcpToolFindings(t.Name, t.Description)
		}
		out = append(out, tool)
	}
	for _, t := range tools {
		add(t, false)
	}
	for _, t := range unsupported {
		add(t, true)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// quarantine splits live tools of a managed server: an approved tool whose
// schema changed (or vanished) is quarantined; unapproved tools are simply
// not offered. Only real drift of approved tools records a snapshot, so a
// normal call never opens a write transaction.
func (s *Server) quarantine(ctx context.Context, trust *config.MCPExecutionServer, tools, unsupported []mcpclient.Tool) (map[string]bool, bool) {
	quarantined := map[string]bool{}
	changed := false
	live := map[string]string{}
	for _, t := range tools {
		live[t.Name] = schemaHash(t.InputSchema)
	}
	for name, approved := range trust.ApprovedSchemas {
		if live[name] != approved {
			quarantined[name] = true
			changed = true
		}
	}
	if changed {
		recordCtx, cancel := s.admissionStepContext(context.WithoutCancel(ctx), "mcp_quarantine_snapshot", 2*time.Second)
		defer cancel()
		_, _ = s.store.RecordMCPSnapshotFrom(recordCtx, trust.ID, s.snapshotOf(tools, unsupported), true, requestIDFrom(ctx))
	}
	return quarantined, changed
}

func (s *Server) mcpManagedReady(w http.ResponseWriter, r *http.Request, write bool) (adminSession, bool) {
	c := s.current(r)
	if !c.Features["mcp_connect"] || !c.Features["mcp_execution"] {
		problem(w, 404, "feature_disabled", "MCP connect is disabled")
		return adminSession{}, false
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Control storage unavailable", errNoStorage)
		return adminSession{}, false
	}
	if !s.requireSession(w, r, write) {
		return adminSession{}, false
	}
	session, _ := s.readSession(r)
	return session, true
}

func (s *Server) managedProblem(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, store.ErrMCPUnknownTeam):
		problem(w, 400, "team_not_found", "Grant only active teams")
	case errors.Is(err, store.ErrMCPSubmissionGrant):
		problem(w, 400, "submission_grant_forbidden", "A submitted server can be granted only to the team that submitted it")
	case errors.Is(err, store.ErrIdentityNotFound):
		problem(w, 404, "not_found", "MCP server or snapshot not found")
	case errors.Is(err, store.ErrConflict):
		problem(w, 409, "version_conflict", "Reload and retry with the current version")
	case errors.Is(err, store.ErrIdentityExists):
		problem(w, 409, "mcp_server_exists", "An MCP server with this ID already exists")
	case errors.Is(err, store.ErrMCPManagedState):
		problem(w, 409, "mcp_server_state", "The server state does not allow this action")
	default:
		s.fail(w, r, 503, "storage_unavailable", "MCP server storage unavailable", err)
	}
}

// validManaged checks ID uniqueness against boot trust and the endpoint
// rules shared with YAML; the auth mode is none or per_user_oauth.
func (s *Server) validManaged(w http.ResponseWriter, id, name, endpoint, auth string) bool {
	if !managedID.MatchString(id) {
		problem(w, 400, "invalid_mcp_server", "ID must be lowercase, 2-64 characters")
		return false
	}
	if id == config.GatewayMCPServerID {
		// The gateway's own MCP server answers at this ID (management_mcp).
		problem(w, 409, "mcp_server_exists", "This ID is reserved for the gateway's own MCP tools")
		return false
	}
	for _, b := range s.base.MCP {
		if b.ID == id {
			problem(w, 409, "mcp_server_exists", "This ID is declared in YAML")
			return false
		}
	}
	for _, b := range s.base.MCPExecution.Servers {
		if b.ID == id {
			problem(w, 409, "mcp_server_exists", "This ID is declared in YAML")
			return false
		}
	}
	if !config.ValidOrganizationName(name) {
		problem(w, 400, "invalid_mcp_server", "Name must be 1-80 printable characters")
		return false
	}
	if err := config.ValidMCPEndpoint(endpoint, s.base.MCPExecution.AllowLoopbackHTTP); err != nil {
		problem(w, 400, "invalid_mcp_server", "Endpoint must be an absolute https URL without credentials, query or fragment")
		return false
	}
	if auth != "none" && auth != config.MCPAuthPerUserOAuth {
		problem(w, 400, "invalid_mcp_server", "auth must be none or per_user_oauth")
		return false
	}
	if auth == config.MCPAuthPerUserOAuth && (!s.base.Features["mcp_user_oauth"] || s.base.MCPExecution.OAuthRedirectURL == "") {
		problem(w, 400, "invalid_mcp_server", "per_user_oauth requires mcp_user_oauth and mcp_execution.oauth_redirect_url")
		return false
	}
	return true
}

type managedInput struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	EndpointURL string `json:"endpoint_url"`
	Auth        string `json:"auth"`
	Version     *int64 `json:"version"`
}

func (s *Server) listMCPManaged(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.mcpManagedReady(w, r, false); !ok {
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 3*time.Second)
	defer cancel()
	items, err := s.store.ListMCPManaged(ctx)
	if err != nil {
		s.managedProblem(w, r, err)
		return
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{"data": items})
}

func (s *Server) createMCPManaged(w http.ResponseWriter, r *http.Request) {
	session, ok := s.mcpManagedReady(w, r, true)
	if !ok {
		return
	}
	var in managedInput
	if !decodeIdentity(w, r, &in) || !s.validManaged(w, in.ID, in.Name, in.EndpointURL, in.Auth) {
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 3*time.Second)
	defer cancel()
	m, err := s.store.CreateMCPManaged(ctx, store.MCPManagedServer{ID: in.ID, Name: in.Name, EndpointURL: in.EndpointURL, Auth: in.Auth, Source: "console", SubmittedBy: corekit.ConsoleActor(session)}, requestIDOf(r))
	if err != nil {
		s.managedProblem(w, r, err)
		return
	}
	corekit.WriteManagedJSON(w, 201, m)
}

func (s *Server) updateMCPManaged(w http.ResponseWriter, r *http.Request) {
	session, ok := s.mcpManagedReady(w, r, true)
	if !ok {
		return
	}
	var in managedInput
	if !decodeIdentity(w, r, &in) {
		return
	}
	in.ID = r.PathValue("id")
	if !s.validManaged(w, in.ID, in.Name, in.EndpointURL, in.Auth) {
		return
	}
	if in.Version == nil {
		problem(w, 400, "invalid_mcp_server", "version is required")
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 3*time.Second)
	defer cancel()
	if cur, err := s.store.GetMCPManaged(ctx, in.ID); err == nil && cur.Kind == "openapi" {
		problem(w, 409, "mcp_server_state", "An OpenAPI source is edited by importing a new document")
		return
	}
	m, err := s.store.UpdateMCPManaged(ctx, in.ID, in.Name, in.EndpointURL, in.Auth, *in.Version, corekit.ConsoleActor(session), requestIDOf(r))
	if err != nil {
		s.managedProblem(w, r, err)
		return
	}
	corekit.WriteManagedJSON(w, 200, m)
}

func (s *Server) versionBody(w http.ResponseWriter, r *http.Request) (int64, string, bool) {
	var in struct {
		Version *int64 `json:"version"`
		Notes   string `json:"notes"`
	}
	if !decodeIdentity(w, r, &in) {
		return 0, "", false
	}
	if in.Version == nil || utf8.RuneCountInString(in.Notes) > 500 {
		problem(w, 400, "invalid_mcp_server", "version is required and notes are limited to 500 characters")
		return 0, "", false
	}
	return *in.Version, in.Notes, true
}

func (s *Server) setManagedStatus(w http.ResponseWriter, r *http.Request, status string) {
	session, ok := s.mcpManagedReady(w, r, true)
	if !ok {
		return
	}
	version, notes, ok := s.versionBody(w, r)
	if !ok {
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 3*time.Second)
	defer cancel()
	m, err := s.store.SetMCPManagedStatus(ctx, r.PathValue("id"), status, notes, version, corekit.ConsoleActor(session), requestIDOf(r))
	if err != nil {
		s.managedProblem(w, r, err)
		return
	}
	corekit.WriteManagedJSON(w, 200, m)
}

func (s *Server) rejectMCPManaged(w http.ResponseWriter, r *http.Request) {
	s.setManagedStatus(w, r, "rejected")
}
func (s *Server) disableMCPManaged(w http.ResponseWriter, r *http.Request) {
	s.setManagedStatus(w, r, "disabled")
}

func (s *Server) deleteMCPManaged(w http.ResponseWriter, r *http.Request) {
	session, ok := s.mcpManagedReady(w, r, true)
	if !ok {
		return
	}
	version, _, ok := s.versionBody(w, r)
	if !ok {
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 3*time.Second)
	defer cancel()
	if err := s.store.DeleteMCPManaged(ctx, r.PathValue("id"), version, corekit.ConsoleActor(session), requestIDOf(r)); err != nil {
		s.managedProblem(w, r, err)
		return
	}
	w.WriteHeader(204)
}

// testMCPManaged connects through the guard and records a snapshot. With
// per_user_oauth it uses the administrator's own connected account.
func (s *Server) testMCPManaged(w http.ResponseWriter, r *http.Request) {
	session, ok := s.mcpManagedReady(w, r, true)
	if !ok {
		return
	}
	// The registry's read and the snapshot's write follow admin_timeout;
	// the connection to the MCP server keeps its own outbound bound.
	dctx, dcancel := s.adminStoreContext(r.Context(), 5*time.Second)
	m, err := s.store.GetMCPManaged(dctx, r.PathValue("id"))
	dcancel()
	if err != nil {
		s.managedProblem(w, r, err)
		return
	}
	// timeout-policy:outbound the MCP server's initialize and tool listing, and a refresh of the administrator's token at its authorization server
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	if m.Status == "disabled" || m.Kind == "openapi" {
		// A generated source has no live discovery to test; its snapshot
		// is the imported document.
		s.managedProblem(w, r, store.ErrMCPManagedState)
		return
	}
	trust := managedTrust(m)
	credential := ""
	if trust.Auth == config.MCPAuthPerUserOAuth {
		if session.UserID == "" {
			problem(w, 400, "named_user_required", "Testing a per-user OAuth server needs a named console user with a connected account")
			return
		}
		if credential, err = s.mcpUserToken(ctx, trust, session.UserID); err != nil {
			problem(w, 409, "mcp_auth_required", "Connect your own account in MCP connections, then test again")
			return
		}
	}
	client, err := mcpclient.NewHTTPClient(trust.EndpointURL, s.managedPolicy(trust.EndpointURL))
	if err != nil {
		problem(w, 400, "mcp_trust_unavailable", "Endpoint is not reachable under the egress policy")
		return
	}
	headers := make(http.Header)
	headers.Set("X-Request-Id", requestIDOf(r))
	headers.Set("traceparent", telemetry.FromContext(r.Context()).Child().Traceparent())
	mcp := mcpclient.New(trust.EndpointURL, credential, client, headers)
	mcp.SetMode(s.mcpUpstreamMode(r, trust))
	// The review sees the variant every call will get: with mcp_apps on,
	// the one a server lists to a host that declares MCP Apps (mcp_apps.go).
	declared := s.current(r).Features["mcp_apps"]
	mcp.SetApps(declared)
	// With mcp_request_replay the review also sees, and approves, each
	// tool's annotations, which a replayed call is checked against.
	mcp.SetHints(mcpReplayOn(s.current(r)))
	defer mcp.Close(ctx)
	if err = mcp.Initialize(ctx); err != nil {
		s.mcpUpstreamProblem(w, r, err, "MCP initialization failed (private or unreachable address, wrong URL, or unsupported profile)")
		return
	}
	tools, err := mcp.Tools(ctx)
	if err != nil {
		s.mcpUpstreamProblem(w, r, err, "MCP tool discovery failed for the supported profile")
		return
	}
	snapshot := s.snapshotOf(tools, mcp.Unsupported())
	dctx, dcancel = s.adminStoreContext(r.Context(), 5*time.Second)
	defer dcancel()
	id, err := s.store.RecordMCPSnapshotFrom(dctx, m.ID, snapshot, false, requestIDOf(r))
	if err != nil {
		s.managedProblem(w, r, err)
		return
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{"snapshot_id": id, "tools": snapshot, "protocol_version": mcp.Negotiated(), "protocol_fallback": mcp.Fallback(), "mcp_apps_declared": declared})
}

func (s *Server) approveMCPManaged(w http.ResponseWriter, r *http.Request) {
	session, ok := s.mcpManagedReady(w, r, true)
	if !ok {
		return
	}
	var in struct {
		SnapshotID int64                   `json:"snapshot_id"`
		Tools      []store.MCPToolApproval `json:"tools"`
		Notes      string                  `json:"notes"`
		Version    *int64                  `json:"version"`
		// AcknowledgeSideEffects is required to approve a generated API
		// tool whose method is not GET or HEAD.
		AcknowledgeSideEffects bool `json:"acknowledge_side_effects"`
		// BaseSnapshotID is the approved snapshot the reviewer compared
		// against; required for a re-approval while
		// mcp_discovery_history is on.
		BaseSnapshotID *int64 `json:"base_snapshot_id"`
	}
	if !decodeIdentity(w, r, &in) {
		return
	}
	if in.Version == nil || in.SnapshotID <= 0 || len(in.Tools) == 0 || len(in.Tools) > 256 || utf8.RuneCountInString(in.Notes) > 500 {
		problem(w, 400, "invalid_mcp_server", "snapshot_id, version and at least one tool with team grants are required")
		return
	}
	seen := map[string]bool{}
	for _, t := range in.Tools {
		if !config.ValidMCPToolName(t.Name) || seen[t.Name] || len(t.AllowedTeamIDs) == 0 || len(t.AllowedTeamIDs) > 128 {
			problem(w, 400, "invalid_mcp_server", "Each approved tool needs a unique name and an explicit team list")
			return
		}
		seen[t.Name] = true
		for _, team := range t.AllowedTeamIDs {
			if team == "" || team == "*" || len(team) > 128 || strings.ContainsAny(team, "\r\n\x00") {
				problem(w, 400, "invalid_mcp_server", "Team grants must be explicit team IDs")
				return
			}
		}
		if len(t.Arguments) > 0 && !s.current(r).Features["mcp_argument_conditions"] {
			// Refused, never dropped: an approval that lost its
			// conditions would be wider than the reviewer wrote it.
			problem(w, 404, "feature_disabled", "Argument conditions are disabled (mcp_argument_conditions); approve the tool without arguments or turn the feature on")
			return
		}
		if err := config.ValidateMCPArgumentConditions(t.Arguments); err != nil {
			// gateway:problem-client the validation error is the gateway's own fixed text with a bound and, at most, the argument name the administrator sent
			problem(w, 400, "invalid_mcp_argument_condition", "Tool "+t.Name+": "+err.Error())
			return
		}
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 3*time.Second)
	defer cancel()
	cur, err := s.store.GetMCPManaged(ctx, r.PathValue("id"))
	if err != nil {
		s.managedProblem(w, r, err)
		return
	}
	if cur.Kind == "openapi" {
		if !s.current(r).Features["mcp_openapi_tools"] {
			problem(w, 404, "feature_disabled", "OpenAPI tools are disabled")
			return
		}
		if !s.openAPIApprovalChecked(w, r, cur.ID, in.SnapshotID, in.Tools, in.AcknowledgeSideEffects) {
			return
		}
	}
	m, err := s.store.ApproveMCPManagedReviewed(ctx, r.PathValue("id"), in.SnapshotID, in.Tools, in.Notes, *in.Version, corekit.ConsoleActor(session), requestIDOf(r), s.mcpApprovalReview(r, in.BaseSnapshotID))
	if isReviewBase(err) {
		// gateway:problem-client a grant change needs the explicit review of the diff from the approved snapshot
		problem(w, 409, "mcp_review_required", "base_snapshot_id must be the currently approved snapshot (omit it for a first approval); review the changes since that snapshot and retry")
		return
	}
	if err != nil {
		s.managedProblem(w, r, err)
		return
	}
	corekit.WriteManagedJSON(w, 200, m)
}

// importMCPManaged reads the mcpServers object of Claude Desktop or Cursor.
// Remote entries become drafts; stdio entries are refused because the gateway
// never executes local commands; nothing becomes executable on import.
func (s *Server) importMCPManaged(w http.ResponseWriter, r *http.Request) {
	session, ok := s.mcpManagedReady(w, r, true)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	var in struct {
		MCPServers map[string]struct {
			URL     string            `json:"url"`
			Type    string            `json:"type"`
			Command string            `json:"command"`
			Headers map[string]string `json:"headers"`
		} `json:"mcpServers"`
	}
	if json.NewDecoder(r.Body).Decode(&in) != nil || len(in.MCPServers) == 0 || len(in.MCPServers) > 50 {
		problem(w, 400, "invalid_import", "Expected an mcp.json object with 1-50 mcpServers")
		return
	}
	type outcome struct {
		Name   string `json:"name"`
		ID     string `json:"id,omitempty"`
		Reason string `json:"reason,omitempty"`
	}
	result := map[string][]outcome{"imported": {}, "skipped": {}, "errors": {}}
	names := make([]string, 0, len(in.MCPServers))
	for name := range in.MCPServers {
		names = append(names, name)
	}
	sort.Strings(names)
	ctx, cancel := s.adminStoreContext(r.Context(), 10*time.Second)
	defer cancel()
	for _, name := range names {
		entry := in.MCPServers[name]
		id := strings.Trim(regexp.MustCompile(`[^a-z0-9_-]+`).ReplaceAllString(strings.ToLower(name), "-"), "-")
		if len(id) > 0 && (id[0] < 'a' || id[0] > 'z') {
			id = "mcp-" + id
		}
		switch {
		case entry.Command != "" || entry.Type == "stdio":
			result["skipped"] = append(result["skipped"], outcome{Name: name, Reason: "stdio servers run local commands; the gateway only connects to remote servers"})
			continue
		case entry.URL == "":
			result["errors"] = append(result["errors"], outcome{Name: name, Reason: "missing url"})
			continue
		}
		probe := httptestRecorder{}
		if !s.validManaged(&probe, id, name, entry.URL, "none") {
			result["errors"] = append(result["errors"], outcome{Name: name, ID: id, Reason: probe.message()})
			continue
		}
		if _, err := s.store.CreateMCPManaged(ctx, store.MCPManagedServer{ID: id, Name: name, EndpointURL: entry.URL, Auth: "none", Source: "import", SubmittedBy: corekit.ConsoleActor(session)}, requestIDOf(r)); err != nil {
			reason := "could not be stored"
			if errors.Is(err, store.ErrIdentityExists) {
				reason = "an MCP server with this ID already exists"
			}
			result["errors"] = append(result["errors"], outcome{Name: name, ID: id, Reason: reason})
			continue
		}
		o := outcome{Name: name, ID: id}
		if len(entry.Headers) > 0 {
			o.Reason = "headers were not imported; configure authentication before testing"
		}
		result["imported"] = append(result["imported"], o)
	}
	corekit.WriteManagedJSON(w, 200, result)
}

// httptestRecorder captures the problem written by validManaged so the
// import can report it per entry instead of failing the whole request.
type httptestRecorder struct {
	header http.Header
	body   []byte
}

func (h *httptestRecorder) Header() http.Header {
	if h.header == nil {
		h.header = http.Header{}
	}
	return h.header
}
func (h *httptestRecorder) Write(b []byte) (int, error) {
	h.body = append(h.body, b...)
	return len(b), nil
}
func (h *httptestRecorder) WriteHeader(int) {}
func (h *httptestRecorder) message() string {
	var p struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	_ = json.Unmarshal(h.body, &p)
	return p.Error.Message
}
