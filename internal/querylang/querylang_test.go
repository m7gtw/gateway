package querylang

import (
	"strings"
	"testing"
)

func mustParse(t *testing.T, scope, q string) *Expr {
	t.Helper()
	e, err := Parse(q, Options{Scope: scope, Vis: Everything})
	if err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	return e
}

// The structure of a parsed query, for assertions.
func shape(e *Expr) string {
	if e == nil {
		return "nil"
	}
	switch e.Kind {
	case KindAnd, KindOr:
		parts := make([]string, len(e.Args))
		for i, a := range e.Args {
			parts[i] = shape(a)
		}
		return e.Kind + "(" + strings.Join(parts, ",") + ")"
	case KindNot:
		return "not(" + shape(e.Args[0]) + ")"
	case KindRelated:
		return e.Rel + "{" + shape(e.Sub) + "}"
	case KindTerm:
		return e.Term.text("")
	case KindEval:
		return e.Eval.text()
	case KindText:
		return "text:" + e.Text
	}
	return e.Kind
}

func TestParseStructure(t *testing.T) {
	for _, c := range []struct{ scope, q, want string }{
		{ScopeTraces, "", "nil"},
		{ScopeTraces, "   ", "nil"},
		{ScopeTraces, "status:error", "status:error"},
		// Juxtaposition is AND, and AND binds tighter than OR.
		{ScopeTraces, "status:error model:a OR status:ok model:b", "or(and(status:error,model:a),and(status:ok,model:b))"},
		{ScopeTraces, "status:error AND (model:a or model:b)", "and(status:error,or(model:a,model:b))"},
		{ScopeTraces, "status:error and model:a And origin:app", "and(status:error,model:a,origin:app)"},
		// NOT and - bind to the next primary only.
		{ScopeTraces, "NOT status:error model:a", "and(-status:error,model:a)"},
		{ScopeTraces, "-status:error OR model:a", "or(-status:error,model:a)"},
		{ScopeTraces, "-(status:error model:a)", "not(and(status:error,model:a))"},
		{ScopeTraces, "not not status:error", "status:error"},
		{ScopeTraces, "NOT (status:error OR -model:a)", "not(or(status:error,-model:a))"},
		{ScopeTraces, "((status:error))", "status:error"},
		// Lists, ranges, existence, wildcards.
		{ScopeTraces, `model:(a OR "b c" or d*)`, `or(model:a,model:"b c",model:d*)`},
		{ScopeTraces, "-origin:(app OR shadow)", "not(or(origin:app,origin:shadow))"},
		{ScopeTraces, "duration:[250ms TO 2s]", "and(duration>=250ms,duration<=2s)"},
		{ScopeTraces, "trace.spans:[3 TO *]", "trace.spans>=3"},
		{ScopeTraces, "cost:[* TO 0.5]", "cost<=0.5"},
		{ScopeTraces, "session:* -end_user:*", "and(session:*,-end_user:*)"},
		// Aliases.
		{ScopeSpans, "span.name:x span.status:error", "and(name:x,status:error)"},
		{ScopeTraces, "trace.cost>1 trace.duration<2s", "and(cost>1,duration<2s)"},
		// Span fields in the traces scope ask for a trace with such a span,
		// each on its own; child. terms of one AND are one span.
		{ScopeTraces, "provider:openai canary.side:canary", "and(child{provider:openai},child{canary.side:canary})"},
		{ScopeTraces, "child.span.kind:tool child.span.status:error status:error", "and(child{and(span.kind:tool,status:error)},status:error)"},
		{ScopeTraces, "child.span.kind:tool OR child.span.status:error", "or(child{span.kind:tool},child{status:error})"},
		{ScopeTraces, "-child.span.kind:tool", "not(child{span.kind:tool})"},
		{ScopeSpans, "parent.span.kind:request child.status:error", "and(parent{span.kind:request},child{status:error})"},
		{ScopeLogs, "status:error cache.kind:exact customer.org:acme", "and(status:error,request{cache.kind:exact},request{customer.org:acme})"},
		// Keyed fields.
		{ScopeSpans, "tag.env:prod guardrail.pii.outcome:blocked", "and(tag.env:prod,guardrail.pii.outcome:blocked)"},
		// Evaluation and text terms.
		{ScopeTraces, "fell_back:true -evaluation.helpfulness.assessment:pass", "and(fell_back:true,not(evaluation.helpfulness.assessment:pass))"},
		{ScopeTraces, `feedback.csat.value<3 session:* feedback.tone.value:neutral`, "and(feedback.csat.value<3,session:*,feedback.tone.value:neutral)"},
		{ScopeTraces, `refund "charged twice" status:error`, "and(text:refund,text:charged twice,status:error)"},
		{ScopeLogs, "trace.failed_evaluations>=2", "trace.failed_evaluations>=2"},
		// A result on any span of a trace is the trace's: child. is the
		// same term there.
		{ScopeTraces, "child.evaluation.groundedness.value<0.5 tokens.total>=1000", "and(evaluation.groundedness.value<0.5,tokens.total>=1000)"},
		{ScopeTraces, "evaluation.helpfulness.source:human evaluation.helpfulness.version:2 feedback.csat.submitter:alice", "and(evaluation.helpfulness.source:human,evaluation.helpfulness.version:2,feedback.csat.submitter:alice)"},
		{ScopeRules, "model:(chat OR fast*) tag.env:prod -key:k1 session:*", "and(or(model:chat,model:fast*),tag.env:prod,-key:k1,session:*)"},
	} {
		got := shape(mustParse(t, c.scope, c.q))
		if got != c.want {
			t.Errorf("%s [%s]\n got %s\nwant %s", c.q, c.scope, got, c.want)
		}
	}
}

