// Package openapitools turns a bounded OpenAPI 3.0/3.1 profile into draft
// API-operation tools. It is pure: it never fetches the document,
// a server URL or a $ref, and it never runs anything. Every operation
// outside the profile is kept as an unsupported tool with its reasons, so a
// reviewer sees exactly what was not generated.
package openapitools

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/url"
	"sort"
	"strings"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"

	"github.com/m7gtw/gateway/internal/lazyregexp"
	"github.com/m7gtw/gateway/internal/mcpclient"
)

// ErrDocument is a document outside the supported profile as a whole.
var ErrDocument = errors.New("unsupported OpenAPI document")

// Options bound one generation.
type Options struct {
	MaxBytes      int
	MaxOperations int
	// SecurityScheme names the components.securitySchemes entry whose
	// credential the gateway may send; empty means no credential at all.
	SecurityScheme string
}

// Param maps one tool argument to a path or query parameter.
type Param struct {
	Name     string `json:"name"`
	In       string `json:"in"`
	Required bool   `json:"required"`
	Array    bool   `json:"array,omitempty"`
}

// Operation is one generated tool and its explicit HTTP mapping.
type Operation struct {
	Tool        string          `json:"tool"`
	OperationID string          `json:"operation_id,omitempty"`
	Method      string          `json:"method"`
	Path        string          `json:"path"`
	Description string          `json:"description,omitempty"`
	ReadOnly    bool            `json:"read_only"`
	Params      []Param         `json:"params"`
	Body        bool            `json:"body"`
	BodyRequire bool            `json:"body_required,omitempty"`
	Credential  bool            `json:"credential"`
	InputSchema json.RawMessage `json:"input_schema,omitempty"`
	// OutputSchema is the documented 2xx JSON schema, kept as provenance.
	OutputSchema json.RawMessage `json:"output_schema,omitempty"`
	Unsupported  []string        `json:"unsupported,omitempty"`
	// Notes are fields that were dropped without changing what is sent.
	Notes []string `json:"notes,omitempty"`
}

// Hash pins everything a reviewer approves: the mapping, the schemas and the
// binding (base URL and credential header) the calls go to, so a new base URL
// or credential header is a changed tool that needs a new approval. The JSON
// is canonicalized (sorted keys, compact, numbers already canonical) so the
// hash survives a round trip through PostgreSQL JSONB.
func (o Operation) Hash(binding string) string {
	raw, _ := json.Marshal(o)
	var v any
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	if d.Decode(&v) == nil {
		raw, _ = json.Marshal(canonicalNumbers(v))
	}
	sum := sha256.Sum256(append(append(raw, 0), binding...))
	return hex.EncodeToString(sum[:])
}

// Binding is the call target an approval covers.
func Binding(baseURL, header, prefix string) string {
	return baseURL + "\x00" + header + "\x00" + prefix
}

// canonicalNumbers rewrites every number as JSONB prints it: integers without
// exponent or fraction, other values as their shortest exact decimal.
func canonicalNumbers(v any) any {
	switch x := v.(type) {
	case map[string]any:
		for k, child := range x {
			x[k] = canonicalNumbers(child)
		}
		return x
	case []any:
		for i, child := range x {
			x[i] = canonicalNumbers(child)
		}
		return x
	case json.Number:
		return canonicalNumber(x)
	}
	return v
}

// numberRange accepts plain decimals of at most 64 digits on either side
// of the point; JSONB prints anything else differently from its source.
var numberRange = lazyregexp.New(`^-?[0-9]{1,64}(\.[0-9]{1,64})?$`)

