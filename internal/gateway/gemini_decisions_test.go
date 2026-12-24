package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/gatewaytest"
)

// The Gemini Decisions API (gemini-decision-1) at POST
// /v1beta/decisions, checked against the documented limits, priced from the
// answer's usage at US$0.10 per million input tokens (output free).

func decisionBody(input, questions string) map[string]json.RawMessage {
	var body map[string]json.RawMessage
	_ = json.Unmarshal([]byte(`{"model":"m","input":`+input+`,"questions":`+questions+`}`), &body)
	return body
}

func manyQuestions(n int) string {
	parts := make([]string, n)
	for i := range parts {
		parts[i] = `"q` + strings.Repeat("x", i%3) + string(rune('a'+i%26)) + `_` + decisionIndex(i) + `":{"type":"noul","instructions":"Is it red?"}`
	}
	return "{" + strings.Join(parts, ",") + "}"
}

func decisionIndex(i int) string {
	raw, _ := json.Marshal(i)
	return string(raw)
}

func options(n int) string {
	parts := make([]string, n)
	for i := range parts {
		parts[i] = `"o` + decisionIndex(i) + `":"option"`
	}
	return "{" + strings.Join(parts, ",") + "}"
}

func levels(n int) string {
	parts := make([]string, n)
	for i := range parts {
		parts[i] = `"level ` + decisionIndex(i) + `"`
	}
	return "[" + strings.Join(parts, ",") + "]"
}

