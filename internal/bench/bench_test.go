package bench

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func server(t *testing.T, delay time.Duration, failEvery int64) *httptest.Server {
	var n atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer k" {
			w.WriteHeader(401)
			return
		}
		if failEvery > 0 && n.Add(1)%failEvery == 0 {
			w.WriteHeader(500)
			return
		}
		time.Sleep(delay)
		if strings.Contains(readAll(r), `"stream":true`) {
			w.Header().Set("Content-Type", "text/event-stream")
			for _, d := range []string{"Hel", "lo"} {
				w.Write([]byte(`data: {"choices":[{"delta":{"content":"` + d + `"}}]}` + "\n\n"))
				w.(http.Flusher).Flush()
				time.Sleep(delay)
			}
			w.Write([]byte("data: {\"choices\":[],\"usage\":{\"completion_tokens\":2}}\n\ndata: [DONE]\n\n"))
			return
		}
		w.Write([]byte(`{"choices":[{"message":{"content":"Hello"}}],"usage":{"completion_tokens":2}}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func readAll(r *http.Request) string {
	b := new(strings.Builder)
	buf := make([]byte, 4096)
	for {
		n, err := r.Body.Read(buf)
		b.Write(buf[:n])
		if err != nil {
			return b.String()
		}
	}
}

func TestRunComparesTargetsWithPercentilesAndOverhead(t *testing.T) {
	t.Setenv("BENCH_KEY", "k")
	fast, slow, flaky := server(t, 5*time.Millisecond, 0), server(t, 25*time.Millisecond, 0), server(t, 5*time.Millisecond, 4)
	targets := []Target{{Name: "direct", BaseURL: fast.URL, Model: "m", KeyEnv: "BENCH_KEY"}, {Name: "gateway", BaseURL: slow.URL, Model: "m", KeyEnv: "BENCH_KEY"}, {Name: "flaky", BaseURL: flaky.URL, Model: "m", KeyEnv: "BENCH_KEY"}}
	r, err := Run(context.Background(), targets, Options{Requests: 40, Concurrency: 4, Rounds: 4, MaxTokens: 5, Prompt: "hi", Baseline: "direct"})
	if err != nil {
		t.Fatal(err)
	}
	direct, gateway, flakyStats := r.Results[0], r.Results[1], r.Results[2]
	if direct.Requests != 40 || direct.Errors != 0 || direct.LatencyMS["p50"] < 5 || direct.LatencyMS["p99"] < direct.LatencyMS["p50"] || direct.LatencyMS["p95"] < direct.LatencyMS["p70"] {
		t.Fatalf("direct %+v", direct)
	}
	if gateway.OverheadP50MS == nil || *gateway.OverheadP50MS < 15 || direct.OverheadP50MS != nil {
		t.Fatalf("overhead %+v", gateway.OverheadP50MS)
	}
	if flakyStats.Errors != 10 || flakyStats.ErrorRate != 0.25 {
		t.Fatalf("errors %+v", flakyStats)
	}
	if direct.OutputTokensSec <= 0 || direct.RequestsPerSec <= 0 {
		t.Fatalf("throughput %+v", direct)
	}
	stream, err := Run(context.Background(), targets[:1], Options{Requests: 8, Concurrency: 2, Rounds: 1, MaxTokens: 5, Prompt: "hi", Stream: true})
	if err != nil || stream.Results[0].TTFTMS["p50"] < 5 || stream.Results[0].TTFTMS["p50"] >= stream.Results[0].LatencyMS["p50"] {
		t.Fatalf("ttft %+v %v", stream.Results, err)
	}
	if !strings.Contains(r.Markdown(), "| gateway |") {
		t.Fatal(r.Markdown())
	}
	if _, err := Run(context.Background(), targets, Options{Requests: 0}); err == nil {
		t.Fatal("invalid options accepted")
	}
}

func TestPercentileNearestRank(t *testing.T) {
	var d []time.Duration
	for i := 1; i <= 100; i++ {
		d = append(d, time.Duration(i)*time.Millisecond)
	}
	for p, want := range map[float64]float64{50: 50, 70: 70, 90: 90, 95: 95, 99: 99} {
		if got := percentile(d, p); got != want {
			t.Errorf("p%.0f = %v", p, got)
		}
	}
}
