package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/mcpclient"
	"github.com/m7gtw/gateway/internal/store"
)

// Replay of MCP operations (mcp_request_replay, with request_replay).
//
// With the flag on, an MCP operation whose team has a capture policy that
// keeps the sent view is recorded like an inference request: the
// operation as it was sent to the server (its server, method, tool and
// arguments after the guardrails, or the address of an app resource) and,
// for a tool call, the tool's annotations as the server listed them then.
// The answer is not kept: no tool result and never an app document.
//
// A replay (ee/requestreplay) sends that operation again through the
// execution path below, as the operator's own request in the team. A
// tool call is sent again only when the tool was declared read-only when
// it was called and still is (mcpReplayRefusal); a read always is.

// mcpReplayOn says whether MCP operations are captured for replay and
// listings read the tools' annotations: the module is in the build
// (eehooks.MCPReplayFlag) and its flag is on.
func mcpReplayOn(c *config.Config) bool {
	return eehooks.MCPReplayFlag != "" && c.Features[eehooks.MCPReplayFlag]
}

// mcpReplayDialect names the sent view of an MCP operation.
const mcpReplayDialect = "mcp"

type mcpReplayKey struct{}

// mcpReplay is what a replay dispatch tells the execution path: the
// operation to run and, for a tool call, the annotations recorded with
// the call it replays.
type mcpReplay struct {
	op       mcpOp
	captured mcpclient.Hints
}

func mcpReplayOf(ctx context.Context) *mcpReplay {
	v, _ := ctx.Value(mcpReplayKey{}).(*mcpReplay)
	return v
}

// mcpCaptured is an MCP operation kept for replay, once it is authorized
// and what is sent is known.
type mcpCaptured struct {
	policy config.ContentCapturePolicy
	key    *config.Key
	sent   eehooks.MCPReplayOperation
	start  time.Time
	// answer holds the status the operation was answered with.
	answer *mcpAuditWriter
}

// mcpCaptureStart decides whether this operation is kept: the flags, the
// team's plan, and the caller team's policy keeping the sent view for
// audit, sampled like an inference request. A policy narrowed to some
// models or some operations keeps no MCP operation, which names neither.
// A step of a code mode run is not kept: the steps share the run's
// request ID, so each would write a record under one request, and a
// replay resends operations, never a step of a program. nil keeps nothing.
func (s *Server) mcpCaptureStart(r *http.Request, k *config.Key, trust *config.MCPExecutionServer, op mcpOp, name string, args json.RawMessage, answer *mcpAuditWriter) *mcpCaptured {
	c := s.current(r)
	// Without content_capture_evaluation no policy keeps the sent view
	// (contentPolicies), so nothing is kept.
	if !mcpReplayOn(c) || !c.Features["content_capture"] || s.store == nil || isInternalCall(r) || k.Team == "" || mcpSurfaceOf(r.Context()).Surface == "code_mode" {
		return nil
	}
	policies, ok := s.contentPolicies(r.Context(), c)
	if !ok {
		return nil
	}
	p, found := policies[k.Team]
	if !found || p.Disabled || len(p.Keys) > 0 && !corekit.ContainsString(p.Keys, k.ID) || len(p.Models) > 0 || len(p.Operations) != len(config.ContentCaptureOperations) ||
		!p.HasPurpose(config.ContentPurposeAudit) || !p.KeepsView(config.ContentViewSent) {
		return nil
	}
	// A team whose plan leaves the feature out keeps nothing for it; a
	// plan that cannot be read keeps nothing either.
	if !s.requireEntitlement(newMCPCapture(), r, k, eehooks.MCPReplayFlag) || !contentSampled(p.Rate()) {
		return nil
	}
	sent := eehooks.MCPReplayOperation{Server: trust.ID, Method: op.method()}
	switch op.kind {
	case mcpCallTool:
		sent.Tool, sent.Arguments = name, args
		// Filled from the listing; a call that never reached it records
		// none, and declares nothing.
		sent.Annotations = &mcpclient.Hints{}
		// The gateway's own tools declare their annotations here, as they
		// are offered to the key's user now. The large argument one of them
		// takes (the page an artifact_publish carries) is kept by size
		// only: a record never holds a page outside its audience.
		if tool := gatewayToolOf(r.Context(), name); trust.Kind == config.MCPKindGateway && tool != nil {
			hints := tool.hints()
			sent.Annotations = &hints
			if tool.large != "" {
				sent.Arguments, sent.OmittedBytes = omitArgument(args, tool.large)
			}
		}
	case mcpReadAppResource:
		sent.URI = op.uri
	}
	return &mcpCaptured{policy: p, key: k, sent: sent, start: time.Now(), answer: answer}
}