// numbersInRange reports whether every number in v can be made canonical:
// an exponent is accepted only when the value it denotes is in range.
func numbersInRange(v any) bool {
	switch x := v.(type) {
	case map[string]any:
		for _, child := range x {
			if !numbersInRange(child) {
				return false
			}
		}
	case []any:
		for _, child := range x {
			if !numbersInRange(child) {
				return false
			}
		}
	case json.Number:
		text := string(x)
		if len(text) > 64 {
			return false
		}
		if strings.ContainsAny(text, "eE") {
			mantissa, exponent, _ := strings.Cut(strings.ToLower(text), "e")
			var e int
			if _, err := fmt.Sscan(exponent, &e); err != nil || e > 64 || e < -64 || len(mantissa) > 32 {
				return false
			}
		}
		return numberRange.MatchString(string(canonicalNumber(x)))
	}
	return true
}

func canonicalNumber(n json.Number) json.Number {
	if len(n) > 64 {
		return n
	}
	r, ok := new(big.Rat).SetString(string(n))
	if !ok {
		return n
	}
	if r.IsInt() {
		return json.Number(r.Num().String())
	}
	for digits := 1; digits <= 64; digits++ {
		text := r.FloatString(digits)
		if back, ok := new(big.Rat).SetString(text); ok && back.Cmp(r) == 0 {
			return json.Number(text)
		}
	}
	return n
}

// Result is a generated draft with its provenance.
type Result struct {
	OpenAPIVersion string      `json:"openapi_version"`
	Title          string      `json:"title"`
	Version        string      `json:"version"`
	SpecSHA256     string      `json:"spec_sha256"`
	Servers        []string    `json:"servers"`
	SecurityHeader string      `json:"security_header,omitempty"`
	SecurityPrefix string      `json:"security_prefix,omitempty"`
	Operations     []Operation `json:"operations"`
	Diagnostics    []string    `json:"diagnostics"`
}

var toolName = lazyregexp.New(`^[A-Za-z0-9_.-]{1,128}$`)

// pathTemplate allows only characters that are already valid in an escaped
// path, plus template braces, so the gateway never has to re-escape a literal.
var pathTemplate = lazyregexp.New(`^[A-Za-z0-9\-._~!$&'()*+,;=:@/{}]+$`)

func hasDotSegment(path string) bool {
	for _, seg := range strings.Split(path, "/") {
		if seg == "." || seg == ".." {
			return true
		}
	}
	return false
}

var headerName = lazyregexp.New(`^[A-Za-z0-9-]{1,64}$`)
var methods = []string{"get", "put", "post", "delete", "patch", "head"}

