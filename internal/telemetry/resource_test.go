package telemetry

import (
	"encoding/json"
	"strings"
	"testing"
)

// Every signal carries the same resource identity:
// service.name always, service.instance.id, service.version, both
// deployment environment keys and the Kubernetes pod and namespace once
// set, in the protobuf and the JSON encodings of logs, spans and metrics.
func TestResourceIdentityOnEverySignal(t *testing.T) {
	defer resourceAttrs.Store(nil)
	want := map[string]any{"service.name": "m7gtw", "service.instance.id": "gateway-7d9f-x2k4p", "service.version": "1.4.2", "deployment.environment.name": "staging", "deployment.environment": "staging", "k8s.pod.name": "gateway-7d9f-x2k4p", "k8s.namespace.name": "ai"}
	SetResource(Resource{Version: "1.4.2", Environment: "staging", InstanceID: "gateway-7d9f-x2k4p", PodName: "gateway-7d9f-x2k4p", Namespace: "ai"})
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
	if len(pairs) != 7 || pairs[0] != [2]string{"service.name", "m7gtw"} || pairs[1] != [2]string{"service.instance.id", "gateway-7d9f-x2k4p"} {
		t.Fatalf("pairs = %v", pairs)
	}
	// Without a version or environment, only the service name.
	SetResource(Resource{})
	if got := resourceOf(encodeLogsProtobuf(nil)); len(got) != 1 || got["service.name"] != "m7gtw" {
		t.Fatalf("bare resource = %v", got)
	}
}

// Two replicas push the same cumulative series: only service.instance.id
// tells them apart. With distinct instance IDs the two payloads carry
// distinct resources and identical series; with the attribute missing
// (the defect) they would be byte-identical, one series to a backend.
func TestReplicasExportDistinctResources(t *testing.T) {
	defer resourceAttrs.Store(nil)
	m := NewMetrics()
	m.Tokens("p", "m", TokenInput, 7)
	var text strings.Builder
	m.Write(&text)
	families := parsePrometheusText([]byte(text.String()))
	push := func(instance string) []byte {
		SetResource(Resource{Version: "1.4.2", InstanceID: instance})
		b, err := encodeMetricsJSON(families, 1, 2)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	a, b := push("host-a-0123"), push("host-b-4567")
	type payload struct {
		ResourceMetrics []struct {
			Resource struct {
				Attributes []struct {
					Key   string `json:"key"`
					Value struct {
						StringValue string `json:"stringValue"`
					} `json:"value"`
				} `json:"attributes"`
			} `json:"resource"`
			ScopeMetrics json.RawMessage `json:"scopeMetrics"`
		} `json:"resourceMetrics"`
	}
	instance := func(raw []byte) (string, string) {
		var p payload
		if err := json.Unmarshal(raw, &p); err != nil || len(p.ResourceMetrics) != 1 {
			t.Fatalf("payload %s: %v", raw, err)
		}
		for _, a := range p.ResourceMetrics[0].Resource.Attributes {
			if a.Key == "service.instance.id" {
				return a.Value.StringValue, string(p.ResourceMetrics[0].ScopeMetrics)
			}
		}
		t.Fatalf("no service.instance.id in %s", raw)
		return "", ""
	}
	idA, seriesA := instance(a)
	idB, seriesB := instance(b)
	if idA != "host-a-0123" || idB != "host-b-4567" {
		t.Fatalf("instances = %q, %q", idA, idB)
	}
	if seriesA != seriesB || !strings.Contains(seriesA, "gateway_tokens_total") {
		t.Fatalf("the series differ beyond the resource:\n%s\n%s", seriesA, seriesB)
	}
}

// Every family of a new Metrics is ready to record: a map left out of the
// constructor (as a merge once did) panics on the first request. Each
// recording must also reach the exposition.
func TestNewMetricsFamiliesAreInitialized(t *testing.T) {
	m := NewMetrics()
	m.InferenceRequest("p", "m", false, OutcomeOK, 0)
	m.RateLimitWouldLimit("policy")
	m.QuotaRefusal("tokens", "quota_request_exceeds_limit")
	m.CostBySource("p", "m", PriceSourceCatalog, 1)
	var exposition strings.Builder
	m.Write(&exposition)
	for _, line := range []string{
		`gateway_inference_requests_total{provider="p",model="m",streaming="false",outcome="ok"} 1`,
		`gateway_rate_limit_would_limit_total{policy="policy"} 1`,
		`gateway_quota_refusals_total{dimension="tokens",reason="quota_request_exceeds_limit"} 1`,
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
