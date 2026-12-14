package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/mcpclient"
)

// The core's call sites of artifacts (Enterprise, ee/artifacts): the
// module's tools join the gateway's own MCP server with every check of a
// tool call (mcp_gateway_tools.go), its pages are that server's ui://
// resources under the MCP Apps content policy, and an artifact_publish
// message may be as large as its content bound allows. The module's logic
// is in ee/artifacts; nothing here runs without it.

const (
	// artifactsScope opts a key bound to a console user into the artifact
	// tools; only a global administrator grants it.
	artifactsScope = "mcp:artifacts"
	// artifactsCallCounter counts artifacts.calls_per_minute.
	artifactsCallCounter = "artifacts:calls"
	// artifactResultBytes bounds one artifact tool result: metadata only.
	artifactResultBytes = 64 << 10
	// artifactToolTimeout bounds one artifact tool call: a publish may
	// write its content to the object store.
	artifactToolTimeout = 25 * time.Second
	// artifactPublishTool is the tool whose message may carry a page.
	artifactPublishTool = "artifact_publish"
	// artifactResourcePrefix starts the ui:// URI of a page.
	artifactResourcePrefix = "ui://artifacts/"
)

// The artifacts:* permissions: publishing one's pages, sharing them, and
// managing every page of one's scope (list, restrict, delete).
const (
	permArtifactsPublish = "artifacts:publish"
	permArtifactsShare   = "artifacts:share"
	permArtifactsManage  = "artifacts:manage"
)

// mcpMessageBytes bounds one MCP message, and one REST facade call body
// mcpCallBytes, unless it publishes a page.
const (
	mcpMessageBytes = 72 << 10
	mcpCallBytes    = 70 << 10
)

// artifactToolsOn reports whether the artifact tools are served: the flag
// is on and the module is linked.
func artifactToolsOn(c *config.Config) bool {
	return c.Features["artifacts"] && eehooks.ArtifactTools != nil
}

// artifactActor is the session (a sign-in, or a key's user) as the module
// sees it: the user and their effective artifacts:* permissions. A manager
// manages every page as a global administrator, or the pages of its
// organization as an organization admin.
func artifactActor(session adminSession, k *config.Key) eehooks.ArtifactActor {
	p := effectiveConsolePermissions(session)
	a := eehooks.ArtifactActor{UserID: session.UserID, Publish: p[permArtifactsPublish], Share: p[permArtifactsShare], Manage: p[permArtifactsManage], Operate: p["features:manage"] && session.OrganizationID == "", AuditActor: corekit.ConsoleActor(session)}
	switch {
	case !a.Manage:
	case session.OrganizationID != "":
		a.ManageOrganization = session.OrganizationID
	case session.Role == "admin":
		a.ManageAll = true
	default:
		a.Manage = false
	}
	if k != nil {
		a.KeyID, a.KeyTeam = k.ID, k.Team
	}
	return a
}

// artifactToolLimits are the artifact tools' limits.
func artifactToolLimits(c *config.Config) (string, int, int) {
	return artifactsCallCounter, c.Artifacts.Effective().CallsPerMinute, artifactResultBytes
}

// artifactTools are the module's tools the actor is offered.
func (s *Server) artifactTools(c *config.Config, actor eehooks.ArtifactActor) []gatewayTool {
	out := []gatewayTool{}
	for _, t := range eehooks.ArtifactTools(c) {
		if t.Offered != nil && !t.Offered(actor) {
			continue
		}
		run := t.Run
		out = append(out, gatewayTool{name: t.Name, title: t.Title, description: t.Description, schema: t.Schema, readOnly: t.ReadOnly, destructive: t.Destructive, idempotent: t.Idempotent,
			limits: artifactToolLimits, large: t.LargeArgument,
			// timeout-policy:fixed bounds one artifact tool call in process, inside the MCP operation's own 30 s; its database steps have their own bounds
			timeout: artifactToolTimeout,
			run: func(ctx context.Context, call gatewayToolCall, args map[string]any) askToolResult {
				status, body := run(ctx, serverHost{s}, call.r, actor, args)
				return askToolResult{status: status, body: body}
			}})
	}
	return out
}

