package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

func TestAnalyticsDetailedFiltersAndCoveragePostgres(t *testing.T) {
	db, _ := isolatedPostgresStore(t)
	s, cookie := adminFixture(t)
	s.SetStore(db, 0)
	c := s.config.Load()
	for _, f := range []string{"usage_analytics", "analytics_export", "analytics_comparison", "analytics_status_breakdown", "usage_valuation", "console_users", "team_scoped_console"} {
		c.Features[f] = true
	}
	ctx := context.Background()
	if err := db.EnsureDeclaredTeams(ctx, c.Keys); err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC().Truncate(time.Hour).Add(-2*time.Hour + 15*time.Minute)
	ten, twenty, thirty := int64(10), int64(20), int64(30)
	base := store.UsageEvent{At: at, RequestID: "synthetic-analytics", Principal: "analytics-user", Team: "platform", Model: "alias", Provider: "provider-a", KeyID: "key-a", Operation: "embeddings", Status: 200, DurationMS: 10, InputTokens: &ten, OutputTokens: &twenty}
	first := base
	second := base
	second.Status = 500
	second.DurationMS = 110
	second.InputTokens = nil
	second.OutputTokens = &thirty
	third := base
	third.Status = 103
	third.DurationMS = 30
	third.InputTokens = nil
	third.OutputTokens = nil
	for _, e := range []store.UsageEvent{first, second, third} {
		if err := db.RecordValuedUsage(ctx, corekit.RandomHex(16), e, store.EvaluateUsage(e, valuationRate(), "")); err != nil {
			t.Fatal(err)
		}
	}
	// Each excluded event differs in one dimension. A missing predicate changes
	// every aggregate and the current/previous comparison, not just recent rows.
	for _, field := range []string{"provider", "key_id", "operation", "team", "principal", "model"} {
		e := base
		switch field {
		case "provider":
			e.Provider = "provider-b"
		case "key_id":
			e.KeyID = "key-b"
		case "operation":
			e.Operation = "moderations"
		case "team":
			e.Team = "foreign"
		case "principal":
			e.Principal = "another-user"
		case "model":
			e.Model = "another-model"
		}
		if err := db.RecordValuedUsage(ctx, corekit.RandomHex(16), e, store.EvaluateUsage(e, valuationRate(), "")); err != nil {
			t.Fatal(err)
		}
	}
	prior := base
	prior.At = at.Add(-time.Hour)
	if err := db.Record(ctx, prior); err != nil {
		t.Fatal(err)
	}
	prior.Provider = "provider-b"
	if err := db.Record(ctx, prior); err != nil {
		t.Fatal(err)
	}
	q := url.Values{"from": {at.Add(-15 * time.Minute).Format(time.RFC3339Nano)}, "to": {at.Add(45 * time.Minute).Format(time.RFC3339Nano)}, "team": {"platform"}, "principal": {base.Principal}, "model": {base.Model}, "provider": {base.Provider}, "key_id": {base.KeyID}, "operation": {base.Operation}}
	getReport := func(cookie string) store.Report {
		t.Helper()
		got := adminGet(s, "/api/v1/admin/analytics?"+q.Encode(), cookie)
		if got.Code != 200 {
			t.Fatalf("analytics=%d %s", got.Code, got.Body.String())
		}
		var r store.Report
		if err := json.Unmarshal(got.Body.Bytes(), &r); err != nil {
			t.Fatal(err)
		}
		return r
	}
	r := getReport(cookie)
	if r.Summary.Requests != 3 || r.Summary.Success != 1 || r.Summary.Errors != 1 || r.Summary.InputTokens != 10 || r.Summary.OutputTokens != 50 || r.Summary.TokenReports != 2 || r.Summary.AverageLatencyMS != 50 || math.Abs(r.Summary.P95LatencyMS-102) > 0.001 {
		t.Fatalf("summary=%+v", r.Summary)
	}
	if r.PreviousSummary == nil || r.PreviousSummary.Requests != 1 || len(r.Recent) != 3 || r.BucketSeconds != 3600 || r.DimensionLimit != 20 || len(r.TruncatedDimensions) != 0 {
		t.Fatalf("report metadata/previous=%+v", r)
	}
	if len(r.Timeline) != 1 || !r.Timeline[0].Time.Equal(at.Truncate(time.Hour)) || r.Timeline[0].TokenReports != 2 || r.Timeline[0].Success != 1 || r.Timeline[0].AverageLatencyMS != 50 || math.Abs(r.Timeline[0].P95LatencyMS-102) > 0.001 {
		t.Fatalf("timeline=%+v", r.Timeline)
	}
	for _, group := range [][]store.Breakdown{r.ByModel, r.ByProvider, r.ByPrincipal, r.ByTeam, r.ByKey, r.ByOperation} {
		if len(group) != 1 || group[0].Requests != 3 || group[0].Success != 1 || group[0].Errors != 1 || group[0].TokenReports != 2 || group[0].AverageLatencyMS != 50 || math.Abs(group[0].P95LatencyMS-102) > 0.001 {
			t.Fatalf("group=%+v", group)
		}
	}
	if len(r.ByStatus) != 3 {
		t.Fatalf("status=%+v", r.ByStatus)
	}
	exported := adminGet(s, "/api/v1/admin/analytics/export?"+q.Encode(), cookie)
	rows, err := csv.NewReader(strings.NewReader(exported.Body.String())).ReadAll()
	if exported.Code != 200 || err != nil {
		t.Fatalf("csv=%d %v", exported.Code, err)
	}
	for _, row := range rows[1:] {
		if row[2] == "current" && row[3] != "http_status" && (row[5] != "3" || row[9] != "2" || row[10] != "50" || row[11] != "102" || row[13] != "3") {
			t.Fatalf("csv fields=%v", row)
		}
	}
	value := adminGet(s, "/api/v1/admin/valuation?"+q.Encode(), cookie)
	var v store.ValuationReport
	if err := json.Unmarshal(value.Body.Bytes(), &v); value.Code != 200 || err != nil || v.Coverage.Events != 3 || v.Coverage.Known != 1 || v.Coverage.Estimated != 1 || v.Coverage.Unknown != 1 || len(v.Items) != 3 || len(v.Timeline) != 1 || v.KnownAmountUSD == nil {
		t.Fatalf("valuation=%d %+v %v", value.Code, v, err)
	}
	if *v.KnownAmountUSD != "0.000137500000000000000000" || v.Coverage.EstimatedAmountUSD == nil ||
		*v.Coverage.EstimatedAmountUSD != "0.000075000000000000000000" {
		t.Fatalf("valuation amounts: total=%s coverage=%+v", *v.KnownAmountUSD, v.Coverage)
	}
	for _, group := range [][]store.ValuationBreakdown{v.ByModel, v.ByTeam, v.ByProvider} {
		if len(group) != 1 || !reflect.DeepEqual(group[0].Coverage, v.Coverage) || group[0].KnownAmountUSD == nil || *group[0].KnownAmountUSD != *v.KnownAmountUSD {
			t.Fatalf("valuation group=%+v", group)
		}
	}
	digest := sha256.Sum256([]byte("synthetic-analytics-reader"))
	user, err := db.CreateConsoleUser(ctx, "Detailed reader", "team_viewer", []string{"platform"}, digest[:], "test", "detailed-reader")
	if err != nil {
		t.Fatal(err)
	}
	scoped := adminCookie + "=" + s.signSession(fmt.Sprintf("%d.%s.csrf-details", time.Now().Add(time.Hour).Unix(), user.ID), c)
	q.Del("team")
	if got := getReport(scoped); got.Summary.Requests != 3 {
		t.Fatal("implicit authorized team lost")
	}
	for _, route := range []string{"analytics", "analytics/export", "valuation"} {
		for _, field := range []string{"team", "provider", "key_id", "operation"} {
			isolatedQuery := url.Values{}
			for key, values := range q {
				isolatedQuery[key] = append([]string(nil), values...)
			}
			value := "foreign-only"
			if field == "team" {
				value = "foreign"
			}
			isolatedQuery.Set(field, value)
			got := adminGet(s, "/api/v1/admin/"+route+"?"+isolatedQuery.Encode(), scoped)
			if field == "team" {
				if got.Code != 403 {
					t.Fatalf("scope %s=%d", route, got.Code)
				}
			} else if got.Code != 200 || strings.Contains(got.Body.String(), "provider-b") {
				t.Fatalf("empty/scope %s=%d %s", route, got.Code, got.Body.String())
			}
		}
		for _, suffix := range []string{"&provider=again", "&key_id=" + strings.Repeat("x", 257), "&operation=%0A"} {
			got := adminGet(s, "/api/v1/admin/"+route+"?"+q.Encode()+suffix, cookie)
			if got.Code != 400 {
				t.Fatalf("invalid filter %s %s=%d", route, suffix, got.Code)
			}
		}
	}
	q.Set("provider", "no-match")
	empty := getReport(cookie)
	if empty.Summary.Requests != 0 || len(empty.Timeline) != 0 || len(empty.ByProvider) != 0 || empty.Summary.P95LatencyMS != 0 {
		t.Fatalf("empty=%+v", empty)
	}
	q.Del("provider")
	q.Set("from", at.Add(-8*24*time.Hour).Format(time.RFC3339Nano))
	if daily := getReport(cookie); daily.BucketSeconds != 86400 {
		t.Fatalf("daily bucket=%d", daily.BucketSeconds)
	}
}

