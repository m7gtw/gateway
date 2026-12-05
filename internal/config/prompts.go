package config

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

const (
	PromptSchemaProfile    = "flat_strings_v1"
	MaxPromptEntries       = 1000
	MaxPromptRevisions     = 100
	MaxPromptJSONBytes     = 256 << 10
	MaxPromptTemplateBytes = 64 << 10
	MaxPromptRenderBytes   = 128 << 10
)

type PromptMessage struct {
	Role    string `yaml:"role" json:"role"`
	Content string `yaml:"content" json:"content"`
}
type PromptVariable struct {
	Required  bool     `yaml:"required" json:"required"`
	MinLength int      `yaml:"min_length" json:"min_length"`
	MaxLength int      `yaml:"max_length" json:"max_length"`
	Enum      []string `yaml:"enum,omitempty" json:"enum,omitempty"`
}
type PromptDefinition struct {
	ID            string                    `yaml:"id" json:"id"`
	Team          string                    `yaml:"team" json:"team"`
	Name          string                    `yaml:"name" json:"name"`
	Description   string                    `yaml:"description,omitempty" json:"description,omitempty"`
	Disabled      bool                      `yaml:"disabled" json:"disabled"`
	SchemaProfile string                    `yaml:"schema_profile" json:"schema_profile"`
	Messages      []PromptMessage           `yaml:"messages" json:"messages"`
	Variables     map[string]PromptVariable `yaml:"variables" json:"variables"`
	InputSchema   PromptInputSchema         `yaml:"input_schema,omitempty" json:"input_schema,omitempty"`
	// VariableRoles marks what a variable holds for the evaluators that
	// read a prompt's variables by role: query (the user's
	// question) or context (the retrieved text the answer must rest on).
	// Omitted when empty, so the fingerprint of a prompt without it is
	// the one of before.
	VariableRoles map[string]string `yaml:"variable_roles,omitempty" json:"variable_roles,omitempty"`
}

// The roles a prompt variable may be marked with.
const (
	PromptRoleQuery   = "query"
	PromptRoleContext = "context"
)

func (p *PromptDefinition) UnmarshalJSON(raw []byte) error {
	v, err := decodePromptJSON(raw)
	if err != nil {
		return errors.New("invalid prompt object")
	}
	fields, ok := v.(map[string]any)
	if !ok {
		return errors.New("invalid prompt object")
	}
	allowed := map[string]bool{"id": true, "team": true, "name": true, "description": true, "disabled": true, "schema_profile": true, "messages": true, "variables": true, "input_schema": true, "variable_roles": true}
	for k := range fields {
		if !allowed[k] {
			return errors.New("unknown prompt field")
		}
	}
	type plain PromptDefinition
	var value plain
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(&value) != nil {
		return errors.New("invalid prompt fields")
	}
	if value.SchemaProfile == PromptJSONSchemaProfile {
		if variables, present := fields["variables"]; present {
			m, ok := variables.(map[string]any)
			if !ok || len(m) != 0 {
				return errPromptSchema
			}
		}
	}
	*p = PromptDefinition(value)
	return nil
}

// MarshalJSON keeps flat_strings_v1's historical field order and null/empty
// distinction, while typed schemas have no legacy variables member.
func (p PromptDefinition) MarshalJSON() ([]byte, error) {
	var variables any
	if p.SchemaProfile != PromptJSONSchemaProfile {
		variables = p.Variables
	}
	return json.Marshal(struct {
		ID            string            `json:"id"`
		Team          string            `json:"team"`
		Name          string            `json:"name"`
		Description   string            `json:"description,omitempty"`
		Disabled      bool              `json:"disabled"`
		SchemaProfile string            `json:"schema_profile"`
		Messages      []PromptMessage   `json:"messages"`
		Variables     any               `json:"variables,omitempty"`
		InputSchema   PromptInputSchema `json:"input_schema,omitempty"`
		VariableRoles map[string]string `json:"variable_roles,omitempty"`
	}{p.ID, p.Team, p.Name, p.Description, p.Disabled, p.SchemaProfile, p.Messages, variables, p.InputSchema, p.VariableRoles})
}

