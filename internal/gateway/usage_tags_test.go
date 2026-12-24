package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestUsageTagsPolicyLifecycleAndStrictHTTPPostgres(t *testing.T) {
	db, databaseURL := isolatedPostgresStore(t)
	s, cookie := adminFixture(t)
	s.base.Features["usage_tags"] = true
	s.base.Features["usage_tag_management"] = true
	s.base.Features["usage_analytics"] = true
	s.base.Storage.DatabaseURLEnv = "USAGE_TAGS_TEST_DB"
	t.Setenv("USAGE_TAGS_TEST_DB", databaseURL)
	s.base.UsageTags = config.UsageTagPolicy{AllowedValues: map[string][]string{"env": {"prod", "dev"}}}
	s.SetStore(db, 0)
	if err := s.RefreshControl(context.Background()); err != nil {
		t.Fatal(err)
	}
	csrf := strings.Split(cookie, ".")[1]
	var read struct {
		Version   int64                 `json:"version"`
		Source    string                `json:"source"`
		Effective config.UsageTagPolicy `json:"effective"`
		Base      string                `json:"base_fingerprint"`
	}
	got := adminGet(s, "/api/v1/admin/usage-tags", cookie)
	if got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	if err := json.Unmarshal(got.Body.Bytes(), &read); err != nil {
		t.Fatal(err)
	}
	if read.Source != "yaml" || !read.Effective.Accept(map[string]string{"env": "prod"}) {
		t.Fatal(read)
	}
	for _, policy := range []string{`null`, `{}`, `{"allowed_values":null}`, `{"allowed_values":{},"unknown":true}`, `{"allowed_values":{"env":[null]}}`, `{"allowed_values":{"env":["prod","prod"]}}`} {
		body := fmt.Sprintf(`{"version":%d,"expected_base_fingerprint":%q,"policy":%s}`, read.Version, read.Base, policy)
		got = adminProviderRequest(s, "PUT", "/api/v1/admin/usage-tags", cookie, csrf, body)
		if got.Code != 400 && got.Code != 422 {
			t.Fatalf("invalid policy %s =>%d %s", policy, got.Code, got.Body.String())
		}
	}
	body := fmt.Sprintf(`{"version":%d,"expected_base_fingerprint":%q,"policy":{"allowed_values":{"env":["staging"]}}}`, read.Version, read.Base)
	got = adminProviderRequest(s, "PUT", "/api/v1/admin/usage-tags", cookie, "", body)
	if got.Code != 403 {
		t.Fatal("CSRF missing", got.Code)
	}
	got = adminProviderRequest(s, "PUT", "/api/v1/admin/usage-tags", cookie, csrf, body)
	if got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	if !s.config.Load().UsageTags.Accept(map[string]string{"env": "staging"}) || s.config.Load().UsageTagsSource != "console" {
		t.Fatal("override not applied")
	}
	got = adminProviderRequest(s, "PUT", "/api/v1/admin/usage-tags", cookie, csrf, body)
	if got.Code != 409 {
		t.Fatal("stale overwrite", got.Code)
	}
	got = adminProviderRequest(s, "DELETE", "/api/v1/admin/usage-tags", cookie, csrf, fmt.Sprintf(`{"version":1,"expected_base_fingerprint":%q}`, read.Base))
	if got.Code != 200 || !s.config.Load().UsageTags.Accept(map[string]string{"env": "prod"}) {
		t.Fatal("revert failed", got.Code, got.Body.String())
	}
	if s.config.Load().UsageTagsSource == "console" {
		t.Fatal("revert retained override")
	}
	global := adminGet(s, "/api/v1/admin/config", cookie)
	if strings.Contains(global.Body.String(), `"allowed_values"`) {
		t.Fatal("global config exposed tag taxonomy")
	}
}

