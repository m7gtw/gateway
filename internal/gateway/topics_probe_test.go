package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand"
	"net/url"
	"os"
	"sort"
	"strconv"
	"testing"
	"time"

	"github.com/m7gtw/gateway/ee/topics"
	"github.com/m7gtw/gateway/internal/clickhousestore"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/querylang"
	"github.com/m7gtw/gateway/internal/store"
)

// What Topics costs at a realistic volume, on both span engines.
// The same generated traces as TestTraceExplorerLoadProbe, all of one team;
// the newest fit_max_summaries of them carry a summary with a 1,024
// dimension embedding drawn around planted centres, and every trace is
// assigned to a topic. Measured: the steps of a fit (read the cohort,
// cluster, project, publish), the serving rule for one unit, the figures of
// the topics table, the explorer's topic term and a topic's deployments.
// Not part of any gate: it runs only with GATEWAY_TOPICS_PROBE=<traces> and
// writes its figures to GATEWAY_TOPICS_PROBE_OUT as JSON.
func TestTopicsLoadProbe(t *testing.T) {
	n, _ := strconv.Atoi(os.Getenv("GATEWAY_TOPICS_PROBE"))
	if n <= 0 {
		t.Skip("set GATEWAY_TOPICS_PROBE=<traces> to measure Topics")
	}
	const dims, planted, cohortMax = 1024, 40, 20000
	l := newTenantLab(t, "http://127.0.0.1:1")
	ctx := context.Background()
	editLiveConfig(l.s, func(c *config.Config) { c.Features[topicsFlag], c.Features[corekit.TraceQueryFlag] = true, true })
	now := time.Now().UTC()
	window := 72 * time.Hour
	start := now.Add(-window)
	rng := rand.New(rand.NewSource(186020))
	traces := probeSpans(rng, n, start, window, []string{l.acmeTeam})
	for _, rows := range traces {
		for i := range rows {
			rows[i].OrganizationID = l.acme
		}
	}
	engine := "database"
	var ch clickhousestore.SpanSink
	if address := os.Getenv("GATEWAY_EXPLORER_PROBE_CH_ADDRESS"); address != "" {
		engine = "analytics_store"
		t.Setenv("PROBE_CH_USER", os.Getenv("GATEWAY_EXPLORER_PROBE_CH_USER"))
		t.Setenv("PROBE_CH_PASSWORD", os.Getenv("GATEWAY_EXPLORER_PROBE_CH_PASSWORD"))
		conf := config.AnalyticsStoreConfig{Engine: config.AnalyticsStoreEngineClickHouse, Addresses: []string{address}, Database: os.Getenv("GATEWAY_EXPLORER_PROBE_CH_DATABASE"), UsernameEnv: "PROBE_CH_USER", PasswordEnv: "PROBE_CH_PASSWORD", TLS: config.AnalyticsStoreTLS{Mode: "disable"}, Copy: config.AnalyticsStoreCopy{Interval: "200ms", MaxLag: "10s"}}
		withClickHouse(t, l.s, conf)
		l.s.base.Spans.Engine = config.SpanEngineAnalyticsStore
		ch = l.s.analyticsStore.Spans()
		if err := ch.EnsureEngineSchema(ctx, 14); err != nil {
			t.Fatal("the shipped grants must cover the engine schema:", err)
		}
	} else {
		days := []time.Time{}
		for d := start.Truncate(24 * time.Hour); !d.After(now); d = d.AddDate(0, 0, 1) {
			days = append(days, d)
		}
		if err := l.db.EnsureSpanPartitions(ctx, days, 2); err != nil {
			t.Fatal(err)
		}
	}
	wrote := time.Now()
	spans := 0
	for i := 0; i < len(traces); i += 1000 {
		batch := []store.SpanRow{}
		for _, rows := range traces[i:min(i+1000, len(traces))] {
			batch = append(batch, rows...)
		}
		spans += len(batch)
		if engine == "database" {
			if _, err := l.db.WriteSpans(ctx, batch, 2000, 2); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if err := ch.WriteBatch(ctx, batch, store.SummarizeTraceDeltas(batch), time.Now().UTC()); err != nil {
			t.Fatal(err)
		}
	}
	writeSeconds := time.Since(wrote).Seconds()

	// One live map of the team; every trace is a unit of it.
	m, err := l.db.CreateTopicMap(ctx, store.TopicMap{Scope: store.TopicScopeTeam, TeamID: l.acmeTeam, Name: "Probe", Kind: store.TopicMapLive, Unit: store.TopicUnitTrace, SampleRate: 1, Facets: []string{"intent"}}, 5, "probe")
	if err != nil {
		t.Fatal(err)
	}
	units := make([]store.TopicUnit, 0, n)
	for _, rows := range traces {
		root := rows[0]
		units = append(units, store.TopicUnit{MapID: m.ID, TeamID: l.acmeTeam, UnitID: root.TraceID, OrganizationID: l.acme, Start: root.StartedAt, End: root.StartedAt.Add(time.Duration(root.DurationUS) * time.Microsecond)})
	}
	for i := 0; i < len(units); i += 2000 {
		if _, err := l.db.AddTopicUnits(ctx, units[i:min(i+2000, len(units))]); err != nil {
			t.Fatal(err)
		}
	}
	l.exec(`UPDATE gateway_topic_units SET state='done' WHERE map_id=$1`, m.ID)
	// Summaries of the newest cohort: planted centres, one unit in fifty
	// scattered.
	centres := make([][]float32, planted)
	for c := range centres {
		v := make([]float32, dims)
		for j := range v {
			v[j] = float32(rng.NormFloat64())
		}
		topics.Normalize(v)
		centres[c] = v
	}
	cohort := units
	if len(cohort) > cohortMax {
		cohort = cohort[len(cohort)-cohortMax:]
	}
	group := func(i int) int { return (i * 7919) % planted }
	expires := now.AddDate(0, 0, 30)
	for i := 0; i < len(cohort); i += 500 {
		rows := []store.TopicSummary{}
		for j, u := range cohort[i:min(i+500, len(cohort))] {
			at := i + j
			v := make([]float32, dims)
			scattered := at%50 == 0
			for k := range v {
				v[k] = float32(rng.NormFloat64())
				if !scattered {
					v[k] = centres[group(at)][k] + v[k]*0.012
				}
			}
			topics.Normalize(v)
			rows = append(rows, store.TopicSummary{TeamID: u.TeamID, UnitType: store.TopicUnitTrace, UnitID: u.UnitID, Facet: "intent", FacetVersion: 1, OrganizationID: u.OrganizationID, State: topics.StateApplicable, Embedding: v, EmbeddingModel: "probe", UnitStart: u.Start, ExpiresAt: expires})
		}
		if err := l.db.UpsertTopicSummaries(ctx, rows); err != nil {
			t.Fatal(err)
		}
	}
	if engine == "database" {
		l.exec(`VACUUM (ANALYZE) gateway_trace_summaries`)
		l.exec(`VACUUM (ANALYZE) gateway_spans`)
	}
	l.exec(`VACUUM (ANALYZE) gateway_topic_summaries`)
	l.exec(`VACUUM (ANALYZE) gateway_topic_units`)

	figures := []probeFigure{}
	measure := func(name string, runs int, run func() (int, error)) {
		times := []float64{}
		rows := 0
		for i := 0; i <= runs; i++ {
			began := time.Now()
			got, err := run()
			if err != nil {
				t.Fatal(name, err)
			}
			if i > 0 || runs == 1 { // the first run warms the caches
				times = append(times, float64(time.Since(began).Microseconds())/1000)
			}
			rows = got
			if runs == 1 {
				break
			}
		}
		sort.Float64s(times)
		f := probeFigure{Name: name, Rows: rows, P50MS: times[len(times)/2], P95MS: times[len(times)*95/100], MaxMS: times[len(times)-1]}
		figures = append(figures, f)
		t.Logf("%-70s rows %7d  p50 %9.2f ms  p95 %9.2f ms", f.Name, f.Rows, f.P50MS, f.P95MS)
	}

	// --- the fit, step by step ---
	facet := store.FacetVersion{Key: "intent", Version: 1}
	var rows []store.TopicCohortRow
	measure(fmt.Sprintf("fit: read the cohort (%d summaries of %d dimensions)", len(cohort), dims), 3, func() (int, error) {
		var err error
		rows, err = l.db.TopicCohort(ctx, m, facet, start.Add(-time.Hour), now.Add(time.Hour), "probe", dims, cohortMax)
		return len(rows), err
	})
	vectors := make([][]float32, len(rows))
	for i, r := range rows {
		vectors[i] = r.Embedding
	}
	var fit topics.FitResult
	measure("fit: cluster the cohort (in the gateway, one core)", 3, func() (int, error) {
		fit = topics.Fit(vectors, topics.FitOptions{MinMembers: 15, MaxTopics: 50, Seed: topics.DefaultSeed})
		return len(fit.Clusters), nil
	})
	var xy [][2]float32
	measure("fit: project the cohort to two dimensions", 3, func() (int, error) {
		xy = topics.Project2D(vectors, topics.DefaultSeed)
		return len(xy), nil
	})
	if len(fit.Clusters) != planted {
		t.Fatalf("%d topics for %d planted centres", len(fit.Clusters), planted)
	}
	publish := store.TopicFit{Map: m, Facet: "intent", FacetVersion: 1, RunID: "tr_0000000000000000"}
	ids := make([]string, len(fit.Clusters))
	for c, cl := range fit.Clusters {
		ids[c], _ = store.NewTopicIDValue()
		publish.Topics = append(publish.Topics, store.Topic{ID: ids[c], Kind: store.TopicKindCluster, Name: "Topic " + strconv.Itoa(c+1), Named: true, Centroid: cl.Centroid, Radius: cl.Radius, MemberCount: len(cl.Members)})
	}
	for i, r := range rows {
		a := store.TopicAssignment{TeamID: r.TeamID, UnitID: r.UnitID, OrganizationID: r.OrganizationID, UnitStart: r.UnitStart, X: &xy[i][0], Y: &xy[i][1]}
		if c := fit.Assignment[i]; c >= 0 {
			a.TopicID = ids[c]
		}
		publish.Assignments = append(publish.Assignments, a)
	}
	measure(fmt.Sprintf("fit: publish %d topics and %d assignments (one transaction)", len(publish.Topics), len(publish.Assignments)), 1, func() (int, error) {
		return len(publish.Assignments), l.db.PublishTopicFit(ctx, publish)
	})
	clusters := make([]topics.Cluster, len(fit.Clusters))
	copy(clusters, fit.Clusters)
	measure("serving rule: place one unit among the topics", 20, func() (int, error) {
		index, _, _ := topics.Nearest(vectors[len(vectors)/2], clusters)
		if index < 0 {
			return 0, nil
		}
		return 1, nil
	})
	// The older traces were assigned as they arrived: placed here in bulk,
	// one in fifty an outlier.
	l.exec(`INSERT INTO gateway_topic_assignments(map_id,facet,team_id,unit_id,unit_type,organization_id,topic_id,origin,unit_start)
SELECT u.map_id,'intent',u.team_id,u.unit_id,'trace',u.organization_id,CASE WHEN n%50=0 THEN '' ELSE ($2::text[])[1+n%$3] END,'online',u.unit_start
FROM (SELECT *,row_number() OVER (ORDER BY unit_start) AS n FROM gateway_topic_units WHERE map_id=$1) u ON CONFLICT DO NOTHING`, m.ID, ids, len(ids))
	l.exec(`UPDATE gateway_topics t SET member_count=(SELECT count(*) FROM gateway_topic_assignments a WHERE a.topic_id=t.id) WHERE t.map_id=$1`, m.ID)
	l.exec(`VACUUM (ANALYZE) gateway_topic_assignments`)
	mirrorSeconds := 0.0
	if engine == "analytics_store" {
		began := time.Now()
		// Worker passes asked for now copy the assignments; the map is
		// paused first, so a pass works no map and the time is the copy's.
		l.exec(`UPDATE gateway_topic_maps SET status='paused' WHERE id=$1`, m.ID)
		for pass := 0; pass < 200; pass++ {
			if got := l.asAdmin("POST", "/api/v1/admin/topics/run", ""); got.Code != 200 {
				t.Fatal("topics run", got.Code, got.Body.String())
			}
			if l.count(`SELECT count(*) FROM gateway_topic_assignments WHERE NOT mirrored`) == 0 {
				break
			}
		}
		mirrorSeconds = time.Since(began).Seconds()
	}

	// --- reads ---
	largest := ""
	var largestCount int
	if err := l.sql.QueryRow(ctx, `SELECT id,member_count FROM gateway_topics WHERE map_id=$1 ORDER BY member_count DESC,id LIMIT 1`, m.ID).Scan(&largest, &largestCount); err != nil {
		t.Fatal(err)
	}
	day := now.Add(-24 * time.Hour)
	reader := queryReader{teams: []string{l.acmeTeam}}
	// The figures of the topics table, as the console asks for them.
	figuresOf := func(from, to time.Time) (int, error) {
		got := adminGet(l.s, "/api/v1/admin/topics/maps/"+m.ID+"/topics?facet=intent&from="+url.QueryEscape(from.Format(time.RFC3339))+"&to="+url.QueryEscape(to.Format(time.RFC3339)), l.admin)
		var out struct {
			Topics []json.RawMessage `json:"topics"`
		}
		if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &out) != nil {
			return 0, fmt.Errorf("topics of the map: %d %s", got.Code, got.Body.String())
		}
		return len(out.Topics), nil
	}
	query := func(text string, limit int) store.TraceQuery {
		expr, err := querylang.Parse(text, querylang.Options{Scope: store.TraceScopeTraces, Vis: querylang.Everything})
		if err != nil {
			t.Fatal(text, err)
		}
		// The explorer reads cover the whole window, so both engines are
		// asked for exactly the same traces.
		resolved, _, err := l.s.resolveQuery(ctx, store.TraceScopeTraces, expr, reader, start.Add(-time.Hour), now)
		if err != nil {
			t.Fatal(text, err)
		}
		return store.TraceQuery{Scope: store.TraceScopeTraces, Teams: []string{l.acmeTeam}, From: start.Add(-time.Hour), To: now.Add(time.Minute), Expr: resolved, Limit: limit}
	}
	page := func(text string) func() (int, error) {
		q := query(text, 50)
		return func() (int, error) { r, err := evalsHost(l.s).ExplorerTraces(ctx, q); return len(r), err }
	}
	count := func(text string) func() (int, error) {
		q := query(text, 0)
		return func() (int, error) { f, err := l.s.explorerFacets(ctx, q, ""); return int(f.Total), err }
	}
	measure(fmt.Sprintf("topics table: the figures of %d topics, last 24 hours", len(ids)), 20, func() (int, error) {
		return figuresOf(day, now.Add(time.Minute))
	})
	measure("topics table: the same figures, last 72 hours", 20, func() (int, error) {
		return figuresOf(start, now.Add(time.Minute))
	})
	measure("explorer page: topic.id of the largest topic", 20, page("topic.id:"+largest))
	measure("explorer count: topic.id of the largest topic", 20, count("topic.id:"+largest))
	measure("explorer page: topic.intent:outlier", 20, page("topic.intent:outlier"))
	measure("explorer count: topic.intent:* status:error", 20, count("topic.intent:* status:error"))
	measure("explorer count: topic.intent:none", 20, count("topic.intent:none"))
	dq := store.TopicMetricsQuery{Map: m, Facet: "intent", From: start.Add(-time.Hour), To: now.Add(time.Minute), Teams: []string{l.acmeTeam}, TopicID: largest}
	measure("topic detail: the model deployments of the largest topic", 20, func() (int, error) {
		if engine == "analytics_store" {
			sink, err := topicsHost(l.s).EngineSpansFor(ctx, dq.Teams)
			if err != nil {
				return 0, err
			}
			r, err := sink.TopicDeployments(ctx, dq)
			return len(r), err
		}
		r, err := l.db.TopicDeployments(ctx, dq)
		return len(r), err
	})

	report := map[string]any{"engine": engine, "traces": n, "spans": spans, "window_hours": window.Hours(), "teams": 1, "write_seconds": writeSeconds, "measured_at": now, "runs_per_case": 20,
		"cohort": len(cohort), "dimensions": dims, "topics": len(ids), "assignments": n, "mirror_seconds": mirrorSeconds, "figures": figures}
	if out := os.Getenv("GATEWAY_TOPICS_PROBE_OUT"); out != "" {
		b, _ := json.MarshalIndent(report, "", " ")
		if err := os.WriteFile(out, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("engine %s: %d traces, %d spans written in %.1f s; %d assignments mirrored in %.1f s; largest topic %d units", engine, n, spans, writeSeconds, n, mirrorSeconds, largestCount)
}
