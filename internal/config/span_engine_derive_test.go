package config

import "testing"

// With an analytics store configured and spans.engine unset, spans go to the
// analytics store; an explicit engine always wins, and a
// block that asks for the copy's own retention keeps the database and its copy.
func TestDeriveSpanEngine(t *testing.T) {
	store := AnalyticsStoreConfig{Addresses: []string{"127.0.0.1:9000"}}
	cases := []struct {
		name    string
		cfg     Config
		engine  string
		derived bool
	}{
		{"no analytics store", Config{}, "", false},
		{"analytics store configured", Config{AnalyticsStore: store}, SpanEngineAnalyticsStore, true},
		{"explicit database wins", Config{AnalyticsStore: store, Spans: SpansConfig{Engine: SpanEngineDatabase}}, SpanEngineDatabase, false},
		{"copy retention keeps the database", Config{AnalyticsStore: AnalyticsStoreConfig{Addresses: store.Addresses, SpansRetentionDays: 30}}, "", false},
	}
	for _, tc := range cases {
		c := tc.cfg
		c.DeriveSpanEngine()
		c.DeriveSpanEngine() // idempotent across validations
		if c.Spans.Engine != tc.engine || c.Spans.EngineDerived() != tc.derived {
			t.Errorf("%s: engine %q derived %v", tc.name, c.Spans.Engine, c.Spans.EngineDerived())
		}
		want := "default"
		switch {
		case tc.derived:
			want = "derived"
		case tc.cfg.Spans.Engine != "":
			want = "yaml"
		}
		if got := c.Spans.WriterSources()["engine"]; got != want {
			t.Errorf("%s: source %q, want %q", tc.name, got, want)
		}
	}
}
