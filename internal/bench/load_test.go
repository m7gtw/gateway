package bench

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func ptr(v float64) *float64 { return &v }

func arrivals(stages []Stage) []arrival {
	var out []arrival
	for plan := newSchedule(stages); ; {
		a, ok := plan.next()
		if !ok {
			return out
		}
		out = append(out, a)
	}
}

func TestScheduleIsTheIntegralOfTheRate(t *testing.T) {
	// Constant: 10 per second for one second is ten arrivals 100 ms apart,
	// the first at the start.
	constant := arrivals([]Stage{{Duration: Duration(time.Second), Rate: 10}})
	if len(constant) != 10 {
		t.Fatalf("constant arrivals = %d", len(constant))
	}
	for i, a := range constant {
		if want := time.Duration(i) * 100 * time.Millisecond; a.at != want || a.stage != 0 {
			t.Fatalf("arrival %d at %s in stage %d, want %s", i, a.at, a.stage, want)
		}
	}
	// A ramp from 0 to 100 per second over 2 s holds 100 arrivals, the k-th
	// where 25t² = k: half of them in the last 0.59 s.
	ramp := arrivals([]Stage{{Duration: Duration(2 * time.Second), Rate: 100, Ramp: true}})
	if len(ramp) != 100 {
		t.Fatalf("ramp arrivals = %d", len(ramp))
	}
	for k, a := range ramp {
		want := math.Sqrt(float64(k) / 25)
		if got := a.at.Seconds(); math.Abs(got-want) > 1e-6 {
			t.Fatalf("ramp arrival %d at %.6fs, want %.6fs", k, got, want)
		}
	}
	// A spike: stages keep their own rate and start where the last ended;
	// a ramp starts from the previous stage's rate, and an idle stage
	// sends nothing.
	spike := arrivals([]Stage{{Duration: Duration(time.Second), Rate: 5}, {Duration: Duration(time.Second), Rate: 50}, {Duration: Duration(time.Second), Rate: 0}, {Duration: Duration(time.Second), Rate: 5}, {Duration: Duration(2 * time.Second), Rate: 15, Ramp: true}})
	counts := map[int]int{}
	for i, a := range spike {
		counts[a.stage]++
		if i > 0 && a.at < spike[i-1].at {
			t.Fatalf("arrival %d goes back in time", i)
		}
		if lo := time.Duration(a.stage) * time.Second; a.at < lo || (a.stage < 4 && a.at >= lo+time.Second) {
			t.Fatalf("arrival %d at %s is outside stage %d", i, a.at, a.stage)
		}
	}
	if counts[0] != 5 || counts[1] != 50 || counts[2] != 0 || counts[3] != 5 || counts[4] != 20 {
		t.Fatalf("arrivals per stage = %v", counts)
	}
	// A ramp down to zero ends inside its stage, and a ramp between two
	// nearly equal rates keeps its arrivals evenly spread instead of
	// piling them on the stage's edges.
	down := arrivals([]Stage{{Duration: Duration(time.Second), Rate: 100}, {Duration: Duration(2 * time.Second), Rate: 0, Ramp: true}})
	if len(down) != 200 || down[199].at >= 3*time.Second || down[199].at < 2500*time.Millisecond {
		t.Fatalf("ramp down: %d arrivals, the last at %s", len(down), down[len(down)-1].at)
	}
	close := arrivals([]Stage{{Duration: Duration(time.Second), Rate: 1000}, {Duration: Duration(time.Second), Rate: 1000 + 2e-11, Ramp: true}})
	for i := 1001; i < len(close); i++ {
		if gap := close[i].at - close[i-1].at; gap < 990*time.Microsecond || gap > 1010*time.Microsecond {
			t.Fatalf("arrival %d comes %s after the one before, want 1ms", i, gap)
		}
	}
	// Deterministic: the same stages give the same instants.
	again := arrivals([]Stage{{Duration: Duration(2 * time.Second), Rate: 100, Ramp: true}})
	for i := range ramp {
		if ramp[i] != again[i] {
			t.Fatal("two schedules of one profile differ")
		}
	}
}

