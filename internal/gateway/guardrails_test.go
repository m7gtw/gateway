package gateway

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

func TestGuardrailDetectors(t *testing.T) {
	g := config.Guardrail{ID: "pii", Name: "PII", Mode: "mask", Detectors: config.GuardrailDetectors(), Patterns: []config.GuardrailPattern{{Name: "ticket", Regex: `TCK-\d{6}`}}}
	if err := g.Validate(nil); err != nil {
		t.Fatal(err)
	}
	text := "mail ana@example.com cpf 529.982.247-25 bad 111.111.111-11 card 4111 1111 1111 1111 not 4111 1111 1111 1112 key sk-abcdefghijklmnopqrstuvwx ip 10.1.2.3 cnpj 11.222.333/0001-81 ticket TCK-123456 fone +55 11 98765-4321"
	out, hits := g.Scan(text)
	for _, want := range []string{"email", "cpf", "credit_card", "secret_key", "ipv4", "cnpj", "ticket", "phone"} {
		if hits[want] != 1 {
			t.Fatal("detector", want, hits, out)
		}
	}
	for _, leaked := range []string{"ana@example.com", "529.982.247-25", "4111 1111 1111 1111", "sk-abcdef", "TCK-123456"} {
		if strings.Contains(out, leaked) {
			t.Fatal("not masked", leaked, out)
		}
	}
	for _, kept := range []string{"111.111.111-11", "4111 1111 1111 1112"} {
		if !strings.Contains(out, kept) {
			t.Fatal("checksum-invalid value masked", kept, out)
		}
	}
	for name, bad := range map[string]config.Guardrail{
		"mode":         {ID: "a", Name: "A", Mode: "warn", Detectors: []string{"email"}},
		"nothing":      {ID: "a", Name: "A", Mode: "mask"},
		"detector":     {ID: "a", Name: "A", Mode: "mask", Detectors: []string{"ssn"}},
		"backtracking": {ID: "a", Name: "A", Mode: "mask", Patterns: []config.GuardrailPattern{{Name: "x", Regex: `(a+)+\1`}}},
		"empty match":  {ID: "a", Name: "A", Mode: "mask", Patterns: []config.GuardrailPattern{{Name: "x", Regex: `a*`}}},
		"model":        {ID: "a", Name: "A", Mode: "mask", Detectors: []string{"email"}, Models: []string{"missing"}},
	} {
		if bad.Validate(map[string]bool{"public": true}) == nil {
			t.Fatal("accepted", name)
		}
	}
}

