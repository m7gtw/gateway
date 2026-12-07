package bench

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// A leak does not show in a latency table: it shows as a resource that
// keeps growing while the load stays the same. The sampler reads the
// target's resources at a fixed interval for as long as a run lasts, from
// two sources that complement each other:
//
//   - the gateway's own /metrics (goroutines, heap, requests in flight,
//     requests served), which works from another machine;
//   - /proc of a process on this machine (resident memory, open file
//     descriptors, of which sockets, threads, CPU time) and of the machine
//     itself (CPU busy, memory available). Linux only: elsewhere a pid is
//     refused, never read as zeros.

// SampleOptions names what to sample. At least one source is required.
type SampleOptions struct {
	MetricsURL string   `json:"metrics_url,omitempty"`
	PID        int      `json:"pid,omitempty"`
	Interval   Duration `json:"interval,omitempty"`
}

const defaultSampleInterval = 5 * time.Second

// procRoot is /proc; the tests point it at a directory of their own.
var procRoot = "/proc"

// metricSeries maps the gateway's metric names to series names. A counter
// with labels is summed over its series.
var metricSeries = map[string]struct {
	name  string
	scale float64
}{
	"gateway_go_goroutines":       {"goroutines", 1},
	"gateway_go_heap_bytes":       {"heap_mb", 1.0 / (1 << 20)},
	"gateway_http_inflight":       {"http_inflight", 1},
	"gateway_inference_inflight":  {"inference_inflight", 1},
	"gateway_http_requests_total": {"http_requests_total", 1},
}

// SeriesSummary describes one resource over the run. SlopePerHour is the
// least-squares trend: the number a leak moves.
type SeriesSummary struct {
	First        float64 `json:"first"`
	Last         float64 `json:"last"`
	Min          float64 `json:"min"`
	Max          float64 `json:"max"`
	Mean         float64 `json:"mean"`
	SlopePerHour float64 `json:"slope_per_hour"`
}

type ResourceSummary struct {
	Samples int `json:"samples"`
	// Failed counts the readings that returned nothing (the target did
	// not answer, the process ended).
	Failed  int                      `json:"failed,omitempty"`
	Seconds float64                  `json:"seconds"`
	Series  map[string]SeriesSummary `json:"series"`
}

func (r ResourceSummary) names() []string {
	out := make([]string, 0, len(r.Series))
	for k := range r.Series {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// maxFailedReadings is the fraction of failed readings a sampled run
// tolerates before its series count as having holes.
const maxFailedReadings = 0.05

func tooManyFailed(r ResourceSummary) bool {
	return float64(r.Failed) > maxFailedReadings*float64(r.Failed+r.Samples)
}

// resourceFailure starts every failure judgeResources returns.
const resourceFailure = "resources: "

// judgeResources applies the ceilings to the largest value sampled. A
// ceiling on a series that was never sampled fails: a threshold that
// cannot be judged is not a pass.
func (t Thresholds) judgeResources(r ResourceSummary) []string {
	var out []string
	check := func(series string, limit *float64) {
		if limit == nil {
			return
		}
		s, ok := r.Series[series]
		if !ok {
			out = append(out, fmt.Sprintf(resourceFailure+"%s has a threshold and was never sampled", series))
		} else if s.Max > *limit {
			out = append(out, fmt.Sprintf(resourceFailure+"%s reached %.4g, over the threshold %.4g", series, s.Max, *limit))
		}
	}
	check("goroutines", t.MaxGoroutines)
	check("rss_mb", t.MaxRSSMB)
	check("open_fds", t.MaxOpenFDs)
	// A reading that failed may be the one that was over the ceiling, or
	// the process ending. A saturated target misses a scrape now and then,
	// so a few holes are tolerated (maxFailedReadings); more is a failure,
	// not a gap.
	if t.ceilings() && tooManyFailed(r) {
		out = append(out, fmt.Sprintf(resourceFailure+"%d of %d readings failed", r.Failed, r.Failed+r.Samples))
	}
	return out
}

type sampler struct {
	opts     SampleOptions
	client   *http.Client
	out      io.Writer
	start    time.Time
	cancel   context.CancelFunc
	done     chan struct{}
	mu       sync.Mutex
	points   []map[string]float64
	failed   int
	lastCPU  [2]float64 // busy and total jiffies of the machine
	haveCPU  bool
	lastErr  error
	interval time.Duration
}

// startSampler takes a first reading at once (a source that cannot be read
// fails here, before any load is sent) and then one per interval until
// stop. out, when not nil, receives each reading as a JSON line.
func startSampler(ctx context.Context, o SampleOptions, out io.Writer) (*sampler, error) {
	if o.MetricsURL == "" && o.PID == 0 {
		return nil, errors.New("sample: metrics_url or pid is required")
	}
	if o.PID < 0 || o.Interval < 0 {
		return nil, errors.New("sample: pid and interval are not negative")
	}
	s := &sampler{opts: o, out: out, client: &http.Client{Timeout: 5 * time.Second}, start: time.Now(), done: make(chan struct{}), interval: time.Duration(o.Interval)}
	if s.interval == 0 {
		s.interval = defaultSampleInterval
	}
	if err := s.read(ctx); err != nil {
		return nil, fmt.Errorf("sample: %w", err)
	}
	ctx, s.cancel = context.WithCancel(ctx)
	go func() {
		defer close(s.done)
		tick := time.NewTicker(s.interval)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				if err := s.read(ctx); err != nil && ctx.Err() == nil {
					s.mu.Lock()
					s.failed++
					s.lastErr = err
					s.mu.Unlock()
				}
			}
		}
	}()
	return s, nil
}

