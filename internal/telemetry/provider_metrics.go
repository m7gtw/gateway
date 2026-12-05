package telemetry

import (
	"bufio"
	"bytes"
	"fmt"
	"github.com/m7gtw/gateway/internal/lazyregexp"
	"io"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// Provider metrics: a self-hosted model server (vLLM, llama.cpp)
// publishes its own Prometheus series, which say what the gateway cannot
// observe from outside: the server's queue, its cache, its batch. The
// gateway scrapes them on an interval, behind the provider_metrics_scrape
// flag, and writes the last good snapshot of each provider into its own
// /metrics text with a provider label. The OTLP metrics exporter re-parses
// that text, so the same series reach OTLP with no second path.
//
// The text comes from a server the gateway does not control, so everything
// here is bounded: families by an allowlist of name prefixes, series per
// provider, labels per series, label and help lengths. What is over a bound
// is dropped and counted, never cut into a different series.

const (
	// ProviderMetricsMaxBody bounds one scrape answer.
	ProviderMetricsMaxBody       = 1 << 20
	providerMetricsMaxLabels     = 16
	providerMetricsMaxLabelValue = 128
	providerMetricsMaxHelp       = 200
	// ProviderMetricsLabel is the label that names the scraped provider; a
	// label of that name coming from the server is renamed, as Prometheus
	// does when a scrape label collides.
	ProviderMetricsLabel         = "provider"
	providerMetricsExportedLabel = "exported_provider"
	// ProviderMetricsReservedPrefix is the gateway's own namespace: a
	// scraped family may never use it.
	ProviderMetricsReservedPrefix = "gateway_"
)

var (
	providerMetricName  = lazyregexp.New(`^[a-zA-Z_:][a-zA-Z0-9_:]{0,199}$`)
	providerMetricLabel = lazyregexp.New(`^[a-zA-Z_][a-zA-Z0-9_]{0,63}$`)
)

// ProviderMetricFamily is one scraped family: its samples are already
// rendered without the provider label, as name, label text and value.
type ProviderMetricFamily struct {
	Name, Help, Kind string
	Samples          []ProviderMetricSample
}

// ProviderMetricSample is one series line of a family. Labels is the
// rendered label list without braces (`a="b",c="d"`), possibly empty.
type ProviderMetricSample struct {
	Name, Labels, Value string
}

// ParseProviderMetrics reads a Prometheus text exposition and keeps the
// counter, gauge and histogram families whose name starts with one of the
// allowed prefixes, up to maxSeries sample lines in the order the server
// wrote them. A family that does not fit whole is dropped whole, so a
// histogram never loses some of its buckets. dropped counts the sample
// lines left out for any reason except a name outside the allowlist, which
// is the operator's choice and not a loss.
//
// A line longer than the scanner's bound fails the whole scrape (err): what
// follows it cannot be trusted to be whole.
func ParseProviderMetrics(text []byte, allow []string, maxSeries int) (families []ProviderMetricFamily, kept, dropped int, err error) {
	type pending struct {
		ProviderMetricFamily
		bad  int
		seen map[string]bool
	}
	var order []*pending
	byName := map[string]*pending{}
	help := map[string]string{}
	allowed := func(name string) bool {
		if strings.HasPrefix(name, ProviderMetricsReservedPrefix) || !providerMetricName.MatchString(name) {
			return false
		}
		for _, prefix := range allow {
			if prefix != "" && strings.HasPrefix(name, prefix) {
				return true
			}
		}
		return false
	}
	scanner := bufio.NewScanner(bytes.NewReader(text))
	scanner.Buffer(make([]byte, 0, 64<<10), 256<<10)
	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(line, "# HELP ") {
			name, rest, _ := strings.Cut(strings.TrimPrefix(line, "# HELP "), " ")
			if len(help) < 4096 {
				help[name] = rest
			}
			continue
		}
		if strings.HasPrefix(line, "# TYPE ") {
			name, kind, _ := strings.Cut(strings.TrimPrefix(line, "# TYPE "), " ")
			kind = strings.TrimSpace(kind)
			if byName[name] == nil && allowed(name) && (kind == "counter" || kind == "gauge" || kind == "histogram") {
				f := &pending{ProviderMetricFamily: ProviderMetricFamily{Name: name, Help: boundedHelp(help[name]), Kind: kind}}
				byName[name] = f
				order = append(order, f)
			}
			continue
		}
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		name, labels, value, ok := parseSample(stripSampleTimestamp(line))
		if !ok {
			continue
		}
		f := byName[name]
		if f == nil || f.Kind == "histogram" {
			base, suffix := histogramBase(name)
			f = byName[base]
			if f == nil || f.Kind != "histogram" || suffix == "" {
				// A sample of no kept family: outside the allowlist, of a
				// kind not kept (summary, untyped) or before its TYPE line.
				continue
			}
		}
		rendered, ok := renderProviderLabels(labels)
		if !ok || math.IsNaN(value) || f.Kind != "histogram" && math.IsInf(value, 0) {
			f.bad++
			continue
		}
		// A series the server repeats is kept once.
		id := name + "\x00" + rendered
		if f.seen[id] {
			f.bad++
			continue
		}
		if f.seen == nil {
			f.seen = map[string]bool{}
		}
		f.seen[id] = true
		f.Samples = append(f.Samples, ProviderMetricSample{Name: name, Labels: rendered, Value: strconv.FormatFloat(value, 'g', -1, 64)})
	}
	if err := scanner.Err(); err != nil {
		return nil, 0, 0, err
	}
	for _, f := range order {
		dropped += f.bad
		if len(f.Samples) == 0 {
			continue
		}
		if kept+len(f.Samples) > maxSeries {
			dropped += len(f.Samples)
			continue
		}
		kept += len(f.Samples)
		families = append(families, f.ProviderMetricFamily)
	}
	return families, kept, dropped, nil
}

