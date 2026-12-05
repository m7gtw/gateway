package querylang

import (
	"strings"
	"testing"
)

func TestTopicTerms(t *testing.T) {
	vis := Visibility{Topics: true, Session: true, Tags: true}
	for q, want := range map[string]TopicTerm{
		`topic.intent:"Export Data"`:    {Facet: "intent", Mode: TopicName, Value: "Export Data"},
		`topic.intent:Refunds`:          {Facet: "intent", Mode: TopicName, Value: "Refunds"},
		`topic.intent:"Export"*`:        {Facet: "intent", Mode: TopicName, Value: "Export", Prefix: true},
		`topic.issues:outlier`:          {Facet: "issues", Mode: TopicOutlier},
		`topic.issues:none`:             {Facet: "issues", Mode: TopicNone},
		`topic.issues:"none"`:           {Facet: "issues", Mode: TopicName, Value: "none"},
		`topic.sentiment:*`:             {Facet: "sentiment", Mode: TopicAny},
		`topic.id:tp_0123abcd`:          {Mode: TopicID, Value: "tp_0123abcd"},
		`topic.my_facet:"Plan Changes"`: {Facet: "my_facet", Mode: TopicName, Value: "Plan Changes"},
	} {
		for _, scope := range []string{ScopeTraces, ScopeSpans, ScopeRules} {
			e, err := Parse(q, Options{Scope: scope, Vis: vis})
			if err != nil || e.Kind != KindTopic || e.Topic != want {
				t.Fatalf("%s in %s: %+v %v", q, scope, e, err)
			}
			// The canonical form parses back to the same term.
			again, err := Parse(e.String(), Options{Scope: scope, Vis: vis})
			if err != nil || again.Topic != want {
				t.Fatalf("%s written back as %s: %+v %v", q, e.String(), again, err)
			}
		}
	}
	// The first subset of the language takes a topic term too.
	if e, err := Parse(`status:error topic.intent:"Export Data" -topic.issues:none`, Options{Scope: ScopeTraces, Vis: vis, Basic: true}); err != nil || e.Kind != KindAnd || len(e.Args) != 3 || e.Args[2].Kind != KindNot || e.Args[2].Args[0].Topic.Mode != TopicNone {
		t.Fatal("basic", e, err)
	}
	if e, _ := Parse(`topic.intent:"A" OR NOT topic.intent:"B"`, Options{Scope: ScopeTraces, Vis: vis}); e == nil || e.String() != `topic.intent:"A" OR NOT topic.intent:"B"` || strings.Join(e.FieldsUsed(), ",") != "topic" {
		t.Fatal("string", e)
	}
	for q, scope := range map[string]string{
		`topic.intent:"x"`:       ScopeLogs,
		`child.topic.intent:"x"`: ScopeTraces,
		`topic.:x`:               ScopeTraces,
		`topic.intent>3`:         ScopeTraces,
		`topic.intent:(a OR b)`:  ScopeTraces,
		`topic.id:*`:             ScopeTraces,
		`topic.intent:""`:        ScopeTraces,
	} {
		if _, err := Parse(q, Options{Scope: scope, Vis: vis}); err == nil {
			t.Fatal("accepted", q, "in", scope)
		}
	}
	if _, err := Parse(`topic.intent:"x"`, Options{Scope: ScopeTraces, Vis: Visibility{}}); err == nil || !strings.Contains(err.Error(), "Topics") {
		t.Fatal("a reader without Topics wrote a topic term", err)
	}
	if names := FieldNames(ScopeTraces, vis, false); !strings.Contains(strings.Join(names, " "), "topic.<facet>") {
		t.Fatal("field names", names)
	}
	if names := FieldNames(ScopeLogs, vis, false); strings.Contains(strings.Join(names, " "), "topic.") {
		t.Fatal("topic terms offered for the request log")
	}
}

func TestTopicTermsMatchInMemory(t *testing.T) {
	vis := Visibility{Topics: true}
	facts := MapFacts{Values: map[string]any{"model": "chat"}, Topics: map[string]UnitTopics{
		"intent": {Names: []string{"Export Data"}, IDs: []string{"tp_1"}},
		"issues": {Outlier: true},
	}}
	for q, want := range map[string]bool{
		`topic.intent:"export data"`:                true,
		`topic.intent:"Export"*`:                    true,
		`topic.intent:"Refunds"`:                    false,
		`topic.intent:*`:                            true,
		`topic.issues:*`:                            false,
		`topic.issues:outlier`:                      true,
		`topic.intent:outlier`:                      false,
		`topic.sentiment:none`:                      true,
		`topic.intent:none`:                         false,
		`topic.id:tp_1`:                             true,
		`topic.id:tp_2`:                             false,
		`model:chat -topic.intent:"Refunds"`:        true,
		`model:other OR topic.intent:"Export Data"`: true,
	} {
		e, err := Parse(q, Options{Scope: ScopeRules, Vis: vis})
		if err != nil {
			t.Fatal(q, err)
		}
		if got := Match(e, facts); got != want {
			t.Fatalf("%s: %v, want %v", q, got, want)
		}
	}
	// Facts that know no topics never match a topic term.
	e, _ := Parse(`topic.intent:none`, Options{Scope: ScopeRules, Vis: vis})
	if Match(e, struct{ Facts }{MapFacts{}}) {
		t.Fatal("a topic term matched facts that hold no topics")
	}
}