func TestGuardrailsOnChatAndManagementPostgres(t *testing.T) {
	var mu sync.Mutex
	var bodies []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(b))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[]}`))
	}))
	defer upstream.Close()
	s, _, admin := ownershipFixture(t, upstream.URL)
	csrf := strings.Split(admin, ".")[1]
	chat := func(content string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"public","messages":[{"role":"system","content":"be brief"},{"role":"user","content":`+content+`}]}`))
		req.Header.Set("Authorization", "Bearer "+testToken)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, req)
		return w
	}
	mask := config.Guardrail{ID: "pii", Name: "PII", Mode: "mask", Detectors: []string{"email", "cpf"}}
	block := config.Guardrail{ID: "secrets", Name: "Secrets", Mode: "block", Detectors: []string{"secret_key"}, Models: []string{"public"}}
	for _, c := range []*config.Config{s.base, s.config.Load()} {
		c.Storage.DatabaseURLEnv = "TEST_OWNERSHIP_DATABASE_URL"
		c.Guardrails = []config.Guardrail{mask, block}
	}
	// Flag off: forwarded untouched.
	if got := chat(`"mail ana@example.com"`); got.Code != 200 || !strings.Contains(bodies[0], "ana@example.com") {
		t.Fatal("flag off", got.Code, bodies)
	}
	for _, c := range []*config.Config{s.base, s.config.Load()} {
		c.Features["guardrails"], c.Features["guardrail_management"] = true, true
	}
	got := chat(`[{"type":"text","text":"mail ana@example.com cpf 529.982.247-25"},{"type":"image_url","image_url":{"url":"https://x.example/a.png"}}]`)
	if got.Code != 200 || got.Header().Get("X-Gateway-Guardrails") != "pii=2" {
		t.Fatal(got.Code, got.Header(), got.Body.String())
	}
	last := bodies[len(bodies)-1]
	if strings.Contains(last, "ana@example.com") || strings.Contains(last, "529.982.247-25") || !strings.Contains(last, "[REDACTED:email]") || !strings.Contains(last, "image_url") || !strings.Contains(last, "be brief") {
		t.Fatal("upstream body", last)
	}
	before := len(bodies)
	blocked := chat(`"use sk-abcdefghijklmnopqrstuvwxyz0123"`)
	if blocked.Code != 400 || !strings.Contains(blocked.Body.String(), "guardrail_blocked") || strings.Contains(blocked.Body.String(), "sk-abc") || len(bodies) != before {
		t.Fatal("block", blocked.Code, blocked.Body.String(), len(bodies))
	}
	// Management: simulate, edit, revert.
	sim := adminProviderRequest(s, "POST", "/api/v1/admin/guardrails/simulate", admin, csrf, `{"guardrail":{"id":"draft","name":"Draft","mode":"mask","detectors":["email"],"patterns":[{"name":"ticket","regex":"TCK-\\d+"}]},"text":"ana@example.com TCK-42"}`)
	if sim.Code != 200 || !strings.Contains(sim.Body.String(), `"output":"[REDACTED:email] [REDACTED:ticket]"`) {
		t.Fatal("simulate", sim.Code, sim.Body.String())
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	version := s.version.Load()
	put := adminProviderRequest(s, "PUT", "/api/v1/admin/guardrails/pii", admin, csrf, `{"version":`+jsonInt(version)+`,"guardrail":{"id":"pii","name":"PII","mode":"block","detectors":["email"],"disabled":false}}`)
	if put.Code != 200 {
		t.Fatal(put.Code, put.Body.String())
	}
	if got := chat(`"mail ana@example.com"`); got.Code != 400 {
		t.Fatal("override not applied", got.Code)
	}
	if bad := adminProviderRequest(s, "PUT", "/api/v1/admin/guardrails/pii", admin, csrf, `{"version":`+jsonInt(s.version.Load())+`,"guardrail":{"id":"pii","name":"PII","mode":"block","patterns":[{"name":"x","regex":"(a+)+\\1"}]}}`); bad.Code != 422 {
		t.Fatal("bad regex", bad.Code)
	}
	// The console sends stages and provider; both must persist through the
	// real API (they were once refused by the field allowlist).
	staged := adminProviderRequest(s, "PUT", "/api/v1/admin/guardrails/out", admin, csrf, `{"version":`+jsonInt(s.version.Load())+`,"guardrail":{"id":"out","name":"Out","mode":"mask","detectors":["email"],"stages":["input","output"],"disabled":false}}`)
	external := adminProviderRequest(s, "PUT", "/api/v1/admin/guardrails/safety", admin, csrf, `{"version":`+jsonInt(s.version.Load())+`,"guardrail":{"id":"safety","name":"Safety","mode":"block","detectors":[],"provider":{"type":"azure_content_safety","endpoint":"https://lab.cognitiveservices.azure.com","categories":["Hate"],"on_error":"allow"},"disabled":true}}`)
	if staged.Code != 200 || external.Code != 200 {
		t.Fatal("stages/provider refused", staged.Code, staged.Body.String(), external.Code, external.Body.String())
	}
	presidio := adminProviderRequest(s, "PUT", "/api/v1/admin/guardrails/presidio", admin, csrf, `{"version":`+jsonInt(s.version.Load())+`,"guardrail":{"id":"presidio","name":"Presidio","mode":"block","detectors":[],"provider":{"type":"presidio","endpoint":"http://presidio-analyzer:3000","entities":["CREDIT_CARD","PERSON"],"language":"en","score_threshold":0.7},"disabled":true}}`)
	if presidio.Code != 200 {
		t.Fatal("presidio provider refused", presidio.Code, presidio.Body.String())
	}
	moderationAlias := config.Model{ID: "mod", Capabilities: []string{"moderations"}, Targets: []config.Target{{Provider: "a", Model: "omni-moderation-latest"}}}
	s.base.Models = append(s.base.Models, moderationAlias)
	if live := s.config.Load(); live != s.base {
		live.Models = append(live.Models, moderationAlias)
	}
	unknown := adminProviderRequest(s, "PUT", "/api/v1/admin/guardrails/moderation", admin, csrf, `{"version":`+jsonInt(s.version.Load())+`,"guardrail":{"id":"moderation","name":"Moderation","mode":"block","detectors":[],"provider":{"type":"moderation","endpoint":"","model":"public"},"disabled":true}}`)
	moderation := adminProviderRequest(s, "PUT", "/api/v1/admin/guardrails/moderation", admin, csrf, `{"version":`+jsonInt(s.version.Load())+`,"guardrail":{"id":"moderation","name":"Moderation","mode":"block","detectors":[],"models":["public"],"provider":{"type":"moderation","endpoint":"","model":"mod","categories":["violence"],"score_threshold":0.4},"disabled":true}}`)
	if unknown.Code < 400 || moderation.Code != 200 {
		t.Fatal("moderation provider", unknown.Code, moderation.Code, moderation.Body.String())
	}
	notBedrock := adminProviderRequest(s, "PUT", "/api/v1/admin/guardrails/bedrock", admin, csrf, `{"version":`+jsonInt(s.version.Load())+`,"guardrail":{"id":"bedrock","name":"Bedrock","mode":"block","detectors":[],"provider":{"type":"bedrock_guardrail","endpoint":"","connection":"a","guardrail_id":"gr1"},"disabled":true}}`)
	if notBedrock.Code < 400 {
		t.Fatal("an openai connection was accepted for a Bedrock guardrail", notBedrock.Code)
	}
	saved := adminGet(s, "/api/v1/admin/guardrails", admin).Body.String()
	generic := adminProviderRequest(s, "PUT", "/api/v1/admin/guardrails/generic", admin, csrf, `{"version":`+jsonInt(s.version.Load())+`,"guardrail":{"id":"generic","name":"Generic","mode":"block","detectors":[],"provider":{"type":"generic_api","endpoint":"http://guard:8080","api_key_env":"GUARD_KEY","params":{"policy":"strict"}},"disabled":true}}`)
	if generic.Code != 200 {
		t.Fatal("generic API refused", generic.Code, generic.Body.String())
	}
	lakera := adminProviderRequest(s, "PUT", "/api/v1/admin/guardrails/lakera", admin, csrf, `{"version":`+jsonInt(s.version.Load())+`,"guardrail":{"id":"lakera","name":"Lakera","mode":"block","detectors":[],"provider":{"type":"lakera_guard","endpoint":"","api_key_env":"LAKERA_API_KEY","project_id":"project-1234"},"disabled":true}}`)
	if lakera.Code != 200 {
		t.Fatal("lakera refused", lakera.Code, lakera.Body.String())
	}
	// A provider guardrail on the output stage with its refusal.
	answers := adminProviderRequest(s, "PUT", "/api/v1/admin/guardrails/answers", admin, csrf, `{"version":`+jsonInt(s.version.Load())+`,"guardrail":{"id":"answers","name":"Answers","mode":"block","detectors":[],"stages":["output"],"refusal":"Withheld.","provider":{"type":"moderation","endpoint":"","model":"mod"},"disabled":true}}`)
	inputRefusal := adminProviderRequest(s, "PUT", "/api/v1/admin/guardrails/answers", admin, csrf, `{"version":`+jsonInt(s.version.Load())+`,"guardrail":{"id":"answers","name":"Answers","mode":"block","detectors":[],"refusal":"Withheld.","provider":{"type":"moderation","endpoint":"","model":"mod"},"disabled":true}}`)
	if answers.Code != 200 || inputRefusal.Code != 422 {
		t.Fatal("output provider guardrail", answers.Code, answers.Body.String(), inputRefusal.Code)
	}
	saved = adminGet(s, "/api/v1/admin/guardrails", admin).Body.String()
	if !strings.Contains(saved, `"stages":["output"],"provider":{"type":"moderation"`) || !strings.Contains(saved, `"refusal":"Withheld."`) {
		t.Fatal("output refusal not persisted", saved)
	}
	if !strings.Contains(saved, `"project_id":"project-1234"`) {
		t.Fatal("lakera project not persisted", saved)
	}
	if !strings.Contains(saved, `"params":{"policy":"strict"}`) {
		t.Fatal("generic params not persisted", saved)
	}
	if !strings.Contains(saved, `"categories":["violence"],"score_threshold":0.4,"model":"mod"`) {
		t.Fatal("moderation not persisted", saved)
	}
	if !strings.Contains(saved, `"stages":["input","output"]`) || !strings.Contains(saved, `"azure_content_safety"`) || !strings.Contains(saved, `"entities":["CREDIT_CARD","PERSON"]`) || !strings.Contains(saved, `"score_threshold":0.7`) {
		t.Fatal("not persisted", saved)
	}
	list := adminGet(s, "/api/v1/admin/guardrails", admin)
	if !strings.Contains(list.Body.String(), `"source":"console"`) || !strings.Contains(list.Body.String(), `"detectors":["cnpj"`) {
		t.Fatal("list", list.Body.String())
	}
	del := adminProviderRequest(s, "DELETE", "/api/v1/admin/guardrails/pii", admin, csrf, `{"version":`+jsonInt(s.version.Load())+`}`)
	if del.Code != 200 {
		t.Fatal(del.Code, del.Body.String())
	}
	if got := chat(`"mail ana@example.com"`); got.Code != 200 || got.Header().Get("X-Gateway-Guardrails") != "pii=1" {
		t.Fatal("revert to YAML mask", got.Code, got.Header())
	}
	for role, want := range map[string][2]bool{"admin": {true, true}, "viewer": {true, false}, "operator": {false, false}} {
		p := consolePermissions(role)
		if p["guardrails:read"] != want[0] || p["guardrails:manage"] != want[1] {
			t.Fatal(role)
		}
	}
}

