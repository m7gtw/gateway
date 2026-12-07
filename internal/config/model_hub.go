package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
)

// ModelHubPublication is explicit operator-approved public metadata, not an
// inference authorization or a copy of provider/model configuration.
type ModelHubPublication struct {
	Published   bool     `yaml:"published" json:"published"`
	Title       string   `yaml:"title,omitempty" json:"title,omitempty"`
	Description string   `yaml:"description,omitempty" json:"description,omitempty"`
	Tags        []string `yaml:"tags,omitempty" json:"tags,omitempty"`
}

// Preserve canonical, typed members. In particular null/case aliases must not
// turn a reviewed publication decision into a different effective value.
func (p *ModelHubPublication) UnmarshalJSON(raw []byte) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	t, err := d.Token()
	invalid := errors.New("invalid hub publication metadata")
	if err != nil || t != json.Delim('{') {
		return invalid
	}
	var out ModelHubPublication
	seen := map[string]bool{}
	for d.More() {
		token, e := d.Token()
		key, ok := token.(string)
		if e != nil || !ok || seen[key] {
			return invalid
		}
		seen[key] = true
		var value json.RawMessage
		if d.Decode(&value) != nil || bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return invalid
		}
		switch key {
		case "published":
			err = json.Unmarshal(value, &out.Published)
		case "title":
			err = json.Unmarshal(value, &out.Title)
		case "description":
			err = json.Unmarshal(value, &out.Description)
		case "tags":
			var list []json.RawMessage
			err = json.Unmarshal(value, &list)
			if err == nil {
				out.Tags = []string{}
				for _, item := range list {
					var tag string
					if bytes.Equal(bytes.TrimSpace(item), []byte("null")) || json.Unmarshal(item, &tag) != nil {
						return invalid
					}
					out.Tags = append(out.Tags, tag)
				}
			}
		default:
			return invalid
		}
		if err != nil {
			return invalid
		}
	}
	if token, e := d.Token(); e != nil || token != json.Delim('}') {
		return invalid
	}
	if _, err = d.Token(); err != io.EOF {
		return invalid
	}
	*p = out
	return nil
}

// Decode through the standard YAML node resolver so anchors/merges retain their
// normal meaning; then enforce exactly the same canonical typed object as JSON.
func (p *ModelHubPublication) UnmarshalYAML(node *yaml.Node) error {
	var value map[string]any
	if node.Kind != yaml.MappingNode || node.Decode(&value) != nil {
		return errors.New("invalid hub publication metadata")
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return errors.New("invalid hub publication metadata")
	}
	return p.UnmarshalJSON(raw)
}

func CloneModelHub(p *ModelHubPublication) *ModelHubPublication {
	if p == nil {
		return nil
	}
	out := *p
	out.Tags = append([]string(nil), p.Tags...)
	return &out
}
func validateModelHub(m Model) error {
	p := m.Hub
	if p == nil {
		return nil
	}
	validText := func(value string, limit int, multiline bool) bool {
		if !utf8.ValidString(value) || utf8.RuneCountInString(value) > limit {
			return false
		}
		for _, r := range value {
			if unicode.IsControl(r) && !(multiline && (r == '\n' || r == '\t')) {
				return false
			}
		}
		return true
	}
	if !validText(p.Title, 128, false) || !validText(p.Description, 1024, true) || len(p.Tags) > 16 {
		return fmt.Errorf("model %q: invalid hub metadata bounds", m.ID)
	}
	seen := map[string]bool{}
	for _, tag := range p.Tags {
		if strings.TrimSpace(tag) == "" || !validText(tag, 64, false) || seen[tag] {
			return fmt.Errorf("model %q: invalid hub tags", m.ID)
		}
		seen[tag] = true
	}
	if p.Published && !validText(m.ID, utf8.RuneCountInString(m.ID), false) {
		return fmt.Errorf("published hub alias ID must be plain UTF-8 text")
	}
	if p.Published && p.Title == "" && (!utf8.ValidString(m.ID) || utf8.RuneCountInString(m.ID) > 128) {
		return fmt.Errorf("model %q: published hub needs an explicit title within 128 runes", m.ID)
	}
	if p.Published && IsWildcardAlias(m.ID) {
		return fmt.Errorf("model %q: wildcard aliases cannot be published", m.ID)
	}
	return nil
}