// omitArgument drops the argument named from a call's arguments and
// returns its size in UTF-8 bytes. Arguments that cannot be read are not
// kept at all.
func omitArgument(args json.RawMessage, name string) (json.RawMessage, map[string]int) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(args, &fields) != nil {
		return nil, map[string]int{name: len(args)}
	}
	raw, ok := fields[name]
	if !ok {
		return args, nil
	}
	size := len(raw)
	var text string
	if json.Unmarshal(raw, &text) == nil {
		size = len(text)
	}
	delete(fields, name)
	kept, err := json.Marshal(fields)
	if err != nil {
		return nil, map[string]int{name: size}
	}
	return kept, map[string]int{name: size}
}

// storeMCPCapture writes the record of an MCP operation once it is
// answered, on the request goroutine and bounded, like an inference
// request's: the sent view only, under the policy's retention, redaction
// and encryption.
func (s *Server) storeMCPCapture(r *http.Request, op mcpOp, captured *mcpCaptured) {
	c := s.current(r)
	requestID := requestIDOf(r)
	p, k, status := captured.policy, captured.key, captured.answer.status
	// The operation's own deadline may be spent, or its client gone: the
	// record is written on a bound of its own (a background step), the
	// redaction included.
	ctx, cancel := s.backgroundStoreContext(context.WithoutCancel(r.Context()), 3*time.Second)
	defer cancel()
	body, err := json.Marshal(captured.sent)
	if err != nil {
		return
	}
	truncated := len(body) > p.MaxBytes
	if truncated {
		body = body[:p.MaxBytes]
	}
	keys, err := config.ContentEncryptionKeys(c.Storage)
	if err != nil || len(keys) == 0 {
		s.log.ErrorContext(r.Context(), "content_capture_failed", "request_id", requestID, "reason", "encryption key unavailable")
		return
	}
	side := contentSideOf("application/json", "body", body, truncated)
	side.Dialect = mcpReplayDialect
	plain, err := json.Marshal(contentPlain{Version: 1, Sent: side})
	if err != nil {
		return
	}
	var ok bool
	if plain, ok = s.redactStored(ctx, c, p, plain, k.Team, requestID, true); !ok {
		// redactStored logged why.
		return
	}
	defer clear(plain)
	organization := ""
	if u := usageFor(r); u != nil {
		organization = u.organization
	}
	rec := store.ContentCapture{
		ID: "cc_" + corekit.RandomHex(16), RequestID: requestID, TeamID: k.Team, KeyID: k.ID, Organization: organization,
		Operation: mcpOperation(op), Status: status, Captured: "request",
		OccurredAt:  captured.start.UTC().Truncate(time.Microsecond),
		ExpiresAt:   time.Now().UTC().Add(time.Duration(p.RetentionDays) * 24 * time.Hour).Truncate(time.Microsecond),
		RequestView: config.ContentViewSent, Purposes: []string{config.ContentPurposeAudit}, SentBytes: len(body), SentTruncated: truncated, KeyRef: keys[0].Ref,
	}
	rec.WrappedKey, rec.Ciphertext, _, err = sealContentParts(keys[0], rec, plain, nil)
	if err != nil {
		s.log.ErrorContext(r.Context(), "content_capture_failed", "request_id", requestID, "reason", "encryption failed")
		return
	}
	if err := s.store.InsertContentCapture(ctx, rec); err != nil {
		s.log.ErrorContext(r.Context(), "content_capture_failed", "request_id", requestID, "reason", "storage", "error", err)
		return
	}
	// The request span names the record, as an inference request's does.
	if u := usageFor(r); u != nil {
		u.captureID, u.captureState = rec.ID, captureStateAuditOnly
	}
}