// Every example of the field table parses in its scope.
func TestFieldTableExamples(t *testing.T) {
	for _, q := range []string{
		"fell_back:true -evaluation.helpfulness.assessment:pass",
		"canary.side:canary evaluation.correct.assessment:fail",
		"cache:hit model:chat-default",
		"child.span.kind:tool child.span.status:error",
		"trace.failed_evaluations>=2",
		"customer.org:acme guardrail.flagged:true",
		"feedback.csat.value<3 session:*",
	} {
		mustParse(t, ScopeTraces, q)
	}
}

func TestParseRefusals(t *testing.T) {
	limited := Visibility{}
	for _, c := range []struct {
		scope, q, part string
		vis            *Visibility
		basic          bool
	}{
		{ScopeTraces, "nope:1", "unknown field", nil, false},
		{ScopeTraces, "status:maybe", "one of: ok, error, unset", nil, false},
		{ScopeTraces, "status:*", "always has a value", nil, false},
		{ScopeTraces, "status>ok", "status:<value>", nil, false},
		{ScopeTraces, "model>3", "is text", nil, false},
		{ScopeTraces, "model:a*b", "trailing *", nil, false},
		{ScopeTraces, `status:"ok"*`, "only a text field takes", nil, false},
		{ScopeTraces, `duration:"1s"*`, "only a text field takes", nil, false},
		{ScopeTraces, `name:""*`, "no value", nil, false},
		{ScopeTraces, "duration>fast", "duration such as", nil, false},
		{ScopeTraces, "cost:-1", "amount in US dollars", nil, false},
		{ScopeTraces, "trace.spans:many", "write a number", nil, false},
		{ScopeTraces, `name:"open`, "not closed", nil, false},
		{ScopeTraces, `name:a"b"c`, "quote the whole value", nil, false},
		{ScopeTraces, "status:", "no value", nil, false},
		{ScopeTraces, "(status:ok", "not closed", nil, false},
		{ScopeTraces, "status:ok)", "no matching (", nil, false},
		{ScopeTraces, "status:ok OR", "term is missing", nil, false},
		{ScopeTraces, "AND status:ok", "nothing before", nil, false},
		{ScopeTraces, "status:ok AND", "nothing after", nil, false},
		{ScopeTraces, "()", "term is missing", nil, false},
		{ScopeTraces, "model:(a b)", "(a OR b)", nil, false},
		{ScopeTraces, "model:(a OR)", "(a OR b)", nil, false},
		{ScopeTraces, "model:(a OR *)", "not a list value", nil, false},
		{ScopeTraces, "model:[a TO b]", "is not a number", nil, false},
		{ScopeTraces, "duration:[2s TO 1s]", "low bound is above", nil, false},
		{ScopeTraces, "duration:[2s 3s]", "[low TO high]", nil, false},
		{ScopeTraces, "duration>[1 TO 2]", "belongs right after field:", nil, false},
		{ScopeTraces, "evaluation.x.assessment:great", "pass, fail or none", nil, false},
		{ScopeTraces, "evaluation.x.value>abc", "takes a number", nil, false},
		{ScopeSpans, "child.evaluation.x.assessment:fail", "takes no child. prefix here", nil, false},
		{ScopeSpans, "parent.evaluation.x.assessment:fail", "takes no parent. prefix here", nil, false},
		{ScopeTraces, "evaluation.x.version:two", "evaluator version", nil, false},
		{ScopeTraces, "evaluation.x.source:*", "takes one value", nil, false},
		{ScopeTraces, "parent.span.kind:tool", "for the spans scope", nil, false},
		{ScopeSpans, "child.parent.name:x", "not both", nil, false},
		{ScopeTraces, "child.child.name:x", "not both", nil, false},
		{ScopeTraces, "ééééééééééééééééééééé:(", "not closed", nil, false},
		{ScopeLogs, "child.span.kind:tool", "for the traces and spans scope", nil, false},
		{ScopeTraces, "child.trace.spans>1", "unknown field", nil, false},
		{ScopeTraces, "x", "2 to 128 bytes", nil, false},
		{ScopeTraces, "foo(bar", "belongs right after field:", nil, false},
		{ScopeRules, "hello", "rule filter takes field:value", nil, false},
		{ScopeRules, "evaluation.x.assessment:fail", "not judged yet", nil, false},
		{ScopeRules, "provider:openai", "unknown field", nil, false},
		// What the reader may not see is refused as a filter.
		{ScopeTraces, "session:s1", "unknown field", &limited, false},
		{ScopeSpans, "tag.env:prod", "unknown field", &limited, false},
		{ScopeTraces, "cost>1", "unknown field", &limited, false},
		{ScopeTraces, "customer.member:m", "unknown field", &limited, false},
		{ScopeTraces, "evaluation.x.assessment:fail", "cannot read here", &limited, false},
		{ScopeTraces, "refund", "captured content", &limited, false},
		{ScopeLogs, "cache.kind:exact", "unknown field", &limited, false},
		// The first subset, while the feature is off.
		{ScopeTraces, "status:ok OR status:error", "OR needs the trace_query feature", nil, true},
		{ScopeTraces, "NOT status:ok", "NOT needs the trace_query feature", nil, true},
		{ScopeTraces, "(status:ok)", "parentheses need the trace_query feature", nil, true},
		{ScopeTraces, "model:(a OR b)", "list needs the trace_query feature", nil, true},
		{ScopeTraces, "duration:[1 TO 2]", "range needs the trace_query feature", nil, true},
		{ScopeTraces, "hello", "is not a term", nil, true},
		{ScopeTraces, "child.span.kind:tool", "need the trace_query feature", nil, true},
		{ScopeTraces, "span.kind:request", "unknown field", nil, true},
	} {
		vis := Everything
		if c.vis != nil {
			vis = *c.vis
		}
		_, err := Parse(c.q, Options{Scope: c.scope, Vis: vis, Basic: c.basic})
		if err == nil || !strings.Contains(err.Error(), c.part) {
			t.Errorf("%s: got %v, want %q", c.q, err, c.part)
		}
		if err != nil && strings.Contains(strings.ToUpper(err.Error()), "SELECT") {
			t.Errorf("%s: the error echoes a statement: %v", c.q, err)
		}
	}
}

