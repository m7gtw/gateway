package gateway

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/store"
)

// qualityLab is the two-organization results lab with evaluation metrics
// and monitors on, and a webhook receiver that keeps what it was sent.
type qualityLab struct {
	*resultsLab
	hook *monitorHook
}

type monitorHook struct {
	mu       sync.Mutex
	received []hookDelivery
}

type hookDelivery struct {
	event, signature, idempotency string
	body                          []byte
}

func (h *monitorHook) serve(t *testing.T) string {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		h.mu.Lock()
		h.received = append(h.received, hookDelivery{event: r.Header.Get("X-Gateway-Event"), signature: r.Header.Get("X-Gateway-Signature"), idempotency: r.Header.Get("Idempotency-Key"), body: body})
		h.mu.Unlock()
		w.WriteHeader(204)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func (h *monitorHook) all() []hookDelivery {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]hookDelivery{}, h.received...)
}

const monitorHookSecret = "monitor-signing-secret-with-enough-entropy"

func newQualityLab(t *testing.T, analyticsStore bool) *qualityLab {
	t.Helper()
	l := &qualityLab{resultsLab: newResultsLab(t, analyticsStore), hook: &monitorHook{}}
	t.Setenv("TEST_MONITOR_URL", l.hook.serve(t))
	t.Setenv("TEST_MONITOR_SECRET", monitorHookSecret)
	editLiveConfig(l.s, func(c *config.Config) {
		for _, f := range []string{evaltypes.EvaluationMetricsFlag, evaltypes.EvaluationMonitorsFlag, "alert_channels", "alert_rules", "usage_tags"} {
			c.Features[f] = true
		}
		c.Alerting.AllowLoopbackHTTP = true
		c.Alerting.Channels = []config.AlertChannel{
			{ID: "acme-hook", Name: "Acme quality", Kind: "webhook", URLEnv: "TEST_MONITOR_URL", SigningSecretEnv: "TEST_MONITOR_SECRET", Events: []string{config.MonitorAlertEvent, config.MonitorRecoveredEvent}, RuleTeams: []string{l.acmeTeam}},
			{ID: "globex-hook", Name: "Globex quality", Kind: "webhook", URLEnv: "TEST_MONITOR_URL", SigningSecretEnv: "TEST_MONITOR_SECRET", Events: []string{config.MonitorAlertEvent, config.MonitorRecoveredEvent}, RuleOrganizations: []string{l.globex}},
			{ID: "budget", Name: "Budget only", Kind: "webhook", URLEnv: "TEST_MONITOR_URL", Events: []string{"quota_budget_threshold"}, RuleTeams: []string{l.acmeTeam}},
		}
		c.Evaluation.Monitors.ConsoleURL = "https://console.example.test"
	})
	return l
}

func (l *qualityLab) scoreOK(token, body string) {
	l.t.Helper()
	if got := l.score(token, body); got.Code != 201 {
		l.t.Fatal(body, got.Code, got.Body.String())
	}
}

func (l *qualityLab) metricsText() string {
	var b strings.Builder
	l.s.CollectMetrics(context.Background(), &b)
	return b.String()
}

// series sums the samples of a family whose labels hold every given
// fragment.
func seriesSum(text, family string, fragments ...string) float64 {
	sum := 0.0
lines:
	for _, line := range strings.Split(text, "\n") {
		if !strings.HasPrefix(line, family+"{") {
			continue
		}
		for _, f := range fragments {
			if !strings.Contains(line, f) {
				continue lines
			}
		}
		v, _ := strconv.ParseFloat(line[strings.LastIndex(line, " ")+1:], 64)
		sum += v
	}
	return sum
}

type analyticsAnswer struct {
	Columns     []string          `json:"columns"`
	Rows        [][]any           `json:"rows"`
	TotalGroups int               `json:"total_groups"`
	Source      string            `json:"source"`
	ReadStore   string            `json:"read_store"`
	ZeroFilled  bool              `json:"zero_filled"`
	Units       map[string]string `json:"units"`
}

func (l *qualityLab) query(cookie, q string) analyticsAnswer {
	l.t.Helper()
	got := adminGet(l.s, "/api/v1/admin/analytics/query?"+q, cookie)
	if got.Code != 200 {
		l.t.Fatal(q, got.Code, got.Body.String())
	}
	var a analyticsAnswer
	if err := json.Unmarshal(got.Body.Bytes(), &a); err != nil {
		l.t.Fatal(err)
	}
	return a
}

// cell finds the row whose leading columns equal keys and returns the
// named column.
func (a analyticsAnswer) cell(t *testing.T, column string, keys ...string) any {
	t.Helper()
	at := -1
	for i, c := range a.Columns {
		if c == column {
			at = i
		}
	}
	if at < 0 {
		t.Fatalf("no column %s in %v", column, a.Columns)
	}
rows:
	for _, row := range a.Rows {
		for i, k := range keys {
			if row[i] != k {
				continue rows
			}
		}
		return row[at]
	}
	t.Fatalf("no row %v in %v", keys, a.Rows)
	return nil
}

// On both engines: the series /metrics serves for seeded results
// carry the documented names and labels, leave out experiments and failed
// runs, and the pass rate computed from the counter equals the analytics
// query's; the analytics query joins results with usage dimensions, fills
// every bucket and keeps each organization to its own results.
func TestEvaluationMetricsAndAnalyticsPostgres(t *testing.T)           { runEvaluationMetrics(t, false) }
func TestEvaluationMetricsAndAnalyticsPostgresClickHouse(t *testing.T) { runEvaluationMetrics(t, true) }

