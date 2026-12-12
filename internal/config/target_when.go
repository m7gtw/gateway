package config

import (
	"encoding/json"
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"
)

const TargetWhenIDMaxItems = 32
const TargetWhenIDMaxBytes = 256
const TargetWhenTagMaxKeys = 8
const TargetWhenTagMaxValues = 32
const TargetWhenTagTokenMaxBytes = 64
const TargetWhenMaxBytes = 16384

type TargetWhen struct {
	KeyIDs  []string            `yaml:"key_ids,omitempty" json:"key_ids,omitempty"`
	TeamIDs []string            `yaml:"team_ids,omitempty" json:"team_ids,omitempty"`
	Tags    map[string][]string `yaml:"tags,omitempty" json:"tags,omitempty"`
	// Request narrows the target by what the request itself carries
	// (request_attribute_routing).
	Request *TargetRequestWhen `yaml:"request,omitempty" json:"request,omitempty"`
}

func CloneTargetWhen(v *TargetWhen) *TargetWhen {
	if v == nil {
		return nil
	}
	out := &TargetWhen{}
	if v.KeyIDs != nil {
		out.KeyIDs = append([]string{}, v.KeyIDs...)
	}
	if v.TeamIDs != nil {
		out.TeamIDs = append([]string{}, v.TeamIDs...)
	}
	if v.Tags != nil {
		out.Tags = map[string][]string{}
		for k, values := range v.Tags {
			out.Tags[k] = append([]string(nil), values...)
		}
	}
	out.Request = cloneTargetRequestWhen(v.Request)
	return out
}
func CloneTargets(targets []Target) []Target {
	out := append([]Target(nil), targets...)
	for i := range out {
		out[i].When = CloneTargetWhen(out[i].When)
		out[i].HealthCheck = CloneTargetHealthCheck(out[i].HealthCheck)
	}
	return out
}
func ModelHasTargetWhen(m *Model) bool {
	if m == nil {
		return false
	}
	for _, target := range m.Targets {
		if target.When != nil {
			return true
		}
	}
	return false
}
func ValidateTargetWhen(v *TargetWhen) error {
	if v == nil {
		return nil
	}
	bad := func() error { return errors.New("invalid target when predicate") }
	if len(v.KeyIDs) == 0 && len(v.TeamIDs) == 0 && len(v.Tags) == 0 && v.Request == nil {
		return bad()
	}
	if err := validateTargetRequestWhen(v.Request); err != nil {
		return err
	}
	for _, ids := range [][]string{v.KeyIDs, v.TeamIDs} {
		if ids == nil {
			continue
		}
		if len(ids) == 0 || len(ids) > TargetWhenIDMaxItems {
			return bad()
		}
		seen := map[string]bool{}
		for _, id := range ids {
			if id == "" || len(id) > TargetWhenIDMaxBytes || !utf8.ValidString(id) || strings.TrimSpace(id) != id || seen[id] {
				return bad()
			}
			for _, r := range id {
				if unicode.IsControl(r) {
					return bad()
				}
			}
			seen[id] = true
		}
	}
	if v.Tags != nil {
		if len(v.Tags) == 0 || len(v.Tags) > TargetWhenTagMaxKeys {
			return bad()
		}
		for name, values := range v.Tags {
			if !ValidUsageTagToken(name) || len(values) == 0 || len(values) > TargetWhenTagMaxValues {
				return bad()
			}
			seen := map[string]bool{}
			for _, value := range values {
				if !ValidUsageTagToken(value) || seen[value] {
					return bad()
				}
				seen[value] = true
			}
		}
	}
	raw, err := json.Marshal(v)
	if err != nil || len(raw) > TargetWhenMaxBytes {
		return bad()
	}
	return nil
}

// Matches reports whether the target may serve. request is what the surface
// read of the request, nil on a surface that reads none: a request
// condition then never matches.
func (v *TargetWhen) Matches(keyID, teamID string, tags map[string]string, request *RequestAttributes) bool {
	if v == nil {
		return true
	}
	if len(v.KeyIDs) == 0 && len(v.TeamIDs) == 0 && len(v.Tags) == 0 && v.Request == nil {
		return false
	}
	if !v.Request.matches(request) {
		return false
	}
	if v.KeyIDs != nil && len(v.KeyIDs) == 0 || v.TeamIDs != nil && len(v.TeamIDs) == 0 {
		return false
	}
	contains := func(values []string, want string) bool {
		for _, value := range values {
			if value == want {
				return true
			}
		}
		return false
	}
	if len(v.KeyIDs) > 0 && !contains(v.KeyIDs, keyID) {
		return false
	}
	if len(v.TeamIDs) > 0 && !contains(v.TeamIDs, teamID) {
		return false
	}
	for name, values := range v.Tags {
		if !contains(values, tags[name]) {
			return false
		}
	}
	return true
}

type TargetWhenDefinition struct {
	Key                 string   `json:"key"`
	Group               string   `json:"group"`
	Kind                string   `json:"kind"`
	Fields              []string `json:"fields"`
	IDMaxItems          int      `json:"id_max_items"`
	IDMaxBytes          int      `json:"id_max_bytes"`
	TagMaxKeys          int      `json:"tag_max_keys"`
	TagMaxValues        int      `json:"tag_max_values"`
	TagTokenMaxBytes    int      `json:"tag_token_max_bytes"`
	MaxBytes            int      `json:"max_bytes"`
	DimensionsOperator  string   `json:"dimensions_operator"`
	ValuesOperator      string   `json:"values_operator"`
	Default             *string  `json:"default"`
	Sources             []string `json:"sources"`
	RestartRequired     bool     `json:"restart_required"`
	YAMLRequiresRestart bool     `json:"yaml_requires_restart"`
}

func (TargetWhenDefinition) parameterDescriptor()         {}
func (d TargetWhenDefinition) bootSpec() (string, string) { return d.Key, "" }
func TargetWhenMetadata() TargetWhenDefinition {
	return TargetWhenDefinition{Key: "models[].targets[].when", Group: "routing", Kind: "target_when", Fields: []string{"key_ids", "team_ids", "tags"}, IDMaxItems: TargetWhenIDMaxItems, IDMaxBytes: TargetWhenIDMaxBytes, TagMaxKeys: TargetWhenTagMaxKeys, TagMaxValues: TargetWhenTagMaxValues, TagTokenMaxBytes: TargetWhenTagTokenMaxBytes, MaxBytes: TargetWhenMaxBytes, DimensionsOperator: "and", ValuesOperator: "or", Sources: []string{"yaml", "console"}, YAMLRequiresRestart: true}
}
func ParameterDefinitionsV19() ParameterCatalogV2 {
	out := ParameterDefinitionsV18()
	out.Version = 19
	out.Parameters = append(out.Parameters, TargetWhenMetadata())
	return out
}
