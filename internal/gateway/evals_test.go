package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/gatewaytest"
	"github.com/m7gtw/gateway/internal/store"

	"github.com/jackc/pgx/v5"
)

// fakeModelAndJudge, judgeSeen and textOf are the shared fake model and
// judge (internal/gatewaytest), under the names they had here.
func fakeModelAndJudge(t *testing.T, calls *atomic.Int32) *httptest.Server {
	return gatewaytest.FakeModelAndJudge(t, calls)
}

var judgeSeen = &gatewaytest.JudgeSeen

func textOf(content any) string { return gatewaytest.TextOf(content) }

func TestEvalsLifecyclePostgres(t *testing.T) {
	var calls atomic.Int32
	upstream := fakeModelAndJudge(t, &calls)
	s, _, admin := ownershipFixture(t, upstream.URL)
	csrf := strings.Split(admin, ".")[1]
	write := func(method, path, body string) *httptest.ResponseRecorder {
		return adminProviderRequest(s, method, path, admin, csrf, body)
	}
	c := s.config.Load()
	c.Storage.DatabaseURLEnv = "TEST_OWNERSHIP_DATABASE_URL"
	c.Features["chat_completions"], c.Features["durable_usage"] = true, true
	c.Models = append(c.Models,
		config.Model{ID: "good", Capabilities: []string{"chat"}, Targets: []config.Target{{Provider: "a", Model: "good-model"}}},
		config.Model{ID: "bad", Capabilities: []string{"chat"}, Targets: []config.Target{{Provider: "a", Model: "bad-model"}}},
		config.Model{ID: "judge", Capabilities: []string{"chat"}, Targets: []config.Target{{Provider: "a", Model: "judge-model"}}})
	addTestTextPrices(c, "a", "good-model", "bad-model", "judge-model")
	c.Features["evals"] = false
	if got := adminGet(s, "/api/v1/admin/evals/datasets", admin); got.Code != 404 {
		t.Fatal("flag off", got.Code)
	}
	c.Features["evals"] = true
	var team, other store.Team
	json.Unmarshal(write("POST", "/api/admin/teams", `{"name":"Quality"}`).Body.Bytes(), &team)
	json.Unmarshal(write("POST", "/api/admin/teams", `{"name":"Elsewhere"}`).Body.Bytes(), &other)
	c.Prompts = []config.PromptDefinition{{ID: "capital", Team: team.ID, Name: "Capital", SchemaProfile: "flat_strings_v1", Messages: []config.PromptMessage{{Role: "user", Content: "What is the capital of {{country}}?"}}, Variables: map[string]config.PromptVariable{"country": {Required: true, MinLength: 1, MaxLength: 100}}}}

	// Score configs are typed and validated up front.
	for _, bad := range []string{
		`{"team_id":"` + team.ID + `","name":"q","data_type":"numeric","min":1,"max":0}`,
		`{"team_id":"` + team.ID + `","name":"q","data_type":"categorical","categories":["only"]}`,
		`{"team_id":"` + team.ID + `","name":"q","data_type":"vibes"}`,
		`{"team_id":"` + other.ID + `x","name":"q","data_type":"boolean"}`,
	} {
		if got := write("POST", "/api/v1/admin/evals/score-configs", bad); got.Code != 400 {
			t.Fatalf("invalid config accepted: %s %d", bad, got.Code)
		}
	}
	var cfg store.EvalScoreConfig
	created := write("POST", "/api/v1/admin/evals/score-configs", `{"team_id":"`+team.ID+`","name":"helpfulness","data_type":"numeric","min":0,"max":5}`)
	json.Unmarshal(created.Body.Bytes(), &cfg)
	if created.Code != 201 {
		t.Fatal(created.Code, created.Body.String())
	}
	// A config keeps its name and range, but its description changes and an
	// archived one comes back.
	patch := func(body string) (int, store.EvalScoreConfig) {
		var out store.EvalScoreConfig
		got := write("PATCH", "/api/v1/admin/evals/score-configs/"+cfg.ID, body)
		json.Unmarshal(got.Body.Bytes(), &out)
		return got.Code, out
	}
	if code, _ := patch(`{"description":"x","name":"renamed","max":9}`); code != 400 {
		t.Fatal("name and range changed", code)
	}
	if code, out := patch(`{"description":"How useful, 0 to 5"}`); code != 200 || out.Description != "How useful, 0 to 5" || out.Name != "helpfulness" || out.Max == nil || *out.Max != 5 || out.Archived {
		t.Fatalf("describe %d %+v", code, out)
	}
	if write("DELETE", "/api/v1/admin/evals/score-configs/"+cfg.ID, ``).Code != 204 {
		t.Fatal("archive")
	}
	if code, out := patch(`{"archived":false}`); code != 200 || out.Archived || out.Description != "How useful, 0 to 5" {
		t.Fatalf("unarchive %d %+v", code, out)
	}
	if code, out := patch(`{"archived":true,"description":""}`); code != 200 || !out.Archived || out.Description != "" {
		t.Fatalf("archive and clear %d %+v", code, out)
	}
	if code, _ := patch(`{"archived":false}`); code != 200 {
		t.Fatal("unarchive again", code)
	}
	for body, want := range map[string]int{`{}`: 400, `{"description":"` + strings.Repeat("d", 1001) + `"}`: 400} {
		if code, _ := patch(body); code != want {
			t.Fatalf("%.30s: %d", body, code)
		}
	}
	if got := write("PATCH", "/api/v1/admin/evals/score-configs/sc_missing", `{"archived":false}`); got.Code != 404 {
		t.Fatal("missing config", got.Code)
	}

	// Datasets enforce their schema on write.
	var ds store.EvalDataset
	created = write("POST", "/api/v1/admin/evals/datasets", `{"team_id":"`+team.ID+`","name":"capitals","input_schema":{"type":"object","properties":{"country":{"type":"string"}},"required":["country"],"additionalProperties":false}}`)
	json.Unmarshal(created.Body.Bytes(), &ds)
	if created.Code != 201 {
		t.Fatal(created.Code, created.Body.String())
	}
	if got := write("PUT", "/api/v1/admin/evals/datasets/"+ds.ID+"/items/x", `{"input":{"city":"Paris"}}`); got.Code != 400 || !strings.Contains(got.Body.String(), "schema_violation") {
		t.Fatal("schema not enforced", got.Code, got.Body.String())
	}
	for _, item := range []string{`"fr"`, `"de"`} {
		body := `{"input":{"country":"France"},"expected_output":"Paris"}`
		if item == `"de"` {
			body = `{"input":{"country":"Germany"},"expected_output":"Berlin"}`
		}
		if got := write("PUT", "/api/v1/admin/evals/datasets/"+ds.ID+"/items/"+strings.Trim(item, `"`), body); got.Code != 200 {
			t.Fatal(got.Code, got.Body.String())
		}
	}
	// The instant comes from the database clock: on Docker Desktop the
	// database runs in a VM whose clock can differ from the host's.
	var current struct {
		Items []store.EvalDatasetItem `json:"items"`
	}
	json.Unmarshal(adminGet(s, "/api/v1/admin/evals/datasets/"+ds.ID, admin).Body.Bytes(), &current)
	// Items come by ID, not by the time of their last edit, and
	// datasets by name; both orders are documented and stable.
	if len(current.Items) != 2 || current.Items[0].ID != "de" || current.Items[1].ID != "fr" {
		t.Fatalf("items are not ordered by id: %+v", current.Items)
	}
	write("POST", "/api/v1/admin/evals/datasets", `{"team_id":"`+team.ID+`","name":"Zeta set"}`)
	var listed struct {
		Data []store.EvalDataset `json:"data"`
	}
	json.Unmarshal(adminGet(s, "/api/v1/admin/evals/datasets", admin).Body.Bytes(), &listed)
	if len(listed.Data) != 2 || listed.Data[0].Name != "capitals" || listed.Data[1].Name != "Zeta set" {
		t.Fatalf("datasets are not ordered by name: %+v", listed.Data)
	}
	before := current.Items[0].ValidFrom
	for _, it := range current.Items {
		if it.ValidFrom.After(before) {
			before = it.ValidFrom
		}
	}
	before = before.Add(time.Microsecond)
	// An edit is a new version; reading the past returns the old one.
	write("PUT", "/api/v1/admin/evals/datasets/"+ds.ID+"/items/de", `{"input":{"country":"Germany"},"expected_output":"Berlin, Germany"}`)
	var detail struct {
		Items []store.EvalDatasetItem `json:"items"`
	}
	json.Unmarshal(adminGet(s, "/api/v1/admin/evals/datasets/"+ds.ID+"?as_of="+before.Format(time.RFC3339Nano), admin).Body.Bytes(), &detail)
	if len(detail.Items) != 2 || !strings.Contains(string(detail.Items[1].ExpectedOutput)+string(detail.Items[0].ExpectedOutput), `"Berlin"`) {
		t.Fatal("point-in-time read", detail.Items)
	}

	// Evaluator validation: unknown variables and non-chat judges are refused.
	for _, bad := range []string{
		`{"team_id":"` + team.ID + `","name":"j","judge_model":"judge","prompt":"Rate {{answer}} please now","output":{"data_type":"boolean"}}`,
		`{"team_id":"` + team.ID + `","name":"j","judge_model":"nope","prompt":"Rate {{output}} please now","output":{"data_type":"boolean"}}`,
		`{"team_id":"` + team.ID + `","name":"j","judge_model":"judge","prompt":"Rate {{output}} please now","output":{"data_type":"numeric"}}`,
	} {
		if got := write("POST", "/api/v1/admin/evals/evaluators", bad); got.Code != 400 {
			t.Fatalf("invalid evaluator accepted: %s %d", bad, got.Code)
		}
	}
	var ev store.EvalEvaluator
	// Creating an evaluator answers 201 like every other create.
	evBody := `{"team_id":"` + team.ID + `","name":"correct","judge_model":"judge","prompt":"Question: {{input}}\nExpected: {{expected}}\nAnswer: {{output}}\nIs the answer correct?","output":{"data_type":"boolean"}}`
	madeEv := write("POST", "/api/v1/admin/evals/evaluators", evBody)
	json.Unmarshal(madeEv.Body.Bytes(), &ev)
	if madeEv.Code != 201 {
		t.Fatal("create evaluator answers", madeEv.Code)
	}
	if ev.ID == "" {
		t.Fatal("evaluator not created")
	}
	// The judge can be tried on a sample before any run; the first invalid
	// reply is retried.
	test := write("POST", "/api/v1/admin/evals/evaluators/test", `{"evaluator":`+evBody+`,"input":{"country":"France"},"output":"It is Paris","expected_output":"Paris"}`)
	if test.Code != 200 || !strings.Contains(test.Body.String(), `"value":1`) {
		t.Fatal("judge test", test.Code, test.Body.String())
	}

	// Judge roles: the evaluator's system prompt comes
	// before the JSON rule, few-shot turns before the prompt, variables
	// replaced in all of them.
	rolesBody := `{"team_id":"` + team.ID + `","name":"correct-roles","judge_model":"judge","prompt":"Answer: {{output}}\nIs it correct?","output":{"data_type":"boolean"},"messages":[{"role":"system","content":"You grade capitals of {{input}}."},{"role":"user","content":"Reference: {{expected}}. Answer: Lyon"},{"role":"assistant","content":"{\"explanation\":\"wrong city\",\"score\":false}"}]}`
	if got := write("POST", "/api/v1/admin/evals/evaluators/test", `{"evaluator":`+rolesBody+`,"input":{"country":"France"},"output":"It is Paris","expected_output":"Paris"}`); got.Code != 200 {
		t.Fatal("judge with roles", got.Code, got.Body.String())
	}
	seen := judgeSeen.Load().([]map[string]any)
	if len(seen) != 4 || seen[0]["role"] != "system" || !strings.HasPrefix(textOf(seen[0]["content"]), `You grade capitals of {"country":"France"}.`) || !strings.Contains(textOf(seen[0]["content"]), "Answer only with JSON") || seen[1]["content"] != "Reference: Paris. Answer: Lyon" || seen[2]["role"] != "assistant" || seen[3]["role"] != "user" || !strings.Contains(textOf(seen[3]["content"]), "It is Paris") {
		t.Fatalf("judge messages %v", seen)
	}
	var withRoles store.EvalEvaluator
	json.Unmarshal(write("POST", "/api/v1/admin/evals/evaluators", rolesBody).Body.Bytes(), &withRoles)
	if !strings.Contains(string(withRoles.Messages), "You grade capitals") {
		t.Fatal("messages not saved", string(withRoles.Messages))
	}
	for _, bad := range []string{
		`[{"role":"user","content":"x"}]`,
		`[{"role":"user","content":"x"},{"role":"system","content":"late"}]`,
		`[{"role":"tool","content":"x"},{"role":"assistant","content":"y"}]`,
		`[{"role":"assistant","content":" "}]`,
		`[{"role":"assistant","content":"{{unknown}}"}]`,
		`[{"role":"assistant","content":"y","name":"extra"}]`,
	} {
		body := `{"team_id":"` + team.ID + `","name":"bad-roles","judge_model":"judge","prompt":"Answer: {{output}} ok?","output":{"data_type":"boolean"},"messages":` + bad + `}`
		if got := write("POST", "/api/v1/admin/evals/evaluators", body); got.Code != 400 {
			t.Fatal("bad messages accepted", bad, got.Code)
		}
	}
	if got := write("POST", "/api/v1/admin/evals/evaluators", `{"team_id":"`+team.ID+`","name":"code-roles","rule":{"type":"contains"},"output":{"data_type":"boolean"},"messages":[{"role":"system","content":"x"}]}`); got.Code != 400 {
		t.Fatal("code evaluator with messages", got.Code)
	}
	// A multimodal judge sees the images of the input, https or
	// data:image only, at most five; without the flag it sees text alone.
	imageInput := `{"messages":[{"role":"user","content":[{"type":"text","text":"What city?"},{"type":"image_url","image_url":{"url":"https://img.example/paris.png"}},{"type":"image_url","image_url":{"url":"http://insecure.example/x.png"}},{"type":"input_image","image_url":"data:image/png;base64,AAAA"}]}]}`
	multiBody := `{"team_id":"` + team.ID + `","name":"sees-city","judge_model":"judge","prompt":"Answer: {{output}}\nDoes it name the city in the image?","output":{"data_type":"boolean"},"multimodal":true}`
	if got := write("POST", "/api/v1/admin/evals/evaluators/test", `{"evaluator":`+multiBody+`,"input":`+imageInput+`,"output":"It is Paris"}`); got.Code != 200 {
		t.Fatal("multimodal judge", got.Code, got.Body.String())
	}
	seen = judgeSeen.Load().([]map[string]any)
	parts, _ := seen[len(seen)-1]["content"].([]any)
	urls := []string{}
	for _, p := range parts {
		if m := p.(map[string]any); m["type"] == "image_url" {
			urls = append(urls, m["image_url"].(map[string]any)["url"].(string))
		}
	}
	if len(parts) != 3 || !strings.Contains(textOf(parts), "It is Paris") || strings.Join(urls, " ") != "https://img.example/paris.png data:image/png;base64,AAAA" {
		t.Fatalf("multimodal parts %v", parts)
	}
	plain := strings.Replace(multiBody, `,"multimodal":true`, ``, 1)
	write("POST", "/api/v1/admin/evals/evaluators/test", `{"evaluator":`+plain+`,"input":`+imageInput+`,"output":"It is Paris"}`)
	seen = judgeSeen.Load().([]map[string]any)
	if _, isText := seen[len(seen)-1]["content"].(string); !isText {
		t.Fatal("images sent without multimodal")
	}
	var saved store.EvalEvaluator
	json.Unmarshal(write("POST", "/api/v1/admin/evals/evaluators", multiBody).Body.Bytes(), &saved)
	if !saved.Multimodal {
		t.Fatal("multimodal not saved")
	}
	if got := write("POST", "/api/v1/admin/evals/evaluators", `{"team_id":"`+team.ID+`","name":"code-images","rule":{"type":"contains"},"output":{"data_type":"boolean"},"multimodal":true}`); got.Code != 400 {
		t.Fatal("code evaluator with images", got.Code)
	}

	// A code evaluator saves its rule, needs no judge and scores
	// the sample at once; a judge field beside a rule is refused.
	codeBody := `{"team_id":"` + team.ID + `","name":"exact","rule":{"type":"contains"},"output":{"data_type":"boolean"}}`
	var code store.EvalEvaluator
	created = write("POST", "/api/v1/admin/evals/evaluators", codeBody)
	json.Unmarshal(created.Body.Bytes(), &code)
	if created.Code != 201 || string(code.Rule) != `{"type": "contains"}` && string(code.Rule) != `{"type":"contains"}` {
		t.Fatal("code evaluator", created.Code, created.Body.String())
	}
	if got := write("POST", "/api/v1/admin/evals/evaluators/test", `{"evaluator":`+codeBody+`,"input":{"country":"France"},"output":"It is Paris","expected_output":"Paris"}`); got.Code != 200 || !strings.Contains(got.Body.String(), `"value":1`) || !strings.Contains(got.Body.String(), "Pass") {
		t.Fatal("code evaluator test", got.Code, got.Body.String())
	}
	// Editing the rule is a new version that keeps the new rule.
	if got := write("PUT", "/api/v1/admin/evals/evaluators/"+code.ID, `{"team_id":"`+team.ID+`","name":"exact","rule":{"type":"json_valid"},"output":{"data_type":"boolean"}}`); got.Code != 200 || !strings.Contains(strings.ReplaceAll(got.Body.String(), " ", ""), `"rule":{"type":"json_valid"}`) || !strings.Contains(got.Body.String(), `"version":2`) {
		t.Fatal("rule update", got.Code, got.Body.String())
	}
	if got := write("POST", "/api/v1/admin/evals/evaluators", `{"team_id":"`+team.ID+`","name":"mixed","judge_model":"judge","rule":{"type":"json_valid"},"output":{"data_type":"boolean"}}`); got.Code != 400 {
		t.Fatal("judge and rule together accepted", got.Code)
	}
	if got := adminGet(s, "/api/v1/admin/evals/evaluators", admin); !strings.Contains(strings.ReplaceAll(got.Body.String(), " ", ""), `"rule":{"type":"json_valid"}`) {
		t.Fatal("rule not listed", got.Body.String())
	}

	// A run renders the team prompt, calls the model and judges every item.
	run := func(model string) store.EvalRun {
		var r store.EvalRun
		got := write("POST", "/api/v1/admin/evals/runs", `{"name":"`+model+`","dataset_id":"`+ds.ID+`","model":"`+model+`","prompt_id":"capital","evaluator_ids":["`+ev.ID+`"]}`)
		json.Unmarshal(got.Body.Bytes(), &r)
		if got.Code != 201 {
			t.Fatal(got.Code, got.Body.String())
		}
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			var detail struct {
				Run store.EvalRun `json:"run"`
			}
			json.Unmarshal(adminGet(s, "/api/v1/admin/evals/runs/"+r.ID, admin).Body.Bytes(), &detail)
			if detail.Run.Status == "completed" || detail.Run.Status == "failed" {
				return detail.Run
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatal("run did not finish")
		return r
	}
	good := run("good")
	if good.Status != "completed" || good.Done != 2 || good.Failed != 0 || good.InputTokens != 10 {
		t.Fatalf("good run: %+v\n%s", good, adminGet(s, "/api/v1/admin/evals/runs/"+good.ID, admin).Body.String())
	}
	// A score on the experiment itself (a run-level score) is kept
	// apart from the item aggregates.
	itemAggregates := string(good.ScoreAggregates)
	if g := write("POST", "/api/v1/admin/evals/scores", `{"team_id":"`+team.ID+`","name":"release-ready","data_type":"boolean","value":1,"comment":"good enough to ship","target":{"type":"run","id":"`+good.ID+`"}}`); g.Code != 201 {
		t.Fatal("run score", g.Code, g.Body.String())
	}
	if g := write("POST", "/api/v1/admin/evals/scores", `{"team_id":"`+other.ID+`","name":"release-ready","data_type":"boolean","value":1,"target":{"type":"run","id":"`+good.ID+`"}}`); g.Code != 400 {
		t.Fatal("run score from another team", g.Code)
	}
	if g := write("POST", "/api/v1/admin/evals/comments", `{"team_id":"`+team.ID+`","target_type":"run","target_id":"`+good.ID+`","content":"x"}`); g.Code != 400 {
		t.Fatal("comment on a run", g.Code, g.Body.String())
	}
	var scored struct {
		Run store.EvalRun `json:"run"`
	}
	json.Unmarshal(adminGet(s, "/api/v1/admin/evals/runs/"+good.ID, admin).Body.Bytes(), &scored)
	if !strings.Contains(string(scored.Run.RunScores), `"name":"release-ready"`) || !strings.Contains(string(scored.Run.RunScores), `"comment":"good enough to ship"`) || string(scored.Run.ScoreAggregates) != itemAggregates {
		t.Fatalf("run scores %s aggregates %s (before %s)", scored.Run.RunScores, scored.Run.ScoreAggregates, itemAggregates)
	}
	var detailRun struct {
		Items []store.EvalRunItem `json:"items"`
	}
	json.Unmarshal(adminGet(s, "/api/v1/admin/evals/runs/"+good.ID, admin).Body.Bytes(), &detailRun)
	for _, it := range detailRun.Items {
		if len(it.Scores) != 1 || !strings.Contains(it.Output, "capital of") {
			t.Fatalf("item scored once with the rendered prompt: %+v", it)
		}
	}
	bad := run("bad")
	var cmp struct {
		Summary map[string]struct{ Improved, Regressed, Unchanged int } `json:"summary"`
	}
	json.Unmarshal(adminGet(s, "/api/v1/admin/evals/runs/"+bad.ID+"/compare/"+good.ID, admin).Body.Bytes(), &cmp)
	if cmp.Summary["correct"].Regressed != 1 || cmp.Summary["correct"].Unchanged != 1 {
		t.Fatalf("compare: %+v", cmp.Summary)
	}

	// A missing prompt variable fails the item without calling the model.
	write("PUT", "/api/v1/admin/evals/datasets/"+ds.ID+"/items/de", `{"input":{"country":""},"expected_output":"?"}`)
	c.Prompts[0].Variables["region"] = config.PromptVariable{Required: true, MinLength: 1, MaxLength: 100}
	c.Prompts[0].Messages[0].Content = "Capital of {{country}} in {{region}}?"
	spent := calls.Load()
	partial := run("good")
	if partial.Failed != 2 || calls.Load() != spent {
		t.Fatalf("unrendered prompt reached the model: %+v calls=%d", partial, calls.Load()-spent)
	}

	// Eval traffic is in the ledger under the team, as eval:<run>.
	conn, err := pgx.Connect(context.Background(), os.Getenv("TEST_OWNERSHIP_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	var n int
	deadline := time.Now().Add(3 * time.Second)
	for n == 0 && time.Now().Before(deadline) {
		conn.QueryRow(context.Background(), `SELECT count(*) FROM gateway_usage_events WHERE key_id=$1 AND team=$2`, "eval:"+good.ID, team.ID).Scan(&n)
		time.Sleep(50 * time.Millisecond)
	}
	if n < 4 {
		t.Fatal("eval calls missing from the ledger", n)
	}

	// Public scores: validated now, only on the team's own requests.
	k := write("POST", "/api/admin/keys", `{"alias":"fb","kind":"service_account","principal":"svc","team":"`+team.ID+`","allowed_models":["good"],"scopes":["route:chat","scores:write"]}`)
	var key struct{ Secret string }
	json.Unmarshal(k.Body.Bytes(), &key)
	req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"good","messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Authorization", "Bearer "+key.Secret)
	req.Header.Set("X-Request-Id", "req-feedback-1")
	s.Handler().ServeHTTP(httptest.NewRecorder(), req)
	score := func(body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/v1/scores", strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+key.Secret)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	deadline = time.Now().Add(3 * time.Second)
	var got *httptest.ResponseRecorder
	for time.Now().Before(deadline) {
		got = score(`{"id":"fb-1","name":"helpfulness","value":4,"target":{"type":"request","id":"req-feedback-1"}}`)
		if got.Code == 201 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if got.Code != 201 {
		t.Fatal("feedback", got.Code, got.Body.String())
	}
	for body, why := range map[string]string{
		`{"name":"helpfulness","value":9,"target":{"type":"request","id":"req-feedback-1"}}`:  "out of config range",
		`{"name":"helpfulness","value":3,"target":{"type":"request","id":"no-such-request"}}`: "unknown request",
		`{"name":"free","value":3,"target":{"type":"request","id":"req-feedback-1"}}`:         "no config and no data_type",
		`{"name":"helpfulness","value":3,"target":{"type":"trace","id":"req-feedback-1"}}`:    "unknown target type",
	} {
		if g := score(body); g.Code != 400 {
			t.Fatalf("%s accepted: %d", why, g.Code)
		}
	}
	// Replaying the same ID updates the score instead of duplicating it.
	score(`{"id":"fb-1","name":"helpfulness","value":5,"target":{"type":"request","id":"req-feedback-1"}}`)
	var list struct {
		Data []store.EvalScore `json:"data"`
	}
	json.Unmarshal(adminGet(s, "/api/v1/admin/evals/scores?target_id=req-feedback-1", admin).Body.Bytes(), &list)
	if len(list.Data) != 1 || list.Data[0].Value == nil || *list.Data[0].Value != 5 {
		t.Fatal("idempotent score", list.Data)
	}

	// Another team never sees or scores these objects.
	_, otherViewer := namedConsoleUser(t, s, admin, csrf, "team_viewer", other.ID)
	if g := adminGet(s, "/api/v1/admin/evals/datasets", otherViewer); strings.Contains(g.Body.String(), ds.ID) {
		t.Fatal("dataset leaked to another team")
	}
	if g := adminGet(s, "/api/v1/admin/evals/runs/"+good.ID, otherViewer); g.Code != 404 {
		t.Fatal("run leaked", g.Code)
	}
}

func TestLiveEvaluationPostgres(t *testing.T) {
	var calls atomic.Int32
	upstream := fakeModelAndJudge(t, &calls)
	s, _, admin := ownershipFixture(t, upstream.URL)
	csrf := strings.Split(admin, ".")[1]
	write := func(method, path, body string) *httptest.ResponseRecorder {
		return adminProviderRequest(s, method, path, admin, csrf, body)
	}
	c := s.config.Load()
	c.Storage.DatabaseURLEnv = "TEST_OWNERSHIP_DATABASE_URL"
	t.Setenv("TEST_EVAL_ENCRYPTION_KEY", strings.Repeat("ab", 32))
	c.Storage.ProviderEncryptionKeyEnv = "TEST_EVAL_ENCRYPTION_KEY"
	for _, f := range []string{"chat_completions", "durable_usage", "evals", "eval_capture"} {
		c.Features[f] = true
	}
	c.Models = append(c.Models,
		config.Model{ID: "good", Capabilities: []string{"chat"}, Targets: []config.Target{{Provider: "a", Model: "good-model"}}},
		config.Model{ID: "judge", Capabilities: []string{"chat"}, Targets: []config.Target{{Provider: "a", Model: "judge-model"}}})
	addTestTextPrices(c, "a", "good-model", "judge-model")
	var team, other store.Team
	json.Unmarshal(write("POST", "/api/admin/teams", `{"name":"Live"}`).Body.Bytes(), &team)
	json.Unmarshal(write("POST", "/api/admin/teams", `{"name":"Away"}`).Body.Bytes(), &other)
	if got := write("PUT", "/api/v1/admin/evals/capture-policies/"+team.ID, `{"enabled":true,"sample_rate":1.5,"retention_days":7}`); got.Code != 400 {
		t.Fatal("sample rate above 1 accepted", got.Code)
	}
	if got := write("PUT", "/api/v1/admin/evals/capture-policies/"+team.ID, `{"enabled":true,"sample_rate":1,"retention_days":7}`); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	var ev store.EvalEvaluator
	json.Unmarshal(write("POST", "/api/v1/admin/evals/evaluators", `{"team_id":"`+team.ID+`","name":"correct","judge_model":"judge","prompt":"Question {{input}} Answer {{output}} correct?","output":{"data_type":"boolean"}}`).Body.Bytes(), &ev)
	var got *httptest.ResponseRecorder
	k := write("POST", "/api/admin/keys", `{"alias":"live","kind":"service_account","principal":"svc","team":"`+team.ID+`","allowed_models":["good"],"scopes":["route:chat"]}`)
	var key struct{ Secret string }
	json.Unmarshal(k.Body.Bytes(), &key)
	// a key write refreshes and republishes the configuration, so
	// c is no longer the snapshot the handlers read: a later change goes to
	// the base and to the current snapshot.
	editConfig := func(change func(*config.Config)) { editLiveConfig(s, change) }
	chat := func(id string) {
		r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"good","messages":[{"role":"user","content":"capital of France?"}]}`))
		r.Header.Set("Authorization", "Bearer "+key.Secret)
		r.Header.Set("X-Request-Id", id)
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		if w.Code != 200 {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := s.StartEvalWorker(ctx)
	defer func() { cancel(); <-done }()
	chat("live-1")
	waitScore := func(target string) []store.EvalScore {
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			var list struct {
				Data []store.EvalScore `json:"data"`
			}
			json.Unmarshal(adminGet(s, "/api/v1/admin/evals/scores?target_id="+target, admin).Body.Bytes(), &list)
			if len(list.Data) > 0 {
				return list.Data
			}
			time.Sleep(100 * time.Millisecond)
		}
		return nil
	}
	// Live judging is the evaluators' (evaluators_postgres_test): the
	// judge's score on live-1 is written here as an API score, for the
	// queue and the agreement below.
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		if _, err := s.store.GetCapture(context.Background(), team.ID, "live-1", true, nil); err == nil {
			break
		}
	}
	if g := write("POST", "/api/v1/admin/evals/scores", `{"team_id":"`+team.ID+`","name":"correct","data_type":"boolean","value":1,"target":{"type":"request","id":"live-1"}}`); g.Code != 201 {
		t.Fatal("judge score", g.Code, g.Body.String())
	}
	_ = waitScore
	// Content is encrypted at rest and readable only with manage access.
	conn, err := pgx.Connect(context.Background(), os.Getenv("TEST_OWNERSHIP_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	var raw []byte
	var captures int
	conn.QueryRow(context.Background(), `SELECT content FROM gateway_eval_team_captures WHERE request_id='live-1'`).Scan(&raw)
	conn.QueryRow(context.Background(), `SELECT count(*) FROM gateway_eval_team_captures`).Scan(&captures)
	if len(raw) == 0 || strings.Contains(string(raw), "France") {
		t.Fatal("capture stored in clear")
	}
	// The judge's own calls are never captured (no eval of evals).
	if captures != 1 {
		t.Fatal("judge traffic captured", captures)
	}
	if g := adminGet(s, "/api/v1/admin/evals/captures/live-1", admin); g.Code != 200 || !strings.Contains(g.Body.String(), "France") {
		t.Fatal("capture content", g.Code, g.Body.String())
	}
	viewerID, viewer := namedConsoleUser(t, s, admin, csrf, "team_viewer", team.ID)
	if g := adminGet(s, "/api/v1/admin/evals/captures/live-1", viewer); g.Code != 403 {
		t.Fatal("captured content readable without manage", g.Code)
	}

	chat("live-2")
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		if _, err := s.store.GetCapture(context.Background(), team.ID, "live-2", true, nil); err == nil {
			break
		}
	}

	// Annotation queue: typed fields, refused foreign targets, lock-next.
	write("POST", "/api/v1/admin/evals/score-configs", `{"team_id":"`+team.ID+`","name":"human-correct","data_type":"boolean"}`)
	var q store.AnnotationQueue
	got = write("POST", "/api/v1/admin/evals/queues", `{"team_id":"`+team.ID+`","name":"review","score_names":["human-correct"]}`)
	json.Unmarshal(got.Body.Bytes(), &q)
	if got.Code != 201 {
		t.Fatal(got.Code, got.Body.String())
	}
	if g := write("POST", "/api/v1/admin/evals/queues", `{"team_id":"`+team.ID+`","name":"x","score_names":["no-such-config"]}`); g.Code != 400 {
		t.Fatal("queue with unknown config", g.Code)
	}
	if g := write("POST", "/api/v1/admin/evals/queues/"+q.ID+"/items", `{"targets":[{"type":"request","id":"never-captured"}]}`); g.Code != 400 {
		t.Fatal("unknown target queued", g.Code)
	}
	if g := write("POST", "/api/v1/admin/evals/queues/"+q.ID+"/items", `{"targets":[{"type":"request","id":"live-1"},{"type":"request","id":"live-1"}]}`); g.Code != 200 || !strings.Contains(g.Body.String(), `"added":1`) {
		t.Fatal("queue items", g.Code, g.Body.String())
	}
	next := write("POST", "/api/v1/admin/evals/queues/"+q.ID+"/next", ``)
	if next.Code != 200 || !strings.Contains(next.Body.String(), "France") || !strings.Contains(next.Body.String(), "human-correct") {
		t.Fatal("next item", next.Code, next.Body.String())
	}
	if g := write("POST", "/api/v1/admin/evals/queues/"+q.ID+"/complete", `{"target_type":"request","target_id":"live-1","scores":[{"name":"human-correct","value":1},{"name":"other","data_type":"boolean","value":1}]}`); g.Code != 400 || !strings.Contains(g.Body.String(), "not a field") {
		t.Fatal("field outside the queue accepted", g.Code)
	}
	if g := write("POST", "/api/v1/admin/evals/queues/"+q.ID+"/complete", `{"target_type":"request","target_id":"live-1","scores":[{"name":"human-correct","value":1,"comment":"right"}]}`); g.Code != 200 {
		t.Fatal(g.Code, g.Body.String())
	}
	if g := write("POST", "/api/v1/admin/evals/queues/"+q.ID+"/next", ``); !strings.Contains(g.Body.String(), `"item":null`) {
		t.Fatal("queue not drained", g.Body.String())
	}

	// Judge and human agree on live-1.
	agreement := adminGet(s, "/api/v1/admin/evals/agreement?team_id="+team.ID+"&a=correct&b=human-correct", admin)
	if agreement.Code != 200 || !strings.Contains(agreement.Body.String(), `"pairs":1`) || !strings.Contains(agreement.Body.String(), `"accuracy":1`) {
		t.Fatal("agreement", agreement.Code, agreement.Body.String())
	}
	if g := adminGet(s, "/api/v1/admin/evals/agreement?team_id="+other.ID+"&a=correct&b=human-correct", viewer); g.Code != 404 {
		t.Fatal("agreement across teams", g.Code)
	}

	// A reviewer's corrected output: one per target, named
	// "output"; a new one replaces the last, and it becomes the expected
	// output when the capture goes to a dataset.
	correct := func(value string) *httptest.ResponseRecorder {
		return write("POST", "/api/v1/admin/evals/scores", `{"team_id":"`+team.ID+`","name":"output","data_type":"correction","string_value":"`+value+`","target":{"type":"request","id":"live-1"}}`)
	}
	if g := correct("Paris"); g.Code != 201 || !strings.Contains(g.Body.String(), `"id":"corr_`) {
		t.Fatal("correction", g.Code, g.Body.String())
	}
	if g := correct("Paris, France."); g.Code != 201 {
		t.Fatal("second correction", g.Code, g.Body.String())
	}
	var fixed struct {
		Data []store.EvalScore `json:"data"`
	}
	json.Unmarshal(adminGet(s, "/api/v1/admin/evals/scores?target_id=live-1&name=output", admin).Body.Bytes(), &fixed)
	if len(fixed.Data) != 1 || fixed.Data[0].StringVal != "Paris, France." || fixed.Data[0].DataType != "correction" {
		t.Fatalf("corrections on live-1: %+v", fixed.Data)
	}
	for _, bad := range []string{
		`{"team_id":"` + team.ID + `","name":"fixed","data_type":"correction","string_value":"x","target":{"type":"request","id":"live-1"}}`,
		`{"team_id":"` + team.ID + `","name":"output","data_type":"correction","string_value":"","target":{"type":"request","id":"live-1"}}`,
		`{"team_id":"` + team.ID + `","name":"output","data_type":"correction","value":1,"string_value":"x","target":{"type":"request","id":"live-1"}}`,
	} {
		if g := write("POST", "/api/v1/admin/evals/scores", bad); g.Code != 400 {
			t.Fatal("invalid correction accepted", bad, g.Code)
		}
	}
	// A free-text score that happens to be named "output" is not a
	// correction: live-2 keeps its captured answer as the expected output.
	// A categorical config may give each label a number (a
	// categorical value); scores with the label are recorded with it.
	for _, bad := range []string{
		`{"team_id":"` + team.ID + `","name":"tone","data_type":"categorical","categories":["kind","rude"],"category_values":[1]}`,
		`{"team_id":"` + team.ID + `","name":"tone","data_type":"boolean","category_values":[1,0]}`,
		`{"team_id":"` + team.ID + `","name":"tone","data_type":"numeric","category_values":[1,0]}`,
	} {
		if g := write("POST", "/api/v1/admin/evals/score-configs", bad); g.Code != 400 {
			t.Fatal("bad category values accepted", bad, g.Code)
		}
	}
	if g := write("POST", "/api/v1/admin/evals/score-configs", `{"team_id":"`+team.ID+`","name":"tone","data_type":"categorical","categories":["kind","curt","rude"],"category_values":[1,0.5,0]}`); g.Code != 201 || !strings.Contains(g.Body.String(), `"category_values":[1,0.5,0]`) {
		t.Fatal("category values", g.Code, g.Body.String())
	}
	if g := write("POST", "/api/v1/admin/evals/score-configs", `{"team_id":"`+team.ID+`","name":"mood","data_type":"categorical","categories":["up","down"]}`); g.Code != 201 {
		t.Fatal("plain categories", g.Code)
	}
	for name, label := range map[string]string{"tone": "curt", "mood": "up"} {
		if g := write("POST", "/api/v1/admin/evals/scores", `{"team_id":"`+team.ID+`","name":"`+name+`","string_value":"`+label+`","target":{"type":"request","id":"live-2"}}`); g.Code != 201 {
			t.Fatal("categorical score", name, g.Code, g.Body.String())
		}
	}
	var toned struct {
		Data []store.EvalScore `json:"data"`
	}
	json.Unmarshal(adminGet(s, "/api/v1/admin/evals/scores?target_id=live-2&name=tone", admin).Body.Bytes(), &toned)
	if len(toned.Data) != 1 || toned.Data[0].Value == nil || *toned.Data[0].Value != 0.5 || toned.Data[0].StringVal != "curt" {
		t.Fatalf("tone score %+v", toned.Data)
	}
	toned.Data = nil
	json.Unmarshal(adminGet(s, "/api/v1/admin/evals/scores?target_id=live-2&name=mood", admin).Body.Bytes(), &toned)
	if len(toned.Data) != 1 || toned.Data[0].Value != nil {
		t.Fatalf("a label without a number got one %+v", toned.Data)
	}
	if g := write("POST", "/api/v1/admin/evals/scores", `{"team_id":"`+team.ID+`","name":"output","data_type":"text","string_value":"not a correction","target":{"type":"request","id":"live-2"}}`); g.Code != 201 {
		t.Fatal("text score named output", g.Code, g.Body.String())
	}
	var fromCaptures store.EvalDataset
	json.Unmarshal(write("POST", "/api/v1/admin/evals/datasets", `{"team_id":"`+team.ID+`","name":"reviewed"}`).Body.Bytes(), &fromCaptures)
	if g := write("POST", "/api/v1/admin/evals/datasets/"+fromCaptures.ID+"/items/from-captures", `{"request_ids":["live-1","live-2"]}`); g.Code != 200 && g.Code != 201 {
		t.Fatal("from captures", g.Code, g.Body.String())
	}
	if g := adminGet(s, "/api/v1/admin/evals/datasets/"+fromCaptures.ID, admin); !strings.Contains(g.Body.String(), `"expected_output":"Paris, France."`) {
		t.Fatal("the correction did not become the expected output", g.Body.String())
	}
	if g := adminGet(s, "/api/v1/admin/evals/datasets/"+fromCaptures.ID, admin); strings.Contains(g.Body.String(), `"expected_output":"not a correction"`) {
		t.Fatal("a text score named output became the expected output")
	}

	// Comments: a thread per target, read by the team, written
	// by those who manage evals, removed only by the author or an admin.
	comment := write("POST", "/api/v1/admin/evals/comments", `{"team_id":"`+team.ID+`","target_type":"request","target_id":"live-1","content":"  The capital is right; the tone is curt.  "}`)
	var cm store.EvalComment
	json.Unmarshal(comment.Body.Bytes(), &cm)
	if comment.Code != 201 || cm.Content != "The capital is right; the tone is curt." || cm.Author == "" {
		t.Fatal("comment", comment.Code, comment.Body.String())
	}
	for _, bad := range []string{
		`{"team_id":"` + team.ID + `","target_type":"request","target_id":"live-1","content":"   "}`,
		`{"team_id":"` + team.ID + `","target_type":"request","target_id":"never-captured-anywhere","content":"x"}`,
		`{"team_id":"` + team.ID + `","target_type":"trace","target_id":"live-1","content":"x"}`,
		`{"team_id":"` + team.ID + `","target_type":"request","target_id":"live-1","content":"` + strings.Repeat("a", 3001) + `"}`,
	} {
		if g := write("POST", "/api/v1/admin/evals/comments", bad); g.Code != 400 {
			t.Fatal("invalid comment accepted", bad, g.Code)
		}
	}
	thread := "/api/v1/admin/evals/comments?team_id=" + team.ID + "&target_type=request&target_id=live-1"
	if g := adminGet(s, thread, viewer); g.Code != 200 || !strings.Contains(g.Body.String(), "tone is curt") {
		t.Fatal("team viewer reads the thread", g.Code, g.Body.String())
	}
	if g := adminGet(s, "/api/v1/admin/evals/comments?team_id="+other.ID+"&target_type=request&target_id=live-1", viewer); g.Code != 404 {
		t.Fatal("thread of another team", g.Code)
	}
	if g := adminGet(s, "/api/v1/admin/evals/comments?team_id="+team.ID+"&target_type=request&target_id=never-captured-anywhere", admin); g.Code != 404 {
		t.Fatal("thread of an unknown target", g.Code)
	}
	if g := adminProviderRequest(s, "POST", "/api/v1/admin/evals/comments", viewer, strings.Split(viewer, ".")[2], `{"team_id":"`+team.ID+`","target_type":"request","target_id":"live-1","content":"x"}`); g.Code != 403 && g.Code != 404 {
		t.Fatal("viewer wrote a comment", g.Code)
	}
	teamAdminID, teamAdmin := namedConsoleUser(t, s, admin, csrf, "team_admin", team.ID)
	if g := adminProviderRequest(s, "DELETE", "/api/v1/admin/evals/comments/"+cm.ID, teamAdmin, strings.Split(teamAdmin, ".")[2], ``); g.Code != 403 || !strings.Contains(g.Body.String(), "not_author") {
		t.Fatal("another user removed the comment", g.Code, g.Body.String())
	}
	// Mentions: only people who can read the team's thread, the
	// author is not notified, and the inbox follows reads and removals.
	outsiderID, _ := namedConsoleUser(t, s, admin, csrf, "team_viewer", other.ID)
	// The Evals page itself reaches team roles: their config carries the flag.
	var scoped struct {
		Features map[string]bool `json:"features"`
	}
	json.Unmarshal(adminGet(s, "/api/v1/admin/config", viewer).Body.Bytes(), &scoped)
	if !scoped.Features["evals"] || !scoped.Features["eval_capture"] {
		t.Fatalf("team viewer config features %v", scoped.Features)
	}
	mention := func(id, name string) string { return "@[" + name + "](user:" + id + ")" }
	var people struct {
		Data []struct{ ID, Name string }
	}
	json.Unmarshal(adminGet(s, "/api/v1/admin/evals/mentionable?team_id="+team.ID+"&target_type=request", teamAdmin).Body.Bytes(), &people)
	listed := map[string]bool{}
	for _, p := range people.Data {
		listed[p.ID] = true
	}
	if !listed[viewerID] || !listed[teamAdminID] || listed[outsiderID] {
		t.Fatalf("mentionable %+v", people.Data)
	}
	if g := adminGet(s, "/api/v1/admin/evals/mentionable?team_id="+other.ID, viewer); g.Code != 404 {
		t.Fatal("mentionable of another team", g.Code)
	}
	postAs := func(session, content string) *httptest.ResponseRecorder {
		return adminProviderRequest(s, "POST", "/api/v1/admin/evals/comments", session, strings.Split(session, ".")[2], `{"team_id":"`+team.ID+`","target_type":"request","target_id":"live-1","content":"`+content+`"}`)
	}
	for _, bad := range []string{mention(outsiderID, "Out"), mention("usr_"+strings.Repeat("0", 32), "Ghost")} {
		if g := postAs(teamAdmin, "Look "+bad); g.Code != 400 || !strings.Contains(g.Body.String(), "invalid_mention") {
			t.Fatal("mention of someone who cannot read the thread", g.Code, g.Body.String())
		}
	}
	crowd := ""
	for i := 0; i < 21; i++ {
		crowd += mention(fmt.Sprintf("usr_%032x", i), "P") + " "
	}
	if g := postAs(teamAdmin, crowd); g.Code != 400 || !strings.Contains(g.Body.String(), "at most 20") {
		t.Fatal("21 mentions accepted", g.Code, g.Body.String())
	}
	var noted store.EvalComment
	got = postAs(teamAdmin, "Check "+mention(viewerID, "Viewer")+" and "+mention(viewerID, "Viewer")+" cc "+mention(teamAdminID, "Me"))
	json.Unmarshal(got.Body.Bytes(), &noted)
	if got.Code != 201 || len(noted.Mentions) != 1 || noted.Mentions[0] != viewerID {
		t.Fatal("mention", got.Code, got.Body.String())
	}
	type inbox struct {
		Data   []store.EvalMention `json:"data"`
		Unread int                 `json:"unread"`
	}
	mentionsOf := func(session, query string) inbox {
		var b inbox
		json.Unmarshal(adminGet(s, "/api/v1/admin/evals/mentions"+query, session).Body.Bytes(), &b)
		return b
	}
	if b := mentionsOf(viewer, ""); b.Unread != 1 || len(b.Data) != 1 || b.Data[0].ID != noted.ID || b.Data[0].ReadAt != nil || b.Data[0].TargetID != "live-1" {
		t.Fatalf("viewer inbox %+v", b)
	}
	if b := mentionsOf(teamAdmin, ""); b.Unread != 0 || len(b.Data) != 0 {
		t.Fatalf("the author was notified %+v", b)
	}
	if b := mentionsOf(admin, ""); len(b.Data) != 0 {
		t.Fatalf("bootstrap inbox %+v", b)
	}
	markRead := func(body string) string {
		return adminProviderRequest(s, "POST", "/api/v1/admin/evals/mentions/read", viewer, strings.Split(viewer, ".")[2], body).Body.String()
	}
	if g := markRead(`{"comment_ids":["` + noted.ID + `"]}`); !strings.Contains(g, `"updated":1`) {
		t.Fatal("mark read", g)
	}
	if b := mentionsOf(viewer, "?unread=true"); b.Unread != 0 || len(b.Data) != 0 {
		t.Fatalf("unread after reading %+v", b)
	}
	if b := mentionsOf(viewer, ""); len(b.Data) != 1 || b.Data[0].ReadAt == nil {
		t.Fatalf("read mention %+v", b)
	}
	if g := postAs(teamAdmin, "Again "+mention(viewerID, "Viewer")); g.Code != 201 {
		t.Fatal("second mention", g.Code)
	}
	if b := mentionsOf(viewer, "?unread=true"); b.Unread != 1 || len(b.Data) != 1 {
		t.Fatalf("second mention unread %+v", b)
	}
	if g := markRead(`{}`); !strings.Contains(g, `"updated":1`) || mentionsOf(viewer, "").Unread != 0 {
		t.Fatal("mark all read", g)
	}
	if g := adminProviderRequest(s, "DELETE", "/api/v1/admin/evals/comments/"+noted.ID, teamAdmin, strings.Split(teamAdmin, ".")[2], ``); g.Code != 204 {
		t.Fatal("remove mentioning comment", g.Code)
	}
	if b := mentionsOf(viewer, ""); len(b.Data) != 1 || b.Data[0].ID == noted.ID {
		t.Fatalf("removed comment still in the inbox %+v", b)
	}
	// Prompts take comments too: the thread belongs to the
	// prompt's team, and only with the prompt registry on.
	promptComment := func(team, prompt string) int {
		return write("POST", "/api/v1/admin/evals/comments", `{"team_id":"`+team+`","target_type":"prompt","target_id":"`+prompt+`","content":"Ask for one word."}`).Code
	}
	editConfig(func(c *config.Config) {
		c.Prompts = []config.PromptDefinition{{ID: "capital-live", Team: team.ID, Name: "Capital", SchemaProfile: "flat_strings_v1", Messages: []config.PromptMessage{{Role: "user", Content: "Capital of {{country}}?"}}, Variables: map[string]config.PromptVariable{"country": {Required: true, MinLength: 1, MaxLength: 100}}}}
	})
	if code := promptComment(team.ID, "capital-live"); code != 400 {
		t.Fatal("prompt comment with the registry off", code)
	}
	editConfig(func(c *config.Config) { c.Features["prompt_registry"] = true })
	if code := promptComment(team.ID, "capital-live"); code != 201 {
		t.Fatal("prompt comment", code)
	}
	for _, bad := range [][2]string{{other.ID, "capital-live"}, {team.ID, "no-such-prompt"}} {
		if code := promptComment(bad[0], bad[1]); code != 400 {
			t.Fatal("prompt comment accepted", bad, code)
		}
	}
	if g := adminGet(s, "/api/v1/admin/evals/comments?team_id="+team.ID+"&target_type=prompt&target_id=capital-live", admin); g.Code != 200 || !strings.Contains(g.Body.String(), "Ask for one word.") {
		t.Fatal("prompt thread", g.Code, g.Body.String())
	}
	if g := write("DELETE", "/api/v1/admin/evals/comments/"+cm.ID, ``); g.Code != 204 {
		t.Fatal("author removes the comment", g.Code, g.Body.String())
	}
	if g := adminGet(s, thread, admin); strings.Contains(g.Body.String(), "tone is curt") {
		t.Fatal("removed comment still listed")
	}

	// A disabled policy captures nothing.
	write("PUT", "/api/v1/admin/evals/capture-policies/"+team.ID, `{"enabled":false,"sample_rate":1,"retention_days":7}`)
	chat("live-3")
	time.Sleep(300 * time.Millisecond)
	var off int
	conn.QueryRow(context.Background(), `SELECT count(*) FROM gateway_eval_team_captures WHERE request_id='live-3'`).Scan(&off)
	if off != 0 {
		t.Fatal("captured with the policy disabled")
	}

	// Retention: expired content is purged.
	conn.Exec(context.Background(), `UPDATE gateway_eval_team_captures SET expires_at=now()-interval '1 second'`)
	if n, err := s.store.PurgeCaptures(context.Background()); err != nil || n == 0 {
		t.Fatal("purge", n, err)
	}
	if g := adminGet(s, "/api/v1/admin/evals/captures/live-1", admin); g.Code != 404 {
		t.Fatal("expired capture readable", g.Code)
	}
}
