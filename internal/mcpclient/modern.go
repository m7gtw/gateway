package mcpclient

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"mime"
	"net/http"
	"strconv"
	"strings"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// MCP protocol revision 2026-07-28 (flag mcp_protocol_2026_07_28):
// the stateless revision. There is no initialize handshake and no session;
// every request carries its version and client capabilities in _meta and
// the MCP-Protocol-Version, Mcp-Method and Mcp-Name headers. server/discover
// replaces initialize as the up-front probe.
//
// Modes:
//   - ModeLegacy: 2025-11-25 only (the default, and the only mode while the
//     flag is off).
//   - ModeModern: 2026-07-28 only; a server that cannot speak it fails with
//     ErrVersion and nothing falls back.
//   - ModeAuto: 2026-07-28 first. The legacy revision is used only when the
//     server is legacy-era (its answer to server/discover is not a modern
//     JSON-RPC error) or when a modern server itself lists 2025-11-25 as its
//     only common version. The fallback is reported by Fallback, never
//     silent.
const (
	ModeLegacy = ProtocolVersion
	ModeModern = ProtocolModern
	ModeAuto   = "auto"
)

// MCP error codes of the 2026-07-28 reserved range.
const (
	CodeHeaderMismatch                  = -32020
	CodeMissingRequiredClientCapability = -32021
	CodeUnsupportedProtocolVersion      = -32022
)

// ErrVersion is a server that does not support the protocol version the
// gateway requires; it still matches ErrProtocol.
var ErrVersion = fmt.Errorf("%w: the server does not support the required MCP protocol version", ErrProtocol)

// ErrInputRequired is an InputRequiredResult (multi round-trip request):
// the gateway answers no elicitation, sampling or roots request.
var ErrInputRequired = fmt.Errorf("%w: the server asked for client input, which this gateway does not provide", ErrProtocol)

// ValidMode reports whether mode is a protocol policy this client knows.
func ValidMode(mode string) bool {
	return mode == ModeLegacy || mode == ModeModern || mode == ModeAuto
}

// SetMode selects the protocol policy before Initialize; an unknown mode
// keeps the legacy revision.
func (c *Client) SetMode(mode string) {
	if ValidMode(mode) {
		c.mode = mode
	}
}

// Negotiated is the revision this session speaks after Initialize, empty
// before.
func (c *Client) Negotiated() string { return c.version }

// Fallback names why an auto session uses the legacy revision: "legacy_server"
// (the server answered server/discover as a legacy server) or
// "server_advertised" (a modern server listed no common modern version).
// It is empty otherwise.
func (c *Client) Fallback() string { return c.fallback }

func (c *Client) modern() bool { return c.version == ProtocolModern }

// clientMeta are the per-request protocol fields of the stateless revision.
func (c *Client) clientMeta() map[string]any {
	meta := map[string]any{
		"io.modelcontextprotocol/protocolVersion":    ProtocolModern,
		"io.modelcontextprotocol/clientInfo":         map[string]string{"name": "m7gtw", "version": "1"},
		"io.modelcontextprotocol/clientCapabilities": c.capabilities(),
	}
	// OpenTelemetry trace context in _meta (SEP-414), the same value as the
	// traceparent header.
	if tp := c.headers.Get("traceparent"); tp != "" {
		meta["traceparent"] = tp
	}
	return meta
}

func (c *Client) withMeta(params any) any {
	p, ok := params.(map[string]any)
	if !ok || p == nil {
		p = map[string]any{}
	}
	out := make(map[string]any, len(p)+1)
	for k, v := range p {
		out[k] = v
	}
	meta := c.clientMeta()
	if own, ok := p["_meta"].(map[string]any); ok {
		// A request's own _meta (a progress token) joins the client's.
		for k, v := range own {
			meta[k] = v
		}
	}
	out["_meta"] = meta
	return out
}