func TestBounds(t *testing.T) {
	parse := func(q string) error { _, err := Parse(q, Options{Scope: ScopeTraces, Vis: Everything}); return err }
	if err := parse(strings.Repeat("a", MaxBytes+1)); err == nil || !strings.Contains(err.Error(), "longer than") {
		t.Fatal(err)
	}
	if err := parse(strings.TrimSpace(strings.Repeat("status:ok ", MaxTerms))); err != nil {
		t.Fatal(err)
	}
	if err := parse(strings.Repeat("status:ok ", MaxTerms+1)); err == nil || !strings.Contains(err.Error(), "more than 64 terms") {
		t.Fatal(err)
	}
	// A list counts as its values.
	list := "model:(" + strings.TrimSuffix(strings.Repeat("a OR ", MaxListValues), " OR ") + ")"
	if err := parse(list + " " + list); err != nil {
		t.Fatal(err)
	}
	if err := parse(list + " " + list + " status:ok"); err == nil || !strings.Contains(err.Error(), "more than 64 terms") {
		t.Fatal(err)
	}
	if err := parse("model:(" + strings.TrimSuffix(strings.Repeat("a OR ", MaxListValues+1), " OR ") + ")"); err == nil || !strings.Contains(err.Error(), "at most 32 values") {
		t.Fatal(err)
	}
	if err := parse(strings.Repeat("(", MaxDepth) + "status:ok" + strings.Repeat(")", MaxDepth)); err != nil {
		t.Fatal(err)
	}
	if err := parse(strings.Repeat("(", MaxDepth+1) + "status:ok" + strings.Repeat(")", MaxDepth+1)); err == nil || !strings.Contains(err.Error(), "nests deeper") {
		t.Fatal(err)
	}
	if err := parse(strings.Repeat("-", MaxDepth+1) + "status:ok"); err == nil || !strings.Contains(err.Error(), "nests deeper") {
		t.Fatal(err)
	}
	if err := parse("model:" + strings.Repeat("a", MaxValueBytes+1)); err == nil || !strings.Contains(err.Error(), "longer than 256") {
		t.Fatal(err)
	}
	if err := parse("status:ok\x00"); err == nil || !strings.Contains(err.Error(), "control character") {
		t.Fatal(err)
	}
}

