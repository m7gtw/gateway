package gateway

import (
	"bytes"
	"encoding/json"
	"mime"
	"net/http"
	"strings"
	"sync"

	"github.com/m7gtw/gateway/internal/mcpclient"
)

// MCP progress relay (mcp_progress_relay): a caller that puts
// _meta.progressToken on tools/call gets the upstream server's
// notifications/progress for that call, under its own token and ahead of
// the result, in a text/event-stream answer (Streamable HTTP allows a POST
// to answer with a stream of related notifications, then the response).
// The upstream sees only a token of the gateway's own. Without the flag,
// the token or an Accept that takes text/event-stream, the answer stays the
// single JSON message it always was.

type mcpProgressRelay struct {
	mu      sync.Mutex
	w       http.ResponseWriter
	token   json.RawMessage
	started bool
}

// mcpProgressToken returns the caller's progress token of a tools/call:
// a string or an integer as validRPCID admits them, as JSON. Empty means none.
func mcpProgressToken(params json.RawMessage) json.RawMessage {
	var p struct {
		Meta struct {
			Token json.RawMessage `json:"progressToken"`
		} `json:"_meta"`
	}
	if json.Unmarshal(params, &p) != nil || len(p.Meta.Token) == 0 || len(p.Meta.Token) > 258 {
		return nil
	}
	token := bytes.TrimSpace(p.Meta.Token)
	if !validRPCID(token) {
		return nil
	}
	return append(json.RawMessage(nil), token...)
}

// acceptsEventStream reports whether the caller's Accept takes an SSE answer.
func acceptsEventStream(r *http.Request) bool {
	for _, value := range r.Header.Values("Accept") {
		for _, part := range strings.Split(value, ",") {
			if media, _, err := mime.ParseMediaType(strings.TrimSpace(part)); err == nil && media == "text/event-stream" {
				return true
			}
		}
	}
	return false
}

// newMCPProgressRelay returns the relay of one tools/call, or nil when the
// call gets a plain JSON answer.
func (s *Server) newMCPProgressRelay(w http.ResponseWriter, r *http.Request, params json.RawMessage) *mcpProgressRelay {
	if !s.current(r).Features["mcp_progress_relay"] || !acceptsEventStream(r) {
		return nil
	}
	token := mcpProgressToken(params)
	if token == nil {
		return nil
	}
	return &mcpProgressRelay{w: w, token: token}
}

// request attaches the relay to the call's request context.
func (p *mcpProgressRelay) request(r *http.Request) *http.Request {
	if p == nil {
		return r
	}
	return r.WithContext(mcpclient.WithProgress(r.Context(), p.send))
}

func (p *mcpProgressRelay) event(msg any) {
	data, err := json.Marshal(msg)
	if err != nil {
		return
	}
	if !p.started {
		h := p.w.Header()
		h.Set("Content-Type", "text/event-stream")
		h.Set("Cache-Control", "no-cache")
		h.Set("X-Accel-Buffering", "no")
		// gateway:problem-client the stream answers a valid tools/call; errors travel inside it as JSON-RPC
		p.w.WriteHeader(http.StatusOK)
		p.started = true
	}
	var b bytes.Buffer
	b.WriteString("event: message\ndata: ")
	b.Write(data)
	b.WriteString("\n\n")
	_, _ = p.w.Write(b.Bytes())
	_ = http.NewResponseController(p.w).Flush()
}

func (p *mcpProgressRelay) send(ev mcpclient.Progress) {
	p.mu.Lock()
	defer p.mu.Unlock()
	params := map[string]any{"progressToken": p.token, "progress": ev.Progress}
	if ev.Total != nil {
		params["total"] = *ev.Total
	}
	if ev.Message != "" {
		params["message"] = ev.Message
	}
	p.event(map[string]any{"jsonrpc": "2.0", "method": "notifications/progress", "params": params})
}

// streaming reports whether the answer already became a stream.
func (p *mcpProgressRelay) streaming() bool {
	if p == nil {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.started
}

// finish writes the call's answer: inside the stream once progress was
// relayed (the HTTP status is already 200 there), otherwise as usual.
func (p *mcpProgressRelay) finish(w http.ResponseWriter, status int, id json.RawMessage, result any, e *rpcError) {
	if p == nil {
		writeRPC(w, status, id, result, e)
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.started {
		writeRPC(w, status, id, result, e)
		return
	}
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	msg := map[string]any{"jsonrpc": "2.0", "id": id}
	if e != nil {
		msg["error"] = e
	} else {
		msg["result"] = result
	}
	p.event(msg)
}
