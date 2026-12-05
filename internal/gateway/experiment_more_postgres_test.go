package gateway

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/store"
)

// Trials with per-item spread and pass@k/pass^k, items grouped
// by session (one conversation per session, judged per session), the task
// and judge parts of the cost, remote experiments (sync and callback,
// signed, behind the outbound guard) and comparison summaries through the
// team's chosen alias; another organization reaches none of it. With the
// analytics store engine, a session's results stay with the run.
func TestExperimentMorePostgres(t *testing.T)           { runExperimentMore(t, false) }
func TestExperimentMorePostgresClickHouse(t *testing.T) { runExperimentMore(t, true) }

func runExperimentMore(t *testing.T, analyticsStore bool) {
	l := newTracingLab(t, analyticsStore, true)
	ctx := t.Context()
	editLiveConfig(l.s, func(c *config.Config) {
		for _, f := range []string{evaltypes.ExperimentTracesFlag, "remote_experiments", "experiment_summaries", "session_tracking"} {
			c.Features[f] = true
		}
		c.Evaluation.RemoteExperiments.AllowLoopbackHTTP = true
	})
	var ds store.EvalDataset
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", "/api/v1/admin/evals/datasets", `{"team_id":"`+l.acmeTeam+`","name":"turns"}`); got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &ds) != nil {
		t.Fatal("dataset", got.Code, got.Body.String())
	}
	for id, body := range map[string]string{
		// metadata.turn orders the session against the item IDs.
		"a1": `{"input":"It has not arrived yet","metadata":{"session_id":"s1","turn":2}}`,
		"a2": `{"input":"Hello, I need help with my order","metadata":{"session_id":"s1","turn":1}}`,
		"b1": `{"input":"Capital of France?","expected_output":"Paris"}`,
	} {
		if got := l.do(l.acmeUser, l.acmeUserCSRF, "PUT", "/api/v1/admin/evals/datasets/"+ds.ID+"/items/"+id, body); got.Code != 200 {
			t.Fatal("item", id, got.Code, got.Body.String())
		}
	}
	waitRun := func(id string) {
		t.Helper()
		l.waitFor("run "+id, func() bool {
			return l.count(`SELECT count(*) FROM gateway_eval_runs WHERE id=$1 AND status IN('completed','failed')`, id) == 1
		})
	}

	// --- trials, sessions, cost split ---
	var run store.EvalRun
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", "/api/v1/admin/evals/runs", `{"name":"trials","dataset_id":"`+ds.ID+`","model":"public","trials":2,"evaluator_ids":["`+l.acmeEv.ID+`"],"session_evaluator_ids":["`+l.acmeEv.ID+`"]}`); got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &run) != nil {
		t.Fatal("run", got.Code, got.Body.String())
	}
	if run.Trials != 2 || !run.Sessions || run.Total != 6 {
		t.Fatalf("run %+v", run)
	}
	waitRun(run.ID)
	if n := l.count(`SELECT count(*) FROM gateway_eval_run_items WHERE run_id=$1 AND status='completed' AND trial IN(1,2)`, run.ID); n != 6 {
		t.Fatalf("%d completed trials, want 6", n)
	}
	// The session's second item carried its first turn, and the calls
	// share the session's header.
	if n := l.count(`SELECT count(DISTINCT session_id) FROM gateway_usage_events WHERE principal=$1 AND session_id LIKE $2`, "eval:"+run.ID, "exp-"+run.ID+"-s1:t%"); n != 2 {
		t.Fatalf("%d sessions on the request log, want 2", n)
	}
	l.up.mu.Lock()
	carried := 0
	for _, b := range l.up.chats {
		first, second := strings.Index(b, "Hello, I need help with my order"), strings.Index(b, "It has not arrived yet")
		if first >= 0 && second > first && strings.Contains(b, `"assistant"`) {
			carried++
		}
	}
	l.up.mu.Unlock()
	if carried != 2 {
		t.Fatalf("%d second turns carried the first, want 2", carried)
	}
	var sessions struct {
		Sessions []struct {
			SessionID string            `json:"session_id"`
			Items     []string          `json:"items"`
			Results   []store.EvalScore `json:"results"`
		} `json:"sessions"`
	}
	if got := adminGet(l.s, "/api/v1/admin/evals/runs/"+run.ID+"/sessions", l.acmeUser); got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &sessions) != nil || len(sessions.Sessions) != 2 || len(sessions.Sessions[0].Items) != 2 || !strings.HasPrefix(sessions.Sessions[0].Items[0], "a2") || len(sessions.Sessions[0].Results) != 1 || sessions.Sessions[0].Results[0].Status != "ok" {
		t.Fatal("sessions", got.Code, got.Body.String())
	}
	var trials struct {
		Items []struct {
			ItemID     string               `json:"item_id"`
			Trials     int                  `json:"trials"`
			Evaluators map[string]trialStat `json:"evaluators"`
		} `json:"items"`
		Evaluators map[string]struct {
			PassAtK  *float64 `json:"pass_at_k"`
			PassAllK *float64 `json:"pass_all_k"`
		} `json:"evaluators"`
	}
	if got := adminGet(l.s, "/api/v1/admin/evals/runs/"+run.ID+"/trials", l.acmeUser); got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &trials) != nil || len(trials.Items) != 3 || trials.Items[0].Trials != 2 {
		t.Fatal("trials", got.Code, got.Body.String())
	}
	st := trials.Items[0].Evaluators["helpful"]
	if st.Mean == nil || st.StdDev == nil || st.PassAtK == nil || !*st.PassAtK || trials.Evaluators["helpful"].PassAllK == nil {
		t.Fatalf("trial stats %+v %+v", st, trials.Evaluators)
	}
	var detail struct {
		Run   store.EvalRun       `json:"run"`
		Items []store.EvalRunItem `json:"items"`
	}
	if got := adminGet(l.s, "/api/v1/admin/evals/runs/"+run.ID, l.acmeUser); got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &detail) != nil {
		t.Fatal("detail", got.Code)
	}
	tc, jc := detail.Run.TaskCost, detail.Run.JudgeCost
	if tc == nil || jc == nil || tc.Requests != 6 || jc.Requests != 8 || detail.Run.Cost == nil || detail.Run.Cost.Requests != 14 || !closeDecimal(t, tc.KnownUSD, jc.KnownUSD, detail.Run.Cost.KnownUSD) {
		t.Fatalf("cost split %+v %+v of %+v", tc, jc, detail.Run.Cost)
	}
	if detail.Items[0].TaskCost == nil || detail.Items[0].TaskCost.Requests != 1 {
		t.Fatalf("item cost split %+v", detail.Items[0])
	}
	for _, path := range []string{"/trials", "/sessions"} {
		if got := adminGet(l.s, "/api/v1/admin/evals/runs/"+run.ID+path, l.globexUser); got.Code != 404 {
			t.Fatal("Globex read", path, got.Code)
		}
	}

	// --- remote experiments ---
	var mu sync.Mutex
	var secret string
	signed, calls := 0, 0
	mode := "sync"
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		calls++
		sig := r.Header.Get("X-Gateway-Signature")
		parts := strings.Split(sig, ",")
		if len(parts) == 2 && strings.HasPrefix(parts[0], "t=") {
			mac := hmac.New(sha256.New, []byte(secret))
			mac.Write([]byte(strings.TrimPrefix(parts[0], "t=") + "."))
			mac.Write(raw)
			if parts[1] == "v1="+hex.EncodeToString(mac.Sum(nil)) {
				signed++
			}
		}
		m := mode
		mu.Unlock()
		if m == "callback" {
			w.WriteHeader(202)
			return
		}
		var in struct {
			Items []remoteItem `json:"items"`
		}
		_ = json.Unmarshal(raw, &in)
		out := []remoteOutput{}
		for _, it := range in.Items {
			out = append(out, remoteOutput{ItemID: it.ItemID, Output: "remote answer to " + it.ItemID})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"outputs": out})
	}))
	t.Cleanup(endpoint.Close)
	var created struct {
		Endpoint store.RemoteEndpoint `json:"endpoint"`
		Secret   string               `json:"signing_secret"`
	}
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", "/api/v1/admin/evals/remote-endpoints", `{"team_id":"`+l.acmeTeam+`","name":"app","url":"http://10.0.0.5/run"}`); got.Code != 400 {
		t.Fatal("a private http URL was accepted", got.Code)
	}
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", "/api/v1/admin/evals/remote-endpoints", `{"team_id":"`+l.acmeTeam+`","name":"app","url":"`+endpoint.URL+`/run?key=1"}`); got.Code != 400 {
		t.Fatal("a URL with a query string was accepted", got.Code)
	}
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", "/api/v1/admin/evals/remote-endpoints", `{"team_id":"`+l.acmeTeam+`","name":"app","url":"`+endpoint.URL+`/run","batch_size":2,"concurrency":2}`); got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &created) != nil || !strings.HasPrefix(created.Secret, "whsec_") {
		t.Fatal("endpoint", got.Code, got.Body.String())
	}
	mu.Lock()
	secret = created.Secret
	mu.Unlock()
	if got := adminGet(l.s, "/api/v1/admin/evals/remote-endpoints", l.acmeUser); got.Code != 200 || strings.Contains(got.Body.String(), "whsec_") {
		t.Fatal("the secret was listed", got.Body.String())
	}
	if got := adminGet(l.s, "/api/v1/admin/evals/remote-endpoints", l.globexUser); got.Code != 200 || strings.Contains(got.Body.String(), created.Endpoint.ID) {
		t.Fatal("Globex listed Acme's endpoint")
	}
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", "/api/v1/admin/evals/runs", `{"name":"remote","dataset_id":"`+ds.ID+`","remote_endpoint_id":"`+created.Endpoint.ID+`","session_evaluator_ids":["`+l.acmeEv.ID+`"]}`); got.Code != 400 {
		t.Fatal("a remote run took session judges", got.Code)
	}
	var rrun store.EvalRun
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", "/api/v1/admin/evals/runs", `{"name":"remote","dataset_id":"`+ds.ID+`","remote_endpoint_id":"`+created.Endpoint.ID+`","evaluator_ids":["`+l.acmeEv.ID+`"]}`); got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &rrun) != nil {
		t.Fatal("remote run", got.Code, got.Body.String())
	}
	// A run that asks for neither trials nor sessions runs the items once,
	// alone, though they carry session IDs.
	if rrun.Sessions || rrun.Trials != 1 || rrun.Total != 3 {
		t.Fatalf("plain run %+v", rrun)
	}
	waitRun(rrun.ID)
	detail.Items = nil
	if got := adminGet(l.s, "/api/v1/admin/evals/runs/"+rrun.ID, l.acmeUser); got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &detail) != nil || detail.Run.Status != "completed" || len(detail.Items) != 3 {
		t.Fatal("remote detail", got.Code, got.Body.String())
	}
	for _, it := range detail.Items {
		if it.Status != "completed" || it.Output != "remote answer to "+it.ItemID || it.TraceID == "" || len(it.Scores) != 1 || it.Scores[0].JudgeTraceID != it.TraceID {
			t.Fatalf("remote item %+v", it)
		}
	}
	mu.Lock()
	if calls != 2 || signed != 2 {
		t.Fatalf("%d calls, %d signed; want 2 batches, both signed", calls, signed)
	}
	mode = "callback"
	mu.Unlock()
	if got := l.do(l.globexUser, l.globexUserCSRF, "POST", "/api/v1/admin/evals/runs", `{"name":"steal","dataset_id":"`+ds.ID+`","remote_endpoint_id":"`+created.Endpoint.ID+`"}`); got.Code < 400 {
		t.Fatal("Globex ran Acme's endpoint", got.Code)
	}
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "PUT", "/api/v1/admin/evals/remote-endpoints/"+created.Endpoint.ID, `{"name":"app","url":"`+endpoint.URL+`/run","mode":"callback","batch_size":3}`); got.Code != 200 {
		t.Fatal("endpoint update", got.Code, got.Body.String())
	}
	var crun struct {
		store.EvalRun
		RunToken string `json:"run_token"`
	}
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", "/api/v1/admin/evals/runs", `{"name":"callback","dataset_id":"`+ds.ID+`","remote_endpoint_id":"`+created.Endpoint.ID+`"}`); got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &crun) != nil || !strings.HasPrefix(crun.RunToken, "rrt_") || got.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("callback run", got.Code, got.Body.String())
	}
	callback := func(token, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/v1/eval-remote/runs/"+crun.ID+"/items", strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		l.s.Handler().ServeHTTP(w, r)
		return w
	}
	l.waitFor("the callback run sent", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return calls >= 3
	})
	if got := callback("rrt_wrong", `{"items":[{"item_id":"b1","output":"x"}]}`); got.Code != 401 {
		t.Fatal("a wrong run token was accepted", got.Code)
	}
	if got := callback(crun.RunToken, `{"items":[{"item_id":"a1","output":"posted a1"},{"item_id":"a2","output":"posted a2"},{"item_id":"b1","output":"posted b1"},{"item_id":"zz","output":"nope"}]}`); got.Code != 200 || !strings.Contains(got.Body.String(), `"accepted":3`) {
		t.Fatal("callback", got.Code, got.Body.String())
	}
	waitRun(crun.ID)
	if n := l.count(`SELECT count(*) FROM gateway_eval_run_items WHERE run_id=$1 AND status='completed' AND output LIKE 'posted %' AND trace_id IS NOT NULL`, crun.ID); n != 3 {
		t.Fatalf("%d callback items completed", n)
	}

	// --- comparison summary ---
	body := `{"runs":["` + run.ID + `","` + rrun.ID + `"],"baseline":"` + run.ID + `"}`
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", "/api/v1/admin/evals/compare-summary", body); got.Code != 409 {
		t.Fatal("a summary ran without a chosen alias", got.Code, got.Body.String())
	}
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "PUT", "/api/v1/admin/evals/summary-settings/"+l.acmeTeam, `{"model":"judge"}`); got.Code != 200 {
		t.Fatal("summary alias", got.Code, got.Body.String())
	}
	if got := l.do(l.globexUser, l.globexUserCSRF, "PUT", "/api/v1/admin/evals/summary-settings/"+l.acmeTeam, `{"model":"judge"}`); got.Code != 403 {
		t.Fatal("Globex chose Acme's summary alias", got.Code)
	}
	var est struct {
		Model    string         `json:"model"`
		Estimate map[string]any `json:"estimate"`
	}
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", "/api/v1/admin/evals/compare-summary", strings.Replace(body, "}", `,"dry_run":true}`, 1)); got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &est) != nil || est.Model != "judge" || est.Estimate["max_usd"] == nil {
		t.Fatal("summary estimate", got.Code, got.Body.String())
	}
	l.up.mu.Lock()
	before := len(l.up.chats)
	l.up.mu.Unlock()
	var sum struct {
		Summary   string `json:"summary"`
		RequestID string `json:"request_id"`
	}
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", "/api/v1/admin/evals/compare-summary", body); got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &sum) != nil || sum.Summary == "" {
		t.Fatal("summary", got.Code, got.Body.String())
	}
	l.up.mu.Lock()
	sent := strings.Join(l.up.chats[before:], "\n")
	l.up.mu.Unlock()
	if strings.Contains(sent, "Capital of France") || strings.Contains(sent, "remote answer") || !strings.Contains(sent, "pass_rate") {
		t.Fatal("the summary call carried item content or lacked the figures", sent)
	}
	time.Sleep(300 * time.Millisecond)
	if n := l.count(`SELECT count(*) FROM gateway_usage_events WHERE request_id=$1 AND origin='helper' AND helper_kind='experiment_summary' AND team=$2`, sum.RequestID, l.acmeTeam); n != 1 {
		t.Fatalf("the summary is not one helper call of the team (%d)", n)
	}
	if got := l.do(l.globexUser, l.globexUserCSRF, "POST", "/api/v1/admin/evals/compare-summary", body); got.Code != 404 {
		t.Fatal("Globex summarized Acme's runs", got.Code)
	}
	_ = ctx
}

// closeDecimal reports a+b == total within a rounding error.
func closeDecimal(t *testing.T, a, b, total string) bool {
	t.Helper()
	var x, y, z float64
	for _, p := range []struct {
		s string
		v *float64
	}{{a, &x}, {b, &y}, {total, &z}} {
		if err := json.Unmarshal([]byte(p.s), p.v); err != nil {
			t.Fatal(err)
		}
	}
	d := x + y - z
	return d < 1e-12 && d > -1e-12
}
