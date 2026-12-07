package telemetry

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/testwait"
)

// recorded fills one Metrics with every family.
func recorded() *Metrics {
	m := NewMetrics()
	m.Tokens("openai", "chat", TokenInput, 12)
	m.Tokens("openai", "chat", TokenOutput, 5)
	m.Tokens("openai", "chat", TokenCached, 3)
	m.Cost("openai", "chat", 0.0025)
	m.FirstToken("openai", "chat", 300*time.Millisecond)
	m.Attempt("openai", "chat", "response", 2*time.Second)
	m.Fallback("chat", FallbackTarget, 1)
	m.SetCircuitBreakers(func() []BreakerSample {
		return []BreakerSample{{Provider: "openai", Model: "gpt", State: "open", Destinations: 1}}
	})
	return m
}

func metricsByName(t *testing.T, request []byte) map[string]map[int][]field {
	t.Helper()
	resourceMetrics := decode(t, one(t, decode(t, request), 1).bytes)
	if attrs(t, decode(t, one(t, resourceMetrics, 1).bytes)[1])["service.name"] != "m7gtw" {
		t.Fatal("resource service.name")
	}
	scope := decode(t, one(t, resourceMetrics, 2).bytes)
	out := map[string]map[int][]field{}
	for _, m := range scope[2] {
		metric := decode(t, m.bytes)
		out[string(one(t, metric, 1).bytes)] = metric
	}
	return out
}

func TestMetricsProtobufFollowsOTLP(t *testing.T) {
	var text bytes.Buffer
	recorded().Write(&text)
	families := parsePrometheusText(text.Bytes())
	metrics := metricsByName(t, encodeMetricsProtobuf(families, 100, 200))

	tokens := decode(t, one(t, metrics["gateway_tokens_total"], 7).bytes) // sum
	if one(t, tokens, 2).number != 2 || one(t, tokens, 3).number != 1 {
		t.Fatal("tokens must be a cumulative monotonic sum")
	}
	if string(one(t, metrics["gateway_tokens_total"], 3).bytes) != "{token}" {
		t.Fatal("token unit")
	}
	got := map[string]float64{}
	for _, dp := range tokens[1] {
		point := decode(t, dp.bytes)
		a := attrs(t, point[7])
		if a["provider"] != "openai" || a["model"] != "chat" || one(t, point, 2).number != 100 || one(t, point, 3).number != 200 {
			t.Fatal("token point", a)
		}
		got[a["type"].(string)] = math.Float64frombits(one(t, point, 4).number)
	}
	if got["input"] != 12 || got["output"] != 5 || got["cached"] != 3 {
		t.Fatal("token values", got)
	}

	latency := decode(t, one(t, metrics["gateway_provider_latency_seconds"], 9).bytes) // histogram
	point := decode(t, one(t, latency, 1).bytes)
	if one(t, point, 4).number != 1 || math.Float64frombits(one(t, point, 5).number) != 2 || string(one(t, metrics["gateway_provider_latency_seconds"], 3).bytes) != "s" {
		t.Fatal("latency count/sum/unit")
	}
	counts, bounds := one(t, point, 6).bytes, one(t, point, 7).bytes
	if len(counts) != 8*(len(durationBuckets)+1) || len(bounds) != 8*len(durationBuckets) {
		t.Fatal("bucket layout")
	}
	// 2s falls in the (1, 2.5] bucket only: per-bucket counts, not cumulative.
	var total uint64
	for i := 0; i <= len(durationBuckets); i++ {
		c := binary.LittleEndian.Uint64(counts[8*i:])
		total += c
		if c == 1 && (i == len(durationBuckets) || durationBuckets[i] != 2.5) {
			t.Fatal("observation in the wrong bucket", i)
		}
	}
	if total != 1 {
		t.Fatal("bucket counts are cumulative")
	}

	breaker := decode(t, one(t, metrics["gateway_circuit_breaker_state"], 5).bytes) // gauge
	bp := decode(t, one(t, breaker, 1).bytes)
	if len(bp[2]) != 0 || math.Float64frombits(one(t, bp, 4).number) != 1 || attrs(t, bp[7])["state"] != "open" {
		t.Fatal("gauge point")
	}
	for _, name := range []string{"gateway_cost_usd_total", "gateway_time_to_first_token_seconds", "gateway_fallbacks_total", "gateway_http_inflight", "gateway_go_goroutines"} {
		if metrics[name] == nil {
			t.Fatal("missing", name)
		}
	}
}

