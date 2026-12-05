package evals

import (
	"testing"

	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/store"
)

func TestRuleFilterMatches(t *testing.T) {
	facts := evaltypes.CaptureFacts{KeyID: "k1", EndUser: "bob", Session: "s1", Tags: map[string]string{"env": "prod", "app": "support"}}
	for name, c := range map[string]struct {
		rule store.EvalRule
		want bool
	}{
		"empty":            {store.EvalRule{}, true},
		"model":            {store.EvalRule{Models: []string{"other"}}, false},
		"model ok":         {store.EvalRule{Models: []string{"m"}}, true},
		"tag":              {store.EvalRule{Filter: store.EvalRuleFilter{Tags: map[string]string{"env": "prod"}}}, true},
		"tag other value":  {store.EvalRule{Filter: store.EvalRuleFilter{Tags: map[string]string{"env": "dev"}}}, false},
		"tag missing":      {store.EvalRule{Filter: store.EvalRuleFilter{Tags: map[string]string{"team": "x"}}}, false},
		"tag any value":    {store.EvalRule{Filter: store.EvalRuleFilter{Tags: map[string]string{"app": "*"}}}, true},
		"tag any, absent":  {store.EvalRule{Filter: store.EvalRuleFilter{Tags: map[string]string{"team": "*"}}}, false},
		"all tags":         {store.EvalRule{Filter: store.EvalRuleFilter{Tags: map[string]string{"env": "prod", "app": "billing"}}}, false},
		"key":              {store.EvalRule{Filter: store.EvalRuleFilter{Keys: []string{"k2", "k1"}}}, true},
		"other key":        {store.EvalRule{Filter: store.EvalRuleFilter{Keys: []string{"k2"}}}, false},
		"end user":         {store.EvalRule{Filter: store.EvalRuleFilter{EndUsers: []string{"bob"}}}, true},
		"other end user":   {store.EvalRule{Filter: store.EvalRuleFilter{EndUsers: []string{"alice"}}}, false},
		"session":          {store.EvalRule{Filter: store.EvalRuleFilter{SessionRequired: true}}, true},
		"everything holds": {store.EvalRule{Models: []string{"m"}, Filter: store.EvalRuleFilter{Tags: map[string]string{"env": "prod"}, Keys: []string{"k1"}, EndUsers: []string{"bob"}, SessionRequired: true}}, true},
	} {
		if got := ruleMatches(c.rule, "m", facts); got != c.want {
			t.Errorf("%s: got %v", name, got)
		}
	}
	// Without a session, end user or tags, the filters that need them fail.
	bare := evaltypes.CaptureFacts{KeyID: "k1"}
	for _, fl := range []store.EvalRuleFilter{{SessionRequired: true}, {EndUsers: []string{"bob"}}, {Tags: map[string]string{"env": "*"}}} {
		if ruleMatches(store.EvalRule{Filter: fl}, "m", bare) {
			t.Errorf("%+v matched a bare request", fl)
		}
	}
	for _, ok := range []store.EvalRuleFilter{{}, {Tags: map[string]string{"env": "*", "app": "support"}}, {Keys: []string{"k1"}, EndUsers: []string{"bob@example.com"}}} {
		if !validRuleFilter(ok) {
			t.Errorf("valid filter refused: %+v", ok)
		}
	}
	tooMany := map[string]string{}
	for _, n := range []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j", "k", "l", "m", "n", "o", "p", "q", "r", "s", "t", "u", "v", "w", "x", "y", "z"} {
		tooMany[n] = "x"
	}
	keys := make([]string, 51)
	for i := range keys {
		keys[i] = "k"
	}
	for _, bad := range []store.EvalRuleFilter{{Tags: map[string]string{"env": "two words"}}, {Tags: map[string]string{"bad name": "x"}}, {Tags: tooMany}, {Keys: keys}, {EndUsers: []string{""}}} {
		if validRuleFilter(bad) {
			t.Errorf("invalid filter accepted: %+v", bad)
		}
	}
}
