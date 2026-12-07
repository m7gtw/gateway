package bench

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/bits"
	"net/http"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// A closed-model run (Run: a fixed number of workers, each sending its next
// request when the last one answered) slows down with the server. When the
// server stalls, the workers wait with it, the requests that would have
// arrived during the stall are never sent, and their waiting never reaches
// the percentiles: coordinated omission.
//
// RunLoad is the open model. Arrivals follow a schedule fixed before the
// run (a rate per stage, constant or a linear ramp), each request is sent at
// its scheduled instant whatever the earlier ones are doing, and its latency
// counts from that scheduled instant, so time spent waiting behind a stall,
// or behind this generator, is in the percentiles. The stages make the
// profiles: one stage is a constant rate, ramps find saturation, a short
// high stage between two low ones is a spike, and one long stage with a
// window and resource samples is a soak.

// Duration is a time.Duration written as "30s" in JSON.
type Duration time.Duration

func (d Duration) MarshalJSON() ([]byte, error) { return json.Marshal(time.Duration(d).String()) }

func (d *Duration) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return errors.New(`a duration is a string such as "30s"`)
	}
	v, err := time.ParseDuration(s)
	if err != nil {
		return err
	}
	*d = Duration(v)
	return nil
}

// Stage is one stretch of the arrival schedule.
type Stage struct {
	Name     string   `json:"name,omitempty"`
	Duration Duration `json:"duration"`
	// Rate is the arrivals per second, at the end of the stage when Ramp
	// is set: the rate then moves linearly from the previous stage's rate
	// (zero for the first stage) to this one.
	Rate float64 `json:"rate"`
	Ramp bool    `json:"ramp,omitempty"`
	// Warmup leaves the stage out of the totals and of the run's
	// thresholds; its own row is still reported.
	Warmup bool `json:"warmup,omitempty"`
	// Thresholds judge this stage alone, beside the run's.
	Thresholds *Thresholds `json:"thresholds,omitempty"`
}

// Thresholds fail a run. Latencies count from the scheduled send time; the
// error rate counts failed and dropped arrivals over scheduled ones. A nil
// field is not judged. The resource ceilings apply to the run's samples and
// are ignored on a stage.
type Thresholds struct {
	P50MS     *float64 `json:"p50_ms,omitempty"`
	P95MS     *float64 `json:"p95_ms,omitempty"`
	P99MS     *float64 `json:"p99_ms,omitempty"`
	ErrorRate *float64 `json:"error_rate,omitempty"`
	// SendLagP99MS bounds how late this generator sent: past it the
	// machine running the load, not the target, set the numbers.
	SendLagP99MS  *float64 `json:"send_lag_p99_ms,omitempty"`
	MaxGoroutines *float64 `json:"max_goroutines,omitempty"`
	MaxRSSMB      *float64 `json:"max_rss_mb,omitempty"`
	MaxOpenFDs    *float64 `json:"max_open_fds,omitempty"`
}

type LoadOptions struct {
	Stages    []Stage `json:"stages"`
	Stream    bool    `json:"stream,omitempty"`
	MaxTokens int     `json:"max_tokens"`
	Prompt    string  `json:"prompt"`
	// Timeout bounds one request (default 30s); a request cut by it is an
	// error, never a missing sample.
	Timeout Duration `json:"timeout,omitempty"`
	// MaxInFlight bounds the requests outstanding at once (default 4096).
	// An arrival past it is not sent and counts as a dropped error: the
	// schedule never slows down to wait for the target.
	MaxInFlight int `json:"max_in_flight,omitempty"`
	// Window, when set, also reports the run in slices of this length, by
	// scheduled time: the trend a soak is read from.
	Window     Duration       `json:"window,omitempty"`
	Thresholds Thresholds     `json:"thresholds,omitempty"`
	Sample     *SampleOptions `json:"sample,omitempty"`
}

const (
	defaultLoadTimeout = 30 * time.Second
	defaultMaxInFlight = 4096
	maxLoadRate        = 100000
	maxLoadArrivals    = 100_000_000
	maxLoadDuration    = 24 * time.Hour
	maxLoadWindows     = 10000
)