// The canonical form: a list stays a list, a group keeps its parentheses.
func TestCanonicalForm(t *testing.T) {
	for q, want := range map[string]string{
		`status:error   AND (model:a or model:"b c") refund`: `status:error model:(a OR "b c") "refund"`,
		"(status:error OR fell_back:true) -origin:shadow":    "(status:error OR fell_back:true) -origin:shadow",
		"NOT (model:a OR model:b)":                           "NOT model:(a OR b)",
		"trace.spans:(2 OR 3) OR duration>2s":                "trace.spans:2 OR trace.spans:3 OR duration>2s",
		"model:(a OR b) OR model:c":                          "model:(a OR b OR c)",
		"-model:a OR model:b":                                "-model:a OR model:b",
		"child.span.kind:(tool OR cache) status:ok":          "child.span.kind:(tool OR cache) status:ok",
		`name:"POST /v1/chat"* model:"chat"*`:                `name:"POST /v1/chat"* model:chat*`,
		`name:("POST /v1"* OR "GET /v1"*)`:                   `name:("POST /v1"* OR "GET /v1"*)`,
	} {
		if got := mustParse(t, ScopeTraces, q).String(); got != want {
			t.Errorf("%s\n got  %s\n want %s", q, got, want)
		}
	}
}

// A parsed query written back parses to the same structure.
func TestRoundTrip(t *testing.T) {
	for _, c := range []struct{ scope, q string }{
		{ScopeTraces, `status:error (model:a OR model:"b c") -origin:shadow duration>=250ms cost<0.5`},
		{ScopeTraces, `NOT (status:error OR fell_back:true) trace.spans:[2 TO 9]`},
		{ScopeTraces, `name:"POST /v1/chat"* -route:("POST /v1/e"* OR x*)`},
		{ScopeTraces, `child.span.kind:tool child.status:error provider:openai "charged twice"`},
		{ScopeSpans, `parent.span.kind:request tag.env:prod guardrail.pii.outcome:blocked ttfb<1s`},
		{ScopeLogs, `status:error owner:user:u1 http_status:[500 TO 599] cache.kind:exact`},
		{ScopeTraces, `evaluation.any.assessment:fail -feedback.csat.value>=3 feedback.tone.value:neutral trace.failed_evaluations>=1 evaluation.x:*`},
		{ScopeTraces, `evaluation.x.source:human evaluation.x.version:3 feedback.csat.submitter:"a b"`},
		{ScopeRules, `model:(chat OR fast*) -key:k1 session:*`},
		{ScopeTraces, `model:"or" name:"a (b)"`},
	} {
		first := mustParse(t, c.scope, c.q)
		again := mustParse(t, c.scope, first.String())
		if shape(first) != shape(again) {
			t.Errorf("%s\n first %s\n text  %s\n again %s", c.q, shape(first), first.String(), shape(again))
		}
	}
}