// mcpReplayRefusal checks a replayed call of the tool name against its
// annotations as the server lists them now (live) and, for a
// console-managed server, against the snapshot its review approved, where
// the annotations are pinned. The rule itself is the module's
// (eehooks.MCPReplayRefusal); without it nothing is replayed. Empty allows
// the call.
func (s *Server) mcpReplayRefusal(ctx context.Context, trust *config.MCPExecutionServer, name string, live mcpclient.Hints, replay *mcpReplay) string {
	if eehooks.MCPReplayRefusal == nil {
		return "replay of MCP operations is not part of this build"
	}
	check := eehooks.MCPReplayCheck{Captured: replay.captured, Live: live, Reviewed: trust.Managed}
	if trust.Managed {
		snapshot, err := s.store.GetMCPSnapshot(ctx, trust.ID, trust.Snapshot)
		if err != nil {
			return "the snapshot its review approved could not be read"
		}
		for _, t := range snapshot.Tools {
			if t.Name == name {
				approved := mcpclient.Hints{ReadOnly: snapshotHint(t.ReadOnlyHint), Destructive: snapshotHint(t.DestructiveHint)}
				check.Approved = &approved
			}
		}
	}
	return eehooks.MCPReplayRefusal(check)
}

// snapshotHint is a hint as a snapshot stores it.
func snapshotHint(v *bool) mcpclient.Hint {
	switch {
	case v == nil:
		return mcpclient.HintAbsent
	case *v:
		return mcpclient.HintTrue
	}
	return mcpclient.HintFalse
}

// hintValue is a hint as a snapshot stores it: nil when undeclared.
func hintValue(h mcpclient.Hint) *bool {
	if h == mcpclient.HintAbsent {
		return nil
	}
	v := h == mcpclient.HintTrue
	return &v
}

// mcpReplayDispatch runs a captured MCP operation through the gateway's own
// handler as the operator's request in the team, as replayDispatch does
// for inference: the REST facade's route for a listing or a call, and the
// listing route carrying the resource operation of MCP Apps, which has no
// route of its own (as the ingress runs it).
func (s *Server) mcpReplayDispatch(base context.Context, r *http.Request, team, original string, sent eehooks.MCPReplayOperation) (*httptest.ResponseRecorder, error) {
	op := mcpOp{kind: mcpListTools}
	method, route, body := http.MethodGet, "/v1/mcp/servers/"+sent.Server+"/tools", []byte(nil)
	switch sent.Method {
	case "tools/call":
		op.kind, method, route = mcpCallTool, http.MethodPost, route+"/call"
		args := sent.Arguments
		if len(args) == 0 {
			args = json.RawMessage(`{}`)
		}
		var err error
		if body, err = json.Marshal(map[string]any{"name": sent.Tool, "arguments": args}); err != nil {
			return nil, err
		}
	case "resources/list":
		op.kind = mcpListAppResources
	case "resources/read":
		op = mcpOp{kind: mcpReadAppResource, uri: sent.URI}
	}
	replay := &mcpReplay{op: op}
	if sent.Annotations != nil {
		replay.captured = *sent.Annotations
	}
	return s.replayThrough(base, r, team, original, method, route, body, []string{"mcp:read", "mcp:execute"}, func(ctx context.Context) context.Context {
		return context.WithValue(ctx, mcpReplayKey{}, replay)
	})
}