// Generate parses raw (JSON or YAML) into draft tools.
func Generate(raw []byte, opts Options) (Result, error) {
	if opts.MaxBytes <= 0 || opts.MaxOperations <= 0 {
		return Result{}, ErrDocument
	}
	if len(raw) == 0 || len(raw) > opts.MaxBytes || !utf8.Valid(raw) {
		return Result{}, fmt.Errorf("%w: the document must be 1 byte to %d bytes of UTF-8", ErrDocument, opts.MaxBytes)
	}
	doc, err := decode(raw)
	if err != nil {
		return Result{}, err
	}
	sum := sha256.Sum256(raw)
	res := Result{SpecSHA256: hex.EncodeToString(sum[:]), Servers: []string{}, Operations: []Operation{}, Diagnostics: []string{}}
	version, _ := doc["openapi"].(string)
	if !strings.HasPrefix(version, "3.0.") && !strings.HasPrefix(version, "3.1.") {
		return Result{}, fmt.Errorf("%w: openapi must be 3.0.x or 3.1.x", ErrDocument)
	}
	res.OpenAPIVersion = version
	info, _ := doc["info"].(map[string]any)
	res.Title, _ = info["title"].(string)
	res.Version, _ = info["version"].(string)
	res.Title, res.Version = clip(res.Title, 200), clip(res.Version, 64)
	if servers, ok := doc["servers"].([]any); ok {
		for _, s := range servers {
			if m, ok := s.(map[string]any); ok {
				if u, ok := m["url"].(string); ok && len(res.Servers) < 16 {
					res.Servers = append(res.Servers, clip(u, 512))
				}
			}
		}
	}
	components, _ := doc["components"].(map[string]any)
	g := generator{components: components, budget: &nodeBudget{left: maxSchemaNodes}}
	if opts.SecurityScheme != "" {
		schemes, _ := components["securitySchemes"].(map[string]any)
		scheme, _ := schemes[opts.SecurityScheme].(map[string]any)
		switch {
		case scheme == nil:
			return Result{}, fmt.Errorf("%w: security scheme %q is not declared", ErrDocument, opts.SecurityScheme)
		case scheme["type"] == "http" && strings.EqualFold(fmt.Sprint(scheme["scheme"]), "bearer"):
			res.SecurityHeader, res.SecurityPrefix = "Authorization", "Bearer "
		case scheme["type"] == "apiKey" && scheme["in"] == "header":
			name, _ := scheme["name"].(string)
			if !headerName.MatchString(name) || forbiddenHeader(name) {
				return Result{}, fmt.Errorf("%w: the apiKey header name is not allowed", ErrDocument)
			}
			res.SecurityHeader = name
		default:
			return Result{}, fmt.Errorf("%w: only http bearer and apiKey-in-header schemes can carry the team credential", ErrDocument)
		}
	}
	global, hasGlobal := doc["security"].([]any)
	paths, _ := doc["paths"].(map[string]any)
	if len(paths) == 0 {
		return Result{}, fmt.Errorf("%w: paths is empty", ErrDocument)
	}
	keys := make([]string, 0, len(paths))
	for p := range paths {
		keys = append(keys, p)
	}
	sort.Strings(keys)
	names := map[string]bool{}
	for _, p := range keys {
		item, ok := paths[p].(map[string]any)
		if !ok {
			continue
		}
		if _, ok := item["$ref"]; ok {
			res.Diagnostics = append(res.Diagnostics, fmt.Sprintf("%s: path item $ref is not supported", clip(p, 200)))
			continue
		}
		shared, _ := item["parameters"].([]any)
		for _, m := range methods {
			raw, ok := item[m].(map[string]any)
			if !ok {
				continue
			}
			if len(res.Operations) >= opts.MaxOperations {
				return Result{}, fmt.Errorf("%w: more than %d operations", ErrDocument, opts.MaxOperations)
			}
			security, has := raw["security"].([]any)
			if !has && hasGlobal {
				security = global
			}
			op := g.operation(p, m, raw, shared, security, opts.SecurityScheme)
			if names[op.Tool] {
				op.Unsupported = append(op.Unsupported, "duplicate tool name "+op.Tool)
				op.Tool = clip(op.Tool, 120) + "_" + op.Hash("")[:6]
			}
			names[op.Tool] = true
			res.Operations = append(res.Operations, op)
		}
	}
	for _, k := range []string{"webhooks", "callbacks"} {
		if _, ok := doc[k]; ok {
			res.Diagnostics = append(res.Diagnostics, k+" are ignored")
		}
	}
	return res, nil
}

func decode(raw []byte) (map[string]any, error) {
	var v any
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) > 0 && trimmed[0] == '{' {
		d := json.NewDecoder(bytes.NewReader(raw))
		d.UseNumber()
		if d.Decode(&v) != nil {
			return nil, fmt.Errorf("%w: invalid JSON", ErrDocument)
		}
	} else {
		// yaml.v3 refuses excessive aliasing; one document only.
		d := yaml.NewDecoder(bytes.NewReader(raw))
		var y any
		if d.Decode(&y) != nil {
			return nil, fmt.Errorf("%w: invalid YAML", ErrDocument)
		}
		if d.Decode(new(any)) == nil {
			return nil, fmt.Errorf("%w: one YAML document only", ErrDocument)
		}
		j, err := json.Marshal(y)
		if err != nil {
			return nil, fmt.Errorf("%w: YAML must use string keys", ErrDocument)
		}
		d2 := json.NewDecoder(bytes.NewReader(j))
		d2.UseNumber()
		if d2.Decode(&v) != nil {
			return nil, ErrDocument
		}
	}
	doc, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%w: the document must be an object", ErrDocument)
	}
	if encoded, err := json.Marshal(doc); err != nil || bytes.Contains(encoded, []byte(`\u0000`)) {
		return nil, fmt.Errorf("%w: the document must not contain NUL characters", ErrDocument)
	}
	return doc, nil
}