func TestGeminiDecisionValidation(t *testing.T) {
	noul := `{"damaged":{"type":"noul","instructions":"Did the item arrive damaged?"}}`
	for name, tc := range map[string]struct {
		input, questions, want string
	}{
		"text noul":           {`"The mug arrived cracked."`, noul, ""},
		"noul criteria":       {`"x"`, `{"a":{"type":"noul","instructions":"?","criteria":{"true_description":"yes","false_description":"no"}}}`, ""},
		"choice":              {`"x"`, `{"tone":{"type":"choice","instructions":"Tone?","criteria":{"angry":"upset","calm":null}}}`, ""},
		"score":               {`"x"`, `{"urgency":{"type":"score","instructions":[{"type":"text","text":"How urgent?"}],"criteria":["not","somewhat","very"]}}`, ""},
		"blocks":              {`[{"type":"text","text":"Look:"},{"type":"image","data":"iVBORw0=","mime_type":"image/png","resolution":"ultra_high"},{"type":"document","uri":"https://example.org/a.pdf","mime_type":"application/pdf"}]`, noul, ""},
		"1000 questions":      {`"x"`, manyQuestions(1000), ""},
		"1001 questions":      {`"x"`, manyQuestions(1001), "invalid_questions"},
		"no questions":        {`"x"`, `{}`, "invalid_questions"},
		"question list":       {`"x"`, `[{"type":"noul","instructions":"?"}]`, "invalid_questions"},
		"bad key":             {`"x"`, `{"has space":{"type":"noul","instructions":"?"}}`, "invalid_questions"},
		"long key":            {`"x"`, `{"` + strings.Repeat("k", 65) + `":{"type":"noul","instructions":"?"}}`, "invalid_questions"},
		"no instructions":     {`"x"`, `{"a":{"type":"noul"}}`, "invalid_questions"},
		"image instruction":   {`"x"`, `{"a":{"type":"noul","instructions":[{"type":"image","data":"x"}]}}`, "invalid_questions"},
		"unknown type":        {`"x"`, `{"a":{"type":"box","instructions":"?"}}`, "invalid_questions"},
		"255 options":         {`"x"`, `{"a":{"type":"choice","instructions":"?","criteria":` + options(255) + `}}`, ""},
		"256 options":         {`"x"`, `{"a":{"type":"choice","instructions":"?","criteria":` + options(256) + `}}`, "invalid_questions"},
		"one option":          {`"x"`, `{"a":{"type":"choice","instructions":"?","criteria":{"only":"x"}}}`, "invalid_questions"},
		"spaced option":       {`"x"`, `{"a":{"type":"choice","instructions":"?","criteria":{" a":"x","b":"y"}}}`, "invalid_questions"},
		"control option":      {`"x"`, `{"a":{"type":"choice","instructions":"?","criteria":{"a\u0007":"x","b":"y"}}}`, "invalid_questions"},
		"129-char option":     {`"x"`, `{"a":{"type":"choice","instructions":"?","criteria":{"` + strings.Repeat("o", 129) + `":"x","b":"y"}}}`, "invalid_questions"},
		"255 levels":          {`"x"`, `{"a":{"type":"score","instructions":"?","criteria":` + levels(255) + `}}`, ""},
		"256 levels":          {`"x"`, `{"a":{"type":"score","instructions":"?","criteria":` + levels(256) + `}}`, "invalid_questions"},
		"empty level":         {`"x"`, `{"a":{"type":"score","instructions":"?","criteria":["low",""]}}`, "invalid_questions"},
		"noul extra criteria": {`"x"`, `{"a":{"type":"noul","instructions":"?","criteria":{"maybe":"x"}}}`, "invalid_questions"},
		"empty input":         {`""`, noul, "invalid_input"},
		"empty blocks":        {`[]`, noul, "invalid_input"},
		"data and uri":        {`[{"type":"image","data":"x","uri":"https://e.org/a.png","mime_type":"image/png"}]`, noul, "invalid_input"},
		"http uri":            {`[{"type":"image","uri":"http://e.org/a.png","mime_type":"image/png"}]`, noul, "invalid_input"},
		"files api uri":       {`[{"type":"video","uri":"https://generativelanguage.googleapis.com/v1beta/files/abc","mime_type":"video/mp4"}]`, noul, "file_uri_unsupported"},
		"audio resolution":    {`[{"type":"audio","data":"x","mime_type":"audio/wav","resolution":"low"}]`, noul, "invalid_input"},
		"video ultra high":    {`[{"type":"video","data":"x","mime_type":"video/mp4","resolution":"ultra_high"}]`, noul, "invalid_input"},
		"document not pdf":    {`[{"type":"document","data":"x","mime_type":"text/plain"}]`, noul, "invalid_input"},
		"escaped files path":  {`[{"type":"image","uri":"https://generativelanguage.googleapis.com/v1beta/%66iles/OTHER","mime_type":"image/png"}]`, noul, "file_uri_unsupported"},
		"files host dot":      {`[{"type":"image","uri":"https://GenerativeLanguage.googleapis.com./v1beta/files/x","mime_type":"image/png"}]`, noul, "file_uri_unsupported"},
		"public gcs object":   {`[{"type":"image","uri":"https://storage.googleapis.com/generativeai-downloads/images/spill.jpg","mime_type":"image/jpeg"}]`, noul, ""},
	} {
		if got := validGeminiDecision(decisionBody(tc.input, tc.questions)); got != tc.want {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
	body := decisionBody(`"x"`, noul)
	body["stream"] = json.RawMessage("true")
	if validGeminiDecision(body) != "unsupported_parameter" {
		t.Fatal("undocumented field accepted")
	}
}

func TestGeminiDecisionUsage(t *testing.T) {
	ok := map[string]string{
		"documented":   `{"total_input_tokens":100,"input_tokens_by_modality":[{"modality":"text","tokens":100}],"total_output_tokens":0,"total_tokens":100}`,
		"zero details": `{"total_input_tokens":40,"total_cached_tokens":0,"cached_tokens_by_modality":[],"total_thought_tokens":0,"total_tokens":40}`,
	}
	for name, raw := range ok {
		var usage any
		decoder := json.NewDecoder(strings.NewReader(raw))
		decoder.UseNumber()
		_ = decoder.Decode(&usage)
		if tokens, valid := geminiDecisionUsage(usage); !valid || tokens.Output != 0 || tokens.Input == 0 {
			t.Errorf("%s: %+v %t", name, tokens, valid)
		}
	}
	for name, raw := range map[string]string{
		"cached":            `{"total_input_tokens":100,"total_cached_tokens":20,"total_tokens":100}`,
		"thoughts":          `{"total_input_tokens":100,"total_thought_tokens":5,"total_tokens":105}`,
		"bad total":         `{"total_input_tokens":100,"total_tokens":99}`,
		"modality mismatch": `{"total_input_tokens":100,"input_tokens_by_modality":[{"modality":"text","tokens":60}],"total_tokens":100}`,
		"grounding":         `{"total_input_tokens":100,"total_tokens":100,"grounding_tool_count":[{"type":"google_search","count":1}]}`,
		"no input":          `{"total_tokens":0}`,
		"negative output":   `{"total_input_tokens":100,"total_output_tokens":-1,"total_tokens":99}`,
		"tool use":          `{"total_input_tokens":100,"total_tool_use_tokens":3,"total_tokens":103}`,
		"output reported":   `{"total_input_tokens":100,"total_output_tokens":5,"total_tokens":105}`,
	} {
		var usage any
		decoder := json.NewDecoder(strings.NewReader(raw))
		decoder.UseNumber()
		_ = decoder.Decode(&usage)
		if _, valid := geminiDecisionUsage(usage); valid {
			t.Errorf("%s accepted", name)
		}
	}
	blocked := map[string]any{"answers": map[string]any{}, "prompt_feedback": map[string]any{"block_reason": "safety"}, "usage": map[string]any{"total_input_tokens": json.Number("5"), "total_tokens": json.Number("5")}}
	if _, valid := geminiDecisionMeasurement(blocked); valid {
		t.Fatal("blocked answer measured")
	}
}

const decisionAnswer = `{"answers":{"damaged":{"type":"noul","noul":0.99,"confidence":0.99}},"usage":{"total_input_tokens":100,"input_tokens_by_modality":[{"modality":"text","tokens":100}],"total_output_tokens":0,"total_tokens":100}}`

type decisionUpstream struct {
	requests                 int
	path, key, model, answer string
}

func decisionGateway(t *testing.T, up *decisionUpstream) (*Server, *httptest.Server) {
	t.Helper()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		up.requests++
		up.path, up.key = r.URL.Path, r.Header.Get("x-goog-api-key")
		var body struct {
			Model string `json:"model"`
		}
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		up.model = body.Model
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, up.answer)
	}))
	t.Cleanup(upstream.Close)
	s := fixture(t, upstream.URL)
	editLiveConfig(s, func(c *config.Config) {
		gemini, _ := config.LookupProviderPreset("gemini")
		c.Providers[0].ID, c.Providers[0].Preset, c.Providers[0].Protocol, c.Providers[0].BaseURL = "gemini", "gemini", gemini.Protocol, gemini.BaseURL
		c.Models[0].Capabilities = []string{"gemini_decisions"}
		c.Models[0].Targets = []config.Target{{Provider: "gemini", Model: "gemini-decision-1"}}
		for _, f := range []string{"gemini_decisions", "usage_valuation", "manual_price_catalog"} {
			c.Features[f] = true
		}
		c.PriceBook = []config.ManualPrice{{ProviderID: "gemini", ModelID: "gemini-decision-1", InputPerMillion: "0.1", OutputPerMillion: "0", EffectiveFrom: time.Now().Add(-time.Hour).Format(time.RFC3339), SourceURL: "https://aistudio.google.com/docs/pricing"}}
		c.Server.ResponseHeaders = config.ResponseHeaders{Cost: true}
	})
	target, _ := url.Parse(upstream.URL)
	// Gemini goes out over HTTP/1.1 (UsesHTTP1): both clients reach the mock.
	s.client = &http.Client{Transport: rewriteHost{target}}
	s.clientHTTP1 = s.client
	gateway := httptest.NewServer(s.Handler())
	t.Cleanup(gateway.Close)
	return s, gateway
}