// stripSampleTimestamp removes the optional timestamp after a sample value.
func stripSampleTimestamp(line string) string {
	head, tail := "", line
	if i := strings.LastIndexByte(line, '}'); i >= 0 {
		head, tail = line[:i+1], line[i+1:]
	} else if i := strings.IndexByte(line, ' '); i >= 0 {
		head, tail = line[:i], line[i:]
	}
	fields := strings.Fields(tail)
	if len(fields) == 0 {
		return line
	}
	return head + " " + fields[0]
}

func boundedHelp(help string) string {
	help = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, help)
	return cutUTF8(help, providerMetricsMaxHelp)
}

func cutUTF8(v string, limit int) string {
	if len(v) <= limit {
		return v
	}
	v = v[:limit]
	for len(v) > 0 && !utf8.ValidString(v) {
		v = v[:len(v)-1]
	}
	return v
}

// renderProviderLabels renders a sample's labels, sorted by name, with the
// provider label renamed. It refuses, rather than alters, a sample with too
// many labels, an invalid or repeated label name, a value over the length
// bound or a value with a control character: a value cut short could become
// another series, and only the three escapes of the Prometheus text format
// (backslash, quote, line feed) are ever written.
func renderProviderLabels(labels []attribute) (string, bool) {
	if len(labels) > providerMetricsMaxLabels {
		return "", false
	}
	type pair struct{ key, value string }
	pairs := make([]pair, 0, len(labels))
	seen := map[string]bool{}
	for _, l := range labels {
		key, value := l.Key, l.Value.StringValue
		if !providerMetricLabel.MatchString(key) || strings.HasPrefix(key, "__") {
			return "", false
		}
		if key == ProviderMetricsLabel {
			key = providerMetricsExportedLabel
		}
		if seen[key] || len(value) > providerMetricsMaxLabelValue || !utf8.ValidString(value) {
			return "", false
		}
		for _, r := range value {
			if r != '\n' && (r < 0x20 || r == 0x7f) {
				return "", false
			}
		}
		seen[key] = true
		pairs = append(pairs, pair{key, value})
	}
	sort.Slice(pairs, func(i, j int) bool { return pairs[i].key < pairs[j].key })
	var b strings.Builder
	for i, p := range pairs {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(p.key)
		b.WriteString(`="`)
		b.WriteString(providerLabelEscaper.Replace(p.value))
		b.WriteByte('"')
	}
	return b.String(), true
}

