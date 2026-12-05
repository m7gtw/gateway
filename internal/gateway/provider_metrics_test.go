package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/m7gtw/gateway/internal/telemetry"
)

// modelServer stands in for a self-hosted model server: the OpenAI API
// under /v1 and its own Prometheus metrics at the root.
type modelServer struct {
	*httptest.Server
	mu       sync.Mutex
	running  int
	status   int
	body     string
	redirect string
	requests []*http.Request
}

func newModelServer(t *testing.T) *modelServer {
	t.Helper()
	m := &modelServer{running: 3}
	m.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		m.requests = append(m.requests, r.Clone(context.Background()))
		running, status, body, redirect := m.running, m.status, m.body, m.redirect
		m.mu.Unlock()
		if r.URL.Path != "/metrics" {
			http.NotFound(w, r)
			return
		}
		if redirect != "" {
			http.Redirect(w, r, redirect, http.StatusFound)
			return
		}
		if status != 0 {
			w.WriteHeader(status)
			return
		}
		if body == "" {
			body = "# HELP vllm:num_requests_running Number of requests currently running on GPU.\n# TYPE vllm:num_requests_running gauge\nvllm:num_requests_running{model_name=\"qwen05\"} " + string(rune('0'+running)) + ".0\n" +
				"# TYPE vllm:num_requests_waiting gauge\nvllm:num_requests_waiting{model_name=\"qwen05\"} 1.0\n" +
				"# TYPE python_info gauge\npython_info{version=\"3.12\"} 1.0\n"
		}
		w.Header().Set("Content-Type", "text/plain; version=0.0.4")
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(m.Close)
	return m
}

func (m *modelServer) set(edit func(*modelServer)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	edit(m)
}

func (m *modelServer) seen() []*http.Request {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]*http.Request(nil), m.requests...)
}

func allMetricsText(s *Server) string {
	var b strings.Builder
	s.writeMetrics(context.Background(), &b)
	return b.String()
}

