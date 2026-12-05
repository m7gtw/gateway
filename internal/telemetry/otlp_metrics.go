package telemetry

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// MetricsExporter pushes the gateway's Prometheus series to an OTLP/HTTP
// receiver. It bridges the text the /metrics endpoint renders rather
// than keeping a second set of instruments, so both views always carry the
// same series and the same bounded labels, and no SDK dependency is added.
//
// One goroutine collects a snapshot each interval and sends it with a
// bounded timeout. Every series is cumulative, so there is no queue: a send
// still running when the next tick comes coalesces that tick, and a failed
// send drops only that snapshot (the next one carries the totals). Nothing
// here runs on the request path; collection takes the metric locks the
// /metrics scrape already takes.
type MetricsExporter struct {
	endpoint string
	protobuf bool
	interval time.Duration
	timeout  time.Duration
	collect  func(context.Context, io.Writer)
	client   *http.Client
	log      *slog.Logger
	start    uint64
	now      func() time.Time
	stop     chan context.Context
	done     chan struct{}
	// tick bounds interval sends; Shutdown cancels it so a slow send in
	// progress cannot consume the final snapshot's deadline.
	tick       context.Context
	cancelTick context.CancelFunc
	once       sync.Once
	dropped    atomic.Uint64
	failing    atomic.Bool
	exports    atomic.Uint64
}

// MetricsShutdownLimit caps the final snapshot's send at shutdown, so the
// exporter adds at most this much to the process's cleanup.
const MetricsShutdownLimit = 2 * time.Second

