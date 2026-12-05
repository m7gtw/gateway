package config

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

const MaxUsageTagHeaderBytes = 2048
const MaxUsageTagPolicyBytes = 16 << 10
const MaxUsageTagPairs = 8
const MaxUsageTagFilters = 4

type UsageTagPolicy struct {
	AllowedValues  map[string][]string          `yaml:"allowed_values" json:"allowed_values"`
	DefaultsByTeam map[string]map[string]string `yaml:"defaults_by_team,omitempty" json:"defaults_by_team,omitempty"`
	// DefaultsByModel and DefaultsByKey (usage_tag_scoped_defaults)
	// add defaults for one model alias (its canonical ID) and one key ID.
	// Precedence, lowest first: team, model, key, then the client header.
	DefaultsByModel map[string]map[string]string `yaml:"defaults_by_model,omitempty" json:"defaults_by_model,omitempty"`
	DefaultsByKey   map[string]map[string]string `yaml:"defaults_by_key,omitempty" json:"defaults_by_key,omitempty"`
}

// Bounds of the scoped default maps.
const (
	MaxUsageTagModelDefaults = 128
	MaxUsageTagKeyDefaults   = 256
)

// usageTagScope accepts model aliases and key IDs: the same characters the
// gateway allows in either, without a cross-reference that would make a
// deleted alias or key invalidate the whole configuration.
var usageTagScope = lazyregexp.New(`^[A-Za-z0-9][A-Za-z0-9_.:/@-]{0,127}$`)

func cloneUsageTagDefaults(m map[string]map[string]string) map[string]map[string]string {
	if len(m) == 0 {
		return nil
	}
	out := make(map[string]map[string]string, len(m))
	for scope, tags := range m {
		out[scope] = CloneUsageTags(tags)
	}
	return out
}

var usageTagToken = lazyregexp.New(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)