func runEvaluationMetrics(t *testing.T, analyticsStore bool) {
	l := newQualityLab(t, analyticsStore)
	l.asAdmin("POST", "/api/admin/evals/score-configs", `{"team_id":"`+l.acmeTeam+`","name":"quality","data_type":"numeric","min":0,"max":10}`)
	l.asAdmin("POST", "/api/admin/evals/score-configs", `{"team_id":"`+l.acmeTeam+`","name":"tone","data_type":"categorical","categories":["FAIL(OFF_TOPIC)","Excellent - All Goals Complete"]}`)
	// 3 pass, 1 fail, 2 none for one evaluation.
	for i, a := range []string{"pass", "pass", "pass", "fail", "none", "none"} {
		l.scoreOK(testToken, fmt.Sprintf(`{"id":"help-%d","name":"helpfulness","metric_type":"boolean","value":%d,"assessment":"%s","request_id":"res-acme-1"}`, i, map[bool]int{true: 1, false: 0}[a == "pass"], a))
	}
	for i, v := range []float64{2, 7, 10} {
		l.scoreOK(testToken, fmt.Sprintf(`{"id":"q-%d","name":"quality","value":%g,"request_id":"res-acme-1"}`, i, v))
	}
	l.scoreOK(testToken, `{"id":"tone-1","name":"tone","string_value":"FAIL(OFF_TOPIC)","assessment":"fail","request_id":"res-acme-1"}`)
	l.scoreOK(testToken, `{"id":"tone-2","name":"tone","string_value":"Excellent - All Goals Complete","assessment":"pass","request_id":"res-acme-1"}`)
	for i := 0; i < 7; i++ {
		l.scoreOK(testToken, fmt.Sprintf(`{"id":"fb-%d","name":"thumbs","metric_type":"boolean","value":1,"assessment":"pass","request_id":"res-acme-1","source":"feedback","submitter":"user-%d"}`, i, i))
	}
	l.scoreOK(testToken, `{"id":"err-1","name":"helpfulness","metric_type":"boolean","status":"error","error":{"type":"JudgeTimeout","message":"timed out"},"request_id":"res-acme-1"}`)
	// A failed run whose ID later succeeds is counted when it succeeds.
	l.scoreOK(testToken, `{"id":"retry-1","name":"retry_eval","metric_type":"boolean","status":"error","error":{"type":"JudgeTimeout","message":"timed out"},"request_id":"res-acme-1"}`)
	l.scoreOK(testToken, `{"id":"retry-1","name":"retry_eval","metric_type":"boolean","value":1,"assessment":"pass","request_id":"res-acme-1"}`)
	l.scoreOK(testToken, `{"id":"retry-1","name":"retry_eval","metric_type":"boolean","value":1,"assessment":"pass","request_id":"res-acme-1"}`)
	// A replay of an ID is not counted again.
	l.scoreOK(testToken, `{"id":"help-0","name":"helpfulness","metric_type":"boolean","value":1,"assessment":"pass","request_id":"res-acme-1"}`)
	// The other organization's results, under the same evaluation name.
	l.scoreOK(globexToken, `{"id":"gx-1","name":"helpfulness","metric_type":"boolean","value":0,"assessment":"fail","request_id":"res-globex-1"}`)
	// An experiment result, which production figures leave out: a client
	// scores an item of a run it opened through the public API.
	editLiveConfig(l.s, func(c *config.Config) {
		c.Features["evals_public_api"] = true
		for i := range c.Keys {
			c.Keys[i].Scopes = append(c.Keys[i].Scopes, "evals:write")
		}
	})
	var dataset struct {
		ID string `json:"id"`
	}
	if got := l.asAdmin("POST", "/api/v1/admin/evals/datasets", `{"team_id":"`+l.acmeTeam+`","name":"experiment"}`); got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &dataset) != nil {
		t.Fatal("dataset", got.Code, got.Body.String())
	}
	if got := l.asAdmin("PUT", "/api/v1/admin/evals/datasets/"+dataset.ID+"/items/item-1", `{"input":"a question"}`); got.Code != 200 {
		t.Fatal("dataset item", got.Code, got.Body.String())
	}
	var linked struct {
		Item struct {
			ScoreTarget string `json:"score_target"`
		} `json:"item"`
	}
	if got := l.send(testToken, "POST", "/v1/dataset-run-items", "exp-link", `{"dataset_name":"experiment","run_name":"run-1","item_id":"item-1","output":"an answer"}`); got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &linked) != nil || linked.Item.ScoreTarget == "" {
		t.Fatal("run item", got.Code, got.Body.String())
	}
	l.scoreOK(testToken, `{"id":"exp-1","name":"helpfulness","metric_type":"boolean","value":0,"assessment":"fail","target":{"type":"run_item","id":"`+linked.Item.ScoreTarget+`"}}`)
	if exp, err := l.db.GetScore(t.Context(), "exp-1", true, nil); err != nil || exp.Origin != "experiment" || exp.Scope != "run_item" {
		t.Fatal("the experiment result", err, exp.Origin, exp.Scope)
	}

	text := l.metricsText()
	pass := seriesSum(text, "gateway_evaluations_total", `evaluation="helpfulness"`, `assessment="pass"`)
	fail := seriesSum(text, "gateway_evaluations_total", `evaluation="helpfulness"`, `assessment="fail"`)
	none := seriesSum(text, "gateway_evaluations_total", `evaluation="helpfulness"`, `assessment="none"`)
	// Both organizations' "helpfulness" share the label value: 3 pass,
	// 1 + 1 fail, 2 none; the experiment and the error are not there.
	if pass != 3 || fail != 2 || none != 2 {
		t.Fatalf("counter pass %v fail %v none %v\n%s", pass, fail, none, text)
	}
	for _, want := range []string{
		`gateway_evaluations_total{evaluation="helpfulness",assessment="pass",value="true",source="api",metric_type="boolean",is_feedback="false",scope="span",model="public"} 3`,
		`gateway_evaluations_total{evaluation="tone",assessment="fail",value="fail_off_topic",source="api",metric_type="categorical",is_feedback="false",scope="span",model="public"} 1`,
		`gateway_evaluations_total{evaluation="tone",assessment="pass",value="excellent_all_goals_complete",source="api",metric_type="categorical",is_feedback="false",scope="span",model="public"} 1`,
		`gateway_evaluations_total{evaluation="quality",assessment="none",source="api",metric_type="score",is_feedback="false",scope="span",model="public"} 3`,
		`gateway_evaluation_score_bucket{evaluation="quality",source="api",model="public",le="0.2"} 1`,
		`gateway_evaluation_score_bucket{evaluation="quality",source="api",model="public",le="0.7"} 2`,
		`gateway_evaluation_score_bucket{evaluation="quality",source="api",model="public",le="1"} 3`,
		`gateway_evaluation_runs_total{evaluation="helpfulness",status="error",reason="reported",origin="app"} 1`,
		`gateway_evaluation_runs_total{evaluation="helpfulness",status="ok",origin="experiment"} 1`,
		`gateway_evaluation_pending{scope="span"} 0`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %s", want)
		}
	}
	if got := seriesSum(text, "gateway_evaluations_total", `evaluation="retry_eval"`); got != 1 {
		t.Errorf("a result that succeeded after a failed run: %v, want 1", got)
	}
	if got := seriesSum(text, "gateway_evaluations_total", `is_feedback="true"`); got != 7 {
		t.Errorf("feedback series %v, want 7", got)
	}
	if strings.Contains(text, `team="`) && strings.Contains(text, `gateway_evaluations_total{`) && seriesSum(text, "gateway_evaluations_total", `team="`) != 0 {
		t.Error("team label without evaluation.metrics.team_label")
	}

	// The same formula in analytics, from the rows, for the Acme reader:
	// only its own results (3 pass, 1 fail), so 0.75, and for the global
	// reader the two organizations together, as the counter has them.
	range24 := "from=" + time.Now().Add(-time.Hour).UTC().Format(time.RFC3339) + "&to=" + time.Now().Add(time.Minute).UTC().Format(time.RFC3339)
	acme := l.query(l.acmeUser, range24+"&metrics=pass_rate,evaluation_pass,evaluation_fail,feedback_count&group_by=evaluation")
	if acme.Source != "evaluation_results" || acme.cell(t, "pass_rate", "helpfulness") != 0.75 || acme.cell(t, "evaluations", "helpfulness") != float64(6) || acme.cell(t, "feedback_count", "thumbs") != float64(7) {
		t.Fatalf("acme analytics %+v", acme)
	}
	if acme.Units["pass_rate"] == "" {
		t.Error("units missing")
	}
	global := l.query(l.admin, range24+"&metrics=evaluation_pass,evaluation_fail&group_by=evaluation")
	if p, f := global.cell(t, "evaluation_pass", "helpfulness").(float64), global.cell(t, "evaluation_fail", "helpfulness").(float64); p != pass || f != fail {
		t.Fatalf("analytics %v/%v and the counter %v/%v disagree", p, f, pass, fail)
	}
	if rate := pass / (pass + fail); math.Abs(rate-0.6) > 1e-9 {
		t.Fatalf("PromQL pass rate %v", rate)
	}
	// Globex sees its one failure and nothing of Acme.
	globex := l.query(l.globexUser, range24+"&metrics=evaluations,pass_rate&group_by=evaluation")
	if len(globex.Rows) != 1 || globex.cell(t, "evaluations", "helpfulness") != float64(1) || globex.cell(t, "pass_rate", "helpfulness") != float64(0) {
		t.Fatalf("globex analytics %+v", globex.Rows)
	}
	// Experiments only when the origin is asked for.
	origin := l.query(l.admin, range24+"&metrics=evaluations&group_by=origin&evaluation=helpfulness")
	if origin.cell(t, "evaluations", "experiment") != float64(1) || origin.cell(t, "evaluations", "app") != float64(7) {
		t.Fatalf("origin %+v", origin.Rows)
	}
	// The label breakdown of a categorical evaluation, the mean of a
	// score, and a join with the judged request's own dimensions.
	labels := l.query(l.acmeUser, range24+"&metrics=evaluations&group_by=evaluation_value&evaluation=tone")
	if labels.cell(t, "evaluations", "FAIL(OFF_TOPIC)") != float64(1) || labels.cell(t, "evaluations", "Excellent - All Goals Complete") != float64(1) {
		t.Fatalf("labels %+v", labels.Rows)
	}
	mean := l.query(l.acmeUser, range24+"&metrics=mean_score&group_by=evaluation,model&evaluation=quality")
	if v, _ := mean.cell(t, "mean_score", "quality", "public").(float64); math.Abs(v-19.0/3) > 1e-9 || mean.cell(t, "evaluations", "quality", "public") != float64(3) {
		t.Fatalf("mean score %+v", mean.Rows)
	}
	if analyticsStore {
		// The judged request reaches the copied request log before the
		// join can read it.
		l.exec(`UPDATE gateway_usage_events SET tags='{"feature":"search"}' WHERE request_id='res-acme-1'`)
		if err := l.s.analyticsStore.EnsureSchema(t.Context()); err != nil {
			t.Fatal(err)
		}
		drainCopy(t, l.s, l.db)
	} else {
		l.exec(`UPDATE gateway_usage_events SET tags='{"feature":"search"}' WHERE request_id='res-acme-1'`)
	}
	joined := l.query(l.acmeUser, range24+"&metrics=pass_rate&group_by=provider,operation,team,key_id,tag:feature&evaluation=helpfulness")
	if len(joined.Rows) != 1 || joined.Rows[0][0] == "" || joined.Rows[0][1] != "chat" || joined.Rows[0][2] != l.acmeTeam || joined.Rows[0][4] != "search" || joined.cell(t, "pass_rate") != 0.75 {
		t.Fatalf("joined %v %+v", joined.Columns, joined.Rows)
	}
	if !analyticsStore {
		// A request log row recorded under another organization (the team
		// moved since) is not the reader's to join: its dimensions read
		// empty for a team-scoped reader.
		l.exec(`UPDATE gateway_usage_events SET organization_id=$1 WHERE request_id='res-acme-1'`, l.globex)
		former := l.query(l.acmeUser, range24+"&metrics=evaluations&group_by=provider&evaluation=helpfulness")
		if len(former.Rows) != 1 || former.Rows[0][0] != "" || former.cell(t, "evaluations") != float64(6) {
			t.Fatalf("a former organization's request log was joined: %+v", former.Rows)
		}
		l.exec(`UPDATE gateway_usage_events SET organization_id=$1 WHERE request_id='res-acme-1'`, l.acme)
	}
	// An hourly series has every bucket of its range.
	day := "from=" + time.Now().Add(-23*time.Hour).UTC().Format(time.RFC3339) + "&to=" + time.Now().Add(time.Minute).UTC().Format(time.RFC3339)
	series := l.query(l.acmeUser, day+"&metrics=evaluations,pass_rate&bucket=hour&evaluation=helpfulness&timezone=America/Sao_Paulo")
	if !series.ZeroFilled || len(series.Rows) < 24 || len(series.Rows) > 25 {
		t.Fatalf("series of %d buckets, filled %v", len(series.Rows), series.ZeroFilled)
	}
	// The results are in the bucket of the current hour: the last one, or
	// the one before it when the range's end (a minute ahead) crossed into
	// the next hour.
	last := series.Rows[len(series.Rows)-1]
	if last[1] == float64(0) && time.Now().Add(time.Minute).Truncate(time.Hour).After(time.Now()) {
		last = series.Rows[len(series.Rows)-2]
	}
	if last[1] != float64(6) || series.Rows[0][1] != float64(0) || series.Rows[0][2] != nil || !regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:00-03:00$`).MatchString(last[0].(string)) {
		t.Fatalf("series ends %v, starts %v", last, series.Rows[0])
	}
	// Refusals: usage and evaluation metrics in one query, an unknown
	// metric, a team outside the session, and the flag.
	for q, code := range map[string]int{
		range24 + "&metrics=pass_rate,requests":                       400,
		range24 + "&metrics=requests&group_by=evaluation":             400,
		range24 + "&metrics=pass_rate&team=" + l.globTeam:             403,
		range24 + "&metrics=pass_rate&group_by=evaluation,nope":       400,
		range24 + "&metrics=pass_rate&group_by=evaluation&limit=9999": 400,
	} {
		if got := adminGet(l.s, "/api/v1/admin/analytics/query?"+q, l.acmeUser); got.Code != code {
			t.Errorf("%s: %d, want %d: %s", q, got.Code, code, got.Body.String())
		}
	}
	editLiveConfig(l.s, func(c *config.Config) { c.Features[evaltypes.EvaluationMetricsFlag] = false })
	if got := adminGet(l.s, "/api/v1/admin/analytics/query?"+range24+"&metrics=pass_rate", l.acmeUser); got.Code != 400 || !strings.Contains(got.Body.String(), "feature_disabled") {
		t.Errorf("flag off: %d %s", got.Code, got.Body.String())
	}
	if strings.Contains(l.metricsText(), "gateway_evaluations_total") {
		t.Error("series served with evaluation_metrics off")
	}
	// With the flag off a new result is not counted.
	editLiveConfig(l.s, func(c *config.Config) {
		c.Features[evaltypes.EvaluationMetricsFlag] = true
		c.Evaluation.Metrics.TeamLabel = true
		c.Evaluation.Metrics.MaxEvaluations = 4
	})
	for i := 0; i < 3; i++ {
		l.scoreOK(testToken, fmt.Sprintf(`{"id":"over-%d","name":"extra_%d","metric_type":"boolean","value":1,"request_id":"res-acme-1"}`, i, i))
	}
	text = l.metricsText()
	// Five names already hold label values, past the new bound of four.
	if seriesSum(text, "gateway_evaluations_total", `evaluation="other"`, `team="`+l.acmeTeam+`"`) != 3 || seriesSum(text, "gateway_evaluation_label_overflow_total", `label="evaluation"`) != 3 || strings.Contains(text, `evaluation="extra_`) {
		t.Errorf("overflow labels\n%s", text)
	}
}

