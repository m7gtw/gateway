package requestreplay

import (
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/mcpclient"
)

// The replay rule for MCP operations, by the MCP annotations: a read
// always, a tool call only of a tool declared read-only (readOnlyHint
// true) and not declared destructive, with the same annotations when it
// was called, now and, on a reviewed server, in its approved snapshot.
// MCP reads an absent readOnlyHint as false and an absent destructiveHint
// as true; the latter matters only to a tool that is not read-only.
func TestMCPReplayRule(t *testing.T) {
	ro := mcpclient.Hints{ReadOnly: mcpclient.HintTrue}
	roSafe := mcpclient.Hints{ReadOnly: mcpclient.HintTrue, Destructive: mcpclient.HintFalse}
	for _, c := range []struct {
		name string
		op   eehooks.MCPReplayOperation
		want string
	}{
		{"a listing", eehooks.MCPReplayOperation{Server: "s", Method: "tools/list"}, ""},
		{"a resource listing", eehooks.MCPReplayOperation{Server: "s", Method: "resources/list"}, ""},
		{"a resource read", eehooks.MCPReplayOperation{Server: "s", Method: "resources/read", URI: "ui://s/a.html"}, ""},
		{"a read with no address", eehooks.MCPReplayOperation{Server: "s", Method: "resources/read"}, "names no resource"},
		{"a read-only tool", eehooks.MCPReplayOperation{Server: "s", Method: "tools/call", Tool: "t", Annotations: &ro}, ""},
		{"no annotations recorded", eehooks.MCPReplayOperation{Server: "s", Method: "tools/call", Tool: "t"}, "were not recorded"},
		{"no hints", eehooks.MCPReplayOperation{Server: "s", Method: "tools/call", Tool: "t", Annotations: &mcpclient.Hints{}}, "not declared read-only"},
		{"readOnlyHint false", eehooks.MCPReplayOperation{Server: "s", Method: "tools/call", Tool: "t", Annotations: &mcpclient.Hints{ReadOnly: mcpclient.HintFalse, Destructive: mcpclient.HintFalse}}, "not declared read-only"},
		{"destructive", eehooks.MCPReplayOperation{Server: "s", Method: "tools/call", Tool: "t", Annotations: &mcpclient.Hints{ReadOnly: mcpclient.HintTrue, Destructive: mcpclient.HintTrue}}, "declared destructive"},
		{"no tool", eehooks.MCPReplayOperation{Server: "s", Method: "tools/call", Annotations: &ro}, "names no tool"},
		{"arguments kept by size", eehooks.MCPReplayOperation{Server: "s", Method: "tools/call", Tool: "t", Annotations: &ro, OmittedBytes: map[string]int{"content": 20}}, "keep only the size"},
		{"another method", eehooks.MCPReplayOperation{Server: "s", Method: "prompts/get"}, "replay covers"},
	} {
		if got := mcpReplayable(c.op); (c.want == "") != (got == "") || !strings.Contains(got, c.want) {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
	for _, c := range []struct {
		name  string
		check eehooks.MCPReplayCheck
		want  string
	}{
		{"read-only then and now", eehooks.MCPReplayCheck{Captured: ro, Live: ro}, ""},
		{"not read-only then", eehooks.MCPReplayCheck{Live: ro}, "when it was called"},
		{"not read-only now", eehooks.MCPReplayCheck{Captured: ro, Live: mcpclient.Hints{ReadOnly: mcpclient.HintFalse}}, "by its server now"},
		{"destructive now", eehooks.MCPReplayCheck{Captured: ro, Live: mcpclient.Hints{ReadOnly: mcpclient.HintTrue, Destructive: mcpclient.HintTrue}}, "declared destructive"},
		{"changed since", eehooks.MCPReplayCheck{Captured: ro, Live: roSafe}, "changed since it was called"},
		{"reviewed and pinned", eehooks.MCPReplayCheck{Captured: ro, Live: ro, Reviewed: true, Approved: &ro}, ""},
		{"reviewed, not in the snapshot", eehooks.MCPReplayCheck{Captured: ro, Live: ro, Reviewed: true}, "not in the snapshot"},
		{"reviewed without annotations", eehooks.MCPReplayCheck{Captured: ro, Live: ro, Reviewed: true, Approved: &mcpclient.Hints{}}, "review approved"},
		{"drift since the review", eehooks.MCPReplayCheck{Captured: roSafe, Live: roSafe, Reviewed: true, Approved: &ro}, "since its review approved them"},
		{"a boot server ignores a snapshot", eehooks.MCPReplayCheck{Captured: ro, Live: ro, Approved: &mcpclient.Hints{}}, ""},
	} {
		if got := mcpReplayRefusal(c.check); (c.want == "") != (got == "") || !strings.Contains(got, c.want) {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
	if eehooks.MCPReplayRefusal == nil {
		t.Fatal("the module did not set the rule")
	}
	for _, v := range []string{"", strings.Repeat("k", 129), "two words", "tab\t", "é"} {
		if validIdempotencyKey(v) {
			t.Errorf("%q accepted", v)
		}
	}
	for _, v := range []string{"k", strings.Repeat("k", 128), "click-1_~!"} {
		if !validIdempotencyKey(v) {
			t.Errorf("%q refused", v)
		}
	}
}
