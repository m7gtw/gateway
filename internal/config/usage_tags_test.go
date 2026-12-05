package config

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestUsageTagStrictParser(t *testing.T) {
	for _, raw := range []string{`null`, `[]`, `{"env":null}`, `{"env":1}`, `{"env":true}`, `{"env":{}}`, `{"env":[]}`, `{"env":"prod","\u0065nv":"dev"}`, `{"env":"prod"} {}`, `{"env":"prod"} trailing`, `{"env":""}`, `{"env":"pii@example.test"}`, `{"env":"pro\nd"}`, `{"é":"prod"}`, strings.Repeat(" ", 2049) + `{}`} {
		if _, err := ParseUsageTags([]byte(raw), 8); err == nil {
			t.Errorf("accepted invalid input %q", raw)
		}
	}
	tags, err := ParseUsageTags([]byte(`{"env":"prod","stage":"release-2"}`), 8)
	if err != nil || tags["env"] != "prod" {
		t.Fatal(tags, err)
	}
	if _, err = ParseUsageTags([]byte(`{"a":"1","b":"2","c":"3","d":"4","e":"5"}`), 4); err == nil {
		t.Fatal("filter pair limit ignored")
	}
	if tags, err := ParseUsageTags([]byte(`{}`), 8); err != nil || tags != nil {
		t.Fatal("empty tags must normalize to nil")
	}
}
func TestUsageTagPolicyBoundsAndPrivateClone(t *testing.T) {
	p := UsageTagPolicy{AllowedValues: map[string][]string{"env": {"prod", "dev"}}}
	if err := ValidateUsageTagPolicy(p); err != nil {
		t.Fatal(err)
	}
	if !p.Accept(map[string]string{"env": "prod"}) || p.Accept(map[string]string{"env": "other"}) || p.Accept(map[string]string{"other": "prod"}) {
		t.Fatal("enum mismatch")
	}
	clone := CloneUsageTagPolicy(p)
	clone.AllowedValues["env"][0] = "edited"
	if p.AllowedValues["env"][0] != "prod" {
		t.Fatal("mutable clone leaked")
	}
	p.AllowedValues["env"] = []string{"prod", "prod"}
	if ValidateUsageTagPolicy(p) == nil {
		t.Fatal("duplicate enum accepted")
	}
	p.AllowedValues["env"] = make([]string, 33)
	if ValidateUsageTagPolicy(p) == nil {
		t.Fatal("unbounded enum")
	}
	nilFP, _ := UsageTagPolicyFingerprint(UsageTagPolicy{})
	emptyFP, _ := UsageTagPolicyFingerprint(UsageTagPolicy{AllowedValues: map[string][]string{}})
	if nilFP != emptyFP {
		t.Fatal("empty policy fingerprint ambiguity")
	}
	raw, _ := json.Marshal(CloneUsageTags(map[string]string{}))
	if string(raw) != "null" {
		t.Fatal("empty map must normalize before omitempty fingerprint")
	}
}

func TestUsageTagDefaultsMergeBoundsAndLegacyFingerprints(t *testing.T) {
	p := UsageTagPolicy{AllowedValues: map[string][]string{"env": {"prod", "dev"}, "app": {"batch"}}, DefaultsByTeam: map[string]map[string]string{"platform": {"env": "prod", "app": "batch"}}}
	if err := ValidateUsageTagPolicy(p); err != nil {
		t.Fatal(err)
	}
	for _, client := range []map[string]string{nil, {}, {"env": "dev"}} {
		got, err := p.Resolve("platform", client, true)
		if err != nil || got["app"] != "batch" {
			t.Fatal(got, err)
		}
		want := "prod"
		if len(client) > 0 {
			want = "dev"
		}
		if got["env"] != want {
			t.Fatal(got)
		}
		got["env"] = "changed"
		if p.DefaultsByTeam["platform"]["env"] != "prod" {
			t.Fatal("request map aliases defaults")
		}
	}
	if got, err := p.Resolve("foreign", nil, true); err != nil || got != nil {
		t.Fatal(got, err)
	}
	if got, err := p.Resolve("platform", nil, false); err != nil || got != nil {
		t.Fatal(got, err)
	}
	clone := CloneUsageTagPolicy(p)
	clone.DefaultsByTeam["platform"]["env"] = "changed"
	if p.DefaultsByTeam["platform"]["env"] != "prod" {
		t.Fatal("clone aliases defaults")
	}
	for _, defaults := range []map[string]map[string]string{{"bad team": {"env": "prod"}}, {"platform": nil}, {"platform": {}}, {"platform": {"missing": "prod"}}, {"platform": {"env": "other"}}} {
		invalid := CloneUsageTagPolicy(p)
		invalid.DefaultsByTeam = defaults
		if ValidateUsageTagPolicy(invalid) == nil {
			t.Fatal("accepted invalid defaults", defaults)
		}
	}
	legacy := UsageTagPolicy{AllowedValues: p.AllowedValues}
	raw, _ := json.Marshal(CloneUsageTagPolicy(legacy))
	if string(raw) != `{"allowed_values":{"app":["batch"],"env":["prod","dev"]}}` {
		t.Fatal("legacy bytes changed", string(raw))
	}
	before, _ := UsageTagPolicyFingerprint(legacy)
	legacy.DefaultsByTeam = map[string]map[string]string{}
	after, _ := UsageTagPolicyFingerprint(legacy)
	if before != after {
		t.Fatal("empty defaults changed legacy fingerprint")
	}
	many := UsageTagPolicy{AllowedValues: map[string][]string{}, DefaultsByTeam: map[string]map[string]string{"platform": {}}}
	for i := 0; i < 9; i++ {
		name := string(rune('a' + i))
		many.AllowedValues[name] = []string{"one"}
		if i < 8 {
			many.DefaultsByTeam["platform"][name] = "one"
		}
	}
	if _, err := many.Resolve("platform", map[string]string{"i": "one"}, true); err == nil {
		t.Fatal("merged ninth pair accepted")
	}
	many.DefaultsByTeam["platform"]["i"] = "one"
	if ValidateUsageTagPolicy(many) == nil {
		t.Fatal("ninth default accepted")
	}
}