// Config.Prompts is deliberately excluded from global JSON snapshots. Its
// private clone must preserve both content and mutable nested collections.
func ClonePrompts(entries []PromptDefinition) []PromptDefinition {
	if entries == nil {
		return nil
	}
	result := make([]PromptDefinition, len(entries))
	for i, p := range entries {
		result[i] = p
		if p.InputSchema != nil {
			b, _ := json.Marshal(p.InputSchema)
			_ = json.Unmarshal(b, &result[i].InputSchema)
		}
		result[i].Messages = append([]PromptMessage(nil), p.Messages...)
		if p.VariableRoles != nil {
			result[i].VariableRoles = make(map[string]string, len(p.VariableRoles))
			for name, role := range p.VariableRoles {
				result[i].VariableRoles[name] = role
			}
		}
		if p.Variables != nil {
			result[i].Variables = make(map[string]PromptVariable, len(p.Variables))
			for name, v := range p.Variables {
				v.Enum = append([]string(nil), v.Enum...)
				result[i].Variables[name] = v
			}
		}
	}
	return result
}

var promptID = lazyregexp.New(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
var promptVariableName = lazyregexp.New(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)

func ValidPromptID(id string) bool { return promptID.MatchString(id) }

func ValidatePrompts(entries []PromptDefinition) error {
	if len(entries) > MaxPromptEntries {
		return errors.New("prompts exceed 1000 entries")
	}
	seen := map[string]bool{}
	size := 0
	for _, entry := range entries {
		if seen[entry.ID] {
			return errors.New("duplicate prompt ID")
		}
		seen[entry.ID] = true
		if err := ValidatePrompt(entry); err != nil {
			return fmt.Errorf("prompt %s: %w", entry.ID, err)
		}
		body, _ := json.Marshal(entry)
		size += len(body)
	}
	if size > 8<<20 {
		return errors.New("declared prompt JSON exceeds 8 MiB")
	}
	return nil
}

func validPromptText(value string, multiline bool) bool {
	if !utf8.ValidString(value) {
		return false
	}
	for _, r := range value {
		if unicode.IsControl(r) && (!multiline || (r != '\n' && r != '\r' && r != '\t')) {
			return false
		}
	}
	return true
}

func ValidatePrompt(p PromptDefinition) error {
	if !promptID.MatchString(p.ID) || p.Team == "" || len(p.Team) > 128 || !validPromptText(p.Team, false) {
		return errors.New("valid prompt ID and immutable owner team are required")
	}
	if p.Name == "" || len(p.Name) > 128 || !validPromptText(p.Name, false) || len(p.Description) > 2048 || !validPromptText(p.Description, true) {
		return errors.New("invalid prompt name or description")
	}
	if !validEntityEnum(promptProfileEntity, p.SchemaProfile) {
		return errors.New("unsupported prompt schema_profile")
	}
	if len(p.Messages) < 1 || len(p.Messages) > 32 || len(p.Variables) > 64 {
		return errors.New("prompt requires 1–32 messages and at most 64 variables")
	}
	names := map[string]bool{}
	if p.SchemaProfile == PromptJSONSchemaProfile {
		if len(p.Variables) != 0 {
			return errPromptSchema
		}
		if _, err := compilePromptSchema(p.InputSchema); err != nil {
			return err
		}
		props, ok := p.InputSchema["properties"].(map[string]any)
		if !ok {
			return errPromptSchema
		}
		for name := range props {
			names[name] = true
		}
	} else if p.InputSchema != nil {
		return errors.New("input_schema requires json_schema_v1")
	}
	for name, v := range p.Variables {
		names[name] = true
		if !promptVariableName.MatchString(name) || v.MinLength < 0 || v.MaxLength < 1 || v.MaxLength > 8192 || v.MinLength > v.MaxLength || len(v.Enum) > 100 {
			return errors.New("invalid variable name, length or enum limits")
		}
		seen := map[string]bool{}
		for _, value := range v.Enum {
			n := utf8.RuneCountInString(value)
			if seen[value] || !validPromptText(value, true) || n < v.MinLength || n > v.MaxLength {
				return errors.New("invalid or duplicate variable enum value")
			}
			seen[value] = true
		}
	}
	if len(p.VariableRoles) > 64 {
		return errors.New("variable_roles holds at most 64 variables")
	}
	for name, role := range p.VariableRoles {
		if !names[name] || (role != PromptRoleQuery && role != PromptRoleContext) {
			return errors.New("variable_roles must name declared variables with the role query or context")
		}
	}
	used := map[string]bool{}
	size := 0
	for _, m := range p.Messages {
		if m.Role != "system" && m.Role != "user" && m.Role != "assistant" {
			return errors.New("message role must be system, user or assistant")
		}
		if !validPromptText(m.Content, true) {
			return errors.New("message content must be valid UTF-8 text")
		}
		size += len(m.Content)
		if _, err := walkPrompt(m.Content, func(name string) (string, error) {
			if !names[name] {
				return "", errors.New("template references an undeclared variable")
			}
			used[name] = true
			return "", nil
		}, MaxPromptTemplateBytes); err != nil {
			return err
		}
	}
	if size > MaxPromptTemplateBytes {
		return errors.New("template content exceeds 64 KiB")
	}
	for name := range names {
		if !used[name] {
			return errors.New("declared variable is not used in template")
		}
	}
	body, err := json.Marshal(p)
	if err != nil || len(body) > MaxPromptJSONBytes {
		return errors.New("prompt JSON exceeds 256 KiB")
	}
	return nil
}

// Only the original template is parsed. Literal variable values are appended
// once, never reparsed; neither code, env nor recursive templates are supported.
// Backslash before an opening placeholder (\{{) escapes that opening delimiter.
func walkPrompt(text string, variable func(string) (string, error), maxBytes int) (string, error) {
	var result strings.Builder
	appendText := func(value string) error {
		if len(value) > maxBytes-result.Len() {
			return errors.New("rendered prompt exceeds byte limit")
		}
		result.WriteString(value)
		return nil
	}
	for len(text) > 0 {
		if strings.HasPrefix(text, `\{{`) {
			if err := appendText("{{"); err != nil {
				return "", err
			}
			text = text[3:]
			continue
		}
		if strings.HasPrefix(text, "{{") {
			end := strings.Index(text[2:], "}}")
			if end < 0 {
				return "", errors.New("unclosed variable placeholder")
			}
			name := text[2 : 2+end]
			if !promptVariableName.MatchString(name) {
				return "", errors.New("placeholder must contain a valid variable name")
			}
			value, err := variable(name)
			if err != nil {
				return "", err
			}
			if err = appendText(value); err != nil {
				return "", err
			}
			text = text[4+end:]
			continue
		}
		// This byte-wise copy preserves already validated UTF-8 without parsing
		// variable values or interpreting braces in JSON examples as code.
		if err := appendText(text[:1]); err != nil {
			return "", err
		}
		text = text[1:]
	}
	return result.String(), nil
}

func renderFlatPrompt(p PromptDefinition, variables map[string]string) ([]PromptMessage, error) {
	if err := ValidatePrompt(p); err != nil {
		return nil, err
	}
	if p.Disabled {
		return nil, errors.New("prompt is disabled")
	}
	if len(variables) > 64 {
		return nil, errors.New("too many variables")
	}
	for name, value := range variables {
		spec, ok := p.Variables[name]
		if !ok {
			return nil, errors.New("undeclared variable supplied")
		}
		length := utf8.RuneCountInString(value)
		if !validPromptText(value, true) || length < spec.MinLength || length > spec.MaxLength {
			return nil, errors.New("variable violates text or length constraints")
		}
		if len(spec.Enum) > 0 {
			match := false
			for _, allowed := range spec.Enum {
				match = match || allowed == value
			}
			if !match {
				return nil, errors.New("variable violates enum")
			}
		}
	}
	for name, spec := range p.Variables {
		if _, ok := variables[name]; !ok && spec.Required {
			return nil, errors.New("required variable missing")
		}
	}
	return renderPromptMessages(p.Messages, variables)
}

func renderPromptMessages(messages []PromptMessage, variables map[string]string) ([]PromptMessage, error) {
	result := make([]PromptMessage, 0, len(messages))
	remaining := MaxPromptRenderBytes
	for _, m := range messages {
		content, err := walkPrompt(m.Content, func(name string) (string, error) { return variables[name], nil }, remaining)
		if err != nil {
			return nil, err
		}
		remaining -= len(content)
		result = append(result, PromptMessage{Role: m.Role, Content: content})
	}
	body, _ := json.Marshal(result)
	if len(body) > MaxPromptJSONBytes {
		return nil, errors.New("rendered prompt JSON exceeds 256 KiB")
	}
	return result, nil
}

func PromptFingerprint(p PromptDefinition) (string, error) {
	if err := ValidatePrompt(p); err != nil {
		return "", err
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}