type monitorOut struct {
	ID        string `json:"id"`
	Version   int64  `json:"version"`
	TeamID    string `json:"team_id"`
	Source    string `json:"source"`
	CanManage bool   `json:"can_manage"`
	Link      string `json:"link"`
	State     struct {
		State      string     `json:"state"`
		NoData     bool       `json:"no_data"`
		Value      *float64   `json:"value"`
		Count      int64      `json:"count"`
		MutedUntil *time.Time `json:"muted_until"`
		ErrorClass string     `json:"error_class"`
	} `json:"state"`
}

func (l *qualityLab) createMonitor(cookie, csrf, body string) monitorOut {
	l.t.Helper()
	got := l.do(cookie, csrf, "POST", "/api/v1/admin/monitors", body)
	var out monitorOut
	if got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &out) != nil || out.ID == "" {
		l.t.Fatal("create monitor", got.Code, got.Body.String())
	}
	return out
}

func (l *qualityLab) monitor(cookie, id string) (monitorOut, []map[string]any) {
	l.t.Helper()
	got := adminGet(l.s, "/api/v1/admin/monitors/"+id, cookie)
	var out struct {
		Monitor     monitorOut       `json:"monitor"`
		Transitions []map[string]any `json:"transitions"`
	}
	if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &out) != nil {
		l.t.Fatal("get monitor", got.Code, got.Body.String())
	}
	return out.Monitor, out.Transitions
}

