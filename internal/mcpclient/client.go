package mcpclient

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/m7gtw/gateway/internal/neterr"
	"io"
	"mime"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// ProtocolVersion is the legacy (initialize handshake) revision and the
// profile of the REST facade's answers; ProtocolModern is the stateless
// revision offered behind the mcp_protocol_2026_07_28 flag.
const ProtocolVersion = "2025-11-25"
const ProtocolModern = "2026-07-28"
const maxResponse = 1 << 20
const maxSessionBytes = 2 << 20

var ErrProtocol = errors.New("MCP upstream violated the supported protocol profile")
var ErrUpstream = errors.New("MCP upstream request failed")

// Classes of ErrUpstream an operator can act on: each still
// matches errors.Is(err, ErrUpstream).
var (
	ErrUnauthorized = fmt.Errorf("%w: the server refused the credential", ErrUpstream)
	ErrTimeout      = fmt.Errorf("%w: the server did not answer in time", ErrUpstream)
	ErrUnreachable  = fmt.Errorf("%w: the server is unreachable", ErrUpstream)
)

// transportError classifies a failed exchange without exposing its text,
// which can carry addresses or provider detail.
func transportError(ctx context.Context, err error) error {
	var netErr net.Error
	switch {
	case ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout()):
		return ErrTimeout
	case neterr.Unreachable(err):
		return ErrUnreachable
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return ErrUnreachable
	}
	return ErrUpstream
}

func statusError(code int) error {
	if code == http.StatusUnauthorized || code == http.StatusForbidden {
		return ErrUnauthorized
	}
	return ErrUpstream
}

var ErrLimit = errors.New("MCP operation exceeded its resource limit")
var ErrTool = errors.New("MCP tool is unavailable in the supported profile")