func postDecision(t *testing.T, gateway *httptest.Server, path, header, token, body string) (int, string, string, string) {
	t.Helper()
	req, _ := http.NewRequest("POST", gateway.URL+path, strings.NewReader(body))
	req.Header.Set(header, map[bool]string{true: "Bearer " + token, false: token}[header == "Authorization"])
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	cost := resp.Header.Get(costHeader)
	if cost == "" {
		cost = resp.Trailer.Get(costHeader)
	}
	state := resp.Header.Get(costStateHeader)
	if state == "" {
		state = resp.Trailer.Get(costStateHeader)
	}
	return resp.StatusCode, cost, state, string(raw)
}

func TestGeminiDecisionsThroughTheGateway(t *testing.T) {
	up := &decisionUpstream{answer: decisionAnswer}
	s, gateway := decisionGateway(t, up)
	body := `{"model":"public","input":"The blue mug arrived cracked.","questions":{"damaged":{"type":"noul","instructions":"Did the item arrive damaged?"}}}`
	// The Gemini SDK's own header carries the gateway key.
	status, cost, _, answer := postDecision(t, gateway, "/v1beta/decisions", "x-goog-api-key", testToken, body)
	if status != 200 || answer != decisionAnswer || up.path != "/v1beta/decisions" || up.model != "gemini-decision-1" || up.key != "upstream-secret" || cost != "0.00001" {
		t.Fatalf("decision: %d cost %q %.300s upstream %+v", status, cost, answer, up)
	}
	// A blocked answer is relayed with an estimate based on the available evidence.
	up.answer = `{"answers":{},"prompt_feedback":{"block_reason":"safety"},"usage":{"total_input_tokens":10,"total_tokens":10}}`
	if status, cost, state, _ := postDecision(t, gateway, "/v1beta/decisions", "Authorization", testToken, body); status != 200 || cost == "" || cost == "0" || state != "estimated" {
		t.Fatalf("blocked decision: %d cost %q state %q", status, cost, state)
	}
	up.answer = decisionAnswer
	before := up.requests
	for name, tc := range map[string]struct {
		path, body string
		status     int
		code       string
	}{
		"key in url":           {"/v1beta/decisions?key=" + testToken, body, 400, "invalid_request"},
		"file uri":             {"/v1beta/decisions", `{"model":"public","input":[{"type":"image","uri":"https://generativelanguage.googleapis.com/v1beta/files/x","mime_type":"image/png"}],"questions":{"a":{"type":"noul","instructions":"?"}}}`, 422, "file_uri_unsupported"},
		"bad question":         {"/v1beta/decisions", `{"model":"public","input":"x","questions":{"a":{"type":"box","instructions":"?"}}}`, 400, "invalid_decision"},
		"repeated uri":         {"/v1beta/decisions", `{"model":"public","input":[{"type":"image","uri":"https://generativelanguage.googleapis.com/v1beta/files/OTHER","uri":"https://example.com/a.png","mime_type":"image/png"}],"questions":{"a":{"type":"noul","instructions":"?"}}}`, 400, "repeats a member"},
		"repeated instruction": {"/v1beta/decisions", `{"model":"public","input":"x","questions":{"a":{"type":"noul","instructions":[{"type":"image","uri":"https://e.org/x"}],"instructions":"?"}}}`, 400, "repeats a member"},
	} {
		status, _, _, answer := postDecision(t, gateway, tc.path, "Authorization", testToken, tc.body)
		if status != tc.status || !strings.Contains(answer, tc.code) {
			t.Errorf("%s: %d %s", name, status, answer)
		}
	}
	editLiveConfig(s, func(c *config.Config) { c.Keys[0].Scopes = []string{"route:decisions", "route:systemone"} })
	if status, _, _, answer := postDecision(t, gateway, "/v1beta/decisions", "Authorization", testToken, body); status != 403 || !strings.Contains(answer, "scope") {
		t.Errorf("other decision scopes: %d %s", status, answer)
	}
	editLiveConfig(s, func(c *config.Config) {
		c.Keys[0].Scopes = []string{"route:gemini_decisions"}
		c.Features["gemini_decisions"] = false
	})
	if status, _, _, _ := postDecision(t, gateway, "/v1beta/decisions", "Authorization", testToken, body); status == 200 {
		t.Error("served with the flag off")
	}
	if up.requests != before {
		t.Fatalf("refused requests reached the provider: %d", up.requests-before)
	}
}