// maxSchemaNodes bounds the schema nodes one document may expand into: a
// reference is copied wherever it is used, so without a total budget a few
// kilobytes of nested references expand exponentially.
const maxSchemaNodes = 20000

// maxToolSchemaBytes is the gateway's argument validator limit.
const maxToolSchemaBytes = 64 << 10

// maxSchemaTextBytes bounds the values copied into generated schemas per
// document (enum, default, required, descriptions): a large enum behind a
// reference is copied wherever the reference is used.
const maxSchemaTextBytes = 256 << 10

// maxEnumItems bounds one enum, as the gateway's argument validator does.
const maxEnumItems = 64

type nodeBudget struct{ left, bytes int }

// charge counts a copied value against the document's text budget.
func (b *nodeBudget) charge(v any) bool {
	// Once spent, every later copy stops here without walking its value.
	if b.bytes > maxSchemaTextBytes {
		return false
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return false
	}
	b.bytes += len(raw)
	return b.bytes <= maxSchemaTextBytes
}

type generator struct {
	components map[string]any
	budget     *nodeBudget
}

func (g generator) operation(path, method string, raw map[string]any, shared, security []any, scheme string) Operation {
	op := Operation{Method: strings.ToUpper(method), Path: path, Params: []Param{}, ReadOnly: method == "get" || method == "head"}
	id, _ := raw["operationId"].(string)
	switch {
	case toolName.MatchString(id):
		op.Tool, op.OperationID = id, id
	default:
		if id != "" {
			op.Notes = append(op.Notes, "operationId is not a valid tool name; a stable name was derived")
		}
		op.Tool = derivedName(method, path)
	}
	desc, _ := raw["summary"].(string)
	if d, _ := raw["description"].(string); d != "" && desc == "" {
		desc = d
	}
	op.Description = clip(strings.Join(strings.Fields(desc), " "), 300)
	if !strings.HasPrefix(path, "/") || !pathTemplate.MatchString(path) || len(path) > 512 || strings.Contains(path, "//") || hasDotSegment(path) {
		op.Unsupported = append(op.Unsupported, "path must start with / and use only unreserved path characters, without empty or dot segments")
	}
	if dep, _ := raw["deprecated"].(bool); dep {
		op.Notes = append(op.Notes, "deprecated operation")
	}
	// Security: the operation runs only with no requirement, or with one
	// alternative that is exactly the configured scheme.
	if len(security) > 0 {
		satisfied := false
		for _, alt := range security {
			m, _ := alt.(map[string]any)
			if len(m) == 0 {
				satisfied = true // {} means anonymous is allowed
				continue
			}
			if _, ok := m[scheme]; ok && len(m) == 1 && scheme != "" {
				satisfied, op.Credential = true, true
				break
			}
		}
		if !satisfied {
			op.Unsupported = append(op.Unsupported, "its security requirement is not the configured scheme")
		}
	}
	properties := map[string]any{}
	required := []any{}
	params := map[string]map[string]any{}
	order := []string{}
	for _, list := range [][]any{shared, asList(raw["parameters"])} {
		for _, p := range list {
			pm, ok := g.resolve(p, 0)
			if !ok {
				op.Unsupported = append(op.Unsupported, "a parameter could not be resolved")
				continue
			}
			name, _ := pm["name"].(string)
			in, _ := pm["in"].(string)
			key := in + ":" + name
			if _, seen := params[key]; !seen {
				order = append(order, key)
			}
			params[key] = pm // operation level overrides path level
		}
	}
	for _, key := range order {
		pm := params[key]
		name, _ := pm["name"].(string)
		in, _ := pm["in"].(string)
		req, _ := pm["required"].(bool)
		if in == "path" {
			req = true
		}
		switch {
		case in == "header" || in == "cookie":
			if req {
				op.Unsupported = append(op.Unsupported, "required "+in+" parameter "+clip(name, 64))
			} else {
				op.Notes = append(op.Notes, "optional "+in+" parameter "+clip(name, 64)+" is not exposed")
			}
			continue
		case in != "path" && in != "query":
			op.Unsupported = append(op.Unsupported, "parameter location "+clip(in, 16))
			continue
		case !toolName.MatchString(name) || name == "body":
			op.Unsupported = append(op.Unsupported, "parameter name "+clip(name, 64)+" is not a valid argument name")
			continue
		case in == "path" && !strings.Contains(path, "{"+name+"}"):
			op.Unsupported = append(op.Unsupported, "path parameter "+name+" is not in the path")
			continue
		}
		if _, ok := properties[name]; ok {
			op.Unsupported = append(op.Unsupported, "argument "+name+" is both a path and a query parameter")
			continue
		}
		if style, _ := pm["style"].(string); style != "" && style != map[string]string{"path": "simple", "query": "form"}[in] {
			op.Unsupported = append(op.Unsupported, "parameter "+name+" style "+clip(style, 16))
			continue
		}
		if explode, ok := pm["explode"].(bool); ok && in == "query" && !explode {
			op.Unsupported = append(op.Unsupported, "parameter "+name+" with explode false")
			continue
		}
		schema, _ := pm["schema"].(map[string]any)
		converted, array, why := g.paramSchema(schema)
		if why != "" {
			op.Unsupported = append(op.Unsupported, "parameter "+name+": "+why)
			continue
		}
		if in == "path" && array {
			op.Unsupported = append(op.Unsupported, "array path parameter "+name)
			continue
		}
		if d, _ := pm["description"].(string); d != "" {
			converted["description"] = clip(d, 300)
			if !g.budget.charge(converted["description"]) {
				op.Unsupported = append(op.Unsupported, "the document expands into more than 256 KiB of schema text")
				continue
			}
		}
		properties[name] = converted
		if req {
			required = append(required, name)
		}
		op.Params = append(op.Params, Param{Name: name, In: in, Required: req, Array: array})
	}
	for _, segment := range templateNames(path) {
		found := false
		for _, p := range op.Params {
			found = found || (p.In == "path" && p.Name == segment)
		}
		if !found {
			op.Unsupported = append(op.Unsupported, "path template {"+clip(segment, 64)+"} has no parameter")
		}
	}
	if rb, ok := raw["requestBody"]; ok {
		body, ok := g.resolve(rb, 0)
		content, _ := body["content"].(map[string]any)
		media, hasJSON := content["application/json"].(map[string]any)
		switch {
		case !ok:
			op.Unsupported = append(op.Unsupported, "the request body could not be resolved")
		case !hasJSON:
			op.Unsupported = append(op.Unsupported, "only application/json request bodies are supported")
		default:
			if len(content) > 1 {
				op.Notes = append(op.Notes, "only the application/json body media type is used")
			}
			schema, _ := media["schema"].(map[string]any)
			converted, why := g.schema(schema, 0, &op.Notes)
			if why != "" {
				op.Unsupported = append(op.Unsupported, "request body: "+why)
			} else {
				properties["body"] = converted
				op.Body = true
				op.BodyRequire, _ = body["required"].(bool)
				if op.BodyRequire {
					required = append(required, "body")
				}
			}
		}
	}
	input := map[string]any{"type": "object", "properties": properties, "additionalProperties": false}
	if len(required) > 0 {
		input["required"] = required
	}
	op.InputSchema, _ = json.Marshal(input)
	if len(op.InputSchema) > maxToolSchemaBytes {
		op.Unsupported = append(op.Unsupported, "the input schema is larger than 64 KiB")
		op.InputSchema = json.RawMessage(`{"type":"object"}`)
	} else if len(op.Unsupported) == 0 {
		if _, err := mcpclient.CompileSchema(context.Background(), op.InputSchema); err != nil {
			op.Unsupported = append(op.Unsupported, "the input schema is outside the validated subset")
		}
	}
	if responses, ok := raw["responses"].(map[string]any); ok {
		for _, code := range []string{"200", "201", "202", "2XX", "default"} {
			r, ok := g.resolve(responses[code], 0)
			if !ok {
				continue
			}
			content, _ := r["content"].(map[string]any)
			if media, ok := content["application/json"].(map[string]any); ok {
				if schema, ok := media["schema"].(map[string]any); ok {
					var notes []string
					if converted, why := g.schema(schema, 0, &notes); why == "" {
						if out, _ := json.Marshal(converted); len(out) <= maxToolSchemaBytes {
							op.OutputSchema = out
						}
					}
				}
			}
			break
		}
	}
	sort.Strings(op.Notes)
	op.Notes = compact(op.Notes)
	return op
}

