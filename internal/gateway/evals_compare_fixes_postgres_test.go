package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"sort"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/store"

	"github.com/jackc/pgx/v5"
)

// The comparison carries each run's tokens and ledger cost per
// item and in the summary, each run's average against the baseline's, and
// a filter on the items' scores (with the regression filter); the run list
// counts the labels of categorical scores; the score list pages with a
// total counted after the team filter.
func TestEvalsCompareCostScoreFilterAndScorePagingPostgres(t *testing.T) {
	s, _, admin := ownershipFixture(t, "http://127.0.0.1:1")
	csrf := strings.Split(admin, ".")[1]
	c := s.config.Load()
	c.Features["evals"], c.Features["usage_valuation"] = true, true
	write := func(method, path, body string) string {
		t.Helper()
		got := adminProviderRequest(s, method, path, admin, csrf, body)
		if got.Code >= 300 {
			t.Fatal(method, path, got.Code, got.Body.String())
		}
		return got.Body.String()
	}
	var team, other store.Team
	json.Unmarshal([]byte(write("POST", "/api/admin/teams", `{"name":"Quality"}`)), &team)
	json.Unmarshal([]byte(write("POST", "/api/admin/teams", `{"name":"Elsewhere"}`)), &other)
	var ds store.EvalDataset
	json.Unmarshal([]byte(write("POST", "/api/v1/admin/evals/datasets", `{"team_id":"`+team.ID+`","name":"support"}`)), &ds)

	ctx := context.Background()
	conn, err := pgx.Connect(ctx, os.Getenv("TEST_OWNERSHIP_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := conn.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err, sql)
		}
	}
	exec(`INSERT INTO gateway_eval_runs(id,team_id,name,dataset_id,dataset_as_of,model,evaluators,status,total,done,created_by,created_at) VALUES
 ('run_a',$1,'base',$2,now(),'m','[]','completed',4,4,'test',now()-interval '3 hours'),
 ('run_b',$1,'candidate',$2,now(),'m','[]','completed',4,4,'test',now()-interval '2 hours'),
 ('run_c',$1,'other',$2,now(),'m','[]','completed',4,4,'test',now()-interval '1 hour')`, team.ID, ds.ID)
	// correct (boolean), helpfulness (numeric), topic (label) per run and
	// item; C has no topic.
	type row struct {
		correct, help float64
		topic         string
	}
	data := map[string][]row{
		"run_a": {{1, 4, "billing"}, {1, 4, "support"}, {0, 3, "other"}, {1, 5, "other"}},
		"run_b": {{1, 5, "billing"}, {0, 4, "support"}, {0, 3, "other"}, {1, 5, "billing"}},
		"run_c": {{1, 2, ""}, {1, 4, ""}, {1, 4, ""}, {0, 5, ""}},
	}
	for run, rows := range data {
		for i, r := range rows {
			item := fmt.Sprintf("i%d", i+1)
			exec(`INSERT INTO gateway_eval_run_items(run_id,item_id,status,input,output,input_tokens,output_tokens,request_id) VALUES($1,$2,'completed','"q"','a',$3,$4,$5)`, run, item, 10*(i+1), i+1, "eval."+run+"."+item)
			target := run + "/" + item
			exec(`INSERT INTO gateway_eval_scores(id,team_id,name,data_type,value,source,target_type,target_id,run_id,created_by) VALUES($1,$2,'correct','boolean',$3,'eval','run_item',$4,$5,'test'),($6,$2,'helpfulness','numeric',$7,'eval','run_item',$4,$5,'test')`,
				"c-"+target, team.ID, r.correct, target, run, "h-"+target, r.help)
			if r.topic != "" {
				exec(`INSERT INTO gateway_eval_scores(id,team_id,name,data_type,string_value,source,target_type,target_id,run_id,created_by) VALUES($1,$2,'topic','categorical',$3,'eval','run_item',$4,$5,'test')`, "t-"+target, team.ID, r.topic, target, run)
			}
		}
	}
	exec(`INSERT INTO gateway_eval_scores(id,team_id,name,data_type,value,source,target_type,target_id,created_by) VALUES('elsewhere',$1,'quality','numeric',1,'api','request','req_x','test')`, other.ID)
	usage := func(requestID string) int64 {
		t.Helper()
		var id int64
		if err := conn.QueryRow(ctx, `INSERT INTO gateway_usage_events(occurred_at,request_id,trace_id,principal,key_id,team,operation,model,provider,status,duration_ms) VALUES(now(),$1,'','eval:run_b','eval:run_b',$2,'chat','m','a',200,1) RETURNING id`, requestID, team.ID).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	exec(`INSERT INTO gateway_usage_valuations(usage_id,state,reason,amount_usd) VALUES($1,'known','test','0.000002'),($2,'unknown','test',NULL)`, usage("eval.run_b.i1"), usage("eval.run_b.i2"))

	type cell struct {
		RequestID    string            `json:"request_id"`
		InputTokens  int64             `json:"input_tokens"`
		OutputTokens int64             `json:"output_tokens"`
		Cost         *store.LedgerCost `json:"cost"`
	}
	type comparison struct {
		TotalItems  int               `json:"total_items"`
		ScoreFilter map[string]string `json:"score_filter"`
		Runs        []struct {
			ID           string             `json:"id"`
			InputTokens  int64              `json:"input_tokens"`
			OutputTokens int64              `json:"output_tokens"`
			Cost         *store.LedgerCost  `json:"cost"`
			AvgDelta     map[string]float64 `json:"avg_delta"`
		} `json:"runs"`
		Items []struct {
			ItemID string          `json:"item_id"`
			Runs   map[string]cell `json:"runs"`
		} `json:"items"`
	}
	compare := func(query string) (int, comparison, string) {
		t.Helper()
		got := adminGet(s, "/api/v1/admin/evals/compare?runs=run_a,run_b,run_c&"+query, admin)
		var out comparison
		json.Unmarshal(got.Body.Bytes(), &out)
		return got.Code, out, got.Body.String()
	}
	itemIDs := func(cmp comparison) string {
		ids := []string{}
		for _, it := range cmp.Items {
			ids = append(ids, it.ItemID)
		}
		sort.Strings(ids)
		return strings.Join(ids, ",")
	}

	code, cmp, body := compare("")
	if code != 200 || len(cmp.Runs) != 3 || cmp.TotalItems != 4 || cmp.ScoreFilter != nil {
		t.Fatal(code, body)
	}
	// Averages over all items: A correct 0.75 helpfulness 4; B 0.5 and 4.25;
	// C 0.75 and 3.75.
	near := func(a, b float64) bool { return math.Abs(a-b) < 1e-9 }
	if cmp.Runs[0].AvgDelta != nil || !near(cmp.Runs[1].AvgDelta["correct"], -0.25) || !near(cmp.Runs[1].AvgDelta["helpfulness"], 0.25) ||
		!near(cmp.Runs[2].AvgDelta["correct"], 0) || !near(cmp.Runs[2].AvgDelta["helpfulness"], -0.25) {
		t.Fatalf("average deltas %+v", cmp.Runs)
	}
	if _, found := cmp.Runs[1].AvgDelta["topic"]; found {
		t.Fatal("a label has no average delta")
	}
	// Tokens per item and per run; cost under the run detail's rule.
	b1, b2, a1 := cmp.Items[0].Runs["run_b"], cmp.Items[1].Runs["run_b"], cmp.Items[0].Runs["run_a"]
	if b1.InputTokens != 10 || b1.OutputTokens != 1 || b2.InputTokens != 20 || b1.RequestID != "eval.run_b.i1" {
		t.Fatalf("cell usage %+v %+v", b1, b2)
	}
	if b1.Cost == nil || b1.Cost.State != "known" || !sameDecimal(b1.Cost.KnownUSD, "0.000002") || b2.Cost == nil || b2.Cost.State != "unknown" || a1.Cost != nil {
		t.Fatalf("cell costs %+v %+v %+v", b1.Cost, b2.Cost, a1.Cost)
	}
	if r := cmp.Runs[1]; r.InputTokens != 100 || r.OutputTokens != 10 || r.Cost == nil || r.Cost.State != "partial" || !sameDecimal(r.Cost.KnownUSD, "0.000002") || r.Cost.Requests != 2 || r.Cost.UnvaluedRequests != 1 {
		t.Fatalf("run cost %+v", r)
	}
	if cmp.Runs[0].Cost != nil {
		t.Fatal("a run with no request in the ledger has no cost")
	}

	for query, want := range map[string]string{
		"score=correct&score_op=eq&score_value=false":                    "i2,i3,i4",
		"score=correct&score_op=eq&score_value=false&score_run=run_b":    "i2,i3",
		"score=correct&score_op=ne&score_value=true&score_run=run_b":     "i2,i3",
		"score=helpfulness&score_op=gt&score_value=4&score_run=run_b":    "i1,i4",
		"score=helpfulness&score_op=gte&score_value=5":                   "i1,i4",
		"score=helpfulness&score_op=lt&score_value=3":                    "i1",
		"score=helpfulness&score_op=lte&score_value=3&score_run=run_a":   "i3",
		"score=topic&score_op=eq&score_value=billing":                    "i1,i4",
		"score=topic&score_op=ne&score_value=billing&score_run=run_c":    "",
		"score=unknown&score_op=eq&score_value=1":                        "",
		"filter=regressed&score=correct&score_op=eq&score_value=false":   "i2,i4",
		"filter=regressed&score=helpfulness&score_op=eq&score_value=2.0": "i1",
	} {
		code, cmp, body := compare(query)
		if code != 200 || itemIDs(cmp) != want || cmp.TotalItems != len(cmp.Items) {
			t.Fatalf("%s: %d %q, want %q (%s)", query, code, itemIDs(cmp), want, body)
		}
	}
	if _, cmp, _ := compare("score=correct&score_op=eq&score_value=false&score_run=run_b&limit=1&offset=1"); cmp.TotalItems != 2 || itemIDs(cmp) != "i3" || cmp.ScoreFilter["run"] != "run_b" || cmp.ScoreFilter["op"] != "eq" {
		t.Fatalf("score filter before paging %+v", cmp)
	}
	for query, why := range map[string]string{
		"score_op=eq&score_value=1":                           "operator without a score",
		"score=correct&score_op=like&score_value=1":           "unknown operator",
		"score=correct&score_op=eq":                           "no value",
		"score=topic&score_op=gt&score_value=billing":         "a label cannot be ordered",
		"score=correct&score_value=1&score_run=run_x":         "score_run outside the set",
		"score=" + strings.Repeat("x", 81) + "&score_value=1": "long name",
	} {
		if code, _, body := compare(query); code != 400 {
			t.Fatalf("%s accepted: %d %s", why, code, body)
		}
	}

	// The run list counts each label of a categorical score.
	var list struct {
		Data []store.EvalRun `json:"data"`
	}
	json.Unmarshal(adminGet(s, "/api/v1/admin/evals/runs", admin).Body.Bytes(), &list)
	labels := map[string]string{}
	for _, r := range list.Data {
		var agg map[string]struct {
			Avg    *float64         `json:"avg"`
			Count  int              `json:"count"`
			Labels map[string]int64 `json:"labels"`
		}
		json.Unmarshal(r.ScoreAggregates, &agg)
		if agg["correct"].Labels != nil || agg["correct"].Avg == nil || agg["topic"].Avg != nil {
			t.Fatalf("%s aggregates %s", r.ID, r.ScoreAggregates)
		}
		labels[r.ID] = jsonOf(agg["topic"].Labels)
	}
	if labels["run_a"] != `{"billing":1,"other":2,"support":1}` || labels["run_b"] != `{"billing":2,"other":1,"support":1}` || labels["run_c"] != "null" {
		t.Fatalf("labels %+v", labels)
	}

	// The score list pages with a total after the team filter.
	type page struct {
		Data    []store.EvalScore `json:"data"`
		Total   int               `json:"total"`
		Offset  int               `json:"offset"`
		Limit   int               `json:"limit"`
		HasMore bool              `json:"has_more"`
	}
	scores := func(query, session string) (int, page) {
		t.Helper()
		got := adminGet(s, "/api/v1/admin/evals/scores?"+query, session)
		var out page
		json.Unmarshal(got.Body.Bytes(), &out)
		return got.Code, out
	}
	// 12 + 12 + 8 scores of the team, one of the other.
	seen := map[string]bool{}
	for offset := 0; offset < 40; offset += 10 {
		code, p := scores("limit=10&offset="+fmt.Sprint(offset), admin)
		if code != 200 || p.Total != 33 || p.Offset != offset || p.Limit != 10 || p.HasMore != (offset+10 < 33) {
			t.Fatalf("offset %d: %d %+v", offset, code, p)
		}
		for _, sc := range p.Data {
			if seen[sc.ID] {
				t.Fatal("a score on two pages", sc.ID)
			}
			seen[sc.ID] = true
		}
	}
	if len(seen) != 33 {
		t.Fatal("pages lost scores", len(seen))
	}
	if code, p := scores("name=topic&limit=5&offset=5", admin); code != 200 || p.Total != 8 || len(p.Data) != 3 || p.HasMore {
		t.Fatalf("filtered page %d %+v", code, p)
	}
	if code, p := scores("", admin); code != 200 || p.Limit != 100 || len(p.Data) != 33 || p.HasMore {
		t.Fatalf("default page %d %+v", code, p)
	}
	if code, _ := scores("offset=-1", admin); code != 400 {
		t.Fatal("negative offset", code)
	}
	if code, _ := scores("offset=x", admin); code != 400 {
		t.Fatal("non-numeric offset", code)
	}
	_, otherViewer := namedConsoleUser(t, s, admin, csrf, "team_viewer", other.ID)
	if code, p := scores("limit=1", otherViewer); code != 200 || p.Total != 1 || len(p.Data) != 1 || p.Data[0].ID != "elsewhere" || p.HasMore {
		t.Fatalf("another team's viewer counts only its scores: %d %+v", code, p)
	}

	// Without usage_valuation the comparison shows no cost.
	c.Features["usage_valuation"] = false
	_, cmp, _ = compare("")
	if cmp.Runs[1].Cost != nil || cmp.Items[0].Runs["run_b"].Cost != nil {
		t.Fatal("cost shown with usage_valuation off")
	}
}
