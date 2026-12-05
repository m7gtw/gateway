package gateway

import (
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

// With the analytics store
// span engine, an evaluation breakdown by request fields (requested model,
// provider, operation, a tag) reads the judged requests' rows from the
// request log while analytics_store_usage is off, and answers what the
// copy answers once it is on, on both engines and both flag states.
func TestEvaluationUsageBreakdownPostgres(t *testing.T) { runEvaluationUsageBreakdown(t, false) }
func TestEvaluationUsageBreakdownPostgresClickHouse(t *testing.T) {
	runEvaluationUsageBreakdown(t, true)
}

func runEvaluationUsageBreakdown(t *testing.T, analyticsStore bool) {
	l := newQualityLab(t, analyticsStore)
	l.exec(`UPDATE gateway_usage_events SET tags='{"feature":"search"}', requested_model='public' WHERE request_id='res-acme-1'`)
	for i, a := range []string{"pass", "pass", "pass", "fail"} {
		l.scoreOK(testToken, fmt.Sprintf(`{"id":"u-%d","name":"helpfulness","metric_type":"boolean","value":%d,"assessment":"%s","request_id":"res-acme-1"}`, i, map[bool]int{true: 1, false: 0}[a == "pass"], a))
	}
	l.scoreOK(globexToken, `{"id":"u-gx","name":"helpfulness","metric_type":"boolean","value":0,"assessment":"fail","request_id":"res-globex-1"}`)
	if analyticsStore {
		// No copy: an empty table stands where a stale or absent one
		// would, so only the request log can name the fields.
		if err := l.s.analyticsStore.Reset(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	window := "from=" + time.Now().Add(-time.Hour).UTC().Format(time.RFC3339) + "&to=" + time.Now().Add(time.Minute).UTC().Format(time.RFC3339)
	q := window + "&metrics=evaluations,pass_rate&group_by=requested_model,provider,operation,tag:feature&evaluation=helpfulness"
	check := func(phase string, a analyticsAnswer) {
		t.Helper()
		if len(a.Rows) != 1 || a.Rows[0][0] != "public" || a.Rows[0][1] == "" || a.Rows[0][2] != "chat" || a.Rows[0][3] != "search" || a.cell(t, "evaluations") != float64(4) || a.cell(t, "pass_rate") != 0.75 {
			t.Fatalf("%s: %v %+v", phase, a.Columns, a.Rows)
		}
	}
	off := l.query(l.acmeUser, q)
	check("usage copy off", off)
	// The other organization's reader joins only its own request.
	if gx := l.query(l.globexUser, q); len(gx.Rows) != 1 || gx.Rows[0][3] != "" || gx.cell(t, "evaluations") != float64(1) {
		t.Fatalf("globex %+v", gx.Rows)
	}
	editLiveConfig(l.s, func(c *config.Config) {
		c.Features["analytics_store_usage"], c.Features["usage_analytics"] = true, true
	})
	if analyticsStore {
		drainCopy(t, l.s, l.db)
	}
	on := l.query(l.acmeUser, q)
	check("usage copy on", on)
	if !reflect.DeepEqual(off.Rows, on.Rows) {
		t.Fatalf("the request log and the copy disagree: %+v vs %+v", off.Rows, on.Rows)
	}
}
