// Package loadprobe runs a bounded local load experiment against a synthetic provider.
// It cannot accept an external provider URL or credentials.
package loadprobe

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/gateway"
)

type Options struct {
	Requests               int           `json:"requests"`
	Concurrency            int           `json:"concurrency"`
	StreamPercent          int           `json:"stream_percent"`
	PayloadBytes           int           `json:"payload_bytes"`
	DestinationConcurrency int           `json:"destination_concurrency"`
	FailureEvery           int           `json:"failure_every"`
	ProviderDelay          time.Duration `json:"provider_delay_ns"`
}

func (o Options) Validate() error {
	if o.Requests < 1 || o.Requests > 10000 || o.Concurrency < 1 || o.Concurrency > 32 || o.StreamPercent < 0 || o.StreamPercent > 100 || o.PayloadBytes < 1 || o.PayloadBytes > 64<<10 || o.DestinationConcurrency < 1 || o.DestinationConcurrency > 32 || o.FailureEvery < 0 || o.FailureEvery > 10000 || o.ProviderDelay < 0 || o.ProviderDelay > time.Second {
		return errors.New("probe options exceed bounded requests/concurrency/payload/provider limits")
	}
	return nil
}

type Report struct {
	Options                Options     `json:"options"`
	GeneratedAt            time.Time   `json:"generated_at"`
	Scope                  string      `json:"scope"`
	GoVersion              string      `json:"go_version"`
	OS                     string      `json:"os"`
	Arch                   string      `json:"arch"`
	CPUs                   int         `json:"cpus"`
	Requested              int         `json:"requested"`
	Completed              int         `json:"completed"`
	Concurrency            int         `json:"concurrency"`
	StreamRequests         int         `json:"stream_requests"`
	JSONRequests           int         `json:"json_requests"`
	DurationMS             float64     `json:"duration_ms"`
	RequestsPerSecond      float64     `json:"requests_per_second"`
	Statuses               map[int]int `json:"statuses"`
	Errors                 int         `json:"errors"`
	BytesRead              int64       `json:"bytes_read"`
	P50MS                  float64     `json:"p50_ms"`
	P95MS                  float64     `json:"p95_ms"`
	P99MS                  float64     `json:"p99_ms"`
	MaxMS                  float64     `json:"max_ms"`
	HeapBefore             uint64      `json:"heap_before_bytes"`
	HeapAfterGC            uint64      `json:"heap_after_forced_gc_bytes"`
	PeakSampledHeap        uint64      `json:"peak_sampled_heap_bytes"`
	AllocatedBytes         uint64      `json:"allocated_bytes"`
	GCCount                uint32      `json:"gc_count_during_run"`
	GCPauseMS              float64     `json:"gc_pause_ms_during_run"`
	GoroutinesBefore       int         `json:"goroutines_before"`
	GoroutinesAfter        int         `json:"goroutines_after_cleanup"`
	PeakSampledGoroutines  uint64      `json:"peak_sampled_goroutines"`
	ProviderCalls          int64       `json:"provider_calls"`
	DestinationConcurrency int         `json:"destination_concurrency"`
	FailureEvery           int         `json:"failure_every"`
}

func percentile(sorted []time.Duration, p int) float64 {
	if len(sorted) == 0 {
		return 0
	}
	index := (len(sorted)*p+99)/100 - 1
	if index < 0 {
		index = 0
	}
	return float64(sorted[index].Microseconds()) / 1000
}
func updateMax(target *atomic.Uint64, value uint64) {
	for old := target.Load(); value > old; old = target.Load() {
		if target.CompareAndSwap(old, value) {
			return
		}
	}
}

