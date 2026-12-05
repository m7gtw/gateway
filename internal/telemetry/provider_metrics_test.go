package telemetry

import (
	"strings"
	"testing"
	"time"
)

const modelServerText = `# HELP vllm:num_requests_running Number of requests currently running on GPU.
# TYPE vllm:num_requests_running gauge
vllm:num_requests_running{model_name="qwen05"} 3.0
# HELP vllm:prompt_tokens_total Number of prefill tokens processed.
# TYPE vllm:prompt_tokens_total counter
vllm:prompt_tokens_total{model_name="qwen05",provider="inner"} 1200.0 1795000000000
# TYPE vllm:time_to_first_token_seconds histogram
vllm:time_to_first_token_seconds_bucket{le="0.05",model_name="qwen05"} 4.0
vllm:time_to_first_token_seconds_bucket{le="0.1",model_name="qwen05"} 9.0
vllm:time_to_first_token_seconds_bucket{le="+Inf",model_name="qwen05"} 10.0
vllm:time_to_first_token_seconds_count{model_name="qwen05"} 10.0
vllm:time_to_first_token_seconds_sum{model_name="qwen05"} 0.71
# TYPE python_gc_objects_collected_total counter
python_gc_objects_collected_total{generation="0"} 99.0
# TYPE gateway_requests_total counter
gateway_requests_total 7
# TYPE vllm:request_latency summary
vllm:request_latency{quantile="0.5"} 1
# TYPE vllm:bad gauge
vllm:bad{model_name="qwen05"} NaN
vllm:bad{0bad="x"} 1
`

// Only the allowed families are kept, with their samples whole, and
// what is malformed is counted as dropped.
func TestParseProviderMetricsKeepsAllowedFamilies(t *testing.T) {
	families, kept, dropped, err := ParseProviderMetrics([]byte(modelServerText), []string{"vllm:", "gateway_"}, 100)
	if err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for _, f := range families {
		names = append(names, f.Name+"/"+f.Kind)
	}
	if got := strings.Join(names, " "); got != "vllm:num_requests_running/gauge vllm:prompt_tokens_total/counter vllm:time_to_first_token_seconds/histogram" {
		t.Fatalf("families: %s", got)
	}
	if kept != 7 || dropped != 2 {
		t.Fatalf("kept %d dropped %d", kept, dropped)
	}
	// The server's own provider label is renamed and the timestamp is gone.
	if s := families[1].Samples[0]; s.Labels != `exported_provider="inner",model_name="qwen05"` || s.Value != "1200" {
		t.Fatalf("counter sample %+v", s)
	}
}

// A family that does not fit under the series limit is dropped whole: a
// histogram never loses some of its buckets.
func TestParseProviderMetricsSeriesLimit(t *testing.T) {
	families, kept, dropped, err := ParseProviderMetrics([]byte(modelServerText), []string{"vllm:"}, 4)
	if err != nil {
		t.Fatal(err)
	}
	if len(families) != 2 || kept != 2 || dropped != 5+2 {
		t.Fatalf("families %d kept %d dropped %d", len(families), kept, dropped)
	}
	for _, f := range families {
		if f.Kind == "histogram" {
			t.Fatal("a histogram over the limit was kept in part")
		}
	}
}

func TestParseProviderMetricsBounds(t *testing.T) {
	long := strings.Repeat("v", 500)
	many := "vllm:x{"
	for i := 0; i < 17; i++ {
		many += "l" + string(rune('a'+i)) + `="1",`
	}
	many = strings.TrimSuffix(many, ",") + "} 1\n"
	text := "# HELP vllm:x " + strings.Repeat("h", 400) + "\n# TYPE vllm:x gauge\nvllm:x{a=\"" + long + "\"} 1\n" + many + "vllm:x{a=\"1\",a=\"2\"} 1\nvllm:x{__name__=\"y\"} 1\n"
	text += "vllm:x{a=\"ok\"} 1\nvllm:x{a=\"ok\"} 2\nvllm:x{a=\"tab\\there\"} 1\nvllm:x{a=\"q\\\"b\\\\n\\nz\"} 1\n"
	families, kept, dropped, err := ParseProviderMetrics([]byte(text), []string{"vllm:"}, 100)
	// Kept: a="ok" once and the value with a quote, a backslash and a line
	// feed. Dropped: the over-long value, 17 labels, a repeated label, a
	// reserved label, the repeated series and the control character.
	if err != nil || len(families) != 1 || kept != 2 || dropped != 6 {
		t.Fatalf("families %d kept %d dropped %d err %v", len(families), kept, dropped, err)
	}
	// Only the three escapes of the text format are written.
	if got := families[0].Samples[1].Labels; got != `a="q\"b\\n\nz"` {
		t.Fatalf("escaped label: %s", got)
	}
	if len(families[0].Help) != 200 {
		t.Fatalf("help not cut: %d", len(families[0].Help))
	}
	// A line over the scanner bound fails the scrape instead of half of it.
	if _, _, _, err := ParseProviderMetrics([]byte("# TYPE vllm:x gauge\nvllm:x{a=\""+strings.Repeat("v", 300<<10)+"\"} 1\n"), []string{"vllm:"}, 100); err == nil {
		t.Fatal("an overlong line was accepted")
	}
}

