package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"runtime"
	"sort"
	"strconv"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/jackc/pgx/v5"

	"github.com/m7gtw/gateway/internal/store"
)

// What the prompt traffic reads cost at a realistic request log
// volume, without and with their indexes, on PostgreSQL (the prompt page's
// figures and the list's 7-day counts, through store.UsageQuery as the API
// runs them) and on the analytics store (the request log copy and the span
// table filtered by one prompt, with the predicate the query compiler
// writes). Not part of any gate: it runs only with
// GATEWAY_PROMPT_PROBE=<rows> and writes its figures to
// GATEWAY_PROMPT_PROBE_OUT as JSON; the ClickHouse half needs
// GATEWAY_TEST_CLICKHOUSE_ADDRESS.
func TestPromptTrafficLoadProbe(t *testing.T) {
	n, _ := strconv.Atoi(os.Getenv("GATEWAY_PROMPT_PROBE"))
	if n <= 0 {
		t.Skip("set GATEWAY_PROMPT_PROBE=<rows> to measure the prompt traffic reads")
	}
	db, url := isolatedPostgresStore(t)
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	const teams, prompts, days = 20, 40, 30
	tracked := 10 // percent of the requests that record a prompt
	write := time.Now()
	// Requests over 30 days, 20 teams; one in ten records one of 50 prompts
	// (each owned by one team) in one of three revisions and sources.
	if _, err = conn.Exec(ctx, `INSERT INTO gateway_usage_events(occurred_at,request_id,trace_id,principal,key_id,team,operation,model,provider,status,duration_ms,input_tokens,output_tokens,prompt_id,prompt_revision,prompt_source)
SELECT now()-(random()*$2*interval '1 day'),'r-'||i,lpad(to_hex(i),32,'0'),'p','k','team-'||(i%$3),'chat','m','a',CASE WHEN i%37=0 THEN 500 ELSE 200 END,(random()*3000)::int,(random()*900)::int,(random()*300)::int,
 CASE WHEN i%100<$4 THEN 'prompt-'||((i%$3)+$3*((i/100)%($5/$3))) END,CASE WHEN i%100<$4 THEN 1+i%3 END,CASE WHEN i%100<$4 THEN (ARRAY['rendered','declared','system'])[1+i%3] END
FROM generate_series(1,$1) i`, n, days, teams, tracked, prompts); err != nil {
		t.Fatal(err)
	}
	if _, err = conn.Exec(ctx, `VACUUM (ANALYZE) gateway_usage_events`); err != nil {
		t.Fatal(err)
	}
	writeSeconds := time.Since(write).Seconds()
	type figure struct {
		Name  string  `json:"name"`
		Rows  int64   `json:"rows"`
		P50   float64 `json:"p50_ms"`
		P95   float64 `json:"p95_ms"`
		Index bool    `json:"index"`
	}
	type run struct {
		Engine  string   `json:"engine"`
		Rows    int      `json:"rows"`
		Figures []figure `json:"figures"`
		Build   float64  `json:"index_build_seconds"`
		Write   float64  `json:"write_seconds"`
	}
	const repeat = 20
	timeIt := func(name string, index bool, read func() (int64, error)) figure {
		t.Helper()
		if _, err := read(); err != nil {
			t.Fatal(name, err)
		}
		var ms []float64
		var rows int64
		for i := 0; i < repeat; i++ {
			began := time.Now()
			r, err := read()
			if err != nil {
				t.Fatal(name, err)
			}
			ms = append(ms, float64(time.Since(began).Microseconds())/1000)
			rows = r
		}
		sort.Float64s(ms)
		return figure{Name: name, Rows: rows, P50: ms[len(ms)/2], P95: ms[len(ms)*95/100], Index: index}
	}
	now := time.Now().UTC()
	usage := func(from time.Duration, q store.UsageQuery) func() (int64, error) {
		return func() (int64, error) {
			q.From, q.To, q.Limit, q.Timeout = now.Add(-from), now.Add(time.Minute), 1000, time.Minute
			res, err := db.UsageQuery(ctx, q)
			var total int64
			for _, r := range res.Rows {
				total += cellInt(r[len(r)-1])
			}
			return total, err
		}
	}
	page := func() store.UsageQuery {
		return store.UsageQuery{GroupBy: []string{"prompt_revision"}, Metrics: []string{"errors", "p50_latency_ms", "p95_latency_ms", "input_tokens", "requests"}, Filters: map[string][]string{"prompt_id": {"prompt-7"}}, ScopeTeams: []string{"team-7"}}
	}
	list := store.UsageQuery{GroupBy: []string{"team", "prompt_id"}, NonEmpty: []string{"prompt_id"}, Metrics: []string{"requests"}, Filters: map[string][]string{}}
	for i := 0; i < teams; i++ {
		list.ScopeTeams = append(list.ScopeTeams, "team-"+strconv.Itoa(i))
	}
	pgReads := func(index bool) []figure {
		return []figure{
			timeIt("prompt page: one prompt, 7 days", index, usage(7*24*time.Hour, page())),
			timeIt("prompt page: one prompt, 30 days", index, usage(30*24*time.Hour, page())),
			timeIt("prompt list: requests of every prompt, 7 days", index, usage(7*24*time.Hour, list)),
		}
	}
	pg := run{Engine: "database", Rows: n, Write: writeSeconds}
	pg.Figures = append(pg.Figures, pgReads(false)...)
	built := time.Now()
	if ready, err := db.EnsurePromptIndexes(ctx); err != nil || !ready {
		t.Fatal("indexes", ready, err)
	}
	if _, err = conn.Exec(ctx, `ANALYZE gateway_usage_events`); err != nil {
		t.Fatal(err)
	}
	pg.Build = time.Since(built).Seconds()
	pg.Figures = append(pg.Figures, pgReads(true)...)
	runs := []run{pg}

	if address := os.Getenv("GATEWAY_TEST_CLICKHOUSE_ADDRESS"); address != "" {
		conf := clickhouseTestConfig(t)
		s := fixture(t, "http://127.0.0.1:1")
		withClickHouse(t, s, conf)
		chs := s.analyticsStore
		if err := chs.EnsureSchema(ctx); err != nil {
			t.Fatal(err)
		}
		if err := chs.Spans().EnsureSchema(ctx); err != nil {
			t.Fatal(err)
		}
		cc, err := clickhouse.Open(&clickhouse.Options{Addr: []string{address}, Auth: clickhouse.Auth{Database: conf.Database, Username: os.Getenv("GATEWAY_TEST_CLICKHOUSE_USER"), Password: os.Getenv("GATEWAY_TEST_CLICKHOUSE_PASSWORD")}})
		if err != nil {
			t.Fatal(err)
		}
		defer cc.Close()
		write := time.Now()
		promptOf := fmt.Sprintf("if(number%%100<%d, concat('prompt-', toString((number%%%d)+%d*intDiv(number,100)%%%d)), '')", tracked, teams, teams, prompts/teams)
		if err := cc.Exec(ctx, `INSERT INTO gateway_usage_events_v1 (id,occurred_at,request_id,trace_id,principal,key_id,team,operation,model,provider,status,duration_ms,tags,owner_kind,owner_id,end_user,session_id,timeout_kind,requested_model,service_tier,error_code,guardrail_blocked,origin,helper_kind,parent_request_id,batch_id,organization_id,prompt_id,prompt_revision,prompt_source)
SELECT number, now64(6)-toIntervalSecond(rand()%(30*86400)), concat('r-',toString(number)), hex(number), 'p','k', concat('team-',toString(number%20)),'chat','m','a', if(number%37=0,500,200), rand()%3000, map(), '','','','','','','','','','','','','','',`+promptOf+`, if(number%100<10, toInt32(1+number%3), 0), if(number%100<10, 'rendered', '') FROM numbers(`+strconv.Itoa(n)+`)`); err != nil {
			t.Fatal("usage copy", err)
		}
		if err := cc.Exec(ctx, `INSERT INTO gateway_spans_v1 (copy_id,team_id,trace_id,span_id,kind,name,origin,started_at,duration_us,status,cost_state,attributes,written_at)
SELECT 0, concat('team-',toString(number%20)), hex(number), hex(number), 'request','POST /v1/chat/completions','app', now64(6)-toIntervalSecond(rand()%(30*86400)), rand()%3000000, 'ok','none',
 if(number%100<10, concat('{"prompt_id":"', `+promptOf+`, '","prompt_revision":', toString(1+number%3), '}'), '{}'), now64(6) FROM numbers(`+strconv.Itoa(n)+`)`); err != nil {
			t.Fatal("spans", err)
		}
		chWrite := time.Since(write).Seconds()
		count := func(sql string) func() (int64, error) {
			return func() (int64, error) {
				var v uint64
				err := cc.QueryRow(ctx, sql).Scan(&v)
				return int64(v), err
			}
		}
		copyRead := `SELECT count() FROM gateway_usage_events_v1 WHERE occurred_at >= now() - INTERVAL 7 DAY AND team = 'team-7' AND prompt_id = 'prompt-7'`
		spanRead := `SELECT count() FROM gateway_spans_v1 WHERE team_id = 'team-7' AND started_at >= now() - INTERVAL 7 DAY AND kind = 'request' AND JSONExtractString(attributes, 'prompt_id') = 'prompt-7'`
		chReads := func(index bool) []figure {
			return []figure{timeIt("request log copy: one prompt, 7 days", index, count(copyRead)), timeIt("spans: request spans of one prompt, 7 days", index, count(spanRead))}
		}
		ch := run{Engine: "analytics_store", Rows: n, Write: chWrite}
		ch.Figures = append(ch.Figures, chReads(false)...)
		built := time.Now()
		// The candidate: a bloom filter skip index on the expression each
		// read filters by, materialized over the probe's parts. The
		// gateway does not create it (no measured gain).
		for table, expr := range map[string]string{"gateway_usage_events_v1": "prompt_id", "gateway_spans_v1": "JSONExtractString(attributes, 'prompt_id')"} {
			if err := cc.Exec(ctx, "ALTER TABLE "+table+" ADD INDEX IF NOT EXISTS prompt_bf "+expr+" TYPE bloom_filter GRANULARITY 4"); err != nil {
				t.Fatal(err)
			}
			if err := cc.Exec(clickhouse.Context(ctx, clickhouse.WithSettings(clickhouse.Settings{"mutations_sync": 2})), "ALTER TABLE "+table+" MATERIALIZE INDEX prompt_bf"); err != nil {
				t.Fatal(err)
			}
		}
		ch.Build = time.Since(built).Seconds()
		ch.Figures = append(ch.Figures, chReads(true)...)
		runs = append(runs, ch)
	}
	out := map[string]any{"probe_name": "prompt_traffic", "recorded": time.Now().Format("2006-01-02"), "machine": runtime.GOOS + "/" + runtime.GOARCH + ", databases in local containers", "postgresql": "16, VACUUM (ANALYZE) after the load", "analytics_store": "ClickHouse 25.12", "probe": "internal/gateway/prompt_traffic_probe_test.go (TestPromptTrafficLoadProbe)", "tracked_percent": tracked, "teams": teams, "prompts": prompts, "days": days, "runs_per_case": repeat, "runs": runs}
	raw, _ := json.MarshalIndent(out, "", " ")
	if path := os.Getenv("GATEWAY_PROMPT_PROBE_OUT"); path != "" {
		if err := os.WriteFile(path, append(raw, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Log(string(raw))
}
