package gateway

import (
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// Sixth adversarial round: the host checks of V-402 and the hosted-item
// and prompt refusals of V-403.

// Held: first-party hosts only, never a look-alike or a path trick; Vertex
// and Bedrock rely on validation holding the host, which it does.
func TestValidatorImageValuationHostLookalikes(t *testing.T) {
	for base, want := range map[string]bool{
		"https://api.anthropic.com":                   true,
		"https://api.anthropic.com/v1":                true,
		"https://api.anthropic.com.evil.example":      false,
		"https://api.anthropic.com@evil.example/v1":   false,
		"https://evil.example/api.anthropic.com/v1":   false,
		"https://api.anthropic.com/v1/../proxy":       false,
		"https://API.anthropic.com/v1":                false,
		"https://api.anthropic.com:8443/v1":           false,
		"https://api.anthropic.com/v1?x=1":            false,
		"https://api.anthropic.com/anthropic/v1":      false,
		"https://api.anthropic.com.":                  false,
		"https://api.anthropic.com/v1%2f..%2fproxy":   false,
		"https://xn--api-anthropic-com.example/v1":    false,
		"http://api.anthropic.com/v1":                 false,
		"https://api-anthropic.com/v1":                false,
		"https://api.anthropic.com\\@evil.example/v1": false,
	} {
		p := config.Provider{Protocol: "anthropic", BaseURL: base}
		if got := valuationImagesAsInput(&p, "claude-x"); got != want {
			t.Errorf("anthropic %q: %v", base, got)
		}
	}
	for base, want := range map[string]bool{
		"https://generativelanguage.googleapis.com":        true,
		"https://generativelanguage.googleapis.com/v1beta": true,
		"https://generativelanguage.googleapis.com.evil":   false,
		"https://evil.example/v1beta":                      false,
		"https://generativelanguage.googleapis.com/proxy":  false,
	} {
		p := config.Provider{Protocol: "gemini", BaseURL: base}
		if got := valuationImagesAsInput(&p, "gemini-3-pro"); got != want {
			t.Errorf("gemini %q: %v", base, got)
		}
	}
	// A Vertex publisher path on another host is refused by validation, so
	// VertexGemini cannot be borrowed by a look-alike.
	for _, base := range []string{
		"https://evil.example/v1/projects/p-123456/locations/us-central1/publishers/google",
		"https://us-central1-aiplatform.googleapis.com.evil.example/v1/projects/p-123456/locations/us-central1/publishers/google",
		"https://europe-west4-aiplatform.googleapis.com/v1/projects/p-123456/locations/us-central1/publishers/google",
	} {
		c := &config.Config{Version: 1, Providers: []config.Provider{{ID: "vx", Protocol: "gemini", BaseURL: base, Auth: &config.ProviderAuth{Type: "gcp_adc"}}}}
		if c.Validate() == nil {
			t.Errorf("vertex look-alike %q validated", base)
		}
	}
	// Bedrock: a custom endpoint is never trusted; without it validation
	// holds the official host.
	custom := config.Provider{Protocol: "bedrock", CustomEndpoint: true, BaseURL: "https://proxy.example"}
	if valuationImagesAsInput(&custom, "anthropic.claude-sonnet-4-5") {
		t.Error("bedrock custom endpoint trusted")
	}
	c := &config.Config{Version: 1, Providers: []config.Provider{{ID: "b", Protocol: "bedrock", BaseURL: "https://bedrock-runtime.us-east-1.amazonaws.com.evil.example"}}}
	if c.Validate() == nil {
		t.Error("bedrock look-alike host validated without custom_endpoint")
	}
}

// Held: hosted items are refused in answers and requests; the client's
// own items are not, apart from client-run tool families the profile does
// not cover anyway.
func TestValidatorHostedItemMatching(t *testing.T) {
	for kind, hosted := range map[string]bool{
		"function_call":                          false,
		"function_call_output":                   false,
		"message":                                false,
		"reasoning":                              false,
		"tool_use":                               false,
		"tool_result":                            false,
		"text":                                   false,
		"output_text":                            false,
		"input_text":                             false,
		"item_reference":                         false,
		"web_search_call":                        true,
		"file_search_call":                       true,
		"code_interpreter_call":                  true,
		"image_generation_call":                  true,
		"mcp_call":                               true,
		"mcp_list_tools":                         true,
		"mcp_approval_request":                   true,
		"server_tool_use":                        true,
		"web_search_tool_result":                 true,
		"web_fetch_tool_result":                  true,
		"code_execution_tool_result":             true,
		"bash_code_execution_tool_result":        true,
		"text_editor_code_execution_tool_result": true,
		"mcp_tool_use":                           true,
		"mcp_tool_result":                        true,
	} {
		if got := valuationHostedItem(kind); got != hosted {
			t.Errorf("%s: hosted %v", kind, got)
		}
	}
	// A legitimate function-tool turn still values, request and answer.
	request := `{"model":"m","input":[{"role":"user","content":"Weather?"},{"type":"function_call","call_id":"c","name":"weather","arguments":"{}"},{"type":"function_call_output","call_id":"c","output":"Sunny"}],"tools":[{"type":"function","name":"weather","parameters":{"type":"object","properties":{"type":{"type":"string","enum":["phone_call","video_call"]}}}}]}`
	if reason := valuationRequestProfile("responses", []byte(request), false); reason != "" {
		t.Errorf("function-tool request: %q", reason)
	}
	// A structured-output schema whose values merely end in _call is text.
	schema := `{"model":"m","input":"x","text":{"format":{"type":"json_schema","name":"n","schema":{"type":"object","properties":{"kind":{"type":"string","enum":["phone_call"],"default":"phone_call"}}}}}}`
	if reason := valuationRequestProfile("responses", []byte(schema), false); reason != "" {
		t.Errorf("schema with _call values: %q", reason)
	}
	messages := `{"model":"m","max_tokens":8,"messages":[{"role":"user","content":"x"},{"role":"assistant","content":[{"type":"tool_use","id":"t","name":"f","input":{}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"t","content":"ok"}]}],"tools":[{"name":"f","input_schema":{"type":"object"}}]}`
	if reason := valuationRequestProfile("messages", []byte(messages), false); reason != "" {
		t.Errorf("client tool loop on Messages: %q", reason)
	}
}

// Held: a Responses stored prompt is refused, a null prompt is not, and
// the other routes are unaffected by a "prompt" field.
func TestValidatorPromptRefusal(t *testing.T) {
	for body, valued := range map[string]bool{
		`{"model":"m","input":"x","prompt":{"id":"pmpt_1"}}`:               false,
		`{"model":"m","input":"x","prompt":{"id":"pmpt_1","version":"2"}}`: false,
		`{"model":"m","input":"x","prompt":"pmpt_1"}`:                      false,
		`{"model":"m","input":"x","prompt":null}`:                          true,
		`{"model":"m","input":"x"}`:                                        true,
	} {
		if got := valuationRequestProfile("responses", []byte(body), false) == ""; got != valued {
			t.Errorf("%s: valued %v", body, got)
		}
	}
}