func (o LoadOptions) Validate() error {
	if len(o.Stages) == 0 || o.MaxTokens < 1 || o.Prompt == "" {
		return errors.New("load: stages, max_tokens and prompt are required")
	}
	if o.Timeout < 0 || o.MaxInFlight < 0 || o.MaxInFlight > 65536 || o.Window < 0 {
		return errors.New("load: timeout and window are not negative, max_in_flight is 1-65536")
	}
	var total time.Duration
	arrivals, measured, previous := 0, 0, 0.0
	for i, s := range o.Stages {
		d := time.Duration(s.Duration)
		if d <= 0 || s.Rate < 0 || s.Rate > maxLoadRate || math.IsNaN(s.Rate) {
			return fmt.Errorf("load: stage %d needs a positive duration and a rate of 0-%d per second", i+1, maxLoadRate)
		}
		from := s.Rate
		if s.Ramp {
			from = previous
		}
		// Counted as the schedule counts them: whole arrivals per stage.
		n := stageArrivals(from, s.Rate, d)
		if n == 0 && s.Thresholds != nil {
			return fmt.Errorf("load: stage %d has thresholds and schedules no arrival", i+1)
		}
		arrivals += n
		if !s.Warmup {
			measured += n
		}
		previous = s.Rate
		total += d
	}
	if total > maxLoadDuration || arrivals > maxLoadArrivals || measured < 1 {
		return fmt.Errorf("load: the stages add up to at most %s and %d arrivals, at least one of them outside a warmup", maxLoadDuration, maxLoadArrivals)
	}
	if o.Window > 0 && total/time.Duration(o.Window) > maxLoadWindows {
		return fmt.Errorf("load: at most %d windows", maxLoadWindows)
	}
	return nil
}

// arrival is one scheduled send: its offset from the start of the run and
// the stage it belongs to.
type arrival struct {
	at    time.Duration
	stage int
}

// schedule yields the arrivals of the stages in order. It is a pure
// function of the stages, so two runs of one profile send at the same
// instants. Within a stage the k-th arrival is where the integral of the
// rate reaches k, the first at the stage's start; a stage holds
// floor(mean rate × duration) arrivals.
type schedule struct {
	stages     []Stage
	stage, k   int
	start      time.Duration
	from       float64
	stageCount int
}

func newSchedule(stages []Stage) *schedule {
	s := &schedule{stages: stages}
	s.enter()
	return s
}

func (s *schedule) enter() {
	if s.stage >= len(s.stages) {
		return
	}
	st := s.stages[s.stage]
	s.from = st.Rate
	if st.Ramp {
		s.from = 0
		if s.stage > 0 {
			s.from = s.stages[s.stage-1].Rate
		}
	}
	s.stageCount = stageArrivals(s.from, st.Rate, time.Duration(st.Duration))
	s.k = 0
}

// stageArrivals is the whole number of arrivals of a stage whose rate moves
// from one value to another: the integral of the rate, rounded down. The
// epsilon keeps 0.1 × 30 at 3 arrivals and not 2.
func stageArrivals(from, to float64, d time.Duration) int {
	return int(math.Floor((from+to)/2*d.Seconds() + 1e-9))
}

func (s *schedule) next() (arrival, bool) {
	for s.stage < len(s.stages) {
		st := s.stages[s.stage]
		d := time.Duration(st.Duration).Seconds()
		if s.k < s.stageCount {
			k := float64(s.k)
			s.k++
			// N(t) = from·t + a·t² = k with a = (to−from)/(2d). The root
			// is written without the subtraction of two nearly equal
			// numbers, so a ramp between close rates stays exact and a
			// constant rate (a = 0) is the same formula: k/from.
			a, t := (st.Rate-s.from)/(2*d), 0.0
			if k > 0 {
				t = 2 * k / (s.from + math.Sqrt(math.Max(0, s.from*s.from+4*a*k)))
			}
			return arrival{at: s.start + time.Duration(t*float64(time.Second)), stage: s.stage}, true
		}
		s.start += time.Duration(st.Duration)
		s.stage++
		s.enter()
	}
	return arrival{}, false
}

