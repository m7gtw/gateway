// Package prompts is the Go client for published m7gtw prompts,
// the counterpart of clients/python. Server-side only: no inference,
// retries, cache, proxy or credential discovery. Standard library only.
package prompts

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"mime"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

// Version of this client.
const Version = "0.1.0-dev.0"

// pattern compiles on first use, so importing the package costs nothing.
type pattern struct{ get func() *regexp.Regexp }

func lazy(expr string) pattern {
	return pattern{sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(expr) })}
}

func (p pattern) MatchString(s string) bool { return p.get().MatchString(s) }

var (
	idPattern       = lazy(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	variablePattern = lazy(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)
	requestPattern  = lazy(`^[A-Za-z0-9._:-]{1,128}$`)
	tracePattern    = lazy(`^[0-9a-f]{2}-[0-9a-f]{32}-[0-9a-f]{16}-[0-9a-f]{2}$`)
	digestPattern   = lazy(`^[0-9a-f]{64}$`)
)

var codes = map[string]bool{"overloaded": true, "request_timeout": true, "request_too_large": true, "auth_unavailable": true, "invalid_request": true, "invalid_id": true, "invalid_revision": true, "invalid_label": true, "invalid_variables": true, "scope_forbidden": true, "feature_disabled": true, "entitlement_forbidden": true, "prompt_not_found": true, "prompt_unavailable": true, "prompt_revision_conflict": true, "version_conflict": true, "base_changed": true, "storage_unavailable": true, "unauthorized": true, "team_required": true, "rate_limited": true, "gateway_panic": true, "client_closed_request": true}

// Error is a gateway refusal: safe status and bounded identifiers only; the
// response body is never kept.
type Error struct {
	Status    int
	Code      string
	RequestID string
}

func (e *Error) Error() string {
	return fmt.Sprintf("gateway prompt request failed (status=%d, code=%s)", e.Status, e.Code)
}

// ErrProtocol is an invalid response; ErrTransport a failed exchange. Neither
// wraps the underlying error, which may quote a private URL or body.
var (
	ErrProtocol  = errors.New("gateway returned an invalid prompt response")
	ErrTransport = errors.New("gateway prompt transport failed")
)

// Message is one prompt message.
type Message struct {
	Role    string
	Content string
}

// Variable is a flat_strings_v1 variable definition.
type Variable struct {
	Required             bool
	MinLength, MaxLength int
	Enum                 []string
}

// Rendered is a rendered publication.
type Rendered struct {
	ID          string
	Revision    int
	ContentHash string
	Messages    []Message
}

// AsMessages returns fresh role/content maps for an application's separately
// authorized model call.
func (r *Rendered) AsMessages() []map[string]string {
	out := make([]map[string]string, 0, len(r.Messages))
	for _, m := range r.Messages {
		out = append(out, map[string]string{"role": m.Role, "content": m.Content})
	}
	return out
}

// Published is the current publication. SchemaProfile is flat_strings_v1
// (Variables set) or json_schema_v1 (InputSchema set, Variables nil).
type Published struct {
	Rendered
	SchemaProfile string
	Variables     map[string]Variable
	InputSchema   map[string]any
}

// RequestOptions are per call. Revision asserts the current publication;
// it never selects an older one.
type RequestOptions struct {
	Revision int
	// Label (prompt_labels) selects the revision a prompt label points at,
	// published or not; the answer must name it.
	Label       string
	RequestID   string
	Traceparent string
}

// Client is a server-side client. Defaults: timeout 10 s, response ceiling
// 1 MiB. HTTPS is required except loopback or WithInsecureHTTP.
type Client struct {
	base, key string
	maxBytes  int64
	http      *http.Client
}

// Option configures a Client.
type Option func(*settings) error

type settings struct {
	timeout  time.Duration
	maxBytes int64
	insecure bool
}

// WithTimeout bounds each call; greater than zero and at most 300 s.
func WithTimeout(d time.Duration) Option {
	return func(s *settings) error {
		if d <= 0 || d > 300*time.Second {
			return errors.New("timeout must be greater than zero and at most 300 seconds")
		}
		s.timeout = d
		return nil
	}
}

// WithMaxResponseBytes bounds a response, 1 to 16777216 bytes.
func WithMaxResponseBytes(n int64) Option {
	return func(s *settings) error {
		if n < 1 || n > 16<<20 {
			return errors.New("max response bytes must be 1..16777216")
		}
		s.maxBytes = n
		return nil
	}
}

// WithInsecureHTTP allows plain HTTP to a non-loopback host.
func WithInsecureHTTP() Option {
	return func(s *settings) error { s.insecure = true; return nil }
}

func printableASCII(v string) bool {
	for i := 0; i < len(v); i++ {
		if v[i] < 0x21 || v[i] > 0x7e {
			return false
		}
	}
	return true
}

// New validates the base URL (the gateway root, not /v1) and the key.
func New(baseURL, apiKey string, options ...Option) (*Client, error) {
	s := settings{timeout: 10 * time.Second, maxBytes: 1 << 20}
	for _, o := range options {
		if err := o(&s); err != nil {
			return nil, err
		}
	}
	if !printableASCII(baseURL) || strings.ContainsAny(baseURL, "?#\\") {
		return nil, errors.New("base URL must be an absolute HTTP(S) origin or path prefix without query or fragment")
	}
	u, err := url.Parse(baseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil {
		return nil, errors.New("base URL must not contain credentials, query or fragment")
	}
	host := u.Hostname()
	loopback := strings.EqualFold(host, "localhost")
	if ip := net.ParseIP(host); ip != nil {
		loopback = ip.IsLoopback()
	}
	if u.Scheme == "http" && !loopback && !s.insecure {
		return nil, errors.New("non-loopback HTTP needs WithInsecureHTTP")
	}
	if len(apiKey) < 1 || len(apiKey) > 8192 || !printableASCII(apiKey) {
		return nil, errors.New("API key must be explicit printable ASCII without whitespace")
	}
	// No ambient proxy, no redirects, no cookie jar.
	transport := &http.Transport{Proxy: nil, ForceAttemptHTTP2: true, TLSHandshakeTimeout: s.timeout, ResponseHeaderTimeout: s.timeout}
	client := &http.Client{Transport: transport, Timeout: s.timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return &Client{base: strings.TrimRight(baseURL, "/"), key: apiKey, maxBytes: s.maxBytes, http: client}, nil
}

// String never shows the key.
func (c *Client) String() string { return "prompts.Client(base=<configured>, key=<redacted>)" }

// GoString never shows the key.
func (c *Client) GoString() string { return c.String() }

// Get reads the current publication.
func (c *Client) Get(ctx context.Context, promptID string, o RequestOptions) (*Published, error) {
	raw, err := c.request(ctx, promptID, o, nil)
	if err != nil {
		return nil, err
	}
	return parsePublished(raw, promptID, o.Revision, o.Label)
}

// Render renders a flat_strings_v1 publication with literal string values.
func (c *Client) Render(ctx context.Context, promptID string, variables map[string]string, o RequestOptions) (*Rendered, error) {
	if len(variables) > 64 {
		return nil, errors.New("variables must contain at most 64 named strings of at most 8192 characters")
	}
	copied := map[string]any{}
	for k, v := range variables {
		if !variablePattern.MatchString(k) || !utf8.ValidString(v) || utf8.RuneCountInString(v) > 8192 {
			return nil, errors.New("variables must contain at most 64 named strings of at most 8192 characters")
		}
		copied[k] = v
	}
	raw, err := c.request(ctx, promptID, o, copied)
	if err != nil {
		return nil, err
	}
	return parseRendered(raw, promptID, o.Revision, o.Label)
}

// RenderJSON renders a json_schema_v1 publication with bounded JSON values.
func (c *Client) RenderJSON(ctx context.Context, promptID string, variables map[string]any, o RequestOptions) (*Rendered, error) {
	if variables == nil {
		variables = map[string]any{}
	}
	valid := len(variables) <= 64
	for k := range variables {
		valid = valid && variablePattern.MatchString(k)
	}
	if !valid || checkTree(variables, false) != nil {
		return nil, errors.New("variables must be a bounded safe JSON object")
	}
	raw, err := c.request(ctx, promptID, o, variables)
	if err != nil {
		return nil, err
	}
	return parseRendered(raw, promptID, o.Revision, o.Label)
}

func validRevision(v int) bool { return v >= 1 && v <= 100 }

var labelPattern = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)

func (c *Client) request(ctx context.Context, promptID string, o RequestOptions, variables map[string]any) ([]byte, error) {
	if !idPattern.MatchString(promptID) {
		return nil, errors.New("invalid prompt ID")
	}
	if o.Revision != 0 && !validRevision(o.Revision) {
		return nil, errors.New("revision must be an integer from 1 to 100")
	}
	if o.Label != "" && !labelPattern.MatchString(o.Label) {
		return nil, errors.New("label must be 1-32 lowercase letters, digits, - or _, starting with a letter")
	}
	headers := http.Header{"Authorization": {"Bearer " + c.key}, "Accept": {"application/json"}}
	if o.RequestID != "" {
		if !requestPattern.MatchString(o.RequestID) {
			return nil, errors.New("invalid request ID")
		}
		headers.Set("X-Request-Id", o.RequestID)
	}
	if t := o.Traceparent; t != "" {
		if !tracePattern.MatchString(t) || strings.HasPrefix(t, "ff-") || t[3:35] == strings.Repeat("0", 32) || t[36:52] == strings.Repeat("0", 16) {
			return nil, errors.New("invalid traceparent")
		}
		headers.Set("traceparent", t)
	}
	path, method := "/v1/prompts/"+promptID, http.MethodGet
	var body io.Reader
	if variables == nil {
		query := []string{}
		if o.Revision != 0 {
			query = append(query, "revision="+strconv.Itoa(o.Revision))
		}
		if o.Label != "" {
			query = append(query, "label="+o.Label)
		}
		if len(query) > 0 {
			path += "?" + strings.Join(query, "&")
		}
	} else {
		path, method = path+"/render", http.MethodPost
		payload := map[string]any{"variables": variables}
		if o.Revision != 0 {
			payload["revision"] = o.Revision
		}
		if o.Label != "" {
			payload["label"] = o.Label
		}
		data, err := json.Marshal(payload)
		if err != nil || !utf8.Valid(data) {
			return nil, errors.New("variables must be valid Unicode")
		}
		if len(data) > 256<<10 {
			return nil, errors.New("render request exceeds 256KiB")
		}
		body = bytes.NewReader(data)
		headers.Set("Content-Type", "application/json")
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return nil, ErrTransport
	}
	req.Header = headers
	resp, err := c.http.Do(req)
	if err != nil {
		// The error may carry a private URL: never wrap it.
		return nil, ErrTransport
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, c.maxBytes+1))
	if err != nil {
		return nil, ErrTransport
	}
	rid := resp.Header.Get("X-Request-Id")
	if !requestPattern.MatchString(rid) || strings.Contains(rid, c.key) {
		rid = ""
	}
	if resp.StatusCode != http.StatusOK {
		code := "gateway_error"
		if int64(len(raw)) <= c.maxBytes {
			var e struct {
				Error struct {
					Code string `json:"code"`
				} `json:"error"`
			}
			if json.Unmarshal(raw, &e) == nil && codes[e.Error.Code] {
				code = e.Error.Code
			}
		}
		return nil, &Error{Status: resp.StatusCode, Code: code, RequestID: rid}
	}
	media, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if int64(len(raw)) > c.maxBytes || media != "application/json" {
		return nil, ErrProtocol
	}
	return raw, nil
}

// decodeStrict decodes one JSON value with numbers kept exact, refusing
// duplicate object keys, trailing data and invalid UTF-8.
func decodeStrict(raw []byte) (any, error) {
	if !utf8.Valid(raw) {
		return nil, ErrProtocol
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	value, err := decodeValue(d, 0)
	if err != nil {
		return nil, ErrProtocol
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, ErrProtocol
	}
	return value, nil
}

func decodeValue(d *json.Decoder, depth int) (any, error) {
	if depth > 64 {
		return nil, ErrProtocol
	}
	t, err := d.Token()
	if err != nil {
		return nil, err
	}
	switch v := t.(type) {
	case json.Delim:
		switch v {
		case '{':
			out := map[string]any{}
			for d.More() {
				kt, err := d.Token()
				if err != nil {
					return nil, err
				}
				key, ok := kt.(string)
				if !ok {
					return nil, ErrProtocol
				}
				if _, dup := out[key]; dup {
					return nil, ErrProtocol
				}
				child, err := decodeValue(d, depth+1)
				if err != nil {
					return nil, err
				}
				out[key] = child
			}
			_, err := d.Token()
			return out, err
		case '[':
			out := []any{}
			for d.More() {
				child, err := decodeValue(d, depth+1)
				if err != nil {
					return nil, err
				}
				out = append(out, child)
			}
			_, err := d.Token()
			return out, err
		}
		return nil, ErrProtocol
	case json.Number:
		f, err := v.Float64()
		if err != nil || math.IsInf(f, 0) || math.Abs(f) > 9007199254740991 || len(v) > 64 {
			return nil, ErrProtocol
		}
		if i, err := v.Int64(); err == nil {
			return i, nil
		}
		return f, nil
	default:
		return v, nil
	}
}

func checkTree(value any, schema bool) error {
	nodes := 0
	var visit func(any, int) error
	visit = func(item any, depth int) error {
		nodes++
		maxNodes, maxDepth := 4096, 5
		if schema {
			maxNodes, maxDepth = 65536, 24
		}
		if nodes > maxNodes || depth > maxDepth {
			return ErrProtocol
		}
		switch v := item.(type) {
		case nil, bool:
			return nil
		case string:
			if !utf8.ValidString(v) || !schema && utf8.RuneCountInString(v) > 8192 {
				return ErrProtocol
			}
			return nil
		case int:
			return checkNumber(float64(v))
		case int64:
			return checkNumber(float64(v))
		case float64:
			return checkNumber(v)
		case []any:
			if !schema && len(v) > 64 {
				return ErrProtocol
			}
			for _, child := range v {
				if err := visit(child, depth+1); err != nil {
					return err
				}
			}
			return nil
		case map[string]any:
			for key, child := range v {
				if !utf8.ValidString(key) || len(key) > 8192 {
					return ErrProtocol
				}
				if err := visit(child, depth+1); err != nil {
					return err
				}
			}
			return nil
		}
		return ErrProtocol
	}
	return visit(value, 0)
}

func checkNumber(f float64) error {
	if math.IsNaN(f) || math.IsInf(f, 0) || math.Abs(f) > 9007199254740991 {
		return ErrProtocol
	}
	return nil
}

func safeText(v any) (string, bool) {
	s, ok := v.(string)
	if !ok || !utf8.ValidString(s) {
		return "", false
	}
	for _, r := range s {
		if unicode.Is(unicode.Cc, r) && r != '\n' && r != '\r' && r != '\t' {
			return "", false
		}
	}
	return s, true
}

func exactKeys(m map[string]any, keys ...string) bool {
	if len(m) != len(keys) {
		return false
	}
	for _, k := range keys {
		if _, ok := m[k]; !ok {
			return false
		}
	}
	return true
}

func intOf(v any) (int, bool) {
	i, ok := v.(int64)
	return int(i), ok
}

func parseCommon(raw []byte, promptID string, revision int, rendered bool, label string) (map[string]any, Rendered, error) {
	value, err := decodeStrict(raw)
	m, ok := value.(map[string]any)
	if err != nil || !ok || m["id"] != promptID {
		return nil, Rendered{}, ErrProtocol
	}
	keys := []string{"id", "revision", "content_hash", "messages"}
	if !rendered {
		switch m["schema_profile"] {
		case "flat_strings_v1":
			keys = append(keys, "schema_profile", "variables")
		case "json_schema_v1":
			keys = append(keys, "schema_profile", "input_schema")
		default:
			return nil, Rendered{}, ErrProtocol
		}
	}
	// A read or render by label answers the label it resolved.
	if label != "" {
		if m["label"] != label {
			return nil, Rendered{}, ErrProtocol
		}
		keys = append(keys, "label")
	}
	actual, ok := intOf(m["revision"])
	digest, _ := m["content_hash"].(string)
	source, isList := m["messages"].([]any)
	if !exactKeys(m, keys...) || !ok || !validRevision(actual) || revision != 0 && actual != revision || !digestPattern.MatchString(digest) || !isList || len(source) < 1 || len(source) > 32 {
		return nil, Rendered{}, ErrProtocol
	}
	out := Rendered{ID: promptID, Revision: actual, ContentHash: digest}
	size := 0
	for _, item := range source {
		msg, ok := item.(map[string]any)
		if !ok || !exactKeys(msg, "role", "content") {
			return nil, Rendered{}, ErrProtocol
		}
		role, _ := msg["role"].(string)
		content, ok := safeText(msg["content"])
		if !ok || role != "system" && role != "user" && role != "assistant" {
			return nil, Rendered{}, ErrProtocol
		}
		size += len(content)
		out.Messages = append(out.Messages, Message{Role: role, Content: content})
	}
	limit := 64 << 10
	if rendered {
		limit = 128 << 10
	}
	if size > limit {
		return nil, Rendered{}, ErrProtocol
	}
	return m, out, nil
}

func parseRendered(raw []byte, promptID string, revision int, label string) (*Rendered, error) {
	_, out, err := parseCommon(raw, promptID, revision, true, label)
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func parsePublished(raw []byte, promptID string, revision int, label string) (*Published, error) {
	m, common, err := parseCommon(raw, promptID, revision, false, label)
	if err != nil {
		return nil, err
	}
	out := &Published{Rendered: common, SchemaProfile: m["schema_profile"].(string)}
	if out.SchemaProfile == "json_schema_v1" {
		schema, ok := m["input_schema"].(map[string]any)
		if !ok || checkTree(schema, true) != nil {
			return nil, ErrProtocol
		}
		encoded, _ := json.Marshal(schema)
		properties, isMap := schema["properties"].(map[string]any)
		if len(encoded) > 65536 || schema["type"] != "object" || schema["additionalProperties"] != false || !isMap || len(properties) > 64 {
			return nil, ErrProtocol
		}
		out.InputSchema = schema
		return out, nil
	}
	variables, ok := m["variables"].(map[string]any)
	if !ok || len(variables) > 64 {
		return nil, ErrProtocol
	}
	out.Variables = map[string]Variable{}
	for name, raw := range variables {
		def, ok := raw.(map[string]any)
		if !ok || !variablePattern.MatchString(name) {
			return nil, ErrProtocol
		}
		for k := range def {
			if k != "required" && k != "min_length" && k != "max_length" && k != "enum" {
				return nil, ErrProtocol
			}
		}
		required, okR := def["required"].(bool)
		low, okL := intOf(def["min_length"])
		high, okH := intOf(def["max_length"])
		if !okR || !okL || !okH || low < 0 || low > high || high > 8192 || high < 1 {
			return nil, ErrProtocol
		}
		v := Variable{Required: required, MinLength: low, MaxLength: high, Enum: []string{}}
		if e, present := def["enum"]; present {
			list, ok := e.([]any)
			if !ok || len(list) > 100 {
				return nil, ErrProtocol
			}
			seen := map[string]bool{}
			for _, item := range list {
				s, ok := safeText(item)
				n := utf8.RuneCountInString(s)
				if !ok || n < low || n > high || seen[s] {
					return nil, ErrProtocol
				}
				seen[s] = true
				v.Enum = append(v.Enum, s)
			}
		}
		out.Variables[name] = v
	}
	return out, nil
}
