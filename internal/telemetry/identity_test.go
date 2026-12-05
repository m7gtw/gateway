package telemetry

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
)

// Every log record of a request and every exported span carry
// the identity hierarchy (key, principal, team, organization).
func TestIdentityOnLogRecordsAndSpans(t *testing.T) {
	id := &Identity{KeyID: "key-1", Principal: "svc", Team: "team-a", Organization: "org-1"}
	root := NewRoot("")
	root.RequestID, root.Identity = "req-1", id
	child := root.Child()
	if child.Identity != id {
		t.Fatal("a child span shares the request's identity")
	}
	var out bytes.Buffer
	log := slog.New(NewContextHandler(slog.NewJSONHandler(&out, nil)))
	log.InfoContext(ContextWithSpan(context.Background(), child), "step", "team", "explicit")
	var m map[string]any
	if err := json.Unmarshal(out.Bytes(), &m); err != nil {
		t.Fatal(err)
	}
	if m["key_id"] != "key-1" || m["principal"] != "svc" || m["organization_id"] != "org-1" || m["team"] != "explicit" || m["request_id"] != "req-1" {
		t.Fatalf("record %v", m)
	}
	attrs := spanAttributes(Span{Context: child, identity: *child.Identity, RequestID: "req-1", GenAI: &GenAI{Operation: "chat", Params: &RequestParams{Temperature: 0, MaxTokens: 40, Set: ParamTemperature | ParamMaxTokens}}})
	got := map[string]string{}
	for _, a := range attrs {
		v := a.Value.StringValue + a.Value.IntValue
		if a.Value.DoubleValue != nil {
			v = "double"
		}
		got[a.Key] = v
	}
	for k, want := range map[string]string{"gateway.key.id": "key-1", "gateway.principal": "svc", "gateway.team.id": "team-a", "gateway.organization.id": "org-1", "gen_ai.request.temperature": "double", "gen_ai.request.max_tokens": "40"} {
		if got[k] != want {
			t.Fatalf("%s = %q, want %q (%v)", k, got[k], want, got)
		}
	}
	// Outside a request nothing is added.
	out.Reset()
	log.Info("startup")
	if strings.Contains(out.String(), "key_id") {
		t.Fatal(out.String())
	}
}
