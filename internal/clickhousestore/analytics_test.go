package clickhousestore

import (
	"fmt"
	"math"
	"math/rand/v2"
	"reflect"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/store"
)

// seedUsage writes a deterministic mix of events: three teams in two
// organizations, several models, providers, keys and operations, errors,
// unknown token counts, end users and tags, over 40 days.
func seedUsage(t *testing.T, f *fixture, end time.Time) {
	t.Helper()
	f.exec(t, `INSERT INTO gateway_organizations(id,name,source) VALUES('org_a','A','console'),('org_b','B','console')`)
	f.exec(t, `INSERT INTO gateway_teams(id,name,source,organization_id) VALUES('alpha','Alpha','console','org_a'),('beta','Beta','console','org_a'),('gamma','Gamma','console','org_b')`)
	rng := rand.New(rand.NewPCG(19, 3))
	teams := []string{"alpha", "beta", "gamma"}
	statuses := []int{200, 200, 200, 201, 429, 500, 502}
	for i := 0; i < 1500; i++ {
		team := teams[rng.IntN(3)]
		e := store.UsageEvent{
			At:        end.Add(-time.Duration(rng.Int64N(int64(40 * 24 * time.Hour)))).Truncate(time.Microsecond),
			RequestID: fmt.Sprintf("r-%d", i), TraceID: fmt.Sprintf("%032x", i+1),
			Principal: fmt.Sprintf("p-%s-%d", team, rng.IntN(4)), KeyID: fmt.Sprintf("k-%d", rng.IntN(30)), Team: team,
			Operation: []string{"chat", "embeddings", "responses"}[rng.IntN(3)], Model: fmt.Sprintf("model-%d", rng.IntN(25)), Provider: []string{"pa", "pb", "pc"}[rng.IntN(3)],
			Status: statuses[rng.IntN(len(statuses))], DurationMS: int64(rng.IntN(5000)),
		}
		if rng.IntN(5) > 0 {
			in, out := int64(rng.IntN(900)), int64(rng.IntN(300))
			e.InputTokens, e.OutputTokens = &in, &out
		}
		if rng.IntN(3) == 0 {
			e.EndUser = fmt.Sprintf("user-%d", rng.IntN(30))
		}
		if rng.IntN(4) == 0 {
			e.SessionID = fmt.Sprintf("sess-%d", rng.IntN(10))
		}
		if rng.IntN(3) == 0 {
			n := 1 + rng.IntN(3)
			e.Attempts = &n
		}
		if rng.IntN(5) == 0 {
			e.OwnerKind, e.OwnerID = "user", fmt.Sprintf("usr_%032x", rng.IntN(3))
		}
		// The prompt revision, from the index so the random
		// sequence of the seed is kept.
		if i%7 == 0 {
			e.PromptID, e.PromptRevision, e.PromptSource = fmt.Sprintf("p-%d", i%3), 1+i%2, []string{"rendered", "declared", "system"}[i%3]
			if i%5 == 0 {
				e.PromptRevision = 0
			}
		}
		if e.Status >= 400 {
			e.ErrorCode = []string{"rate_limited", "upstream_error"}[rng.IntN(2)]
		} else if i%11 == 0 {
			// An answer cut after it started: a success status and
			// a cut code, which both engines must count as an error. Taken
			// from the index, so the random sequence of the seed is kept.
			e.ErrorCode = store.CutAnswerCodes[i/11%len(store.CutAnswerCodes)]
		}
		if rng.IntN(10) == 0 {
			e.TimeoutKind, e.RequestedModel, e.ServiceTier = "first_byte", "alias-1", "flex"
		}
		e.Tags = map[string]string{"env": []string{"prod", "dev"}[rng.IntN(2)]}
		if rng.IntN(2) == 0 {
			e.Tags["app"] = fmt.Sprintf("app-%d", rng.IntN(3))
		}
		// Some rows carry an origin; the rest have none (app).
		switch {
		case i%7 == 0:
			e.Origin = "evaluation"
		case i%11 == 0:
			e.Origin = "experiment"
		case i%13 == 0:
			e.Origin = "app"
		}
		// Helper calls with their sub-kind and parent, and
		// fallback attempts with a parent; neither is a counted request.
		switch {
		case i%17 == 0:
			e.Origin, e.HelperKind, e.ParentRequestID = "helper", store.HelperKinds[i%len(store.HelperKinds)], fmt.Sprintf("parent-%d", i)
		case i%19 == 0:
			e.Origin, e.ParentRequestID = "app", fmt.Sprintf("attempt-of-%d", i)
		case i%23 == 0:
			e.Origin, e.BatchID = "app", "batch-1"
		}
		if err := f.pg.Record(f.ctx, e); err != nil {
			t.Fatal(err)
		}
	}
}

