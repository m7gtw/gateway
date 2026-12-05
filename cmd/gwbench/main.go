// gwbench compares this gateway with the benchmark tools and the provider
// itself. Usage:
//
//	gwbench -config bench.json [-concurrency 1,8,32] [-markdown]
//	gwbench -config bench.json -record results.json -scenario overhead-c1 -title "..." -commit sha
//	(this gateway and direct only; a run with other gateways records into its own file)
//	gwbench -mock 127.0.0.1:18096 [-mock-ttft 300ms -mock-interval 20ms -mock-tokens 16]
//
// -mock serves a simulated provider to put behind every target, in the
// dialects the gateway translates to (Chat Completions, Responses, Anthropic
// Messages, Gemini generateContent); a target's "api" (chat, responses or
// messages) picks the dialect gwbench sends. -concurrency repeats the run
// per level, because one level hides whether a difference is per-request
// work or queueing at saturation.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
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
