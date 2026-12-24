package gateway

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// CSV import and items from captures, against a real PostgreSQL.
func TestDatasetCSVImportPostgres(t *testing.T) {
	var calls atomic.Int32
	upstream := fakeModelAndJudge(t, &calls)
	s, _, admin := ownershipFixture(t, upstream.URL)
	csrf := strings.Split(admin, ".")[1]
	write := func(method, path, body string) *httptest.ResponseRecorder {
		return adminProviderRequest(s, method, path, admin, csrf, body)
	}
	c := s.config.Load()
	c.Storage.DatabaseURLEnv = "TEST_OWNERSHIP_DATABASE_URL"
	c.Features["evals"] = true
	var team store.Team
	json.Unmarshal(write("POST", "/api/admin/teams", `{"name":"Import"}`).Body.Bytes(), &team)
	var ds store.EvalDataset
	json.Unmarshal(write("POST", "/api/v1/admin/evals/datasets", `{"team_id":"`+team.ID+`","name":"faq","input_schema":{"type":"object","required":["question"]}}`).Body.Bytes(), &ds)
	items := func() []store.EvalDatasetItem {
		var detail struct {
			Items []store.EvalDatasetItem `json:"items"`
		}
		json.Unmarshal(adminGet(s, "/api/v1/admin/evals/datasets/"+ds.ID, admin).Body.Bytes(), &detail)
		return detail.Items
	}
	importCSV := func(csv string) *httptest.ResponseRecorder {
		return write("POST", "/api/v1/admin/evals/datasets/"+ds.ID+"/items/import", csv)
	}

	// JSON cells keep their type; plain text becomes a string; a BOM and
	// quoted commas are accepted.
	csv := "\uFEFFid,input,expected_output,metadata\n" +
		`faq-1,"{""question"":""refund window?""}",30 days,"{""tag"":""billing""}"` + "\n" +
		`,"{""question"":""ship to Brazil?""}","{""answer"":true}",` + "\n"
	got := importCSV(csv)
	if got.Code != 200 || !strings.Contains(got.Body.String(), `"imported":2`) {
		t.Fatal(got.Code, got.Body.String())
	}
	list := items()
	if len(list) != 2 {
		t.Fatalf("items after import: %+v", list)
	}
	byID := map[string]store.EvalDatasetItem{}
	for _, it := range list {
		byID[it.ID] = it
	}
	if string(byID["faq-1"].ExpectedOutput) != `"30 days"` || !strings.Contains(string(byID["faq-1"].Metadata), "billing") {
		t.Fatalf("text and metadata cells: %+v", byID["faq-1"])
	}
	var generated string
	for id, it := range byID {
		if strings.HasPrefix(id, "csv-") {
			generated = id
			if !strings.Contains(string(it.ExpectedOutput), `"answer"`) {
				t.Fatalf("JSON cell lost its type: %s", it.ExpectedOutput)
			}
		}
	}
	if generated == "" {
		t.Fatal("row without id got no stable id", byID)
	}
	// Importing the same file again versions the same items, no duplicates.
	if got := importCSV(csv); got.Code != 200 || len(items()) != 2 {
		t.Fatal("re-import duplicated items", got.Code, len(items()))
	}

	// The format follows the body: a CSV under text/csv with a BOM and a
	// quoted newline, and a JSON array under application/json;
	// a CSV sent as application/json, as above, stays a CSV.
	typed := func(contentType, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/api/v1/admin/evals/datasets/"+ds.ID+"/items/import", strings.NewReader(body))
		r.Header.Set("Cookie", admin)
		r.Header.Set("X-CSRF-Token", csrf)
		r.Header.Set("Content-Type", contentType)
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	if got := typed("text/csv; charset=utf-8", "\uFEFFid,input,expected_output\nfaq-2,\"{\"\"question\"\":\"\"two lines?\"\"}\",\"line one\nline two\"\n"); got.Code != 200 || !strings.Contains(got.Body.String(), `"imported":1`) {
		t.Fatal("text/csv", got.Code, got.Body.String())
	}
	if got := typed("application/json", ` [{"id":"faq-3","input":{"question":"json?"},"expected_output":"yes","metadata":{"tag":"json"}}]`); got.Code != 200 || !strings.Contains(got.Body.String(), `"imported":1`) {
		t.Fatal("application/json", got.Code, got.Body.String())
	}
	byID = map[string]store.EvalDatasetItem{}
	for _, it := range items() {
		byID[it.ID] = it
	}
	if string(byID["faq-2"].ExpectedOutput) != `"line one\nline two"` || !strings.Contains(string(byID["faq-2"].Input), `two lines?`) || string(byID["faq-3"].ExpectedOutput) != `"yes"` || len(byID) != 4 {
		t.Fatalf("typed imports: %+v", byID)
	}
	if got := typed("application/json", "\uFEFF[{\"id\":\"faq-3\",\"input\":{\"question\":\"json?\"},\"expected_output\":\"yes\"}]"); got.Code != 200 {
		t.Fatal("a JSON array after a BOM", got.Code, got.Body.String())
	}
	if got := typed("application/json", `{"input":"x"}`); got.Code != 400 || !strings.Contains(got.Body.String(), "the JSON is an array") {
		t.Fatal("a JSON object is answered by the JSON importer", got.Code, got.Body.String())
	}
	if got := typed("text/csv", `[{"input":"x"}]`); got.Code != 400 {
		t.Fatal("a JSON body sent as text/csv was not read as a CSV", got.Code)
	}

	// Any bad row rejects the whole file, naming the line.
	for name, bad := range map[string]string{
		"schema":    "input\n\"{\"\"question\"\":\"\"ok\"\"}\"\n\"{\"\"city\"\":\"\"Paris\"\"}\"\n",
		"duplicate": "id,input\na,\"{\"\"question\"\":\"\"x\"\"}\"\na,\"{\"\"question\"\":\"\"y\"\"}\"\n",
		"column":    "input,answer\n\"{\"\"question\"\":\"\"x\"\"}\",y\n",
		"no input":  "id,expected_output\na,b\n",
		"empty":     "input\n",
		"metadata":  "input,metadata\n\"{\"\"question\"\":\"\"x\"\"}\",[1]\n",
	} {
		got := importCSV(bad)
		if got.Code != 400 {
			t.Fatalf("%s accepted: %d %s", name, got.Code, got.Body.String())
		}
		if name == "schema" && !strings.Contains(got.Body.String(), "line 3") {
			t.Fatalf("schema error does not name the line: %s", got.Body.String())
		}
	}
	if len(items()) != 4 {
		t.Fatal("a rejected file wrote items", len(items()))
	}
}

func TestDatasetItemsFromCapturesPostgres(t *testing.T) {
	var calls atomic.Int32
	upstream := fakeModelAndJudge(t, &calls)
	s, _, admin := ownershipFixture(t, upstream.URL)
	csrf := strings.Split(admin, ".")[1]
	write := func(method, path, body string) *httptest.ResponseRecorder {
		return adminProviderRequest(s, method, path, admin, csrf, body)
	}
	c := s.config.Load()
	c.Storage.DatabaseURLEnv = "TEST_OWNERSHIP_DATABASE_URL"
	t.Setenv("TEST_EVAL_ENCRYPTION_KEY", strings.Repeat("cd", 32))
	c.Storage.ProviderEncryptionKeyEnv = "TEST_EVAL_ENCRYPTION_KEY"
	for _, f := range []string{"chat_completions", "durable_usage", "evals", "eval_capture"} {
		c.Features[f] = true
	}
	c.Models = append(c.Models, config.Model{ID: "good", Capabilities: []string{"chat"}, Targets: []config.Target{{Provider: "a", Model: "good-model"}}})
	addTestTextPrices(c, "a", "good-model")
	c.Features["content_capture_evaluation"] = false
	var team, other store.Team
	json.Unmarshal(write("POST", "/api/admin/teams", `{"name":"Capture"}`).Body.Bytes(), &team)
	json.Unmarshal(write("POST", "/api/admin/teams", `{"name":"Other"}`).Body.Bytes(), &other)
	if got := write("PUT", "/api/v1/admin/evals/capture-policies/"+team.ID, `{"enabled":true,"sample_rate":1,"retention_days":7}`); got.Code != 200 {
		t.Fatalf("capture policy: %d %s", got.Code, got.Body.String())
	}
	k := write("POST", "/api/admin/keys", `{"alias":"cap","kind":"service_account","principal":"svc","team":"`+team.ID+`","allowed_models":["good"],"scopes":["route:chat"]}`)
	var key struct{ Secret string }
	json.Unmarshal(k.Body.Bytes(), &key)
	r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"good","messages":[{"role":"user","content":"capital of France?"}]}`))
	r.Header.Set("Authorization", "Bearer "+key.Secret)
	r.Header.Set("X-Request-Id", "cap-1")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	// The capture is stored off the request path.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for {
		if _, err := s.store.GetCapture(ctx, "", "cap-1", true, nil); err == nil {
			break
		}
		if ctx.Err() != nil {
			t.Fatal("capture never stored")
		}
		time.Sleep(50 * time.Millisecond)
	}
	var ds, foreign store.EvalDataset
	json.Unmarshal(write("POST", "/api/v1/admin/evals/datasets", `{"team_id":"`+team.ID+`","name":"from traffic"}`).Body.Bytes(), &ds)
	json.Unmarshal(write("POST", "/api/v1/admin/evals/datasets", `{"team_id":"`+other.ID+`","name":"elsewhere"}`).Body.Bytes(), &foreign)

	got := write("POST", "/api/v1/admin/evals/datasets/"+ds.ID+"/items/from-captures", `{"request_ids":["cap-1","cap-1"]}`)
	if got.Code != 200 || !strings.Contains(got.Body.String(), `"added":1`) {
		t.Fatal(got.Code, got.Body.String())
	}
	var detail struct {
		Items []store.EvalDatasetItem `json:"items"`
	}
	json.Unmarshal(adminGet(s, "/api/v1/admin/evals/datasets/"+ds.ID, admin).Body.Bytes(), &detail)
	if len(detail.Items) != 1 || detail.Items[0].ID != "req-cap-1" {
		t.Fatalf("item from capture: %+v", detail.Items)
	}
	item := detail.Items[0]
	if !strings.Contains(string(item.Input), `"messages"`) || !strings.Contains(string(item.Input), "capital of France") {
		t.Fatalf("input is not the captured conversation: %s", item.Input)
	}
	if len(item.ExpectedOutput) == 0 || !strings.Contains(string(item.Metadata), `"request_id":"cap-1"`) || !strings.Contains(string(item.Metadata), `"model":"good"`) {
		t.Fatalf("expected output or provenance missing: %+v", item)
	}
	// Opting out of the captured answer leaves the expected output empty.
	if got := write("POST", "/api/v1/admin/evals/datasets/"+ds.ID+"/items/from-captures", `{"request_ids":["cap-1"],"include_output":false}`); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	detail.Items = nil // Unmarshal keeps fields absent from the new body
	json.Unmarshal(adminGet(s, "/api/v1/admin/evals/datasets/"+ds.ID, admin).Body.Bytes(), &detail)
	if len(detail.Items) != 1 || len(detail.Items[0].ExpectedOutput) != 0 {
		t.Fatalf("include_output false: %+v", detail.Items)
	}
	// Another team's dataset never receives this team's traffic.
	if got := write("POST", "/api/v1/admin/evals/datasets/"+foreign.ID+"/items/from-captures", `{"request_ids":["cap-1"]}`); got.Code != 409 {
		t.Fatal("capture crossed teams", got.Code, got.Body.String())
	}
	for _, bad := range []string{`{"request_ids":["missing"]}`, `{"request_ids":[]}`, `{}`} {
		if got := write("POST", "/api/v1/admin/evals/datasets/"+ds.ID+"/items/from-captures", bad); got.Code != 404 && got.Code != 400 {
			t.Fatal("bad request accepted", bad, got.Code)
		}
	}
}