// read takes one reading from every source; a source that fails fails the
// reading, so a series never mixes instants.
func (s *sampler) read(ctx context.Context) error {
	point := map[string]float64{"t": math.Round(time.Since(s.start).Seconds()*1000) / 1000}
	if s.opts.MetricsURL != "" {
		if err := s.scrape(ctx, point); err != nil {
			return err
		}
	}
	if s.opts.PID != 0 {
		if err := readProcess(s.opts.PID, point); err != nil {
			return err
		}
		s.readMachine(point)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.points = append(s.points, point)
	if s.out != nil {
		line, _ := json.Marshal(point)
		_, _ = s.out.Write(append(line, '\n'))
	}
	return nil
}

func (s *sampler) scrape(ctx context.Context, point map[string]float64) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.opts.MetricsURL, nil)
	if err != nil {
		return err
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: status %d", s.opts.MetricsURL, resp.StatusCode)
	}
	found := parseMetrics(io.LimitReader(resp.Body, 16<<20), point)
	if found == 0 {
		return fmt.Errorf("%s: none of the gateway's runtime metrics", s.opts.MetricsURL)
	}
	return nil
}

// parseMetrics reads the Prometheus text format and adds the series of
// metricSeries to point; it returns how many metric lines it used.
func parseMetrics(r io.Reader, point map[string]float64) int {
	found := 0
	scan := bufio.NewScanner(r)
	scan.Buffer(make([]byte, 64<<10), 1<<20)
	for scan.Scan() {
		line := scan.Text()
		if line == "" || line[0] == '#' {
			continue
		}
		end := strings.IndexAny(line, "{ ")
		if end < 0 {
			continue
		}
		series, ok := metricSeries[line[:end]]
		if !ok {
			continue
		}
		// The value is the first field after the name and its labels; a
		// timestamp may follow it. A value that is not a finite number
		// (NaN, +Inf) is no reading.
		rest := line[end:]
		if rest[0] == '{' {
			// The labels end at the first brace outside a quoted value
			// (a value may hold braces, and an exemplar may follow).
			close, quoted := -1, false
			for i := 1; i < len(rest) && close < 0; i++ {
				switch {
				case rest[i] == '\\' && quoted:
					i++
				case rest[i] == '"':
					quoted = !quoted
				case rest[i] == '}' && !quoted:
					close = i
				}
			}
			if close < 0 {
				continue
			}
			rest = rest[close+1:]
		}
		fields := strings.Fields(rest)
		if len(fields) == 0 {
			continue
		}
		value, err := strconv.ParseFloat(fields[0], 64)
		if err != nil || math.IsNaN(value) || math.IsInf(value, 0) {
			continue
		}
		point[series.name] += value * series.scale
		found++
	}
	return found
}

