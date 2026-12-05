package querylang

import "strings"

// Facts are the values of one row, for the in-memory matcher: a request
// as an evaluator rule sees it at capture, or a stored row in a test that
// checks an engine's statement against this reference.
type Facts interface {
	// Fact returns a field's value: a string, a []string (the row matches
	// any of them), a float64 (durations in microseconds), a bool, or nil
	// when the row has none. key is the name of a keyed field.
	Fact(field, key string) any
}

// Relations resolves the parts of an expression that reach beyond one row;
// a Facts that also implements it can match related and resolved terms.
type Relations interface {
	// Related reports whether a related row matches sub.
	Related(rel string, sub *Expr) bool
}

// TopicFacts are a unit's topic assignments, for a Facts that can match a
// topic term: what an evaluator rule reads when a unit is assigned.
type TopicFacts interface {
	// TopicsOf returns, for a facet, the names and IDs of the topics the
	// unit is assigned to (one per map), and whether it is an outlier of
	// some map. assigned is false when the unit has no assignment in the
	// facet at all.
	TopicsOf(facet string) (names, ids []string, outlier, assigned bool)
}

// UnitTopics is one facet's assignments of a unit.
type UnitTopics struct {
	Names, IDs []string
	Outlier    bool
}

// MapFacts is Facts over a map; tags hold the keyed "tag" field, and
// Topics the unit's assignments by facet.
type MapFacts struct {
	Values map[string]any
	Tags   map[string]string
	Topics map[string]UnitTopics
}

// TopicsOf implements TopicFacts.
func (m MapFacts) TopicsOf(facet string) (names, ids []string, outlier, assigned bool) {
	if facet == "" {
		// topic.id: any facet.
		for _, t := range m.Topics {
			ids = append(ids, t.IDs...)
		}
		return nil, ids, false, len(m.Topics) > 0
	}
	t, ok := m.Topics[facet]
	return t.Names, t.IDs, t.Outlier, ok
}

// Fact implements Facts.
func (m MapFacts) Fact(field, key string) any {
	if field == "tag" {
		if v, ok := m.Tags[key]; ok {
			return v
		}
		return nil
	}
	return m.Values[field]
}

// Match reports whether the facts satisfy the expression. A nil
// expression matches everything. It follows the engines' rules exactly:
// text has no value when it is empty, a comparison with a missing number
// is false, and a negation of false is true.
func Match(e *Expr, f Facts) bool {
	if e == nil {
		return true
	}
	switch e.Kind {
	case KindAnd:
		for _, a := range e.Args {
			if !Match(a, f) {
				return false
			}
		}
		return true
	case KindOr:
		for _, a := range e.Args {
			if Match(a, f) {
				return true
			}
		}
		return false
	case KindNot:
		return !Match(e.Args[0], f)
	case KindTrue:
		return true
	case KindTerm:
		return matchTerm(e.Term, f) != e.Term.Negate
	case KindTraces:
		id, _ := f.Fact("trace_id", "").(string)
		return id != "" && contains(e.IDs, id)
	case KindRequests:
		team, _ := f.Fact("team", "").(string)
		id, _ := f.Fact("request_id", "").(string)
		return id != "" && contains(e.ByTeam[team], id)
	case KindRelated:
		if r, ok := f.(Relations); ok {
			return r.Related(e.Rel, e.Sub)
		}
	case KindTopic:
		tf, ok := f.(TopicFacts)
		if !ok {
			return false
		}
		names, ids, outlier, assigned := tf.TopicsOf(e.Topic.Facet)
		switch e.Topic.Mode {
		case TopicNone:
			return !assigned
		case TopicOutlier:
			return outlier
		case TopicAny:
			return len(ids) > 0
		case TopicID:
			return contains(ids, e.Topic.Value)
		case TopicName:
			for _, n := range names {
				if strings.EqualFold(n, e.Topic.Value) || e.Topic.Prefix && len(n) >= len(e.Topic.Value) && strings.EqualFold(n[:len(e.Topic.Value)], e.Topic.Value) {
					return true
				}
			}
		}
		return false
	}
	// An unresolved evaluation or text term matches nothing.
	return false
}

func matchTerm(t Term, f Facts) bool {
	v := f.Fact(t.Field, t.Key)
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		if t.Op == TermExists {
			return true
		}
		return t.Op == TermEq && (t.Value == "true") == x
	case float64:
		switch t.Op {
		case TermExists:
			return true
		case TermEq:
			return x == t.Number
		case TermGT:
			return x > t.Number
		case TermGTE:
			return x >= t.Number
		case TermLT:
			return x < t.Number
		case TermLTE:
			return x <= t.Number
		}
	case string:
		return matchText(t, x)
	case []string:
		for _, s := range x {
			if matchText(t, s) {
				return true
			}
		}
	}
	return false
}

func matchText(t Term, s string) bool {
	switch {
	case t.Op == TermExists:
		return s != ""
	case t.Op != TermEq:
		return false
	case t.Prefix:
		return strings.HasPrefix(s, t.Value)
	}
	return s == t.Value
}