func TestMetricsJSONFollowsOTLP(t *testing.T) {
	var text bytes.Buffer
	recorded().Write(&text)
	raw, err := encodeMetricsJSON(parsePrometheusText(text.Bytes()), 100, 200)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		ResourceMetrics []struct {
			ScopeMetrics []struct {
				Metrics []map[string]json.RawMessage `json:"metrics"`
			} `json:"scopeMetrics"`
		} `json:"resourceMetrics"`
	}
	if json.Unmarshal(raw, &doc) != nil || len(doc.ResourceMetrics) != 1 {
		t.Fatal("JSON shape")
	}
	found := map[string]bool{}
	for _, m := range doc.ResourceMetrics[0].ScopeMetrics[0].Metrics {
		var name string
		_ = json.Unmarshal(m["name"], &name)
		found[name] = true
		if name == "gateway_time_to_first_token_seconds" {
			var h struct {
				DataPoints []struct {
					Count        string    `json:"count"`
					BucketCounts []string  `json:"bucketCounts"`
					Bounds       []float64 `json:"explicitBounds"`
				} `json:"dataPoints"`
				Temporality int `json:"aggregationTemporality"`
			}
			if json.Unmarshal(m["histogram"], &h) != nil || h.Temporality != 2 || len(h.DataPoints) != 1 || h.DataPoints[0].Count != "1" || len(h.DataPoints[0].BucketCounts) != len(durationBuckets)+1 {
				t.Fatal("histogram JSON", string(m["histogram"]))
			}
		}
		if name == "gateway_cost_usd_total" && !strings.Contains(string(m["sum"]), `"asDouble":0.0025`) {
			t.Fatal("cost JSON", string(m["sum"]))
		}
	}
	if !found["gateway_tokens_total"] || !found["gateway_circuit_breaker_state"] {
		t.Fatal("families", found)
	}
}

// TestMetricsFamiliesStayBounded checks the hard cap: past
// MaxSeriesPerFamily new label sets collapse into "other", so even a
// configuration that changes all the time cannot grow a family without
// bound. Known label sets keep counting.
func TestMetricsFamiliesStayBounded(t *testing.T) {
	m := NewMetrics()
	for i := 0; i < MaxSeriesPerFamily*2; i++ {
		id := fmt.Sprintf("model-%d", i)
		m.Tokens("p", id, TokenInput, 1)
		m.Cost("p", id, 0.5)
		m.FirstToken("p", id, time.Millisecond)
		m.Attempt("p", id, "response", time.Millisecond)
		m.Fallback(id, FallbackTarget, 1)
	}
	m.Tokens("p", "model-0", TokenInput, 1)
	for name, n := range map[string]int{"tokens": len(m.tokens), "cost": len(m.costUSD), "ttft": len(m.firstToken), "latency": len(m.providerLatency), "fallbacks": len(m.fallbacks)} {
		if n > MaxSeriesPerFamily+1 {
			t.Fatalf("%s grew to %d label sets", name, n)
		}
	}
	if m.tokens["p\x00model-0\x00input"] != 2 || m.tokens[OverflowLabel+"\x00"+OverflowLabel+"\x00input"] != MaxSeriesPerFamily {
		t.Fatal("overflow accounting")
	}
	// Unknown values are never zero: nothing is recorded for them.
	m.Tokens("p", "model-0", TokenOutput, 0)
	m.Cost("p", "model-0", -1)
	if _, ok := m.tokens["p\x00model-0\x00output"]; ok {
		t.Fatal("zero tokens recorded a series")
	}
}

type collectorStub struct {
	mu       sync.Mutex
	bodies   [][]byte
	types    []string
	status   int
	requests chan struct{}
}

func (c *collectorStub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	c.mu.Lock()
	c.bodies = append(c.bodies, b)
	c.types = append(c.types, r.Header.Get("Content-Type"))
	status := c.status
	c.mu.Unlock()
	if status != 0 {
		w.WriteHeader(status)
	}
	select {
	case c.requests <- struct{}{}:
	default:
	}
}

func TestMetricsExporterSendsOnIntervalAndFlushesOnShutdown(t *testing.T) {
	stub := &collectorStub{requests: make(chan struct{}, 16)}
	server := httptest.NewServer(stub)
	defer server.Close()
	m := recorded()
	e, err := NewMetricsExporter(server.URL+"/v1/metrics", ProtocolProtobuf, 20*time.Millisecond, time.Second, func(_ context.Context, w io.Writer) { m.Write(w) }, nil)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-stub.requests:
	case <-time.After(5 * time.Second):
		t.Fatal("no interval export")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	before := e.Exports()
	if err := e.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	if e.Exports() <= before {
		t.Fatal("shutdown did not flush a final snapshot")
	}
	stub.mu.Lock()
	defer stub.mu.Unlock()
	if stub.types[0] != "application/x-protobuf" || metricsByName(t, stub.bodies[0])["gateway_tokens_total"] == nil {
		t.Fatal("export payload")
	}
	if e.Dropped() != 0 {
		t.Fatal("accepted exports counted as dropped")
	}
	// Shutdown is idempotent.
	if err := e.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
}