func near(a, b float64) bool {
	return a == b || math.Abs(a-b) <= 1e-9*math.Max(math.Abs(a), math.Abs(b))
}

// sameReport compares two reports: exact counts, sums, names, order and
// times; averages and p95 within a relative 1e-9.
func sameReport(t *testing.T, label string, pg, ch store.Report) {
	t.Helper()
	floats := func(a, b *float64) {
		if near(*a, *b) {
			*b = *a
		}
	}
	fixSummary := func(a, b *store.Summary) {
		floats(&a.AverageLatencyMS, &b.AverageLatencyMS)
		floats(&a.P95LatencyMS, &b.P95LatencyMS)
	}
	fixRows := func(a, b []store.Breakdown) {
		for i := range min(len(a), len(b)) {
			floats(&a[i].AverageLatencyMS, &b[i].AverageLatencyMS)
			floats(&a[i].P95LatencyMS, &b[i].P95LatencyMS)
		}
	}
	fixSummary(&pg.Summary, &ch.Summary)
	if pg.PreviousSummary != nil && ch.PreviousSummary != nil {
		fixSummary(pg.PreviousSummary, ch.PreviousSummary)
	}
	for i := range min(len(pg.Timeline), len(ch.Timeline)) {
		floats(&pg.Timeline[i].AverageLatencyMS, &ch.Timeline[i].AverageLatencyMS)
		floats(&pg.Timeline[i].P95LatencyMS, &ch.Timeline[i].P95LatencyMS)
		if pg.Timeline[i].Time.Equal(ch.Timeline[i].Time) {
			ch.Timeline[i].Time = pg.Timeline[i].Time
		}
	}
	for _, pair := range [][2][]store.Breakdown{{pg.ByModel, ch.ByModel}, {pg.ByProvider, ch.ByProvider}, {pg.ByPrincipal, ch.ByPrincipal}, {pg.ByTeam, ch.ByTeam}, {pg.ByKey, ch.ByKey}, {pg.ByOperation, ch.ByOperation}, {pg.ByOrigin, ch.ByOrigin}, {pg.ByHelperKind, ch.ByHelperKind}, {pg.ByEndUser, ch.ByEndUser}, {pg.ByTag, ch.ByTag}, {pg.ByStatus, ch.ByStatus}} {
		fixRows(pair[0], pair[1])
	}
	for i := range min(len(pg.Recent), len(ch.Recent)) {
		if pg.Recent[i].At.Equal(ch.Recent[i].At) {
			ch.Recent[i].At = pg.Recent[i].At
		}
		if len(pg.Recent[i].Tags) == 0 && len(ch.Recent[i].Tags) == 0 {
			ch.Recent[i].Tags = pg.Recent[i].Tags
		}
	}
	if !reflect.DeepEqual(pg, ch) {
		t.Fatalf("%s: reports differ\npg=%+v\nch=%+v", label, pg, ch)
	}
}

