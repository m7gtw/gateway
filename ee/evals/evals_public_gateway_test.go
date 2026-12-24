package evals

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/gatewaytest"
	"github.com/m7gtw/gateway/internal/store"
)

// TestPublicEvalsAPIPostgres drives the SDK/CI flow through the real
// handlers: two teams with datasets of the same name, keys with and without
// the new scopes, runs opened by the API, item links with the ledger, scores
// and the console comparison reading the API runs.
func TestPublicEvalsAPIPostgres(t *testing.T) {
	var calls atomic.Int32
	upstream := gatewaytest.FakeModelAndJudge(t, &calls)
	s, db, admin := ownershipFixture(t, upstream.URL)
	csrf := strings.Split(admin, ".")[1]
	write := func(method, path, body string) *httptest.ResponseRecorder {
		return adminRequest(s, method, path, admin, csrf, body)
	}
	c := gatewaytest.Running(s)
	c.Storage.DatabaseURLEnv = "TEST_OWNERSHIP_DATABASE_URL"
	c.Features["chat_completions"], c.Features["evals"] = true, true
	c.Models = append(c.Models, config.Model{ID: "good", Capabilities: []string{"chat"}, Targets: []config.Target{{Provider: "a", Model: "good-model"}}})
	gatewaytest.AddTextPrices(c, "a", "good-model")
	var team, other store.Team
	json.Unmarshal(write("POST", "/api/admin/teams", `{"name":"Quality"}`).Body.Bytes(), &team)
	json.Unmarshal(write("POST", "/api/admin/teams", `{"name":"Elsewhere"}`).Body.Bytes(), &other)
	dataset := func(teamID, name string) store.EvalDataset {
		var d store.EvalDataset
		got := write("POST", "/api/v1/admin/evals/datasets", `{"team_id":"`+teamID+`","name":"`+name+`"}`)
		if got.Code != 201 {
			t.Fatal(got.Code, got.Body.String())
		}
		json.Unmarshal(got.Body.Bytes(), &d)
		return d
	}
	putItem := func(d store.EvalDataset, id, body string) {
		if got := write("PUT", "/api/v1/admin/evals/datasets/"+d.ID+"/items/"+id, body); got.Code != 200 {
			t.Fatal(got.Code, got.Body.String())
		}
	}
	ds := dataset(team.ID, "capitals")
	putItem(ds, "fr", `{"input":"Capital of France?","expected_output":"Paris"}`)
	putItem(ds, "de", `{"input":"Capital of Germany?","expected_output":"Berlin"}`)
	slashed := dataset(team.ID, "qa/set v1")
	putItem(slashed, "q1", `{"input":"hi"}`)
	theirs := dataset(other.ID, "capitals")
	putItem(theirs, "fr", `{"input":"Their France","expected_output":"Their Paris"}`)
	onlyTheirs := dataset(other.ID, "secret-set")
	putItem(onlyTheirs, "x", `{"input":"x"}`)
	if write("POST", "/api/v1/admin/evals/score-configs", `{"team_id":"`+team.ID+`","name":"correct","data_type":"boolean"}`).Code != 201 {
		t.Fatal("score config")
	}

	newKey := func(teamID string, scopes ...string) (string, string) {
		list, _ := json.Marshal(scopes)
		got := write("POST", "/api/admin/keys", `{"alias":"ci","kind":"service_account","principal":"ci","team":"`+teamID+`","allowed_models":["good"],"scopes":`+string(list)+`}`)
		if got.Code != 201 {
			t.Fatal(got.Code, got.Body.String())
		}
		var k struct {
			Key    struct{ ID string } `json:"key"`
			Secret string              `json:"secret"`
		}
		json.Unmarshal(got.Body.Bytes(), &k)
		return k.Key.ID, k.Secret
	}
	_, reader := newKey(team.ID, "evals:read")
	_, writer := newKey(team.ID, "route:chat", "evals:read", "evals:write", "scores:write")
	_, writeOnly := newKey(team.ID, "evals:write")
	_, plain := newKey(team.ID, "route:chat", "scores:write")
	revokedID, revoked := newKey(team.ID, "evals:read", "evals:write")
	_, otherKey := newKey(other.ID, "route:chat", "evals:read", "evals:write", "scores:write")
	// each key write refreshes and republishes the configuration,
	// so c is no longer the snapshot the handlers read: a later change goes
	// to the base and to the current snapshot.
	editConfig := func(change func(*config.Config)) {
		base, running := gatewaytest.Base(s), gatewaytest.Running(s)
		change(base)
		if running != base {
			change(running)
		}
	}
	call := func(key, method, path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+key)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	chat := func(key, requestID, model string) int {
		r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"`+model+`","messages":[{"role":"user","content":"Capital of France?"}]}`))
		r.Header.Set("Authorization", "Bearer "+key)
		r.Header.Set("X-Request-Id", requestID)
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w.Code
	}
	expect := func(got *httptest.ResponseRecorder, code int, why string) {
		t.Helper()
		if got.Code != code {
			t.Fatalf("%s: %d %s", why, got.Code, got.Body.String())
		}
	}
	codeOf := func(got *httptest.ResponseRecorder) string {
		var p struct {
			Error struct{ Code string } `json:"error"`
		}
		json.Unmarshal(got.Body.Bytes(), &p)
		return p.Error.Code
	}

	// Flag off (evals on): every new route is absent, /v1/scores is not.
	for _, path := range []string{"/v1/datasets", "/v1/datasets/capitals", "/v1/datasets/capitals/items", "/v1/datasets/capitals/runs", "/v1/datasets/capitals/runs/x"} {
		expect(call(writer, "GET", path, ""), 404, "flag off "+path)
	}
	expect(call(writer, "POST", "/v1/dataset-runs", `{"dataset_name":"capitals","name":"v0"}`), 404, "flag off create")
	expect(call(writer, "POST", "/v1/dataset-run-items", `{}`), 404, "flag off link")
	editConfig(func(c *config.Config) { c.Features["evals_public_api"] = true })
	editConfig(func(c *config.Config) { c.Features["evals"] = false })
	expect(call(writer, "GET", "/v1/datasets", ""), 404, "evals off")
	editConfig(func(c *config.Config) { c.Features["evals"] = true })

	// Scopes: none, read-only, write-only and revoked keys.
	expect(call(plain, "GET", "/v1/datasets", ""), 403, "no evals:read")
	expect(call(plain, "POST", "/v1/dataset-runs", `{"dataset_name":"capitals","name":"v0"}`), 403, "no evals:write")
	expect(call(writeOnly, "GET", "/v1/datasets", ""), 403, "write does not imply read")
	expect(call(reader, "POST", "/v1/dataset-runs", `{"dataset_name":"capitals","name":"v0"}`), 403, "read cannot write")
	expect(call(reader, "POST", "/v1/dataset-run-items", `{"run_id":"run_x","item_id":"fr","output":"x"}`), 403, "read cannot link")
	expect(call(revoked, "GET", "/v1/datasets", ""), 200, "before revocation")
	expect(write("POST", "/api/admin/keys/"+revokedID+"/revoke", ""), 204, "revoke")
	expect(call(revoked, "GET", "/v1/datasets", ""), 401, "revoked key")

	// Datasets: only the key's team, paginated; names resolve per team.
	var page struct {
		Data []store.EvalDataset `json:"data"`
		Meta evalPageMeta        `json:"meta"`
	}
	json.Unmarshal(call(reader, "GET", "/v1/datasets", "").Body.Bytes(), &page)
	if page.Meta.TotalItems != 2 || len(page.Data) != 2 || strings.Contains(fmtIDs(page.Data), theirs.ID) {
		t.Fatalf("datasets of the team: %+v", page)
	}
	if page.Meta != (evalPageMeta{Page: 1, Limit: 50, TotalItems: 2, TotalPages: 1}) {
		t.Fatalf("first page meta: %+v", page.Meta)
	}
	json.Unmarshal(call(reader, "GET", "/v1/datasets?limit=1&page=2", "").Body.Bytes(), &page)
	if len(page.Data) != 1 || page.Meta != (evalPageMeta{Page: 2, Limit: 1, TotalItems: 2, TotalPages: 2}) {
		t.Fatalf("second page: %+v", page)
	}
	json.Unmarshal(call(reader, "GET", "/v1/datasets?page=3&limit=1", "").Body.Bytes(), &page)
	if len(page.Data) != 0 || page.Meta.TotalItems != 2 {
		t.Fatalf("page past the end: %+v", page)
	}
	for _, q := range []string{"limit=0", "limit=101", "page=0", "page=x", "limit=1.5"} {
		expect(call(reader, "GET", "/v1/datasets?"+q, ""), 400, q)
	}
	var one store.EvalDataset
	json.Unmarshal(call(reader, "GET", "/v1/datasets/capitals", "").Body.Bytes(), &one)
	if one.ID != ds.ID || one.Items != 2 {
		t.Fatalf("own capitals: %+v", one)
	}
	json.Unmarshal(call(otherKey, "GET", "/v1/datasets/capitals", "").Body.Bytes(), &one)
	if one.ID != theirs.ID {
		t.Fatal("the same name resolved across teams", one.ID)
	}
	expect(call(reader, "GET", "/v1/datasets/secret-set", ""), 404, "other team's dataset")
	expect(call(reader, "GET", "/v1/datasets/secret-set/items", ""), 404, "other team's items")
	expect(call(reader, "GET", "/v1/datasets/"+url.PathEscape("qa/set v1"), ""), 200, "escaped name")

	// Items: a page returns its instant; that instant reads the same version
	// after an edit.
	var items struct {
		Data []store.EvalDatasetItem `json:"data"`
		Meta evalPageMeta            `json:"meta"`
		AsOf string                  `json:"as_of"`
	}
	json.Unmarshal(call(reader, "GET", "/v1/datasets/capitals/items?limit=1", "").Body.Bytes(), &items)
	if len(items.Data) != 1 || items.Data[0].ID != "de" || items.Meta.TotalPages != 2 || items.AsOf == "" {
		t.Fatalf("items page 1: %+v", items)
	}
	asOf := items.AsOf
	putItem(ds, "fr", `{"input":"Capital of France, please?","expected_output":"Paris"}`)
	json.Unmarshal(call(reader, "GET", "/v1/datasets/capitals/items?limit=1&page=2&as_of="+url.QueryEscape(asOf), "").Body.Bytes(), &items)
	if len(items.Data) != 1 || items.Data[0].ID != "fr" || string(items.Data[0].Input) != `"Capital of France?"` {
		t.Fatalf("pinned page 2: %+v", items)
	}
	json.Unmarshal(call(reader, "GET", "/v1/datasets/capitals/items", "").Body.Bytes(), &items)
	if len(items.Data) != 2 || string(items.Data[1].Input) != `"Capital of France, please?"` {
		t.Fatalf("current items: %+v", items)
	}
	expect(call(reader, "GET", "/v1/datasets/capitals/items?as_of=yesterday", ""), 400, "bad as_of")

	// Runs: created by the API, unique by name within the dataset.
	var run publicRun
	created := call(writer, "POST", "/v1/dataset-runs", `{"dataset_name":"capitals","name":"prompt-a","description":"short prompt","metadata":{"commit":"abc"},"model":"good"}`)
	expect(created, 201, "create run")
	json.Unmarshal(created.Body.Bytes(), &run)
	if run.Origin != "api" || run.Status != "completed" || run.DatasetName != "capitals" || run.Total != 0 || !strings.Contains(created.Body.String(), `"metadata":{"commit":"abc"}`) {
		t.Fatalf("run: %s", created.Body.String())
	}
	if strings.Contains(created.Body.String(), "created_by") || strings.Contains(created.Body.String(), "evaluators") {
		t.Fatal("run view leaks creator or evaluators", created.Body.String())
	}
	got := call(writer, "POST", "/v1/dataset-runs", `{"dataset_name":"capitals","name":"prompt-a"}`)
	expect(got, 409, "duplicate run name")
	expect(call(otherKey, "POST", "/v1/dataset-runs", `{"dataset_name":"capitals","name":"prompt-a"}`), 201, "same name in the other team's own dataset")
	expect(call(otherKey, "POST", "/v1/dataset-runs", `{"dataset_name":"qa/set v1","name":"x"}`), 404, "another team's dataset name")
	for _, body := range []string{`{"dataset_name":"capitals","name":""}`, `{"dataset_name":"capitals","name":"v","metadata":[1]}`, `{"dataset_name":"capitals","name":"v","extra":1}`} {
		expect(call(writer, "POST", "/v1/dataset-runs", body), 400, body)
	}

	// Links with the ledger: the key's own request gives latency and tokens.
	if chat(writer, "ci-fr-1", "good") != 200 || chat(otherKey, "ci-other-1", "good") != 200 {
		t.Fatal("chat")
	}
	link := func(key, body string) *httptest.ResponseRecorder {
		return call(key, "POST", "/v1/dataset-run-items", body)
	}
	var linked struct {
		Item publicRunItem     `json:"item"`
		Run  map[string]string `json:"run"`
	}
	got = link(writer, `{"run_id":"`+run.ID+`","item_id":"fr","output":"Paris","request_id":"ci-fr-1"}`)
	expect(got, 201, "link")
	json.Unmarshal(got.Body.Bytes(), &linked)
	if linked.Item.InputTokens != 5 || linked.Item.OutputTokens != 3 || linked.Item.Status != "completed" || linked.Item.ScoreTarget != run.ID+"/fr" || string(linked.Item.Input) != `"Capital of France, please?"` {
		t.Fatalf("linked item reads the run's dataset version and the ledger: %s", got.Body.String())
	}
	got = link(writer, `{"run_id":"`+run.ID+`","item_id":"fr","output":"Paris!","request_id":"ci-fr-1"}`)
	expect(got, 200, "relink replaces")
	// One of the dataset's two items is linked; the run must say it
	// pinned two items, not read as a finished 1/1.
	got = call(reader, "GET", "/v1/datasets/capitals/runs/"+run.ID, "")
	expect(got, 200, "partial run")
	var partial struct {
		Run struct {
			Total        int `json:"total"`
			DatasetItems int `json:"dataset_items"`
		} `json:"run"`
	}
	json.Unmarshal(got.Body.Bytes(), &partial)
	if partial.Run.DatasetItems != 2 || partial.Run.Total > 1 {
		t.Fatalf("partial run reports %d of %d items: %s", partial.Run.Total, partial.Run.DatasetItems, got.Body.String())
	}
	// The ledger row lands after the response, so a CI loop that links
	// right after reading the answer must not be told the request is unknown.
	// The link waits for a request that appears a moment later.
	linkWait := ledgerLinkWait
	t.Cleanup(func() { ledgerLinkWait = linkWait })
	ledgerLinkWait = 5 * time.Second
	late := make(chan int, 1)
	go func() {
		time.Sleep(400 * time.Millisecond)
		late <- chat(writer, "ci-late-1", "good")
	}()
	got = link(writer, `{"run_id":"`+run.ID+`","item_id":"fr","output":"Paris!","request_id":"ci-late-1"}`)
	if got.Code != 201 && got.Code != 200 {
		t.Fatalf("link before the ledger row exists: %d %s", got.Code, got.Body.String())
	}
	if code := <-late; code != 200 {
		t.Fatal("late chat", code)
	}
	ledgerLinkWait = 300 * time.Millisecond
	for why, body := range map[string]string{
		"other team's request": `{"run_id":"` + run.ID + `","item_id":"de","output":"Berlin","request_id":"ci-other-1"}`,
		"unknown request":      `{"run_id":"` + run.ID + `","item_id":"de","output":"Berlin","request_id":"nope"}`,
	} {
		got = link(writer, body)
		if got.Code != 400 || codeOf(got) != "request_not_found" {
			t.Fatalf("%s: %d %s", why, got.Code, got.Body.String())
		}
	}
	for why, body := range map[string]string{
		"latency with request": `{"run_id":"` + run.ID + `","item_id":"de","output":"B","request_id":"ci-fr-1","latency_ms":5}`,
		"output and error":     `{"run_id":"` + run.ID + `","item_id":"de","output":"B","error":"boom"}`,
		"neither":              `{"run_id":"` + run.ID + `","item_id":"de"}`,
		"run id and name":      `{"run_id":"` + run.ID + `","dataset_name":"capitals","run_name":"x","item_id":"de","output":"B"}`,
		"run id and metadata":  `{"run_id":"` + run.ID + `","run_metadata":{},"item_id":"de","output":"B"}`,
		"no run":               `{"item_id":"de","output":"B"}`,
		"name without dataset": `{"run_name":"x","item_id":"de","output":"B"}`,
		"bad item id":          `{"run_id":"` + run.ID + `","item_id":"a/b","output":"B"}`,
		"negative latency":     `{"run_id":"` + run.ID + `","item_id":"de","output":"B","latency_ms":-1}`,
		"huge latency":         `{"run_id":"` + run.ID + `","item_id":"de","output":"B","latency_ms":3600001}`,
		"long error":           `{"run_id":"` + run.ID + `","item_id":"de","error":"` + strings.Repeat("e", 2001) + `"}`,
		"spaced request":       `{"run_id":"` + run.ID + `","item_id":"de","output":"B","request_id":"a b"}`,
		"long request":         `{"run_id":"` + run.ID + `","item_id":"de","output":"B","request_id":"` + strings.Repeat("r", 129) + `"}`,
		"bad run name":         `{"dataset_name":"capitals","run_name":" x","item_id":"de","output":"B"}`,
	} {
		got = link(writer, body)
		if got.Code != 400 || codeOf(got) != "invalid_run_item" {
			t.Fatalf("%s: %d %s", why, got.Code, got.Body.String())
		}
	}
	got = link(writer, `{"run_id":"`+run.ID+`","item_id":"de","error":"timeout","latency_ms":30000}`)
	expect(got, 201, "failed item")
	json.Unmarshal(got.Body.Bytes(), &linked)
	if linked.Item.Status != "failed" || linked.Item.LatencyMS != 30000 {
		t.Fatalf("failed item: %s", got.Body.String())
	}
	// A request the gateway refused is a failure, never an output.
	if code := chat(writer, "ci-bad-1", "missing-model"); code < 400 {
		t.Fatal("unknown model answered", code)
	}
	if _, err := db.RequestLedger(context.Background(), "ci-bad-1"); err != nil {
		t.Fatal("refused request missing from the ledger", err)
	}
	expect(link(writer, `{"run_id":"`+run.ID+`","item_id":"de","output":"x","request_id":"ci-bad-1"}`), 400, "output on a failed request")
	got = link(writer, `{"run_id":"`+run.ID+`","item_id":"de","request_id":"ci-bad-1"}`)
	expect(got, 200, "failed request linked")
	json.Unmarshal(got.Body.Bytes(), &linked)
	if linked.Item.Status != "failed" || !strings.HasPrefix(linked.Item.Error, "request answered 4") {
		t.Fatalf("failed request: %s", got.Body.String())
	}
	link(writer, `{"run_id":"`+run.ID+`","item_id":"de","error":"timeout","latency_ms":30000}`)

	// Isolation: another team's key cannot reach this run.
	got = link(otherKey, `{"run_id":"`+run.ID+`","item_id":"fr","output":"x"}`)
	expect(got, 404, "other team links into the run")
	expect(call(otherKey, "GET", "/v1/datasets/capitals/runs/"+run.ID, ""), 404, "other team reads the run")

	// An item added after the run opened is outside its dataset version.
	putItem(ds, "it", `{"input":"Capital of Italy?","expected_output":"Rome"}`)
	got = link(writer, `{"run_id":"`+run.ID+`","item_id":"it","output":"Rome"}`)
	if got.Code != 404 || codeOf(got) != "item_not_found" {
		t.Fatalf("late item: %d %s", got.Code, got.Body.String())
	}

	// The first link to a new name opens the run, the next
	// links reuse it; a typo'd item opens nothing.
	got = link(writer, `{"dataset_name":"capitals","run_name":"typo-run","item_id":"nope","output":"x"}`)
	expect(got, 404, "typo opens no run")
	got = link(writer, `{"dataset_name":"capitals","run_name":"prompt-b","run_description":"chatty","item_id":"fr","output":"Lyon","latency_ms":900}`)
	expect(got, 201, "implicit run")
	json.Unmarshal(got.Body.Bytes(), &linked)
	runB := linked.Run["id"]
	got = link(writer, `{"dataset_name":"capitals","run_name":"prompt-b","item_id":"de","output":"Berlin","latency_ms":700}`)
	expect(got, 201, "reused run")
	json.Unmarshal(got.Body.Bytes(), &linked)
	if linked.Run["id"] != runB {
		t.Fatal("the run name opened a second run")
	}
	var runs struct {
		Data []publicRun  `json:"data"`
		Meta evalPageMeta `json:"meta"`
	}
	json.Unmarshal(call(reader, "GET", "/v1/datasets/capitals/runs", "").Body.Bytes(), &runs)
	if runs.Meta.TotalItems != 2 || runs.Data[0].ID != runB || runs.Data[0].Total != 2 || runs.Data[0].Done != 2 || runs.Data[1].Total != 2 || runs.Data[1].Failed != 1 || runs.Data[1].Done != 1 {
		t.Fatalf("runs: %+v", runs)
	}

	// Scores on run items reuse /v1/scores, team-checked.
	expect(call(writer, "POST", "/v1/scores", `{"name":"correct","value":1,"target":{"type":"run_item","id":"`+run.ID+`/fr"}}`), 201, "score A")
	expect(call(writer, "POST", "/v1/scores", `{"name":"correct","value":0,"target":{"type":"run_item","id":"`+runB+`/fr"}}`), 201, "score B")
	expect(call(writer, "POST", "/v1/scores", `{"name":"correct","value":1,"target":{"type":"run_item","id":"`+runB+`/de"}}`), 201, "score B de")
	expect(call(otherKey, "POST", "/v1/scores", `{"name":"correct","data_type":"boolean","value":1,"target":{"type":"run_item","id":"`+run.ID+`/fr"}}`), 400, "other team scores the run")

	// Reading a run back, by ID or name, with its items and scores.
	var detail struct {
		Run   publicRun       `json:"run"`
		Items []publicRunItem `json:"items"`
		Meta  evalPageMeta    `json:"meta"`
	}
	got = call(reader, "GET", "/v1/datasets/capitals/runs/prompt-a?limit=1&page=2", "")
	expect(got, 200, "run by name")
	json.Unmarshal(got.Body.Bytes(), &detail)
	if detail.Run.ID != run.ID || len(detail.Items) != 1 || detail.Items[0].ItemID != "fr" || len(detail.Items[0].Scores) != 1 || detail.Meta.TotalItems != 2 || detail.Items[0].Output != "Paris!" {
		t.Fatalf("run detail: %s", got.Body.String())
	}
	if strings.Contains(got.Body.String(), "created_by") || strings.Contains(got.Body.String(), "team_id") {
		t.Fatal("run detail leaks creators", got.Body.String())
	}
	expect(call(reader, "GET", "/v1/datasets/capitals/runs/"+runB, ""), 200, "run by ID")
	expect(call(reader, "GET", "/v1/datasets/qa%2Fset%20v1/runs/"+runB, ""), 404, "run of another dataset")

	// Console runs: never linkable, ambiguous names answer 409.
	snapshot, at, err := db.DatasetSnapshot(context.Background(), ds.ID)
	if err != nil {
		t.Fatal(err)
	}
	var consoleRuns []store.EvalRun
	for i := 0; i < 2; i++ {
		r, err := db.CreateRun(context.Background(), store.EvalRun{ID: evaltypes.EvalID("run"), TeamID: team.ID, Name: "nightly", DatasetID: ds.ID, DatasetAsOf: at, Model: "good", Evaluators: json.RawMessage(`[]`), CreatedBy: "user:x"}, snapshot, "user:x", "rid")
		if err != nil {
			t.Fatal(err)
		}
		consoleRuns = append(consoleRuns, r)
	}
	got = link(writer, `{"run_id":"`+consoleRuns[0].ID+`","item_id":"fr","output":"x"}`)
	if got.Code != 409 || codeOf(got) != "invalid_state" {
		t.Fatalf("console run linked: %d %s", got.Code, got.Body.String())
	}
	got = call(reader, "GET", "/v1/datasets/capitals/runs/nightly", "")
	if got.Code != 409 || codeOf(got) != "ambiguous_name" {
		t.Fatalf("ambiguous: %d %s", got.Code, got.Body.String())
	}
	expect(call(reader, "GET", "/v1/datasets/capitals/runs/"+consoleRuns[1].ID, ""), 200, "console run by ID")
	// An API run named like console runs is its own run.
	got = link(writer, `{"dataset_name":"capitals","run_name":"nightly","item_id":"fr","output":"x"}`)
	expect(got, 201, "API run named like console runs")
	json.Unmarshal(got.Body.Bytes(), &linked)
	nightly := linked.Run["id"]
	got = link(writer, `{"dataset_name":"capitals","run_name":"nightly","item_id":"fr","output":"y"}`)
	expect(got, 200, "the API run is reused, never a console run of that name")
	json.Unmarshal(got.Body.Bytes(), &linked)
	if linked.Run["id"] != nightly || nightly == consoleRuns[0].ID || nightly == consoleRuns[1].ID {
		t.Fatal("reused the wrong run", linked.Run, nightly)
	}

	// The console comparison and analytics read the API runs.
	cmp := adminRequest(s, "GET", "/api/v1/admin/evals/compare?runs="+run.ID+","+runB, admin, "", "")
	expect(cmp, 200, "compare")
	var compared struct {
		Runs []comparedRun `json:"runs"`
	}
	json.Unmarshal(cmp.Body.Bytes(), &compared)
	if len(compared.Runs) != 2 || compared.Runs[1].VsBase["correct"].Regressed != 1 || compared.Runs[1].Completed != 2 || compared.Runs[0].Origin != "api" {
		t.Fatalf("compare: %s", cmp.Body.String())
	}
	analytics := adminRequest(s, "GET", "/api/v1/admin/evals/score-analytics?team_id="+team.ID+"&name=correct&source=api", admin, "", "")
	expect(analytics, 200, "analytics")
	var stats struct {
		Stats struct {
			Count int `json:"count"`
		} `json:"stats"`
	}
	json.Unmarshal(analytics.Body.Bytes(), &stats)
	if !strings.Contains(analytics.Body.String(), `"count":3`) {
		t.Fatalf("analytics: %s", analytics.Body.String())
	}

	// The item limit holds, and a relink of a linked item still passes.
	maxItems := publicRunMaxItems
	t.Cleanup(func() { publicRunMaxItems = maxItems })
	publicRunMaxItems = 2
	putItem(ds, "es", `{"input":"Capital of Spain?"}`)
	got = link(writer, `{"dataset_name":"capitals","run_name":"full","item_id":"fr","output":"x"}`)
	expect(got, 201, "full 1")
	link(writer, `{"dataset_name":"capitals","run_name":"full","item_id":"de","output":"x"}`)
	got = link(writer, `{"dataset_name":"capitals","run_name":"full","item_id":"es","output":"x"}`)
	if got.Code != 409 || codeOf(got) != "run_full" {
		t.Fatalf("limit: %d %s", got.Code, got.Body.String())
	}
	expect(link(writer, `{"dataset_name":"capitals","run_name":"full","item_id":"de","output":"y"}`), 200, "relink at the limit")

	// A key without a team cannot use the API.
	h := sha256.Sum256([]byte("teamless-secret-with-entropy"))
	editConfig(func(c *config.Config) {
		c.Keys = append(c.Keys, config.Key{ID: "teamless", Principal: "teamless", Kind: "service_account", SHA256: hex.EncodeToString(h[:]), AllowedModels: []string{"good"}, Scopes: []string{"evals:read"}})
	})
	got = call("teamless-secret-with-entropy", "GET", "/v1/datasets", "")
	if got.Code != 403 || codeOf(got) != "team_required" {
		t.Fatalf("teamless key: %d %s", got.Code, got.Body.String())
	}
}

func fmtIDs(ds []store.EvalDataset) string {
	ids := []string{}
	for _, d := range ds {
		ids = append(ids, d.ID)
	}
	return strings.Join(ids, ",")
}
