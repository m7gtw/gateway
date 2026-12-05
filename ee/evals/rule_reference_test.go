package evals

import (
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/querylang"
	"github.com/m7gtw/gateway/internal/store"
)

// ruleMatches applies a rule's models and filter: every condition set must
// hold, and an empty filter matches all captured traffic.
func ruleMatches(rule store.EvalRule, alias string, f evaltypes.CaptureFacts) bool {
	fl := rule.Filter
	if len(rule.Models) > 0 && !corekit.ContainsString(rule.Models, alias) ||
		len(fl.Keys) > 0 && !corekit.ContainsString(fl.Keys, f.KeyID) ||
		len(fl.EndUsers) > 0 && !corekit.ContainsString(fl.EndUsers, f.EndUser) ||
		fl.SessionRequired && f.Session == "" {
		return false
	}
	for name, want := range fl.Tags {
		if got, ok := f.Tags[name]; !ok || want != anyTagValue && got != want {
			return false
		}
	}
	if fl.Query != "" {
		// A stored query that no longer parses matches nothing: a rule
		// never judges more than its filter says.
		e, err := parseRuleQuery(fl.Query)
		// A rule that names a topic waits for the unit's assignment: at
		// capture no topic is known yet, and it matches nothing; when the
		// unit is assigned it is read again with the topics.
		if err != nil || e.Has(querylang.KindTopic) != (f.Topics != nil) || !querylang.Match(e, ruleFacts(alias, f)) {
			return false
		}
	}
	return true
}

// validRuleFilter bounds a filter like the request attributes it reads:
// tag names and values are usage tag tokens, and keys and end users are
// short printable identifiers.
func validRuleFilter(fl store.EvalRuleFilter) bool {
	if len(fl.Tags) > config.MaxUsageTagPairs || len(fl.Keys) > 50 || len(fl.EndUsers) > 50 {
		return false
	}
	for name, value := range fl.Tags {
		if !config.ValidUsageTagToken(name) || value != anyTagValue && !config.ValidUsageTagToken(value) {
			return false
		}
	}
	for _, list := range [][]string{fl.Keys, fl.EndUsers} {
		for _, v := range list {
			if !corekit.ValidEndUser(v) {
				return false
			}
		}
	}
	if fl.Query != "" {
		if _, err := parseRuleQuery(fl.Query); err != nil {
			return false
		}
	}
	return true
}

// ruleFacts are a captured request's facts as the rules scope names them.
func ruleFacts(alias string, f evaltypes.CaptureFacts) querylang.MapFacts {
	return querylang.MapFacts{Values: map[string]any{"model": alias, "key": f.KeyID, "end_user": f.EndUser, "session": f.Session}, Tags: f.Tags, Topics: f.Topics}
}