func TestUsageTagsHistoricalFiltersAggregatesAndFlagProjectionPostgres(t *testing.T) {
	db, _ := isolatedPostgresStore(t)
	s, cookie := adminFixture(t)
	s.SetStore(db, 0)
	c := s.config.Load()
	for _, flag := range []string{"usage_tags", "usage_analytics", "usage_valuation", "request_logs", "request_log_export", "analytics_export", "durable_usage"} {
		c.Features[flag] = true
	}
	ctx := context.Background()
	at := time.Now().UTC().Add(-time.Hour)
	input := int64(10)
	for index, tag := range []string{"retired", "retired", "other", ""} {
		e := store.UsageEvent{At: at, RequestID: fmt.Sprintf("tags-%d", index), TraceID: strings.Repeat("a", 32), Principal: "service", KeyID: "key", Team: "platform", Model: "alias", Provider: "provider", Operation: "embeddings", Status: 200, DurationMS: 10, InputTokens: &input}
		if tag != "" {
			e.Tags = map[string]string{"env": tag, "app": "batch"}
		}
		if err := db.RecordValuedUsage(ctx, corekit.RandomHex(16), e, store.EvaluateUsage(e, valuationRate(), "")); err != nil {
			t.Fatal(err)
		}
		id := corekit.RandomHex(16)
		if err := db.BeginDurableUsage(ctx, id, e, nil); err != nil {
			t.Fatal(err)
		}
		if err := db.FinalizeDurableUsage(ctx, id, e, nil, false); err != nil {
			t.Fatal(err)
		}
	}
	q := url.Values{"from": {at.Add(-time.Minute).Format(time.RFC3339)}, "to": {at.Add(time.Minute).Format(time.RFC3339)}, "team": {"platform"}, "tags": {`{"env":"retired","app":"batch"}`}, "tag_dimension": {"env"}}
	got := adminGet(s, "/api/v1/admin/analytics?"+q.Encode(), cookie)
	if got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	var report store.Report
	_ = json.Unmarshal(got.Body.Bytes(), &report)
	if report.Summary.Requests != 4 || len(report.ByTag) != 1 || report.ByTag[0].Name != "retired" || report.ByTag[0].Requests != 4 {
		t.Fatalf("analytics filter/aggregation=%+v", report)
	}
	got = adminGet(s, "/api/v1/admin/valuation?"+q.Encode(), cookie)
	if got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	var value store.ValuationReport
	_ = json.Unmarshal(got.Body.Bytes(), &value)
	if value.Coverage.Events != 4 || value.Coverage.Known != 0 || value.Coverage.Partial != 0 || value.Coverage.Estimated != 2 || value.Coverage.Unvalued != 2 ||
		value.Coverage.EstimatedAmountUSD == nil || !sameDecimal(*value.Coverage.EstimatedAmountUSD, "0.000025") ||
		value.KnownAmountUSD == nil || !sameDecimal(*value.KnownAmountUSD, "0.000025") || len(value.ByTag) != 1 || value.ByTag[0].Coverage.Events != 4 {
		t.Fatalf("valuation=%+v", value)
	}
	q.Del("tag_dimension")
	for _, path := range []string{"/logs", "/logs/export", "/durable-usage"} {
		got = adminGet(s, "/api/v1/admin"+path+"?"+q.Encode(), cookie)
		if got.Code != 200 || strings.Contains(got.Body.String(), `"env":"other"`) {
			t.Fatalf("%s=>%d %s", path, got.Code, got.Body.String())
		}
	}
	c.Features["usage_tags"] = false
	for _, path := range []string{"/analytics", "/valuation", "/logs", "/logs/export", "/durable-usage"} {
		got = adminGet(s, "/api/v1/admin"+path+"?"+q.Encode(), cookie)
		if got.Code != 404 {
			t.Fatalf("disabled filter %s=%d", path, got.Code)
		}
	}
	q.Del("tags")
	for _, path := range []string{"/analytics", "/valuation", "/logs", "/logs/export", "/durable-usage"} {
		got = adminGet(s, "/api/v1/admin"+path+"?"+q.Encode(), cookie)
		if got.Code != 200 || strings.Contains(got.Body.String(), "retired") || strings.Contains(got.Body.String(), `"tags"`) {
			t.Fatalf("disabled projection %s=>%d %s", path, got.Code, got.Body.String())
		}
	}
	// Internal data must remain intact even when all public projections hide it.
	rows, err := db.ListUsage(ctx, store.LogFilter{Filter: store.Filter{From: at.Add(-time.Minute), To: at.Add(time.Minute), Tags: map[string]string{"env": "retired"}}, Status: "all", Limit: 100})
	if err != nil || len(rows.Items) != 4 || rows.Items[0].Tags["env"] != "retired" {
		t.Fatal("flag-off erased internal history", err, len(rows.Items))
	}
}