func TestAnalyticsValuationAggregatesBeyondPageAndDimensionLimitsPostgres(t *testing.T) {
	db, _ := isolatedPostgresStore(t)
	ctx := context.Background()
	at := time.Now().UTC().Add(-time.Hour)
	for i := 0; i < 63; i++ {
		e := valuationEvent("platform")
		e.At = at
		e.Model = fmt.Sprintf("model-%02d", i%21)
		e.Status = 200 + i%21
		e.Provider = "provider"
		e.KeyID = "key"
		e.Operation = "embeddings"
		if err := db.RecordValuedUsage(ctx, corekit.RandomHex(16), e, store.EvaluateUsage(e, valuationRate(), "")); err != nil {
			t.Fatal(err)
		}
	}
	partial := valuationEvent("platform")
	partial.At = at
	partial.Model = "model-00"
	partial.Provider = "provider"
	partial.KeyID = "key"
	partial.Operation = "embeddings"
	partial.OutputTokens = nil
	if err := db.RecordValuedUsage(ctx, corekit.RandomHex(16), partial, store.EvaluateUsage(partial, valuationRate(), "")); err != nil {
		t.Fatal(err)
	}
	f := store.Filter{From: at.Add(-time.Minute), To: at.Add(time.Minute), Team: "platform", Provider: "provider", KeyID: "key", Operation: "embeddings"}
	r, err := db.Analytics(ctx, f)
	if err != nil {
		t.Fatal(err)
	}
	if r.Summary.Requests != 64 || len(r.Recent) != 50 || len(r.ByModel) != 20 || len(r.TruncatedDimensions) != 1 || r.TruncatedDimensions[0] != "by_model" || r.ByModel[0].Name != "model-00" || r.ByModel[0].Requests != 4 {
		t.Fatalf("limits=%+v", r)
	}
	if err := db.AttachStatusBreakdown(ctx, f, &r); err != nil {
		t.Fatal(err)
	}
	if len(r.ByStatus) != 20 || len(r.TruncatedDimensions) != 2 || r.TruncatedDimensions[1] != "by_status" {
		t.Fatalf("status truncation=%+v", r)
	}
	v, err := db.UsageValuations(ctx, f, 50, 10)
	if err != nil {
		t.Fatal(err)
	}
	if v.Coverage.Events != 64 || v.Coverage.Known != 63 || v.Coverage.Estimated != 1 || v.Coverage.Partial != 0 || len(v.Items) != 10 || !v.HasMore || v.NextOffset != 60 || len(v.ByModel) != 20 || len(v.TruncatedDimensions) != 1 || v.TruncatedDimensions[0] != "by_model" || len(v.Timeline) != 1 || v.Timeline[0].Coverage.Events != 64 {
		t.Fatalf("valuation limits=%+v", v)
	}
	// 63 fully reported events at 0.000175 USD plus one estimated event
	// with 100 input tokens at 1.25 USD per million and zero output tokens.
	if v.Coverage.EstimatedAmountUSD == nil || *v.Coverage.EstimatedAmountUSD != "0.000125000000000000000000" {
		t.Fatalf("estimated total=%v", v.Coverage.EstimatedAmountUSD)
	}
	if v.KnownAmountUSD == nil || *v.KnownAmountUSD != "0.011150000000000000000000" || v.Timeline[0].KnownAmountUSD == nil || *v.Timeline[0].KnownAmountUSD != *v.KnownAmountUSD {
		t.Fatalf("numeric total=%v", v.KnownAmountUSD)
	}
	f.Model = "no-match"
	empty, err := db.UsageValuations(ctx, f, 0, 50)
	if err != nil || empty.Coverage.Events != 0 || empty.KnownAmountUSD == nil || *empty.KnownAmountUSD != "0" || len(empty.Timeline) != 0 || len(empty.ByModel) != 0 {
		t.Fatalf("empty valuation=%+v %v", empty, err)
	}
	if _, err := db.UsageValuations(ctx, f, 100001, 50); err == nil {
		t.Fatal("unbounded offset accepted")
	}
}