// seedResults writes n results of an evaluation for a team at the given
// time, straight into the database (the past cannot be written through
// the API).
func (l *qualityLab) seedResults(team, name, assessment string, n int, at time.Time) {
	l.t.Helper()
	for i := 0; i < n; i++ {
		l.exec(`INSERT INTO gateway_eval_scores(id,team_id,name,data_type,value,source,target_type,target_id,created_by,created_at,scope,request_id,assessment,metric_type,status,origin,model,organization_id)
VALUES($1,$2,$3,'boolean',$4,'llm','request',$5,'seed',$6,'span',$5,$7,'boolean','ok','app','public',(SELECT COALESCE(organization_id,'') FROM gateway_teams WHERE id=$2))`,
			"seed-"+corekit.RandomHex(8), team, name, map[bool]float64{true: 1, false: 0}[assessment == "pass"], map[bool]string{true: "res-acme-1", false: "res-globex-1"}[team == l.acmeTeam], at, assessment)
	}
}

// judge runs the monitor's next judgement now, whatever its schedule.
func (l *qualityLab) judge(id string) {
	l.t.Helper()
	l.exec(`UPDATE gateway_monitor_states SET next_due_at=NULL WHERE monitor_id=$1`, id)
	c := l.s.config.Load()
	monitors, err := l.s.effectiveMonitors(l.t.Context(), c, store.MonitorVisibility{All: true})
	if err != nil {
		l.t.Fatal(err)
	}
	for _, m := range monitors {
		if m.ID == id {
			if !l.s.judgeMonitor(l.t.Context(), c, m.Monitor) {
				l.t.Fatal("monitor was not judged")
			}
			return
		}
	}
	l.t.Fatal("no monitor", id)
}

func verifyMonitorSignature(t *testing.T, d hookDelivery) {
	t.Helper()
	m := regexp.MustCompile(`^t=(\d+),v1=([0-9a-f]{64})$`).FindStringSubmatch(d.signature)
	if m == nil {
		t.Fatalf("signature %q", d.signature)
	}
	mac := hmac.New(sha256.New, []byte(monitorHookSecret))
	mac.Write([]byte(m[1] + "." + string(d.body)))
	if hex.EncodeToString(mac.Sum(nil)) != m[2] {
		t.Fatal("the signature does not verify over timestamp and raw body")
	}
}