// hist counts durations in microseconds: exactly below 128 µs, then in 64
// buckets per doubling (each at most 1.6% wide), so a soak of millions of
// requests keeps its percentiles in a few kilobytes.
type hist struct {
	counts   []uint64
	n        uint64
	sum, max time.Duration
}

func histBucket(us uint64) int {
	if us < 128 {
		return int(us) // #nosec G115 -- below 128
	}
	e := bits.Len64(us) - 7
	return 128 + (e-1)*64 + int(us>>e) - 64 // #nosec G115 -- us>>e is 64-127
}

// histValue is the middle of a bucket, in microseconds.
func histValue(bucket int) float64 {
	if bucket < 128 {
		return float64(bucket)
	}
	e := (bucket-128)/64 + 1
	m := uint64((bucket-128)%64 + 64) // #nosec G115 -- 64-127
	return float64(m<<e) + float64(uint64(1)<<e)/2
}

func (h *hist) add(d time.Duration) {
	d = max(d, 0)
	b := histBucket(uint64(d.Microseconds())) // #nosec G115 -- not negative
	if b >= len(h.counts) {
		h.counts = append(h.counts, make([]uint64, b+1-len(h.counts))...)
	}
	h.counts[b]++
	h.n++
	h.sum += d
	h.max = max(h.max, d)
}

// percentile is the nearest rank over the buckets, in milliseconds; the
// largest sample is reported exactly.
func (h *hist) percentile(p float64) float64 {
	if h.n == 0 {
		return 0
	}
	rank := uint64(math.Ceil(p / 100 * float64(h.n)))
	rank = max(1, min(rank, h.n))
	if rank == h.n {
		return float64(h.max.Microseconds()) / 1000
	}
	var seen uint64
	for b, c := range h.counts {
		if seen += c; seen >= rank {
			return math.Min(histValue(b), float64(h.max.Microseconds())) / 1000
		}
	}
	return float64(h.max.Microseconds()) / 1000
}

func (h *hist) summary() map[string]float64 {
	out := map[string]float64{}
	for _, p := range []float64{50, 90, 95, 99} {
		out[fmt.Sprintf("p%.0f", p)] = h.percentile(p)
	}
	out["max"] = float64(h.max.Microseconds()) / 1000
	if h.n > 0 {
		out["mean"] = math.Round(float64(h.sum.Microseconds())/float64(h.n)) / 1000
	}
	return out
}

// LoadStats is one row: a stage, a window or the whole run.
type LoadStats struct {
	Name string `json:"name"`
	// StartSeconds and Seconds place the row in the run.
	StartSeconds float64 `json:"start_seconds"`
	Seconds      float64 `json:"seconds"`
	RateFrom     float64 `json:"rate_from,omitempty"`
	RateTo       float64 `json:"rate_to,omitempty"`
	Warmup       bool    `json:"warmup,omitempty"`
	// Scheduled arrivals are sent, or dropped at max_in_flight; a sent
	// one succeeds or fails. Errors counts failed and dropped.
	Scheduled  int            `json:"scheduled"`
	Succeeded  int            `json:"succeeded"`
	Errors     int            `json:"errors"`
	Dropped    int            `json:"dropped"`
	ErrorKinds map[string]int `json:"error_kinds,omitempty"`
	ErrorRate  float64        `json:"error_rate"`
	// ScheduledPerSec is the rate asked for and SucceededPerSec the rate
	// answered, both over the row's scheduled time.
	ScheduledPerSec float64 `json:"scheduled_per_second"`
	SucceededPerSec float64 `json:"succeeded_per_second"`
	// LatencyMS counts from the scheduled send time (successes only).
	// ServiceMS counts from the actual send, what a closed-model tool
	// reports. SendLagMS is how late the generator sent.
	LatencyMS map[string]float64 `json:"latency_ms"`
	ServiceMS map[string]float64 `json:"service_ms"`
	TTFTMS    map[string]float64 `json:"ttft_ms,omitempty"`
	SendLagMS map[string]float64 `json:"send_lag_ms"`
}

