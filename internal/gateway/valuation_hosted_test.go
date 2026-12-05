package gateway

import "testing"

// V-403: a hosted call in any item leaves the valuation profile, whatever
// the echoed tools show; a Responses stored prompt may carry hosted tools,
// so a request that names one is not valued.
func TestValuationHostedItemsAndStoredPrompts(t *testing.T) {
	for kind, hosted := range map[string]bool{"web_search_call": true, "code_interpreter_call": true, "mcp_call": true, "mcp_list_tools": true, "server_tool_use": true, "web_search_tool_result": true, "function_call": false, "tool_result": false, "message": false, "tool_use": false} {
		if valuationHostedItem(kind) != hosted {
			t.Errorf("%s: hosted %v", kind, !hosted)
		}
	}
	state := &usageState{valuation: &valuationAttempt{rate: valuationRate(), profile: "messages"}}
	markValuationResponse(state, []byte(`{"id":"m","type":"message","role":"assistant","model":"upstream","content":[{"type":"server_tool_use","id":"s","name":"web_search","input":{"query":"q"}},{"type":"text","text":"Hi"}],"stop_reason":"end_turn","usage":{"input_tokens":10,"output_tokens":5}}`))
	if state.valuation.reason == "" {
		t.Fatal("a Messages server tool use was valued")
	}
	if valuationRequestProfile("responses", []byte(`{"model":"m","prompt":{"id":"pmpt_1"},"input":"hi"}`), false) == "" {
		t.Fatal("a stored prompt reference was valued")
	}
	if valuationRequestProfile("responses", []byte(`{"model":"m","input":"hi"}`), false) != "" {
		t.Fatal("a plain Responses request left the profile")
	}
}
