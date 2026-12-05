package bench

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// The simulated provider must honor its timing, or a "fair" run behind it
// measures nothing: TTFT at least the configured wait, total at least
// TTFT + (tokens-1) intervals, and usage reported in both modes.
func TestMockHonorsTimingAndUsage(t *testing.T) {
	srv := httptest.NewServer(MockHandler(MockOptions{TTFT: 40 * time.Millisecond, Interval: 5 * time.Millisecond, Tokens: 6}))
	defer srv.Close()
	for _, stream := range []bool{false, true} {
		r, err := Run(context.Background(), []Target{{Name: "mock", BaseURL: srv.URL + "/v1", Model: "m"}},
			Options{Requests: 4, Concurrency: 2, Rounds: 1, MaxTokens: 6, Prompt: "x", Stream: stream})
		if err != nil {
			t.Fatal(err)
		}
		st := r.Results[0]
		if st.Errors != 0 || st.OutputTokensSec == 0 {
			t.Fatalf("stream=%t: %+v", stream, st)
		}
		if st.LatencyMS["p50"] < 65 {
			t.Fatalf("stream=%t: latency %.1f ms below 40+5*5", stream, st.LatencyMS["p50"])
		}
		if stream && (st.TTFTMS["p50"] < 40 || st.TTFTMS["p50"] > st.LatencyMS["p50"]-20) {
			t.Fatalf("ttft %.1f ms vs latency %.1f ms", st.TTFTMS["p50"], st.LatencyMS["p50"])
		}
	}
}

func TestMockTimingFromModelName(t *testing.T) {
	srv := httptest.NewServer(MockHandler(MockOptions{Tokens: 4}))
	defer srv.Close()
	for model, floor := range map[string]float64{"m": 0, "m@60ms,10ms": 90, "m@bad": 0} {
		r, _ := Run(context.Background(), []Target{{Name: model, BaseURL: srv.URL + "/v1", Model: model}},
			Options{Requests: 2, Concurrency: 1, Rounds: 1, MaxTokens: 4, Prompt: "x", Stream: true})
		st := r.Results[0]
		if st.Errors != 0 || st.LatencyMS["p50"] < floor || (floor == 0 && st.LatencyMS["p50"] > 30) {
			t.Fatalf("%s: latency %.1f ms, floor %.0f", model, st.LatencyMS["p50"], floor)
		}
	}
}

// A fake Docker API on a unix socket: CPU grows 2ms per stats call that
// follows a request, memory peaks in the middle. The meter must report CPU
// per successful request and the peak, not the last sample.
func TestContainerMeterReadsCPUAndPeakMemory(t *testing.T) {
	// Short path: macOS caps unix socket paths at 104 bytes, and t.TempDir()
	// under $TMPDIR exceeds it. A skip here would pass without testing.
	dir, err := os.MkdirTemp("/tmp", "gwb")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	socket := filepath.Join(dir, "d.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal("unix socket:", err)
	}
	var calls atomic.Int64
	api := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/containers/gw/stats" {
			w.WriteHeader(404)
			return
		}
		n := calls.Add(1)
		var s dockerStats
		s.CPU.Usage.Total = uint64(n) * uint64(time.Second)
		s.Memory.Usage = 100 << 20
		if n == 2 {
			s.Memory.Usage = 300 << 20
		}
		s.Memory.Stats = map[string]uint64{"inactive_file": 50 << 20}
		_ = json.NewEncoder(w).Encode(s)
	})}
	go api.Serve(ln)
	defer api.Close()
	t.Setenv("DOCKER_HOST", "unix://"+socket)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(600 * time.Millisecond) // > one 250ms sampler tick
		w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}],"usage":{"completion_tokens":1}}`))
	}))
	defer up.Close()
	r, err := Run(context.Background(), []Target{{Name: "gw", BaseURL: up.URL, Model: "m", Container: "gw"}},
		Options{Requests: 2, Concurrency: 2, Rounds: 1, MaxTokens: 1, Prompt: "x"})
	if err != nil {
		t.Fatal(err)
	}
	st := r.Results[0]
	if st.ResourceError != "" || st.CPUMSPerRequest == nil {
		t.Fatalf("%+v", st)
	}
	total := float64(calls.Load()-1) * 1000 // first call is the "before" read
	if *st.CPUMSPerRequest != total/2 {
		t.Fatalf("cpu per request %.1f, want %.1f", *st.CPUMSPerRequest, total/2)
	}
	if *st.PeakMemoryMB != 250 {
		t.Fatalf("peak %.1f MB, want 250 (300 minus 50 of cache)", *st.PeakMemoryMB)
	}
	// A container that does not exist is reported, never silently zero.
	r, _ = Run(context.Background(), []Target{{Name: "x", BaseURL: up.URL, Model: "m", Container: "missing"}},
		Options{Requests: 1, Concurrency: 1, Rounds: 1, MaxTokens: 1, Prompt: "x"})
	if r.Results[0].ResourceError == "" || r.Results[0].CPUMSPerRequest != nil {
		t.Fatalf("missing container: %+v", r.Results[0])
	}
}

func TestTargetHeadersAreSent(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Route-Provider") != "openai" {
			w.WriteHeader(400)
			return
		}
		w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}],"usage":{"completion_tokens":1}}`))
	}))
	defer srv.Close()
	r, _ := Run(context.Background(), []Target{{Name: "p", BaseURL: srv.URL, Model: "m", Headers: map[string]string{"x-route-provider": "openai"}}},
		Options{Requests: 2, Concurrency: 1, Rounds: 1, MaxTokens: 1, Prompt: "x"})
	if r.Results[0].Errors != 0 {
		t.Fatalf("%+v", r.Results[0])
	}
}

func TestMarkdownShowsResourceErrors(t *testing.T) {
	r := Report{Results: []Stats{{Target: "gw", LatencyMS: map[string]float64{}, ResourceError: "dial unix: no such file"}}}
	r.Results[0].ErrorKinds = map[string]int{"status 503": 2}
	if !strings.Contains(r.Markdown(), "| error | error |") || !strings.Contains(r.Markdown(), "gw: 2 × status 503") {
		t.Fatalf("resource error hidden:\n%s", r.Markdown())
	}
}