// A pass-rate monitor created by a team administrator fires,
// renotifies and recovers through a signed webhook with a link to the
// matching traces, mirrors itself on the Alerts screen, and is invisible
// to the other organization; its backtest counts what a replay counts.
func TestEvaluationMonitorsPostgres(t *testing.T) {
	l := newQualityLab(t, false)
	ctx := t.Context()
	body := func(extra string) string {
		return `{"name":"Helpfulness pass rate","team_id":"` + l.acmeTeam + `","type":"evaluation_pass_rate","evaluation":"helpfulness","comparison":"lt","threshold":0.8,"warning_threshold":0.9,"window":"5m","every":"1m","min_count":4,"renotify":"5m","severity":"critical","channels":["acme-hook"]` + extra + `}`
	}
	// Who may write: the team's administrator, for its own team, with a
	// channel open to it.
	for why, attempt := range map[string]struct {
		cookie, csrf, body string
		code               int
	}{
		"another organization's team":    {l.globexUser, l.globexUserCSRF, body(""), 403},
		"another organization's channel": {l.acmeUser, l.acmeUserCSRF, strings.Replace(body(""), "acme-hook", "globex-hook", 1), 422},
		"a channel without the events":   {l.acmeUser, l.acmeUserCSRF, strings.Replace(body(""), "acme-hook", "budget", 1), 422},
		"window not a multiple of every": {l.acmeUser, l.acmeUserCSRF, strings.Replace(body(""), `"every":"1m"`, `"every":"2m"`, 1), 422},
		"warning past the threshold":     {l.acmeUser, l.acmeUserCSRF, strings.Replace(body(""), `"warning_threshold":0.9`, `"warning_threshold":0.5`, 1), 422},
		"a caller's own id":              {l.acmeUser, l.acmeUserCSRF, body(`,"id":"mine"`), 400},
		"a query outside the population": {l.acmeUser, l.acmeUserCSRF, body(`,"query":"provider:openai"`), 422},
	} {
		if got := l.do(attempt.cookie, attempt.csrf, "POST", "/api/v1/admin/monitors", attempt.body); got.Code != attempt.code {
			t.Errorf("%s: %d, want %d: %s", why, got.Code, attempt.code, got.Body.String())
		}
	}
	mon := l.createMonitor(l.acmeUser, l.acmeUserCSRF, body(`,"query":"model:public"`))
	if mon.TeamID != l.acmeTeam || mon.Source != "console" || !mon.CanManage || !strings.HasPrefix(mon.ID, "mon_") {
		t.Fatalf("created %+v", mon)
	}
	// The other organization neither lists nor reads nor changes it.
	if got := adminGet(l.s, "/api/v1/admin/monitors", l.globexUser); got.Code != 200 || strings.Contains(got.Body.String(), mon.ID) {
		t.Fatal("globex list", got.Code, got.Body.String())
	}
	for _, call := range [][2]string{{"GET", "/api/v1/admin/monitors/" + mon.ID}, {"PUT", "/api/v1/admin/monitors/" + mon.ID}, {"DELETE", "/api/v1/admin/monitors/" + mon.ID + "?version=1"}, {"POST", "/api/v1/admin/monitors/" + mon.ID + "/mute"}, {"POST", "/api/v1/admin/monitors/" + mon.ID + "/test"}} {
		payload := ""
		switch {
		case call[0] == "PUT":
			payload = `{"version":1,"name":"x","type":"evaluation_pass_rate","evaluation":"helpfulness","threshold":0.5}`
		case strings.HasSuffix(call[1], "/mute"):
			payload = `{"duration":"1h"}`
		}
		if got := l.do(l.globexUser, l.globexUserCSRF, call[0], call[1], payload); got.Code != 404 {
			t.Errorf("globex %s %s: %d %s", call[0], call[1], got.Code, got.Body.String())
		}
	}
	if got := adminGet(l.s, "/api/v1/admin/monitors/channels?team="+l.acmeTeam, l.globexUser); strings.Contains(got.Body.String(), "acme-hook") {
		t.Error("globex learns Acme's channel")
	}
	if got := adminGet(l.s, "/api/v1/admin/monitors/channels?team="+l.acmeTeam, l.acmeUser); !strings.Contains(got.Body.String(), "acme-hook") || strings.Contains(got.Body.String(), "globex-hook") || strings.Contains(got.Body.String(), `"budget"`) {
		t.Error("acme channels", got.Body.String())
	}

	l.s.runAlertDispatch(ctx) // pins the channel cursors
	step := func() time.Time { return monitorStep(time.Now(), time.Minute) }
	// Below min_count: no data, the state is kept.
	l.seedResults(l.acmeTeam, "helpfulness", "fail", 2, step().Add(-2*time.Minute))
	// The other organization's failures never count for Acme.
	l.seedResults(l.globTeam, "helpfulness", "fail", 50, step().Add(-2*time.Minute))
	l.judge(mon.ID)
	if got, _ := l.monitor(l.acmeUser, mon.ID); got.State.State != "ok" || !got.State.NoData || got.State.Count != 2 {
		t.Fatalf("no data %+v", got.State)
	}
	// 6 pass and 4 fail in the window: 0.6 < 0.8, alert.
	l.seedResults(l.acmeTeam, "helpfulness", "fail", 2, step().Add(-90*time.Second))
	l.seedResults(l.acmeTeam, "helpfulness", "pass", 6, step().Add(-90*time.Second))
	l.judge(mon.ID)
	got, transitions := l.monitor(l.acmeUser, mon.ID)
	if got.State.State != "alert" || got.State.Value == nil || math.Abs(*got.State.Value-0.6) > 1e-9 || got.State.Count != 10 || len(transitions) != 1 || transitions[0]["kind"] != "alert" {
		t.Fatalf("alert %+v %v", got.State, transitions)
	}
	l.s.runAlertDispatch(ctx)
	sent := l.hook.all()
	if len(sent) != 1 || sent[0].event != config.MonitorAlertEvent {
		t.Fatalf("deliveries %+v", sent)
	}
	verifyMonitorSignature(t, sent[0])
	var payload struct {
		Event   string        `json:"event"`
		Monitor monitorNotice `json:"monitor"`
		Message string        `json:"message"`
	}
	if err := json.Unmarshal(sent[0].body, &payload); err != nil {
		t.Fatal(err)
	}
	n := payload.Monitor
	if payload.Event != config.MonitorAlertEvent || n.MonitorID != mon.ID || n.Kind != "alert" || n.State != "alert" || n.Previous != "ok" || n.Severity != "critical" || n.Value == nil || math.Abs(*n.Value-0.6) > 1e-9 || n.Count != 10 || n.Threshold != 0.8 ||
		n.Comparison != "lt" || n.WindowSeconds != 300 || n.Evaluation != "helpfulness" || n.TeamID != l.acmeTeam || n.TransitionID == "" || n.TracesQuery != "evaluation.helpfulness.assessment:fail model:public" {
		t.Fatalf("payload %+v", n)
	}
	// The link opens Traces with the monitor's query and window.
	if !strings.HasPrefix(n.Link, "https://console.example.test/ui/#/traces?") || !strings.Contains(n.Link, "q=evaluation.helpfulness.assessment%3Afail+model%3Apublic") || !strings.Contains(n.Link, "from="+strings.ReplaceAll(n.WindowFrom.Format(time.RFC3339), ":", "%3A")) || !strings.Contains(payload.Message, "60.0%") {
		t.Fatalf("link %s message %s", n.Link, payload.Message)
	}
	// The alert shows on the Alerts screen, for Acme only.
	if got := adminGet(l.s, "/api/v1/admin/alerts", l.acmeUser); !strings.Contains(got.Body.String(), "evaluation_monitor:"+mon.ID) {
		t.Fatal("no alert on the Alerts screen", got.Body.String())
	}
	if got := adminGet(l.s, "/api/v1/admin/alerts", l.globexUser); strings.Contains(got.Body.String(), mon.ID) {
		t.Fatal("globex sees Acme's alert")
	}
	// Still in alert: nothing new until the renotify interval passes.
	l.judge(mon.ID)
	l.s.runAlertDispatch(ctx)
	if len(l.hook.all()) != 1 {
		t.Fatal("renotified too early")
	}
	l.exec(`UPDATE gateway_monitor_states SET notified_at=notified_at - interval '6 minutes' WHERE monitor_id=$1`, mon.ID)
	l.judge(mon.ID)
	l.s.runAlertDispatch(ctx)
	if sent = l.hook.all(); len(sent) != 2 || !strings.Contains(string(sent[1].body), `"kind":"renotify"`) {
		t.Fatalf("renotify %d", len(sent))
	}
	// Muted: the transition is recorded, nothing is sent.
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", "/api/v1/admin/monitors/"+mon.ID+"/mute", `{"duration":"1h"}`); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	l.seedResults(l.acmeTeam, "helpfulness", "pass", 10, step().Add(-70*time.Second)) // 16 of 20: 0.8, not below; warn (< 0.9)
	l.judge(mon.ID)
	l.s.runAlertDispatch(ctx)
	got, transitions = l.monitor(l.acmeUser, mon.ID)
	if got.State.State != "warn" || len(l.hook.all()) != 2 || transitions[0]["kind"] != "warn" || transitions[0]["muted"] != true {
		t.Fatalf("muted warn %+v %v", got.State, transitions[0])
	}
	l.do(l.acmeUser, l.acmeUserCSRF, "POST", "/api/v1/admin/monitors/"+mon.ID+"/mute", `{"duration":""}`)
	// Recovery: 46 of 50.
	l.seedResults(l.acmeTeam, "helpfulness", "pass", 30, step().Add(-65*time.Second))
	l.judge(mon.ID)
	l.s.runAlertDispatch(ctx)
	sent = l.hook.all()
	if got, _ = l.monitor(l.acmeUser, mon.ID); got.State.State != "ok" || len(sent) != 3 || sent[2].event != config.MonitorRecoveredEvent {
		t.Fatalf("recovered %+v, %d deliveries", got.State, len(sent))
	}
	verifyMonitorSignature(t, sent[2])
	if got := adminGet(l.s, "/api/v1/admin/alerts?state=open", l.acmeUser); strings.Contains(got.Body.String(), mon.ID) {
		t.Fatal("the alert stayed open after the recovery")
	}
	// Test notification: the same path, marked test.
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", "/api/v1/admin/monitors/"+mon.ID+"/test", ``); got.Code != 202 {
		t.Fatal(got.Code, got.Body.String())
	}
	l.s.runAlertDispatch(ctx)
	if sent = l.hook.all(); len(sent) != 4 || !strings.Contains(string(sent[3].body), `"kind":"test"`) {
		t.Fatalf("test notification %d", len(sent))
	}
	verifyMonitorSignature(t, sent[3])
	// The monitor as YAML, read back as configuration.
	detail := adminGet(l.s, "/api/v1/admin/monitors/"+mon.ID, l.acmeUser)
	var doc struct {
		YAML    string         `json:"yaml"`
		Example map[string]any `json:"example_payload"`
	}
	_ = json.Unmarshal(detail.Body.Bytes(), &doc)
	if !strings.Contains(doc.YAML, "evaluation:\n    monitors:\n        items:\n            - id: "+mon.ID) || !strings.Contains(doc.YAML, "threshold: 0.8") || doc.Example["event"] != config.MonitorAlertEvent {
		t.Fatalf("yaml %s", doc.YAML)
	}
	// A monitor's metrics never name a monitor, team or organization.
	text := l.metricsText()
	if seriesSum(text, "gateway_evaluation_monitor_transitions_total", `type="evaluation_pass_rate"`, `kind="alert"`) != 1 || strings.Contains(text, mon.ID) {
		t.Errorf("monitor metrics\n%s", text)
	}
	// A 30 minute window reads as 30m in the message.
	if text := monitorText("m7gtw", monitorNotice{Name: "n", TeamID: "t", Type: config.MonitorCount, Kind: "alert", State: "alert", Severity: "warning", Evaluation: "e", Assessment: "fail", Comparison: "gt", Threshold: 3, WindowSeconds: 1800}); !strings.Contains(text, "over 30m (") {
		t.Errorf("window text: %s", text)
	}
	// Edit and delete, at the right version.
	edited := l.do(l.acmeUser, l.acmeUserCSRF, "PUT", "/api/v1/admin/monitors/"+mon.ID, strings.Replace(body(`,"version":1`), "0.8", "0.5", 1))
	if edited.Code != 200 {
		t.Fatal(edited.Code, edited.Body.String())
	}
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "DELETE", "/api/v1/admin/monitors/"+mon.ID+"?version=1", ""); got.Code != 409 {
		t.Fatal("stale delete", got.Code)
	}
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "DELETE", "/api/v1/admin/monitors/"+mon.ID+"?version=2", ""); got.Code != 204 {
		t.Fatal(got.Code, got.Body.String())
	}
	// The flag off: every route answers 404.
	editLiveConfig(l.s, func(c *config.Config) { c.Features[evaltypes.EvaluationMonitorsFlag] = false })
	if got := adminGet(l.s, "/api/v1/admin/monitors", l.acmeUser); got.Code != 404 {
		t.Fatal("flag off", got.Code)
	}
}

