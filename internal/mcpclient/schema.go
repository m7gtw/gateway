// Package mcpclient implements a deliberately bounded legacy MCP client profile.
package mcpclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"strconv"
	"strings"
	"unicode/utf8"
)

var ErrSchema = errors.New("unsupported or invalid MCP input schema")
var ErrArguments = errors.New("arguments do not match the supported MCP input schema")

type Schema struct{ root map[string]any }
type budget struct {
	ctx         context.Context
	remaining   int
	annotations bool
}

func (b *budget) take(depth int) error {
	b.remaining--
	if depth > 16 || b.remaining < 0 {
		return ErrSchema
	}
	return b.ctx.Err()
}
func decodeJSON(raw []byte) (any, error) {
	if !utf8.Valid(raw) {
		return nil, ErrSchema
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	nodes := 4096
	v, e := strictValue(d, 0, &nodes)
	if e != nil {
		return nil, e
	}
	var extra any
	if d.Decode(&extra) != io.EOF {
		return nil, ErrSchema
	}
	return v, nil
}
func strictValue(d *json.Decoder, depth int, nodes *int) (any, error) {
	*nodes--
	if depth > 20 || *nodes < 0 {
		return nil, ErrSchema
	}
	t, e := d.Token()
	if e != nil {
		return nil, ErrSchema
	}
	switch x := t.(type) {
	case json.Delim:
		switch x {
		case '{':
			obj := map[string]any{}
			for d.More() {
				key, e := d.Token()
				if e != nil {
					return nil, ErrSchema
				}
				name, ok := key.(string)
				if !ok {
					return nil, ErrSchema
				}
				if _, exists := obj[name]; exists {
					return nil, ErrSchema
				}
				v, e := strictValue(d, depth+1, nodes)
				if e != nil {
					return nil, e
				}
				obj[name] = v
			}
			end, e := d.Token()
			if e != nil || end != json.Delim('}') {
				return nil, ErrSchema
			}
			return obj, nil
		case '[':
			a := []any{}
			for d.More() {
				v, e := strictValue(d, depth+1, nodes)
				if e != nil {
					return nil, e
				}
				a = append(a, v)
			}
			end, e := d.Token()
			if e != nil || end != json.Delim(']') {
				return nil, ErrSchema
			}
			return a, nil
		default:
			return nil, ErrSchema
		}
	default:
		return t, nil
	}
}

// CompileSchema accepts a closed, documented subset; no references, regex, I/O or combinators.
func CompileSchema(ctx context.Context, raw json.RawMessage) (*Schema, error) {
	return compileSchema(ctx, raw, false)
}

// compileSchema with annotations also accepts the 2026-07-28 x-mcp-header
// keyword; headerParams checks where it is placed.
func compileSchema(ctx context.Context, raw json.RawMessage, annotations bool) (*Schema, error) {
	if len(raw) > 64<<10 {
		return nil, ErrSchema
	}
	v, e := decodeJSON(raw)
	if e != nil {
		return nil, e
	}
	root, ok := v.(map[string]any)
	if !ok {
		return nil, ErrSchema
	}
	if root["type"] != "object" {
		// A root-level oneOf, anyOf or allOf of object schemas may
		// stand in for the root type; arguments are always an object.
		if _, typed := root["type"]; typed || rootUnionKey(root) == "" {
			return nil, ErrSchema
		}
	}
	b := budget{ctx: ctx, remaining: 256, annotations: annotations}
	if e = checkSchema(root, &b, 0); e != nil {
		return nil, e
	}
	return &Schema{root}, nil
}
func checkSchema(s map[string]any, b *budget, depth int) error {
	if e := b.take(depth); e != nil {
		return e
	}
	if len(s) > 24 {
		return ErrSchema
	}
	for k, v := range s {
		switch k {
		case "$schema":
			if v != "https://json-schema.org/draft/2020-12/schema" {
				return ErrSchema
			}
		case "title", "description":
			if _, ok := v.(string); !ok {
				return ErrSchema
			}
		case "default": // Annotation only; never inject a default into arguments.
		case "x-mcp-header":
			if _, ok := v.(string); !ok || !b.annotations {
				return ErrSchema
			}
		case "type":
			switch t := v.(type) {
			case string:
				if !schemaType(t) {
					return ErrSchema
				}
			case []any:
				if len(t) != 2 {
					return ErrSchema
				}
				a, ok := t[0].(string)
				z, zok := t[1].(string)
				if !ok || !zok || a == z || !schemaType(a) || !schemaType(z) || a != "null" && z != "null" {
					return ErrSchema
				}
			default:
				return ErrSchema
			}
		case "properties":
			p, ok := v.(map[string]any)
			if !ok || len(p) > 64 {
				return ErrSchema
			}
			for name, child := range p {
				if len(name) > 256 {
					return ErrSchema
				}
				s2, ok := child.(map[string]any)
				if !ok {
					return ErrSchema
				}
				if e := checkSchema(s2, b, depth+1); e != nil {
					return e
				}
			}
		case "required":
			a, ok := v.([]any)
			if !ok || len(a) > 64 {
				return ErrSchema
			}
			seen := map[string]bool{}
			for _, n := range a {
				s, ok := n.(string)
				if !ok || len(s) > 256 || seen[s] {
					return ErrSchema
				}
				seen[s] = true
			}
		case "additionalProperties":
			if _, ok := v.(bool); !ok {
				sub, ok := v.(map[string]any)
				if !ok {
					return ErrSchema
				}
				if e := checkSchema(sub, b, depth+1); e != nil {
					return e
				}
			}
		case "items":
			sub, ok := v.(map[string]any)
			if !ok {
				return ErrSchema
			}
			if e := checkSchema(sub, b, depth+1); e != nil {
				return e
			}
		case "minItems", "maxItems", "minLength", "maxLength":
			n, ok := v.(json.Number)
			if !ok {
				return ErrSchema
			}
			r, e := boundedNumber(n)
			if e != nil || !r.IsInt() || r.Sign() < 0 || r.Cmp(big.NewRat(65536, 1)) > 0 {
				return ErrSchema
			}
		case "minimum", "maximum":
			n, ok := v.(json.Number)
			if !ok {
				return ErrSchema
			}
			if _, e := boundedNumber(n); e != nil {
				return ErrSchema
			}
		case "oneOf", "anyOf", "allOf":
			// Only at the root, only one of them, and only over object
			// schemas of this same profile.
			if depth != 0 || rootUnionKey(s) != k {
				return ErrSchema
			}
			branches, ok := v.([]any)
			if !ok || len(branches) == 0 || len(branches) > 16 {
				return ErrSchema
			}
			for _, branch := range branches {
				sub, ok := branch.(map[string]any)
				if !ok || sub["type"] != "object" {
					return ErrSchema
				}
				if e := checkSchema(sub, b, depth+1); e != nil {
					return e
				}
			}
		case "enum":
			a, ok := v.([]any)
			if !ok || len(a) == 0 || len(a) > 64 {
				return ErrSchema
			}
			for _, x := range a {
				switch n := x.(type) {
				case nil, string, bool:
				case json.Number:
					if _, e := boundedNumber(n); e != nil {
						return e
					}
				default:
					return ErrSchema
				}
			}
		default:
			return ErrSchema
		}
	}
	return nil
}

// rootUnionKey names the single combinator of a schema object, or "" when
// it has none or more than one.
func rootUnionKey(s map[string]any) string {
	found := ""
	for _, k := range []string{"oneOf", "anyOf", "allOf"} {
		if _, ok := s[k]; ok {
			if found != "" {
				return ""
			}
			found = k
		}
	}
	return found
}

// validateUnion checks a root combinator: allOf needs every branch, anyOf
// at least one and oneOf exactly one. Only a mismatch counts as a failed
// branch; a resource limit fails the whole validation.
func validateUnion(s map[string]any, v any, b *budget, depth int) error {
	key := rootUnionKey(s)
	if key == "" {
		return nil
	}
	matched := 0
	branches, _ := s[key].([]any)
	for _, branch := range branches {
		e := validateValue(branch.(map[string]any), v, b, depth+1)
		switch {
		case e == nil:
			matched++
		case !errors.Is(e, ErrArguments):
			return e
		}
	}
	switch {
	case key == "allOf" && matched == len(branches), key == "anyOf" && matched > 0, key == "oneOf" && matched == 1:
		return nil
	}
	return ErrArguments
}

func schemaType(t string) bool {
	switch t {
	case "object", "array", "string", "number", "integer", "boolean", "null":
		return true
	}
	return false
}
func boundedNumber(n json.Number) (*big.Rat, error) {
	s := string(n)
	if len(s) > 128 {
		return nil, ErrSchema
	}
	if i := strings.IndexAny(s, "eE"); i >= 0 {
		ex, e := strconv.Atoi(s[i+1:])
		if e != nil || ex < -308 || ex > 308 {
			return nil, ErrSchema
		}
	}
	r, ok := new(big.Rat).SetString(s)
	if !ok {
		return nil, ErrSchema
	}
	return r, nil
}
func (s *Schema) Validate(ctx context.Context, raw json.RawMessage) error {
	if len(raw) > 64<<10 {
		return ErrArguments
	}
	v, e := decodeJSON(raw)
	if e != nil {
		return ErrArguments
	}
	b := budget{ctx: ctx, remaining: 2048}
	if e = validateValue(s.root, v, &b, 0); e != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return ErrArguments
	}
	return nil
}
func validType(t string, v any) bool {
	switch t {
	case "null":
		return v == nil
	case "object":
		_, ok := v.(map[string]any)
		return ok
	case "array":
		_, ok := v.([]any)
		return ok
	case "string":
		_, ok := v.(string)
		return ok
	case "boolean":
		_, ok := v.(bool)
		return ok
	case "number", "integer":
		n, ok := v.(json.Number)
		if !ok {
			return false
		}
		r, e := boundedNumber(n)
		return e == nil && (t == "number" || r.IsInt())
	}
	return false
}
func validateValue(s map[string]any, v any, b *budget, depth int) error {
	if e := b.take(depth); e != nil {
		return e
	}
	if t, ok := s["type"]; ok {
		good := false
		switch x := t.(type) {
		case string:
			good = validType(x, v)
		case []any:
			for _, a := range x {
				good = good || validType(a.(string), v)
			}
		}
		if !good {
			return ErrArguments
		}
	}
	if depth == 0 {
		if e := validateUnion(s, v, b, depth); e != nil {
			return e
		}
	}
	if choices, ok := s["enum"].([]any); ok {
		found := false
		for _, x := range choices {
			if e := b.take(depth); e != nil {
				return e
			}
			if scalarEqual(x, v) {
				found = true
			}
		}
		if !found {
			return ErrArguments
		}
	}
	switch x := v.(type) {
	case map[string]any:
		if len(x) > 64 {
			return ErrArguments
		}
		properties, _ := s["properties"].(map[string]any)
		required, _ := s["required"].([]any)
		for _, r := range required {
			if _, ok := x[r.(string)]; !ok {
				return ErrArguments
			}
		}
		for name, item := range x {
			if len(name) > 256 {
				return ErrArguments
			}
			sub, _ := properties[name].(map[string]any)
			if sub == nil {
				switch a := s["additionalProperties"].(type) {
				case bool:
					if !a {
						return ErrArguments
					}
				case map[string]any:
					sub = a
				}
			}
			if sub == nil {
				sub = map[string]any{}
			}
			if e := validateValue(sub, item, b, depth+1); e != nil {
				return e
			}
		}
	case []any:
		if len(x) > 2048 || !within(s, "minItems", "maxItems", len(x)) {
			return ErrArguments
		}
		sub, _ := s["items"].(map[string]any)
		for _, item := range x {
			if e := validateValue(sub, item, b, depth+1); e != nil {
				return e
			}
		}
	case string:
		if !within(s, "minLength", "maxLength", utf8.RuneCountInString(x)) {
			return ErrArguments
		}
	case json.Number:
		r, e := boundedNumber(x)
		if e != nil {
			return e
		}
		for _, bound := range []string{"minimum", "maximum"} {
			if n, ok := s[bound].(json.Number); ok {
				limit, _ := boundedNumber(n)
				if bound == "minimum" && r.Cmp(limit) < 0 || bound == "maximum" && r.Cmp(limit) > 0 {
					return ErrArguments
				}
			}
		}
	}
	return nil
}
func within(s map[string]any, min, max string, n int) bool {
	for _, key := range []string{min, max} {
		if raw, ok := s[key].(json.Number); ok {
			r, _ := boundedNumber(raw)
			cmp := big.NewRat(int64(n), 1).Cmp(r)
			if key == min && cmp < 0 || key == max && cmp > 0 {
				return false
			}
		}
	}
	return true
}
func scalarEqual(a, b any) bool {
	switch x := a.(type) {
	case nil:
		return b == nil
	case string:
		y, ok := b.(string)
		return ok && x == y
	case bool:
		y, ok := b.(bool)
		return ok && x == y
	case json.Number:
		y, ok := b.(json.Number)
		if !ok {
			return false
		}
		p, e := boundedNumber(x)
		q, f := boundedNumber(y)
		return e == nil && f == nil && p.Cmp(q) == 0
	}
	return false
}
