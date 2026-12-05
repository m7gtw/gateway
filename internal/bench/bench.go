// Package bench compares OpenAI-compatible endpoints under the same load:
// this gateway, other gateways and the
// provider called directly. Targets run in alternating rounds so drift in
// the provider (load, cache, network) spreads over all of them. A target
// speaks Chat Completions, Responses or Anthropic Messages (dialect.go).
package bench

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/m7gtw/gateway/internal/cloudauth"
)

type Target struct {
	Name    string `json:"name"`
	BaseURL string `json:"base_url"`
	Model   string `json:"model"`
	// KeyEnv names the variable with the bearer key; keys never sit in files.
	KeyEnv string `json:"key_env"`
	// Header overrides Authorization (Azure: api-key).
	Header string `json:"header,omitempty"`
	// Headers are fixed, non-secret routing headers some gateways need
	// to pick the upstream.
	Headers map[string]string `json:"headers,omitempty"`
	// AWSSigV4 signs each request like the gateway does, so Bedrock can be
	// the direct baseline without an API key: credentials come from the
	// environment, IRSA, the container or the AWS CLI session.
	AWSSigV4 *AWSSigV4 `json:"aws_sigv4,omitempty"`
	// HTTP1 forces HTTP/1.1 for this target, to match how a gateway talks
	// to the same provider (Google measured faster on HTTP/1.1).
	HTTP1 bool `json:"http1,omitempty"`
	// Container, when set, adds CPU per request and peak memory read from
	// the Docker API for that container (see docker.go).
	Container string `json:"container,omitempty"`
	// API is the client dialect: chat (default), responses or messages.
	API string `json:"api,omitempty"`
	// Baseline names the target this one's overhead is measured against,
	// in place of options.baseline: a Messages route is compared with the
	// provider called in Messages, not in Chat Completions.
	Baseline string `json:"baseline,omitempty"`
}

type AWSSigV4 struct {
	Region     string `json:"region"`
	Credential string `json:"credential,omitempty"`
	Profile    string `json:"profile,omitempty"`
}

// signer returns a request signer for the target, or nil.
func (t Target) signer() func(*http.Request, []byte) error {
	if t.AWSSigV4 == nil {
		return nil
	}
	source := cloudauth.NewAWS(t.AWSSigV4.Credential, t.AWSSigV4.Region, t.AWSSigV4.Profile, cloudauth.Env{})
	return func(req *http.Request, body []byte) error {
		creds, err := source.Credentials(req.Context())
		if err != nil {
			return err
		}
		cloudauth.SignV4(req, body, creds, t.AWSSigV4.Region, "bedrock", time.Now())
		return nil
	}
}

type Options struct {
	Requests    int    `json:"requests"`
	Concurrency int    `json:"concurrency"`
	Rounds      int    `json:"rounds"`
	Warmup      int    `json:"warmup"`
	Stream      bool   `json:"stream"`
	MaxTokens   int    `json:"max_tokens"`
	Prompt      string `json:"prompt"`
	Baseline    string `json:"baseline,omitempty"`
}

type sample struct {
	latency, ttft time.Duration
	tokens        int
	ok            bool
	failure       string
}

type Stats struct {
	Target          string             `json:"target"`
	Requests        int                `json:"requests"`
	Errors          int                `json:"errors"`
	ErrorKinds      map[string]int     `json:"error_kinds,omitempty"`
	ErrorRate       float64            `json:"error_rate"`
	LatencyMS       map[string]float64 `json:"latency_ms"`
	TTFTMS          map[string]float64 `json:"ttft_ms,omitempty"`
	RequestsPerSec  float64            `json:"requests_per_second"`
	OutputTokensSec float64            `json:"output_tokens_per_second"`
	// OverheadP50MS is the median latency above the baseline target.
	OverheadP50MS *float64 `json:"overhead_p50_ms,omitempty"`
	// CPUMSPerRequest is container CPU time over successful requests;
	// PeakMemoryMB the largest working set seen while the rounds ran.
	CPUMSPerRequest *float64 `json:"cpu_ms_per_request,omitempty"`
	PeakMemoryMB    *float64 `json:"peak_memory_mb,omitempty"`
	ResourceError   string   `json:"resource_error,omitempty"`
}

type Report struct {
	GeneratedAt time.Time `json:"generated_at"`
	Options     Options   `json:"options"`
	Results     []Stats   `json:"results"`
}

var percentiles = []float64{50, 70, 90, 95, 99}

func (o Options) Validate() error {
	if o.Requests < 1 || o.Requests > 100000 || o.Concurrency < 1 || o.Concurrency > 512 || o.Rounds < 1 || o.Rounds > o.Requests || o.MaxTokens < 1 || o.Prompt == "" {
		return errors.New("requests 1-100000, concurrency 1-512, rounds 1-requests, max_tokens and prompt are required")
	}
	return nil
}