func TestGeminiDecisionsConfiguration(t *testing.T) {
	for _, name := range []string{"GEMINI_API_KEY", "OPENAI_API_KEY", "VERTEX_KEY"} {
		t.Setenv(name, "synthetic")
	}
	base := func() *config.Config {
		gemini, _ := config.LookupProviderPreset("gemini")
		return &config.Config{Version: 1, Features: map[string]bool{"gemini_decisions": true}, Keys: gatewaytest.BootstrapKeys(config.Key{ID: "app", Principal: "app", Kind: "service_account", SHA256: strings.Repeat("a", 64), AllowedModels: []string{"decide"}, Scopes: []string{"route:gemini_decisions"}}), Providers: []config.Provider{{ID: "gemini", Protocol: gemini.Protocol, BaseURL: gemini.BaseURL, APIKeyEnv: "GEMINI_API_KEY"}, {ID: "openai", Protocol: "openai", BaseURL: "https://api.openai.com/v1", APIKeyEnv: "OPENAI_API_KEY"}, {ID: "vertex", Protocol: "gemini", BaseURL: "https://us-central1-aiplatform.googleapis.com/v1/projects/p-123456/locations/us-central1/publishers/google", Auth: &config.ProviderAuth{Type: "gcp_adc"}}},
			Models: []config.Model{{ID: "decide", Capabilities: []string{"gemini_decisions"}, Targets: []config.Target{{Provider: "gemini", Model: "gemini-decision-1"}}}}}
	}
	if err := base().Validate(); err != nil {
		t.Fatal(err)
	}
	for name, edit := range map[string]func(*config.Config){
		"openai target": func(c *config.Config) { c.Models[0].Targets[0].Provider = "openai" },
		"vertex target": func(c *config.Config) { c.Models[0].Targets[0].Provider = "vertex" },
		"with chat":     func(c *config.Config) { c.Models[0].Capabilities = []string{"gemini_decisions", "chat"} },
	} {
		c := base()
		edit(c)
		if err := c.Validate(); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

// Under a budget on PostgreSQL: a text decision reserves its bytes and
// settles the reported input at the approved rate; media input is refused.
func TestGeminiDecisionsBudgetPostgres(t *testing.T) {
	db, dbURL := isolatedPostgresStore(t)
	up := &decisionUpstream{answer: decisionAnswer}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		up.requests++
		io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, up.answer)
	}))
	defer upstream.Close()
	s, _ := adminFixture(t)
	s.base.Providers[0].ID, s.base.Providers[0].Protocol, s.base.Providers[0].BaseURL = "gemini", "gemini", upstream.URL
	s.base.Models[0].Targets[0].Provider = "gemini"
	s.base.Models[0].Capabilities = []string{"gemini_decisions"}
	s.base.Models[0].Targets[0].Model = "gemini-decision-1"
	for _, flag := range []string{"budget_limits", "durable_usage", "quota_native_protocols", "gemini_decisions"} {
		s.base.Features[flag] = true
	}
	s.base.Storage.DatabaseURLEnv = "TEST_GEMINI_DECISIONS_DB"
	t.Setenv("TEST_GEMINI_DECISIONS_DB", dbURL)
	s.base.Quotas = config.QuotaConfig{Policies: []config.QuotaPolicy{{ID: "team_decisions", Subject: "team", SubjectID: "platform", BudgetUSD: "1", BudgetPeriod: "day"}}, Rates: []config.QuotaRate{{ProviderID: "gemini", Model: "gemini-decision-1", Connection: config.QuotaConnection(s.base.Providers[0]), InputUSDPerMillion: "0.1", OutputUSDPerMillion: "0", Revision: "decision_v1"}}}
	s.SetStore(db, 0)
	if err := db.EnsureDeclaredTeams(context.Background(), s.base.Keys); err != nil {
		t.Fatal(err)
	}
	if err := s.RefreshControl(context.Background()); err != nil {
		t.Fatal(err)
	}
	send := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "/v1beta/decisions", bytes.NewReader([]byte(body)))
		req.Header.Set("Authorization", "Bearer "+testToken)
		req.Header.Set("Content-Type", "application/json")
		got := httptest.NewRecorder()
		s.Handler().ServeHTTP(got, req)
		return got
	}
	if got := send(`{"model":"public","input":"The blue mug arrived cracked.","questions":{"damaged":{"type":"noul","instructions":"Did the item arrive damaged?"}}}`); got.Code != 200 {
		t.Fatalf("decision %d %s", got.Code, got.Body.String())
	}
	before := up.requests
	if got := send(`{"model":"public","input":[{"type":"image","data":"iVBORw0=","mime_type":"image/png"}],"questions":{"a":{"type":"noul","instructions":"?"}}}`); got.Code != 422 || !strings.Contains(got.Body.String(), "quota_profile_unsupported") {
		t.Fatalf("media under a budget: %d %s", got.Code, got.Body.String())
	}
	if up.requests != before {
		t.Fatal("refused media reached the provider")
	}
	rows, err := db.QuotaLedger(context.Background(), 10, 0)
	// 100 input tokens at US$0.10 per million.
	if err != nil || len(rows) != 1 || rows[0].State != "settled" || rows[0].ActualUSD == nil || *rows[0].ActualUSD != "0.00001" {
		t.Fatalf("ledger %+v %v", rows, err)
	}
}