// artifactMessageBytes bounds a message that publishes a page: any JSON
// encoding of max_content_bytes (at most six bytes per content byte, the
// \u escape) and the rest of the message.
func artifactMessageBytes(c *config.Config, rest int64) int64 {
	return 6*int64(c.Artifacts.Effective().MaxContentBytes) + rest
}

// mcpMessageLimit is the bound of a message to the MCP ingress: the
// artifact bound when the key may publish a page on the endpoint (the
// gateway's own server, or the composed endpoint that lists it), else
// mcpMessageBytes. A larger message that publishes nothing is still refused
// (mcpOversized).
func (s *Server) mcpMessageLimit(r *http.Request, k *config.Key, serverID string) int64 {
	c := s.current(r)
	if !artifactToolsOn(c) || !gatewayToolScoped(r.Context(), k, artifactsScope) {
		return mcpMessageBytes
	}
	if serverID != config.GatewayMCPServerID && (serverID != "" || !slices.Contains(s.base.MCPExecution.Composition.Effective().Servers, config.GatewayMCPServerID)) {
		return mcpMessageBytes
	}
	return artifactMessageBytes(c, mcpMessageBytes)
}

// mcpPublishTool is the name artifact_publish has on an ingress endpoint:
// m7gtw__artifact_publish on the composed one.
func mcpPublishTool(serverID string) string {
	if serverID == "" {
		return config.GatewayMCPServerID + "__" + artifactPublishTool
	}
	return artifactPublishTool
}

// mcpOversized reports whether a message over mcpMessageBytes publishes
// nothing: only a tools/call of artifact_publish (m7gtw__artifact_publish
// on the composed endpoint) may be larger.
func mcpOversized(raw []byte, msg rpcMessage, serverID string) bool {
	if len(raw) <= mcpMessageBytes {
		return false
	}
	if msg.Method != "tools/call" {
		return true
	}
	var params struct {
		Name string `json:"name"`
	}
	if json.Unmarshal(msg.Params, &params) != nil {
		return true
	}
	return params.Name != mcpPublishTool(serverID)
}

// The bound of a large message, as a 413 names it.
func artifactBoundText(rest int) string {
	return "6 × artifacts.max_content_bytes + " + strconv.Itoa(rest>>10) + " KiB"
}

// A message is read in two steps. Up to the small bound (mcpMessageBytes on
// the ingress, mcpCallBytes on the REST facade) it is read before anything
// else, as every message is. Past it, it is read on only when that first
// part names an artifact_publish call (mayPublish), from a key that holds
// mcp:artifacts on an endpoint that serves the tool (the large bound),
// after the key's limits counted it, and while it holds a slot of
// s.largeBodies: at most artifacts.max_concurrent_large_publishes such
// messages are in memory at once in a process, each at most the large
// bound, and one key holds at most LargePublishesPerKey of them. Anything
// else is refused after at most the small bound plus one byte.

// readPrefix reads at most n+1 bytes of body: more than n means the
// message goes on.
func readPrefix(body io.Reader, n int64) ([]byte, error) {
	return io.ReadAll(io.LimitReader(body, n+1))
}

// readRest reads the rest of a message after its prefix, up to limit bytes
// in all; a message past limit is an *http.MaxBytesError. A declared
// length within the bound sizes the buffer once, so the message is not
// copied as it grows.
func readRest(w http.ResponseWriter, r *http.Request, prefix []byte, limit int64) ([]byte, error) {
	size := int64(len(prefix)) + bytes.MinRead
	if r.ContentLength > 0 && r.ContentLength <= limit {
		size = r.ContentLength + bytes.MinRead
	}
	buf := bytes.NewBuffer(make([]byte, 0, size))
	buf.Write(prefix)
	_, err := buf.ReadFrom(http.MaxBytesReader(w, r.Body, limit-int64(len(prefix))))
	return buf.Bytes(), err
}

