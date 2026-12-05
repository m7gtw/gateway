package telemetry

import (
	"encoding/json"
	"strings"
	"testing"
)

// Every signal carries the same resource identity:
// service.name always, service.version and both deployment environment
// keys once set, in the protobuf and the JSON encodings of logs, spans and
// metrics.
func TestResourceIdentityOnEverySignal(t *testing.T) {
	defer resourceAttrs.Store(nil)
	want := map[string]any{"service.name": "m7gtw", "service.version": "1.4.2", "deployment.environment.name": "staging", "deployment.environment": "staging"}
	SetResource("1.4.2", "staging")
	check := func(name string, got map[string]any) {
		t.Helper()
		if len(got) != len(want) {
			t.Fatalf("%s resource = %v", name, got)
		}
		for k, v := range want {
			if got[k] != v {
				t.Fatalf("%s resource %s = %v, want %v", name, k, got[k], v)
			}
		}
	}
	resourceOf := func(b []byte) map[string]any {
		outer := decode(t, b)
		inner := decode(t, one(t, outer, 1).bytes)
		return attrs(t, decode(t, one(t, inner, 1).bytes)[1])
	}
	check("logs protobuf", resourceOf(encodeLogsProtobuf([]logRecord{{TimeUnixNano: "1", Body: anyValue{StringValue: "x"}}})))
	check("spans protobuf", resourceOf(encodeSpansProtobuf([]protoSpan{{traceID: "0af7651916cd43dd8448eb211c80319c", spanID: "b7ad6b7169203331", name: "x"}})))
	check("metrics protobuf", resourceOf(encodeMetricsProtobuf(nil, 1, 2)))
	b, err := encodeMetricsJSON(nil, 1, 2)
	if err != nil {
		t.Fatal(err)
	}
	var payload struct {
		ResourceMetrics []struct {
			Resource struct {
				Attributes []struct {
					Key   string `json:"key"`
					Value struct {
						StringValue string `json:"stringValue"`
					} `json:"value"`
				} `json:"attributes"`
			} `json:"resource"`
		} `json:"resourceMetrics"`
	}
	if err := json.Unmarshal(b, &payload); err != nil {
		t.Fatal(err)
	}
	got := map[string]any{}
	for _, a := range payload.ResourceMetrics[0].Resource.Attributes {
		got[a.Key] = a.Value.StringValue
	}
	check("metrics json", got)
	pairs := ResourcePairs()
	if len(pairs) != 4 || pairs[0] != [2]string{"service.name", "m7gtw"} || pairs[1] != [2]string{"service.version", "1.4.2"} {
		t.Fatalf("pairs = %v", pairs)
	}
	// Without a version or environment, only the service name.
	SetResource("", "")
	if got := resourceOf(encodeLogsProtobuf(nil)); len(got) != 1 || got["service.name"] != "m7gtw" {
		t.Fatalf("bare resource = %v", got)
	}
}

// Every family of a new Metrics is ready to record: a map left out of the
// constructor (as a merge once did) panics on the first request. Each
// recording must also reach the exposition.
func TestNewMetricsFamiliesAreInitialized(t *testing.T) {
	m := NewMetrics()
	m.InferenceRequest("p", "m", false, OutcomeOK, 0)
	m.RateLimitWouldLimit("policy")
	m.CostBySource("p", "m", PriceSourceCatalog, 1)
	var exposition strings.Builder
	m.Write(&exposition)
	for _, line := range []string{
		`gateway_inference_requests_total{provider="p",model="m",streaming="false",outcome="ok"} 1`,
		`gateway_rate_limit_would_limit_total{policy="policy"} 1`,
		`gateway_cost_usd_total{provider="p",model="m",price_source="catalog"} 1`,
	} {
		if !strings.Contains(exposition.String(), line+"\n") {
			t.Errorf("exposition lacks %s", line)
		}
	}
}

// An exported span links to its trace view once the console's address is
// set, and carries no link before.
func TestSpanConsoleLink(t *testing.T) {
	defer consoleBase.Store(nil)
	span := Span{Context: SpanContext{TraceID: "0af7651916cd43dd8448eb211c80319c", SpanID: "b7ad6b7169203331"}, RequestID: "r"}
	has := func() string {
		for _, a := range spanAttributes(span) {
			if a.Key == "gateway.console.url" {
				return a.Value.StringValue
			}
		}
		return ""
	}
	if got := has(); got != "" {
		t.Fatal("a link without a console address", got)
	}
	SetConsoleURL("https://gw.example.com/console")
	if got := has(); got != "https://gw.example.com/console/#/traces/0af7651916cd43dd8448eb211c80319c?span=b7ad6b7169203331" {
		t.Fatal(got)
	}
}
