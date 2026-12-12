package config

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestTargetWhenMatcherCloneBoundsAndMetadata(t *testing.T) {
	p := &TargetWhen{KeyIDs: []string{"app.one/worker", "other"}, TeamIDs: []string{"team-one"}, Tags: map[string][]string{"region": {"us", "eu"}, "tier": {"gold"}}}
	if ValidateTargetWhen(p) != nil || !p.Matches("app.one/worker", "team-one", map[string]string{"region": "eu", "tier": "gold"}, nil) || p.Matches("forged", "team-one", map[string]string{"region": "eu", "tier": "gold"}, nil) || p.Matches("other", "team-two", map[string]string{"region": "eu", "tier": "gold"}, nil) || p.Matches("other", "team-one", map[string]string{"region": "eu"}, nil) {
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

func TestTargetRequestWhenMatchesNarrowsAndFailsClosed(t *testing.T) {
	yes, no := true, false
	above, upTo := int64(4096), int64(4096)
	tools := &TargetWhen{Request: &TargetRequestWhen{Tools: &yes}}
	plain := &TargetWhen{Request: &TargetRequestWhen{Tools: &no, Images: &no}}
	if ValidateTargetWhen(tools) != nil || ValidateTargetWhen(plain) != nil {
		t.Fatal("a request-only condition was refused")
	}
	// The surface read nothing of the request: never a match.
	if tools.Matches("key", "team", nil, nil) || plain.Matches("key", "team", nil, nil) {
		t.Fatal("a request condition matched a request nothing was read of")
	}
	withTools := &RequestAttributes{Tools: true}
	if !tools.Matches("key", "team", nil, withTools) || plain.Matches("key", "team", nil, withTools) || !plain.Matches("key", "team", nil, &RequestAttributes{}) || plain.Matches("key", "team", nil, &RequestAttributes{Images: true}) {
		t.Fatal("tools and images do not split the traffic")
	}
	// Identity and request dimensions are both required.
	both := &TargetWhen{TeamIDs: []string{"team"}, Request: &TargetRequestWhen{Stream: &yes}}
	if !both.Matches("key", "team", nil, &RequestAttributes{Stream: true}) || both.Matches("key", "other", nil, &RequestAttributes{Stream: true}) || both.Matches("key", "team", nil, &RequestAttributes{}) {
		t.Fatal("identity and request conditions are not both required")
	}
	big := &TargetWhen{Request: &TargetRequestWhen{MaxTokensAbove: &above}}
	small := &TargetWhen{Request: &TargetRequestWhen{MaxTokensUpTo: &upTo}}
	for _, tc := range []struct {
		request    RequestAttributes
		big, small bool
	}{
		{RequestAttributes{}, false, true},
		{RequestAttributes{MaxTokens: 4096, MaxTokensSet: true}, false, true},
		{RequestAttributes{MaxTokens: 4097, MaxTokensSet: true}, true, false},
		{RequestAttributes{MaxTokens: 0, MaxTokensSet: true}, false, true},
		{RequestAttributes{MaxTokensInvalid: true}, false, false},
	} {
		if big.Matches("key", "team", nil, &tc.request) != tc.big || small.Matches("key", "team", nil, &tc.request) != tc.small {
			t.Fatalf("output limit %+v: above=%v up_to=%v", tc.request, !tc.big, !tc.small)
		}
	}
	copy := CloneTargetWhen(both)
	*copy.Request.Stream = false
	if !*both.Request.Stream {
		t.Fatal("clone shares the request condition")
	}
	negative, zero, huge := int64(-1), int64(0), int64(MaxTargetRequestTokens+1)
	low, high := int64(10), int64(10)
	for _, bad := range []*TargetRequestWhen{{}, {MaxTokensAbove: &negative}, {MaxTokensAbove: &huge}, {MaxTokensUpTo: &zero}, {MaxTokensUpTo: &huge}, {MaxTokensAbove: &high, MaxTokensUpTo: &low}} {
		if ValidateTargetWhen(&TargetWhen{Request: bad}) == nil {
			t.Fatalf("invalid request condition admitted: %+v", bad)
		}
	}
}
func TestTargetRequestWhenYAMLIsTyped(t *testing.T) {
	prefix := "models:\n  - id: model\n    targets:\n      - provider: provider\n        model: upstream\n        when: "
	for _, raw := range []string{"{request: null}", "{request: {}}", "{request: []}", "{request: {tools: null}}", "{request: {tools: \"yes\"}}", "{request: {Tools: true}}", "{request: {tools: true, expression: \"a > b\"}}", "{request: {max_tokens_above: 1.5}}", "{request: {max_tokens_above: [1]}}"} {
		if _, err := decodeConfig([]byte(prefix+raw+"\n"), true); err == nil {
			t.Fatal("invalid typed request condition admitted: ", raw)
		}
	}
	c, err := decodeConfig([]byte(prefix+"{request: {tools: true, stream: false, max_tokens_above: 1000, max_tokens_up_to: 8000}}\n"), true)
	if err != nil {
		t.Fatal(err)
	}
	got := c.Models[0].Targets[0].When.Request
	if got == nil || got.Tools == nil || !*got.Tools || got.Stream == nil || *got.Stream || got.Images != nil || *got.MaxTokensAbove != 1000 || *got.MaxTokensUpTo != 8000 || !ModelHasTargetRequestWhen(&c.Models[0]) {
		t.Fatalf("request condition decoded as %+v", got)
	}
}