// resolve follows one local #/components reference chain, bounded.
func (g generator) resolve(v any, depth int) (map[string]any, bool) {
	m, ok := v.(map[string]any)
	if !ok || depth > 8 {
		return nil, false
	}
	ref, ok := m["$ref"].(string)
	if !ok {
		return m, true
	}
	parts := strings.Split(strings.TrimPrefix(ref, "#/components/"), "/")
	if !strings.HasPrefix(ref, "#/components/") || len(parts) != 2 {
		return nil, false
	}
	section, _ := g.components[parts[0]].(map[string]any)
	name, err := url.PathUnescape(strings.ReplaceAll(strings.ReplaceAll(parts[1], "~1", "/"), "~0", "~"))
	if err != nil {
		return nil, false
	}
	return g.resolve(section[name], depth+1)
}

// paramSchema accepts a primitive or an array of primitives.
func (g generator) paramSchema(schema map[string]any) (map[string]any, bool, string) {
	var notes []string
	converted, why := g.schema(schema, 0, &notes)
	if why != "" {
		return nil, false, why
	}
	switch converted["type"] {
	case "string", "integer", "number", "boolean":
		return converted, false, ""
	case "array":
		items, _ := converted["items"].(map[string]any)
		switch items["type"] {
		case "string", "integer", "number", "boolean":
			return converted, true, ""
		}
	}
	return nil, false, "only primitive values or arrays of primitives"
}