func TestMatch(t *testing.T) {
	facts := MapFacts{Values: map[string]any{"model": "chat-default", "key": "k1", "end_user": "bob", "session": "", "duration": 250000.0, "fell_back": true, "models": []string{"a", "b"}}, Tags: map[string]string{"env": "prod"}}
	for q, want := range map[string]bool{
		"":                              true,
		"model:chat-default":            true,
		"model:chat*":                   true,
		`model:"chat-d"*`:               true,
		`model:"chat-d*"`:               false,
		`model:"hat"*`:                  false,
		"model:other":                   false,
		"-model:other":                  true,
		"model:(other OR chat-default)": true,
		"key:k1 end_user:alice":         false,
		"key:k1 (end_user:alice OR tag.env:prod)": true,
		"session:*":                   false,
		"-session:*":                  true,
		"tag.env:*":                   true,
		"tag.app:*":                   false,
		"-tag.app:x":                  true,
		"NOT (key:k1 tag.env:prod)":   false,
		"NOT (key:k2 OR tag.env:dev)": true,
	} {
		e := mustParse(t, ScopeRules, q)
		if got := Match(e, facts); got != want {
			t.Errorf("%s: got %v", q, got)
		}
	}
	// Numbers, booleans, lists and missing values (not rule fields: built
	// by hand).
	gt := TermExpr(Term{Field: "duration", Op: TermGT, Number: 100})
	missing := TermExpr(Term{Field: "cost", Op: TermGT, Number: 0})
	if !Match(gt, facts) || Match(missing, facts) || !Match(Not(missing), facts) || !Match(Or(missing, gt), facts) || Match(And(missing, gt), facts) {
		t.Fatal("numbers")
	}
	if !Match(TermExpr(Term{Field: "fell_back", Op: TermEq, Value: "true"}), facts) || Match(TermExpr(Term{Field: "fell_back", Op: TermEq, Value: "false"}), facts) {
		t.Fatal("bool")
	}
	if !Match(TermExpr(Term{Field: "models", Op: TermEq, Value: "b"}), facts) || Match(TermExpr(Term{Field: "models", Op: TermEq, Value: "c"}), facts) {
		t.Fatal("list")
	}
	// An unresolved evaluation term matches nothing rather than everything.
	if Match(&Expr{Kind: KindEval}, facts) || Match(&Expr{Kind: KindText, Text: "x"}, facts) {
		t.Fatal("unresolved")
	}
}

func TestCatalogue(t *testing.T) {
	seen := map[string]bool{}
	for _, f := range Fields("") {
		if seen[f.Name] || f.Help == "" || len(f.Scopes) == 0 {
			t.Fatalf("%+v", f)
		}
		seen[f.Name] = true
		if (f.Type == FieldEnum) != (len(f.Values) > 0) {
			t.Fatalf("%s: enum values", f.Name)
		}
		if (f.Type == FieldTag) != (f.Pattern != "") {
			t.Fatalf("%s: pattern", f.Name)
		}
	}
	for alias, name := range aliases {
		if !seen[name] || seen[alias] {
			t.Fatalf("alias %s", alias)
		}
	}
	if f, key, ok := FieldOf(ScopeSpans, "guardrail.pii.outcome"); !ok || f.Name != "guardrail.outcome" || key != "pii" {
		t.Fatal(f, key, ok)
	}
	if _, _, ok := FieldOf(ScopeSpans, "guardrail.flagged"); !ok {
		t.Fatal("guardrail.flagged")
	}
	if _, _, ok := FieldOf(ScopeSpans, "tag"); ok {
		t.Fatal("a bare tag is not a field")
	}
}