// The backtest counts the transitions a replay of the same
// steps records, for each monitor type that reads results.
func TestEvaluationMonitorBacktestMatchesReplayPostgres(t *testing.T) {
	l := newQualityLab(t, false)
	editLiveConfig(l.s, func(c *config.Config) { c.Evaluation.Monitors.BacktestDays = 1 })
	c := l.s.config.Load()
	now := time.Now()
	end := monitorStep(now, 5*time.Minute)
	// A day of results: mostly passing, with three dips of failures and a
	// quiet stretch with too few results to judge.
	for i := 0; i < 24*12; i++ {
		at := end.Add(-time.Duration(i+1)*5*time.Minute + 30*time.Second)
		pass, fail := 9, 1
		switch {
		case i%70 >= 60:
			pass, fail = 4, 6
		case i%70 >= 55:
			pass, fail = 17, 3
		case i >= 200 && i < 215:
			pass, fail = 0, 0
		}
		l.seedResults(l.acmeTeam, "helpfulness", "pass", pass, at)
		l.seedResults(l.acmeTeam, "helpfulness", "fail", fail, at)
	}
	warnAt := 0.86
	for name, m := range map[string]config.Monitor{
		"pass rate":       {ID: "bt-rate", Name: "rate", TeamID: l.acmeTeam, Type: config.MonitorPassRate, Evaluation: "helpfulness", Threshold: 0.7, WarningThreshold: &warnAt, Window: "15m", Every: "5m", MinCount: 5},
		"failure count":   {ID: "bt-count", Name: "count", TeamID: l.acmeTeam, Type: config.MonitorCount, Evaluation: "helpfulness", Assessment: "fail", Threshold: 10, Window: "30m", Every: "5m"},
		"no data alerts":  {ID: "bt-nodata", Name: "nodata", TeamID: l.acmeTeam, Type: config.MonitorPassRate, Evaluation: "helpfulness", Threshold: 0.5, Window: "10m", Every: "5m", MinCount: 5, NoData: config.MonitorNoDataAlert},
		"one minute step": {ID: "bt-minute", Name: "minute", TeamID: l.acmeTeam, Type: config.MonitorPassRate, Evaluation: "helpfulness", Threshold: 0.7, Window: "20m", Every: "1m", MinCount: 3},
	} {
		if err := m.Validate(); err != nil {
			t.Fatal(name, err)
		}
		applied := m.Applied()
		backtest, err := l.s.backtestMonitor(t.Context(), c, applied, now)
		if err != nil {
			t.Fatal(name, err)
		}
		// The replay: the scheduler's own read and rule, step by step.
		state, alerts, warnings, recoveries := config.MonitorStateOK, 0, 0, 0
		for at := backtest.From.Add(applied.EveryD); !at.After(backtest.To); at = at.Add(applied.EveryD) {
			value, count, _, err := l.s.monitorNow(t.Context(), c, applied, at)
			if err != nil {
				t.Fatal(name, err)
			}
			if j := monitorJudge(applied, state, value, count); j.State != state {
				switch j.State {
				case config.MonitorStateAlert:
					alerts++
				case config.MonitorStateWarn:
					warnings++
				default:
					recoveries++
				}
				state = j.State
			}
		}
		if backtest.Alerts != alerts || backtest.Warnings != warnings || backtest.Recoveries != recoveries || alerts == 0 {
			t.Errorf("%s: backtest %d alerts, %d warnings, %d recoveries; replay %d, %d, %d", name, backtest.Alerts, backtest.Warnings, backtest.Recoveries, alerts, warnings, recoveries)
		}
		if backtest.Steps != int(24*time.Hour/applied.EveryD) || len(backtest.Points) == 0 || len(backtest.Points) > monitorBacktestPoints {
			t.Errorf("%s: %d steps, %d points", name, backtest.Steps, len(backtest.Points))
		}
	}
	// The API answers the same replay for a draft, and refuses a draft
	// the session could not store.
	draft := `{"name":"draft","team_id":"` + l.acmeTeam + `","type":"evaluation_pass_rate","evaluation":"helpfulness","threshold":0.7,"window":"15m","every":"5m","min_count":5}`
	got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", "/api/v1/admin/monitors/backtest", draft)
	var out struct {
		Backtest monitorBacktest `json:"backtest"`
		Example  map[string]any  `json:"example_payload"`
	}
	if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &out) != nil || out.Backtest.Alerts == 0 || out.Example["monitor"] == nil {
		t.Fatal("backtest api", got.Code, got.Body.String())
	}
	if got := l.do(l.globexUser, l.globexUserCSRF, "POST", "/api/v1/admin/monitors/backtest", draft); got.Code != 403 {
		t.Fatal("globex backtests Acme's results", got.Code)
	}
}