func TestGuardrailsCoverResponsesAndAnthropicMessages(t *testing.T) {
	s := fixture(t, "http://localhost:12345/v1")
	c := s.config.Load()
	c.Features["guardrails"] = true
	c.Guardrails = []config.Guardrail{{ID: "pii", Name: "PII", Mode: "mask", Detectors: []string{"email"}}}
	run := func(capability, raw string) (map[string]json.RawMessage, *httptest.ResponseRecorder) {
		t.Helper()
		var body map[string]json.RawMessage
		if err := json.Unmarshal([]byte(raw), &body); err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		if !s.applyGuardrails(w, httptest.NewRequest("POST", "/v1/x", nil), "public", capability, body) {
			t.Fatal("unexpected block", w.Body.String())
		}
		return body, w
	}
	for name, tc := range map[string]struct{ capability, raw string }{
		"responses string": {"responses", `{"instructions":"reply to ana@example.com","input":"mail bob@example.com"}`},
		"responses items":  {"responses", `{"input":[{"role":"user","content":[{"type":"input_text","text":"bob@example.com"},{"type":"input_image","image_url":"https://x.example/i.png"}]}]}`},
		"anthropic blocks": {"messages", `{"system":[{"type":"text","text":"ana@example.com"}],"messages":[{"role":"user","content":[{"type":"text","text":"bob@example.com"}]}]}`},
		"anthropic string": {"messages", `{"system":"ana@example.com","messages":[{"role":"user","content":"bob@example.com"}]}`},
	} {
		body, w := run(tc.capability, tc.raw)
		encoded, _ := json.Marshal(body)
		if strings.Contains(string(encoded), "@example.com") || !strings.Contains(string(encoded), "[REDACTED:email]") || w.Header().Get("X-Gateway-Guardrails") == "" {
			t.Fatal(name, string(encoded))
		}
		if name == "responses items" && !strings.Contains(string(encoded), "input_image") {
			t.Fatal("non-text part dropped", string(encoded))
		}
	}
	// Embeddings and other operations are not inspected.
	body, w := run("embeddings", `{"input":"bob@example.com"}`)
	if !strings.Contains(string(body["input"]), "bob@example.com") || w.Header().Get("X-Gateway-Guardrails") != "" {
		t.Fatal("embeddings inspected")
	}
	c.Guardrails[0].Mode = "block"
	var blockBody map[string]json.RawMessage
	json.Unmarshal([]byte(`{"system":"ana@example.com","messages":[]}`), &blockBody)
	w = httptest.NewRecorder()
	if s.applyGuardrails(w, httptest.NewRequest("POST", "/v1/messages", nil), "public", "messages", blockBody) || w.Code != 400 {
		t.Fatal("block on Anthropic system prompt", w.Code)
	}
}