var providerLabelEscaper = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)

// ProviderMetricsStatus is what the gateway knows about one provider's
// scrape, for the admin API and the gateway's own series.
type ProviderMetricsStatus struct {
	Provider string `json:"provider_id"`
	Up       bool   `json:"up"`
	// Reason is a fixed word when the last scrape failed: transport,
	// timeout, status, too_large, redirect, credential or empty_answer.
	Reason        string     `json:"reason,omitempty"`
	Series        int        `json:"series"`
	Dropped       uint64     `json:"dropped_series_total"`
	Scrapes       uint64     `json:"scrapes_total"`
	Failures      uint64     `json:"failed_scrapes_total"`
	LastScrapeAt  *time.Time `json:"last_scrape_at,omitempty"`
	LastSuccessAt *time.Time `json:"last_success_at,omitempty"`
}

type providerMetricsEntry struct {
	status   ProviderMetricsStatus
	families []ProviderMetricFamily
}

// ProviderMetrics holds the last scrape of each provider. A failed scrape
// drops that provider's series: a stale queue length is worse than none.
type ProviderMetrics struct {
	mu      sync.Mutex
	entries map[string]*providerMetricsEntry
}

func NewProviderMetrics() *ProviderMetrics {
	return &ProviderMetrics{entries: map[string]*providerMetricsEntry{}}
}

// Retain forgets every provider not in ids: one that was removed, or whose
// scrape was turned off. An empty list forgets everything.
func (m *ProviderMetrics) Retain(ids []string) {
	keep := map[string]bool{}
	for _, id := range ids {
		keep[id] = true
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for id := range m.entries {
		if !keep[id] {
			delete(m.entries, id)
		}
	}
}

// Value sums the samples of one family in the provider's last good scrape
// (a gauge such as the requests a model server is running, over its label
// sets). ok is false when there is no such family: never scraped, the
// scrape failed, or the server does not publish it.
func (m *ProviderMetrics) Value(id, family string) (value float64, ok bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e := m.entries[id]
	if e == nil || !e.status.Up {
		return 0, false
	}
	for _, f := range e.families {
		if f.Name != family {
			continue
		}
		for _, s := range f.Samples {
			if v, err := strconv.ParseFloat(s.Value, 64); err == nil && s.Name == family {
				value += v
				ok = true
			}
		}
	}
	return value, ok
}

func (m *ProviderMetrics) entry(id string) *providerMetricsEntry {
	e := m.entries[id]
	if e == nil {
		e = &providerMetricsEntry{status: ProviderMetricsStatus{Provider: id}}
		m.entries[id] = e
	}
	return e
}

// Succeeded stores a provider's scrape.
func (m *ProviderMetrics) Succeeded(id string, at time.Time, families []ProviderMetricFamily, kept, dropped int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e := m.entry(id)
	e.families = families
	e.status.Up, e.status.Reason, e.status.Series = true, "", kept
	e.status.Dropped += uint64(max(dropped, 0)) // #nosec G115 -- a count of lines
	e.status.Scrapes++
	e.status.LastScrapeAt, e.status.LastSuccessAt = &at, &at
}

// Failed records a failed scrape and drops the provider's series. It
// reports whether the provider was up before, so the caller logs the
// transition once instead of every interval.
func (m *ProviderMetrics) Failed(id string, at time.Time, reason string) (wasUp bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e := m.entry(id)
	wasUp = e.status.Up || e.status.Scrapes == 0
	e.families = nil
	e.status.Up, e.status.Reason, e.status.Series = false, reason, 0
	e.status.Scrapes++
	e.status.Failures++
	e.status.LastScrapeAt = &at
	return wasUp
}

// Statuses lists the providers scraped so far, by ID.
func (m *ProviderMetrics) Statuses() []ProviderMetricsStatus {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]ProviderMetricsStatus, 0, len(m.entries))
	for _, e := range m.entries {
		out = append(out, e.status)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Provider < out[j].Provider })
	return out
}