// With the flag on, a provider that declares metrics_path has its own
// series in /metrics (and in what the OTLP exporter collects) under a
// provider label. Before, the gateway had no path for them at all: the
// model server's queue was invisible next to the gateway's own series.
func TestProviderMetricsReachGatewayMetrics(t *testing.T) {
	one, two := newModelServer(t), newModelServer(t)
	two.set(func(m *modelServer) { m.running = 5 })
	s := fixture(t, one.URL+"/v1", two.URL+"/v1")
	c := s.config.Load()
	c.Providers[0].MetricsPath, c.Providers[1].MetricsPath = "/metrics", "/metrics"
	if err := c.ValidateProviderMetrics(); err != nil {
		t.Fatal(err)
	}

	// Off by default: nothing is scraped and nothing is written.
	s.scrapeProviderMetrics(context.Background())
	if len(one.seen()) != 0 || strings.Contains(allMetricsText(s), "vllm:") || strings.Contains(allMetricsText(s), "gateway_provider_metrics") {
		t.Fatal("scraped or exported with provider_metrics_scrape off")
	}

	c.Features["provider_metrics_scrape"] = true
	s.scrapeProviderMetrics(context.Background())
	text := allMetricsText(s)
	for _, want := range []string{
		`vllm:num_requests_running{provider="a",model_name="qwen05"} 3`,
		`vllm:num_requests_running{provider="b",model_name="qwen05"} 5`,
		`vllm:num_requests_waiting{provider="a",model_name="qwen05"} 1`,
		`gateway_provider_metrics_up{provider="a"} 1`,
		`gateway_provider_metrics_series{provider="b"} 2`,
	} {
		if !strings.Contains(text, want+"\n") {
			t.Fatalf("missing %q in\n%s", want, linesWith(text, "provider"))
		}
	}
	// Outside the allowlist: ignored, not exported.
	if strings.Contains(text, "python_info") {
		t.Fatal("a family outside the allowlist was exported")
	}
	// The collector the OTLP metrics exporter reads carries the same text.
	var collected strings.Builder
	s.CollectMetrics(context.Background(), &collected)
	if !strings.Contains(collected.String(), `vllm:num_requests_running{provider="b",model_name="qwen05"} 5`) {
		t.Fatal("scraped series missing from the OTLP collector")
	}
	// The scrape went to the origin's /metrics, not under /v1, with no
	// credential and no client header.
	got := one.seen()
	if len(got) != 1 || got[0].Method != http.MethodGet || got[0].URL.Path != "/metrics" || got[0].Header.Get("Authorization") != "" || got[0].Header.Get("X-Request-Id") != "" {
		t.Fatalf("scrape request: %+v", got)
	}

	// A failed scrape drops that provider's series instead of serving the
	// last ones; the other provider is untouched.
	one.set(func(m *modelServer) { m.status = 503 })
	s.scrapeProviderMetrics(context.Background())
	text = allMetricsText(s)
	if strings.Contains(text, `vllm:num_requests_running{provider="a"`) || !strings.Contains(text, `gateway_provider_metrics_up{provider="a"} 0`) || !strings.Contains(text, `vllm:num_requests_running{provider="b"`) || !strings.Contains(text, `gateway_provider_metrics_scrapes_total{provider="a",result="failed"} 1`) {
		t.Fatalf("after a failed scrape:\n%s", linesWith(text, "provider"))
	}
	if status := s.providerMetricsStatus(c, "a"); status == nil || status.Up || status.Reason != "status" {
		t.Fatalf("status %+v", status)
	}

	// Turning the path off, then the flag off, forgets the series.
	c.Providers[1].MetricsPath = ""
	s.scrapeProviderMetrics(context.Background())
	if strings.Contains(allMetricsText(s), `provider="b",model_name`) {
		t.Fatal("a provider no longer scraped is still exported")
	}
	c.Features["provider_metrics_scrape"] = false
	if strings.Contains(allMetricsText(s), "gateway_provider_metrics") {
		t.Fatal("exported with the flag off")
	}
	s.scrapeProviderMetrics(context.Background())
	if len(s.providerMetrics.Statuses()) != 0 {
		t.Fatal("state kept with the flag off")
	}
}

// The scrape never leaves the provider's origin and never trusts the answer.
func TestProviderMetricsScrapeBounds(t *testing.T) {
	elsewhere := newModelServer(t)
	server := newModelServer(t)
	s := fixture(t, server.URL+"/v1")
	c := s.config.Load()
	c.Features["provider_metrics_scrape"] = true
	c.Providers[0].MetricsPath = "/metrics"
	reason := func() string {
		t.Helper()
		s.scrapeProviderMetrics(context.Background())
		status := s.providerMetricsStatus(c, "a")
		if status == nil {
			t.Fatal("no status")
		}
		return status.Reason
	}
	// A redirect is refused, not followed.
	server.set(func(m *modelServer) { m.redirect = elsewhere.URL + "/metrics" })
	if got := reason(); got != "redirect" || len(elsewhere.seen()) != 0 {
		t.Fatalf("redirect: reason %q, requests elsewhere %d", got, len(elsewhere.seen()))
	}
	// An answer over the size bound is refused whole.
	server.set(func(m *modelServer) {
		m.redirect = ""
		m.body = "# TYPE vllm:x gauge\n" + strings.Repeat("vllm:x{a=\"b\"} 1\n", telemetry.ProviderMetricsMaxBody/16+1)
	})
	if got := reason(); got != "too_large" {
		t.Fatalf("too large: %q", got)
	}
	// An answer with nothing the allowlist admits is not a healthy scrape.
	server.set(func(m *modelServer) { m.body = "<html>not metrics</html>\n" })
	if got := reason(); got != "empty_answer" {
		t.Fatalf("empty: %q", got)
	}
	// The series limit drops whole families and counts them.
	server.set(func(m *modelServer) {
		m.body = "# TYPE vllm:a gauge\nvllm:a 1\n# TYPE vllm:b gauge\n"
		for i := 0; i < 60; i++ {
			m.body += "vllm:b{i=\"" + strings.Repeat("x", i+1) + "\"} 1\n"
		}
	})
	c.ProviderMetrics.MaxSeries = 50
	if got := reason(); got != "" {
		t.Fatalf("limit: %q", got)
	}
	text := allMetricsText(s)
	if !strings.Contains(text, `vllm:a{provider="a"} 1`) || strings.Contains(text, "vllm:b") || !strings.Contains(text, `gateway_provider_metrics_dropped_series_total{provider="a"} 60`) {
		t.Fatalf("series limit:\n%s", linesWith(text, "provider_metrics"))
	}
	// A server that stops answering: transport, and the series go.
	server.Close()
	if got := reason(); got != "transport" {
		t.Fatalf("closed server: %q", got)
	}
}

