package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/quotarepo"
	"github.com/m7gtw/gateway/internal/store"
)

// Every inference route passes the same budget and quota checks.
//
// One key with a spent budget calls every inference route, one row per
// inference capability and dialect. Each one is refused by the shared
// admission before the provider is called: 429 quota_exceeded where the
// route has a quota profile, 422 quota_profile_unsupported where it has none
// (a route the gateway cannot measure is refused under a budget, never let
// through).
//
// Not inference, and documented as outside budget and TPM because the
// provider reports no usage for them: fine-tuning jobs, container sessions
// and conversation objects. Token counting calls are free. Realtime is a
// WebSocket session with its own per-response admission
// (TestRealtimeBudgetPerResponsePostgres).

type fixClassRoute struct {
	name, path, model string
	body              string
	multipart         map[string]string
	header            map[string]string
}

func fixClassRoutes() []fixClassRoute {
	chat := `"messages":[{"role":"user","content":"plan a picnic"}]`
	return []fixClassRoute{
		{name: "chat", path: "/v1/chat/completions", model: "chat", body: `{"model":"chat","max_tokens":8,` + chat + `}`},
		{name: "chat stream", path: "/v1/chat/completions", model: "chat", body: `{"model":"chat","max_tokens":8,"stream":true,` + chat + `}`},
		{name: "messages translated", path: "/v1/messages", model: "messages", body: `{"model":"messages","max_tokens":8,` + chat + `}`},
		{name: "messages native", path: "/v1/messages", model: "messages-native", body: `{"model":"messages-native","max_tokens":8,` + chat + `}`},
		{name: "responses", path: "/v1/responses", model: "responses", body: `{"model":"responses","max_output_tokens":8,"input":"plan a picnic","store":false}`},
		{name: "responses background", path: "/v1/responses", model: "responses", body: `{"model":"responses","max_output_tokens":8,"input":"plan a picnic","background":true}`},
		// No output maximum on the approved rate: a compaction cannot be
		// bounded (TestResponsesCompactBudgetPostgres settles one that can).
		{name: "responses compact", path: "/v1/responses/compact", model: "responses", body: `{"model":"responses","input":"plan a picnic"}`},
		{name: "generateContent translated", path: "/v1beta/models/generate_content:generateContent", model: "generate_content", body: `{"contents":[{"role":"user","parts":[{"text":"plan a picnic"}]}],"generationConfig":{"maxOutputTokens":8}}`},
		{name: "generateContent native", path: "/v1beta/models/gemini-native:generateContent", model: "gemini-native", body: `{"contents":[{"role":"user","parts":[{"text":"plan a picnic"}]}],"generationConfig":{"maxOutputTokens":8}}`},
		{name: "streamGenerateContent native", path: "/v1beta/models/gemini-native:streamGenerateContent?alt=sse", model: "gemini-native", body: `{"contents":[{"role":"user","parts":[{"text":"plan a picnic"}]}],"generationConfig":{"maxOutputTokens":8}}`},
		{name: "embeddings", path: "/v1/embeddings", model: "embeddings", body: `{"model":"embeddings","input":"plan a picnic"}`},
		{name: "images", path: "/v1/images/generations", model: "images", body: `{"model":"images","prompt":"a picnic"}`},
		{name: "image edits", path: "/v1/images/edits", model: "image_edits", multipart: map[string]string{"model": "image_edits", "prompt": "a picnic", "@image": "picnic.png"}},
		{name: "speech", path: "/v1/audio/speech", model: "audio_speech", body: `{"model":"audio_speech","input":"plan a picnic","voice":"alloy"}`},
		{name: "transcriptions", path: "/v1/audio/transcriptions", model: "audio_transcriptions", multipart: map[string]string{"model": "audio_transcriptions", "@file": "picnic.wav"}},
		{name: "video", path: "/v1/videos/generations", model: "video", body: `{"model":"video","prompt":"a picnic"}`},
		{name: "rerank", path: "/v1/rerank", model: "rerank", body: `{"model":"rerank","query":"picnic","documents":["park","office"]}`},
		{name: "decisions", path: "/v1/decisions", model: "decisions", body: `{"model":"decisions","input":"ticket","questions":[{"type":"choice","name":"typed","instructions":"Pick","choices":[{"value":true},{"value":"true"}]}]}`},
		{name: "systemone", path: "/v1/systemone", model: "systemone", body: `{"model":"systemone","state":{"text":"Customer requests a refund"},"questions":{"refund":{"type":"noul","instructions":"Is this a refund request?"}}}`},
		{name: "gemini decisions", path: "/v1beta/decisions", model: "gemini_decisions", body: `{"model":"gemini_decisions","input":"a red ball","questions":{"red":{"type":"noul","instructions":"Is it red?"}}}`},
		{name: "interactions", path: "/v1beta/interactions", model: "interactions", body: `{"model":"interactions","input":"plan a picnic","generation_config":{"max_output_tokens":8}}`},
		{name: "moderations", path: "/v1/moderations", model: "moderations", body: `{"model":"moderations","input":"plan a picnic"}`},
		{name: "ocr", path: "/v1/ocr", model: "ocr", body: `{"model":"ocr","document":{"type":"document_url","document_url":"https://files.example/picnic.pdf"}}`},
		{name: "passthrough", path: "/v1/passthrough/passthrough", model: "passthrough", body: `{"model":"anything","input":"plan a picnic"}`},
	}
}