func TestLoadOptionsRefuseWhatCannotRun(t *testing.T) {
	ok := LoadOptions{Stages: []Stage{{Duration: Duration(time.Second), Rate: 10}}, MaxTokens: 1, Prompt: "p"}
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*LoadOptions){
		"no stages":     func(o *LoadOptions) { o.Stages = nil },
		"no prompt":     func(o *LoadOptions) { o.Prompt = "" },
		"zero duration": func(o *LoadOptions) { o.Stages[0].Duration = 0 },
		"negative rate": func(o *LoadOptions) { o.Stages[0].Rate = -1 },
		"rate too high": func(o *LoadOptions) { o.Stages[0].Rate = maxLoadRate + 1 },
		"no arrival":    func(o *LoadOptions) { o.Stages[0].Rate = 0.5 },
		// Half an arrival in each of two stages is none in the schedule.
		"no whole arrival": func(o *LoadOptions) {
			o.Stages = []Stage{{Duration: Duration(time.Second), Rate: 0.5}, {Duration: Duration(time.Second), Rate: 0.5}}
		},
		"only a warmup": func(o *LoadOptions) { o.Stages[0].Warmup = true },
		"judged and empty": func(o *LoadOptions) {
			o.Stages = append(o.Stages, Stage{Duration: Duration(time.Second), Rate: 0, Thresholds: &Thresholds{}})
		},
		"too long":         func(o *LoadOptions) { o.Stages[0].Duration = Duration(25 * time.Hour) },
		"too many":         func(o *LoadOptions) { o.Stages[0] = Stage{Duration: Duration(2 * time.Hour), Rate: 50000} },
		"negative timeout": func(o *LoadOptions) { o.Timeout = -1 },
		"in flight":        func(o *LoadOptions) { o.MaxInFlight = 1 << 20 },
		"too many windows": func(o *LoadOptions) {
			o.Stages[0].Duration = Duration(time.Hour)
			o.Window = Duration(time.Millisecond)
		},
	} {
		o := ok
		o.Stages = append([]Stage(nil), ok.Stages...)
		mutate(&o)
		if err := o.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := RunLoad(context.Background(), Target{Name: "x", API: "soap"}, ok, nil); err == nil {
		t.Error("unknown api accepted")
	}
	var d Duration
	if err := json.Unmarshal([]byte(`"1m30s"`), &d); err != nil || time.Duration(d) != 90*time.Second {
		t.Fatalf("duration %v %v", d, err)
	}
	if json.Unmarshal([]byte(`90`), &d) == nil || json.Unmarshal([]byte(`"soon"`), &d) == nil {
		t.Fatal("a number or a word was read as a duration")
	}
}

func TestHistogramPercentilesWithinItsResolution(t *testing.T) {
	var h hist
	if h.percentile(99) != 0 {
		t.Fatal("an empty histogram has no percentile")
	}
	// Exact below 128 µs.
	for i := 1; i <= 100; i++ {
		h.add(time.Duration(i) * time.Microsecond)
	}
	if got := h.percentile(50); got != 0.05 {
		t.Fatalf("p50 of 1..100 µs = %v ms", got)
	}
	// Within 1.6% above, over six orders of magnitude; the maximum exact.
	var wide hist
	var all []time.Duration
	for i := 1; i <= 20000; i++ {
		d := time.Duration(float64(time.Microsecond) * math.Pow(1.0008, float64(i)) * 50)
		wide.add(d)
		all = append(all, d)
	}
	for _, p := range []float64{50, 90, 95, 99} {
		exact := percentile(all, p)
		if got := wide.percentile(p); math.Abs(got-exact)/exact > 0.016 {
			t.Errorf("p%.0f = %.3f ms, exact %.3f ms", p, got, exact)
		}
	}
	if got, want := wide.percentile(100), float64(all[len(all)-1].Microseconds())/1000; got != want {
		t.Fatalf("max = %v, want %v", got, want)
	}
	for _, us := range []uint64{0, 1, 127, 128, 129, 1 << 20, 1<<40 + 12345, 1<<63 + 1} {
		b := histBucket(us)
		if b < 0 || b > 128+57*64 {
			t.Fatalf("bucket of %d µs = %d", us, b)
		}
		if us >= 128 && math.Abs(histValue(b)-float64(us))/float64(us) > 0.016 {
			t.Fatalf("bucket %d stands for %.0f µs, sample %d µs", b, histValue(b), us)
		}
	}
}

