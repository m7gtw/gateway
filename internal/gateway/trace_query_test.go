package gateway

import (
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/querylang"
	"github.com/m7gtw/gateway/internal/store"
)

// The reader's side of the query, without storage.

// With trace_query off the explorer reads the first subset of the
// language: the same terms as before, and a refusal that names the feature
// for everything the whole language adds. internal/querylang tests the
// grammar itself.
func TestParseTraceQuery(t *testing.T) {
	all := queryVisibility{Tags: true, Session: true, EndUser: true, Cost: true, Results: true}
	got, err := corekit.ParseTraceQuery(store.TraceScopeTraces, `status:error AND -model:chat* duration>=250ms cost<0.5 trace.errors:2 name:"POST /v1/chat" session:* fell_back:TRUE`, all, false)
	if err != nil {
		t.Fatal(err)
	}
	want := []store.TraceTerm{
		{Field: "status", Op: store.TermEq, Value: "error"},
		{Field: "model", Op: store.TermEq, Value: "chat", Prefix: true, Negate: true},
		{Field: "duration", Op: store.TermGTE, Number: 250000},
		{Field: "cost", Op: store.TermLT, Number: 0.5},
		{Field: "trace.errors", Op: store.TermEq, Number: 2},
		{Field: "name", Op: store.TermEq, Value: "POST /v1/chat"},
		{Field: "session", Op: store.TermExists},
		{Field: "fell_back", Op: store.TermEq, Value: "true"},
	}
	if got.Kind != querylang.KindAnd || len(got.Args) != len(want) {
		t.Fatalf("%+v", got)
	}
	for i := range want {
		if got.Args[i].Kind != querylang.KindTerm || got.Args[i].Term != want[i] {
			t.Fatalf("term %d: %+v, want %+v", i, got.Args[i].Term, want[i])
		}
	}
	// The same query reads the same way with the whole language on.
	full, err := corekit.ParseTraceQuery(store.TraceScopeTraces, got.String(), all, true)
	if err != nil || full.String() != got.String() {
		t.Fatal(full, err)
	}
	for query, part := range map[string]string{
		"status:ok OR status:error": "OR needs the trace_query feature",
		"NOT status:ok":             "NOT needs the trace_query feature",
		"(status:ok)":               "parentheses need the trace_query feature",
		"model:(a OR b)":            "list needs the trace_query feature",
		"duration:[1s TO 2s]":       "range needs the trace_query feature",
		"child.span.kind:tool":      "need the trace_query feature",
		"span.kind:request":         "unknown field", // a span field in the traces scope
		"hello":                     "is not a term",
		"nope:1":                    "unknown field",
	} {
		if _, err := corekit.ParseTraceQuery(store.TraceScopeTraces, query, all, false); err == nil || !strings.Contains(err.Error(), part) {
			t.Fatalf("%q: %v, want %q", query, err, part)
		}
	}
	// A field the reader cannot see on a row is not a filter either, and
	// is not listed among the fields, in either form of the language.
	none := queryVisibility{}
	for _, whole := range []bool{false, true} {
		for _, query := range []string{"session:a", "end_user:a", "cost>1", "evaluation.any.assessment:fail", "trace.failed_evaluations>=1", "refund"} {
			_, err := corekit.ParseTraceQuery(store.TraceScopeTraces, query, none, whole)
			if err == nil || strings.Contains(err.Error(), "session,") || strings.Contains(err.Error(), " cost") {
				t.Fatal(query, err)
			}
		}
		if _, err := corekit.ParseTraceQuery(store.TraceScopeSpans, "tag.env:prod customer.member:x", none, whole); err == nil {
			t.Fatal("hidden span fields filter")
		}
	}
	// A column the request log shows only with its feature is not a filter
	// without it.
	hidden := queryVisibility{Hidden: map[string]bool{"owner": true}}
	if _, err := corekit.ParseTraceQuery(querylang.ScopeLogs, "owner:user:u1", hidden, true); err == nil || strings.Contains(err.Error(), "owner,") {
		t.Fatal(err)
	}
}

// A rule's facts cover the rules scope. Each engine's own tests hold its
// columns against the catalogue (TestQueryColumnsCoverCatalogue in
// internal/store and internal/clickhousestore).
func TestRuleFactsCoverRulesScope(t *testing.T) {
	facts := ruleFacts("m", evaltypes.CaptureFacts{KeyID: "k", EndUser: "u", Session: "s", Tags: map[string]string{"a": "b"}})
	for _, f := range querylang.Fields(querylang.ScopeRules) {
		if f.Name != "tag" && facts.Fact(f.Name, "") == nil {
			t.Errorf("rules: no fact for %s", f.Name)
		}
	}
}

// Both engines read every field of the catalogue, and nothing else.
func TestTraceFieldCatalogue(t *testing.T) {
	seen := map[string]bool{}
	for _, f := range store.TraceFields("") {
		if seen[f.Name] || f.Help == "" || len(f.Scopes) == 0 {
			t.Fatal("field", f)
		}
		seen[f.Name] = true
		if (f.Type == store.FieldEnum) != (len(f.Values) > 0) {
			t.Fatal("enum values", f)
		}
	}
	// A page is 50 rows by default and at most 200, plus the one more row a
	// caller asks for to know whether a page follows (never reset to 50).
	for in, want := range map[int]int{0: 50, -3: 50, 1: 1, 200: 200, 201: 201, 5000: 201} {
		if got := store.ExplorerLimit(in); got != want {
			t.Fatal("limit", in, got, want)
		}
	}
	// A preview's input is the last user message, never the system prompt.
	for input, want := range map[string]string{
		`[{"role":"system","content":"SECRET RULES"},{"role":"user","content":"first"},{"role":"assistant","content":"a"},{"role":"user","content":[{"type":"text","text":"second"},{"type":"withheld","kind":"media"}]}]`: "second",
		`[{"role":"system","content":"SECRET RULES"}]`: "",
		`[]`:       "",
		`not json`: "",
	} {
		if got := corekit.PreviewUserText([]byte(input)); got != want {
			t.Fatalf("preview of %s: %q", input, got)
		}
	}
	for _, scope := range []string{store.TraceScopeTraces, store.TraceScopeSpans} {
		if len(store.FacetFields(scope)) < 6 {
			t.Fatal("facets", scope)
		}
	}
}

func TestTeamPolicyRevision(t *testing.T) {
	a := &config.TeamPolicy{Team: "t", AllowedModels: []string{"m1", "m2"}, Scopes: []string{"route:chat"}}
	same := &config.TeamPolicy{Team: "other", AllowedModels: []string{"m1", "m2"}, Scopes: []string{"route:chat"}}
	if got := teamPolicyRevision(a); len(got) != 16 || got != teamPolicyRevision(same) {
		t.Fatal("a revision is 16 characters over the models and scopes", got)
	}
	for name, p := range map[string]*config.TeamPolicy{
		"a model removed":         {AllowedModels: []string{"m1"}, Scopes: []string{"route:chat"}},
		"a scope added":           {AllowedModels: []string{"m1", "m2"}, Scopes: []string{"route:chat", "route:models"}},
		"a model moved to scopes": {AllowedModels: []string{"m1"}, Scopes: []string{"m2", "route:chat"}},
		"joined names":            {AllowedModels: []string{"m1m2"}, Scopes: []string{"route:chat"}},
		"no policy":               nil,
	} {
		if teamPolicyRevision(p) == teamPolicyRevision(a) {
			t.Fatal("the revision did not change:", name)
		}
	}
}
