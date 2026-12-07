package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"math"
	"math/big"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	jsonschema "github.com/santhosh-tekuri/jsonschema/v6"
	"go.yaml.in/yaml/v3"
)

const PromptJSONSchemaProfile = "json_schema_v1"
const promptSchemaURI = "https://json-schema.org/draft/2020-12/schema"

// PromptInputSchema preserves JSON numbers before validation. Its YAML form is
// an ordinary mapping, not an executable template or a JSON-encoded string.
type PromptInputSchema map[string]any

var errPromptSchema = errors.New("input_schema violates the bounded json_schema_v1 profile")
var errPromptJSON = errors.New("invalid bounded prompt JSON")
var ErrPromptVariableShape = errors.New("variables must be an object of strings for flat_strings_v1")

func (s PromptInputSchema) MarshalJSON() ([]byte, error) {
	if !promptJSONStringsValid(map[string]any(s)) {
		return nil, errPromptSchema
	}
	raw, err := json.Marshal(map[string]any(s))
	if err != nil {
		return nil, errPromptSchema
	}
	v, err := decodePromptJSON(raw)
	if err != nil || normalizePromptNumbers(v) != nil {
		return nil, errPromptSchema
	}
	return json.Marshal(v)
}
func promptJSONStringsValid(v any) bool {
	nodes := 0
	var walk func(any, int) bool
	walk = func(v any, depth int) bool {
		nodes++
		if depth > 24 || nodes > 16384 {
			return false
		}
		switch x := v.(type) {
		case PromptInputSchema:
			return walk(map[string]any(x), depth+1)
		case map[string]any:
			for k, v := range x {
				if !utf8.ValidString(k) || len(k) > 64<<10 || !walk(v, depth+1) {
					return false
				}
			}
		case []any:
			for _, v := range x {
				if !walk(v, depth+1) {
					return false
				}
			}
		case string:
			return utf8.ValidString(x) && len(x) <= 64<<10
		case nil, bool, json.Number, float64, float32, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64:
			return true
		default:
			return false
		}
		return true
	}
	return walk(v, 0)
}

func (s *PromptInputSchema) UnmarshalJSON(raw []byte) error {
	if len(raw) > 64<<10 || !promptJSONUnicodeValid(raw) {
		return errPromptSchema
	}
	v, err := decodePromptJSON(raw)
	if err != nil {
		return errPromptSchema
	}
	m, ok := v.(map[string]any)
	if !ok {
		return errPromptSchema
	}
	*s = m
	return nil
}
func (s *PromptInputSchema) UnmarshalYAML(node *yaml.Node) error {
	count := 0
	v, err := promptYAMLJSON(node, 0, &count)
	if err != nil {
		return errPromptSchema
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return errPromptSchema
	}
	return s.UnmarshalJSON(raw)
}
func promptYAMLJSON(n *yaml.Node, depth int, count *int) (any, error) {
	*count++
	if depth > 24 || *count > 16384 {
		return nil, errPromptSchema
	}
	switch n.Kind {
	case yaml.MappingNode:
		m := map[string]any{}
		for i := 0; i < len(n.Content); i += 2 {
			k := n.Content[i]
			if k.Kind != yaml.ScalarNode || k.Tag != "!!str" {
				return nil, errPromptSchema
			}
			if _, ok := m[k.Value]; ok {
				return nil, errPromptSchema
			}
			v, e := promptYAMLJSON(n.Content[i+1], depth+1, count)
			if e != nil {
				return nil, e
			}
			m[k.Value] = v
		}
		return m, nil
	case yaml.SequenceNode:
		a := make([]any, 0, len(n.Content))
		for _, c := range n.Content {
			v, e := promptYAMLJSON(c, depth+1, count)
			if e != nil {
				return nil, e
			}
			a = append(a, v)
		}
		return a, nil
	case yaml.ScalarNode:
		switch n.Tag {
		case "!!str":
			if !utf8.ValidString(n.Value) {
				return nil, errPromptSchema
			}
			return n.Value, nil
		case "!!null":
			return nil, nil
		case "!!bool":
			if n.Value == "true" {
				return true, nil
			}
			if n.Value == "false" {
				return false, nil
			}
			return nil, errPromptSchema
		case "!!int", "!!float":
			v, e := decodePromptJSON([]byte(n.Value))
			if e != nil {
				return nil, errPromptSchema
			}
			if _, ok := v.(json.Number); !ok {
				return nil, errPromptSchema
			}
			return v, nil
		}
	}
	return nil, errPromptSchema
}