// The latency of an arrival counts from its scheduled instant: the time it
// waited before being sent is in the latency and not in the service time.
func TestObserveCountsFromTheScheduledInstant(t *testing.T) {
	b := &bucket{name: "row", length: time.Second}
	ms := time.Millisecond
	b.observe(100*ms, 150*ms, 160*ms, true, sample{ok: true, ttft: 4 * ms})
	b.observe(200*ms, 200*ms, 230*ms, true, sample{failure: "status 500"})
	b.observe(300*ms, 0, 0, false, sample{})
	st := b.stats(true)
	if st.Scheduled != 3 || st.Succeeded != 1 || st.Errors != 2 || st.Dropped != 1 || math.Abs(st.ErrorRate-2.0/3) > 1e-9 {
		t.Fatalf("counts %+v", st)
	}
	if st.LatencyMS["p50"] != 60 || st.ServiceMS["p50"] != 10 || st.TTFTMS["p50"] != 54 {
		t.Fatalf("latency %v service %v ttft %v", st.LatencyMS, st.ServiceMS, st.TTFTMS)
	}
	// The lag of the failed request counts too; the dropped one was never sent.
	if st.SendLagMS["max"] != 50 || st.SendLagMS["p50"] != 0 {
		t.Fatalf("send lag %v", st.SendLagMS)
	}
	if st.ErrorKinds["status 500"] != 1 || st.ErrorKinds["dropped: max_in_flight reached"] != 1 {
		t.Fatalf("kinds %v", st.ErrorKinds)
	}
	if st.ScheduledPerSec != 3 || st.SucceededPerSec != 1 {
		t.Fatalf("rates %+v", st)
	}
}