func fixClassModels(c *config.Config) {
	c.Providers = append(c.Providers,
		config.Provider{ID: "anth", Protocol: "anthropic", BaseURL: "https://anthropic.example/v1", APIKeyEnv: "TEST_PROVIDER_KEY"},
		config.Provider{ID: "gem", Protocol: "gemini", BaseURL: "https://gemini.example/v1beta", APIKeyEnv: "TEST_PROVIDER_KEY"})
	for capability, flag := range config.InferenceCapabilityFlags {
		// code_assist is served only by a person's own plan, which a dollar
		// budget never counts; TestCodeAssistPassthroughPostgres shows a spent
		// dollar budget letting it through and a token ceiling refusing it.
		if capability == "chat" || capability == "passthrough" || capability == "realtime" || capability == "fine_tuning" || capability == "code_assist" {
			continue
		}
		c.Features[flag] = true
		target := config.Target{Provider: "upstream", Model: "upstream-model"}
		if capability == "video" || capability == "rerank" {
			target.Paths = map[string]string{capability: "/" + capability}
		}
		if capability == "gemini_decisions" || capability == "interactions" {
			target = config.Target{Provider: "gem", Model: "gemini-3.5-flash"}
		}
		c.Models = append(c.Models, config.Model{ID: capability, Capabilities: []string{capability}, Targets: []config.Target{target}})
	}
	c.Models = append(c.Models,
		config.Model{ID: "chat", Capabilities: []string{"chat"}, Targets: []config.Target{{Provider: "upstream", Model: "upstream-model"}}},
		config.Model{ID: "messages-native", Capabilities: []string{"messages"}, Targets: []config.Target{{Provider: "anth", Model: "upstream-model"}}},
		config.Model{ID: "gemini-native", Capabilities: []string{"generate_content"}, Targets: []config.Target{{Provider: "gem", Model: "gemini-3.5-flash"}}},
		config.Model{ID: "passthrough", Capabilities: []string{"passthrough"}, Targets: []config.Target{{Provider: "upstream", Model: "upstream-model"}}, Passthrough: &config.PassthroughPolicy{Method: "POST", UpstreamPath: "/raw", UsageProfile: "none", AllowedQueryParams: []string{}}})
	c.Keys[0].AllowedModels = []string{"*"}
}

func (route fixClassRoute) request(t *testing.T) *http.Request {
	t.Helper()
	var r *http.Request
	if route.multipart != nil {
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		for field, value := range route.multipart {
			if name, file := strings.CutPrefix(field, "@"); file {
				fw, _ := mw.CreateFormFile(name, value)
				_, _ = fw.Write([]byte("RIFF0000WAVEfmt "))
			} else {
				_ = mw.WriteField(field, value)
			}
		}
		_ = mw.Close()
		r = httptest.NewRequest("POST", route.path, &buf)
		r.Header.Set("Content-Type", mw.FormDataContentType())
	} else {
		r = httptest.NewRequest("POST", route.path, strings.NewReader(route.body))
		r.Header.Set("Content-Type", "application/json")
	}
	r.Header.Set("Authorization", "Bearer "+testToken)
	return r
}

