package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/mcpclient"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
)

// mcpHealthStaleAfter marks a cached result as stale in the console; the
// gateway never re-checks on its own.
const mcpHealthStaleAfter = 5 * time.Minute

type mcpHealthResult struct {
	ServerID     string    `json:"server_id"`
	Reachable    bool      `json:"reachable"`
	ToolCount    int       `json:"tool_count"`
	GrantedTools int       `json:"granted_tools"`
	MissingTools []string  `json:"missing_tools"`
	LatencyMS    int64     `json:"latency_ms"`
	CheckedAt    time.Time `json:"checked_at"`
	ErrorClass   string    `json:"error_class,omitempty"`
	Stale        bool      `json:"stale"`
	// ProtocolVersion is the revision negotiated by the check and
	// ProtocolFallback why an auto check used 2025-11-25.
	ProtocolVersion  string `json:"protocol_version,omitempty"`
	ProtocolFallback string `json:"protocol_fallback,omitempty"`
	// Drift compares tool names and input schemas with the previous
	// successful check of this process; it is empty on the first check.
	AddedTools   []string `json:"added_tools"`
	RemovedTools []string `json:"removed_tools"`
	ChangedTools []string `json:"changed_tools"`
	Baseline     bool     `json:"baseline"`
	schemas      map[string]string
}

func (s *Server) mcpHealthEnabled(w http.ResponseWriter, r *http.Request, write bool) bool {
	if !s.requireSession(w, r, write) {
		return false
	}
	c := s.current(r)
	if !c.Features["mcp_health_checks"] || !c.Features["mcp_execution"] || !c.Features["mcp_registry"] {
		problem(w, 404, "feature_disabled", "MCP health checks are disabled")
		return false
	}
	return true
}

// mcpHealthTrust returns the boot trust entry for an enabled registry server.
// Health checks never reach a URL that execution could not reach.
func (s *Server) mcpHealthTrust(c *config.Config, id string) *config.MCPExecutionServer {
	for _, registry := range c.MCP {
		if registry.ID != id || registry.Disabled || registry.Transport != "streamable_http" {
			continue
		}
		for i := range s.base.MCPExecution.Servers {
			trusted := &s.base.MCPExecution.Servers[i]
			if trusted.ID == id && trusted.EndpointURL == registry.URL {
				return trusted
			}
		}
	}
	return nil
}

func (s *Server) listMCPHealth(w http.ResponseWriter, r *http.Request) {
	if !s.mcpHealthEnabled(w, r, false) {
		return
	}
	c := s.current(r)
	items := make([]mcpHealthResult, 0)
	now := time.Now()
	s.mcpHealth.Range(func(_, value any) bool {
		result := value.(mcpHealthResult)
		// Results for servers that lost trust or left the registry are hidden.
		if s.mcpHealthTrust(c, result.ServerID) != nil {
			result.Stale = now.Sub(result.CheckedAt) > mcpHealthStaleAfter
			items = append(items, result)
		}
		return true
	})
	sort.Slice(items, func(i, j int) bool { return items[i].ServerID < items[j].ServerID })
	w.Header().Set("Cache-Control", "private, no-store")
	corekit.WriteJSON(w, 200, map[string]any{"items": items, "stale_after_seconds": int(mcpHealthStaleAfter.Seconds())})
}

func (s *Server) checkMCPHealth(w http.ResponseWriter, r *http.Request) {
	if !s.mcpHealthEnabled(w, r, true) {
		return
	}
	id := r.PathValue("id")
	if !safeMCPID.MatchString(id) {
		problem(w, 400, "invalid_mcp_server", "Invalid MCP server ID")
		return
	}
	trust := s.mcpHealthTrust(s.current(r), id)
	if trust == nil {
		problem(w, 409, "mcp_untrusted", "Health checks run only for enabled servers with boot execution trust")
		return
	}
	select {
	case s.heavyLimit <- struct{}{}:
		defer func() { <-s.heavyLimit }()
	default:
		// gateway:problem-policy bounded MCP admission intentionally refuses concurrent work
		problem(w, 503, "mcp_busy", "MCP operation capacity is exhausted")
		return
	}
	// timeout-policy:outbound the console's manual check of an MCP server (initialize, discovery, listing); the snapshot it records is its own database step
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	policy := s.base.MCPExecution
	result, listed := s.probeMCPWith(ctx, trust, mcpclient.NetworkPolicy{AllowedOrigins: policy.AllowedOrigins, AllowedPrivateCIDRs: policy.AllowedPrivateCIDRs, AllowLoopbackHTTP: policy.AllowLoopbackHTTP}, true, s.mcpUpstreamMode(r, trust), requestIDOf(r), telemetry.FromContext(r.Context()).Child().Traceparent())
	if result.Reachable {
		s.recordBootSnapshot(r.Context(), s.current(r), trust, listed, "test", result.ProtocolVersion, requestIDOf(r))
	}
	if previous, ok := s.mcpHealth.Load(id); ok {
		old := previous.(mcpHealthResult)
		if !result.Reachable {
			// A failed check keeps the last known tool set as the baseline.
			result.schemas = old.schemas
		} else if old.schemas != nil {
			result.AddedTools, result.RemovedTools, result.ChangedTools = toolDrift(old.schemas, result.schemas)
		}
	}
	result.Baseline = result.schemas != nil
	s.mcpHealth.Store(id, result)
	outcome := "reachable"
	if !result.Reachable {
		outcome = result.ErrorClass
	}
	s.metrics.MCPHealth(id, outcome)
	if !result.Reachable {
		s.recordAlertEvent(s.current(r), "mcp_health_failed", id, map[string]string{"error_class": result.ErrorClass}, 10*time.Minute)
	}
	s.log.InfoContext(r.Context(), "mcp_health_check", "request_id", requestIDOf(r), "server_id", id, "reachable", result.Reachable, "tool_count", result.ToolCount, "error_class", result.ErrorClass, "latency_ms", result.LatencyMS)
	w.Header().Set("Cache-Control", "private, no-store")
	corekit.WriteJSON(w, 200, result)
}

