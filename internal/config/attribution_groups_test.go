package config

import (
	"errors"
	"strings"
	"testing"
)

func attributionPolicyFixture() AttributionGroupPolicy {
	return AttributionGroupPolicy{
		Groups: []AttributionGroup{{ID: "app", Kind: "application", TeamID: "acme"}, {ID: "ci", Kind: "repository", TeamID: "acme"}, {ID: "rest", Kind: "custom", TeamID: "acme"}, {ID: "beta-app", Kind: "harness", TeamID: "beta"}},
		Rules: []AttributionRule{
			{ID: "ci-model", Group: "ci", Precedence: 5, KeyIDs: []string{"k1"}, Models: []string{"fast"}},
			{ID: "app-key", Group: "app", Precedence: 10, KeyIDs: []string{"k1", "k2"}},
			{ID: "beta-any", Group: "beta-app", Precedence: 5, Models: []string{"fast", "slow"}},
		},
		Teams: []AttributionTeam{{TeamID: "acme", Unmatched: "default_group", DefaultGroup: "rest"}, {TeamID: "gamma", Unmatched: "deny"}},
	}
}

func TestAttributionResolvePrecedenceIsolationAndUnmatched(t *testing.T) {
	p := attributionPolicyFixture()
	if err := ValidateAttributionGroupPolicy(p); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		team, key, model, group, rule, source string
		err                                   error
	}{
		{"acme", "k1", "fast", "ci", "ci-model", "rule", nil},       // both match: lowest precedence wins
		{"acme", "k1", "slow", "app", "app-key", "rule", nil},       // AND of matchers
		{"acme", "k9", "fast", "rest", "", "team_default", nil},     // unmatched default
		{"beta", "k1", "fast", "beta-app", "beta-any", "rule", nil}, // acme rules never see beta
		{"beta", "k1", "other", "", "", "unmatched", nil},           // no team setting: unattributed
		{"gamma", "k1", "fast", "", "", "unmatched", ErrAttributionUnmatched},
		{"", "k1", "fast", "", "", "unmatched", nil},
	} {
		a, err := p.Resolve(tc.team, tc.key, tc.model)
		if !errors.Is(err, tc.err) || a.Group != tc.group || a.Rule != tc.rule || a.Source != tc.source {
			t.Fatalf("%+v -> %+v %v", tc, a, err)
		}
	}
	// Input order never changes meaning or fingerprint.
	shuffled := attributionPolicyFixture()
	shuffled.Rules[0], shuffled.Rules[2] = shuffled.Rules[2], shuffled.Rules[0]
	shuffled.Groups[0], shuffled.Groups[3] = shuffled.Groups[3], shuffled.Groups[0]
	if AttributionGroupPolicyFingerprint(shuffled) != AttributionGroupPolicyFingerprint(p) {
		t.Fatal("fingerprint depends on order")
	}
	changed := attributionPolicyFixture()
	changed.Rules[1].Precedence = 11
	if AttributionGroupPolicyFingerprint(changed) == AttributionGroupPolicyFingerprint(p) {
		t.Fatal("fingerprint ignores precedence")
	}
}

func TestAttributionValidationRefusesAmbiguity(t *testing.T) {
	cases := map[string]func(*AttributionGroupPolicy){
		"duplicate group":        func(p *AttributionGroupPolicy) { p.Groups = append(p.Groups, p.Groups[0]) },
		"bad kind":               func(p *AttributionGroupPolicy) { p.Groups[0].Kind = "tag" },
		"bad team":               func(p *AttributionGroupPolicy) { p.Groups[0].TeamID = "Bad Team" },
		"control name":           func(p *AttributionGroupPolicy) { p.Groups[0].Name = "a\x01" },
		"unknown group":          func(p *AttributionGroupPolicy) { p.Rules[0].Group = "missing" },
		"same team precedence":   func(p *AttributionGroupPolicy) { p.Rules[1].Precedence = 5 },
		"no matcher":             func(p *AttributionGroupPolicy) { p.Rules[0].KeyIDs, p.Rules[0].Models = nil, nil },
		"zero precedence":        func(p *AttributionGroupPolicy) { p.Rules[0].Precedence = 0 },
		"repeated key":           func(p *AttributionGroupPolicy) { p.Rules[1].KeyIDs = []string{"k1", "k1"} },
		"space model":            func(p *AttributionGroupPolicy) { p.Rules[0].Models = []string{"a b"} },
		"duplicate rule":         func(p *AttributionGroupPolicy) { p.Rules[1].ID = p.Rules[0].ID },
		"foreign default":        func(p *AttributionGroupPolicy) { p.Teams[0].DefaultGroup = "beta-app" },
		"default without mode":   func(p *AttributionGroupPolicy) { p.Teams[1].DefaultGroup = "rest" },
		"unknown unmatched mode": func(p *AttributionGroupPolicy) { p.Teams[1].Unmatched = "drop" },
		"duplicate team":         func(p *AttributionGroupPolicy) { p.Teams = append(p.Teams, p.Teams[0]) },
	}
	for name, mutate := range cases {
		p := attributionPolicyFixture()
		mutate(&p)
		if ValidateAttributionGroupPolicy(p) == nil {
			t.Fatal("accepted", name)
		}
	}
	// Different teams may reuse a precedence.
	p := attributionPolicyFixture()
	if ValidateAttributionGroupPolicy(p) != nil || p.Rules[0].Precedence != p.Rules[2].Precedence {
		t.Fatal("per-team precedence")
	}
}

func TestAttributionCaptureShapeAndQuotaReferences(t *testing.T) {
	for _, ok := range [][4]any{{"", "", int64(0), ""}, {"app", "rr", int64(1), "rule"}, {"app", "", int64(2), "team_default"}, {"", "", int64(3), "unmatched"}} {
		if !ValidAttributionCapture(ok[0].(string), ok[1].(string), ok[2].(int64), ok[3].(string)) {
			t.Fatal("rejected", ok)
		}
	}
	for _, bad := range [][4]any{{"app", "", int64(0), ""}, {"app", "", int64(1), "rule"}, {"", "r", int64(1), "rule"}, {"app", "", int64(1), "unmatched"}, {"", "", int64(1), "team_default"}, {"app", "r", int64(0), "rule"}, {"app", "r", int64(1), "tag"}} {
		if ValidAttributionCapture(bad[0].(string), bad[1].(string), bad[2].(int64), bad[3].(string)) {
			t.Fatal("accepted", bad)
		}
	}
	q := QuotaConfig{Policies: []QuotaPolicy{{ID: "group_cap", Subject: "group", SubjectID: "app", BudgetUSD: "1", BudgetPeriod: "day"}}}
	if err := ValidateQuotaConfig(q); err != nil {
		t.Fatal(err)
	}
	if ValidateQuotaGroupReferences(q, attributionPolicyFixture()) != nil {
		t.Fatal("existing group refused")
	}
	if err := ValidateQuotaGroupReferences(q, AttributionGroupPolicy{}); err == nil || !strings.Contains(err.Error(), "not defined") {
		t.Fatal("missing group accepted", err)
	}
	child := QuotaConfig{Policies: []QuotaPolicy{{ID: "group_cap", Subject: "group", SubjectID: "app", BudgetUSD: "1", BudgetPeriod: "day", Child: &QuotaChildTemplate{Selector: "key", BudgetUSD: "1"}}}}
	if ValidateQuotaConfig(child) == nil {
		t.Fatal("a group is not a per-child template parent")
	}
}
