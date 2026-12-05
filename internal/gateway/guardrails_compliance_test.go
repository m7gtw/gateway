package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// The configured guardrails run in the given order over one text;
// masks feed the next one, every guardrail reports its own outcome and the
// provider guardrails are called like on a request.
func TestGuardrailComplianceRunsTheConfiguredStack(t *testing.T) {
	var calls atomic.Int32
	var lastText atomic.Value
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var in struct {
			Texts []string `json:"texts"`
		}
		json.NewDecoder(r.Body).Decode(&in)
		text := strings.Join(in.Texts, " ")
		lastText.Store(text)
		switch {
		case strings.Contains(text, "jailbreak"):
			w.Write([]byte(`{"action":"BLOCKED","blocked_reason":"policy"}`))
		case strings.Contains(text, "down"):
			w.WriteHeader(502)
		default:
			w.Write([]byte(`{"action":"NONE"}`))
		}
	}))
	defer service.Close()
	s, admin := adminFixture(t)
	csrf := strings.Split(admin, ".")[1]
	c := s.config.Load()
	c.Features["guardrails"], c.Features["guardrail_compliance"], c.Features["playground"] = true, true, true
	c.Guardrails = []config.Guardrail{
		{ID: "pii", Name: "PII", Mode: "mask", Detectors: []string{"email"}},
		{ID: "secrets", Name: "Secrets", Mode: "block", Patterns: []config.GuardrailPattern{{Name: "aws", Regex: `AKIA[0-9A-Z]{16}`}}},
		{ID: "vendor", Name: "Vendor", Mode: "block", Provider: &config.GuardrailProvider{Type: "generic_api", Endpoint: service.URL + "/"}},
		{ID: "flaky", Name: "Flaky", Mode: "block", Provider: &config.GuardrailProvider{Type: "generic_api", Endpoint: service.URL + "/", OnError: "allow"}},
	}
	test := func(ids []string, text string) (int, map[string]any) {
		body, _ := json.Marshal(map[string]any{"guardrail_ids": ids, "text": text})
		w := adminProviderRequest(s, "POST", "/api/v1/admin/guardrails/test", admin, csrf, string(body))
		var out map[string]any
		json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, out
	}
	outcomes := func(out map[string]any) string {
		parts := []string{}
		for _, r := range out["results"].([]any) {
			m := r.(map[string]any)
			parts = append(parts, m["id"].(string)+"="+m["outcome"].(string))
		}
		return strings.Join(parts, ",")
	}
	// Clean text passes every guardrail, provider included.
	code, out := test([]string{"pii", "secrets", "vendor"}, "What is our refund policy?")
	if code != 200 || out["verdict"] != "allowed" || outcomes(out) != "pii=allowed,secrets=allowed,vendor=allowed" || out["output"] != "What is our refund policy?" || calls.Load() != 1 {
		t.Fatal(code, out)
	}
	// A mask feeds the next guardrail: the provider never sees the address.
	code, out = test([]string{"pii", "vendor"}, "mail ana@example.com about the jailbreak")
	if out["verdict"] != "blocked" || out["triggered_by"] != "vendor" || outcomes(out) != "pii=masked,vendor=blocked" || out["output"] != nil {
		t.Fatal(code, out)
	}
	if strings.Contains(lastText.Load().(string), "ana@example.com") {
		t.Fatal("masked text reached the provider")
	}
	// Every guardrail reports even after a block; the first block is named.
	_, out = test([]string{"secrets", "vendor"}, "key AKIAIOSFODNN7EXAMPLE and a jailbreak")
	if out["triggered_by"] != "secrets" || outcomes(out) != "secrets=blocked,vendor=blocked" {
		t.Fatal(out)
	}
	// Masked only: the verdict says so and returns the rewritten text.
	_, out = test([]string{"pii"}, "write to bob@example.com")
	if out["verdict"] != "masked" || strings.Contains(out["output"].(string), "bob@example.com") {
		t.Fatal(out)
	}
	// A provider failure follows on_error: allow stays allowed, block blocks.
	_, out = test([]string{"flaky"}, "service down")
	if out["verdict"] != "allowed" || outcomes(out) != "flaky=error" {
		t.Fatal(out)
	}
	_, out = test([]string{"vendor"}, "service down")
	if out["verdict"] != "blocked" || outcomes(out) != "vendor=error" {
		t.Fatal(out)
	}
	// Eleven real guardrails: the cap, not an unknown ID, must refuse them.
	eleven := []string{}
	for i := range 11 {
		id := "extra-" + string(rune('a'+i))
		c.Guardrails = append(c.Guardrails, config.Guardrail{ID: id, Name: id, Mode: "mask", Detectors: []string{"email"}})
		eleven = append(eleven, id)
	}
	if code, _ := test(eleven[:10], "x"); code != 200 {
		t.Fatal("ten guardrails refused", code)
	}
	for _, bad := range []struct {
		ids  []string
		text string
	}{{nil, "x"}, {[]string{"ghost"}, "x"}, {[]string{"pii", "pii"}, "x"}, {[]string{"pii"}, ""}, {[]string{"pii"}, strings.Repeat("x", 8<<10+1)}, {eleven, "x"}} {
		if code, _ := test(bad.ids, bad.text); code != 400 {
			t.Fatalf("%v accepted: %d", bad.ids, code)
		}
	}
	if w := adminProviderRequest(s, "POST", "/api/v1/admin/guardrails/test", admin, "", `{"guardrail_ids":["pii"],"text":"x"}`); w.Code != 403 {
		t.Fatal("no CSRF", w.Code)
	}
	c.Features["guardrail_compliance"] = false
	if code, _ := test([]string{"pii"}, "x"); code != 404 {
		t.Fatal("flag off", code)
	}
}

func TestGuardrailComplianceFlagNeedsGuardrailsAndPlayground(t *testing.T) {
	c := fixture(t, "http://localhost:1/v1").config.Load()
	c.Features["guardrail_compliance"] = true
	if c.Validate() == nil {
		t.Fatal("guardrail_compliance without guardrails")
	}
	c.Features["guardrail_compliance"] = false
}