// mayPublish reports whether the first part of an oversized message (the
// small bound plus one byte) names a call of tool, which alone lets the
// message be read on: a JSON-RPC message (rpc) must name the method
// tools/call and then params.name, a REST facade body its name, both
// before its arguments. Anything the first part leaves undecided (a field
// that runs past it, the name after the arguments, a batch) is refused, so
// a message that publishes nothing never takes a large read. The whole
// message is checked again once read (mcpOversized).
func mayPublish(prefix []byte, rpc bool, tool string) bool {
	d := json.NewDecoder(bytes.NewReader(prefix))
	if t, err := d.Token(); err != nil || t != json.Delim('{') {
		return false
	}
	// method is confirmed from the start for a REST body, which has none.
	method, inParams := !rpc, !rpc
	for {
		t, err := d.Token()
		if err != nil {
			return false
		}
		key, ok := t.(string)
		if !ok {
			// An object closed without naming the tool.
			return false
		}
		switch {
		case rpc && !inParams && key == "method":
			v, err := d.Token()
			if err != nil || v != "tools/call" {
				return false
			}
			method = true
		case rpc && !inParams && key == "params":
			// The method comes first: params run past the first part.
			if v, err := d.Token(); err != nil || !method || v != json.Delim('{') {
				return false
			}
			inParams = true
		case inParams && key == "name":
			v, err := d.Token()
			return err == nil && method && v == tool
		default:
			var skip json.RawMessage
			if d.Decode(&skip) != nil {
				return false
			}
		}
	}
}

// largeBodyGate counts the large messages being read or handled in this
// process against limits read on every acquire, so a settings change
// applies to the next message: in all, and per key, so one key cannot
// take every slot and starve the others.
type largeBodyGate struct {
	mu   sync.Mutex
	held int
	// byKey counts the slots each key holds; a key holding none has no
	// entry, so the map holds at most limit entries.
	byKey map[string]int
	// freed closes when a slot is released, waking the waiters.
	freed chan struct{}
}

// acquire takes a slot for key while fewer than limit are held in all and
// fewer than perKey by key, waiting at most wait for one; false when none
// came free in time or ctx ended.
func (g *largeBodyGate) acquire(ctx context.Context, key string, limit, perKey int, wait time.Duration) bool {
	timer := time.NewTimer(wait)
	defer timer.Stop()
	for {
		g.mu.Lock()
		if g.held < limit && g.byKey[key] < perKey {
			if g.byKey == nil {
				g.byKey = map[string]int{}
			}
			g.held++
			g.byKey[key]++
			g.mu.Unlock()
			return true
		}
		if g.freed == nil {
			g.freed = make(chan struct{})
		}
		freed := g.freed
		g.mu.Unlock()
		select {
		case <-freed:
		case <-timer.C:
			return false
		case <-ctx.Done():
			return false
		}
	}
}

func (g *largeBodyGate) release(key string) {
	g.mu.Lock()
	g.held--
	if g.byKey[key]--; g.byKey[key] <= 0 {
		delete(g.byKey, key)
	}
	if g.freed != nil {
		close(g.freed)
		g.freed = nil
	}
	g.mu.Unlock()
}

// acquireLargeBody takes a slot of s.largeBodies for one message of key k,
// waiting as long as an MCP operation waits for its own slot; the release
// is nil when none came free.
func (s *Server) acquireLargeBody(r *http.Request, k *config.Key) func() {
	p := s.current(r).Artifacts.Effective()
	if !s.largeBodies.acquire(r.Context(), k.ID, p.MaxConcurrentLargePublishes, p.LargePublishesPerKey(), mcpAdmissionWait) {
		return nil
	}
	return func() { s.largeBodies.release(k.ID) }
}

// largeBodyBusy is the refusal of a large message when no slot came free.
const largeBodyBusy = "Too many large artifact_publish messages are being read (artifacts.max_concurrent_large_publishes, or max_large_publishes_per_key for this key); retry shortly"

// gatewayArtifactResources lists the pages the actor may open as the
// server's ui:// resources.
func (s *Server) gatewayArtifactResources(r *http.Request, actor eehooks.ArtifactActor) ([]any, error) {
	listed, err := eehooks.ArtifactResources(r.Context(), serverHost{s}, r, actor)
	if err != nil {
		return nil, err
	}
	out := make([]any, 0, len(listed))
	for _, res := range listed {
		out = append(out, map[string]any{"uri": res.URI, "name": res.Name, "mimeType": mcpclient.AppMIME})
	}
	return out, nil
}

// artifactResourceURI reports whether uri names a page.
func artifactResourceURI(uri string) bool { return strings.HasPrefix(uri, artifactResourcePrefix) }
