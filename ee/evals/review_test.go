package evals

import (
	"context"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/consolesession"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/store"
)

// The final value of a field from the finished reviews of an item.
func TestReviewFinals(t *testing.T) {
	num := func(v float64) *float64 { return &v }
	review := func(reviewer string, answers ...store.ReviewAnswer) store.QueueReview {
		return store.QueueReview{Reviewer: reviewer, Status: "completed", Answers: answers}
	}
	b := func(v float64) store.ReviewAnswer {
		return store.ReviewAnswer{Name: "ok", DataType: "boolean", Value: num(v)}
	}
	c := func(v string) store.ReviewAnswer {
		return store.ReviewAnswer{Name: "tone", DataType: "categorical", StringValue: v}
	}
	n := func(v float64) store.ReviewAnswer {
		return store.ReviewAnswer{Name: "grade", DataType: "numeric", Value: num(v)}
	}
	x := func(v string) store.ReviewAnswer {
		return store.ReviewAnswer{Name: "note", DataType: "text", StringValue: v}
	}
	names := []string{"ok", "tone", "grade", "note", "unanswered"}
	for _, tc := range []struct {
		name    string
		reviews []store.QueueReview
		want    map[string]string
		value   map[string]float64
	}{
		{"unanimous", []store.QueueReview{review("a", b(1), c("good"), n(4), x("fine")), review("b", b(1), c("good"), n(4))}, map[string]string{"ok": "agreed", "tone": "agreed", "grade": "agreed", "note": "listed"}, map[string]float64{"ok": 1, "grade": 4}},
		{"a tie has no value", []store.QueueReview{review("a", b(1), c("good"), n(4), x("one")), review("b", b(0), c("bad"), n(2), x("two"))}, map[string]string{"ok": "tie", "tone": "tie", "grade": "mean", "note": "listed"}, map[string]float64{"grade": 3}},
		{"more than half", []store.QueueReview{review("a", b(1), c("good")), review("b", b(0), c("good")), review("c", b(1), c("bad"))}, map[string]string{"ok": "majority", "tone": "majority"}, map[string]float64{"ok": 1}},
		{"half is not a majority", []store.QueueReview{review("a", c("good")), review("b", c("good")), review("c", c("bad")), review("d", c("bad"))}, map[string]string{"tone": "tie"}, nil},
		{"an unfinished review does not count", []store.QueueReview{review("a", b(1)), {Reviewer: "b", Status: "in_progress", Answers: []store.ReviewAnswer{b(0)}}}, map[string]string{"ok": "agreed"}, map[string]float64{"ok": 1}},
	} {
		got := reviewFinals(names, tc.reviews, nil)
		if len(got) != len(tc.want) {
			t.Fatalf("%s: %+v", tc.name, got)
		}
		for name, state := range tc.want {
			f := got[name]
			if f.State != state || f.Disagreement != (state == "tie" || state == "majority" || state == "mean") {
				t.Fatalf("%s: %s is %+v, want %s", tc.name, name, f, state)
			}
			if want, ok := tc.value[name]; ok && (f.Value == nil || *f.Value != want) {
				t.Fatalf("%s: %s = %v, want %v", tc.name, name, f.Value, want)
			}
			if state == "tie" && (f.Value != nil || f.StringValue != "") {
				t.Fatalf("%s: a tie carries a value: %+v", tc.name, f)
			}
		}
	}
	// A value a person settled survives a recomputation.
	prior := map[string]store.QueueFinal{"ok": {State: "resolved", Value: num(1), Disagreement: true}}
	if got := reviewFinals(names, []store.QueueReview{review("a", b(1)), review("b", b(0))}, prior); got["ok"].State != "resolved" {
		t.Fatalf("a settled value was recomputed: %+v", got["ok"])
	}
}

// An automation has no reader: its query never searches captured text,
// wherever the text sits in it, and names every other kind of term.
func TestAutomationQueryRefusesText(t *testing.T) {
	for _, q := range []string{"refund", `"two words"`, "status:error refund", "-refund", "NOT refund", "(refund OR status:error)", "status:error (model:a OR (refund))"} {
		if _, err := parseAutomationQuery("traces", q); err == nil || !strings.Contains(err.Error(), "no reader") {
			t.Fatalf("%q: %v", q, err)
		}
	}
	for scope, queries := range map[string][]string{
		"traces": {"", "status:error", "fell_back:true tag.env:prod", "evaluation.helpful.assessment:fail", "child.status:error", "model:(a OR b) -cache:hit", "customer.org:acme duration>2s"},
		"spans":  {"span.kind:tool status:error", "parent.status:error", "provider:openai tokens.total>100"},
	} {
		for _, q := range queries {
			if _, err := parseAutomationQuery(scope, q); err != nil {
				t.Fatalf("%s %q: %v", scope, q, err)
			}
		}
	}
	if _, err := parseAutomationQuery("traces", "child.refund"); err == nil {
		t.Fatal("a bare word behind child. was read as a term")
	}
}

// Who may annotate a queue: the team's administrator on an open queue, the
// people a queue names, and never a role or a ceiling without
// reviews:annotate.
func TestMayAnnotateQueue(t *testing.T) {
	c := &config.Config{Features: map[string]bool{"evals": true, evaltypes.ReviewMultiFlag: true}}
	s := moduleOn(t, c, nil)
	open := store.AnnotationQueue{TeamID: "t1"}
	assigned := store.AnnotationQueue{TeamID: "t1", Assignees: []string{"u-member", "u-outside", "u-ceiling"}}
	for _, tc := range []struct {
		name    string
		session consolesession.Session
		queue   store.AnnotationQueue
		want    bool
	}{
		{"a team administrator, open queue", consolesession.Session{Role: "team_admin", UserID: "u-admin", TeamIDs: []string{"t1"}}, open, true},
		{"a member, open queue", consolesession.Session{Role: "user", UserID: "u-member", TeamIDs: []string{"t1"}}, open, false},
		{"a member named on the queue", consolesession.Session{Role: "user", UserID: "u-member", TeamIDs: []string{"t1"}}, assigned, true},
		{"a named person of another team", consolesession.Session{Role: "user", UserID: "u-outside", TeamIDs: []string{"t2"}}, assigned, false},
		{"a team administrator not named", consolesession.Session{Role: "team_admin", UserID: "u-admin", TeamIDs: []string{"t1"}}, assigned, false},
		{"the administrator, not named", consolesession.Session{Role: "admin", UserID: "root"}, assigned, true},
		{"a read-only member named", consolesession.Session{Role: "team_viewer", UserID: "u-member", TeamIDs: []string{"t1"}}, assigned, false},
		{"the read-only role", consolesession.Session{Role: "viewer", UserID: "u-member"}, open, false},
		{"a ceiling that withholds reviews:annotate", consolesession.Session{Role: "user", UserID: "u-ceiling", TeamIDs: []string{"t1"}, CustomRoleID: "r", CustomPermissions: []string{"evals:read"}}, assigned, false},
		{"a ceiling that keeps it", consolesession.Session{Role: "user", UserID: "u-ceiling", TeamIDs: []string{"t1"}, CustomRoleID: "r", CustomPermissions: []string{"evals:read", evaltypes.PermReviewAnnotate}}, assigned, true},
	} {
		if got := s.mayAnnotateQueue(context.Background(), c, tc.session, tc.queue); got != tc.want {
			t.Fatalf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}