// stallingServer answers in service time, except that the request numbered
// stallAt freezes the whole server for stall: every request that arrives
// while it is frozen waits for the thaw, as behind a lock, a full queue or a
// collector pause.
func stallingServer(t *testing.T, service time.Duration, stallAt int64, stall time.Duration) *httptest.Server {
	var n atomic.Int64
	var mu sync.RWMutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// A wait ends with the request, so a test that is over never
		// keeps the server from closing.
		wait := func(d time.Duration) {
			select {
			case <-time.After(d):
			case <-r.Context().Done():
			}
		}
		if n.Add(1) == stallAt {
			mu.Lock()
			wait(stall)
			mu.Unlock()
		} else {
			mu.RLock()
			mu.RUnlock() //nolint:staticcheck // the wait is the point: no critical section
		}
		wait(service)
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}],"usage":{"completion_tokens":1}}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// The planted defect: a server that freezes for 600 ms once. Fixed
// concurrency sends nothing while its two workers wait, so two samples out
// of 600 carry the stall and p99 stays at the service time: the run looks
// healthy. The open model keeps sending on schedule, every arrival of the
// frozen 600 ms waits, and p99 and the threshold show it.
func TestOpenModelDetectsAStallFixedConcurrencyHides(t *testing.T) {
	const stall = 600 * time.Millisecond
	target := func(srv *httptest.Server) Target { return Target{Name: "stalling", BaseURL: srv.URL, Model: "m"} }

	closed, err := Run(context.Background(), []Target{target(stallingServer(t, 2*time.Millisecond, 200, stall))}, Options{Requests: 600, Concurrency: 2, Rounds: 1, MaxTokens: 1, Prompt: "p"})
	if err != nil {
		t.Fatal(err)
	}
	hidden := closed.Results[0]
	if hidden.Errors != 0 || hidden.LatencyMS["p99"] >= 300 {
		t.Fatalf("fixed concurrency was expected to hide the stall: p99 %.1f ms, %d errors", hidden.LatencyMS["p99"], hidden.Errors)
	}

	open, err := RunLoad(context.Background(), target(stallingServer(t, 2*time.Millisecond, 200, stall)), LoadOptions{
		Stages: []Stage{{Duration: Duration(2 * time.Second), Rate: 300}}, MaxTokens: 1, Prompt: "p",
		Thresholds: Thresholds{P99MS: ptr(300), ErrorRate: ptr(0)}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if open.Total.Scheduled != 600 || open.Total.Errors != 0 {
		t.Fatalf("open run: %+v", open.Total)
	}
	// About 180 of the 600 arrivals fall in the frozen 600 ms, so the
	// stall is far below the 99th percentile; half its length is a loose
	// floor for a loaded test machine.
	if open.Total.LatencyMS["p99"] < float64(stall.Milliseconds())/2 {
		t.Fatalf("the open model missed the stall: p99 %.1f ms", open.Total.LatencyMS["p99"])
	}
	if open.Passed || len(open.Failures) != 1 || !strings.Contains(open.Failures[0], "total: p99") {
		t.Fatalf("the threshold did not fail the run: passed=%t %v", open.Passed, open.Failures)
	}
	if !strings.Contains(open.Markdown(), "Thresholds: FAILED") {
		t.Fatal(open.Markdown())
	}
}

func TestThresholdsPassAndFail(t *testing.T) {
	t.Setenv("BENCH_KEY", "k")
	healthy := server(t, time.Millisecond, 0)
	flaky := server(t, time.Millisecond, 4)
	stages := []Stage{{Name: "warm", Duration: Duration(200 * time.Millisecond), Rate: 50, Warmup: true}, {Name: "steady", Duration: Duration(time.Second), Rate: 100, Thresholds: &Thresholds{ErrorRate: ptr(0.5)}}}
	loose := Thresholds{P50MS: ptr(2000), P95MS: ptr(2000), P99MS: ptr(2000), ErrorRate: ptr(0), SendLagP99MS: ptr(2000)}

	pass, err := RunLoad(context.Background(), Target{Name: "healthy", BaseURL: healthy.URL, Model: "m", KeyEnv: "BENCH_KEY"}, LoadOptions{Stages: stages, MaxTokens: 1, Prompt: "p", Thresholds: loose}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !pass.Passed || len(pass.Failures) != 0 {
		t.Fatalf("a healthy target failed: %v", pass.Failures)
	}
	// The warmup has its row and stays out of the total.
	if len(pass.Stages) != 2 || !pass.Stages[0].Warmup || pass.Stages[0].Scheduled != 10 || pass.Total.Scheduled != 100 || pass.Total.Succeeded != 100 || pass.Total.Seconds != 1 {
		t.Fatalf("stages %+v total %+v", pass.Stages, pass.Total)
	}
	if pass.Total.LatencyMS["p50"] < 1 || pass.Total.LatencyMS["p99"] < pass.Total.LatencyMS["p50"] || pass.PeakInFlight < 1 {
		t.Fatalf("latency %v peak %d", pass.Total.LatencyMS, pass.PeakInFlight)
	}
	if !strings.Contains(pass.Markdown(), "| steady | 100 |") || !strings.Contains(pass.Markdown(), "Thresholds: passed.") {
		t.Fatal(pass.Markdown())
	}

	// One answer in four is a 500: the run's error-rate threshold of zero
	// fails, the stage's own 50% does not.
	fail, err := RunLoad(context.Background(), Target{Name: "flaky", BaseURL: flaky.URL, Model: "m", KeyEnv: "BENCH_KEY"}, LoadOptions{Stages: stages, MaxTokens: 1, Prompt: "p", Thresholds: loose}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if fail.Passed || len(fail.Failures) != 1 || !strings.Contains(fail.Failures[0], "total: error rate") || fail.Total.ErrorKinds["status 500"] == 0 {
		t.Fatalf("failures %v kinds %v", fail.Failures, fail.Total.ErrorKinds)
	}
	// A latency threshold a healthy target cannot meet fails, per stage too.
	stages[1].Thresholds = &Thresholds{P50MS: ptr(0.001)}
	tight, err := RunLoad(context.Background(), Target{Name: "healthy", BaseURL: healthy.URL, Model: "m", KeyEnv: "BENCH_KEY"}, LoadOptions{Stages: stages, MaxTokens: 1, Prompt: "p", Thresholds: Thresholds{P99MS: ptr(0.001)}}, nil)
	if err != nil || tight.Passed || len(tight.Failures) != 2 || !strings.Contains(tight.Failures[0], "steady: p50") || !strings.Contains(tight.Failures[1], "total: p99") {
		t.Fatalf("failures %v %v", tight.Failures, err)
	}
	// A target that answers nothing has no latency: that is a failure of
	// the latency threshold, not a pass.
	dead, err := RunLoad(context.Background(), Target{Name: "wrong key", BaseURL: healthy.URL, Model: "m"}, LoadOptions{Stages: stages[1:], MaxTokens: 1, Prompt: "p", Thresholds: Thresholds{P99MS: ptr(2000)}}, nil)
	if err != nil || dead.Passed || dead.Total.Succeeded != 0 || !strings.Contains(strings.Join(dead.Failures, "\n"), "no successful request") {
		t.Fatalf("a dead target passed: %+v %v", dead.Failures, err)
	}
}

// Arrivals past max_in_flight are dropped and counted, never queued: the
// schedule does not wait for the target. A request cut by the timeout is an
// error with its cause.
func TestOverloadDropsAndTimeoutsAreErrors(t *testing.T) {
	slow := stallingServer(t, 300*time.Millisecond, -1, 0)
	r, err := RunLoad(context.Background(), Target{Name: "slow", BaseURL: slow.URL, Model: "m"}, LoadOptions{
		Stages: []Stage{{Duration: Duration(500 * time.Millisecond), Rate: 100}}, MaxTokens: 1, Prompt: "p", MaxInFlight: 5, Thresholds: Thresholds{ErrorRate: ptr(0.01)}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if r.Total.Scheduled != 50 || r.Total.Dropped < 30 || r.Total.Dropped != r.Total.ErrorKinds["dropped: max_in_flight reached"] || r.Total.Errors != r.Total.Dropped || r.PeakInFlight != 5 || r.Passed {
		t.Fatalf("drops %+v peak %d passed %t", r.Total, r.PeakInFlight, r.Passed)
	}
	// The answers that did come back were fast enough: a latency threshold
	// alone must still fail, since the dropped arrivals are outside it.
	flattering, err := RunLoad(context.Background(), Target{Name: "slow", BaseURL: slow.URL, Model: "m"}, LoadOptions{
		Stages: []Stage{{Duration: Duration(500 * time.Millisecond), Rate: 100}}, MaxTokens: 1, Prompt: "p", MaxInFlight: 5, Thresholds: Thresholds{P99MS: ptr(5000)}}, nil)
	if err != nil || flattering.Passed || len(flattering.Failures) != 1 || !strings.Contains(flattering.Failures[0], "outside the latency percentiles") {
		t.Fatalf("a run that dropped most arrivals passed its latency threshold: %v %v", flattering.Failures, err)
	}
	cut, err := RunLoad(context.Background(), Target{Name: "slow", BaseURL: slow.URL, Model: "m"}, LoadOptions{
		Stages: []Stage{{Duration: Duration(200 * time.Millisecond), Rate: 20}}, MaxTokens: 1, Prompt: "p", Timeout: Duration(50 * time.Millisecond)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if cut.Total.Scheduled != 4 || cut.Total.Errors != 4 || cut.Total.Dropped != 0 {
		t.Fatalf("timeouts %+v", cut.Total)
	}
	for kind := range cut.Total.ErrorKinds {
		if !strings.HasPrefix(kind, "transport: ") {
			t.Fatalf("kind %q", kind)
		}
	}
}

// A soak in small: windows by scheduled time, each reported as it closes,
// and the gateway's runtime metrics sampled along the run.
func TestSoakWindowsAndSamples(t *testing.T) {
	var scrapes atomic.Int64
	metrics := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := scrapes.Add(1)
		// A leak: ten more goroutines at every scrape.
		fmt.Fprintf(w, "# TYPE gateway_go_goroutines gauge\ngateway_go_goroutines %d\ngateway_go_heap_bytes %d\ngateway_http_requests_total{route=\"a\",status=\"200\"} %d\ngateway_http_requests_total{route=\"b\",status=\"200\"} 5\nother_metric 9\n", 100+10*n, 8<<20, 7*n)
	}))
	defer metrics.Close()
	target := Target{Name: "soak", BaseURL: stallingServer(t, time.Millisecond, -1, 0).URL, Model: "m"}
	var seen []LoadStats
	o := LoadOptions{Stages: []Stage{{Duration: Duration(time.Second), Rate: 40}}, MaxTokens: 1, Prompt: "p", Window: Duration(250 * time.Millisecond),
		Sample: &SampleOptions{MetricsURL: metrics.URL, Interval: Duration(100 * time.Millisecond)}, Thresholds: Thresholds{MaxGoroutines: ptr(10000)}}
	r, err := RunLoad(context.Background(), target, o, func(w LoadStats) { seen = append(seen, w) })
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Windows) != 4 || !r.Passed {
		t.Fatalf("windows %d failures %v", len(r.Windows), r.Failures)
	}
	for i, w := range r.Windows {
		if w.Scheduled != 10 || w.Succeeded != 10 || w.StartSeconds != float64(i)*0.25 || w.Seconds != 0.25 {
			t.Fatalf("window %d: %+v", i, w)
		}
	}
	// Every window is reported once, in order: while the run goes, once
	// the schedule is a full window past it, and the last ones at its end.
	if len(seen) != 4 {
		t.Fatalf("progress saw %d windows", len(seen))
	}
	for i, w := range seen {
		if w.Name != r.Windows[i].Name {
			t.Fatalf("progress window %d is %s", i, w.Name)
		}
	}
	res := r.Resources
	if res == nil || res.Samples < 5 || res.Failed != 0 {
		t.Fatalf("resources %+v", res)
	}
	g := res.Series["goroutines"]
	if g.First != 110 || g.Last <= g.First || g.Max != g.Last || g.SlopePerHour <= 0 {
		t.Fatalf("goroutines %+v", g)
	}
	if h := res.Series["heap_mb"]; h.First != 8 || h.SlopePerHour != 0 {
		t.Fatalf("heap %+v", h)
	}
	// A labelled counter is summed over its series.
	if c := res.Series["http_requests_total"]; c.First != 12 {
		t.Fatalf("requests %+v", c)
	}
	if _, ok := res.Series["other_metric"]; ok {
		t.Fatal("a metric outside the list was sampled")
	}
	if !strings.Contains(r.Markdown(), "| goroutines | 110 |") {
		t.Fatal(r.Markdown())
	}

	// The same run under a ceiling the leak crosses fails; a ceiling on a
	// series nobody sampled fails too, instead of passing unjudged.
	o.Thresholds = Thresholds{MaxGoroutines: ptr(115), MaxRSSMB: ptr(1 << 20)}
	leak, err := RunLoad(context.Background(), target, o, nil)
	if err != nil || leak.Passed || len(leak.Failures) != 2 || !strings.Contains(leak.Failures[0], "goroutines reached") || !strings.Contains(leak.Failures[1], "rss_mb has a threshold and was never sampled") {
		t.Fatalf("failures %v %v", leak.Failures, err)
	}
}

// A resource ceiling nobody sampled is a failure until the samples taken
// beside the target are applied, and then it is judged by them.
func TestResourceCeilingsNeedSamples(t *testing.T) {
	target := Target{Name: "plain", BaseURL: stallingServer(t, time.Millisecond, -1, 0).URL, Model: "m"}
	o := LoadOptions{Stages: []Stage{{Duration: Duration(200 * time.Millisecond), Rate: 20}}, MaxTokens: 1, Prompt: "p", Thresholds: Thresholds{MaxRSSMB: ptr(500)}}
	r, err := RunLoad(context.Background(), target, o, nil)
	if err != nil || r.Passed || len(r.Failures) != 1 || !strings.Contains(r.Failures[0], "rss_mb has a threshold and was never sampled") {
		t.Fatalf("an unsampled ceiling passed: %v %v", r.Failures, err)
	}
	under := summarizeSeries([]map[string]float64{{"t": 0, "rss_mb": 100}, {"t": 10, "rss_mb": 120}}, 0)
	r.ApplyResources(under)
	if !r.Passed || len(r.Failures) != 0 || r.Resources.Series["rss_mb"].Max != 120 {
		t.Fatalf("samples under the ceiling: %v", r.Failures)
	}
	over := summarizeSeries([]map[string]float64{{"t": 0, "rss_mb": 100}, {"t": 10, "rss_mb": 620}}, 0)
	r.ApplyResources(over)
	if r.Passed || len(r.Failures) != 1 || !strings.Contains(r.Failures[0], "rss_mb reached 620") {
		t.Fatalf("samples over the ceiling: %v", r.Failures)
	}
	// A failed reading may be the one over the ceiling: more than one in
	// twenty is a failure, fewer is a scrape a busy target missed.
	holes := summarizeSeries([]map[string]float64{{"t": 0, "rss_mb": 100}}, 3)
	r.ApplyResources(holes)
	if r.Passed || !strings.Contains(strings.Join(r.Failures, "\n"), "3 of 4 readings failed") {
		t.Fatalf("failed readings under a ceiling: %v", r.Failures)
	}
	few := under
	few.Samples, few.Failed = 99, 1
	r.ApplyResources(few)
	if !r.Passed {
		t.Fatalf("one failed reading in a hundred: %v", r.Failures)
	}
}

func TestParseMetricsReadsTheValueField(t *testing.T) {
	point := map[string]float64{}
	text := "# HELP gateway_go_goroutines x\ngateway_go_goroutines 42 1765000000000\ngateway_go_heap_bytes NaN\ngateway_http_inflight +Inf\n" +
		"gateway_http_requests_total{route=\"POST /v1/chat {x} \\\" y\",status=\"200\"} 7 # {trace_id=\"a\"} 0.5\ngateway_http_requests_total{route=\"b\"} 3\ngateway_inference_inflight\nother 1\n"
	if found := parseMetrics(strings.NewReader(text), point); found != 3 {
		t.Fatalf("used %d lines: %v", found, point)
	}
	if len(point) != 2 || point["goroutines"] != 42 || point["http_requests_total"] != 10 {
		t.Fatalf("a timestamp, a label with spaces or a NaN was misread: %v", point)
	}
}

func TestSamplerRefusesSourcesItCannotRead(t *testing.T) {
	ctx := context.Background()
	if _, err := startSampler(ctx, SampleOptions{}, nil); err == nil {
		t.Fatal("no source accepted")
	}
	empty := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("up 1\n")) }))
	defer empty.Close()
	if _, err := startSampler(ctx, SampleOptions{MetricsURL: empty.URL}, nil); err == nil || !strings.Contains(err.Error(), "none of the gateway's runtime metrics") {
		t.Fatalf("a page without the metrics was accepted: %v", err)
	}
	denied := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(401) }))
	defer denied.Close()
	if _, err := startSampler(ctx, SampleOptions{MetricsURL: denied.URL}, nil); err == nil || !strings.Contains(err.Error(), "status 401") {
		t.Fatalf("a 401 was accepted: %v", err)
	}
	// Without /proc a pid is refused with the reason, never read as zeros.
	old := procRoot
	defer func() { procRoot = old }()
	procRoot = filepath.Join(t.TempDir(), "absent")
	if _, err := startSampler(ctx, SampleOptions{PID: 1}, nil); err == nil || !strings.Contains(err.Error(), "Linux only") {
		t.Fatalf("a pid without /proc was accepted: %v", err)
	}
	// With /proc and no such process the error names the process.
	procRoot = t.TempDir()
	if _, err := startSampler(ctx, SampleOptions{PID: 4242}, nil); err == nil || !strings.Contains(err.Error(), "process 4242") {
		t.Fatalf("a missing process was accepted: %v", err)
	}
}

