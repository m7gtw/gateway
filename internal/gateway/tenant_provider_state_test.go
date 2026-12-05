package gateway

import (
	"encoding/json"
	"net/http/httptest"
	"testing"
)

// The multi-tenant refusal of provider-held state named by a
// provider ID, for Messages containers and passthrough bodies; the HTTP
// paths of Responses are covered by TestOrganizationIsolationProviderStatePostgres.
func TestTenantProviderStateRefusalRules(t *testing.T) {
	s := fixture(t, "http://127.0.0.1:1/v1")
	r := httptest.NewRequest("POST", "/v1/messages", nil)
	body := func(raw string) map[string]json.RawMessage {
		var m map[string]json.RawMessage
		if err := json.Unmarshal([]byte(raw), &m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	named := []string{`{"container":"container_globex"}`, `{"container":{"id":"container_globex","skills":[]}}`}
	for _, raw := range named {
		if code, _ := s.tenantProviderStateRefusal(r, "messages", body(raw)); code != "" {
			t.Fatal("single-tenant mode refused", raw)
		}
	}
	c := s.config.Load()
	c.Features["organizations"], c.Features["organization_admins"] = true, true
	for _, raw := range named {
		if code, _ := s.tenantProviderStateRefusal(r, "messages", body(raw)); code != "provider_state_not_isolated" {
			t.Fatal("container ID passed", raw)
		}
	}
	if code, _ := s.tenantProviderStateRefusal(r, "messages", body(`{"container":{"skills":[{"type":"anthropic","skill_id":"pptx"}]}}`)); code != "" {
		t.Fatal("a new container with skills refused")
	}
	for _, v := range []struct {
		profile, suffix, body string
		refused               bool
	}{
		{"responses", "", `{"input":"x"}`, false},
		{"responses", "", `{"input":"x","previous_response_id":"resp_1"}`, true},
		{"responses", "", `{"input":[{"type":"item_reference","id":"msg_1"}]}`, true},
		{"responses", "resp_1", ``, true},
		{"responses", "", "\x1f\x8b compressed", true},
		{"messages", "", `{"container":"container_1"}`, true},
		{"messages", "", `{"messages":[]}`, false},
		{"none", "anything", "opaque", false},
	} {
		code, _ := s.passthroughProviderStateRefusal(r, v.profile, v.suffix, []byte(v.body))
		if (code != "") != v.refused {
			t.Fatal(v.profile, v.suffix, v.body, code)
		}
	}
}

// Regression: an untyped item reference, provider file IDs and Gemini
// cached contexts are refused in multi-tenant mode too, and openai_chat
// and gemini passthrough actions apply the same rule.
func TestTenantProviderStateRefusalCoverage(t *testing.T) {
	s := fixture(t, "http://127.0.0.1:1/v1")
	c := s.config.Load()
	c.Features["organizations"], c.Features["organization_admins"], c.Features["openai_responses"], c.Features["responses_lifecycle"] = true, true, true, true
	r := httptest.NewRequest("POST", "/v1/responses", nil)
	body := func(raw string) map[string]json.RawMessage {
		var m map[string]json.RawMessage
		if err := json.Unmarshal([]byte(raw), &m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	for capability, cases := range map[string]map[string]bool{
		"responses": {
			`{"input":[{"id":"msg_1"}]}`: true,
			`{"input":[{"role":"user","content":[{"type":"input_file","file_id":"file-1"}]}]}`: true,
			`{"input":[{"role":"user","content":"hi"}]}`:                                       false,
			`{"input":"hi","store":false}`:                                                     false,
			`{"input":"hi","tools":[{"type":"code_interpreter","container":{"type":"auto"}}]}`: false,
			`{"input":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"x","annotations":[{"type":"file_citation","file_id":"file-1"}]}]}]}`: false,
			`{"input":[{"type":"reasoning","id":"rs_1","summary":[]}]}`:                                                     true,
			`{"input":[{"type":"function_call_output","call_id":"c","output":[{"type":"input_file","file_id":"file-1"}]}]}`: true,
			`{"input":[{"type":"reasoning","id":"rs_1","summary":[],"encrypted_content":"x"}]}`:                             false,
		},
		"chat": {
			`{"messages":[{"role":"user","content":[{"type":"file","file":{"file_id":"file-1"}}]}]}`:                  true,
			`{"messages":[{"role":"user","content":[{"type":"file","file":{"file_data":"data:x","filename":"a"}}]}]}`: false,
		},
		"messages": {
			`{"messages":[{"role":"user","content":[{"type":"document","source":{"type":"file","file_id":"file_1"}}]}]}`: true,
			`{"messages":[{"role":"user","content":[{"type":"container_upload","file_id":"file_1"}]}]}`:                  true,
			`{"messages":[{"role":"user","content":"hi"}]}`:                                                              false,
			`{"messages":[{"role":"assistant","content":[{"type":"bash_code_execution_tool_result","content":{"type":"bash_code_execution_result","content":[{"type":"bash_code_execution_output","file_id":"file_1"}]}}]}]}`: false,
			`{"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"t","content":[{"type":"document","source":{"type":"file","file_id":"file_1"}}]}]}]}`:                                                 true,
		},
		"generate_content": {
			`{"contents":[],"cachedContent":"cachedContents/1"}`:                                                                      true,
			`{"contents":[{"parts":[{"text":"hi"}]}]}`:                                                                                false,
			`{"contents":[{"parts":[{"fileData":{"fileUri":"files/1","mimeType":"application/pdf"}}]}]}`:                              true,
			`{"contents":[{"parts":[{"text":"hi"}]}],"systemInstruction":{"parts":[{"fileData":{"fileUri":"files/1"}}]}}`:             true,
			`{"contents":[{"parts":[{"functionResponse":{"name":"f","response":{},"parts":[{"fileData":{"fileUri":"files/1"}}]}}]}]}`: true,
		},
	} {
		for raw, refused := range cases {
			if code, _ := s.tenantProviderStateRefusal(r, capability, body(raw)); (code != "") != refused {
				t.Fatal(capability, raw, code)
			}
		}
	}
	for _, v := range []struct {
		profile, suffix, body string
		refused               bool
	}{
		{"chat", "chatcmpl-1", ``, true},
		{"chat", "", `{"messages":[]}`, false},
		{"generate_content", "", `{"cachedContent":"cachedContents/1"}`, true},
		{"generate_content", "", `{"contents":[]}`, false},
	} {
		if code, _ := s.passthroughProviderStateRefusal(r, v.profile, v.suffix, []byte(v.body)); (code != "") != v.refused {
			t.Fatal(v.profile, v.suffix, v.body, code)
		}
	}
}

// An A2A call whose params could be read differently by the agent is
// ambiguous: another case, a Unicode fold (long s) or a repeated member.
func TestA2ACallAmbiguousNames(t *testing.T) {
	for raw, ambiguous := range map[string]bool{
		`{"message":{"taskId":"t1"}}`:             false,
		`{"message":{"task_id":"t1"}}`:            false,
		`{"message":{"TaskId":"t1"}}`:             true,
		`{"message":{"ta\u017fkId":"t1"}}`:        true,
		`{"me\u017f\u017fage":{"taskId":"t1"}}`:   true,
		`{"message":{"taskId":"a","taskId":"b"}}`: true,
	} {
		call := parseA2ACall("message/send", json.RawMessage(raw))
		if call.ambiguous != ambiguous {
			t.Fatal(raw, call.ambiguous)
		}
		if !ambiguous && (len(call.tasks) != 1 || call.tasks[0] != "t1") {
			t.Fatal(raw, call.tasks)
		}
	}
}