// percentile uses nearest rank over sorted durations.
func percentile(sorted []time.Duration, p float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	rank := int(math.Ceil(p/100*float64(len(sorted)))) - 1
	rank = max(0, min(rank, len(sorted)-1))
	return float64(sorted[rank].Microseconds()) / 1000
}

func one(ctx context.Context, client *http.Client, t Target, o Options, sign func(*http.Request, []byte) error) sample {
	path, body := request(t, o)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(t.BaseURL, "/")+path, bytes.NewReader(body))
	if err != nil {
		return sample{}
	}
	req.Header.Set("Content-Type", "application/json")
	if t.api() == APIMessages {
		// The version every Messages client sends; a target header can
		// replace it.
		req.Header.Set("anthropic-version", "2023-06-01")
	}
	for k, v := range t.Headers {
		req.Header.Set(k, v)
	}
	// Replay on a keep-alive connection the server already closed, so the
	// baseline is not penalized for a client-side race (header not sent).
	req.Header["X-Idempotency-Key"] = nil
	if sign != nil {
		if err := sign(req, body); err != nil {
			return sample{failure: "sign: " + err.Error()}
		}
	} else if key := os.Getenv(t.KeyEnv); key != "" {
		if t.Header != "" {
			req.Header.Set(t.Header, key)
		} else {
			req.Header.Set("Authorization", "Bearer "+key)
		}
	}
	start := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		return sample{latency: time.Since(start), failure: "transport: " + err.Error()}
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		// Drained so the connection is reused, as for a success.
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
		return sample{latency: time.Since(start), failure: fmt.Sprintf("status %d", resp.StatusCode)}
	}
	if !o.Stream {
		tokens, failure := readJSON(t.api(), resp.Body)
		return sample{latency: time.Since(start), tokens: tokens, ok: failure == "", failure: failure}
	}
	res := readStream(t.api(), resp.Body, start)
	return sample{latency: time.Since(start), ttft: res.ttft, tokens: res.tokens, ok: res.failure == "", failure: res.failure}
}

// Run measures every target. Each round runs requests/rounds calls per
// target, targets in rotating order.
func Run(ctx context.Context, targets []Target, o Options) (Report, error) {
	if err := o.Validate(); err != nil || len(targets) == 0 {
		return Report{}, errors.Join(err, errors.New("at least one target"))
	}
	names := map[string]bool{}
	for _, t := range targets {
		names[t.Name] = true
	}
	if o.Baseline != "" && !names[o.Baseline] {
		return Report{}, fmt.Errorf("baseline %q is not a target", o.Baseline)
	}
	for _, t := range targets {
		if !validAPI(t.API) {
			return Report{}, fmt.Errorf("target %q: api must be chat, responses or messages", t.Name)
		}
		if t.Baseline != "" && !names[t.Baseline] {
			return Report{}, fmt.Errorf("target %q: baseline %q is not a target", t.Name, t.Baseline)
		}
	}
	client := &http.Client{Timeout: 5 * time.Minute, Transport: &http.Transport{MaxIdleConnsPerHost: o.Concurrency * 2, ForceAttemptHTTP2: true}}
	http1 := &http.Client{Timeout: 5 * time.Minute, Transport: &http.Transport{MaxIdleConnsPerHost: o.Concurrency * 2, TLSNextProto: map[string]func(string, *tls.Conn) http.RoundTripper{}}}
	clientFor := func(t Target) *http.Client {
		if t.HTTP1 {
			return http1
		}
		return client
	}
	signers := make([]func(*http.Request, []byte) error, len(targets))
	for i, t := range targets {
		signers[i] = t.signer()
		for n := 0; n < o.Warmup; n++ {
			one(ctx, clientFor(t), t, o, signers[i])
		}
	}
	meters := make([]*meter, len(targets))
	var docker *dockerClient
	for i, t := range targets {
		if t.Container != "" {
			if docker == nil {
				docker = newDockerClient()
			}
			meters[i] = &meter{docker: docker, container: t.Container}
		}
	}
	samples := make([][]sample, len(targets))
	busy := make([]time.Duration, len(targets))
	per := o.Requests / o.Rounds
	for round := 0; round < o.Rounds; round++ {
		for k := range targets {
			i := (k + round) % len(targets)
			out := make([]sample, per)
			work := make(chan int)
			var wg sync.WaitGroup
			var start time.Time
			meters[i].measure(ctx, func() {
				start = time.Now()
				for w := 0; w < o.Concurrency; w++ {
					wg.Add(1)
					go func() {
						defer wg.Done()
						for n := range work {
							out[n] = one(ctx, clientFor(targets[i]), targets[i], o, signers[i])
						}
					}()
				}
				for n := 0; n < per; n++ {
					work <- n
				}
				close(work)
				wg.Wait()
				busy[i] += time.Since(start)
			})
			samples[i] = append(samples[i], out...)
		}
	}
	report := Report{GeneratedAt: time.Now().UTC(), Options: o}
	p50 := map[string]float64{}
	for i, t := range targets {
		st := summarize(t.Name, samples[i], busy[i], o.Stream)
		if m := meters[i]; m != nil {
			if m.err != nil {
				st.ResourceError = m.err.Error()
			} else if ok := st.Requests - st.Errors; ok > 0 {
				cpu := math.Round(float64(m.cpu.Microseconds())/float64(ok)) / 1000
				mem := math.Round(float64(m.peak)/(1<<20)*10) / 10
				st.CPUMSPerRequest, st.PeakMemoryMB = &cpu, &mem
			}
		}
		report.Results = append(report.Results, st)
		// A baseline with no successful call has no latency to subtract:
		// its p50 of zero would make every overhead the full latency.
		if st.Errors < st.Requests {
			p50[t.Name] = st.LatencyMS["p50"]
		}
	}
	for i, t := range targets {
		base := t.Baseline
		if base == "" {
			base = o.Baseline
		}
		if v, ok := p50[base]; ok && base != t.Name {
			over := math.Round((report.Results[i].LatencyMS["p50"]-v)*100) / 100
			report.Results[i].OverheadP50MS = &over
		}
	}
	return report, nil
}

