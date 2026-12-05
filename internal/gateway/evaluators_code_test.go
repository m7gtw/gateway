package gateway

import (
	"strings"
	"testing"
)

// TestToolsAndToolCallAnswers: {{tools}} reads the request's tools field,
// and an answer of tool calls only is judged as "tool call:" lines in the
// four dialects; an answer with neither is still not judged.
func TestToolsAndToolCallAnswers(t *testing.T) {
	cases := map[string]string{
		"chat":             `{"choices":[{"message":{"content":null,"tool_calls":[{"function":{"name":"lookup_order","arguments":"{\"order\":\"4417\"}"}}]}}]}`,
		"messages":         `{"content":[{"type":"tool_use","name":"lookup_order","input":{"order":"4417"}}]}`,
		"responses":        `{"output":[{"type":"function_call","name":"lookup_order","arguments":"{\"order\":\"4417\"}"}]}`,
		"generate_content": `{"candidates":[{"content":{"parts":[{"functionCall":{"name":"lookup_order","args":{"order":"4417"}}}]}}]}`,
	}
	for op, body := range cases {
		if got := answerToolCalls(op, []byte(body)); got != `tool call: lookup_order({"order":"4417"})` {
			t.Fatal(op, got)
		}
	}
	if got := requestTools([]byte(`{"messages":[],"tools":[{"type":"function","function":{"name":"lookup_order"}}]}`)); !strings.Contains(string(got), "lookup_order") {
		t.Fatal(string(got))
	}
	if requestTools([]byte(`{"messages":[],"tools":[]}`)) != nil || requestTools([]byte(`{"messages":[]}`)) != nil {
		t.Fatal("no tools")
	}
	side := func(dialect, body string) *contentSide { return &contentSide{Dialect: dialect, Body: body} }
	req := `{"messages":[{"role":"user","content":"Where is order 4417?"}],"tools":[{"type":"function","function":{"name":"lookup_order"}}]}`
	got, err := sentViewOf(contentPlain{Sent: side("chat", req), Response: side("", cases["chat"])}, "chat")
	if err != nil || got.Output != `tool call: lookup_order({"order":"4417"})` || !strings.Contains(string(got.Tools), "lookup_order") {
		t.Fatal(err, got.Output, string(got.Tools))
	}
	if _, err := sentViewOf(contentPlain{Sent: side("chat", req), Response: side("", `{"choices":[{"message":{"content":""}}]}`)}, "chat"); err == nil {
		t.Fatal("an answer with neither text nor tool calls was judged")
	}
	// What a judge's prompt and a code evaluator read of it is tested in
	// ee/evals (TestToolsVariable).
}