// readProcess adds a process's memory, descriptors, threads and CPU time.
func readProcess(pid int, point map[string]float64) error {
	dir := filepath.Join(procRoot, strconv.Itoa(pid))
	status, err := os.ReadFile(filepath.Join(dir, "status")) // #nosec G304 -- /proc of the pid the operator named
	if err != nil {
		if _, statErr := os.Stat(procRoot); statErr != nil {
			return errors.New("a pid is sampled from /proc, which this system does not have (Linux only); sample metrics_url instead")
		}
		return fmt.Errorf("process %d: %w", pid, err)
	}
	for _, line := range strings.Split(string(status), "\n") {
		if rest, ok := strings.CutPrefix(line, "VmRSS:"); ok {
			if kb, err := strconv.ParseFloat(strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(rest), "kB")), 64); err == nil {
				point["rss_mb"] = math.Round(kb/1024*100) / 100
			}
		}
	}
	stat, err := os.ReadFile(filepath.Join(dir, "stat")) // #nosec G304 -- /proc of the pid the operator named
	if err != nil {
		return fmt.Errorf("process %d: %w", pid, err)
	}
	// The command name may hold spaces and parentheses: the numbered
	// fields start after its last ")". utime, stime and num_threads are
	// fields 14, 15 and 20, so 11, 12 and 17 after the name and state.
	fields := strings.Fields(string(stat[strings.LastIndexByte(string(stat), ')')+1:]))
	if len(fields) < 18 {
		return fmt.Errorf("process %d: unexpected stat", pid)
	}
	utime, _ := strconv.ParseFloat(fields[11], 64)
	stime, _ := strconv.ParseFloat(fields[12], 64)
	threads, _ := strconv.ParseFloat(fields[17], 64)
	// Clock ticks are 100 per second on every Linux the gateway ships for.
	point["cpu_seconds"] = (utime + stime) / 100
	point["threads"] = threads
	entries, err := os.ReadDir(filepath.Join(dir, "fd"))
	if err != nil {
		return fmt.Errorf("process %d: descriptors: %w (run as the process's user or root)", pid, err)
	}
	sockets := 0
	for _, e := range entries {
		if link, err := os.Readlink(filepath.Join(dir, "fd", e.Name())); err == nil && strings.HasPrefix(link, "socket:") {
			sockets++
		}
	}
	point["open_fds"] = float64(len(entries))
	point["sockets"] = float64(sockets)
	return nil
}

// readMachine adds the machine's CPU busy fraction since the last reading
// and its available memory. Best effort: the process is the subject.
func (s *sampler) readMachine(point map[string]float64) {
	if raw, err := os.ReadFile(filepath.Join(procRoot, "stat")); err == nil { // #nosec G304 -- /proc/stat
		line, _, _ := strings.Cut(string(raw), "\n")
		fields := strings.Fields(line)
		if len(fields) >= 8 && fields[0] == "cpu" {
			var total, idle float64
			for i, f := range fields[1:] {
				v, _ := strconv.ParseFloat(f, 64)
				total += v
				if i == 3 || i == 4 { // idle and iowait
					idle += v
				}
			}
			if s.haveCPU && total > s.lastCPU[1] {
				point["machine_cpu_busy"] = math.Round((1-(idle-s.lastCPU[0])/(total-s.lastCPU[1]))*1000) / 1000
			}
			s.lastCPU, s.haveCPU = [2]float64{idle, total}, true
		}
	}
	if raw, err := os.ReadFile(filepath.Join(procRoot, "meminfo")); err == nil { // #nosec G304 -- /proc/meminfo
		for _, line := range strings.Split(string(raw), "\n") {
			if rest, ok := strings.CutPrefix(line, "MemAvailable:"); ok {
				if kb, err := strconv.ParseFloat(strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(rest), "kB")), 64); err == nil {
					point["machine_mem_available_mb"] = math.Round(kb / 1024)
				}
			}
		}
	}
}

