package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"unicode/utf8"
)

// DecodeSkillJSON enforces the published wire shape before Go's zero values can
// turn missing/null fields into valid empty text, false booleans or no grants.
// Stored immutable revisions use the same decoder as incoming HTTP bundles.
func DecodeSkillJSON(raw []byte) (SkillDefinition, error) {
	fail := errors.New("invalid skill JSON shape")
	var result SkillDefinition
	if len(raw) > MaxSkillJSONBytes || !utf8.Valid(raw) {
		return result, fail
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	remaining := 20000
	if skillJSONUnique(d, 0, &remaining) != nil {
		return result, fail
	}
	if _, e := d.Token(); e != io.EOF {
		return result, fail
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || fields == nil {
		return result, fail
	}
	if !skillJSONFields(fields, "id", "team", "name", "description", "disabled", "published", "allowed_teams", "files", "provenance", "signature") {
		return result, fail
	}
	required := map[string]string{"id": "string", "team": "string", "name": "string", "disabled": "bool", "published": "bool", "allowed_teams": "array", "files": "array"}
	for key, kind := range required {
		v, ok := fields[key]
		if !ok || !skillJSONType(v, kind) {
			return result, fail
		}
	}
	if v, ok := fields["description"]; ok && !skillJSONType(v, "string") {
		return result, fail
	}
	var files []map[string]json.RawMessage
	if json.Unmarshal(fields["files"], &files) != nil {
		return result, fail
	}
	for _, f := range files {
		if f == nil || !skillJSONFields(f, "path", "content") || !skillJSONType(f["path"], "string") || !skillJSONType(f["content"], "string") {
			return result, fail
		}
	}
	var teams []json.RawMessage
	if json.Unmarshal(fields["allowed_teams"], &teams) != nil {
		return result, fail
	}
	for _, v := range teams {
		if !skillJSONType(v, "string") {
			return result, fail
		}
	}
	if v, ok := fields["provenance"]; ok {
		var p map[string]json.RawMessage
		if json.Unmarshal(v, &p) != nil || p == nil || !skillJSONFields(p, "source_url", "immutable_ref", "files_sha256") || !skillJSONType(p["source_url"], "string") || !skillJSONType(p["immutable_ref"], "string") {
			return result, fail
		}
		if hash, exists := p["files_sha256"]; exists && (!skillJSONType(hash, "string") || bytes.Equal(bytes.TrimSpace(hash), []byte(`""`))) {
			return result, fail
		}
	}
	if v, ok := fields["signature"]; ok {
		var sig map[string]json.RawMessage
		if json.Unmarshal(v, &sig) != nil || sig == nil || !skillJSONFields(sig, "key_id", "value") || !skillJSONType(sig["key_id"], "string") || !skillJSONType(sig["value"], "string") {
			return result, fail
		}
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&result) != nil {
		return result, fail
	}
	if e := ValidateSkill(result); e != nil {
		return result, e
	}
	return result, nil
}

// Struct decoders also match case aliases. Check exact decoded property names
// before decoding so no alternate spelling can replace reviewed values.
func skillJSONFields(fields map[string]json.RawMessage, names ...string) bool {
	allowed := make(map[string]bool, len(names))
	for _, name := range names {
		allowed[name] = true
	}
	for name := range fields {
		if !allowed[name] {
			return false
		}
	}
	return true
}
func skillJSONType(raw []byte, kind string) bool {
	value := bytes.TrimSpace(raw)
	if len(value) == 0 || bytes.Equal(value, []byte("null")) {
		return false
	}
	switch kind {
	case "string":
		return value[0] == '"'
	case "array":
		return value[0] == '['
	case "bool":
		return bytes.Equal(value, []byte("true")) || bytes.Equal(value, []byte("false"))
	}
	return false
}
func skillJSONUnique(d *json.Decoder, depth int, remaining *int) error {
	if depth > 32 || *remaining <= 0 {
		return errors.New("skill JSON nesting limit")
	}
	*remaining--
	token, e := d.Token()
	if e != nil {
		return e
	}
	delimiter, ok := token.(json.Delim)
	if !ok {
		return nil
	}
	switch delimiter {
	case '{':
		seen := map[string]bool{}
		for d.More() {
			key, e := d.Token()
			if e != nil {
				return e
			}
			name, ok := key.(string)
			if !ok || seen[name] {
				return errors.New("duplicate skill JSON member")
			}
			seen[name] = true
			if e = skillJSONUnique(d, depth+1, remaining); e != nil {
				return e
			}
		}
		_, e = d.Token()
		return e
	case '[':
		for d.More() {
			if e = skillJSONUnique(d, depth+1, remaining); e != nil {
				return e
			}
		}
		_, e = d.Token()
		return e
	}
	return errors.New("invalid skill JSON token")
}