// fakeProc writes the /proc files the sampler reads for one process.
func fakeProc(t *testing.T, root string, pid int, rssKB, utime, stime, threads, files, sockets int, cpu string) {
	t.Helper()
	dir := filepath.Join(root, fmt.Sprint(pid))
	_ = os.RemoveAll(dir)
	if err := os.MkdirAll(filepath.Join(dir, "fd"), 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(path, body string) {
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(dir, "status"), fmt.Sprintf("Name:\tgateway\nVmPeak:\t  999999 kB\nVmRSS:\t  %d kB\nThreads:\t%d\n", rssKB, threads))
	// A command name with a space and a parenthesis, as the kernel prints it.
	write(filepath.Join(dir, "stat"), fmt.Sprintf("%d (gate way) x) S 1 2 3 4 5 6 7 8 9 10 %d %d 0 0 20 0 %d 0 12345 1000 2000\n", pid, utime, stime, threads))
	for i := 0; i < files; i++ {
		if err := os.Symlink("/dev/null", filepath.Join(dir, "fd", fmt.Sprint(i))); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < sockets; i++ {
		if err := os.Symlink(fmt.Sprintf("socket:[%d]", 9000+i), filepath.Join(dir, "fd", fmt.Sprint(files+i))); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(root, "stat"), cpu+"\ncpu0 1 1 1 1 1 1 1 1\n")
	write(filepath.Join(root, "meminfo"), "MemTotal:       16000000 kB\nMemAvailable:   12288000 kB\n")
}

func TestSamplerReadsAProcessFromProc(t *testing.T) {
	old := procRoot
	defer func() { procRoot = old }()
	procRoot = t.TempDir()
	fakeProc(t, procRoot, 77, 204800, 150, 50, 12, 3, 4, "cpu  100 0 100 700 100 0 0 0 0 0")
	var out bytes.Buffer
	s := &sampler{opts: SampleOptions{PID: 77}, out: &out, start: time.Now()}
	if err := s.read(context.Background()); err != nil {
		t.Fatal(err)
	}
	// The process grew: more memory, three more sockets, one more second
	// of CPU; the machine was 75% busy in between (300 of 400 jiffies).
	fakeProc(t, procRoot, 77, 409600, 220, 80, 14, 3, 7, "cpu  300 0 200 750 150 0 0 0 0 0")
	if err := s.read(context.Background()); err != nil {
		t.Fatal(err)
	}
	first, second := s.points[0], s.points[1]
	for name, want := range map[string]float64{"rss_mb": 200, "cpu_seconds": 2, "threads": 12, "open_fds": 7, "sockets": 4, "machine_mem_available_mb": 12000} {
		if first[name] != want {
			t.Errorf("first %s = %v, want %v", name, first[name], want)
		}
	}
	if _, ok := first["machine_cpu_busy"]; ok {
		t.Error("a CPU busy fraction needs two readings")
	}
	for name, want := range map[string]float64{"rss_mb": 400, "cpu_seconds": 3, "threads": 14, "open_fds": 10, "sockets": 7, "machine_cpu_busy": 0.75} {
		if second[name] != want {
			t.Errorf("second %s = %v, want %v", name, second[name], want)
		}
	}
	var line map[string]float64
	if lines := strings.Split(strings.TrimSpace(out.String()), "\n"); len(lines) != 2 || json.Unmarshal([]byte(lines[1]), &line) != nil || line["sockets"] != 7 {
		t.Fatalf("JSON lines: %q", out.String())
	}
	sum := summarizeSeries([]map[string]float64{{"t": 0, "open_fds": 7}, {"t": 1800, "open_fds": 10}, {"t": 3600, "open_fds": 13}}, 1)
	if fd := sum.Series["open_fds"]; fd.SlopePerHour != 6 || fd.First != 7 || fd.Last != 13 || fd.Min != 7 || fd.Max != 13 || fd.Mean != 10 || sum.Seconds != 3600 || sum.Failed != 1 {
		t.Fatalf("summary %+v", sum)
	}
	sum.Failed = 0
	if got := (Thresholds{MaxOpenFDs: ptr(12)}).judgeResources(sum); len(got) != 1 || !strings.Contains(got[0], "open_fds reached 13") {
		t.Fatalf("ceiling %v", got)
	}
	if got := (Thresholds{MaxOpenFDs: ptr(13)}).judgeResources(sum); len(got) != 0 {
		t.Fatalf("ceiling at the maximum %v", got)
	}
	// A process that ends fails the reading.
	_ = os.RemoveAll(filepath.Join(procRoot, "77"))
	if err := s.read(context.Background()); err == nil {
		t.Fatal("a process that ended was read")
	}
}

func TestSampleStandaloneStopsAtItsDuration(t *testing.T) {
	metrics := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("gateway_go_goroutines 42\n"))
	}))
	defer metrics.Close()
	var out bytes.Buffer
	sum, err := Sample(context.Background(), SampleOptions{MetricsURL: metrics.URL, Interval: Duration(50 * time.Millisecond)}, 220*time.Millisecond, &out)
	if err != nil || sum.Samples < 3 || sum.Series["goroutines"].Mean != 42 || strings.Count(out.String(), "\n") != sum.Samples {
		t.Fatalf("summary %+v err %v lines %q", sum, err, out.String())
	}
}

