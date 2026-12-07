// gwbench compares this gateway with the benchmark tools and the provider
// itself. Usage:
//
//	gwbench -config bench.json [-concurrency 1,8,32] [-markdown]
//	gwbench -config bench.json -record results.json -scenario overhead-c1 -title "..." -commit sha
//	(this gateway and direct only; a run with other gateways records into its own file)
//	gwbench -mock 127.0.0.1:18096 [-mock-ttft 300ms -mock-interval 20ms -mock-tokens 16]
//	gwbench -load load.json [-markdown] [-record results.json -scenario id -title "..." -commit sha]
//	gwbench -sample -sample-pid 1234 -sample-metrics http://127.0.0.1:8080/metrics [-sample-interval 5s -sample-duration 3h -sample-out samples.jsonl]
//	gwbench -from reports.json [-samples samples.jsonl] -record results.json -scenario id -title "..." -commit sha
//
// -load is the open model: the file's "load" block gives stages of arrivals
// per second (constant, or a linear ramp), each request is sent at its
// scheduled instant and its latency counts from that instant, so queueing at
// saturation is measured instead of hidden; thresholds on p50, p99 and the
// error rate fail the run (exit 1). One stage is a constant rate, ramps and a
// short high stage are the ramp and spike profiles, and a long stage with a
// "window" and a "sample" block is a soak. -sample is the soak's resource
// sampler alone, for a gateway whose load comes from another machine. -from
// records the reports a -load run printed elsewhere, with the summary of the
// resource samples taken beside the target (-samples) on the first report.
//
// -mock serves a simulated provider to put behind every target, in the
// dialects the gateway translates to (Chat Completions, Responses, Anthropic
// Messages, Gemini generateContent); a target's "api" (chat, responses or
// messages) picks the dialect gwbench sends. -concurrency repeats the run
// per level, because one level hides whether a difference is per-request
// work or queueing at saturation.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/m7gtw/gateway/internal/bench"
	"github.com/m7gtw/gateway/internal/netlisten"
)

func main() {
	path := flag.String("config", "", "JSON file with targets and options")
	markdown := flag.Bool("markdown", false, "print Markdown tables instead of JSON")
	levels := flag.String("concurrency", "", "comma-separated concurrency levels; overrides options.concurrency")
	mock := flag.String("mock", "", "serve a simulated provider on this address instead of benchmarking")
	ttft := flag.Duration("mock-ttft", 0, "simulated time to first token")
	interval := flag.Duration("mock-interval", 0, "simulated gap between tokens")
	tokens := flag.Int("mock-tokens", 16, "simulated completion tokens")
	record := flag.String("record", "", "results JSON of the performance page; the run is stored as -scenario")
	scenario := flag.String("scenario", "", "scenario id written by -record (lowercase, digits, dashes)")
	title := flag.String("title", "", "scenario title shown on the performance page")
	describe := flag.String("describe", "", "optional scenario description")
	commit := flag.String("commit", "", "gateway commit measured, recorded with -record")
	load := flag.String("load", "", "JSON file with targets and a load block: open-model stages, thresholds, sampling")
	from := flag.String("from", "", "reports a -load run printed (JSON), to store with -record instead of running")
	samples := flag.String("samples", "", "with -from: the JSON lines a -sample run wrote, summarized into the first report")
	sample := flag.Bool("sample", false, "sample a process and the gateway's /metrics instead of benchmarking")
	samplePID := flag.Int("sample-pid", 0, "process to sample from /proc (Linux)")
	sampleMetrics := flag.String("sample-metrics", "", "the gateway's /metrics URL to sample")
	sampleInterval := flag.Duration("sample-interval", 0, "time between samples (default 5s)")
	sampleDuration := flag.Duration("sample-duration", 0, "stop sampling after this long (default: until interrupted)")
	sampleOut := flag.String("sample-out", "", "append each sample to this file as a JSON line")
	flag.Parse()
	if *record != "" && *commit == "" {
		// A recorded scenario without its commit would be attributed to
		// whatever the page last measured.
		fmt.Fprintln(os.Stderr, "record: -commit is required with -record")
		os.Exit(2)
	}
	if *mock != "" {
		server := &http.Server{Addr: *mock, Handler: bench.MockHandler(bench.MockOptions{TTFT: *ttft, Interval: *interval, Tokens: *tokens}), ReadHeaderTimeout: 10 * time.Second}
		fmt.Fprintf(os.Stderr, "mock provider on %s (ttft %s, interval %s, %d tokens)\n", *mock, *ttft, *interval, *tokens)
		// The same accept queue as the gateway's: on Windows a burst
		// of upstream connections would otherwise overflow the default one.
		ln, err := netlisten.Listen(*mock, netlisten.DefaultBacklog)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Fprintln(os.Stderr, server.Serve(ln))
		os.Exit(1)
	}
	if *sample {
		os.Exit(runSample(bench.SampleOptions{PID: *samplePID, MetricsURL: *sampleMetrics, Interval: bench.Duration(*sampleInterval)}, *sampleDuration, *sampleOut))
	}
	if *load != "" || *from != "" {
		os.Exit(runLoad(*load, *from, *samples, *markdown, *record, bench.Scenario{ID: *scenario, Title: *title, Description: *describe}, *commit))
	}
	raw, err := os.ReadFile(*path)
	if err != nil {
		fmt.Fprintln(os.Stderr, "config:", err)
		os.Exit(2)
	}
	var cfg struct {
		Targets []bench.Target `json:"targets"`
		Options bench.Options  `json:"options"`
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		fmt.Fprintln(os.Stderr, "config:", err)
		os.Exit(2)
	}
	runs := []int{cfg.Options.Concurrency}
	if *levels != "" {
		runs = nil
		for _, f := range strings.Split(*levels, ",") {
			n, err := strconv.Atoi(strings.TrimSpace(f))
			if err != nil {
				fmt.Fprintln(os.Stderr, "concurrency:", err)
				os.Exit(2)
			}
			runs = append(runs, n)
		}
	}
	var reports []bench.Report
	for _, c := range runs {
		o := cfg.Options
		o.Concurrency = c
		report, err := bench.Run(context.Background(), cfg.Targets, o)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		for _, st := range report.Results {
			if st.ResourceError != "" {
				fmt.Fprintf(os.Stderr, "%s: CPU/memory not measured: %s\n", st.Target, st.ResourceError)
			}
		}
		if *markdown {
			fmt.Println(report.Markdown())
		}
		reports = append(reports, report)
	}
	if !*markdown {
		_ = json.NewEncoder(os.Stdout).Encode(reports)
	}
	if *record != "" {
		if err := bench.Record(*record, bench.Scenario{ID: *scenario, Title: *title, Description: *describe, Reports: reports}, *commit, time.Now()); err != nil {
			fmt.Fprintln(os.Stderr, "record:", err)
			os.Exit(2)
		}
		fmt.Fprintln(os.Stderr, "recorded", *scenario, "in", *record, "; regenerate the published tables from it")
	}
}