// schema converts an OpenAPI schema into the closed JSON Schema subset the
// gateway validates arguments with. Constructs that would change what is
// accepted are refused; pure annotations are dropped with a note.
func (g generator) schema(s map[string]any, depth int, notes *[]string) (map[string]any, string) {
	if depth > 6 {
		return nil, "schema nesting is deeper than 6"
	}
	if g.budget.left--; g.budget.left < 0 {
		return nil, "the document expands into more than 20000 schema nodes"
	}
	s, ok := g.resolve(s, 0)
	if !ok || s == nil {
		return nil, "a schema reference could not be resolved"
	}
	out := map[string]any{}
	nullable, _ := s["nullable"].(bool)
	for k, v := range s {
		switch k {
		case "type":
			switch t := v.(type) {
			case string:
				if nullable && t != "null" {
					out["type"] = []any{t, "null"}
				} else {
					out["type"] = t
				}
			case []any:
				out["type"] = t
			default:
				return nil, "invalid type"
			}
		case "description", "title":
			if text, ok := v.(string); ok {
				out[k] = clip(text, 300)
				if !g.budget.charge(out[k]) {
					return nil, "the document expands into more than 256 KiB of schema text"
				}
			}
		case "enum", "minimum", "maximum", "minLength", "maxLength", "minItems", "maxItems", "required", "default":
			// Charged before any walk of the value, so a spent budget costs
			// nothing more per reference.
			if !g.budget.charge(v) {
				return nil, "the document expands into more than 256 KiB of schema text"
			}
			if list, ok := v.([]any); ok && k == "enum" && len(list) > maxEnumItems {
				return nil, "an enum has more than 64 values"
			}
			if !numbersInRange(v) {
				return nil, "a number is outside the supported range"
			}
			out[k] = canonicalNumbers(v)
		case "properties":
			props, ok := v.(map[string]any)
			if !ok || len(props) > 64 {
				return nil, "too many properties"
			}
			converted := map[string]any{}
			for name, child := range props {
				cm, _ := child.(map[string]any)
				c, why := g.schema(cm, depth+1, notes)
				if why != "" {
					return nil, why
				}
				converted[name] = c
			}
			out["properties"] = converted
		case "items":
			im, _ := v.(map[string]any)
			c, why := g.schema(im, depth+1, notes)
			if why != "" {
				return nil, why
			}
			out["items"] = c
		case "additionalProperties":
			switch a := v.(type) {
			case bool:
				out[k] = a
			case map[string]any:
				c, why := g.schema(a, depth+1, notes)
				if why != "" {
					return nil, why
				}
				out[k] = c
			}
		case "nullable":
		case "format", "example", "examples", "readOnly", "writeOnly", "deprecated", "xml", "externalDocs", "$comment":
			*notes = append(*notes, "schema keyword "+k+" is not enforced")
		case "oneOf", "anyOf", "allOf", "not", "pattern", "discriminator", "const", "exclusiveMinimum", "exclusiveMaximum", "multipleOf", "uniqueItems", "patternProperties", "dependentRequired", "if", "then", "else", "prefixItems", "minProperties", "maxProperties":
			return nil, "schema keyword " + k + " is outside the validated subset"
		default:
			if strings.HasPrefix(k, "x-") {
				continue
			}
			return nil, "schema keyword " + clip(k, 32) + " is not supported"
		}
	}
	if _, ok := out["type"]; !ok {
		if _, props := out["properties"]; props {
			out["type"] = "object"
		} else {
			return nil, "a schema without a type"
		}
	}
	return out, ""
}