func ValidUsageTagToken(value string) bool { return usageTagToken.MatchString(value) }
func CloneUsageTagPolicy(policy UsageTagPolicy) UsageTagPolicy {
	result := UsageTagPolicy{AllowedValues: map[string][]string{}}
	for name, values := range policy.AllowedValues {
		result.AllowedValues[name] = append([]string(nil), values...)
	}
	if len(policy.DefaultsByTeam) > 0 {
		result.DefaultsByTeam = make(map[string]map[string]string, len(policy.DefaultsByTeam))
		for team, tags := range policy.DefaultsByTeam {
			result.DefaultsByTeam[team] = CloneUsageTags(tags)
		}
	}
	result.DefaultsByModel = cloneUsageTagDefaults(policy.DefaultsByModel)
	result.DefaultsByKey = cloneUsageTagDefaults(policy.DefaultsByKey)
	return result
}
func CloneUsageTags(tags map[string]string) map[string]string {
	if len(tags) == 0 {
		return nil
	}
	result := make(map[string]string, len(tags))
	for k, v := range tags {
		result[k] = v
	}
	return result
}
func ValidateUsageTagPolicy(policy UsageTagPolicy) error {
	if len(policy.AllowedValues) > 16 {
		return errors.New("usage tag policy permits at most 16 names")
	}
	for name, values := range policy.AllowedValues {
		if !ValidUsageTagToken(name) || len(values) < 1 || len(values) > 32 {
			return errors.New("usage tag names must be ASCII slugs of 1–64 bytes with 1–32 values")
		}
		seen := map[string]bool{}
		for _, value := range values {
			if !ValidUsageTagToken(value) || seen[value] {
				return errors.New("usage tag values must be unique ASCII slugs of 1–64 bytes")
			}
			seen[value] = true
		}
	}
	if len(policy.DefaultsByTeam) > 128 {
		return errors.New("usage tag defaults permit at most 128 teams")
	}
	for team, tags := range policy.DefaultsByTeam {
		if !teamID.MatchString(team) || len(tags) == 0 || ValidateUsageTags(tags, MaxUsageTagPairs) != nil || !policy.Accept(tags) {
			return errors.New("usage tag defaults require valid team IDs and 1–8 permitted name/value pairs")
		}
	}
	for _, scoped := range []struct {
		name     string
		defaults map[string]map[string]string
		max      int
	}{{"models", policy.DefaultsByModel, MaxUsageTagModelDefaults}, {"keys", policy.DefaultsByKey, MaxUsageTagKeyDefaults}} {
		if len(scoped.defaults) > scoped.max {
			return fmt.Errorf("usage tag defaults permit at most %d %s", scoped.max, scoped.name)
		}
		for scope, tags := range scoped.defaults {
			if !usageTagScope.MatchString(scope) || len(tags) == 0 || ValidateUsageTags(tags, MaxUsageTagPairs) != nil || !policy.Accept(tags) {
				return fmt.Errorf("usage tag defaults by %s require valid IDs and 1–8 permitted name/value pairs", scoped.name[:len(scoped.name)-1])
			}
		}
	}
	raw, err := json.Marshal(CloneUsageTagPolicy(policy))
	if err != nil || len(raw) > MaxUsageTagPolicyBytes {
		return errors.New("usage tag policy exceeds 16 KiB")
	}
	return nil
}
func UsageTagPolicyFingerprint(policy UsageTagPolicy) (string, error) {
	if err := ValidateUsageTagPolicy(policy); err != nil {
		return "", err
	}
	raw, _ := json.Marshal(CloneUsageTagPolicy(policy))
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

// ParseUsageTags is a strict flat-object parser shared by headers and exact query
// filters. It rejects duplicate decoded names, null/coercion and trailing JSON.
func ParseUsageTags(raw []byte, maxPairs int) (map[string]string, error) {
	if len(raw) > MaxUsageTagHeaderBytes || !utf8.Valid(raw) || maxPairs < 1 || maxPairs > MaxUsageTagPairs {
		return nil, errors.New("invalid usage tag object bounds")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		return nil, errors.New("usage tags must be an object of strings")
	}
	result := map[string]string{}
	for decoder.More() {
		nameToken, err := decoder.Token()
		if err != nil {
			return nil, errors.New("invalid usage tag name")
		}
		name, ok := nameToken.(string)
		if !ok || !ValidUsageTagToken(name) {
			return nil, errors.New("invalid usage tag name")
		}
		if _, exists := result[name]; exists {
			return nil, errors.New("duplicate usage tag name")
		}
		valueToken, err := decoder.Token()
		if err != nil {
			return nil, errors.New("invalid usage tag value")
		}
		value, ok := valueToken.(string)
		if !ok || !ValidUsageTagToken(value) {
			return nil, errors.New("usage tag values must be ASCII slug strings")
		}
		result[name] = value
		if len(result) > maxPairs {
			return nil, errors.New("too many usage tags")
		}
	}
	if token, err = decoder.Token(); err != nil || token != json.Delim('}') {
		return nil, errors.New("invalid usage tag object")
	}
	if _, err = decoder.Token(); err != io.EOF {
		return nil, errors.New("usage tags must contain one JSON object")
	}
	return CloneUsageTags(result), nil
}
func ValidateUsageTags(tags map[string]string, maxPairs int) error {
	raw, err := json.Marshal(tags)
	if err != nil {
		return errors.New("invalid usage tags")
	}
	if len(tags) == 0 {
		raw = []byte("{}")
	}
	_, err = ParseUsageTags(raw, maxPairs)
	return err
}
func (policy UsageTagPolicy) Accept(tags map[string]string) bool {
	for name, value := range tags {
		values, ok := policy.AllowedValues[name]
		if !ok {
			return false
		}
		found := false
		for _, allowed := range values {
			if value == allowed {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

// Resolve captures one merged request map. Explicit client values override defaults;
// an empty client map does not suppress operator defaults. The authenticated team
// is supplied by admission, never obtained from a request metadata field.
func (policy UsageTagPolicy) Resolve(team string, client map[string]string, defaults bool) (map[string]string, error) {
	return policy.ResolveScoped(UsageTagScope{Team: team}, client, defaults)
}

// UsageTagScope names the server-owned identity whose defaults apply: the
// authenticated team and key, and the canonical model alias admitted for the
// request. Scoped (usage_tag_scoped_defaults) enables the model and key maps.
type UsageTagScope struct {
	Team, Key, Model string
	Scoped           bool
}

// ResolveScoped merges defaults from the lowest to the highest precedence
// (team, model alias, key) and then the client header, each later layer
// replacing a name an earlier one set.
func (policy UsageTagPolicy) ResolveScoped(scope UsageTagScope, client map[string]string, defaults bool) (map[string]string, error) {
	tags, _, err := policy.ResolveWithSources(scope, client, defaults)
	return tags, err
}

// Usage tag sources (usage_tag_provenance): the layer that set a tag.
const (
	UsageTagSourceTeam   = "team"
	UsageTagSourceModel  = "model"
	UsageTagSourceKey    = "key"
	UsageTagSourceHeader = "header"
)

// ResolveWithSources is ResolveScoped that also names, per tag, the layer
// whose value won.
func (policy UsageTagPolicy) ResolveWithSources(scope UsageTagScope, client map[string]string, defaults bool) (map[string]string, map[string]string, error) {
	if ValidateUsageTags(client, MaxUsageTagPairs) != nil || !policy.Accept(client) {
		return nil, nil, errors.New("invalid client usage tags")
	}
	type layer struct {
		source string
		tags   map[string]string
	}
	var result, sources map[string]string
	layers := []layer{}
	if defaults {
		layers = append(layers, layer{UsageTagSourceTeam, policy.DefaultsByTeam[scope.Team]})
		if scope.Scoped {
			if scope.Model != "" {
				layers = append(layers, layer{UsageTagSourceModel, policy.DefaultsByModel[scope.Model]})
			}
			if scope.Key != "" {
				layers = append(layers, layer{UsageTagSourceKey, policy.DefaultsByKey[scope.Key]})
			}
		}
	}
	layers = append(layers, layer{UsageTagSourceHeader, client})
	for _, l := range layers {
		if len(l.tags) > 0 && result == nil {
			result, sources = make(map[string]string, len(l.tags)), make(map[string]string, len(l.tags))
		}
		for name, value := range l.tags {
			result[name], sources[name] = value, l.source
		}
	}
	if ValidateUsageTags(result, MaxUsageTagPairs) != nil || !policy.Accept(result) {
		return nil, nil, errors.New("merged usage tags exceed permitted bounds")
	}
	return CloneUsageTags(result), CloneUsageTags(sources), nil
}