func TestSummarizeSamplesReadsASamplerFile(t *testing.T) {
	sum, err := SummarizeSamples(strings.NewReader("{\"t\":0,\"rss_mb\":100}\n\n{\"t\":1800,\"rss_mb\":101}\n{\"t\":3600,\"rss_mb\":102}\n"))
	if err != nil || sum.Samples != 3 || sum.Seconds != 3600 || sum.Series["rss_mb"].SlopePerHour != 2 || sum.Series["rss_mb"].Max != 102 {
		t.Fatalf("%+v %v", sum, err)
	}
	for name, body := range map[string]string{"empty": "", "truncated": "{\"t\":0,\"rss_mb\":100}\n{\"t\":10,\"rss", "no time": "{\"rss_mb\":1}\n", "not a sample": "gateway started\n"} {
		if _, err := SummarizeSamples(strings.NewReader(body)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestRecordStoresLoadReports(t *testing.T) {
	path := filepath.Join(t.TempDir(), "load.json")
	if err := os.WriteFile(path, []byte(`{"scenarios":[]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	report := LoadReport{Target: "m7gtw", Total: LoadStats{Name: "total", Scheduled: 10, LatencyMS: map[string]float64{"p99": 4.2}}, Passed: true}
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	if err := Record(path, Scenario{ID: "constant-500", Title: "Constant", LoadReports: []LoadReport{report}}, "abc", now); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(path)
	var doc struct {
		Scenarios []struct {
			ID          string            `json:"id"`
			Reports     []json.RawMessage `json:"reports"`
			LoadReports []LoadReport      `json:"load_reports"`
		} `json:"scenarios"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil || len(doc.Scenarios) != 1 || doc.Scenarios[0].Reports != nil || len(doc.Scenarios[0].LoadReports) != 1 || doc.Scenarios[0].LoadReports[0].Total.LatencyMS["p99"] != 4.2 {
		t.Fatalf("%s %v", raw, err)
	}
	if err := Record(path, Scenario{ID: "empty", Title: "Empty"}, "abc", now); err == nil {
		t.Fatal("a scenario with no report was recorded")
	}
}