// probeMCPWith is probeMCP under an explicit egress policy; bootCredential
// says whether the server's boot credential_env is used (console-managed
// servers have none). It also returns the snapshot of what was listed.
func (s *Server) probeMCPWith(ctx context.Context, trust *config.MCPExecutionServer, network mcpclient.NetworkPolicy, bootCredential bool, mode, requestID, traceparent string) (mcpHealthResult, []store.MCPSnapshotTool) {
	var listed []store.MCPSnapshotTool
	result := mcpHealthResult{ServerID: trust.ID, MissingTools: []string{}, AddedTools: []string{}, RemovedTools: []string{}, ChangedTools: []string{}}
	started := time.Now()
	finish := func(class string) (mcpHealthResult, []store.MCPSnapshotTool) {
		result.LatencyMS = time.Since(started).Milliseconds()
		result.CheckedAt = time.Now().UTC()
		result.ErrorClass = class
		if class != "" && errors.Is(ctx.Err(), context.DeadlineExceeded) {
			result.ErrorClass = "timeout"
		}
		return result, listed
	}
	credential := ""
	if bootCredential && trust.CredentialEnv != "" {
		credential = config.Secret(trust.CredentialEnv)
		if len(credential) < 16 || len(credential) > 8192 || strings.ContainsAny(credential, "\r\n") {
			return finish("credentials_unavailable")
		}
	}
	client, err := mcpclient.NewHTTPClient(trust.EndpointURL, network)
	if err != nil {
		return finish("trust_unavailable")
	}
	// A machine identity authenticates the probe as it does a call.
	if bootCredential {
		features := s.config.Load().Features
		switch trust.Auth {
		case config.MCPAuthClientCredentials:
			if !features["mcp_client_credentials"] || trust.ClientCredentials == nil {
				return finish("credentials_unavailable")
			}
			if credential, err = s.mcpClientToken(ctx, trust); err != nil {
				return finish("credentials_unavailable")
			}
		case config.MCPAuthAWSSigV4:
			if s.mcpSigV4Client(features, client, trust) != nil {
				return finish("credentials_unavailable")
			}
		}
	}
	headers := make(http.Header)
	headers.Set("X-Request-Id", requestID)
	headers.Set("traceparent", traceparent)
	session := mcpclient.New(trust.EndpointURL, credential, client, headers)
	session.SetMode(mode)
	// A probe lists the variant calls get (mcp_apps.go), so its drift is
	// the calls' drift.
	session.SetApps(s.config.Load().Features["mcp_apps"])
	// The annotations are read as the calls and the review read them, so
	// a probe's snapshot never differs from theirs by them alone.
	session.SetHints(mcpReplayOn(s.config.Load()))
	defer session.Close(ctx)
	if err := session.Initialize(ctx); err != nil {
		if errors.Is(err, mcpclient.ErrVersion) {
			return finish("protocol_version_unsupported")
		}
		return finish("initialize_failed")
	}
	result.ProtocolVersion, result.ProtocolFallback = session.Negotiated(), session.Fallback()
	s.metrics.MCPProtocol("upstream", session.Negotiated(), session.Fallback())
	tools, err := session.Tools(ctx)
	if err != nil {
		return finish("discovery_failed")
	}
	listed = s.snapshotOf(tools, session.Unsupported())
	result.Reachable = true
	result.ToolCount = len(tools)
	offered := make(map[string]bool, len(tools))
	result.schemas = make(map[string]string, len(tools))
	for _, tool := range tools {
		offered[tool.Name] = true
		sum := sha256.Sum256([]byte(tool.InputSchema))
		result.schemas[tool.Name] = hex.EncodeToString(sum[:])
	}
	for _, grant := range trust.Tools {
		if offered[grant.Name] {
			result.GrantedTools++
		} else {
			result.MissingTools = append(result.MissingTools, grant.Name)
		}
	}
	sort.Strings(result.MissingTools)
	return finish("")
}

func toolDrift(old, current map[string]string) (added, removed, changed []string) {
	added, removed, changed = []string{}, []string{}, []string{}
	for name, fp := range current {
		if prior, seen := old[name]; !seen {
			added = append(added, name)
		} else if prior != fp {
			changed = append(changed, name)
		}
	}
	for name := range old {
		if _, still := current[name]; !still {
			removed = append(removed, name)
		}
	}
	sort.Strings(added)
	sort.Strings(removed)
	sort.Strings(changed)
	return added, removed, changed
}