type LoadReport struct {
	GeneratedAt time.Time   `json:"generated_at"`
	Target      string      `json:"target"`
	Options     LoadOptions `json:"options"`
	// Total covers every stage that is not a warmup.
	Total   LoadStats   `json:"total"`
	Stages  []LoadStats `json:"stages"`
	Windows []LoadStats `json:"windows,omitempty"`
	// PeakInFlight is the most requests outstanding at once.
	PeakInFlight int64            `json:"peak_in_flight"`
	Resources    *ResourceSummary `json:"resources,omitempty"`
	// Failures names every threshold the run missed; Passed is none.
	Failures []string `json:"failures,omitempty"`
	Passed   bool     `json:"passed"`
}

// bucket gathers the samples of one row.
type bucket struct {
	mu                     sync.Mutex
	scheduled, ok, dropped int
	kinds                  map[string]int
	latency, service, ttft hist
	lag                    hist
	name                   string
	start, length          time.Duration
	rateFrom, rateTo       float64
	warmup                 bool
	thresholds             *Thresholds
}

// observe records one arrival. sent is false for an arrival dropped at
// max_in_flight; the times are offsets from the start of the run.
func (b *bucket) observe(scheduled, sent, end time.Duration, wasSent bool, s sample) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.scheduled++
	if !wasSent {
		b.dropped++
		b.kind("dropped: max_in_flight reached")
		return
	}
	b.lag.add(sent - scheduled)
	if !s.ok {
		b.kind(s.failure)
		return
	}
	b.ok++
	b.latency.add(end - scheduled)
	b.service.add(end - sent)
	if s.ttft > 0 {
		b.ttft.add(sent - scheduled + s.ttft)
	}
}

func (b *bucket) kind(k string) {
	if b.kinds == nil {
		b.kinds = map[string]int{}
	}
	if k == "" {
		k = "request not built"
	}
	b.kinds[k]++
}

func (b *bucket) stats(stream bool) LoadStats {
	b.mu.Lock()
	defer b.mu.Unlock()
	st := LoadStats{Name: b.name, StartSeconds: b.start.Seconds(), Seconds: b.length.Seconds(), RateFrom: b.rateFrom, RateTo: b.rateTo, Warmup: b.warmup,
		Scheduled: b.scheduled, Succeeded: b.ok, Errors: b.scheduled - b.ok, Dropped: b.dropped, ErrorKinds: b.kinds,
		LatencyMS: b.latency.summary(), ServiceMS: b.service.summary(), SendLagMS: b.lag.summary()}
	if b.scheduled > 0 {
		st.ErrorRate = float64(st.Errors) / float64(b.scheduled)
	}
	if secs := b.length.Seconds(); secs > 0 {
		st.ScheduledPerSec = math.Round(float64(b.scheduled)/secs*100) / 100
		st.SucceededPerSec = math.Round(float64(b.ok)/secs*100) / 100
	}
	if stream && b.ttft.n > 0 {
		st.TTFTMS = b.ttft.summary()
	}
	return st
}

// merge adds another bucket's samples (the total over the stages).
func (b *bucket) merge(o *bucket) {
	o.mu.Lock()
	defer o.mu.Unlock()
	b.scheduled += o.scheduled
	b.ok += o.ok
	b.dropped += o.dropped
	for k, n := range o.kinds {
		if b.kinds == nil {
			b.kinds = map[string]int{}
		}
		b.kinds[k] += n
	}
	for _, pair := range [][2]*hist{{&b.latency, &o.latency}, {&b.service, &o.service}, {&b.ttft, &o.ttft}, {&b.lag, &o.lag}} {
		to, from := pair[0], pair[1]
		if len(from.counts) > len(to.counts) {
			to.counts = append(to.counts, make([]uint64, len(from.counts)-len(to.counts))...)
		}
		for i, c := range from.counts {
			to.counts[i] += c
		}
		to.n += from.n
		to.sum += from.sum
		to.max = max(to.max, from.max)
	}
	b.length += o.length
}