// TestMetricsExporterFailureIsSafe: a Collector that is down or rejects the
// batch costs only that snapshot, logged once per failure streak without the
// endpoint; a hung Collector cannot hold shutdown past its deadline.
func TestMetricsExporterFailureIsSafe(t *testing.T) {
	stub := &collectorStub{status: 503, requests: make(chan struct{}, 16)}
	server := httptest.NewServer(stub)
	defer server.Close()
	var logs bytes.Buffer
	var logMu sync.Mutex
	log := slog.New(slog.NewJSONHandler(writerFunc(func(p []byte) (int, error) { logMu.Lock(); defer logMu.Unlock(); return logs.Write(p) }), nil))
	m := recorded()
	collect := func(_ context.Context, w io.Writer) { m.Write(w) }
	e, err := NewMetricsExporter(server.URL+"/v1/metrics", ProtocolJSON, 10*time.Millisecond, time.Second, collect, log)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		select {
		case <-stub.requests:
		case <-time.After(5 * time.Second):
			t.Fatal("no export attempt")
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := e.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	logMu.Lock()
	text := logs.String()
	logMu.Unlock()
	if e.Dropped() == 0 || e.Exports() != 0 || strings.Count(text, "otlp_metrics_export_failed") != 1 || !strings.Contains(text, `"reason":"status_503"`) || strings.Contains(text, server.URL) {
		t.Fatalf("failure accounting: dropped=%d logs=%s", e.Dropped(), text)
	}
	var drops bytes.Buffer
	m.SetMetricsExporter(e)
	m.Write(&drops)
	if !strings.Contains(drops.String(), `gateway_otel_dropped_total{signal="metrics"} `) {
		t.Fatal("drops not reported")
	}

	// Unreachable: nothing listens.
	closed := httptest.NewServer(http.NotFoundHandler())
	url := closed.URL
	closed.Close()
	down, err := NewMetricsExporter(url+"/v1/metrics", ProtocolProtobuf, time.Hour, time.Second, collect, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := down.Shutdown(ctx); err != nil || down.Dropped() == 0 {
		t.Fatal("unreachable collector must drop, not fail shutdown")
	}

	// Hung: the shutdown deadline wins.
	hang := make(chan struct{})
	hung := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { testwait.Hold(t, r, hang, "hang") }))
	defer hung.Close()
	defer close(hang)
	slow, err := NewMetricsExporter(hung.URL+"/v1/metrics", ProtocolProtobuf, time.Hour, time.Minute, collect, nil)
	if err != nil {
		t.Fatal(err)
	}
	short, cancelShort := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancelShort()
	started := time.Now()
	_ = slow.Shutdown(short)
	if time.Since(started) > 5*time.Second {
		t.Fatal("shutdown waited past its deadline")
	}
}

// A slow interval send in progress at shutdown is abandoned, so the final
// snapshot still gets its whole deadline.
func TestMetricsExporterShutdownAbandonsSlowSend(t *testing.T) {
	first, release := make(chan struct{}), make(chan struct{})
	var calls sync.Mutex
	seen := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Lock()
		seen++
		n := seen
		calls.Unlock()
		if n == 1 {
			close(first)
			holdLimit := testwait.NewDeadline(t, r, "release")
			defer holdLimit.Stop()
			select { // hangs until the gateway gives up
			case <-r.Context().Done():
			case <-release:
			case <-holdLimit.C:
			}
		}
	}))
	defer server.Close()
	defer close(release)
	m := recorded()
	e, err := NewMetricsExporter(server.URL+"/v1/metrics", ProtocolProtobuf, 10*time.Millisecond, time.Minute, func(_ context.Context, w io.Writer) { m.Write(w) }, nil)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-first:
	case <-time.After(5 * time.Second):
		t.Fatal("no interval send")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := e.Shutdown(ctx); err != nil || e.Exports() != 1 {
		t.Fatalf("final snapshot lost behind a slow send: err=%v exports=%d", err, e.Exports())
	}
}

func TestMetricsExporterRejectsInvalidSettings(t *testing.T) {
	collect := func(context.Context, io.Writer) {}
	for _, tc := range []struct {
		endpoint, protocol string
		interval, timeout  time.Duration
	}{{"collector:4318", ProtocolProtobuf, time.Second, time.Second}, {"http://c/v1/metrics", "grpc", time.Second, time.Second}, {"http://c/v1/metrics", ProtocolJSON, 0, time.Second}, {"http://c/v1/metrics", ProtocolJSON, time.Second, 0}} {
		if _, err := NewMetricsExporter(tc.endpoint, tc.protocol, tc.interval, tc.timeout, collect, nil); err == nil {
			t.Fatal("invalid exporter accepted", tc)
		}
	}
}

func TestParsePrometheusTextSkipsMalformedLines(t *testing.T) {
	text := "# HELP a_total A.\n# TYPE a_total counter\na_total{x=\"1\"} 2\na_total{x=\"unterminated} 3\na_total{x=\"q\\\"uote\"} NaN\nunknown_total 1\n# TYPE g gauge\ng 4\n"
	families := parsePrometheusText([]byte(text))
	if len(families) != 2 || len(families[0].points) != 1 || families[0].help != "A." || families[1].points[0].value != 4 {
		t.Fatalf("parsed %+v", families)
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }
