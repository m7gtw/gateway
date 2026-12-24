package gateway

import (
	"context"
	"encoding/json"
	"math"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"

	"github.com/jackc/pgx/v5"
)

func TestAnalyticsIntervalKeepsSeriesShort(t *testing.T) {
	day := 24 * time.Hour
	for d, want := range map[time.Duration]string{time.Hour: "hour", 48 * time.Hour: "hour", 49 * time.Hour: "day", 120 * day: "day", 121 * day: "week"} {
		if got := store.AnalyticsInterval(d); got != want {
			t.Fatalf("%s: %s, want %s", d, got, want)
		}
	}
	if store.IntervalBuckets(30*day, "hour") != 721 || store.IntervalBuckets(7*day, "day") != 8 || store.IntervalBuckets(day, "minute") != 0 {
		t.Fatal(store.IntervalBuckets(30*day, "hour"), store.IntervalBuckets(7*day, "day"))
	}
}

func TestEvalsCompareAndAnalyticsPostgres(t *testing.T) {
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
	if got := adminGet(s, "/api/v1/admin/evals/evaluator-templates", admin); got.Code != 404 {
		t.Fatal("templates with the flag off", got.Code)
	}
	c.Features["evals"] = true
	var team, other store.Team
	json.Unmarshal(write("POST", "/api/admin/teams", `{"name":"Quality"}`).Body.Bytes(), &team)
	json.Unmarshal(write("POST", "/api/admin/teams", `{"name":"Elsewhere"}`).Body.Bytes(), &other)

	var tpl struct {
		Data []evaluatorTemplate `json:"data"`
	}
	json.Unmarshal(adminGet(s, "/api/v1/admin/evals/evaluator-templates", admin).Body.Bytes(), &tpl)
	// Without code_evaluators the gallery is the eight judges of before.
	if len(tpl.Data) != 8 || tpl.Data[0].Output.DataType == "" {
		t.Fatal("templates", tpl.Data)
	}

	dataset := func(name string) store.EvalDataset {
		var ds store.EvalDataset
		json.Unmarshal(write("POST", "/api/v1/admin/evals/datasets", `{"team_id":"`+team.ID+`","name":"`+name+`"}`).Body.Bytes(), &ds)
		write("PUT", "/api/v1/admin/evals/datasets/"+ds.ID+"/items/fr", `{"input":"Capital of France?","expected_output":"Paris"}`)
		write("PUT", "/api/v1/admin/evals/datasets/"+ds.ID+"/items/de", `{"input":"Capital of Germany?","expected_output":"Berlin"}`)
		return ds
	}
	ds, otherDS := dataset("capitals"), dataset("capitals-2")
	var ev store.EvalEvaluator
	json.Unmarshal(write("POST", "/api/v1/admin/evals/evaluators", `{"team_id":"`+team.ID+`","name":"correct","judge_model":"judge","prompt":"Expected: {{expected}}\nAnswer: {{output}}\nIs the answer correct?","output":{"data_type":"boolean"}}`).Body.Bytes(), &ev)
	run := func(model string, d store.EvalDataset, prompt ...string) store.EvalRun {
		var r store.EvalRun
		got := write("POST", "/api/v1/admin/evals/runs", `{"name":"`+model+`","dataset_id":"`+d.ID+`","model":"`+model+`","prompt_id":"`+strings.Join(prompt, "")+`","evaluator_ids":["`+ev.ID+`"]}`)
		json.Unmarshal(got.Body.Bytes(), &r)
		if got.Code != 201 {
			t.Fatal(got.Code, got.Body.String())
		}
		for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
			var detail struct {
				Run store.EvalRun `json:"run"`
			}
			json.Unmarshal(adminGet(s, "/api/v1/admin/evals/runs/"+r.ID, admin).Body.Bytes(), &detail)
			if detail.Run.Status == "completed" {
				return detail.Run
			}
		}
		t.Fatal("run did not finish")
		return r
	}
	// The judge sees the expected answer, so "fr" always passes; "de" passes
	// only for the model that says Paris everywhere (the fake judge's rule).
	good, bad, good2, elsewhere := run("good", ds), run("bad", ds), run("good", ds), run("good", otherDS)
	// Reviewers corrected run items differently: a correction is
	// not a score that moves, so the tallies below stay as they were.
	for runID, text := range map[string]string{good.ID: "Berlin.", bad.ID: "Berlin, Germany."} {
		if g := write("POST", "/api/v1/admin/evals/scores", `{"team_id":"`+team.ID+`","name":"output","data_type":"correction","string_value":"`+text+`","target":{"type":"run_item","id":"`+runID+`/de"}}`); g.Code != 201 {
			t.Fatal("run item correction", g.Code, g.Body.String())
		}
	}

	type comparison struct {
		Baseline   string `json:"baseline"`
		SameItems  bool   `json:"same_items"`
		TotalItems int    `json:"total_items"`
		Runs       []struct {
			ID        string                       `json:"id"`
			Completed int                          `json:"completed"`
			P50       *int64                       `json:"p50_latency_ms"`
			Scores    map[string]runScoreAggregate `json:"scores"`
			VsBase    map[string]scoreTally        `json:"vs_baseline"`
		} `json:"runs"`
		Items  []comparedItem   `json:"items"`
		Charts comparisonCharts `json:"charts"`
	}
	compare := func(query, session string) (int, comparison) {
		got := adminGet(s, "/api/v1/admin/evals/compare?"+query, session)
		var out comparison
		json.Unmarshal(got.Body.Bytes(), &out)
		return got.Code, out
	}
	code, cmp := compare("runs="+good.ID+","+bad.ID+","+good2.ID, admin)
	if code != 200 || cmp.Baseline != good.ID || !cmp.SameItems || len(cmp.Runs) != 3 || cmp.TotalItems != 2 {
		t.Fatalf("%d %+v", code, cmp)
	}
	if _, found := cmp.Runs[1].VsBase["output"]; found {
		t.Fatalf("a correction was tallied against the baseline: %+v", cmp.Runs[1].VsBase)
	}
	if cmp.Runs[0].VsBase != nil || cmp.Runs[1].VsBase["correct"] != (scoreTally{Regressed: 1, Unchanged: 1}) || cmp.Runs[2].VsBase["correct"] != (scoreTally{Unchanged: 2}) {
		t.Fatalf("tallies %+v", cmp.Runs)
	}
	if a := cmp.Runs[1].Scores["correct"]; a.Count != 2 || *a.Avg != 0.5 || cmp.Runs[1].Completed != 2 || cmp.Runs[1].P50 == nil {
		t.Fatalf("aggregate %+v", cmp.Runs[1])
	}
	// Items are filtered before paging, and each carries every run's answer.
	code, cmp = compare("runs="+good.ID+","+bad.ID+"&filter=regressed", admin)
	if code != 200 || cmp.TotalItems != 1 || len(cmp.Items) != 1 || cmp.Items[0].ItemID != "de" || !cmp.Items[0].Regressed {
		t.Fatalf("regressed filter %+v", cmp)
	}
	// Charts describe every item of every run, not the filtered page.
	counted := map[string]int{}
	for _, b := range cmp.Charts.Scores["correct"].Bins {
		for run, n := range b.Counts {
			counted[run] += n
		}
	}
	if counted[good.ID] != 2 || counted[bad.ID] != 2 || cmp.Charts.Latency == nil {
		t.Fatalf("charts %+v", cmp.Charts)
	}
	if cell := cmp.Items[0].Runs[bad.ID]; !strings.Contains(cell.Output, "Lyon") || *cell.Delta["correct"] != -1 || cmp.Items[0].Runs[good.ID].Delta != nil {
		t.Fatalf("cells %+v", cmp.Items[0].Runs)
	}
	code, cmp = compare("runs="+bad.ID+","+good.ID+"&baseline="+good.ID+"&limit=1&offset=1", admin)
	if code != 200 || cmp.Baseline != good.ID || cmp.TotalItems != 2 || len(cmp.Items) != 1 || cmp.Items[0].ItemID != "fr" {
		t.Fatalf("page %+v", cmp)
	}
	if code, cmp = compare("runs="+good.ID+","+bad.ID+"&offset=9", admin); code != 200 || len(cmp.Items) != 0 || cmp.TotalItems != 2 {
		t.Fatal("past the end", code, cmp.Items)
	}
	for query, why := range map[string]string{
		"runs=" + good.ID:                                   "one run",
		"runs=" + good.ID + "," + good.ID:                   "duplicates collapse to one run",
		"runs=a,b,c,d,e,f":                                  "six runs",
		"runs=" + good.ID + "," + elsewhere.ID:              "another dataset",
		"runs=" + good.ID + "," + bad.ID + "&baseline=x":    "baseline outside the set",
		"runs=" + good.ID + "," + bad.ID + "&filter=better": "unknown filter",
		"runs=" + good.ID + "," + bad.ID + "&limit=0":       "zero limit",
		"runs=" + good.ID + "," + bad.ID + "&limit=501":     "limit above 500",
		"runs=" + good.ID + "," + bad.ID + "&offset=-1":     "negative offset",
		"runs=" + good.ID + "," + bad.ID + "&limit=ten":     "non-numeric limit",
	} {
		if code, _ := compare(query, admin); code != 400 {
			t.Fatalf("%s accepted: %d", why, code)
		}
	}
	if code, _ := compare("runs="+good.ID+",run_missing", admin); code != 404 {
		t.Fatal("unknown run", code)
	}
	_, otherViewer := namedConsoleUser(t, s, admin, csrf, "team_viewer", other.ID)
	if code, _ := compare("runs="+good.ID+","+bad.ID, otherViewer); code != 404 {
		t.Fatal("runs of another team compared", code)
	}
	_, ownViewer := namedConsoleUser(t, s, admin, csrf, "team_viewer", team.ID)
	if code, _ := compare("runs="+good.ID+","+bad.ID, ownViewer); code != 200 {
		t.Fatal("own team viewer", code)
	}

	// Score analytics over the judge scores of the four runs (7 of 8 true).
	type analytics struct {
		DataType   string                  `json:"data_type"`
		DataTypes  map[string]int64        `json:"data_types"`
		Interval   string                  `json:"interval"`
		Count      int64                   `json:"count"`
		Mean       *float64                `json:"mean"`
		Mode       string                  `json:"mode"`
		Histogram  []store.ScoreBin        `json:"histogram"`
		Categories []store.ScoreLabelCount `json:"categories"`
		BySource   map[string]int64        `json:"by_source"`
		Trend      []store.ScoreBucket     `json:"trend"`
	}
	read := func(query, session string) (int, analytics, string) {
		got := adminGet(s, "/api/v1/admin/evals/score-analytics?"+query, session)
		var out analytics
		json.Unmarshal(got.Body.Bytes(), &out)
		return got.Code, out, got.Body.String()
	}
	code, an, body := read("team_id="+team.ID+"&name=correct", admin)
	if code != 200 || an.DataType != "boolean" || an.Count != 8 || an.Mode != "true" || an.Interval != "day" || an.BySource["eval"] != 8 {
		t.Fatal(code, body)
	}
	if an.Categories[0] != (store.ScoreLabelCount{Label: "true", Count: 7}) || math.Abs(*an.Mean-7.0/8) > 1e-9 || len(an.Trend) < 30 {
		t.Fatal("boolean distribution", body)
	}
	var trendTotal int64
	for _, b := range an.Trend {
		trendTotal += b.Count
	}
	if trendTotal != 8 {
		t.Fatal("trend loses or invents scores", trendTotal)
	}
	if code, an, _ = read("team_id="+team.ID+"&name=correct&target_type=request", admin); code != 200 || an.Count != 0 || an.Trend[0].Count != 0 {
		t.Fatal("target filter", code, an.Count)
	}

	// Numeric scores spread over days: exact bins, zero-filled days.
	conn, err := pgx.Connect(context.Background(), os.Getenv("TEST_OWNERSHIP_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	var now time.Time
	conn.QueryRow(context.Background(), `SELECT date_trunc('day',now(),'UTC')+interval '12 hours'`).Scan(&now)
	for i, row := range []struct {
		value  float64
		dayAgo int
	}{{0, 3}, {1, 3}, {2, 2}, {3, 1}, {4, 1}, {5, 1}} {
		if _, err := conn.Exec(context.Background(), `INSERT INTO gateway_eval_scores(id,team_id,name,data_type,value,source,target_type,target_id,created_by,created_at) VALUES($1,$2,'helpfulness','numeric',$3,'annotation','request',$1,'test',$4)`,
			"h"+string(rune('a'+i)), team.ID, row.value, now.Add(-time.Duration(row.dayAgo)*24*time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	period := "&from=" + url.QueryEscape(now.Add(-4*24*time.Hour).Format(time.RFC3339)) + "&to=" + url.QueryEscape(now.Add(time.Hour).Format(time.RFC3339))
	code, an, body = read("team_id="+team.ID+"&name=helpfulness"+period, admin)
	if code != 200 || an.Count != 6 || *an.Mean != 2.5 || len(an.Histogram) != 10 || an.Interval != "day" {
		t.Fatal(code, body)
	}
	bins := []int64{}
	for _, b := range an.Histogram {
		bins = append(bins, b.Count)
	}
	// Width 0.5 from 0 to 5; the maximum falls in the last bin.
	if jsonOf(bins) != "[1,0,1,0,1,0,1,0,1,1]" || an.Histogram[9].Upper != 5 || an.Histogram[1].Lower != 0.5 {
		t.Fatal("bins", bins, an.Histogram)
	}
	daily := []int64{}
	for _, b := range an.Trend {
		daily = append(daily, b.Count)
	}
	if jsonOf(daily) != "[0,2,1,3,0]" {
		t.Fatal("daily trend", daily)
	}
	// A period ending exactly at midnight has no bucket for the next day.
	midnight := now.Add(-12 * time.Hour)
	period = "&from=" + url.QueryEscape(midnight.Add(-4*24*time.Hour).Format(time.RFC3339)) + "&to=" + url.QueryEscape(midnight.Format(time.RFC3339))
	if code, an, body = read("team_id="+team.ID+"&name=helpfulness"+period, admin); code != 200 || len(an.Trend) != 4 || an.Count != 6 {
		t.Fatal("bucket past the end", code, body)
	}

	// A name with two data types needs a choice; text has no distribution.
	for i, row := range []string{
		`'mixed','numeric',1,NULL`, `'mixed','categorical',NULL,'good'`, `'note','text',NULL,'fine'`,
	} {
		if _, err := conn.Exec(context.Background(), `INSERT INTO gateway_eval_scores(id,team_id,name,data_type,value,string_value,source,target_type,target_id,created_by) VALUES($1,$2,`+row+`,'api','request',$1,'test')`, "m"+string(rune('a'+i)), team.ID); err != nil {
			t.Fatal(err)
		}
	}
	if code, _, body = read("team_id="+team.ID+"&name=mixed", admin); code != 400 || !strings.Contains(body, "mixed_data_types") || !strings.Contains(body, "categorical, numeric") {
		t.Fatal("mixed types", code, body)
	}
	if code, an, _ = read("team_id="+team.ID+"&name=mixed&data_type=categorical", admin); code != 200 || an.Count != 1 || an.Categories[0].Label != "good" || an.DataTypes["numeric"] != 1 {
		t.Fatal("chosen type", code, an)
	}
	if code, an, _ = read("team_id="+team.ID+"&name=note", admin); code != 200 || an.Count != 1 || an.Categories != nil || an.Mode != "" || an.Mean != nil {
		t.Fatal("text score", code, an)
	}
	if code, an, _ = read("team_id="+team.ID+"&name=unknown", admin); code != 200 || an.Count != 0 || an.DataType != "" {
		t.Fatal("empty score", code, an)
	}

	for query, why := range map[string]string{
		"team_id=" + team.ID: "no name",
		"name=correct":       "no team",
		"team_id=" + team.ID + "&name=correct&target_type=trace":                                               "unknown target type",
		"team_id=" + team.ID + "&name=correct&source=sdk":                                                      "unknown source",
		"team_id=" + team.ID + "&name=correct&data_type=vibes":                                                 "unknown data type",
		"team_id=" + team.ID + "&name=correct&interval=minute":                                                 "unknown interval",
		"team_id=" + team.ID + "&name=correct&interval=hour":                                                   "721 hourly buckets by default",
		"team_id=" + team.ID + "&name=correct&from=2026-01-01T00:00:00Z":                                       "from without to",
		"team_id=" + team.ID + "&name=correct&from=2026-02-01T00:00:00Z&to=2026-01-01T00:00:00Z":               "from after to",
		"team_id=" + team.ID + "&name=correct&from=2024-01-01T00:00:00Z&to=2026-01-01T00:00:00Z":               "two years",
		"team_id=" + team.ID + "&name=correct&from=2026-01-01T00:00:00Z&to=2026-02-01T00:00:00Z&interval=hour": "745 hourly buckets",
		"team_id=" + team.ID + "&name=correct&from=yesterday&to=2026-02-01T00:00:00Z":                          "bad time",
	} {
		if code, _, body := read(query, admin); code != 400 {
			t.Fatalf("%s accepted: %d %s", why, code, body)
		}
	}
	if code, _, _ := read("team_id="+team.ID+"&name=correct", otherViewer); code != 404 {
		t.Fatal("analytics of another team", code)
	}
	if code, an, _ := read("team_id="+team.ID+"&name=correct", ownViewer); code != 200 || an.Count != 8 {
		t.Fatal("own team viewer", code)
	}

	// A run over an edited item is flagged: its answers are not comparable.
	write("PUT", "/api/v1/admin/evals/datasets/"+ds.ID+"/items/de", `{"input":"Capital of Germany?","expected_output":"Berlin, Germany"}`)
	edited := run("good", ds)
	code, cmp = compare("runs="+good.ID+","+edited.ID, admin)
	if code != 200 || cmp.SameItems || len(cmp.Items) != 2 || !cmp.Items[0].ItemDiffers || cmp.Items[1].ItemDiffers {
		t.Fatalf("edited item %d %+v", code, cmp.Items)
	}

	// A run whose items all fail (text input, but the prompt needs variables)
	// has no scores: they count as missing and every item as a regression,
	// never as "unchanged".
	c.Prompts = []config.PromptDefinition{{ID: "needs-vars", Team: team.ID, Name: "Needs vars", SchemaProfile: "flat_strings_v1", Messages: []config.PromptMessage{{Role: "user", Content: "Capital of {{country}}?"}}, Variables: map[string]config.PromptVariable{"country": {Required: true, MinLength: 1, MaxLength: 100}}}}
	broken := run("good", ds, "needs-vars")
	if broken.Failed != 2 {
		t.Fatal("items should fail before the model", broken.Failed)
	}
	code, cmp = compare("runs="+edited.ID+","+broken.ID+"&filter=regressed", admin)
	if code != 200 || cmp.TotalItems != 2 || cmp.Runs[1].VsBase["correct"] != (scoreTally{Missing: 2}) {
		t.Fatalf("failed run %d %+v", code, cmp.Runs)
	}
}

func jsonOf(v any) string {
	raw, _ := json.Marshal(v)
	return string(raw)
}