// judge returns the thresholds st misses, each named after the row.
func (t Thresholds) judge(st LoadStats) []string {
	var out []string
	over := func(label string, limit *float64, got float64, unit string) {
		if limit != nil && got > *limit {
			out = append(out, fmt.Sprintf("%s: %s %.4g%s over the threshold %.4g%s", st.Name, label, got, unit, *limit, unit))
		}
	}
	over("p50", t.P50MS, st.LatencyMS["p50"], " ms")
	over("p95", t.P95MS, st.LatencyMS["p95"], " ms")
	over("p99", t.P99MS, st.LatencyMS["p99"], " ms")
	over("error rate", t.ErrorRate, st.ErrorRate, "")
	over("send lag p99", t.SendLagP99MS, st.SendLagMS["p99"], " ms")
	// The percentiles cover the answers only. A row with no success has
	// no latency, and a row whose slow arrivals were dropped or timed out
	// has a flattering one: a latency threshold therefore fails on any
	// error unless the run states the error rate it accepts.
	if latency := t.P50MS != nil || t.P95MS != nil || t.P99MS != nil; latency && st.Succeeded == 0 {
		out = append(out, fmt.Sprintf("%s: no successful request, so no latency to judge", st.Name))
	} else if latency && t.ErrorRate == nil && st.Errors > 0 {
		out = append(out, fmt.Sprintf("%s: %d arrivals failed or were dropped and are outside the latency percentiles; set error_rate to accept some", st.Name, st.Errors))
	}
	return out
}

// ceilings says whether any resource ceiling is set.
func (t Thresholds) ceilings() bool {
	return t.MaxGoroutines != nil || t.MaxRSSMB != nil || t.MaxOpenFDs != nil
}

// ApplyResources attaches resource samples taken apart from the run (on
// the target's own machine) and judges the run's ceilings by them.
func (r *LoadReport) ApplyResources(summary ResourceSummary) {
	r.Resources = &summary
	// The verdict on resources so far ("never sampled") is replaced.
	kept := r.Failures[:0:0]
	for _, f := range r.Failures {
		if !strings.HasPrefix(f, resourceFailure) {
			kept = append(kept, f)
		}
	}
	r.Failures = append(kept, r.Options.Thresholds.judgeResources(summary)...)
	r.Passed = len(r.Failures) == 0
}

