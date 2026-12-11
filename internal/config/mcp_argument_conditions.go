package config

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// MCPArgumentCondition narrows a tool grant by the value of one named
// argument of the call (mcp_argument_conditions): the argument must be one
// of a bounded list of exact strings, or a number no greater than a
// ceiling. There is no expression, pattern or path: the name is a top-level
// member of the call's arguments and the comparison is fixed by which field
// is set. A condition only narrows a grant; it never grants a tool.
type MCPArgumentCondition struct {
	// Name is the top-level argument the condition reads.
	Name string `yaml:"name" json:"name"`
	// AllowedValues are the exact strings the argument may be (1 to 32,
	// each up to 256 bytes, compared byte for byte).
	AllowedValues []string `yaml:"allowed_values,omitempty" json:"allowed_values,omitempty"`
	// Max is the highest number the argument may be.
	Max *float64 `yaml:"max,omitempty" json:"max,omitempty"`
}

const (
	MaxMCPArgumentConditions = 8
	MaxMCPArgumentValues     = 32
	MaxMCPArgumentValueBytes = 256
	MaxMCPArgumentNameBytes  = 128
)

func validMCPArgumentText(s string, limit int) bool {
	return s != "" && len(s) <= limit && utf8.ValidString(s) && !strings.ContainsFunc(s, unicode.IsControl)
}

// ValidateMCPArgumentConditions checks the conditions of one tool grant.
func ValidateMCPArgumentConditions(conditions []MCPArgumentCondition) error {
	if len(conditions) > MaxMCPArgumentConditions {
		return fmt.Errorf("a tool grant takes at most %d argument conditions", MaxMCPArgumentConditions)
	}
	names := map[string]bool{}
	for _, c := range conditions {
		if !validMCPArgumentText(c.Name, MaxMCPArgumentNameBytes) || names[c.Name] {
			return fmt.Errorf("an argument condition needs a unique argument name of 1 to %d bytes without control characters", MaxMCPArgumentNameBytes)
		}
		names[c.Name] = true
		switch {
		case len(c.AllowedValues) > 0 && c.Max != nil, len(c.AllowedValues) == 0 && c.Max == nil:
			return fmt.Errorf("argument condition %q takes allowed_values or max, exactly one", c.Name)
		case c.Max != nil:
			if math.IsNaN(*c.Max) || math.IsInf(*c.Max, 0) {
				return fmt.Errorf("argument condition %q: max must be a finite number", c.Name)
			}
		default:
			if len(c.AllowedValues) > MaxMCPArgumentValues {
				return fmt.Errorf("argument condition %q takes at most %d allowed_values", c.Name, MaxMCPArgumentValues)
			}
			seen := map[string]bool{}
			for _, v := range c.AllowedValues {
				if !validMCPArgumentText(v, MaxMCPArgumentValueBytes) || seen[v] {
					return fmt.Errorf("argument condition %q: allowed_values are unique strings of 1 to %d bytes without control characters", c.Name, MaxMCPArgumentValueBytes)
				}
				seen[v] = true
			}
		}
	}
	return nil
}

// MCPArgumentsAllowed checks a call's arguments against a grant's conditions
// and returns the name of the first argument that fails one, or "" when the
// call passes. It fails closed: a conditioned argument that is absent, of
// another JSON type, repeated in the object or outside its list or ceiling
// is refused, and so are arguments that are not one JSON object.
func MCPArgumentsAllowed(conditions []MCPArgumentCondition, arguments json.RawMessage) string {
	if len(conditions) == 0 {
		return ""
	}
	members, ok := topLevelMembers(arguments)
	for _, c := range conditions {
		// Exactly one member may carry the name, under any letter case: a
		// server may read the first of two members where another reader
		// takes the last, or read "Repo" as "repo".
		var raw json.RawMessage
		named := 0
		for _, m := range members {
			if strings.EqualFold(m.name, c.Name) {
				named++
				if m.name == c.Name {
					raw = m.value
				}
			}
		}
		if !ok || named != 1 || raw == nil {
			return c.Name
		}
		if c.Max != nil {
			// The number as the JSON text has it: a numeric string is not
			// a number, and the comparison does not round.
			if len(raw) == 0 || raw[0] == '"' || !atMost(string(raw), *c.Max) {
				return c.Name
			}
			continue
		}
		var s string
		if len(raw) == 0 || raw[0] != '"' || json.Unmarshal(raw, &s) != nil || !slices.Contains(c.AllowedValues, s) {
			return c.Name
		}
	}
	return ""
}

// atMost reports whether a JSON number is no greater than the ceiling. A
// float64 cannot tell 9007199254740993 from 9007199254740992, so a number
// that rounds onto the ceiling is compared exactly. A text that is not a
// finite JSON number, or a tie written with a long exponent (whose exact
// value would be costly to build and which no client needs), is refused.
func atMost(text string, ceiling float64) bool {
	f, err := strconv.ParseFloat(text, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) || !json.Valid([]byte(text)) {
		return false
	}
	if f != ceiling {
		return f < ceiling
	}
	if len(text) > 64 {
		return false
	}
	if i := strings.IndexAny(text, "eE"); i >= 0 && len(strings.TrimLeft(text[i+1:], "+-")) > 3 {
		return false
	}
	exact, ok := new(big.Rat).SetString(text)
	return ok && exact.Cmp(new(big.Rat).SetFloat64(ceiling)) <= 0
}

type argumentMember struct {
	name  string
	value json.RawMessage
}

// topLevelMembers reads the members of one JSON object, in order and with
// their repeats, without decoding their values.
func topLevelMembers(raw json.RawMessage) ([]argumentMember, bool) {
	d := json.NewDecoder(bytes.NewReader(raw))
	if t, err := d.Token(); err != nil || t != json.Delim('{') {
		return nil, false
	}
	var members []argumentMember
	for d.More() {
		key, err := d.Token()
		name, isString := key.(string)
		if err != nil || !isString {
			return nil, false
		}
		var value json.RawMessage
		if d.Decode(&value) != nil {
			return nil, false
		}
		members = append(members, argumentMember{name: name, value: value})
	}
	if t, err := d.Token(); err != nil || t != json.Delim('}') {
		return nil, false
	}
	if _, err := d.Token(); err == nil {
		// Anything after the object is not one object.
		return nil, false
	}
	return members, true
}

// CloneMCPArgumentConditions is a copy that shares nothing with the source.
func CloneMCPArgumentConditions(conditions []MCPArgumentCondition) []MCPArgumentCondition {
	if conditions == nil {
		return nil
	}
	out := make([]MCPArgumentCondition, len(conditions))
	for i, c := range conditions {
		out[i] = MCPArgumentCondition{Name: c.Name, AllowedValues: slices.Clone(c.AllowedValues)}
		if c.Max != nil {
			ceiling := *c.Max
			out[i].Max = &ceiling
		}
	}
	return out
}