func TestGuardrailAndAlertMetrics(t *testing.T) {
	s := fixture(t, "http://localhost:12345/v1")
	c := s.config.Load()
	c.Features["guardrails"] = true
	c.Guardrails = []config.Guardrail{{ID: "pii", Name: "PII", Mode: "mask", Detectors: []string{"email"}}, {ID: "keys", Name: "Keys", Mode: "block", Detectors: []string{"secret_key"}}}
	var body map[string]json.RawMessage
	json.Unmarshal([]byte(`{"messages":[{"role":"user","content":"a@example.com b@example.com"}]}`), &body)
	s.applyGuardrails(httptest.NewRecorder(), httptest.NewRequest("POST", "/v1/chat/completions", nil), "public", "chat", body)
	json.Unmarshal([]byte(`{"messages":[{"role":"user","content":"sk-abcdefghijklmnopqrstuvwxyz"}]}`), &body)
	s.applyGuardrails(httptest.NewRecorder(), httptest.NewRequest("POST", "/v1/chat/completions", nil), "public", "chat", body)
	s.metrics.AlertDelivery("ops", "delivered")
	w := httptest.NewRecorder()
	s.metrics.ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
	out := w.Body.String()
	for _, want := range []string{`gateway_guardrail_findings_total{guardrail="pii",outcome="masked"} 2`, `gateway_guardrail_findings_total{guardrail="keys",outcome="blocked"} 1`, `gateway_alert_deliveries_total{channel="ops",outcome="delivered"} 1`} {
		if !strings.Contains(out, want) {
			t.Fatal("missing", want, out)
		}
	}
	if strings.Contains(out, "example.com") || strings.Contains(out, "sk-abc") {
		t.Fatal("content leaked into metrics")
	}
}