// discover probes with server/discover. On success the session is modern;
// a legacy-era answer falls back to initialize only in auto mode.
func (c *Client) discover(ctx context.Context) error {
	c.version = ProtocolModern
	id := c.next
	c.next++
	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": "server/discover", "params": c.withMeta(nil)})
	req, e := c.request(ctx, http.MethodPost, body)
	if e != nil {
		c.version = ""
		return e
	}
	req.Header.Set("Mcp-Method", "server/discover")
	resp, e := c.http.Do(req)
	if e != nil {
		c.version = ""
		return transportError(ctx, e)
	}
	defer resp.Body.Close()
	raw, e := io.ReadAll(io.LimitReader(resp.Body, 64<<10+1))
	if e != nil {
		c.version = ""
		return transportError(ctx, e)
	}
	if len(raw) > 64<<10 {
		c.version = ""
		return ErrLimit
	}
	if c.credential != "" && bytes.Contains(raw, []byte(c.credential)) {
		c.version = ""
		return ErrProtocol
	}
	c.bytes += len(raw)
	if media, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type")); media == "text/event-stream" {
		// Stateless servers often answer over SSE, a legacy one's -32601
		// included: classify the response message itself.
		msg, ok := sseResponse(raw)
		if !ok {
			c.version = ""
			return ErrProtocol
		}
		raw = msg
		resp.Header.Set("Content-Type", "application/json")
	}
	switch {
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		c.version = ""
		return ErrUnauthorized
	case resp.StatusCode == http.StatusOK && !errorBody(raw):
		result, err := discoverResult(resp, raw, id)
		if err != nil {
			c.version = ""
			return err
		}
		c.resources = result.Capabilities["resources"] != nil
		return c.choose(ctx, result.SupportedVersions, result.Capabilities["tools"] != nil)
	case resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusMethodNotAllowed:
		// A JSON-RPC error with 200 is how a stateless legacy server answers
		// an unknown method; it is classified like a 4xx.
		if code, data, ok := modernError(raw); ok {
			if code != CodeUnsupportedProtocolVersion {
				// A modern server refused the request itself: falling back
				// would downgrade a server that speaks the revision.
				c.version = ""
				return ErrProtocol
			}
			var d struct {
				Supported []string `json:"supported"`
			}
			if json.Unmarshal(data, &d) != nil || len(d.Supported) == 0 || len(d.Supported) > 32 {
				c.version = ""
				return ErrProtocol
			}
			for _, v := range d.Supported {
				if v == ProtocolModern {
					// It refused the version it lists: not a negotiation.
					c.version = ""
					return ErrProtocol
				}
			}
			return c.choose(ctx, d.Supported, true)
		}
		// Not a recognized modern error: a legacy-era server.
		c.version = ""
		if c.mode != ModeAuto {
			return ErrVersion
		}
		c.fallback = "legacy_server"
		return c.initializeLegacy(ctx)
	}
	c.version = ""
	return statusError(resp.StatusCode)
}

// choose picks 2026-07-28 when the server lists it; an auto session takes
// 2025-11-25 only when the server lists it and no modern version.
func (c *Client) choose(ctx context.Context, supported []string, tools bool) error {
	has := func(v string) bool {
		for _, s := range supported {
			if s == v {
				return true
			}
		}
		return false
	}
	if has(ProtocolModern) {
		if !tools {
			c.version = ""
			return ErrProtocol
		}
		c.version = ProtocolModern
		return nil
	}
	c.version = ""
	if c.mode == ModeAuto && has(ProtocolVersion) {
		c.fallback = "server_advertised"
		return c.initializeLegacy(ctx)
	}
	return ErrVersion
}

type discovered struct {
	SupportedVersions []string                   `json:"supportedVersions"`
	Capabilities      map[string]json.RawMessage `json:"capabilities"`
}

func discoverResult(resp *http.Response, raw []byte, id int) (discovered, error) {
	var out discovered
	media, _, e := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if e != nil || media != "application/json" {
		return out, ErrProtocol
	}
	value, done, e := rpcResult(raw, id)
	if e != nil || !done {
		return out, ErrProtocol
	}
	if e = checkResultType(value); e != nil {
		return out, e
	}
	if json.Unmarshal(value, &out) != nil || len(out.SupportedVersions) == 0 || len(out.SupportedVersions) > 32 {
		return out, ErrProtocol
	}
	return out, nil
}

// sseResponse returns the first JSON-RPC response (a message with an id)
// of a bounded SSE body; notifications before it are skipped.
func sseResponse(raw []byte) ([]byte, bool) {
	var data []byte
	flush := func() ([]byte, bool) {
		msg := bytes.TrimSuffix(data, []byte{'\n'})
		data = nil
		var probe struct {
			ID json.RawMessage `json:"id"`
		}
		if len(msg) > 0 && json.Unmarshal(msg, &probe) == nil && len(probe.ID) > 0 {
			return msg, true
		}
		return nil, false
	}
	for _, line := range bytes.Split(bytes.ReplaceAll(raw, []byte("\r\n"), []byte("\n")), []byte("\n")) {
		if len(line) == 0 {
			if msg, ok := flush(); ok {
				return msg, true
			}
			continue
		}
		field, value, _ := bytes.Cut(line, []byte{':'})
		if string(field) == "data" {
			data = append(data, bytes.TrimPrefix(value, []byte{' '})...)
			data = append(data, '\n')
		}
	}
	return flush()
}