// NewMetricsExporter starts the exporter. collect writes the Prometheus text
// to export; it must honor its context.
func NewMetricsExporter(endpoint, protocol string, interval, timeout time.Duration, collect func(context.Context, io.Writer), log *slog.Logger) (*MetricsExporter, error) {
	if !strings.HasPrefix(endpoint, "http://") && !strings.HasPrefix(endpoint, "https://") {
		return nil, errors.New("OTLP metrics endpoint must be HTTP(S)")
	}
	if protocol != ProtocolProtobuf && protocol != ProtocolJSON {
		return nil, errors.New("OTLP protocol must be http/protobuf or http/json")
	}
	if interval <= 0 || timeout <= 0 || collect == nil {
		return nil, errors.New("OTLP metrics exporter needs a positive interval and timeout and a collector")
	}
	if log == nil {
		log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	e := &MetricsExporter{endpoint: endpoint, protobuf: protocol == ProtocolProtobuf, interval: interval, timeout: timeout, collect: collect, client: &http.Client{}, log: log, now: time.Now, stop: make(chan context.Context, 1), done: make(chan struct{})}
	e.start = uint64(e.now().UnixNano()) // #nosec G115 -- wall clock after 1970
	e.tick, e.cancelTick = context.WithCancel(context.Background())
	go e.run()
	return e, nil
}

// Dropped counts data points not delivered: the receiver was unreachable,
// timed out or rejected the batch.
func (e *MetricsExporter) Dropped() uint64 { return e.dropped.Load() }

// Exports counts snapshots the receiver accepted.
func (e *MetricsExporter) Exports() uint64 { return e.exports.Load() }

// Shutdown abandons a send in progress, sends one final snapshot bounded by
// ctx and the send timeout, and stops the exporter. It returns ctx's error
// when ctx ends first.
func (e *MetricsExporter) Shutdown(ctx context.Context) error {
	e.once.Do(func() {
		e.cancelTick()
		e.stop <- ctx
	})
	select {
	case <-e.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (e *MetricsExporter) run() {
	defer close(e.done)
	ticker := time.NewTicker(e.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			e.export(e.tick)
		case ctx := <-e.stop:
			e.export(ctx)
			return
		}
	}
}

func (e *MetricsExporter) export(parent context.Context) {
	ctx, cancel := context.WithTimeout(parent, e.timeout)
	defer cancel()
	var text bytes.Buffer
	e.collect(ctx, &text)
	families := parsePrometheusText(text.Bytes())
	points := 0
	for _, f := range families {
		points += len(f.points)
	}
	if points == 0 {
		return
	}
	now := uint64(e.now().UnixNano()) // #nosec G115 -- wall clock after 1970
	body, contentType, err := e.encode(families, now)
	if err != nil {
		e.fail(points, "encode")
		return
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.endpoint, bytes.NewReader(body))
	if err != nil {
		e.fail(points, "request")
		return
	}
	req.Header.Set("Content-Type", contentType)
	resp, err := e.client.Do(req)
	if err != nil && e.tick.Err() != nil && parent == e.tick {
		return // abandoned for the final snapshot, which carries the totals
	}
	if err != nil {
		reason := "unreachable"
		if ctx.Err() != nil {
			reason = "timeout"
		}
		e.fail(points, reason)
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	resp.Body.Close()
	if resp.StatusCode >= 300 {
		e.fail(points, "status_"+strconv.Itoa(resp.StatusCode))
		return
	}
	e.exports.Add(1)
	if e.failing.CompareAndSwap(true, false) {
		e.log.Info("otlp_metrics_export_recovered")
	}
}

// fail drops a snapshot and logs once per failure streak, with a fixed
// reason and never the endpoint (it may name a private host).
func (e *MetricsExporter) fail(points int, reason string) {
	e.dropped.Add(uint64(points)) // #nosec G115 -- points is non-negative
	if e.failing.CompareAndSwap(false, true) {
		e.log.Warn("otlp_metrics_export_failed", "reason", reason, "dropped_points", points)
	}
}

// promFamily is one parsed metric family of the gateway's own exposition.
type promFamily struct {
	name, help, kind string
	points           []promPoint
}

type promPoint struct {
	labels  []attribute
	value   float64
	count   uint64
	sum     float64
	bounds  []float64
	buckets []uint64 // cumulative, one per bound, then +Inf
}

// parsePrometheusText reads the text format the gateway itself writes:
// "# HELP", "# TYPE" and samples name{label="value",...} value. A sample of
// an unknown family, a malformed line or a non-finite value is skipped.
func parsePrometheusText(text []byte) []*promFamily {
	var out []*promFamily
	byName := map[string]*promFamily{}
	help := map[string]string{}
	// Histogram points are addressed by index: appending to a family may
	// move its points, so no pointer into them is kept.
	histograms := map[string]map[string]int{}
	scanner := bufio.NewScanner(bytes.NewReader(text))
	scanner.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(line, "# HELP ") {
			name, rest, _ := strings.Cut(strings.TrimPrefix(line, "# HELP "), " ")
			help[name] = rest
			continue
		}
		if strings.HasPrefix(line, "# TYPE ") {
			name, kind, _ := strings.Cut(strings.TrimPrefix(line, "# TYPE "), " ")
			if byName[name] == nil && (kind == "counter" || kind == "gauge" || kind == "histogram") {
				f := &promFamily{name: name, help: help[name], kind: kind}
				byName[name] = f
				out = append(out, f)
			}
			continue
		}
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		name, labels, value, ok := parseSample(line)
		if !ok {
			continue
		}
		if f := byName[name]; f != nil && f.kind != "histogram" {
			if !math.IsInf(value, 0) && !math.IsNaN(value) {
				f.points = append(f.points, promPoint{labels: labels, value: value})
			}
			continue
		}
		base, suffix := histogramBase(name)
		f := byName[base]
		if f == nil || f.kind != "histogram" {
			continue
		}
		var le string
		kept := labels[:0:0]
		for _, l := range labels {
			if l.Key == "le" {
				le = l.Value.StringValue
				continue
			}
			kept = append(kept, l)
		}
		id := labelID(kept)
		if histograms[base] == nil {
			histograms[base] = map[string]int{}
		}
		index, seen := histograms[base][id]
		if !seen {
			f.points = append(f.points, promPoint{labels: kept})
			index = len(f.points) - 1
			histograms[base][id] = index
		}
		p := &f.points[index]
		if math.IsInf(value, 0) || math.IsNaN(value) {
			continue
		}
		switch suffix {
		case "_bucket":
			if le == "+Inf" {
				continue // equals _count
			}
			bound, err := strconv.ParseFloat(le, 64)
			if err != nil || value < 0 {
				continue
			}
			p.bounds = append(p.bounds, bound)
			p.buckets = append(p.buckets, uint64(value))
		case "_sum":
			p.sum = value
		case "_count":
			if value >= 0 {
				p.count = uint64(value)
			}
		}
	}
	// Drop a histogram point whose bounds are not ascending (OTLP requires
	// strictly increasing explicit bounds).
	for _, f := range out {
		if f.kind != "histogram" {
			continue
		}
		kept := f.points[:0]
		for _, p := range f.points {
			ascending := true
			for i := 1; i < len(p.bounds); i++ {
				ascending = ascending && p.bounds[i] > p.bounds[i-1]
			}
			if ascending {
				kept = append(kept, p)
			}
		}
		f.points = kept
	}
	return out
}

func histogramBase(name string) (string, string) {
	for _, suffix := range []string{"_bucket", "_sum", "_count"} {
		if strings.HasSuffix(name, suffix) {
			return strings.TrimSuffix(name, suffix), suffix
		}
	}
	return name, ""
}

func labelID(labels []attribute) string {
	parts := make([]string, len(labels))
	for i, l := range labels {
		parts[i] = l.Key + "\x00" + l.Value.StringValue
	}
	return strings.Join(parts, "\x01")
}

// parseSample splits name{k="v",...} value. Label values are Go-quoted, the
// way the gateway writes them with %q.
func parseSample(line string) (string, []attribute, float64, bool) {
	var labels []attribute
	name := line
	rest := ""
	if i := strings.IndexAny(line, "{ "); i >= 0 {
		name, rest = line[:i], line[i:]
	}
	if strings.HasPrefix(rest, "{") {
		rest = rest[1:]
		for !strings.HasPrefix(rest, "}") {
			key, after, ok := strings.Cut(rest, "=")
			if !ok || !strings.HasPrefix(after, `"`) {
				return "", nil, 0, false
			}
			end := 1
			for end < len(after) && after[end] != '"' {
				if after[end] == '\\' {
					end++
				}
				end++
			}
			if end >= len(after) {
				return "", nil, 0, false
			}
			value, err := strconv.Unquote(after[:end+1])
			if err != nil {
				return "", nil, 0, false
			}
			labels = append(labels, attribute{Key: key, Value: anyValue{StringValue: value}})
			rest = strings.TrimPrefix(after[end+1:], ",")
		}
		rest = rest[1:]
	}
	value, err := strconv.ParseFloat(strings.TrimSpace(rest), 64)
	if err != nil || name == "" {
		return "", nil, 0, false
	}
	return name, labels, value, true
}

// unitOf derives the UCUM unit from the Prometheus name suffix.
func unitOf(name string) string {
	switch {
	case strings.HasSuffix(name, "_seconds"), strings.HasSuffix(name, "_seconds_total"):
		return "s"
	case strings.HasSuffix(name, "_bytes"):
		return "By"
	case strings.HasPrefix(name, "gateway_tokens"):
		return "{token}"
	case strings.HasPrefix(name, "gateway_cost_usd"):
		return "USD"
	}
	return ""
}

// histogramBuckets turns cumulative Prometheus buckets into OTLP per-bucket
// counts, the last one being the +Inf overflow.
func histogramBuckets(p promPoint) []uint64 {
	out := make([]uint64, len(p.buckets)+1)
	var previous uint64
	for i, cumulative := range p.buckets {
		if cumulative >= previous {
			out[i] = cumulative - previous
			previous = cumulative
		}
	}
	if p.count >= previous {
		out[len(p.buckets)] = p.count - previous
	}
	return out
}

func (e *MetricsExporter) encode(families []*promFamily, now uint64) ([]byte, string, error) {
	if e.protobuf {
		return encodeMetricsProtobuf(families, e.start, now), "application/x-protobuf", nil
	}
	b, err := encodeMetricsJSON(families, e.start, now)
	return b, "application/json", err
}

// encodeMetricsProtobuf builds collector/metrics/v1 ExportMetricsServiceRequest
// with the field numbers of opentelemetry-proto v1 metrics/v1: Metric (name
// 1, description 2, unit 3, gauge 5, sum 7, histogram 9), Sum (data_points 1,
// aggregation_temporality 2, is_monotonic 3), Histogram (data_points 1,
// aggregation_temporality 2), NumberDataPoint (start_time_unix_nano 2,
// time_unix_nano 3, as_double 4, attributes 7) and HistogramDataPoint
// (start 2, time 3, count 4, sum 5, bucket_counts 6, explicit_bounds 7,
// attributes 9). Temporality is CUMULATIVE (2) throughout.
func encodeMetricsProtobuf(families []*promFamily, start, now uint64) []byte {
	var out protoBuffer
	out.message(1, func(resourceMetrics *protoBuffer) { // resource_metrics
		resourceMetrics.resourceAndScope(2, func(scopeMetrics *protoBuffer) { // scope_metrics
			for _, f := range families {
				if len(f.points) == 0 {
					continue
				}
				scopeMetrics.message(2, func(metric *protoBuffer) { // metrics
					metric.string(1, f.name)
					if f.help != "" {
						metric.string(2, f.help)
					}
					if unit := unitOf(f.name); unit != "" {
						metric.string(3, unit)
					}
					number := func(points *protoBuffer) {
						for _, p := range f.points {
							points.message(1, func(dp *protoBuffer) {
								if f.kind == "counter" {
									dp.fixed64(2, start)
								}
								dp.fixed64(3, now)
								dp.fixed64(4, math.Float64bits(p.value))
								dp.attributes(7, p.labels)
							})
						}
					}
					switch f.kind {
					case "gauge":
						metric.message(5, number)
					case "counter":
						metric.message(7, func(sum *protoBuffer) {
							number(sum)
							sum.varint(2, 2) // AGGREGATION_TEMPORALITY_CUMULATIVE
							sum.varint(3, 1) // is_monotonic
						})
					case "histogram":
						metric.message(9, func(h *protoBuffer) {
							for _, p := range f.points {
								h.message(1, func(dp *protoBuffer) {
									dp.fixed64(2, start)
									dp.fixed64(3, now)
									dp.fixed64(4, p.count)
									dp.fixed64(5, math.Float64bits(p.sum))
									var counts, bounds []byte
									for _, c := range histogramBuckets(p) {
										counts = binary.LittleEndian.AppendUint64(counts, c)
									}
									for _, b := range p.bounds {
										bounds = binary.LittleEndian.AppendUint64(bounds, math.Float64bits(b))
									}
									dp.bytes(6, counts)
									if len(bounds) > 0 {
										dp.bytes(7, bounds)
									}
									dp.attributes(9, p.labels)
								})
							}
							h.varint(2, 2)
						})
					}
				})
			}
		})
	})
	return out
}

// encodeMetricsJSON builds the OTLP/JSON form of the same request: 64-bit
// integers as decimal strings, enums as numbers.
func encodeMetricsJSON(families []*promFamily, start, now uint64) ([]byte, error) {
	startText, nowText := strconv.FormatUint(start, 10), strconv.FormatUint(now, 10)
	metrics := []any{}
	for _, f := range families {
		if len(f.points) == 0 {
			continue
		}
		m := map[string]any{"name": f.name}
		if f.help != "" {
			m["description"] = f.help
		}
		if unit := unitOf(f.name); unit != "" {
			m["unit"] = unit
		}
		points := []any{}
		for _, p := range f.points {
			attrs := p.labels
			if attrs == nil {
				attrs = []attribute{}
			}
			dp := map[string]any{"attributes": attrs, "timeUnixNano": nowText}
			switch f.kind {
			case "histogram":
				dp["startTimeUnixNano"] = startText
				dp["count"] = strconv.FormatUint(p.count, 10)
				dp["sum"] = p.sum
				counts := []string{}
				for _, c := range histogramBuckets(p) {
					counts = append(counts, strconv.FormatUint(c, 10))
				}
				dp["bucketCounts"] = counts
				bounds := p.bounds
				if bounds == nil {
					bounds = []float64{}
				}
				dp["explicitBounds"] = bounds
			case "counter":
				dp["startTimeUnixNano"] = startText
				dp["asDouble"] = p.value
			default:
				dp["asDouble"] = p.value
			}
			points = append(points, dp)
		}
		switch f.kind {
		case "gauge":
			m["gauge"] = map[string]any{"dataPoints": points}
		case "counter":
			m["sum"] = map[string]any{"dataPoints": points, "aggregationTemporality": 2, "isMonotonic": true}
		case "histogram":
			m["histogram"] = map[string]any{"dataPoints": points, "aggregationTemporality": 2}
		}
		metrics = append(metrics, m)
	}
	return json.Marshal(map[string]any{"resourceMetrics": []any{map[string]any{
		"resource":     map[string]any{"attributes": resourceAttributes()},
		"scopeMetrics": []any{map[string]any{"scope": map[string]string{"name": "m7gtw"}, "metrics": metrics}},
	}}})
}
