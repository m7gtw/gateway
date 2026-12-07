package gateway

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/bench"
)

// The load profile is an open-model run through the real handler, a real
// listener and PostgreSQL, against the simulated provider: arrivals on a
// fixed schedule (steady, a ramp, a spike of four times the steady rate, the
// steady rate again), latency counted from the scheduled send time.
//
// What it guards is behaviour, not speed: every request of the schedule is
// answered, the spike leaves no queue behind (the stage after it is back
// under its bound), and the gateway ends with the goroutines it started
// with. The rates are far below what the gateway serves (thousands per
// second on four cores) and the latency bounds are whole seconds, so a
// loaded machine passes and a stall, a lost request or a leak does not.
//
// It takes about 100 seconds and shares the machine with nothing else that
// is timed, so it runs alone: scripts/quality-gate.sh full and release set
// GATEWAY_LOAD_PROFILE=1 and run only this test; the ordinary Go rounds
// leave it out.
func TestLoadProfileOpenModelPostgres(t *testing.T) {
	if os.Getenv("GATEWAY_LOAD_PROFILE") != "1" {
		t.Skip("the load profile runs alone in the full and release gates (GATEWAY_LOAD_PROFILE=1)")
	}
	provider := httptest.NewServer(bench.MockHandler(bench.MockOptions{Tokens: 16}))
	defer provider.Close()
	db, databaseURL := isolatedPostgresStore(t)
	s := fixture(t, provider.URL+"/v1")
	s.SetStore(db, 0)
	// Per-request persistence, as a production configuration has it.
	c := s.config.Load()
	t.Setenv("TEST_LOAD_PROFILE_DATABASE_URL", databaseURL)
	c.Storage.DatabaseURLEnv = "TEST_LOAD_PROFILE_DATABASE_URL"
	c.Features["usage_analytics"] = true
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	gateway := httptest.NewServer(s.Handler())
	defer gateway.Close()
	t.Setenv("LOAD_PROFILE_KEY", testToken)

	goroutines := func() int {
		resp, err := http.Get(gateway.URL + "/metrics")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body := make([]byte, 4<<20)
		n, _ := resp.Body.Read(body)
		for n < len(body) {
			m, err := resp.Body.Read(body[n:])
			n += m
			if err != nil {
				break
			}
		}
		match := regexp.MustCompile(`(?m)^gateway_go_goroutines (\d+)$`).FindSubmatch(body[:n])
		if match == nil {
			t.Fatal("/metrics has no gateway_go_goroutines")
		}
		v, _ := strconv.Atoi(string(match[1]))
		return v
	}
	seconds := func(n int) bench.Duration { return bench.Duration(time.Duration(n) * time.Second) }
	limit := func(v float64) *float64 { return &v }
	target := bench.Target{Name: "gateway", BaseURL: gateway.URL + "/v1", Model: "public", KeyEnv: "LOAD_PROFILE_KEY"}
	options := bench.LoadOptions{
		Stages: []bench.Stage{
			{Name: "warmup", Duration: seconds(5), Rate: 10, Warmup: true},
			{Name: "steady", Duration: seconds(30), Rate: 25},
			{Name: "ramp", Duration: seconds(20), Rate: 50, Ramp: true},
			{Name: "spike", Duration: seconds(10), Rate: 100},
			{Name: "after the spike", Duration: seconds(30), Rate: 25, Thresholds: &bench.Thresholds{P50MS: limit(1000), P99MS: limit(3000), ErrorRate: limit(0)}},
		},
		MaxTokens: 16, Prompt: "load profile", Timeout: seconds(20),
		Sample:     &bench.SampleOptions{MetricsURL: gateway.URL + "/metrics", Interval: seconds(2)},
		Thresholds: bench.Thresholds{P50MS: limit(2000), P99MS: limit(10000), ErrorRate: limit(0), MaxGoroutines: limit(5000)},
	}
	// One request first, so the goroutines counted before the run include
	// the connections and workers a first request starts.
	if _, err := bench.RunLoad(context.Background(), target, bench.LoadOptions{Stages: []bench.Stage{{Duration: seconds(1), Rate: 2}}, MaxTokens: 16, Prompt: "load profile"}, nil); err != nil {
		t.Fatal(err)
	}
	before := goroutines()
	report, err := bench.RunLoad(context.Background(), target, options, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Log("\n" + report.Markdown())
	if !report.Passed {
		t.Fatalf("the load profile failed its thresholds: %v", report.Failures)
	}
	// 25×30 + (25+50)/2×20 + 100×10 + 25×30 arrivals, all answered.
	if report.Total.Scheduled != 3250 || report.Total.Succeeded != 3250 {
		t.Fatalf("scheduled %d, answered %d, want 3250 of each", report.Total.Scheduled, report.Total.Succeeded)
	}
	// Every answer left its usage record in PostgreSQL (the warmup and the two requests
	// before the run included): the run measured the persisting path.
	conn, err := pgx.Connect(context.Background(), databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	recorded := func() (n int) {
		if err := conn.QueryRow(context.Background(), `SELECT count(*) FROM gateway_usage_events`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	waitUntil(t, "the 3,302 usage records", 30*time.Second, func() bool { return recorded() >= 3302 })
	if n := recorded(); n != 3302 {
		t.Fatalf("usage records in PostgreSQL: %d, want 3302", n)
	}
	// Idle connections close and deferred writers drain; what stays above
	// the start after that is a leak. The slack is the keep-alive
	// connections the last stage left open (two goroutines each).
	waitUntil(t, "the goroutines of the run to end", 30*time.Second, func() bool { return goroutines() <= before+100 })
	after := goroutines()
	t.Logf("goroutines: %d before, %d after, %.0f at the peak", before, after, report.Resources.Series["goroutines"].Max)
}