// A monitor declared in YAML is listed read-only for its own
// team, can be muted but not changed, is judged like a stored one, and the
// settings endpoint shows the block in effect with the declared monitors
// of the reader's teams only.
func TestEvaluationMonitorsYAMLAndSettingsPostgres(t *testing.T) {
	l := newQualityLab(t, false)
	editLiveConfig(l.s, func(c *config.Config) {
		c.Evaluation.Monitors.Items = []config.Monitor{
			{ID: "acme-failures", Name: "Acme failures", TeamID: l.acmeTeam, Type: config.MonitorCount, Evaluation: "helpfulness", Threshold: 3, Window: "5m", Every: "1m", Channels: []string{"acme-hook"}},
			{ID: "globex-failures", Name: "Globex failures", TeamID: l.globTeam, Type: config.MonitorCount, Evaluation: "helpfulness", Threshold: 3, Window: "5m", Every: "1m"},
		}
		c.Evaluation.Metrics.MaxEvaluations = 77
	})
	if err := l.s.config.Load().Validate(); err != nil && strings.Contains(err.Error(), "monitor") {
		t.Fatal(err)
	}
	list := adminGet(l.s, "/api/v1/admin/monitors", l.acmeUser)
	if list.Code != 200 || !strings.Contains(list.Body.String(), `"id":"acme-failures"`) || !strings.Contains(list.Body.String(), `"source":"yaml"`) || strings.Contains(list.Body.String(), "globex-failures") {
		t.Fatal(list.Code, list.Body.String())
	}
	for _, call := range [][3]string{{"PUT", "/api/v1/admin/monitors/acme-failures", `{"version":1,"name":"x","team_id":"` + l.acmeTeam + `","type":"evaluation_count","evaluation":"helpfulness","threshold":1}`}, {"DELETE", "/api/v1/admin/monitors/acme-failures?version=1", ""}} {
		if got := l.do(l.acmeUser, l.acmeUserCSRF, call[0], call[1], call[2]); got.Code != 409 || !strings.Contains(got.Body.String(), "yaml_managed") {
			t.Errorf("%s: %d %s", call[0], got.Code, got.Body.String())
		}
		// The other organization does not even learn it exists.
		if got := l.do(l.globexUser, l.globexUserCSRF, call[0], call[1], call[2]); got.Code != 404 {
			t.Errorf("globex %s: %d %s", call[0], got.Code, got.Body.String())
		}
	}
	l.seedResults(l.acmeTeam, "helpfulness", "fail", 5, monitorStep(time.Now(), time.Minute).Add(-90*time.Second))
	l.judge("acme-failures")
	got, transitions := l.monitor(l.acmeUser, "acme-failures")
	if got.State.State != "alert" || got.State.Count != 5 || got.CanManage || len(transitions) != 1 {
		t.Fatalf("yaml monitor %+v %v", got, transitions)
	}
	if muted := l.do(l.acmeUser, l.acmeUserCSRF, "POST", "/api/v1/admin/monitors/acme-failures/mute", `{"duration":"1h"}`); muted.Code != 200 {
		t.Fatal(muted.Code, muted.Body.String())
	}
	// Pausing a monitor in alert closes it: the channel that was told of
	// the alert is told of the recovery, and the alert is resolved.
	ctx := t.Context()
	l.s.runAlertDispatch(ctx)
	before := len(l.hook.all())
	editLiveConfig(l.s, func(c *config.Config) { c.Evaluation.Monitors.Items[0].Disabled = true })
	l.s.runMonitors(ctx, l.s.config.Load())
	l.s.runAlertDispatch(ctx)
	sent := l.hook.all()
	if closed, _ := l.monitor(l.acmeUser, "acme-failures"); closed.State.State != "ok" || len(sent) != before+1 || sent[len(sent)-1].event != config.MonitorRecoveredEvent {
		t.Fatalf("paused monitor: state %s, %d deliveries after %d", closed.State.State, len(sent), before)
	}
	if got := adminGet(l.s, "/api/v1/admin/alerts?state=open", l.acmeUser); strings.Contains(got.Body.String(), "acme-failures") {
		t.Fatal("the alert of a paused monitor stayed open")
	}
	settings := adminGet(l.s, "/api/v1/admin/evaluation/settings", l.acmeUser)
	var out struct {
		Evaluation struct {
			Metrics  map[string]any `json:"metrics"`
			Monitors struct {
				Tick       string           `json:"tick"`
				MaxPerTeam int              `json:"max_per_team"`
				ConsoleURL string           `json:"console_url"`
				Items      []config.Monitor `json:"items"`
			} `json:"monitors"`
		} `json:"evaluation"`
		Sources map[string]string `json:"sources"`
	}
	if settings.Code != 200 || json.Unmarshal(settings.Body.Bytes(), &out) != nil {
		t.Fatal(settings.Code, settings.Body.String())
	}
	if out.Evaluation.Metrics["max_evaluations"] != float64(77) || out.Sources["max_evaluations"] != "configuration" || out.Sources["max_teams"] != "default" || out.Evaluation.Monitors.Tick != "30s" || out.Evaluation.Monitors.MaxPerTeam != 50 ||
		out.Evaluation.Monitors.ConsoleURL != "https://console.example.test" || len(out.Evaluation.Monitors.Items) != 1 || out.Evaluation.Monitors.Items[0].ID != "acme-failures" {
		t.Fatalf("settings %s", settings.Body.String())
	}
	// The per-team bound counts YAML and stored monitors together.
	editLiveConfig(l.s, func(c *config.Config) { c.Evaluation.Monitors.MaxPerTeam = 2 })
	body := `{"name":"n","team_id":"` + l.acmeTeam + `","type":"evaluation_count","evaluation":"helpfulness","threshold":1}`
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", "/api/v1/admin/monitors", body); got.Code != 201 {
		t.Fatal(got.Code, got.Body.String())
	}
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", "/api/v1/admin/monitors", body); got.Code != 409 || !strings.Contains(got.Body.String(), "monitor_limit") {
		t.Fatal("limit", got.Code, got.Body.String())
	}
}

