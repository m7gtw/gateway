package gateway

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/realcall"
	"github.com/m7gtw/gateway/internal/store"
)

// TestVertexPriorityPayGoLedger asks for Priority PayGo through
// the gateway on the global endpoint and the us and eu multi-region ones,
// and reads from the ledger the tier each answer was recorded and valued
// at. By default it runs against the stand-in (PostgreSQL through
// GATEWAY_TEST_DATABASE_URL, no cost). A live run (package realcall) sends
// the same calls to real Vertex AI in the Google Cloud project named by
// GATEWAY_TEST_REAL_VERTEX_PROJECT, with the host's Application Default
// Credentials (about 3 input and 2 output tokens per call on
// gemini-3.5-flash-lite); Vertex AI's project and credentials are the
// host's, so it keeps no recording.
func TestVertexPriorityPayGoLedger(t *testing.T) {
	rc := realcall.Start(t, realcall.Plan{PerCallUSD: "0.001"})
	project := "mock-project"
	if rc.Live() {
		if project = os.Getenv("GATEWAY_TEST_REAL_VERTEX_PROJECT"); project == "" {
			t.Fatal("GATEWAY_TEST_REAL_VERTEX_PROJECT must name the Google Cloud project of the live run")
		}
	} else {
		googleADC(t)
	}
	const model = "gemini-3.5-flash-lite"
	db, dbURL := isolatedPostgresStore(t)
	s := fixture(t)
	c := s.base
	// Each connection with its own mode; "standard" keeps priority_paygo
	// off, the control that Google then answers ON_DEMAND.
	connections := []struct{ id, location, mode string }{
		{"global-on", "global", config.PriorityPayGoOn},
		{"us-on", "us", config.PriorityPayGoOn},
		{"eu-on", "eu", config.PriorityPayGoOn},
		{"global-provisioned", "global", config.PriorityPayGoProvisionedFirst},
		{"global-standard", "global", ""},
	}
	c.Models = nil
	for _, conn := range connections {
		base := "https://" + config.VertexLocationHost(conn.location) + "/v1/projects/" + project + "/locations/" + conn.location + "/publishers/google"
		c.Providers = append(c.Providers, config.Provider{ID: conn.id, Protocol: "gemini", BaseURL: base, Auth: &config.ProviderAuth{Type: "gcp_adc"}, PriorityPayGo: conn.mode})
		c.Models = append(c.Models, config.Model{ID: conn.id, Capabilities: []string{"chat"}, Targets: []config.Target{{Provider: conn.id, Model: model}}})
		// Google's prices for the model, read 2026-11-29: global and
		// non-global differ.
		in, out, pin, pout := "0.30", "2.50", "0.54", "4.50"
		if conn.location != "global" {
			in, out, pin, pout = "0.33", "2.75", "0.594", "4.95"
		}
		c.PriceBook = append(c.PriceBook, config.ManualPrice{ProviderID: conn.id, ModelID: model, InputPerMillion: in, OutputPerMillion: out, EffectiveFrom: "2026-01-01T00:00:00Z", SourceURL: "https://cloud.google.com/vertex-ai/generative-ai/pricing", ServiceTiers: map[string]config.ManualTierPrice{"priority": {InputPerMillion: pin, OutputPerMillion: pout}}})
	}
	c.Keys[0].AllowedModels = []string{"*"}
	for _, flag := range []string{"vertex_priority_paygo", "durable_usage", "usage_analytics", "usage_valuation", "manual_price_catalog", "stream_usage"} {
		c.Features[flag] = true
	}
	c.Storage.DatabaseURLEnv = "TEST_PRIORITY_DB"
	t.Setenv("TEST_PRIORITY_DB", dbURL)
	if err := c.Validate(); err != nil {
		t.Fatalf("the real hosts must validate: %v", err)
	}
	s.bg.timing = fastWork
	s.SetStore(db, 0)
	if err := db.EnsureDeclaredTeams(context.Background(), c.Keys); err != nil {
		t.Fatal(err)
	}
	if err := s.RefreshControl(context.Background()); err != nil {
		t.Fatal(err)
	}
	// A recording proxy on loopback in front of each real host, so the run
	// shows what the gateway sent (the priority headers) and what Vertex AI
	// answered (every trafficType). The hosts above were validated first.
	var mu sync.Mutex
	var trail []string
	// served is the tier Google reported on each call, in call order: the
	// last trafficType of the answer.
	var served []string
	// Not live, the same path runs against the stand-in, at no cost.
	var mock *httptest.Server
	if !rc.Live() {
		mock, _ = priorityVertex(t)
	}
	proxies := map[string]string{}
	for _, p := range c.Providers {
		u, _ := url.Parse(p.BaseURL)
		id, origin := p.ID, u.Scheme+"://"+u.Host
		target, _ := url.Parse(origin)
		if mock != nil {
			target, _ = url.Parse(mock.URL)
		}
		proxy := httputil.NewSingleHostReverseProxy(target)
		proxy.Transport = rc
		base := proxy.Director
		proxy.Director = func(r *http.Request) {
			base(r)
			r.Host = target.Host
			// Plain bytes, so the trafficType of a JSON answer is readable.
			r.Header.Set("Accept-Encoding", "identity")
		}
		proxy.ModifyResponse = func(resp *http.Response) error {
			raw, err := io.ReadAll(resp.Body)
			resp.Body.Close()
			if err != nil {
				return err
			}
			resp.Body = io.NopCloser(bytes.NewReader(raw))
			traffic := regexp.MustCompile(`"trafficType":\s*"([A-Z_]+)"`).FindAllStringSubmatch(string(raw), -1)
			var types []string
			for _, m := range traffic {
				types = append(types, m[1])
			}
			mu.Lock()
			last := ""
			if len(types) > 0 {
				last = geminiTrafficTiers[types[len(types)-1]]
			}
			served = append(served, last)
			trail = append(trail, id+" "+resp.Request.URL.Path[strings.LastIndex(resp.Request.URL.Path, ":"):]+" sent request-type="+strconv.Quote(resp.Request.Header.Get(vertexRequestTypeHeader))+" shared-request-type="+strconv.Quote(resp.Request.Header.Get(vertexSharedRequestTypeHeader))+" -> "+strconv.Itoa(resp.StatusCode)+" trafficType="+strings.Join(types, ","))
			mu.Unlock()
			return nil
		}
		srv := httptest.NewServer(proxy)
		t.Cleanup(srv.Close)
		proxies[id] = srv.URL + strings.TrimPrefix(p.BaseURL, origin)
	}
	editLiveConfig(s, func(c *config.Config) {
		for i := range c.Providers {
			c.Providers[i].BaseURL = proxies[c.Providers[i].ID]
		}
	})
	conn := reviewQuotaConnection(t, dbURL)
	body := func(alias string, stream bool) string {
		b := `{"model":"` + alias + `","max_tokens":8,"messages":[{"role":"user","content":"Reply OK."}]`
		if stream {
			b += `,"stream":true,"stream_options":{"include_usage":true}`
		}
		return b + `}`
	}
	runs := []struct {
		alias  string
		stream bool
	}{{"global-on", false}, {"global-on", true}, {"us-on", false}, {"us-on", true}, {"eu-on", false}, {"global-provisioned", false}, {"global-standard", false}, {"global-standard", true}}
	for _, run := range runs {
		got := chatJSON(s, body(run.alias, run.stream))
		if got.Code != 200 {
			t.Errorf("%s stream=%v: %d %s", run.alias, run.stream, got.Code, got.Body.String())
		}
	}
	// The ledger: one usage event per call, with the tier the answer
	// reported and its valuation.
	deadline := time.Now().Add(30 * time.Second)
	var rows []store.UsageEvent
	for time.Now().Before(deadline) {
		rows = nil
		r, err := conn.Query(context.Background(), `SELECT e.provider,COALESCE(e.service_tier,''),e.input_tokens,e.output_tokens,COALESCE(v.state,''),COALESCE(v.amount_usd::text,''),COALESCE(v.reason,'') FROM gateway_usage_events e LEFT JOIN gateway_usage_valuations v ON v.usage_id=e.id ORDER BY e.occurred_at`)
		if err != nil {
			t.Fatal(err)
		}
		var lines []string
		for r.Next() {
			var provider, tier, state, amount, reason string
			var in, out int64
			_ = r.Scan(&provider, &tier, &in, &out, &state, &amount, &reason)
			rows = append(rows, store.UsageEvent{Provider: provider, ServiceTier: tier, ErrorCode: state})
			lines = append(lines, provider+" tier="+tier+" in="+strconv.FormatInt(in, 10)+" out="+strconv.FormatInt(out, 10)+" valuation="+state+" usd="+amount+" reason="+reason)
		}
		r.Close()
		if len(rows) >= len(runs) {
			mu.Lock()
			t.Logf("wire:\n%s", strings.Join(trail, "\n"))
			mu.Unlock()
			t.Logf("ledger:\n%s", strings.Join(lines, "\n"))
			break
		}
		time.Sleep(time.Second)
	}
	if len(rows) != len(runs) {
		t.Fatalf("%d usage events for %d calls", len(rows), len(runs))
	}
	// Google may serve a priority request at the standard tier
	// (ON_DEMAND, "downgraded" in its documentation): each answer is
	// recorded and valued at the tier it reports, and the control without
	// priority_paygo is never served at priority.
	priority := 0
	for i, e := range rows {
		if i >= len(served) {
			break
		}
		if e.ServiceTier != served[i] || e.ErrorCode != "known" {
			t.Errorf("call %d (%s): recorded at %q (valuation %s), served at %q", i, e.Provider, e.ServiceTier, e.ErrorCode, served[i])
		}
		if e.Provider == "global-standard" && served[i] != "" {
			t.Errorf("the control was served at %q", served[i])
		}
		if served[i] == "priority" {
			priority++
		}
	}
	t.Logf("%d of %d priority requests served at priority", priority, len(rows)-2)
	if priority == 0 {
		t.Error("no request was served at priority")
	}
}