// errorBody reports a single JSON-RPC error response.
func errorBody(raw []byte) bool {
	var msg struct {
		Error json.RawMessage `json:"error"`
	}
	return json.Unmarshal(bytes.TrimSpace(raw), &msg) == nil && len(msg.Error) > 0 && string(msg.Error) != "null"
}

// modernError recognizes a 2026-07-28 JSON-RPC error body: one of the codes
// the revision reserves. Anything else is not proof of a modern server.
func modernError(raw []byte) (int, json.RawMessage, bool) {
	var msg struct {
		JSONRPC string `json:"jsonrpc"`
		Error   *struct {
			Code int             `json:"code"`
			Data json.RawMessage `json:"data"`
		} `json:"error"`
	}
	if json.Unmarshal(bytes.TrimSpace(raw), &msg) != nil || msg.JSONRPC != "2.0" || msg.Error == nil {
		return 0, nil, false
	}
	switch msg.Error.Code {
	case CodeHeaderMismatch, CodeMissingRequiredClientCapability, CodeUnsupportedProtocolVersion:
		return msg.Error.Code, msg.Error.Data, true
	}
	return 0, nil, false
}

// modernStatusError classifies a non-200 answer of a modern session.
func modernStatusError(resp *http.Response) error {
	if resp.StatusCode == http.StatusBadRequest {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<10))
		if code, _, ok := modernError(raw); ok && code == CodeUnsupportedProtocolVersion {
			return ErrVersion
		}
	}
	return statusError(resp.StatusCode)
}

// checkResultType applies the resultType rule: absent (an earlier-revision
// server) and "complete" are final results; "input_required" asks for
// input this gateway never provides; any other value is invalid.
func checkResultType(value json.RawMessage) error {
	var r struct {
		ResultType *string `json:"resultType"`
	}
	if json.Unmarshal(value, &r) != nil {
		return ErrProtocol
	}
	if r.ResultType == nil || *r.ResultType == "complete" {
		return nil
	}
	if *r.ResultType == "input_required" {
		return ErrInputRequired
	}
	return ErrProtocol
}

// headerParam is one x-mcp-header annotation: the property path from the
// schema root and the Mcp-Param-{Name} suffix.
type headerParam struct {
	Path []string
	Name string
	Type string
}

// HeaderParams lists the Mcp-Param-* header names of a modern tool.
func (t Tool) HeaderParams() []string {
	out := make([]string, 0, len(t.params))
	for _, p := range t.params {
		out = append(out, "Mcp-Param-"+p.Name)
	}
	return out
}

func tchar(r byte) bool {
	return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.IndexByte("!#$%&'*+-.^_`|~", r) >= 0
}

// headerParams collects and checks the x-mcp-header annotations: a
// nonempty token, case-insensitively unique, on a string, integer or
// boolean property reachable from the root through properties alone.
func headerParams(root map[string]any) ([]headerParam, error) {
	var out []headerParam
	seen := map[string]bool{}
	var walk func(node map[string]any, path []string, reachable bool) error
	walk = func(node map[string]any, path []string, reachable bool) error {
		if raw, ok := node["x-mcp-header"]; ok {
			name, _ := raw.(string)
			if name == "" || len(name) > 64 || !reachable || len(path) == 0 {
				return ErrSchema
			}
			for i := 0; i < len(name); i++ {
				if !tchar(name[i]) {
					return ErrSchema
				}
			}
			if seen[strings.ToLower(name)] {
				return ErrSchema
			}
			seen[strings.ToLower(name)] = true
			kind := ""
			switch t := node["type"].(type) {
			case string:
				kind = t
			case []any:
				for _, x := range t {
					if s, _ := x.(string); s != "null" {
						kind = s
					}
				}
			}
			if kind != "string" && kind != "integer" && kind != "boolean" {
				return ErrSchema
			}
			out = append(out, headerParam{Path: append([]string(nil), path...), Name: name, Type: kind})
		}
		if props, ok := node["properties"].(map[string]any); ok {
			for name, child := range props {
				if sub, ok := child.(map[string]any); ok {
					if e := walk(sub, append(path, name), reachable); e != nil {
						return e
					}
				}
			}
		}
		for _, key := range []string{"items", "additionalProperties"} {
			if sub, ok := node[key].(map[string]any); ok {
				if e := walk(sub, path, false); e != nil {
					return e
				}
			}
		}
		return nil
	}
	if e := walk(root, nil, true); e != nil {
		return nil, e
	}
	return out, nil
}

var canonicalInteger = lazyregexp.New(`^-?(0|[1-9][0-9]{0,15})$`)

// maxSafeInteger is 2^53-1, the integer bound of x-mcp-header values.
var maxSafeInteger = big.NewRat(1<<53-1, 1)