func summarize(name string, ss []sample, busy time.Duration, stream bool) Stats {
	var lat, ttft []time.Duration
	tokens, errs := 0, 0
	kinds := map[string]int{}
	var sum time.Duration
	for _, s := range ss {
		if !s.ok {
			errs++
			kinds[s.failure]++
			continue
		}
		lat = append(lat, s.latency)
		sum += s.latency
		tokens += s.tokens
		if s.ttft > 0 {
			ttft = append(ttft, s.ttft)
		}
	}
	sort.Slice(lat, func(a, b int) bool { return lat[a] < lat[b] })
	sort.Slice(ttft, func(a, b int) bool { return ttft[a] < ttft[b] })
	st := Stats{Target: name, Requests: len(ss), Errors: errs, LatencyMS: map[string]float64{}}
	if len(kinds) > 0 {
		st.ErrorKinds = kinds
	}
	if len(ss) > 0 {
		st.ErrorRate = float64(errs) / float64(len(ss))
	}
	for _, p := range percentiles {
		st.LatencyMS[fmt.Sprintf("p%.0f", p)] = percentile(lat, p)
	}
	if len(lat) > 0 {
		st.LatencyMS["mean"] = math.Round(float64(sum.Microseconds())/float64(len(lat))) / 1000
	}
	if stream && len(ttft) > 0 {
		st.TTFTMS = map[string]float64{}
		for _, p := range percentiles {
			st.TTFTMS[fmt.Sprintf("p%.0f", p)] = percentile(ttft, p)
		}
	}
	if busy > 0 {
		st.RequestsPerSec = math.Round(float64(len(lat))/busy.Seconds()*100) / 100
		st.OutputTokensSec = math.Round(float64(tokens)/busy.Seconds()*100) / 100
	}
	return st
}

// Markdown renders the comparison table.
func (r Report) Markdown() string {
	var b strings.Builder
	fmt.Fprintf(&b, "Concurrency %d, %d requests per target, stream=%t.\n\n", r.Options.Concurrency, r.Options.Requests, r.Options.Stream)
	b.WriteString("| Target | p50 | p70 | p90 | p95 | p99 | TTFT p50 | TTFT p95 | req/s | out tok/s | errors | overhead p50 | CPU ms/req | peak mem MB |\n|---|---|---|---|---|---|---|---|---|---|---|---|---|---|\n")
	for _, s := range r.Results {
		over := "—"
		if s.OverheadP50MS != nil {
			over = fmt.Sprintf("%+.1f ms", *s.OverheadP50MS)
		}
		cpu, mem := "—", "—"
		if s.ResourceError != "" {
			// A failed reading must not look like "not requested".
			cpu, mem = "error", "error"
		}
		if s.CPUMSPerRequest != nil {
			cpu, mem = fmt.Sprintf("%.2f", *s.CPUMSPerRequest), fmt.Sprintf("%.0f", *s.PeakMemoryMB)
		}
		fmt.Fprintf(&b, "| %s | %.1f | %.1f | %.1f | %.1f | %.1f | %.1f | %.1f | %.2f | %.1f | %.1f%% | %s | %s | %s |\n", s.Target, s.LatencyMS["p50"], s.LatencyMS["p70"], s.LatencyMS["p90"], s.LatencyMS["p95"], s.LatencyMS["p99"], s.TTFTMS["p50"], s.TTFTMS["p95"], s.RequestsPerSec, s.OutputTokensSec, s.ErrorRate*100, over, cpu, mem)
	}
	// A rate without its cause cannot be told apart from noise in the
	// client or the network: list what failed.
	for _, s := range r.Results {
		for _, kind := range sortedKinds(s.ErrorKinds) {
			fmt.Fprintf(&b, "\n- %s: %d × %s", s.Target, s.ErrorKinds[kind], kind)
		}
	}
	return b.String()
}

func sortedKinds(m map[string]int) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
