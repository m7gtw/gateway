package gateway

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// against a real PostgreSQL: the mapped variable reads the dataset
// item's metadata during the run. The fake judge gives 1 only when its prompt
// contains "Paris", and the "bad" model answers Lyon; so only the metadata can
// carry "Paris" to the judge.
func TestJudgeVariablesReachTheJudgePostgres(t *testing.T) {
	var calls atomic.Int32
	upstream := fakeModelAndJudge(t, &calls)
	s, _, admin := ownershipFixture(t, upstream.URL)
	csrf := strings.Split(admin, ".")[1]
	write := func(method, path, body string) *httptest.ResponseRecorder {
		return adminProviderRequest(s, method, path, admin, csrf, body)
	}
	c := s.config.Load()
	c.Storage.DatabaseURLEnv = "TEST_OWNERSHIP_DATABASE_URL"
	c.Features["chat_completions"], c.Features["durable_usage"], c.Features["evals"] = true, true, true
	c.Models = append(c.Models,
		config.Model{ID: "bad", Capabilities: []string{"chat"}, Targets: []config.Target{{Provider: "a", Model: "bad-model"}}},
		config.Model{ID: "judge", Capabilities: []string{"chat"}, Targets: []config.Target{{Provider: "a", Model: "judge-model"}}})
	addTestTextPrices(c, "a", "bad-model", "judge-model")
	var team store.Team
	json.Unmarshal(write("POST", "/api/admin/teams", `{"name":"Mapping"}`).Body.Bytes(), &team)

	evaluator := func(name, vars string) *httptest.ResponseRecorder {
		return write("POST", "/api/v1/admin/evals/evaluators", `{"team_id":"`+team.ID+`","name":"`+name+`","judge_model":"judge","prompt":"Reference city: {{city}}. Answer: {{output}}. Same city?","output":{"data_type":"boolean"},"variables":`+vars+`}`)
	}
	// Validation names the problem before anything runs.
	for name, bad := range map[string]string{
		"unmapped":   `null`,
		"bad source": `{"city":{"from":"trace"}}`,
		"bad path":   `{"city":{"from":"metadata","path":"city"}}`,
	} {
		if got := evaluator("x", bad); got.Code != 400 {
			t.Fatalf("%s accepted: %d %s", name, got.Code, got.Body.String())
		}
	}
	if got := write("POST", "/api/v1/admin/evals/evaluators", `{"team_id":"`+team.ID+`","name":"y","judge_model":"judge","prompt":"Rate the input {{input}} only please","output":{"data_type":"boolean"}}`); got.Code != 400 || !strings.Contains(got.Body.String(), "read the answer") {
		t.Fatal("judge without the answer accepted", got.Code, got.Body.String())
	}
	var mapped, missing store.EvalEvaluator
	got := evaluator("city_match", `{"city":{"from":"metadata","path":"$.city"}}`)
	json.Unmarshal(got.Body.Bytes(), &mapped)
	if got.Code != 201 || !strings.Contains(string(mapped.Variables), `"$.city"`) {
		t.Fatal(got.Code, got.Body.String())
	}
	json.Unmarshal(evaluator("city_missing", `{"city":{"from":"metadata","path":"$.absent"}}`).Body.Bytes(), &missing)

	var ds store.EvalDataset
	json.Unmarshal(write("POST", "/api/v1/admin/evals/datasets", `{"team_id":"`+team.ID+`","name":"cities"}`).Body.Bytes(), &ds)
	if got := write("PUT", "/api/v1/admin/evals/datasets/"+ds.ID+"/items/fr", `{"input":{"messages":[{"role":"user","content":"capital of France?"}]},"metadata":{"city":"Paris"}}`); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	got = write("POST", "/api/v1/admin/evals/runs", `{"name":"mapping","dataset_id":"`+ds.ID+`","model":"bad","evaluator_ids":["`+mapped.ID+`","`+missing.ID+`"]}`)
	var run store.EvalRun
	json.Unmarshal(got.Body.Bytes(), &run)
	if got.Code != 201 {
		t.Fatal(got.Code, got.Body.String())
	}
	var detail struct {
		Run   store.EvalRun       `json:"run"`
		Items []store.EvalRunItem `json:"items"`
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		detail.Items = nil
		json.Unmarshal(adminGet(s, "/api/v1/admin/evals/runs/"+run.ID, admin).Body.Bytes(), &detail)
		if detail.Run.Status == "completed" && len(detail.Items) == 1 && len(detail.Items[0].Scores) == 2 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if len(detail.Items) != 1 || len(detail.Items[0].Scores) != 2 {
		t.Fatalf("run did not score both evaluators: %+v", detail)
	}
	if !strings.Contains(string(detail.Items[0].Metadata), "Paris") {
		t.Fatalf("run item lost the dataset metadata: %s", detail.Items[0].Metadata)
	}
	scores := map[string]float64{}
	for _, sc := range detail.Items[0].Scores {
		scores[sc.Name] = *sc.Value
	}
	if scores["city_match"] != 1 || scores["city_missing"] != 0 {
		t.Fatalf("metadata did not reach the judge: %v", scores)
	}
}