func TestOutputGuardrailsOnChat(t *testing.T) {
	var answer atomic.Value
	answer.Store(`{"choices":[{"message":{"role":"assistant","content":"write to ana@example.com"}}],"usage":{"prompt_tokens":3,"completion_tokens":5}}`)
	var seen atomic.Value
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		seen.Store(string(b))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(answer.Load().(string)))
	}))
	defer upstream.Close()
	s := fixture(t, upstream.URL)
	c := s.config.Load()
	c.Features["guardrails"] = true
	c.Guardrails = []config.Guardrail{{ID: "pii-out", Name: "PII out", Mode: "mask", Detectors: []string{"email"}, Stages: []string{"output"}}}
	send := func(body string) *httptest.ResponseRecorder {
		return call(s, "POST", "/v1/chat/completions", testToken, body)
	}
	got := send(`{"model":"public","messages":[{"role":"user","content":"my mail is bob@example.com"}]}`)
	if got.Code != 200 || strings.Contains(got.Body.String(), "ana@example.com") || !strings.Contains(got.Body.String(), "[REDACTED:email]") || got.Header().Get("X-Gateway-Guardrails-Output") != "pii-out=1" {
		t.Fatal(got.Code, got.Header(), got.Body.String())
	}
	if !strings.Contains(seen.Load().(string), "bob@example.com") {
		t.Fatal("output-only guardrail touched the request")
	}
	c.Guardrails[0].Mode = "block"
	got = send(`{"model":"public","messages":[{"role":"user","content":"hi"}]}`)
	if got.Code != 502 || !strings.Contains(got.Body.String(), "guardrail_blocked_output") || strings.Contains(got.Body.String(), "ana@example.com") {
		t.Fatal("block", got.Code, got.Body.String())
	}
	// Clean answers pass unchanged.
	answer.Store(`{"choices":[{"message":{"role":"assistant","content":"all clear"}}]}`)
	if got := send(`{"model":"public","messages":[{"role":"user","content":"hi"}]}`); got.Code != 200 || !strings.Contains(got.Body.String(), "all clear") {
		t.Fatal("clean", got.Code, got.Body.String())
	}
	// An answer the guardrail cannot parse is refused, not passed through.
	answer.Store(`not json`)
	if got := send(`{"model":"public","messages":[{"role":"user","content":"hi"}]}`); got.Code != 502 || !strings.Contains(got.Body.String(), "guardrail_output_unavailable") {
		t.Fatal("unparseable", got.Code, got.Body.String())
	}
	bad := config.Guardrail{ID: "x", Name: "X", Mode: "mask", Detectors: []string{"email"}, Stages: []string{"after"}}
	if bad.Validate(nil) == nil {
		t.Fatal("unknown stage accepted")
	}
}

