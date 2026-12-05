package config

import "testing"

// Spans.engine is typed and read at startup; analytics_store needs
// the analytics_store block, refuses the copy's own retention, and takes a
// larger batch default unless one is set.
func TestSpanEngineSetting(t *testing.T) {
	var c SpansConfig
	if w := c.Writer(); w.Engine != SpanEngineDatabase || w.BatchSize != SpanDefaultBatchSize || c.WriterSources()["engine"] != "default" {
		t.Fatalf("default %+v", w)
	}
	c.Engine = "clickhouse"
	if c.Validate() == nil {
		t.Fatal("an engine name instead of the function was accepted")
	}
	c.Engine = SpanEngineAnalyticsStore
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	if w := c.Writer(); w.BatchSize != SpanDefaultAnalyticsBatchSize || c.WriterSources()["engine"] != "yaml" || c.WriterSources()["batch_size"] != "default" || !c.AnalyticsStoreEngine() {
		t.Fatalf("analytics store engine %+v", w)
	}
	c.BatchSize = 700
	if c.Writer().BatchSize != 700 {
		t.Fatal("an explicit batch size must win over the engine's default")
	}
	full := &Config{Spans: c}
	if full.ValidateAnalyticsStore() == nil {
		t.Fatal("analytics_store engine without the analytics_store block")
	}
	full.AnalyticsStore = AnalyticsStoreConfig{Engine: AnalyticsStoreEngineClickHouse, Addresses: []string{"ch:9000"}}
	if err := full.ValidateAnalyticsStore(); err != nil {
		t.Fatal(err)
	}
	full.AnalyticsStore.SpansRetentionDays = 30
	if full.ValidateAnalyticsStore() == nil {
		t.Fatal("the copy's retention with the analytics_store engine")
	}
	full.Spans.Engine = SpanEngineDatabase
	if err := full.ValidateAnalyticsStore(); err != nil {
		t.Fatal(err)
	}
}