// runLoad runs the open-model profile of a load file against each of its
// targets in turn, or reads the reports of an earlier run, and returns the
// exit code: 1 when a threshold failed, 2 when the run could not be made.
func runLoad(path, from, samples string, markdown bool, record string, scenario bench.Scenario, commit string) int {
	var reports []bench.LoadReport
	incomplete := false
	if from != "" {
		raw, err := os.ReadFile(filepath.Clean(from))
		if err == nil {
			err = json.Unmarshal(raw, &reports)
		}
		if err != nil || len(reports) == 0 {
			fmt.Fprintln(os.Stderr, "from: a JSON list of load reports is required:", err)
			return 2
		}
		if samples != "" {
			f, err := os.Open(samples) // #nosec G304 -- a sample file the operator named
			if err != nil {
				fmt.Fprintln(os.Stderr, "samples:", err)
				return 2
			}
			summary, err := bench.SummarizeSamples(f)
			_ = f.Close()
			if err != nil {
				fmt.Fprintln(os.Stderr, "samples:", err)
				return 2
			}
			// The run's resource ceilings are judged by these samples.
			reports[0].ApplyResources(summary)
		}
	} else {
		raw, err := os.ReadFile(filepath.Clean(path))
		if err != nil {
			fmt.Fprintln(os.Stderr, "load:", err)
			return 2
		}
		var cfg struct {
			Targets []bench.Target    `json:"targets"`
			Load    bench.LoadOptions `json:"load"`
		}
		// A misspelled threshold must not become no threshold.
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&cfg); err != nil || len(cfg.Targets) == 0 {
			fmt.Fprintln(os.Stderr, "load: targets and a load block are required:", err)
			return 2
		}
		// An interrupt ends the schedule and still prints what was measured.
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		for _, target := range cfg.Targets {
			report, err := bench.RunLoad(ctx, target, cfg.Load, func(w bench.LoadStats) {
				line, _ := json.Marshal(map[string]any{"target": target.Name, "window": w.Name, "scheduled": w.Scheduled, "succeeded": w.Succeeded, "errors": w.Errors, "dropped": w.Dropped, "p50_ms": w.LatencyMS["p50"], "p99_ms": w.LatencyMS["p99"], "max_ms": w.LatencyMS["max"]})
				fmt.Fprintln(os.Stderr, string(line))
			})
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				// What was measured before is still printed.
				incomplete = true
				break
			}
			reports = append(reports, report)
			if ctx.Err() != nil {
				break
			}
		}
	}
	code := 0
	for _, report := range reports {
		if markdown {
			fmt.Println(report.Markdown())
		}
		for _, failure := range report.Failures {
			fmt.Fprintf(os.Stderr, "%s: threshold failed: %s\n", report.Target, failure)
			code = 1
		}
	}
	if !markdown && len(reports) > 0 {
		_ = json.NewEncoder(os.Stdout).Encode(reports)
	}
	if incomplete {
		return 2
	}
	if record != "" {
		scenario.LoadReports = reports
		if err := bench.Record(record, scenario, commit, time.Now()); err != nil {
			fmt.Fprintln(os.Stderr, "record:", err)
			return 2
		}
		fmt.Fprintln(os.Stderr, "recorded", scenario.ID, "in", record, "; regenerate the published tables from it")
	}
	return code
}

// runSample samples until the duration passes or an interrupt arrives, then
// prints the summary.
func runSample(o bench.SampleOptions, d time.Duration, outPath string) int {
	var out io.Writer
	if outPath != "" {
		f, err := os.OpenFile(outPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644) // #nosec G302 G304 -- a resource log the operator named, not a secret
		if err != nil {
			fmt.Fprintln(os.Stderr, "sample:", err)
			return 2
		}
		defer f.Close()
		out = f
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	summary, err := bench.Sample(ctx, o, d, out)
	_ = json.NewEncoder(os.Stdout).Encode(summary)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	return 0
}