func TestOutputGuardrailsForMessagesAndResponses(t *testing.T) {
	mask := []config.Guardrail{{ID: "pii", Name: "PII", Mode: "mask", Detectors: []string{"email"}, Stages: []string{"output"}}}
	for capability, body := range map[string]string{
		"messages":  `{"id":"m","content":[{"type":"text","text":"mail ana@example.com"},{"type":"tool_use","id":"t","name":"x","input":{}}],"usage":{"input_tokens":1,"output_tokens":2}}`,
		"responses": `{"id":"r","output":[{"type":"reasoning","summary":[]},{"type":"message","role":"assistant","content":[{"type":"output_text","text":"mail ana@example.com"}]}]}`,
	} {
		out, blocked, total, ok := scanAnswer(mask, capability, []byte(body))
		if !ok || blocked != "" || total["pii"] != 1 || strings.Contains(string(out), "ana@example.com") || !strings.Contains(string(out), "[REDACTED:email]") {
			t.Fatal(capability, ok, blocked, total, string(out))
		}
		if capability == "messages" && !strings.Contains(string(out), "tool_use") {
			t.Fatal("non-text block dropped", string(out))
		}
		block := []config.Guardrail{{ID: "pii", Name: "PII", Mode: "block", Detectors: []string{"email"}, Stages: []string{"output"}}}
		if _, blocked, _, ok := scanAnswer(block, capability, []byte(body)); !ok || blocked != "pii" {
			t.Fatal("block", capability, blocked, ok)
		}
	}
	for capability, body := range map[string]string{"messages": `{"id":"m"}`, "responses": `{"output":"text"}`} {
		if _, _, _, ok := scanAnswer(mask, capability, []byte(body)); ok {
			t.Fatal("unexpected shape accepted", capability)
		}
	}
}