// The provider credential goes with the scrape only when the connection
// asks for it, as the bearer secret the host already receives.
func TestProviderMetricsCredentialIsOptIn(t *testing.T) {
	server := newModelServer(t)
	s := fixture(t, server.URL+"/v1")
	c := s.config.Load()
	c.Features["provider_metrics_scrape"] = true
	c.Providers[0].MetricsPath = "/metrics"
	s.scrapeProviderMetrics(context.Background())
	c.Providers[0].MetricsCredential = true
	if err := c.ValidateProviderMetrics(); err != nil {
		t.Fatal(err)
	}
	s.scrapeProviderMetrics(context.Background())
	got := server.seen()
	if len(got) != 2 || got[0].Header.Get("Authorization") != "" || got[1].Header.Get("Authorization") != "Bearer upstream-secret" {
		t.Fatalf("authorization headers: %q then %q", got[0].Header.Get("Authorization"), got[1].Header.Get("Authorization"))
	}
	// Without a secret to send, the scrape fails closed instead of going
	// out unauthenticated.
	t.Setenv("TEST_PROVIDER_KEY", "")
	s.scrapeProviderMetrics(context.Background())
	if status := s.providerMetricsStatus(c, "a"); len(server.seen()) != 2 || status == nil || status.Reason != "credential" {
		t.Fatalf("missing secret: requests %d status %+v", len(server.seen()), status)
	}
}

// The admin API shows the path and the scrape state, and the provider write
// accepts and validates both fields.
func TestProviderMetricsAdminView(t *testing.T) {
	server := newModelServer(t)
	s, cookie := adminFixture(t)
	c := s.config.Load()
	c.Providers[0].BaseURL = server.URL + "/v1"
	c.Providers[0].MetricsPath = "/metrics"
	c.Features["provider_metrics_scrape"] = true
	s.scrapeProviderMetrics(context.Background())
	got := adminGet(s, "/api/admin/config", cookie)
	var body struct {
		Providers []struct {
			ID            string `json:"id"`
			MetricsPath   string `json:"metrics_path"`
			MetricsScrape *struct {
				Up     bool `json:"up"`
				Series int  `json:"series"`
			} `json:"metrics_scrape"`
		} `json:"providers"`
	}
	if err := json.Unmarshal(got.Body.Bytes(), &body); err != nil || got.Code != 200 {
		t.Fatal(got.Code, err)
	}
	if len(body.Providers) != 1 || body.Providers[0].MetricsPath != "/metrics" || body.Providers[0].MetricsScrape == nil || !body.Providers[0].MetricsScrape.Up || body.Providers[0].MetricsScrape.Series != 2 {
		t.Fatalf("provider view: %s", got.Body.String())
	}
	if strings.Contains(got.Body.String(), "upstream-secret") {
		t.Fatal("secret in the provider view")
	}
}