// RunLoad sends the stages' arrivals to one target and reports them by
// stage, by window and in total, with the thresholds' verdict. progress,
// when not nil, receives each window as it closes (a soak is watched while
// it runs, and a cut run keeps what it measured).
func RunLoad(ctx context.Context, t Target, o LoadOptions, progress func(LoadStats)) (LoadReport, error) {
	if err := o.Validate(); err != nil {
		return LoadReport{}, err
	}
	if !validAPI(t.API) {
		return LoadReport{}, fmt.Errorf("target %q: api must be chat, responses or messages", t.Name)
	}
	timeout := time.Duration(o.Timeout)
	if timeout == 0 {
		timeout = defaultLoadTimeout
	}
	limit := int64(o.MaxInFlight)
	if limit == 0 {
		limit = defaultMaxInFlight
	}
	// Every outstanding request may hold a connection: an idle pool
	// smaller than that would reopen connections at every burst and charge
	// the handshakes to the target.
	transport := &http.Transport{MaxIdleConns: 0, MaxIdleConnsPerHost: int(limit), IdleConnTimeout: 90 * time.Second, ForceAttemptHTTP2: !t.HTTP1}
	if t.HTTP1 {
		transport.TLSNextProto = map[string]func(string, *tls.Conn) http.RoundTripper{}
	}
	defer transport.CloseIdleConnections()
	client := &http.Client{Timeout: timeout, Transport: transport}
	sign := t.signer()
	request := Options{Stream: o.Stream, MaxTokens: o.MaxTokens, Prompt: o.Prompt}

	stages := make([]*bucket, len(o.Stages))
	var offset time.Duration
	previous := 0.0
	for i, s := range o.Stages {
		name := s.Name
		if name == "" {
			name = fmt.Sprintf("stage %d", i+1)
		}
		from := s.Rate
		if s.Ramp {
			from = previous
		}
		stages[i] = &bucket{name: name, start: offset, length: time.Duration(s.Duration), rateFrom: from, rateTo: s.Rate, warmup: s.Warmup, thresholds: s.Thresholds}
		offset += time.Duration(s.Duration)
		previous = s.Rate
	}
	total := offset
	var windows []*bucket
	if w := time.Duration(o.Window); w > 0 {
		for at := time.Duration(0); at < total; at += w {
			windows = append(windows, &bucket{name: fmt.Sprintf("%s-%s", at, min(at+w, total)), start: at, length: min(w, total-at)})
		}
	}
	record := func(a arrival, sent, end time.Duration, wasSent bool, s sample) {
		stages[a.stage].observe(a.at, sent, end, wasSent, s)
		if windows != nil {
			windows[min(int(a.at/time.Duration(o.Window)), len(windows)-1)].observe(a.at, sent, end, wasSent, s)
		}
	}

	var sampler *sampler
	if o.Sample != nil {
		var err error
		if sampler, err = startSampler(ctx, *o.Sample, nil); err != nil {
			return LoadReport{}, err
		}
	}

	// Windows are handed to progress on a goroutine of its own: a slow
	// writer must not delay the schedule. A full buffer skips a window's
	// line, never its numbers, which the report holds.
	var closedWindows chan LoadStats
	progressDone := make(chan struct{})
	if progress != nil && windows != nil {
		closedWindows = make(chan LoadStats, 64)
		go func() {
			defer close(progressDone)
			for w := range closedWindows {
				progress(w)
			}
		}()
	} else {
		close(progressDone)
	}

	var inFlight, peak atomic.Int64
	var wg sync.WaitGroup
	start := time.Now()
	plan := newSchedule(o.Stages)
	reported, lastWindow := 0, -1
	for {
		a, ok := plan.next()
		if !ok {
			break
		}
		waitUntil(ctx, start.Add(a.at))
		if ctx.Err() != nil {
			break
		}
		// A window is reported one window late, so its requests have
		// answered or timed out of the common case; the final report is
		// the authority.
		if closedWindows != nil {
			lastWindow = min(int(a.at/time.Duration(o.Window)), len(windows)-1)
			for closed := lastWindow - 1; reported < closed; reported++ {
				select {
				case closedWindows <- windows[reported].stats(o.Stream):
				default:
				}
			}
		}
		if n := inFlight.Add(1); n > limit {
			inFlight.Add(-1)
			record(a, 0, 0, false, sample{})
			continue
		} else if n > peak.Load() {
			peak.Store(n) // only this goroutine raises it
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer inFlight.Add(-1)
			sent := time.Since(start)
			s := one(ctx, client, t, request, sign)
			record(a, sent, time.Since(start), true, s)
		}()
	}
	wg.Wait()
	if closedWindows != nil {
		// The windows the schedule ended before reporting, up to the last
		// one an arrival was scheduled in. No schedule is left to protect:
		// these sends wait for the writer.
		for ; reported <= lastWindow && reported < len(windows); reported++ {
			closedWindows <- windows[reported].stats(o.Stream)
		}
		close(closedWindows)
	}
	<-progressDone

	report := LoadReport{GeneratedAt: time.Now().UTC(), Target: t.Name, Options: o, PeakInFlight: peak.Load()}
	sum := &bucket{name: "total"}
	for _, b := range stages {
		st := b.stats(o.Stream)
		report.Stages = append(report.Stages, st)
		if b.thresholds != nil {
			report.Failures = append(report.Failures, b.thresholds.judge(st)...)
		}
		if !b.warmup {
			sum.merge(b)
		}
	}
	report.Total = sum.stats(o.Stream)
	report.Failures = append(report.Failures, o.Thresholds.judge(report.Total)...)
	for _, b := range windows {
		report.Windows = append(report.Windows, b.stats(o.Stream))
	}
	if sampler != nil {
		summary := sampler.stop()
		report.Resources = &summary
		report.Failures = append(report.Failures, o.Thresholds.judgeResources(summary)...)
	} else if o.Thresholds.ceilings() {
		// Not sampled here: unjudged until ApplyResources brings the
		// samples taken beside the target, and a failure until then.
		report.Failures = append(report.Failures, o.Thresholds.judgeResources(ResourceSummary{})...)
	}
	if err := ctx.Err(); err != nil {
		report.Failures = append(report.Failures, "run cut short: "+err.Error())
	}
	report.Passed = len(report.Failures) == 0
	return report, nil
}