func TestOutputGuardrailOnResponsesRoute(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"r","object":"response","output":[{"type":"message","content":[{"type":"output_text","text":"call ana@example.com"}]}],"usage":{"input_tokens":2,"output_tokens":3}}`))
	}))
	defer upstream.Close()
	s := fixture(t, upstream.URL)
	c := s.config.Load()
	c.Features["openai_responses"], c.Features["guardrails"] = true, true
	c.Models[0].Capabilities = append(c.Models[0].Capabilities, "responses")
	c.Keys[0].Scopes = []string{"route:*"}
	c.Guardrails = []config.Guardrail{{ID: "pii", Name: "PII", Mode: "mask", Detectors: []string{"email"}, Stages: []string{"output"}}}
	req := httptest.NewRequest("POST", "/v1/responses", strings.NewReader(`{"model":"public","input":"hi","store":false}`))
	req.Header.Set("Authorization", "Bearer "+testToken)
	req.Header.Set("Content-Type", "application/json")
	got := httptest.NewRecorder()
	s.Handler().ServeHTTP(got, req)
	if got.Code != 200 || strings.Contains(got.Body.String(), "ana@example.com") || got.Header().Get("X-Gateway-Guardrails-Output") != "pii=1" {
		t.Fatal(got.Code, got.Header(), got.Body.String())
	}
}

func TestPolicyFailureModeDispatchKeepsFailClosedDefault(t *testing.T) {
	var calls atomic.Int32
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1); w.WriteHeader(502) }))
	defer service.Close()
	s, admin := adminFixture(t)
	csrf := strings.Split(admin, ".")[1]
	c := s.config.Load()
	c.Features["guardrails"] = true
	c.Features["guardrail_compliance"] = true
	c.Features["playground"] = true
	for _, mode := range []string{"", "block", "allow"} {
		c.Guardrails = []config.Guardrail{{ID: "check", Name: "Check", Mode: "block", Provider: &config.GuardrailProvider{Type: "generic_api", Endpoint: service.URL, OnError: mode}}}
		w := adminProviderRequest(s, "POST", "/api/v1/admin/guardrails/test", admin, csrf, `{"guardrail_ids":["check"],"text":"synthetic"}`)
		var out struct {
			Verdict string `json:"verdict"`
		}
		json.Unmarshal(w.Body.Bytes(), &out)
		expected := "blocked"
		if mode == "allow" {
			expected = "allowed"
		}
		if w.Code != 200 || out.Verdict != expected {
			t.Fatal("failure dispatch", mode, w.Code, out.Verdict)
		}
	}
	if calls.Load() != 3 {
		t.Fatal("controlled service not called", calls.Load())
	}
}

// applyGuardrails covers the request text of Chat Completions (messages),
// Anthropic Messages (system and messages) and OpenAI Responses
// (instructions and input). Other operations are not inspected.
func (s *Server) applyGuardrails(w http.ResponseWriter, r *http.Request, alias, capability string, body map[string]json.RawMessage) bool {
	return s.applyInputGuardrails(w, r, []string{alias}, capability, body, nil)
}

// scanAnswer inspects the answer text of each supported non-streaming
// operation: chat choices[].message.content, Anthropic content[] text blocks
// and Responses output[].content[] output_text parts. It returns the body to
// send, the blocking guardrail (if any) and finding counts. Unparseable
// bodies are returned unchanged with ok false: the guardrail cannot vouch for
// them, so the caller refuses them when any output guardrail is active.
func scanAnswer(active []config.Guardrail, capability string, body []byte) ([]byte, string, map[string]int, bool) {
	out, blocked, total, _, ok := scanAnswerMonitored(active, capability, body)
	return out, blocked, total, ok
}