// TestAnalyticsEquivalentToPostgres: for the same filters the ClickHouse
// copy returns the same report as PostgreSQL, and team and organization
// filters keep other teams out of every aggregate in both stores.
func TestAnalyticsEquivalentToPostgres(t *testing.T) {
	f := newFixture(t)
	end := time.Now().UTC().Truncate(time.Second)
	seedUsage(t, f, end)
	f.pass(t, f.ch, store.AnalyticsCopyOptions{BatchSize: 1000})
	ch := Analytics{Store: f.ch, Scope: f.pg.ResolveTeamFilter}
	cases := map[string]store.Filter{
		"7 days":            {From: end.Add(-7 * 24 * time.Hour), To: end},
		"30 days by day":    {From: end.Add(-30 * 24 * time.Hour), To: end, EndUserBreakdown: true, TagDimension: "app"},
		"one team":          {From: end.Add(-30 * 24 * time.Hour), To: end, Team: "beta"},
		"organization":      {From: end.Add(-30 * 24 * time.Hour), To: end, Team: store.OrganizationTeamFilter("org_a")},
		"empty org":         {From: end.Add(-30 * 24 * time.Hour), To: end, Team: store.OrganizationTeamFilter("org_none")},
		"team model":        {From: end.Add(-30 * 24 * time.Hour), To: end, Team: "alpha", Model: "model-3"},
		"tag":               {From: end.Add(-30 * 24 * time.Hour), To: end, Tags: map[string]string{"env": "prod", "app": "app-1"}},
		"end user":          {From: end.Add(-30 * 24 * time.Hour), To: end, EndUser: "user-4"},
		"provider op key":   {From: end.Add(-30 * 24 * time.Hour), To: end, Provider: "pb", Operation: "chat", KeyID: "k-7"},
		"principal":         {From: end.Add(-30 * 24 * time.Hour), To: end, Principal: "p-gamma-1"},
		"nothing in window": {From: end.Add(-60 * 24 * time.Hour), To: end.Add(-50 * 24 * time.Hour)},
		"origin evaluation": {From: end.Add(-30 * 24 * time.Hour), To: end, Origin: "evaluation"},
		"origin app":        {From: end.Add(-30 * 24 * time.Hour), To: end, Team: "alpha", Origin: "app"},
		"origin helper":     {From: end.Add(-30 * 24 * time.Hour), To: end, Origin: "helper"},
		"helper guardrail":  {From: end.Add(-30 * 24 * time.Hour), To: end, Origin: "helper", HelperKind: "guardrail"},
	}
	for name, filter := range cases {
		pg, err := f.pg.Analytics(f.ctx, filter)
		if err != nil {
			t.Fatal(name, err)
		}
		got, err := ch.Analytics(f.ctx, filter)
		if err != nil {
			t.Fatal(name, err)
		}
		if err = f.pg.AttachStatusBreakdown(f.ctx, filter, &pg); err != nil {
			t.Fatal(err)
		}
		if err = ch.AttachStatusBreakdown(f.ctx, filter, &got); err != nil {
			t.Fatal(err)
		}
		if err = f.pg.AttachOriginBreakdown(f.ctx, filter, &pg); err != nil {
			t.Fatal(err)
		}
		if err = ch.AttachOriginBreakdown(f.ctx, filter, &got); err != nil {
			t.Fatal(err)
		}
		sameReport(t, name, pg, got)
		if name == "30 days by day" {
			calls := int64(0)
			for _, o := range pg.ByOrigin {
				calls += o.Requests
			}
			// by_origin counts calls; the summary counts each client
			// request once, without helper calls and fallback attempts.
			if len(pg.ByOrigin) != 4 || pg.ByOrigin[0].Name != "app" || calls <= pg.Summary.Requests {
				t.Fatalf("by_origin: %+v, %d calls for %d requests", pg.ByOrigin, calls, pg.Summary.Requests)
			}
		}
		if name == "origin evaluation" && (pg.Summary.Requests == 0 || len(pg.ByOrigin) != 1 || pg.ByOrigin[0].Name != "evaluation") {
			t.Fatalf("origin filter: %+v %+v", pg.Summary, pg.ByOrigin)
		}
		// Helper calls are never requests; they are calls of their origin.
		if name == "origin helper" && (pg.Summary.Requests != 0 || pg.Summary.InputTokens == 0 || len(pg.ByOrigin) != 1 || pg.ByOrigin[0].Requests == 0 || len(pg.ByHelperKind) != len(store.HelperKinds)) {
			t.Fatalf("helper calls: %+v %+v %+v", pg.Summary, pg.ByOrigin, pg.ByHelperKind)
		}
		if name == "helper guardrail" && (len(pg.ByHelperKind) != 1 || pg.ByHelperKind[0].Name != "guardrail") {
			t.Fatalf("helper kind filter: %+v", pg.ByHelperKind)
		}
		if name == "7 days" && (pg.Summary.Requests == 0 || len(pg.ByModel) != 20 || len(pg.TruncatedDimensions) == 0) {
			t.Fatalf("fixture too small to exercise truncation: %+v", pg.Summary)
		}
	}
	// Isolation: a team filter never counts another team's events.
	beta, _ := ch.Analytics(f.ctx, cases["one team"])
	for _, row := range beta.ByTeam {
		if row.Name != "beta" {
			t.Fatal("team filter leaked", row.Name)
		}
	}
	for _, e := range beta.Recent {
		if e.Team != "beta" {
			t.Fatal("recent leaked", e.Team)
		}
	}
	org, _ := ch.Analytics(f.ctx, cases["organization"])
	for _, row := range org.ByTeam {
		if row.Name == "gamma" {
			t.Fatal("organization filter leaked gamma")
		}
	}
}