func Run(parent context.Context, options Options) (Report, error) {
	report := Report{Options: options, GeneratedAt: time.Now().UTC(), Scope: "local process with loopback synthetic provider; no production capacity claim", GoVersion: runtime.Version(), OS: runtime.GOOS, Arch: runtime.GOARCH, CPUs: runtime.NumCPU(), Requested: options.Requests, Concurrency: options.Concurrency, DestinationConcurrency: options.DestinationConcurrency, FailureEvery: options.FailureEvery, Statuses: map[int]int{}}
	if err := options.Validate(); err != nil {
		return report, err
	}
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	var before runtime.MemStats
	runtime.ReadMemStats(&before)
	report.HeapBefore = before.HeapAlloc
	report.GoroutinesBefore = runtime.NumGoroutine()
	var providerCalls atomic.Int64
	pause := func(ctx context.Context) bool {
		if options.ProviderDelay == 0 {
			return true
		}
		timer := time.NewTimer(options.ProviderDelay)
		defer timer.Stop()
		select {
		case <-timer.C:
			return true
		case <-ctx.Done():
			return false
		}
	}
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		call := providerCalls.Add(1)
		if !pause(r.Context()) {
			return
		}
		if options.FailureEvery > 0 && call%int64(options.FailureEvery) == 0 {
			w.WriteHeader(503)
			_, _ = io.WriteString(w, `{"error":"synthetic outage"}`)
			return
		}
		var body struct {
			Stream bool `json:"stream"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 128<<10)).Decode(&body)
		if body.Stream {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"synthetic\"}}]}\n\n")
			w.(http.Flusher).Flush()
			if !pause(r.Context()) {
				return
			}
			_, _ = io.WriteString(w, "data: [DONE]\n\n")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"synthetic"}}],"usage":{"prompt_tokens":8,"completion_tokens":2}}`)
	}))
	defer provider.Close()
	token := "gw_synthetic_load_probe_token_never_a_real_credential"
	digest := sha256.Sum256([]byte(token))
	c := &config.Config{
		Version:   1,
		Features:  map[string]bool{"chat_completions": true, "destination_limits": true, "manual_price_catalog": true},
		Providers: []config.Provider{{ID: "synthetic", Protocol: "openai", BaseURL: provider.URL, APIKey: "synthetic-upstream-not-a-real-key"}},
		Keys:      []config.Key{{ID: "probe", Team: "probe", Principal: "synthetic-probe", Kind: "service_account", SHA256: hex.EncodeToString(digest[:]), AllowedModels: []string{"probe"}, Scopes: []string{"route:chat"}}},
		Models: []config.Model{{ID: "probe", Targets: []config.Target{{
			Provider: "synthetic", Model: "synthetic-model",
			Admission: &config.TargetAdmission{MaxConcurrency: options.DestinationConcurrency, QueueCapacity: options.Concurrency, QueueTimeout: "5s"},
		}}}},
		PriceBook: []config.ManualPrice{{
			ProviderID: "synthetic", ModelID: "synthetic-model", InputPerMillion: "1", OutputPerMillion: "2",
			EffectiveFrom: "2000-01-01T00:00:00Z", SourceURL: "https://example.test/pricing",
		}},
	}
	if err := c.Validate(); err != nil {
		return report, fmt.Errorf("synthetic config: %w", err)
	}
	gw := gateway.New(c, slog.New(slog.NewTextHandler(io.Discard, nil)))
	defer gw.CloseIdleConnections()
	local := httptest.NewServer(gw.Handler())
	defer local.Close()
	transport := &http.Transport{MaxIdleConns: options.Concurrency, MaxIdleConnsPerHost: options.Concurrency, ResponseHeaderTimeout: 5 * time.Second}
	client := &http.Client{Transport: transport, Timeout: 8 * time.Second}
	defer transport.CloseIdleConnections()
	var peakHeap, peakGoroutines atomic.Uint64
	peakHeap.Store(before.HeapAlloc)
	peakGoroutines.Store(uint64(report.GoroutinesBefore)) // #nosec G115 -- goroutine count is non-negative
	sampleStop := make(chan struct{})
	sampleDone := make(chan struct{})
	go func() {
		defer close(sampleDone)
		ticker := time.NewTicker(10 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				var memory runtime.MemStats
				runtime.ReadMemStats(&memory)
				updateMax(&peakHeap, memory.HeapAlloc)
				updateMax(&peakGoroutines, uint64(runtime.NumGoroutine())) // #nosec G115 -- goroutine count is non-negative
			case <-sampleStop:
				return
			}
		}
	}()
	var mutex sync.Mutex
	latencies := make([]time.Duration, 0, options.Requests)
	jobs := make(chan int)
	var workers sync.WaitGroup
	started := time.Now()
	for i := 0; i < options.Concurrency; i++ {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for index := range jobs {
				stream := (index*37)%100 < options.StreamPercent
				payload, _ := json.Marshal(map[string]any{"model": "probe", "stream": stream, "messages": []map[string]string{{"role": "user", "content": strings.Repeat("x", options.PayloadBytes)}}})
				begin := time.Now()
				req, err := http.NewRequestWithContext(ctx, "POST", local.URL+"/v1/chat/completions", bytes.NewReader(payload))
				if err == nil {
					req.Header.Set("Authorization", "Bearer "+token)
					req.Header.Set("Content-Type", "application/json")
					req.Header.Set("X-Request-Id", fmt.Sprintf("synthetic-probe-%d", index))
				}
				var status int
				var count int64
				if err == nil {
					var response *http.Response
					response, err = client.Do(req)
					if err == nil {
						status = response.StatusCode
						count, err = io.Copy(io.Discard, io.LimitReader(response.Body, (64<<10)+1))
						_ = response.Body.Close()
						if count > 64<<10 {
							err = errors.New("synthetic response limit exceeded")
						}
					}
				}
				elapsed := time.Since(begin)
				mutex.Lock()
				report.Completed++
				if stream {
					report.StreamRequests++
				} else {
					report.JSONRequests++
				}
				if err != nil {
					report.Errors++
				}
				if status != 0 {
					report.Statuses[status]++
				}
				report.BytesRead += count
				latencies = append(latencies, elapsed)
				mutex.Unlock()
			}
		}()
	}
submit:
	for index := 0; index < options.Requests; index++ {
		select {
		case jobs <- index:
		case <-ctx.Done():
			break submit
		}
	}
	close(jobs)
	workers.Wait()
	elapsed := time.Since(started)
	close(sampleStop)
	<-sampleDone
	var after runtime.MemStats
	runtime.ReadMemStats(&after)
	report.DurationMS = float64(elapsed.Microseconds()) / 1000
	report.RequestsPerSecond = float64(report.Completed) / elapsed.Seconds()
	sort.Slice(latencies, func(i, j int) bool { return latencies[i] < latencies[j] })
	report.P50MS = percentile(latencies, 50)
	report.P95MS = percentile(latencies, 95)
	report.P99MS = percentile(latencies, 99)
	report.MaxMS = percentile(latencies, 100)
	report.AllocatedBytes = after.TotalAlloc - before.TotalAlloc
	report.GCCount = after.NumGC - before.NumGC
	report.GCPauseMS = float64(after.PauseTotalNs-before.PauseTotalNs) / float64(time.Millisecond)
	report.PeakSampledHeap = peakHeap.Load()
	report.PeakSampledGoroutines = peakGoroutines.Load()
	report.ProviderCalls = providerCalls.Load()
	transport.CloseIdleConnections()
	gw.CloseIdleConnections()
	local.Close()
	provider.Close()
	runtime.GC()
	runtime.ReadMemStats(&after)
	report.HeapAfterGC = after.HeapAlloc
	report.GoroutinesAfter = runtime.NumGoroutine()
	return report, ctx.Err()
}
