package config

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestTargetWhenMatcherCloneBoundsAndMetadata(t *testing.T) {
	p := &TargetWhen{KeyIDs: []string{"app.one/worker", "other"}, TeamIDs: []string{"team-one"}, Tags: map[string][]string{"region": {"us", "eu"}, "tier": {"gold"}}}
	if ValidateTargetWhen(p) != nil || !p.Matches("app.one/worker", "team-one", map[string]string{"region": "eu", "tier": "gold"}) || p.Matches("forged", "team-one", map[string]string{"region": "eu", "tier": "gold"}) || p.Matches("other", "team-two", map[string]string{"region": "eu", "tier": "gold"}) || p.Matches("other", "team-one", map[string]string{"region": "eu"}) {
		t.Fatal("AND/OR identity/tag semantics differ")
	}
	copy := CloneTargetWhen(p)
	copy.KeyIDs[0] = "changed"
	copy.Tags["region"][0] = "changed"
	if p.KeyIDs[0] != "app.one/worker" || p.Tags["region"][0] != "us" {
		t.Fatal("clone aliases mutable predicate")
	}
	for _, bad := range []*TargetWhen{{}, {KeyIDs: []string{}}, {KeyIDs: []string{"duplicate", "duplicate"}}, {KeyIDs: []string{" trailing "}}, {TeamIDs: []string{"control\n"}}, {KeyIDs: []string{strings.Repeat("x", 257)}}, {Tags: map[string][]string{}}, {Tags: map[string][]string{"region": {}}}, {Tags: map[string][]string{"region": {"us", "us"}}}} {
		if ValidateTargetWhen(bad) == nil {
			t.Fatal("ambiguous/unbounded predicate admitted")
		}
	}
	empty := CloneTargetWhen(&TargetWhen{KeyIDs: []string{}, TeamIDs: []string{"team"}})
	if empty.KeyIDs == nil || ValidateTargetWhen(empty) == nil {
		t.Fatal("clone erased invalid explicit empty field")
	}
	old, next := ParameterDefinitionsV18(), ParameterDefinitionsV19()
	a, _ := json.Marshal(old.Parameters)
	b, _ := json.Marshal(next.Parameters[:len(old.Parameters)])
	if next.Version != 19 || len(next.Parameters) != 107 || !bytes.Equal(a, b) {
		t.Fatal("old metadata changed")
	}
}
func TestTargetWhenYAMLStrictAndAliasClones(t *testing.T) {
	prefix := "models:\n  - id: model\n    targets:\n      - provider: provider\n        model: upstream\n        when: "
	for _, raw := range []string{"null", "{}", "[]", "{key_ids: []}", "{key_ids: [1]}", "{Key_IDs: [key]}", "{key_ids: [key], unknown: true}", "{tags: {region: [true]}}"} {
		if _, err := decodeConfig([]byte(prefix+raw+"\n"), true); err == nil {
			t.Fatal("invalid typed YAML admitted", raw)
		}
	}
	c, err := decodeConfig([]byte(prefix+"{key_ids: ['app.one/worker'], tags: {region: [us, eu]}}\n"), true)
	if err != nil {
		t.Fatal(err)
	}
	c.Features["model_aliases"] = true
	canonical := c.Models[0]
	c.Models = append(c.Models, Model{ID: "alias", AliasOf: canonical.ID})
	served, ok := c.ServedModel(c.Models[1])
	if !ok {
		t.Fatal("alias failed")
	}
	served.Targets[0].When.KeyIDs[0] = "changed"
	if canonical.Targets[0].When.KeyIDs[0] != "app.one/worker" {
		t.Fatal("served alias shares When pointer")
	}
}