// The rendered text names each family once, labels every series with its
// provider, and reads back through the parser of the OTLP metrics bridge:
// what /metrics shows is what OTLP exports.
func TestProviderMetricsWriteMergesProvidersAndReachesOTLP(t *testing.T) {
	m := NewProviderMetrics()
	var empty strings.Builder
	m.Write(&empty)
	if empty.Len() != 0 {
		t.Fatalf("nothing scraped wrote %q", empty.String())
	}
	now := time.Unix(1795000000, 0).UTC()
	for _, id := range []string{"vr2", "vr1"} {
		families, kept, dropped, err := ParseProviderMetrics([]byte(modelServerText), []string{"vllm:"}, 100)
		if err != nil {
			t.Fatal(err)
		}
		m.Succeeded(id, now, families, kept, dropped)
	}
	var out strings.Builder
	m.Write(&out)
	text := out.String()
	for _, want := range []string{
		`gateway_provider_metrics_up{provider="vr1"} 1`,
		`gateway_provider_metrics_series{provider="vr2"} 7`,
		`gateway_provider_metrics_scrapes_total{provider="vr1",result="ok"} 1`,
		`gateway_provider_metrics_dropped_series_total{provider="vr1"} 2`,
		`vllm:num_requests_running{provider="vr1",model_name="qwen05"} 3`,
		`vllm:num_requests_running{provider="vr2",model_name="qwen05"} 3`,
		`vllm:time_to_first_token_seconds_bucket{provider="vr1",le="0.05",model_name="qwen05"} 4`,
	} {
		if !strings.Contains(text, want+"\n") {
			t.Fatalf("missing %q in\n%s", want, text)
		}
	}
	if strings.Count(text, "# TYPE vllm:num_requests_running gauge") != 1 || strings.Contains(text, "python_gc") {
		t.Fatalf("families:\n%s", text)
	}
	byName := map[string]*promFamily{}
	for _, f := range parsePrometheusText([]byte(text)) {
		byName[f.name] = f
	}
	if f := byName["vllm:num_requests_running"]; f == nil || len(f.points) != 2 || f.points[0].value != 3 || f.points[0].labels[0].Key != "provider" {
		t.Fatalf("gauge through the OTLP bridge: %+v", f)
	}
	if f := byName["vllm:time_to_first_token_seconds"]; f == nil || f.kind != "histogram" || len(f.points) != 2 || f.points[0].count != 10 || len(f.points[0].bounds) != 2 {
		t.Fatalf("histogram through the OTLP bridge: %+v", f)
	}
	// A failed scrape drops the provider's series instead of serving stale
	// ones, and reports the transition once.
	if !m.Failed("vr1", now, "transport") || m.Failed("vr1", now, "transport") {
		t.Fatal("failure transition")
	}
	out.Reset()
	m.Write(&out)
	text = out.String()
	if strings.Contains(text, `vllm:num_requests_running{provider="vr1"`) || !strings.Contains(text, `gateway_provider_metrics_up{provider="vr1"} 0`) || !strings.Contains(text, `vllm:num_requests_running{provider="vr2"`) {
		t.Fatalf("after a failed scrape:\n%s", text)
	}
	m.Retain([]string{"vr2"})
	if statuses := m.Statuses(); len(statuses) != 1 || statuses[0].Provider != "vr2" {
		t.Fatalf("retain: %+v", statuses)
	}
	m.Retain(nil)
	out.Reset()
	m.Write(&out)
	if out.Len() != 0 {
		t.Fatal("forgotten providers still written")
	}
}

// Two providers that disagree on a family's kind keep one kind.
func TestProviderMetricsWriteKindConflict(t *testing.T) {
	m := NewProviderMetrics()
	now := time.Now()
	m.Succeeded("a", now, []ProviderMetricFamily{{Name: "vllm:x", Kind: "gauge", Samples: []ProviderMetricSample{{Name: "vllm:x", Value: "1"}}}}, 1, 0)
	m.Succeeded("b", now, []ProviderMetricFamily{{Name: "vllm:x", Kind: "counter", Samples: []ProviderMetricSample{{Name: "vllm:x", Value: "2"}}}}, 1, 0)
	var out strings.Builder
	m.Write(&out)
	text := out.String()
	if strings.Count(text, "# TYPE vllm:x ") != 1 || !strings.Contains(text, `vllm:x{provider="a"} 1`) || strings.Contains(text, `vllm:x{provider="b"}`) || !strings.Contains(text, `gateway_provider_metrics_series{provider="b"} 0`) {
		t.Fatalf("kind conflict:\n%s", text)
	}
}