func templateNames(path string) []string {
	var out []string
	for {
		i := strings.Index(path, "{")
		if i < 0 {
			return out
		}
		j := strings.Index(path[i:], "}")
		if j < 0 {
			return append(out, path[i+1:])
		}
		out = append(out, path[i+1:i+j])
		path = path[i+j+1:]
	}
}

var nonName = lazyregexp.New(`[^A-Za-z0-9]+`)

// derivedName is stable for the same method and path template.
func derivedName(method, path string) string {
	name := strings.Trim(nonName.ReplaceAllString(strings.ToLower(method)+"_"+path, "_"), "_")
	if len(name) > 128 {
		sum := sha256.Sum256([]byte(method + " " + path))
		name = name[:119] + "_" + hex.EncodeToString(sum[:])[:8]
	}
	return name
}

func forbiddenHeader(name string) bool {
	switch strings.ToLower(name) {
	case "host", "cookie", "accept", "accept-encoding", "user-agent", "connection", "content-length", "content-type", "transfer-encoding", "te", "upgrade", "proxy-authorization", "x-request-id", "traceparent", "tracestate", "forwarded", "x-forwarded-for", "x-forwarded-host", "x-forwarded-proto":
		return true
	}
	return false
}

func asList(v any) []any { l, _ := v.([]any); return l }

func clip(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}

func compact(s []string) []string {
	out := s[:0]
	for i, v := range s {
		if i == 0 || v != s[i-1] {
			out = append(out, v)
		}
	}
	return out
}