type Tool struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"inputSchema"`
	schema      *Schema
	// Meta is the tool's _meta. It is decoded as the server wrote it and
	// read only when it is there; Tools leaves in it the MCP Apps members a
	// session with SetApps keeps, and nothing for a session without it, so
	// a listing without the extension stays as it was before the gateway
	// knew it.
	Meta json.RawMessage `json:"_meta,omitempty"`
	// appURI and appOnly are what the _meta says about the tool's app: the
	// ui:// resource it renders in, and a visibility that leaves the model
	// out. appOnly is read with or without SetApps.
	appURI  string
	appOnly bool
	// params are the x-mcp-header annotations of a tool listed by a
	// 2026-07-28 server, mirrored into Mcp-Param-* headers on each call.
	params []headerParam
	// hints are the tool's annotations, read by a session with SetHints.
	hints Hints
}
type Client struct {
	endpoint, credential, session string
	http                          *http.Client
	next                          int
	bytes                         int
	headers                       http.Header
	// unsupported keeps tools whose input schema is outside the validated
	// profile, so reviewers see them instead of a silent omission.
	unsupported []Tool
	// mode is the protocol policy (ModeLegacy, ModeModern or ModeAuto);
	// version is the revision this session negotiated and fallback why an
	// auto session ended on the legacy revision.
	mode, version, fallback string
	// rpcHeaders are the per-request mirrored headers of a modern call.
	rpcHeaders http.Header
	// progress is the listener of the tools/call in flight that asked for
	// progress (WithProgress); nil otherwise.
	progress *progressState
	// apps declares the MCP Apps extension to the server and keeps the
	// tools' app metadata (SetApps); resources is whether the server
	// advertised the resources capability.
	apps, resources bool
	// hints makes Tools read each tool's annotations (SetHints).
	hints bool
	// allowance is how far the bounded reads of this session may take it
	// past maxSessionBytes.
	allowance int
}

// New creates one operation-local session. It must never be shared across callers.
func New(endpoint, credential string, client *http.Client, headers http.Header) *Client {
	return &Client{endpoint: endpoint, credential: credential, http: client, next: 1, headers: headers.Clone(), mode: ModeLegacy}
}
func (c *Client) Close(ctx context.Context) {
	if c.session != "" {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		req, e := c.request(cleanup, http.MethodDelete, nil)
		if e == nil {
			resp, e := c.http.Do(req)
			if e == nil {
				resp.Body.Close()
			}
		}
	}
	c.http.CloseIdleConnections()
}
func (c *Client) request(ctx context.Context, method string, body []byte) (*http.Request, error) {
	req, e := http.NewRequestWithContext(ctx, method, c.endpoint, bytes.NewReader(body))
	if e != nil {
		return nil, ErrTrust
	}
	req.Header.Set("Accept", "application/json, text/event-stream")
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.modern() {
		// Stateless revision: every POST names its version; there is no
		// session to bind.
		req.Header.Set("MCP-Protocol-Version", ProtocolModern)
	} else if c.next > 1 {
		req.Header.Set("MCP-Protocol-Version", ProtocolVersion)
	}
	if c.session != "" && !c.modern() {
		req.Header.Set("Mcp-Session-Id", c.session)
	}
	if c.credential != "" {
		req.Header.Set("Authorization", "Bearer "+c.credential)
	}
	// Correlation is the only caller metadata eligible for forwarding.
	for _, name := range []string{"X-Request-Id", "traceparent"} {
		if v := c.headers.Get(name); v != "" {
			req.Header.Set(name, v)
		}
	}
	return req, nil
}
func (c *Client) Initialize(ctx context.Context) error {
	if c.mode != ModeLegacy {
		return c.discover(ctx)
	}
	return c.initializeLegacy(ctx)
}
func (c *Client) initializeLegacy(ctx context.Context) error {
	var result struct {
		ProtocolVersion string                     `json:"protocolVersion"`
		Capabilities    map[string]json.RawMessage `json:"capabilities"`
	}
	if e := c.rpc(ctx, "initialize", map[string]any{"protocolVersion": ProtocolVersion, "capabilities": c.capabilities(), "clientInfo": map[string]string{"name": "m7gtw", "version": "1"}}, &result); e != nil {
		return e
	}
	if result.ProtocolVersion != ProtocolVersion || result.Capabilities["tools"] == nil {
		return ErrProtocol
	}
	c.resources = result.Capabilities["resources"] != nil
	if e := c.notify(ctx, "notifications/initialized", nil); e != nil {
		return e
	}
	c.version = ProtocolVersion
	return nil
}
func (c *Client) notify(ctx context.Context, method string, params any) error {
	value := map[string]any{"jsonrpc": "2.0", "method": method}
	if params != nil {
		value["params"] = params
	}
	body, _ := json.Marshal(value)
	req, e := c.request(ctx, http.MethodPost, body)
	if e != nil {
		return e
	}
	resp, e := c.http.Do(req)
	if e != nil {
		return transportError(ctx, e)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return ErrUnauthorized
	}
	if resp.StatusCode != http.StatusAccepted {
		return ErrProtocol
	}
	one := make([]byte, 1)
	n, e := resp.Body.Read(one)
	if n != 0 || e != io.EOF {
		return ErrProtocol
	}
	return nil
}
func (c *Client) rpc(ctx context.Context, method string, params any, out any) error {
	return c.rpcBounded(ctx, method, params, out, maxResponse)
}

// rpcBounded is rpc with its own bound on the answer: an app document is
// larger than any listing or tool result, and its bound is the operator's.
func (c *Client) rpcBounded(ctx context.Context, method string, params any, out any, limit int) error {
	value, e := c.rpcValue(ctx, method, params, limit)
	if e != nil {
		return e
	}
	if json.Unmarshal(value, out) != nil {
		return ErrProtocol
	}
	return nil
}

// rpcValue sends one request and returns its checked result, undecoded.
func (c *Client) rpcValue(ctx context.Context, method string, params any, limit int) (json.RawMessage, error) {
	id := c.next
	c.next++
	if c.modern() {
		params = c.withMeta(params)
	}
	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
	req, e := c.request(ctx, http.MethodPost, body)
	if e != nil {
		return nil, e
	}
	if method == "initialize" {
		req.Header.Del("MCP-Protocol-Version")
	}
	if c.modern() {
		req.Header.Set("Mcp-Method", method)
		for name, values := range c.rpcHeaders {
			req.Header[name] = values
		}
	}
	resp, e := c.http.Do(req)
	if e != nil {
		if ctx.Err() != nil && method != "initialize" {
			c.cancelRequest(ctx, id)
		}
		return nil, transportError(ctx, e)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		if c.modern() {
			return nil, modernStatusError(resp)
		}
		return nil, statusError(resp.StatusCode)
	}
	if c.modern() {
		// A stateless server mints no session; a header it sends anyway is
		// ignored and never echoed.
	} else if method == "initialize" {
		session := resp.Header.Get("Mcp-Session-Id")
		if !validSession(session) {
			return nil, ErrProtocol
		}
		c.session = session
	} else if session := resp.Header.Get("Mcp-Session-Id"); session != "" && session != c.session {
		return nil, ErrProtocol
	}
	media, _, e := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if e != nil {
		return nil, ErrProtocol
	}
	if limit > maxResponse {
		c.allowance += limit - maxResponse
	}
	limited := io.LimitReader(resp.Body, int64(limit)+1)
	var raw []byte
	switch media {
	case "application/json":
		raw, e = io.ReadAll(limited)
	case "text/event-stream":
		raw, e = c.readSSE(ctx, limited, id, limit)
	default:
		return nil, ErrProtocol
	}
	if e != nil {
		resp.Body.Close()
		if ctx.Err() != nil && method != "initialize" {
			c.cancelRequest(ctx, id)
		}
		if errors.Is(e, ErrLimit) && ctx.Err() == nil {
			// An event stream past its bound is the same refusal as a
			// JSON answer past it, not a transport failure.
			return nil, ErrLimit
		}
		return nil, transportError(ctx, e)
	}
	if c.credential != "" && bytes.Contains(raw, []byte(c.credential)) {
		return nil, ErrProtocol
	}
	c.bytes += len(raw)
	if len(raw) > limit || c.bytes > maxSessionBytes+c.allowance {
		return nil, ErrLimit
	}
	value, done, e := rpcResult(raw, id)
	if e == nil && done {
		decoded, parseErr := decodeJSON(value)
		if parseErr != nil || containsSecret(decoded, c.credential, c.session) {
			return nil, ErrProtocol
		}
	}
	if e != nil || !done {
		return nil, ErrProtocol
	}
	if e = checkResultType(value); e != nil {
		return nil, e
	}
	return value, nil
}
func (c *Client) cancelRequest(ctx context.Context, id int) {
	if c.modern() {
		// Closing the response stream is the cancellation signal of the
		// stateless revision; it defines no notifications/cancelled.
		return
	}
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	_ = c.notify(cleanup, "notifications/cancelled", map[string]any{"requestId": id})
}
func validSession(s string) bool {
	if len(s) > 128 {
		return false
	}
	for _, r := range s {
		if r < 33 || r > 126 {
			return false
		}
	}
	return true
}
func rpcResult(raw []byte, id int) (json.RawMessage, bool, error) {
	if !utf8.Valid(raw) {
		return nil, false, ErrProtocol
	}
	decoded, e := decodeJSON(raw)
	if e != nil {
		return nil, false, ErrProtocol
	}
	msg, ok := decoded.(map[string]any)
	if !ok || msg["jsonrpc"] != "2.0" {
		return nil, false, ErrProtocol
	}
	if method, exists := msg["method"]; exists {
		if _, present := msg["id"]; present {
			return nil, false, ErrProtocol
		}
		name, ok := method.(string)
		if !ok || !strings.HasPrefix(name, "notifications/") {
			return nil, false, ErrProtocol
		}
		return nil, false, nil
	}
	number, ok := msg["id"].(json.Number)
	if !ok || string(number) != strconv.Itoa(id) {
		return nil, false, ErrProtocol
	}
	result, hasResult := msg["result"]
	_, hasError := msg["error"]
	if hasResult == hasError || hasError || result == nil {
		return nil, false, ErrProtocol
	}
	value, e := json.Marshal(result)
	if e != nil {
		return nil, false, ErrProtocol
	}
	return value, true, nil
}

// leaks reports whether an upstream message carries the session's credential
// or session ID; such a message is never relayed.
func (c *Client) leaks(raw []byte) bool {
	for _, secret := range []string{c.credential, c.session} {
		if secret != "" && bytes.Contains(raw, []byte(secret)) {
			return true
		}
	}
	return false
}

func containsSecret(value any, secrets ...string) bool {
	has := func(text string) bool {
		for _, secret := range secrets {
			if secret != "" && strings.Contains(text, secret) {
				return true
			}
		}
		return false
	}
	switch v := value.(type) {
	case string:
		return has(v)
	case map[string]any:
		for name, item := range v {
			if has(name) || containsSecret(item, secrets...) {
				return true
			}
		}
	case []any:
		for _, item := range v {
			if containsSecret(item, secrets...) {
				return true
			}
		}
	}
	return false
}
func splitSSE(data []byte, atEOF bool) (advance int, token []byte, err error) {
	for i, b := range data {
		if b == '\n' {
			return i + 1, data[:i], nil
		}
		if b == '\r' {
			if i+1 == len(data) && !atEOF {
				return 0, nil, nil
			}
			n := i + 1
			if n < len(data) && data[n] == '\n' {
				n++
			}
			return n, data[:i], nil
		}
	}
	if atEOF && len(data) > 0 {
		return len(data), data, nil
	}
	return 0, nil, nil
}
func (c *Client) readSSE(ctx context.Context, r io.Reader, id, limit int) ([]byte, error) {
	// One event carries at most 128 KiB, except the answer of a bounded
	// read, whose document arrives in one event of up to its own bound.
	event := 128 << 10
	if limit > maxResponse {
		event = limit
	}
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 4096), event)
	scanner.Split(splitSSE)
	var data []byte
	events := 0
	total := 0
	first := true
	for scanner.Scan() {
		if e := ctx.Err(); e != nil {
			return nil, e
		}
		line := scanner.Bytes()
		total += len(line) + 1
		if total > limit || c.bytes+total > maxSessionBytes+c.allowance {
			return nil, ErrLimit
		}
		if first {
			line = bytes.TrimPrefix(line, []byte{0xef, 0xbb, 0xbf})
			first = false
		}
		if len(line) == 0 {
			events++
			if events > 512 {
				return nil, ErrLimit
			}
			if len(data) > 0 {
				raw := bytes.TrimSuffix(data, []byte{'\n'})
				_, done, e := rpcResult(raw, id)
				if e != nil {
					return nil, e
				}
				if done {
					c.bytes += total - len(raw)
					return append([]byte(nil), raw...), nil
				}
				if c.progress != nil && !c.leaks(raw) {
					c.progress.relay(raw)
				}
			}
			data = nil
			continue
		}
		if line[0] == ':' {
			continue
		}
		field, value, _ := bytes.Cut(line, []byte{':'})
		value = bytes.TrimPrefix(value, []byte{' '})
		if string(field) == "data" {
			if len(data)+len(value) > event {
				return nil, ErrLimit
			}
			data = append(data, value...)
			data = append(data, '\n')
		}
	}
	if errors.Is(scanner.Err(), bufio.ErrTooLong) {
		// One line past the event bound is an answer past its limit.
		return nil, ErrLimit
	}
	if scanner.Err() != nil {
		return nil, scanner.Err()
	}
	return nil, ErrProtocol
}

// Unsupported lists the tools of the last Tools call that cannot be offered
// because their input schema is outside the supported JSON Schema profile.
func (c *Client) Unsupported() []Tool { return c.unsupported }

func (c *Client) Tools(ctx context.Context) ([]Tool, error) {
	c.unsupported = nil
	tools := make([]Tool, 0)
	names := map[string]bool{}
	cursors := map[string]bool{}
	cursor := ""
	for page := 0; page < 8; page++ {
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		value, e := c.rpcValue(ctx, "tools/list", params, maxResponse)
		if e != nil {
			return nil, e
		}
		var result toolsPage
		if decodeToolsPage(value, &result) != nil {
			return nil, ErrProtocol
		}
		// The annotations are read only when asked for, so a listing
		// without them costs what it did before.
		if c.hints && readPageHints(value, result.Tools) != nil {
			return nil, ErrProtocol
		}
		if len(result.Tools)+len(names) > 256 {
			return nil, ErrLimit
		}
		for _, tool := range result.Tools {
			if !toolName(tool.Name) || names[tool.Name] || len(tool.Description) > 8192 {
				return nil, ErrProtocol
			}
			names[tool.Name] = true
			c.reduceToolMeta(&tool)
			compiled, e := compileSchema(ctx, tool.InputSchema, c.modern())
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if e == nil && c.modern() {
				// An invalid x-mcp-header annotation excludes the tool
				// (2026-07-28 Streamable HTTP); reviewers still see it.
				tool.params, e = headerParams(compiled.root)
			}
			if e != nil {
				c.unsupported = append(c.unsupported, tool)
				continue
			}
			tool.schema = compiled
			tools = append(tools, tool)
		}
		cursor = result.NextCursor
		if cursor == "" {
			return tools, nil
		}
		if len(cursor) > 1024 || cursors[cursor] {
			return nil, ErrProtocol
		}
		cursors[cursor] = true
	}
	return nil, ErrLimit
}
func toolName(s string) bool {
	if len(s) == 0 || len(s) > 128 {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '.' || r == '-') {
			return false
		}
	}
	return true
}

// ValidateArguments checks arguments against the tool's validated schema
// without sending anything.
func (t Tool) ValidateArguments(ctx context.Context, args json.RawMessage) error {
	if t.schema == nil {
		return ErrTool
	}
	return t.schema.Validate(ctx, args)
}

// Call invokes exactly once, only after a same-session tools/list schema was validated.
func (c *Client) Call(ctx context.Context, tool Tool, args json.RawMessage) (json.RawMessage, error) {
	if tool.schema == nil {
		return nil, ErrTool
	}
	if e := tool.schema.Validate(ctx, args); e != nil {
		return nil, e
	}
	var result json.RawMessage
	if c.modern() {
		headers, e := callHeaders(tool, args)
		if e != nil {
			return nil, e
		}
		c.rpcHeaders = headers
		defer func() { c.rpcHeaders = nil }()
	}
	params := map[string]any{"name": tool.Name, "arguments": args}
	if fn := progressFrom(ctx); fn != nil {
		// The caller asked for progress: request it under a token of the
		// gateway's own and relay what arrives before the result.
		c.progress = newProgressState(c.next, fn)
		params["_meta"] = map[string]any{"progressToken": c.progress.token}
		defer func() { c.progress = nil }()
	}
	if e := c.rpc(ctx, "tools/call", params, &result); e != nil {
		return nil, e
	}
	var envelope struct {
		Content           *[]json.RawMessage `json:"content"`
		IsError           *bool              `json:"isError"`
		StructuredContent json.RawMessage    `json:"structuredContent"`
	}
	if json.Unmarshal(result, &envelope) != nil || envelope.Content == nil || len(*envelope.Content) > 256 {
		return nil, ErrProtocol
	}
	return result, nil
}
