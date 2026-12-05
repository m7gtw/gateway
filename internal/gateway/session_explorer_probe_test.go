package gateway

import (
	"context"
	"encoding/json"
	"os"
	"sort"
	"strconv"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// The session and end user lists at a realistic volume, on both
// span engines. Not part of any gate: it runs only with
// GATEWAY_SESSION_PROBE=<traces> (PostgreSQL from the owned fixtures; the
// analytics store when GATEWAY_TEST_CLICKHOUSE_ADDRESS is set and
// GATEWAY_SESSION_PROBE_ENGINE=analytics_store). The summary rows are
// generated in the database directly (a session is ten traces 30 s apart,
// sessions = traces / 10, end users = sessions / 10, two teams in two
// organizations, 30 days, 2.7% of traces in error), so the reads see the
// shape the span writer leaves without paying for writing every span. The
// figures go to GATEWAY_SESSION_PROBE_OUT as JSON.

func TestSessionExplorerLoadProbe(t *testing.T) {
	n, _ := strconv.Atoi(os.Getenv("GATEWAY_SESSION_PROBE"))
	if n <= 0 {
		t.Skip("set GATEWAY_SESSION_PROBE=<traces> to measure the session and end user lists")
	}
	engine := os.Getenv("GATEWAY_SESSION_PROBE_ENGINE")
	if engine == "" {
		engine = "database"
	}
	l := newLadderLab(t, false)
	// The data spans 30 days: retention must keep them (the analytics
	// store applies it as a TTL).
	editLiveConfig(l.s, func(c *config.Config) { c.Spans.RetentionDays = 40 })
	l.s.base.Spans.RetentionDays = 40
	var cc clickhouse.Conn
	if engine == "analytics_store" {
		conf := clickhouseTestConfig(t)
		withClickHouse(t, l.s, conf)
		l.s.base.Spans.Engine = config.SpanEngineAnalyticsStore
		var err error
		if cc, err = clickhouse.Open(&clickhouse.Options{Addr: conf.Addresses, Auth: clickhouse.Auth{Database: conf.Database, Username: os.Getenv("GATEWAY_TEST_CLICKHOUSE_USER"), Password: os.Getenv("GATEWAY_TEST_CLICKHOUSE_PASSWORD")}}); err != nil {
			t.Fatal(err)
		}
		defer cc.Close()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Hour)
	defer cancel()
	now := time.Now().UTC().Truncate(time.Second)
	start := now.Add(-30 * 24 * time.Hour)
	sessions, users := n/10, n/100
	began := time.Now()
	if engine == "database" {
		l.exec(`INSERT INTO gateway_trace_summaries(team_id,organization_id,trace_id,first_at,last_at,root_span_id,root_request_id,root_name,root_origin,spans,requests,llm_calls,errors,cost_state,cost_usd,input_tokens,output_tokens,models,session_id,end_user,origin)
SELECT CASE WHEN s%2=0 THEN $1 ELSE $2 END, CASE WHEN s%2=0 THEN $3 ELSE $4 END, md5(i::text),
 $5::timestamptz + make_interval(secs => (s::float8/$6) * 2592000 + (i/$6) * 30), $5::timestamptz + make_interval(secs => (s::float8/$6) * 2592000 + (i/$6) * 30 + 1.5),
 substr(md5('s'||i),1,16), 'probe-'||i, 'POST /v1/chat/completions', 'app', 4, 1, 1, CASE WHEN i%37=0 THEN 1 ELSE 0 END, 'known', (0.00001 + (i%97)*0.000001)::numeric, 100+i%900, 20+i%400,
 ARRAY['chat-default'], 'sess-'||s, 'user-'||(s%$7), 'app'
FROM generate_series(0,$8-1) i, LATERAL (SELECT i%$6 AS s) x`, l.acmeTeam, l.globTeam, l.acme, l.globex, start, sessions, users, n)
		l.exec(`INSERT INTO gateway_session_org_summaries(team_id,session_id,organization_id,first_at,last_at,traces,requests,cost_state,cost_usd,tokens,end_user,first_trace_id,agents)
SELECT team_id,session_id,organization_id,min(first_at),max(last_at),count(*),sum(requests),'known',sum(cost_usd),sum(input_tokens+output_tokens),min(end_user),min(trace_id),'{}' FROM gateway_trace_summaries WHERE session_id LIKE 'sess-%' GROUP BY team_id,session_id,organization_id`)
		// The end user rollup, as the migration fills it from the summaries.
		l.exec(`INSERT INTO gateway_end_user_hours(end_user,team_id,organization_id,hour,traces,requests,errors,n_known,n_partial,n_unknown,n_none,priced,cost_usd,tokened,tokens,first_at,last_at)
SELECT end_user,team_id,coalesce(organization_id,''),(date_trunc('hour',first_at AT TIME ZONE 'UTC') AT TIME ZONE 'UTC'),count(*),sum(requests),count(*) FILTER (WHERE errors>0),
 count(*) FILTER (WHERE cost_state='known'),count(*) FILTER (WHERE cost_state='partial'),count(*) FILTER (WHERE cost_state='unknown'),count(*) FILTER (WHERE cost_state='none'),
 count(cost_usd),coalesce(sum(cost_usd),0),count(*),sum(input_tokens+output_tokens),min(first_at),max(last_at)
FROM gateway_trace_summaries WHERE end_user IS NOT NULL GROUP BY 1,2,3,4`)
		l.exec(`VACUUM (ANALYZE) gateway_end_user_hours`)
		l.exec(`VACUUM (ANALYZE) gateway_trace_summaries`)
		l.exec(`VACUUM (ANALYZE) gateway_session_org_summaries`)
	} else {
		ch := l.s.analyticsStore.Spans()
		if err := ch.EnsureEngineSchema(ctx, 40); err != nil {
			t.Fatal(err)
		}
		// The same rows as the database's, one summary row per trace (as one
		// batch of the writer leaves it).
		if err := cc.Exec(ctx, `INSERT INTO gateway_trace_summaries_v1 (team_id,organization_id,trace_id,first_at,last_at,root_span_id,root_request_id,root_name,root_origin,spans,requests,llm_calls,tool_calls,errors,fell_back,cache_hits,guardrail_flags,dropped_spans,cost_state,cost_usd,input_tokens,output_tokens,models,session_id,end_user,origin,parent_session_id,agent,written_at)
SELECT if(s%2=0, ?, ?), if(s%2=0, ?, ?), hex(MD5(toString(number))),
 fromUnixTimestamp64Micro(? + toInt64((s/?) * 2592000000000) + intDiv(number, ?) * 30000000, 'UTC'),
 fromUnixTimestamp64Micro(? + toInt64((s/?) * 2592000000000) + intDiv(number, ?) * 30000000 + 1500000, 'UTC'),
 substring(hex(MD5(concat('s', toString(number)))), 1, 16), concat('probe-', toString(number)), 'POST /v1/chat/completions', 'app', 4, 1, 1, 0, if(number%37=0, 1, 0), false, 0, 0, 0,
 'known', toString(toDecimal64(0.00001 + (number%97)*0.000001, 6)), toInt64(100+number%900), toInt64(20+number%400), ['chat-default'], concat('sess-', toString(s)), concat('user-', toString(s%?)), 'app', '', '', now64(6)
FROM (SELECT number, number % ? AS s FROM numbers(?))`, l.acmeTeam, l.globTeam, l.acme, l.globex, start.UnixMicro(), sessions, sessions, start.UnixMicro(), sessions, sessions, users, sessions, n); err != nil {
			t.Fatal(err)
		}
	}
	loadSeconds := time.Since(began).Seconds()
	day, week, month := now.Add(-24*time.Hour), now.Add(-7*24*time.Hour), start.Add(-time.Hour)
	q := func(scope string, from time.Time, teams []string, terms ...store.TraceTerm) store.TraceQuery {
		return store.TraceQuery{Scope: scope, Teams: teams, From: from, To: now.Add(time.Minute), Terms: terms, Limit: 51}
	}
	team := []string{l.acmeTeam}
	eu := store.TraceTerm{Field: "end_user", Op: store.TermEq, Value: "user-42"}
	long := store.TraceTerm{Field: "session.traces", Op: store.TermGTE, Value: "10", Number: 10}
	costly := store.TraceTerm{Field: "cost", Op: store.TermGT, Value: "0.0006", Number: 0.0006}
	many := store.TraceTerm{Field: "user.sessions", Op: store.TermGTE, Value: "10", Number: 10}
	sessionsOf := func(tq store.TraceQuery) func() (int, error) {
		return func() (int, error) { rows, err := l.s.explorerSessions(ctx, tq); return len(rows), err }
	}
	usersOf := func(tq store.TraceQuery) func() (int, error) {
		return func() (int, error) { rows, err := l.s.explorerEndUsers(ctx, tq); return len(rows), err }
	}
	cases := []struct {
		name string
		run  func() (int, error)
	}{
		{"sessions: first page, 24 h", sessionsOf(q(store.TraceScopeSessions, day, nil))},
		{"sessions: first page, 7 d", sessionsOf(q(store.TraceScopeSessions, week, nil))},
		{"sessions: first page, 30 d", sessionsOf(q(store.TraceScopeSessions, month, nil))},
		{"sessions: first page, 30 d, one team", sessionsOf(q(store.TraceScopeSessions, month, team))},
		{"sessions: end_user:<one>, 30 d", sessionsOf(q(store.TraceScopeSessions, month, nil, eu))},
		{"sessions: session.traces>=10, 7 d", sessionsOf(q(store.TraceScopeSessions, week, nil, long))},
		{"sessions: cost>0.0006, 7 d", sessionsOf(q(store.TraceScopeSessions, week, nil, costly))},
		{"sessions: totals, 7 d", func() (int, error) {
			t, err := l.s.explorerSessionTotals(ctx, q(store.TraceScopeSessions, week, nil))
			return int(t.Rows), err
		}},
		{"sessions: one session by ID", func() (int, error) {
			rows, err := l.s.sessionsByID(ctx, nil, "sess-42", false)
			return len(rows), err
		}},
		{"end users: first page, 24 h", usersOf(q(store.TraceScopeUsers, day, nil))},
		{"end users: first page, 7 d", usersOf(q(store.TraceScopeUsers, week, nil))},
		{"end users: first page, 30 d", usersOf(q(store.TraceScopeUsers, month, nil))},
		{"end users: first page, 30 d, one team", usersOf(q(store.TraceScopeUsers, month, team))},
		{"end users: user.sessions>=10, 30 d", usersOf(q(store.TraceScopeUsers, month, nil, many))},
		{"end users: one end user, 30 d", usersOf(q(store.TraceScopeUsers, month, nil, eu))},
		{"end users: totals, 7 d", func() (int, error) {
			t, err := l.s.explorerEndUserTotals(ctx, q(store.TraceScopeUsers, week, nil))
			return int(t.Rows), err
		}},
	}
	figures := []probeFigure{}
	for _, c := range cases {
		times := []float64{}
		rows := 0
		for i := 0; i < 21; i++ {
			at := time.Now()
			got, err := c.run()
			if err != nil {
				t.Fatal(c.name, err)
			}
			if i > 0 {
				times = append(times, float64(time.Since(at).Microseconds())/1000)
			}
			rows = got
		}
		sort.Float64s(times)
		f := probeFigure{Name: c.name, Rows: rows, P50MS: times[len(times)/2], P95MS: times[len(times)*95/100], MaxMS: times[len(times)-1]}
		figures = append(figures, f)
		t.Logf("%-42s rows %7d  p50 %8.2f ms  p95 %8.2f ms  max %8.2f ms", f.Name, f.Rows, f.P50MS, f.P95MS, f.MaxMS)
	}
	report := map[string]any{"engine": engine, "traces": n, "sessions": sessions, "end_users": users, "teams": 2, "organizations": 2, "days": 30, "load_seconds": loadSeconds, "runs_per_case": 20, "figures": figures}
	if out := os.Getenv("GATEWAY_SESSION_PROBE_OUT"); out != "" {
		b, _ := json.MarshalIndent(report, "", " ")
		if err := os.WriteFile(out, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}