// The other monitor types. A span query monitor counts the
// team's spans matching a query (an evaluation term included) and links to
// them; a judge spend monitor adds the known judge cost; an evaluator
// health monitor alerts when the evaluator is degraded; each transition
// shows how its delivery went.
func TestEvaluationMonitorTypesPostgres(t *testing.T) {
	l := newQualityLab(t, false)
	ctx := t.Context()
	editLiveConfig(l.s, func(c *config.Config) { c.Features[corekit.TraceQueryFlag] = true })
	l.s.runAlertDispatch(ctx)
	step := monitorStep(time.Now(), time.Minute)
	// The spans of both organizations' requests, moved into the last
	// closed step. Spans are partitioned by UTC day: near midnight that
	// step is in the previous day, whose partition this fresh database
	// never needed, so it is made first, as the span writer does.
	moved := step.Add(-90 * time.Second)
	if err := l.db.EnsureSpanPartitions(ctx, []time.Time{moved}, 1); err != nil {
		t.Fatal(err)
	}
	l.exec(`UPDATE gateway_spans SET started_at=$1`, moved)
	create := func(extra string) monitorOut {
		return l.createMonitor(l.acmeUser, l.acmeUserCSRF, `{"team_id":"`+l.acmeTeam+`","window":"5m","every":"1m","channels":["acme-hook"],`+extra+`}`)
	}
	// Spans: the team's own request span only, never Globex's.
	spans := create(`"name":"Requests","type":"span_query","query":"span.kind:request","comparison":"gte","threshold":1`)
	l.judge(spans.ID)
	got, transitions := l.monitor(l.acmeUser, spans.ID)
	if got.State.State != "alert" || got.State.Count != 1 || len(transitions) != 1 || !strings.Contains(got.Link, "scope=spans") || !strings.Contains(got.Link, "q=span.kind%3Arequest") {
		t.Fatalf("span query monitor %+v link %s", got.State, got.Link)
	}
	// A span query over an evaluation result.
	l.scoreOK(testToken, `{"id":"neg-1","name":"sentiment","string_value":"negative","metric_type":"categorical","request_id":"res-acme-1"}`)
	sentiment := create(`"name":"Negative sentiment","type":"span_query","query":"evaluation.sentiment.value:negative span.kind:request","threshold":0`)
	l.judge(sentiment.ID)
	if got, _ := l.monitor(l.acmeUser, sentiment.ID); got.State.State != "alert" || got.State.Count != 1 {
		t.Fatalf("evaluation span query %+v", got.State)
	}
	// Judge spend: the known cost of the runs in the window.
	for i := 0; i < 3; i++ {
		l.exec(`INSERT INTO gateway_eval_scores(id,team_id,name,data_type,value,source,target_type,target_id,created_by,created_at,scope,request_id,assessment,metric_type,status,origin,model,organization_id,judge_cost_usd,judge_cost_state)
VALUES($1,$2,'costly','boolean',1,'llm','request','res-acme-1','seed',$3,'span','res-acme-1','pass','boolean','ok','app','public',$4,0.5,'known')`, fmt.Sprintf("cost-%d", i), l.acmeTeam, step.Add(-90*time.Second), l.acme)
	}
	spend := create(`"name":"Judge spend","type":"evaluation_judge_cost","evaluation":"costly","threshold":1`)
	l.judge(spend.ID)
	if got, _ := l.monitor(l.acmeUser, spend.ID); got.State.State != "alert" || got.State.Value == nil || *got.State.Value != 1.5 {
		t.Fatalf("judge spend %+v", got.State)
	}
	// Evaluator health: three failed runs of a code evaluator.
	var ev store.EvalEvaluator
	if made := l.asAdmin("POST", "/api/v1/admin/evals/evaluators", `{"team_id":"`+l.acmeTeam+`","name":"contains-x","rule":{"type":"contains","value":"x"},"output":{"data_type":"boolean"}}`); made.Code != 201 || json.Unmarshal(made.Body.Bytes(), &ev) != nil {
		t.Fatal(made.Code, made.Body.String())
	}
	// An evaluator of another team is refused like one that does not exist.
	if bad := l.do(l.globexUser, l.globexUserCSRF, "POST", "/api/v1/admin/monitors", `{"name":"h","team_id":"`+l.globTeam+`","type":"evaluator_health","evaluator_id":"`+ev.ID+`"}`); bad.Code != 422 {
		t.Fatal("another team's evaluator", bad.Code, bad.Body.String())
	}
	health := l.createMonitor(l.acmeUser, l.acmeUserCSRF, `{"name":"Health","team_id":"`+l.acmeTeam+`","type":"evaluator_health","evaluator_id":"`+ev.ID+`","every":"1m","channels":["acme-hook"]}`)
	l.judge(health.ID)
	if got, _ := l.monitor(l.acmeUser, health.ID); got.State.State != "ok" {
		t.Fatalf("healthy evaluator %+v", got.State)
	}
	for i := 0; i < 3; i++ {
		l.exec(`INSERT INTO gateway_eval_scores(id,team_id,name,data_type,source,target_type,target_id,created_by,scope,request_id,assessment,metric_type,status,status_reason,origin,organization_id,evaluator_id,evaluator_version)
VALUES($1,$2,'contains-x','boolean','code','request','res-acme-1','seed','span','res-acme-1','none','boolean','error','judge_failed','app',$3,$4,1)`, fmt.Sprintf("herr-%d", i), l.acmeTeam, l.acme, ev.ID)
	}
	l.judge(health.ID)
	got, transitions = l.monitor(l.acmeUser, health.ID)
	if got.State.State != "alert" || got.State.Value == nil || *got.State.Value != 1 || len(transitions) != 1 {
		t.Fatalf("degraded evaluator %+v", got.State)
	}
	// The deliveries of the four alerts, shown on each transition.
	l.s.runAlertDispatch(ctx)
	detail := adminGet(l.s, "/api/v1/admin/monitors/"+health.ID, l.acmeUser)
	if sent := l.hook.all(); len(sent) != 4 || !strings.Contains(detail.Body.String(), `"deliveries":[{"channel_id":"acme-hook","status":"delivered"`) {
		t.Fatalf("%d deliveries; %s", len(l.hook.all()), detail.Body.String())
	}
	var last struct {
		Monitor monitorNotice `json:"monitor"`
		Message string        `json:"message"`
	}
	sent := l.hook.all()
	_ = json.Unmarshal(sent[len(sent)-1].body, &last)
	if last.Monitor.Type != config.MonitorHealth || last.Monitor.Evaluation != "contains-x" || !strings.Contains(last.Message, "health of contains-x is degraded") {
		t.Fatalf("health notice %+v %s", last.Monitor, last.Message)
	}
	// With the query language off a span query monitor keeps its state
	// and says why; it is not judged without its query.
	editLiveConfig(l.s, func(c *config.Config) { c.Features[corekit.TraceQueryFlag] = false })
	l.judge(spans.ID)
	if got, _ := l.monitor(l.acmeUser, spans.ID); got.State.State != "alert" || got.State.ErrorClass != "query_disabled" {
		t.Fatalf("query language off %+v", got.State)
	}
}