func TestEveryInferenceRouteIsRefusedUnderASpentBudgetPostgres(t *testing.T) {
	g := exhaustedBudget(t, true, fixClassModels, "provider_passthrough", "responses_lifecycle", "quota_background_responses", "single_charge_settlement")
	// The routes the admission can measure with these flags answer the
	// budget's own 429; every other one is refused for having no profile.
	measured := map[string]bool{"chat": true, "messages translated": true, "responses": true, "responses background": true, "generateContent translated": true}
	seen := map[string]bool{}
	for _, route := range fixClassRoutes() {
		seen[route.model] = true
		before := g.chats.Load() + g.moderations.Load()
		w := httptest.NewRecorder()
		g.s.Handler().ServeHTTP(w, route.request(t))
		var problem struct {
			Error struct{ Code string } `json:"error"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &problem)
		if sent := g.chats.Load() + g.moderations.Load() - before; sent != 0 {
			t.Errorf("%s: the provider was called %d time(s) under a spent budget (%d %s)", route.name, sent, w.Code, w.Body.String())
		}
		if measured[route.name] {
			if w.Code != 429 || problem.Error.Code != "quota_exceeded" || w.Header().Get("X-Gateway-Quota-Policy") != "spent" {
				t.Errorf("%s: %d %s, want the budget's 429", route.name, w.Code, w.Body.String())
			}
		} else if w.Code != 422 || problem.Error.Code != "quota_profile_unsupported" {
			t.Errorf("%s: %d %s, want 422 quota_profile_unsupported", route.name, w.Code, w.Body.String())
		}
	}
	// A capability added to the gateway must be added to this table.
	for capability := range config.InferenceCapabilityFlags {
		switch capability {
		case "realtime":
			// A WebSocket session: TestRealtimeBudgetPerResponsePostgres.
		case "fine_tuning":
			// Creates a provider job, not an inference call.
		case "code_assist":
			// Only a person's own plan, which a dollar budget never counts:
			// TestCodeAssistPassthroughPostgres.
		default:
			if !seen[capability] {
				t.Errorf("capability %q has no route in this audit", capability)
			}
		}
	}
	var open int
	if err := g.conn.QueryRow(context.Background(), `SELECT count(*) FROM gateway_quota_reservations`).Scan(&open); err != nil || open != 0 {
		t.Errorf("%d reservation(s) left by refused requests (%v)", open, err)
	}
}

// A batch is a queue: its lines run later, with nobody waiting. Each line is
// the creating key's own request and passes the same admission, so a spent
// budget fails every line and the provider is never called.
func TestBatchLinesPassTheBudgetCheckPostgres(t *testing.T) {
	var calls atomic.Int32
	upstream := messageBatchUpstream(t, &calls)
	s, _, admin := ownershipFixture(t, upstream.URL)
	csrf := strings.Split(admin, ".")[1]
	write := func(method, path, body string) *httptest.ResponseRecorder {
		return adminProviderRequest(s, method, path, admin, csrf, body)
	}
	var team store.Team
	json.Unmarshal(write("POST", "/api/admin/teams", `{"name":"Queue"}`).Body.Bytes(), &team)
	editLiveConfig(s, func(c *config.Config) {
		for _, f := range []string{"chat_completions", "anthropic_messages", "batches", "message_batches", "budget_limits", "durable_usage"} {
			c.Features[f] = true
		}
		// An approved rate needs a canonical provider ID.
		c.Providers[0].ID, c.Models[0].Targets[0].Provider = "upstream", "upstream"
		c.Models = append(c.Models, config.Model{ID: "good", Capabilities: []string{"chat", "messages"}, Targets: []config.Target{{Provider: "upstream", Model: "good-model"}}})
		c.Quotas = config.QuotaConfig{
			Policies: []config.QuotaPolicy{{ID: "spent", Subject: "team", SubjectID: team.ID, BudgetUSD: "1", BudgetPeriod: "day"}},
			Rates:    []config.QuotaRate{{ProviderID: "upstream", Model: "good-model", Connection: config.QuotaConnection(c.Providers[0]), InputUSDPerMillion: "1", OutputUSDPerMillion: "1", Revision: "spent-v1"}},
		}
	})
	if err := config.ValidateQuotaConfig(s.config.Load().Quotas); err != nil {
		t.Fatal(err)
	}
	created := write("POST", "/api/admin/keys", `{"alias":"queue","kind":"service_account","principal":"svc","team":"`+team.ID+`","allowed_models":["good"],"scopes":["batches:write","route:chat","route:messages"]}`)
	var k struct{ Secret string }
	json.Unmarshal(created.Body.Bytes(), &k)
	if k.Secret == "" {
		t.Fatal(created.Code, created.Body.String())
	}
	do := func(method, path string, body []byte, contentType string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, bytes.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+k.Secret)
		if contentType != "" {
			r.Header.Set("Content-Type", contentType)
		}
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	// The budget is spent before anything is queued.
	conn := reviewQuotaConnection(t, os.Getenv("TEST_OWNERSHIP_DATABASE_URL"))
	limit, _ := config.QuotaDecimalUnits("1")
	var now time.Time
	if err := conn.QueryRow(context.Background(), `SELECT clock_timestamp()`).Scan(&now); err != nil {
		t.Fatal(err)
	}
	start, end := quotarepo.Window(now, "day")
	for _, window := range []time.Time{start, end} {
		if _, err := conn.Exec(context.Background(), `INSERT INTO gateway_quota_counters(subject,subject_id,dimension,window_start,used) VALUES('team',$1,'day',$2,$3)`, team.ID, window, limit); err != nil {
			t.Fatal(err)
		}
	}
	// The direct call is refused, as the reference for the queued ones.
	chat := `{"model":"good","max_tokens":8,"messages":[{"role":"user","content":"hello"}]}`
	if got := do("POST", "/v1/chat/completions", []byte(chat), "application/json"); got.Code != 429 || calls.Load() != 0 {
		t.Fatalf("direct chat under a spent budget: %d calls=%d %s", got.Code, calls.Load(), got.Body.String())
	}

	// OpenAI-style batch: upload, create, wait.
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_ = mw.WriteField("purpose", "batch")
	fw, _ := mw.CreateFormFile("file", "in.jsonl")
	for _, id := range []string{"one", "two"} {
		_, _ = fw.Write([]byte(`{"custom_id":"` + id + `","method":"POST","url":"/v1/chat/completions","body":` + chat + "}\n"))
	}
	_ = mw.Close()
	var file struct{ ID string }
	up := do("POST", "/v1/files", buf.Bytes(), mw.FormDataContentType())
	json.Unmarshal(up.Body.Bytes(), &file)
	if up.Code != 200 || file.ID == "" {
		t.Fatal(up.Code, up.Body.String())
	}
	var batch struct{ ID string }
	made := do("POST", "/v1/batches", []byte(`{"input_file_id":"`+file.ID+`","endpoint":"/v1/chat/completions","completion_window":"24h"}`), "application/json")
	json.Unmarshal(made.Body.Bytes(), &batch)
	if made.Code != 200 || batch.ID == "" {
		t.Fatal(made.Code, made.Body.String())
	}
	var done map[string]any
	for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		json.Unmarshal(do("GET", "/v1/batches/"+batch.ID, nil, "").Body.Bytes(), &done)
		if done["status"] == "completed" || done["status"] == "failed" {
			break
		}
	}
	counts, _ := done["request_counts"].(map[string]any)
	if counts["failed"] != float64(2) || counts["completed"] != float64(0) || calls.Load() != 0 {
		t.Fatalf("batch under a spent budget: %+v, provider calls %d", done, calls.Load())
	}
	errorFile, _ := done["error_file_id"].(string)
	if out := do("GET", "/v1/files/"+errorFile+"/content", nil, "").Body.String(); strings.Count(out, `"status_code":429`) != 2 || strings.Count(out, "quota_exceeded") < 2 {
		t.Fatalf("batch error file: %s", out)
	}

	// Message batch: the same queue in the Messages format.
	requests := `{"requests":[{"custom_id":"first","params":{"model":"good","max_tokens":8,"messages":[{"role":"user","content":"hello"}]}},{"custom_id":"second","params":{"model":"good","max_tokens":8,"messages":[{"role":"user","content":"hello"}]}}]}`
	started := do("POST", "/v1/messages/batches", []byte(requests), "application/json")
	var message map[string]any
	json.Unmarshal(started.Body.Bytes(), &message)
	id, _ := message["id"].(string)
	if started.Code != 200 || id == "" {
		t.Fatal(started.Code, started.Body.String())
	}
	for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		json.Unmarshal(do("GET", "/v1/messages/batches/"+id, nil, "").Body.Bytes(), &message)
		if message["processing_status"] == "ended" {
			break
		}
	}
	results, _ := message["request_counts"].(map[string]any)
	if message["processing_status"] != "ended" || results["errored"] != float64(2) || results["succeeded"] != float64(0) || calls.Load() != 0 {
		t.Fatalf("message batch under a spent budget: %+v, provider calls %d", message, calls.Load())
	}
}