// timerSlack is how early waitUntil stops sleeping. A sleeping goroutine
// wakes up to a millisecond late (the runtime's poller counts in
// milliseconds), which would be charged to the target as latency: the last
// stretch is spent yielding instead, which costs this generator part of one
// core and sends within tens of microseconds of the schedule.
const timerSlack = 2 * time.Millisecond

func waitUntil(ctx context.Context, at time.Time) {
	if wait := time.Until(at) - timerSlack; wait > 0 {
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
	for time.Until(at) > 0 && ctx.Err() == nil {
		runtime.Gosched()
	}
}

// Markdown renders the stages, the total and the verdict.
func (r LoadReport) Markdown() string {
	var b strings.Builder
	fmt.Fprintf(&b, "Target %s, open model (latency from the scheduled send time), stream=%t, peak in flight %d.\n\n", r.Target, r.Options.Stream, r.PeakInFlight)
	b.WriteString("| Stage | arrivals/s | seconds | scheduled | answered/s | p50 | p95 | p99 | max | service p99 | send lag p99 | errors | dropped |\n|---|---|---|---|---|---|---|---|---|---|---|---|---|\n")
	row := func(s LoadStats) {
		rate := fmt.Sprintf("%.4g", s.RateTo)
		if s.RateFrom != s.RateTo {
			rate = fmt.Sprintf("%.4g→%.4g", s.RateFrom, s.RateTo)
		}
		if s.Name == "total" {
			rate = fmt.Sprintf("%.4g", s.ScheduledPerSec)
		}
		fmt.Fprintf(&b, "| %s | %s | %.0f | %d | %.1f | %.1f | %.1f | %.1f | %.1f | %.1f | %.1f | %.2f%% | %d |\n", s.Name, rate, s.Seconds, s.Scheduled, s.SucceededPerSec,
			s.LatencyMS["p50"], s.LatencyMS["p95"], s.LatencyMS["p99"], s.LatencyMS["max"], s.ServiceMS["p99"], s.SendLagMS["p99"], s.ErrorRate*100, s.Dropped)
	}
	for _, s := range r.Stages {
		row(s)
	}
	row(r.Total)
	for _, kind := range sortedKinds(r.Total.ErrorKinds) {
		fmt.Fprintf(&b, "\n- %d × %s", r.Total.ErrorKinds[kind], kind)
	}
	if r.Resources != nil {
		b.WriteString("\n\n| Resource | first | last | min | max | per hour |\n|---|---|---|---|---|---|\n")
		for _, name := range r.Resources.names() {
			s := r.Resources.Series[name]
			fmt.Fprintf(&b, "| %s | %.4g | %.4g | %.4g | %.4g | %+.4g |\n", name, s.First, s.Last, s.Min, s.Max, s.SlopePerHour)
		}
	}
	if r.Passed {
		b.WriteString("\n\nThresholds: passed.")
	} else {
		b.WriteString("\n\nThresholds: FAILED")
		for _, f := range r.Failures {
			b.WriteString("\n- " + f)
		}
	}
	return b.String()
}