// Token decoding rejects duplicate names at every depth, without first losing
// numeric lexemes through float64 or map unmarshalling. The parser has its own
// generous structural bounds; schema and value budgets are enforced separately.
func decodePromptJSON(raw []byte) (any, error) {
	if len(raw) > MaxPromptJSONBytes || !utf8.Valid(raw) {
		return nil, errPromptJSON
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	nodes := 0
	var read func(int) (any, error)
	read = func(depth int) (any, error) {
		nodes++
		if depth > 24 || nodes > 16384 {
			return nil, errPromptJSON
		}
		t, e := d.Token()
		if e != nil {
			return nil, errPromptJSON
		}
		switch x := t.(type) {
		case json.Delim:
			switch x {
			case '{':
				m := map[string]any{}
				for d.More() {
					k, e := d.Token()
					if e != nil {
						return nil, errPromptJSON
					}
					name, ok := k.(string)
					if !ok {
						return nil, errPromptJSON
					}
					if _, exists := m[name]; exists {
						return nil, errPromptJSON
					}
					v, e := read(depth + 1)
					if e != nil {
						return nil, e
					}
					m[name] = v
				}
				end, e := d.Token()
				if e != nil || end != json.Delim('}') {
					return nil, errPromptJSON
				}
				return m, nil
			case '[':
				a := []any{}
				for d.More() {
					v, e := read(depth + 1)
					if e != nil {
						return nil, e
					}
					a = append(a, v)
				}
				end, e := d.Token()
				if e != nil || end != json.Delim(']') {
					return nil, errPromptJSON
				}
				return a, nil
			}
			return nil, errPromptJSON
		case string:
			if !utf8.ValidString(x) {
				return nil, errPromptJSON
			}
		}
		return t, nil
	}
	v, e := read(0)
	if e != nil {
		return nil, e
	}
	if _, e = d.Token(); !errors.Is(e, io.EOF) {
		return nil, errPromptJSON
	}
	return v, nil
}

func canonicalPromptNumber(n json.Number) (json.Number, error) {
	text := string(n)
	if len(text) > 64 {
		return "", errPromptJSON
	}
	if i := strings.IndexAny(text, "eE"); i >= 0 {
		exponent, e := strconv.Atoi(text[i+1:])
		if e != nil || exponent < -308 || exponent > 308 {
			return "", errPromptJSON
		}
	}
	f, e := strconv.ParseFloat(text, 64)
	if e != nil || math.IsInf(f, 0) || math.IsNaN(f) || math.Abs(f) > 9007199254740991 {
		return "", errPromptJSON
	}
	canonical, e := json.Marshal(f)
	if e != nil {
		return "", errPromptJSON
	}
	original, ok := new(big.Rat).SetString(text)
	if !ok {
		return "", errPromptJSON
	}
	rounded, ok := new(big.Rat).SetString(string(canonical))
	if !ok || original.Cmp(rounded) != 0 {
		return "", errPromptJSON
	}
	if f == 0 {
		return json.Number("0"), nil
	}
	return json.Number(canonical), nil
}
func normalizePromptNumbers(v any) error {
	switch x := v.(type) {
	case map[string]any:
		for k, v := range x {
			if n, ok := v.(json.Number); ok {
				c, e := canonicalPromptNumber(n)
				if e != nil {
					return e
				}
				x[k] = c
			} else if e := normalizePromptNumbers(v); e != nil {
				return e
			}
		}
	case []any:
		for i, v := range x {
			if n, ok := v.(json.Number); ok {
				c, e := canonicalPromptNumber(n)
				if e != nil {
					return e
				}
				x[i] = c
			} else if e := normalizePromptNumbers(v); e != nil {
				return e
			}
		}
	}
	return nil
}

type promptDenyLoader struct{}

func (promptDenyLoader) Load(string) (any, error) { return nil, errPromptSchema }
func compilePromptSchema(s PromptInputSchema) (*jsonschema.Schema, error) {
	raw, e := json.Marshal(s)
	if e != nil || len(raw) > 64<<10 {
		return nil, errPromptSchema
	}
	// Reparse also bounds direct Go callers and normalizes their numeric input.
	var canonical PromptInputSchema
	if e = canonical.UnmarshalJSON(raw); e != nil {
		return nil, errPromptSchema
	}
	nodes, properties := 0, 0
	if e = checkPromptSchema(map[string]any(canonical), 0, &nodes, &properties, true); e != nil {
		return nil, errPromptSchema
	}
	c := jsonschema.NewCompiler()
	c.DefaultDraft(jsonschema.Draft2020)
	c.UseLoader(promptDenyLoader{})
	const resource = "https://gateway.invalid/prompt-schema"
	if c.AddResource(resource, map[string]any(canonical)) != nil {
		return nil, errPromptSchema
	}
	compiled, e := c.Compile(resource)
	if e != nil {
		return nil, errPromptSchema
	}
	return compiled, nil
}
func schemaInteger(v any) (int, bool) {
	n, ok := v.(json.Number)
	if !ok {
		return 0, false
	}
	f, e := strconv.ParseFloat(string(n), 64)
	if e != nil || f != math.Trunc(f) || f < 0 || f > 8192 {
		return 0, false
	}
	return int(f), true
}
func checkPromptSchema(m map[string]any, depth int, nodes, properties *int, root bool) error {
	*nodes++
	if depth > 5 || *nodes > 512 {
		return errPromptSchema
	}
	t, ok := m["type"].(string)
	if !ok {
		a, yes := m["type"].([]any)
		if !yes || len(a) != 2 {
			return errPromptSchema
		}
		for _, v := range a {
			s, yes := v.(string)
			if !yes {
				return errPromptSchema
			}
			if s != "null" {
				if t != "" {
					return errPromptSchema
				}
				t = s
			}
		}
		if t == "" || a[0] == a[1] || a[0] != "null" && a[1] != "null" {
			return errPromptSchema
		}
	}
	if root && m["type"] != "object" {
		return errPromptSchema
	}
	allowed := map[string]bool{"type": true, "enum": true}
	switch t {
	case "object":
		allowed["properties"] = true
		allowed["required"] = true
		allowed["additionalProperties"] = true
	case "array":
		allowed["items"] = true
		allowed["minItems"] = true
		allowed["maxItems"] = true
	case "string":
		allowed["minLength"] = true
		allowed["maxLength"] = true
	case "integer", "number":
		allowed["minimum"] = true
		allowed["maximum"] = true
	case "boolean", "null":
	default:
		return errPromptSchema
	}
	if root {
		allowed["$schema"] = true
	}
	for k, v := range m {
		if !allowed[k] {
			return errPromptSchema
		}
		if k == "$schema" && v != promptSchemaURI {
			return errPromptSchema
		}
	}
	if t == "object" {
		if m["additionalProperties"] != false {
			return errPromptSchema
		}
		p, ok := m["properties"].(map[string]any)
		if !ok {
			return errPromptSchema
		}
		*properties += len(p)
		if *properties > 128 || root && len(p) > 64 {
			return errPromptSchema
		}
		for k, v := range p {
			if !validPromptText(k, false) || utf8.RuneCountInString(k) > 8192 || root && !promptVariableName.MatchString(k) {
				return errPromptSchema
			}
			child, ok := v.(map[string]any)
			if !ok || checkPromptSchema(child, depth+1, nodes, properties, false) != nil {
				return errPromptSchema
			}
		}
		if r, present := m["required"]; present {
			a, ok := r.([]any)
			if !ok || len(a) > len(p) {
				return errPromptSchema
			}
			seen := map[string]bool{}
			for _, v := range a {
				k, ok := v.(string)
				if !ok || seen[k] {
					return errPromptSchema
				}
				if _, ok := p[k]; !ok {
					return errPromptSchema
				}
				seen[k] = true
			}
		}
	}
	if t == "array" {
		child, ok := m["items"].(map[string]any)
		if !ok || checkPromptSchema(child, depth+1, nodes, properties, false) != nil {
			return errPromptSchema
		}
	}
	for _, pair := range [][3]string{{"minItems", "maxItems", "64"}, {"minLength", "maxLength", "8192"}} {
		if t == "array" && pair[0] != "minItems" || t == "string" && pair[0] != "minLength" || t != "array" && t != "string" {
			continue
		}
		ceiling, _ := strconv.Atoi(pair[2])
		lo, hi := 0, ceiling
		if v, p := m[pair[0]]; p {
			var ok bool
			lo, ok = schemaInteger(v)
			if !ok {
				return errPromptSchema
			}
		}
		if v, p := m[pair[1]]; p {
			var ok bool
			hi, ok = schemaInteger(v)
			if !ok {
				return errPromptSchema
			}
		}
		if lo > hi || hi > ceiling {
			return errPromptSchema
		}
	}
	if values, present := m["enum"]; present {
		a, ok := values.([]any)
		if !ok || len(a) < 1 || len(a) > 100 {
			return errPromptSchema
		}
		for _, v := range a {
			count := 0
			if boundedPromptValue(v, 0, &count) != nil {
				return errPromptSchema
			}
		}
	}
	return nil
}
func boundedPromptValue(v any, depth int, nodes *int) error {
	*nodes++
	if depth > 5 || *nodes > 4096 {
		return errPromptJSON
	}
	switch x := v.(type) {
	case map[string]any:
		for k, v := range x {
			if !validPromptText(k, false) || utf8.RuneCountInString(k) > 8192 {
				return errPromptJSON
			}
			if e := boundedPromptValue(v, depth+1, nodes); e != nil {
				return e
			}
		}
	case []any:
		if len(x) > 64 {
			return errPromptJSON
		}
		for _, v := range x {
			if e := boundedPromptValue(v, depth+1, nodes); e != nil {
				return e
			}
		}
	case string:
		if !validPromptText(x, true) || utf8.RuneCountInString(x) > 8192 {
			return errPromptJSON
		}
	case json.Number:
		if _, e := canonicalPromptNumber(x); e != nil {
			return e
		}
	case nil, bool:
	default:
		return errPromptJSON
	}
	return nil
}

// ValidatePromptVariablesJSON validates the envelope shape without selecting a
// draft or interpreting numbers; the immutable publication chooses its profile.
func ValidatePromptVariablesJSON(raw []byte) error {
	v, e := decodePromptJSON(raw)
	if e != nil {
		return errPromptJSON
	}
	if _, ok := v.(map[string]any); !ok {
		return errPromptJSON
	}
	return nil
}
func RenderPromptJSON(p PromptDefinition, raw json.RawMessage) ([]PromptMessage, error) {
	v, e := decodePromptJSON(raw)
	if e != nil {
		return nil, ErrPromptVariableShape
	}
	values, ok := v.(map[string]any)
	if !ok {
		return nil, ErrPromptVariableShape
	}
	if p.SchemaProfile == PromptSchemaProfile {
		flat := map[string]string{}
		for k, v := range values {
			s, ok := v.(string)
			if !ok {
				return nil, ErrPromptVariableShape
			}
			flat[k] = s
		}
		return renderFlatPrompt(p, flat)
	}
	if p.SchemaProfile != PromptJSONSchemaProfile {
		return nil, errPromptSchema
	}
	if e = ValidatePrompt(p); e != nil {
		return nil, e
	}
	if p.Disabled {
		return nil, errors.New("prompt is disabled")
	}
	if !promptJSONUnicodeValid(raw) {
		return nil, errPromptJSON
	}
	nodes := 0
	if boundedPromptValue(values, 0, &nodes) != nil || normalizePromptNumbers(values) != nil {
		return nil, errPromptJSON
	}
	schema, e := compilePromptSchema(p.InputSchema)
	if e != nil {
		return nil, errPromptSchema
	}
	if schema.Validate(values) != nil {
		return nil, errors.New("variables violate input_schema")
	}
	rendered := map[string]string{}
	for k, v := range values {
		if text, ok := v.(string); ok {
			rendered[k] = text
		} else {
			b, e := json.Marshal(v)
			if e != nil {
				return nil, errPromptJSON
			}
			rendered[k] = string(b)
		}
	}
	return renderPromptMessages(p.Messages, rendered)
}

// encoding/json accepts unpaired UTF-16 escapes by replacing them. The typed
// profile rejects those source bytes rather than changing a submitted value.
func promptJSONUnicodeValid(raw []byte) bool {
	for i := 0; i < len(raw); i++ {
		if raw[i] != '\\' {
			continue
		}
		i++
		if i >= len(raw) {
			return false
		}
		if raw[i] != 'u' {
			continue
		}
		if i+4 >= len(raw) {
			return false
		}
		n, e := strconv.ParseUint(string(raw[i+1:i+5]), 16, 16)
		if e != nil {
			return false
		}
		i += 4
		if n >= 0xdc00 && n <= 0xdfff {
			return false
		}
		if n >= 0xd800 && n <= 0xdbff {
			if i+6 >= len(raw) || raw[i+1] != '\\' || raw[i+2] != 'u' {
				return false
			}
			lo, e := strconv.ParseUint(string(raw[i+3:i+7]), 16, 16)
			if e != nil || lo < 0xdc00 || lo > 0xdfff {
				return false
			}
			i += 6
		}
	}
	return true
}

// YAML export retains numeric types, so a declared schema can be reloaded
// without turning JSON numbers into quoted strings.
func (s PromptInputSchema) MarshalYAML() (any, error) {
	raw, err := s.MarshalJSON()
	if err != nil {
		return nil, err
	}
	v, err := decodePromptJSON(raw)
	if err != nil {
		return nil, err
	}
	return promptSchemaYAMLNode(v), nil
}
func promptSchemaYAMLNode(v any) *yaml.Node {
	switch x := v.(type) {
	case map[string]any:
		n := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			n.Content = append(n.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: k}, promptSchemaYAMLNode(x[k]))
		}
		return n
	case []any:
		n := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
		for _, v := range x {
			n.Content = append(n.Content, promptSchemaYAMLNode(v))
		}
		return n
	case json.Number:
		tag := "!!int"
		if strings.ContainsAny(string(x), ".eE") {
			tag = "!!float"
		}
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: tag, Value: string(x)}
	case string:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: x}
	case bool:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: strconv.FormatBool(x)}
	default:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!null", Value: "null"}
	}
}

// YAML null bypasses a map field's UnmarshalYAML hook. Inspect effective key
// presence separately, retaining the original KnownFields decoder and its
// merge/alias precedence instead of introducing a permissive prompt decoder.
func validatePromptYAMLSchemaPresence(doc *yaml.Node, prompts []PromptDefinition) error {
	var root map[string]promptYAMLField
	if err := doc.Decode(&root); err != nil {
		return errPromptSchema
	}
	sequence := root["prompts"].node
	if sequence == nil {
		return nil
	}
	var entries []promptYAMLField
	if err := sequence.Decode(&entries); err != nil {
		return errPromptSchema
	}
	for i, entry := range entries {
		if i >= len(prompts) || entry.node == nil {
			continue
		}
		var fields map[string]promptYAMLField
		if err := entry.node.Decode(&fields); err != nil {
			return errPromptSchema
		}
		if _, present := fields["input_schema"]; present && prompts[i].SchemaProfile != PromptJSONSchemaProfile {
			return errors.New("input_schema requires json_schema_v1")
		}
	}
	return nil
}

type promptYAMLField struct{ node *yaml.Node }

func (f *promptYAMLField) UnmarshalYAML(n *yaml.Node) error { f.node = n; return nil }