// stop takes a last reading and summarizes every series.
func (s *sampler) stop() ResourceSummary {
	s.cancel()
	<-s.done
	err := s.read(context.Background())
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		s.failed++
		s.lastErr = err
	}
	return summarizeSeries(s.points, s.failed)
}

func summarizeSeries(points []map[string]float64, failed int) ResourceSummary {
	out := ResourceSummary{Samples: len(points), Failed: failed, Series: map[string]SeriesSummary{}}
	if len(points) == 0 {
		return out
	}
	out.Seconds = points[len(points)-1]["t"] - points[0]["t"]
	names := map[string]bool{}
	for _, p := range points {
		for k := range p {
			names[k] = k != "t"
		}
	}
	for name, use := range names {
		if !use {
			continue
		}
		var xs, ys []float64
		for _, p := range points {
			if v, ok := p[name]; ok {
				xs, ys = append(xs, p["t"]), append(ys, v)
			}
		}
		sum := SeriesSummary{First: ys[0], Last: ys[len(ys)-1], Min: ys[0], Max: ys[0]}
		var mx, my float64
		for i, y := range ys {
			sum.Min, sum.Max = math.Min(sum.Min, y), math.Max(sum.Max, y)
			mx += xs[i]
			my += y
		}
		mx, my = mx/float64(len(ys)), my/float64(len(ys))
		var num, den float64
		for i, y := range ys {
			num += (xs[i] - mx) * (y - my)
			den += (xs[i] - mx) * (xs[i] - mx)
		}
		sum.Mean = math.Round(my*1000) / 1000
		if den > 0 {
			sum.SlopePerHour = math.Round(num/den*3600*1000) / 1000
		}
		out.Series[name] = sum
	}
	return out
}

// Sample reads the sources every interval until ctx ends or d passes (zero
// is until ctx ends), writing each reading to out as a JSON line, and
// returns the summary: the standalone sampler, run beside a gateway whose
// load comes from another machine.
func Sample(ctx context.Context, o SampleOptions, d time.Duration, out io.Writer) (ResourceSummary, error) {
	if d > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, d)
		defer cancel()
	}
	s, err := startSampler(ctx, o, out)
	if err != nil {
		return ResourceSummary{}, err
	}
	<-ctx.Done()
	summary := s.stop()
	// The summary is still returned: the readings taken are worth
	// keeping. The error says the series has holes.
	if tooManyFailed(summary) {
		return summary, fmt.Errorf("sample: %d of %d readings failed, the last with: %w", summary.Failed, summary.Failed+summary.Samples, s.lastErr)
	}
	return summary, nil
}

// SummarizeSamples reads the JSON lines a sampler wrote (Sample, gwbench
// -sample) and summarizes every series, so a run whose resources were
// sampled on the target's own machine carries them in its report. A line
// that is not a sample fails: a truncated file is not read as a short run.
func SummarizeSamples(r io.Reader) (ResourceSummary, error) {
	var points []map[string]float64
	scan := bufio.NewScanner(r)
	scan.Buffer(make([]byte, 64<<10), 1<<20)
	for scan.Scan() {
		if len(scan.Bytes()) == 0 {
			continue
		}
		var point map[string]float64
		if err := json.Unmarshal(scan.Bytes(), &point); err != nil {
			return ResourceSummary{}, fmt.Errorf("samples line %d: %w", len(points)+1, err)
		}
		if _, ok := point["t"]; !ok {
			return ResourceSummary{}, fmt.Errorf("samples line %d has no time", len(points)+1)
		}
		points = append(points, point)
	}
	if err := scan.Err(); err != nil {
		return ResourceSummary{}, err
	}
	if len(points) == 0 {
		return ResourceSummary{}, errors.New("no samples")
	}
	return summarizeSeries(points, 0), nil
}