// headerValue renders the argument at a parameter path, or reports it absent
// (missing or null, so the header is omitted).
func headerValue(args map[string]any, p headerParam) (string, bool, error) {
	var cur any = args
	for _, step := range p.Path {
		obj, ok := cur.(map[string]any)
		if !ok {
			return "", false, nil
		}
		if cur, ok = obj[step]; !ok {
			return "", false, nil
		}
	}
	switch v := cur.(type) {
	case nil:
		return "", false, nil
	case string:
		return v, true, nil
	case bool:
		return strconv.FormatBool(v), true, nil
	case json.Number:
		r, e := boundedNumber(v)
		if e != nil || !r.IsInt() || new(big.Rat).Abs(r).Cmp(maxSafeInteger) > 0 {
			return "", false, ErrArguments
		}
		return r.Num().String(), true, nil
	}
	return "", false, ErrArguments
}

// EncodeHeaderValue applies the 2026-07-28 value encoding: plain visible
// ASCII as is, anything else (or text that looks like the sentinel) as
// =?base64?...?=.
func EncodeHeaderValue(v string) string {
	plain := v != "" && v[0] != ' ' && v[0] != '\t' && v[len(v)-1] != ' ' && v[len(v)-1] != '\t'
	for i := 0; plain && i < len(v); i++ {
		if c := v[i]; c != '\t' && (c < 0x20 || c > 0x7e) {
			plain = false
		}
	}
	if v == "" || plain && !(strings.HasPrefix(v, "=?base64?") && strings.HasSuffix(v, "?=")) {
		return v
	}
	return "=?base64?" + base64.StdEncoding.EncodeToString([]byte(v)) + "?="
}

// DecodeHeaderValue reverses EncodeHeaderValue; ok is false for a value
// with invalid characters or a malformed sentinel.
func DecodeHeaderValue(v string) (string, bool) {
	for i := 0; i < len(v); i++ {
		if c := v[i]; c != '\t' && (c < 0x20 || c > 0x7e) {
			return "", false
		}
	}
	if strings.HasPrefix(v, "=?base64?") && strings.HasSuffix(v, "?=") && len(v) >= len("=?base64??=") {
		raw, e := base64.StdEncoding.DecodeString(v[len("=?base64?") : len(v)-2])
		if e != nil {
			return "", false
		}
		return string(raw), true
	}
	return v, true
}

func argumentObject(args json.RawMessage) (map[string]any, error) {
	if len(args) == 0 {
		return map[string]any{}, nil
	}
	v, e := decodeJSON(args)
	if e != nil {
		return nil, ErrArguments
	}
	obj, ok := v.(map[string]any)
	if !ok {
		return nil, ErrArguments
	}
	return obj, nil
}

// callHeaders are the mirrored headers of one modern tools/call.
func callHeaders(tool Tool, args json.RawMessage) (http.Header, error) {
	h := http.Header{}
	h.Set("Mcp-Name", EncodeHeaderValue(tool.Name))
	if len(tool.params) == 0 {
		return h, nil
	}
	obj, e := argumentObject(args)
	if e != nil {
		return nil, e
	}
	for _, p := range tool.params {
		v, present, e := headerValue(obj, p)
		if e != nil {
			return nil, e
		}
		if present {
			h.Set("Mcp-Param-"+p.Name, EncodeHeaderValue(v))
		}
	}
	return h, nil
}

// ErrHeaderMismatch is a request whose mirrored Mcp-Param-* headers do not
// match its arguments.
var ErrHeaderMismatch = errors.New("MCP request headers do not match the request body")

// ValidateParamHeaders is the server-side check of the 2026-07-28 ingress:
// every annotated parameter present in the arguments has its header with the
// same value (after decoding), and no annotated header is sent for an absent
// value. Unannotated Mcp-Param-* headers are ignored, as intermediaries must.
func ValidateParamHeaders(tool Tool, args json.RawMessage, headers http.Header) error {
	if len(tool.params) == 0 {
		return nil
	}
	obj, e := argumentObject(args)
	if e != nil {
		return ErrHeaderMismatch
	}
	for _, p := range tool.params {
		want, present, e := headerValue(obj, p)
		values := headers.Values("Mcp-Param-" + p.Name)
		if e != nil || len(values) > 1 || present != (len(values) == 1) {
			return ErrHeaderMismatch
		}
		if !present {
			continue
		}
		got, ok := DecodeHeaderValue(values[0])
		if !ok {
			return ErrHeaderMismatch
		}
		if p.Type == "integer" {
			// Only a canonical decimal is accepted, so an intermediary
			// reading the header sees exactly the value that is checked.
			if !canonicalInteger.MatchString(got) || got != want {
				return ErrHeaderMismatch
			}
			continue
		}
		if got != want {
			return ErrHeaderMismatch
		}
	}
	return nil
}