// Write renders the gateway's own scrape series and then every provider's
// families, each family once with the samples of all its providers. Two
// providers that disagree on a family's kind keep the first one's (by
// provider ID); the other's samples of that family are left out.
func (m *ProviderMetrics) Write(w io.Writer) {
	m.mu.Lock()
	ids := make([]string, 0, len(m.entries))
	for id := range m.entries {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	statuses := make([]ProviderMetricsStatus, 0, len(ids))
	type merged struct {
		help, kind string
		lines      []string
	}
	var order []string
	byName := map[string]*merged{}
	conflicts := map[string]int{}
	for _, id := range ids {
		e := m.entries[id]
		statuses = append(statuses, e.status)
		label := ProviderMetricsLabel + "=" + strconv.Quote(id)
		for _, f := range e.families {
			g := byName[f.Name]
			if g == nil {
				g = &merged{help: f.Help, kind: f.Kind}
				byName[f.Name] = g
				order = append(order, f.Name)
			}
			if g.kind != f.Kind {
				conflicts[id] += len(f.Samples)
				continue
			}
			for _, s := range f.Samples {
				labels := label
				if s.Labels != "" {
					labels += "," + s.Labels
				}
				g.lines = append(g.lines, s.Name+"{"+labels+"} "+s.Value)
			}
		}
	}
	m.mu.Unlock()
	if len(statuses) == 0 {
		return
	}
	fmt.Fprintln(w, "# HELP gateway_provider_metrics_up 1 while the last scrape of a provider's own metrics succeeded, 0 after a failed one (its series are then left out).")
	fmt.Fprintln(w, "# TYPE gateway_provider_metrics_up gauge")
	for _, s := range statuses {
		up := 0
		if s.Up {
			up = 1
		}
		fmt.Fprintf(w, "gateway_provider_metrics_up{provider=%q} %d\n", s.Provider, up)
	}
	fmt.Fprintln(w, "# HELP gateway_provider_metrics_series Series kept from the last scrape of a provider's own metrics.")
	fmt.Fprintln(w, "# TYPE gateway_provider_metrics_series gauge")
	for _, s := range statuses {
		fmt.Fprintf(w, "gateway_provider_metrics_series{provider=%q} %d\n", s.Provider, max(s.Series-conflicts[s.Provider], 0))
	}
	fmt.Fprintln(w, "# HELP gateway_provider_metrics_scrapes_total Scrapes of a provider's own metrics by result.")
	fmt.Fprintln(w, "# TYPE gateway_provider_metrics_scrapes_total counter")
	for _, s := range statuses {
		fmt.Fprintf(w, "gateway_provider_metrics_scrapes_total{provider=%q,result=\"ok\"} %d\n", s.Provider, s.Scrapes-s.Failures)
		fmt.Fprintf(w, "gateway_provider_metrics_scrapes_total{provider=%q,result=\"failed\"} %d\n", s.Provider, s.Failures)
	}
	fmt.Fprintln(w, "# HELP gateway_provider_metrics_dropped_series_total Series of a provider's own metrics left out for a bound: the series limit, too many labels, an invalid or over-long label, a repeated series or a value that is not a number.")
	fmt.Fprintln(w, "# TYPE gateway_provider_metrics_dropped_series_total counter")
	for _, s := range statuses {
		fmt.Fprintf(w, "gateway_provider_metrics_dropped_series_total{provider=%q} %d\n", s.Provider, s.Dropped)
	}
	for _, name := range order {
		g := byName[name]
		if len(g.lines) == 0 {
			continue
		}
		if g.help != "" {
			fmt.Fprintf(w, "# HELP %s %s\n", name, g.help)
		}
		fmt.Fprintf(w, "# TYPE %s %s\n", name, g.kind)
		for _, line := range g.lines {
			fmt.Fprintln(w, line)
		}
	}
}