// mcpAnswerText is what the console shows of a replayed MCP operation's
// answer: the text a tool returned, the names a listing returned, and only
// the count and size of an app resource, never its document.
func mcpAnswerText(body []byte) string {
	var answer struct {
		Data []struct {
			Name string `json:"name"`
			URI  string `json:"uri"`
		} `json:"data"`
		Result *struct {
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
			Contents []struct {
				URI  string `json:"uri"`
				Text string `json:"text"`
			} `json:"contents"`
			IsError bool `json:"isError"`
		} `json:"result"`
	}
	if json.Unmarshal(body, &answer) != nil {
		return ""
	}
	var b strings.Builder
	switch {
	case answer.Result != nil && len(answer.Result.Contents) > 0:
		total := 0
		for _, c := range answer.Result.Contents {
			total += len(c.Text)
		}
		b.WriteString(strconv.Itoa(len(answer.Result.Contents)) + " app document(s), " + strconv.Itoa(total) + " bytes (the document is not shown)")
	case answer.Result != nil:
		if answer.Result.IsError {
			b.WriteString("The tool answered with an error: ")
		}
		for _, part := range answer.Result.Content {
			if part.Type == "text" {
				b.WriteString(part.Text)
			}
		}
	case answer.Data != nil:
		names := make([]string, 0, len(answer.Data))
		for _, item := range answer.Data {
			if item.Name != "" {
				names = append(names, item.Name)
			} else {
				names = append(names, item.URI)
			}
		}
		b.WriteString(strconv.Itoa(len(names)) + " listed: " + strings.Join(names, ", "))
	}
	return b.String()
}

// replayThrough sends one replay through the gateway's own handler as the
// operator's request in the team: the session Playground's identity (its
// own key ID, principal and owner, so quotas, rate limits, caches and the
// ledger are the operator's), the scopes of the operation, origin=replay
// and the link to the original. more adds what the route reads.
func (s *Server) replayThrough(base context.Context, r *http.Request, team, original, method, route string, body []byte, scopes []string, more func(context.Context) context.Context) (*httptest.ResponseRecorder, error) {
	handler, _ := s.self.Load().(http.Handler)
	if handler == nil {
		return nil, errNoStorage
	}
	session, _ := s.readSession(r)
	actor := corekit.ConsoleActor(session)
	caller := &config.Key{ID: corekit.BoundText("replay:"+team+":"+actor, 128), Principal: actor, Team: team, Kind: "virtual", AllowedModels: []string{"*"}, Scopes: scopes}
	if session.UserID != "" {
		caller.Owner = &config.KeyOwner{Kind: "user", ID: session.UserID}
	}
	ctx := context.WithValue(base, playgroundCallerKey{}, caller)
	ctx = context.WithValue(ctx, callLinkKey{}, &callLink{origin: "replay", parent: original})
	ctx = context.WithValue(ctx, replayOfKey{}, original)
	if more != nil {
		ctx = more(ctx)
	}
	var reader io.Reader = http.NoBody
	if body != nil {
		reader = bytes.NewReader(body)
	}
	inner, err := http.NewRequestWithContext(ctx, method, route, reader)
	if err != nil {
		return nil, err
	}
	inner.RemoteAddr, inner.Host, inner.RequestURI = r.RemoteAddr, r.Host, route
	if body != nil {
		inner.Header.Set("Content-Type", "application/json")
	}
	out := httptest.NewRecorder()
	handler.ServeHTTP(replayRecorder{out}, inner)
	return out, nil
}

// replayRecorder holds a replay's answer. The replay's body is already in
// memory, so a read deadline (which the MCP execution path sets) has
// nothing to bound.
type replayRecorder struct{ *httptest.ResponseRecorder }

func (replayRecorder) SetReadDeadline(time.Time) error { return nil }
