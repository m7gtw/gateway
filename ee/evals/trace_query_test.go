package evals

import (
	"testing"

	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/querylang"
	"github.com/m7gtw/gateway/internal/store"
)

// The rule form and its translation to the language select the same
// requests (the rules' form translated).
func TestRuleFilterQueryEquivalence(t *testing.T) {
	rules := []store.EvalRule{
		{},
		{Models: []string{"m", "other"}},
		{Filter: store.EvalRuleFilter{Keys: []string{"k1", "k2"}}},
		{Filter: store.EvalRuleFilter{EndUsers: []string{"bob"}, SessionRequired: true}},
		{Filter: store.EvalRuleFilter{Tags: map[string]string{"env": "prod", "app": "*"}}},
		{Models: []string{"m"}, Filter: store.EvalRuleFilter{Tags: map[string]string{"env": "prod"}, Keys: []string{"k1"}, EndUsers: []string{"bob", "alice"}, SessionRequired: true}},
		{Filter: store.EvalRuleFilter{Query: "model:(m OR z*) -tag.env:dev"}},
		{Models: []string{"m"}, Filter: store.EvalRuleFilter{Keys: []string{"k1"}, Query: "end_user:bob OR session:*"}},
	}
	facts := []struct {
		alias string
		f     evaltypes.CaptureFacts
	}{
		{"m", evaltypes.CaptureFacts{KeyID: "k1", EndUser: "bob", Session: "s1", Tags: map[string]string{"env": "prod", "app": "support"}}},
		{"m", evaltypes.CaptureFacts{KeyID: "k2"}},
		{"other", evaltypes.CaptureFacts{KeyID: "k1", EndUser: "alice", Tags: map[string]string{"env": "dev"}}},
		{"zeta", evaltypes.CaptureFacts{KeyID: "k3", Session: "s9", Tags: map[string]string{"app": "x"}}},
		{"x", evaltypes.CaptureFacts{}},
	}
	for i, rule := range rules {
		text := ruleFilterQuery(rule)
		e, err := parseRuleQuery(text)
		if err != nil {
			t.Fatalf("rule %d: %q: %v", i, text, err)
		}
		for j, c := range facts {
			if form, lang := ruleMatches(rule, c.alias, c.f), querylang.Match(e, ruleFacts(c.alias, c.f)); form != lang {
				t.Errorf("rule %d (%q), request %d: the form says %v, the query %v", i, text, j, form, lang)
			}
		}
	}
	// The query narrows the form; a query that stopped parsing matches
	// nothing.
	if ruleMatches(store.EvalRule{Filter: store.EvalRuleFilter{Query: "key:k9"}}, "m", facts[0].f) || !ruleMatches(store.EvalRule{Filter: store.EvalRuleFilter{Query: "key:k1 tag.env:prod"}}, "m", facts[0].f) {
		t.Fatal("query")
	}
	if ruleMatches(store.EvalRule{Filter: store.EvalRuleFilter{Query: "provider:x"}}, "m", facts[0].f) || validRuleFilter(store.EvalRuleFilter{Query: "provider:x"}) || !validRuleFilter(store.EvalRuleFilter{Query: "model:m*"}) {
		t.Fatal("a field outside the rules scope")
	}
}
