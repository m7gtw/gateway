package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
)

type spanData struct {
	Builds                  json.RawMessage
	Loads                   []json.RawMessage `json:"load_runs"`
	Reads, Outages, Storage []json.RawMessage
}
type point struct {
	Stream      bool
	Concurrency int
}
type loadRun struct {
	Stream           bool
	Concurrency, Rep int
	Slot             string
	Errors           int64
	P50, P99, RPS    float64
	Gateway          float64 `json:"gw_cpu_us"`
	Postgres         float64 `json:"pg_cpu_us"`
	WalRecords       float64 `json:"wal_records"`
	WalBytes         float64 `json:"wal_bytes"`
	Clickhouse       float64 `json:"ch_cpu_us"`
}

func (r loadRun) metrics() [8]float64 {
	return [8]float64{r.P50, r.P99, r.RPS, r.Gateway, r.Postgres, r.WalRecords, r.WalBytes, r.Clickhouse}
}
func (p point) String() string {
	mode := "buffered"
	if p.Stream {
		mode = "streamed"
	}
	return fmt.Sprintf("%s c=%d", mode, p.Concurrency)
}

var points = []point{{false, 8}, {false, 32}, {true, 8}, {true, 32}}

func summary(values []float64, places int, percent bool) string {
	if len(values) == 0 {
		return "—"
	}
	slices.Sort(values)
	n := len(values)
	median := values[n/2]
	if n%2 == 0 {
		median = (values[n/2-1] + median) / 2
	}
	format := func(v float64) string {
		if percent {
			return fmt.Sprintf("%+.1f%%", v)
		}
		return number(v, places)
	}
	return fmt.Sprintf("%s [%s–%s]", format(median), format(values[0]), format(values[n-1]))
}
func loadTables(w io.Writer, d spanData) error {
	builds, err := decode[map[string]string](d.Builds, "a b c")
	if err != nil {
		return err
	}
	runs, err := records[loadRun](d.Loads, "slot stream concurrency rep errors p50 p99 rps gw_cpu_us pg_cpu_us wal_records wal_bytes ch_cpu_us")
	if err != nil {
		return err
	}
	type group struct {
		point
		slot string
	}
	type runKey struct {
		group
		rep int
	}
	byGroup := map[group][]loadRun{}
	first := map[runKey]loadRun{}
	reps := map[int]bool{}
	var failures int64
	for _, r := range runs {
		g := group{point{r.Stream, r.Concurrency}, r.Slot}
		byGroup[g] = append(byGroup[g], r)
		key := runKey{g, r.Rep}
		if _, ok := first[key]; !ok {
			first[key] = r
		}
		reps[r.Rep] = true
		failures += r.Errors
	}
	fmt.Fprintln(w, "### Load: medians of the repetitions, ranges in brackets\n\n| Point | Build | p50 ms | p99 ms | req/s | gateway CPU µs/req | PostgreSQL CPU µs/req | WAL records/req | WAL bytes/req | ClickHouse CPU µs/req |\n|---|---|---|---|---|---|---|---|---|---|")
	for _, p := range points {
		for _, slot := range []string{"a", "b", "c"} {
			rs := byGroup[group{p, slot}]
			if len(rs) == 0 {
				continue
			}
			cells := []string{p.String(), builds[slot]}
			for i, places := range []int{2, 2, 0, 0, 0, 1, 0, 0} {
				vals := make([]float64, 0, len(rs))
				for _, r := range rs {
					vals = append(vals, r.metrics()[i])
				}
				cells = append(cells, summary(vals, places, false))
			}
			fmt.Fprintf(w, "| %s |\n", strings.Join(cells, " | "))
		}
	}
	fmt.Fprintf(w, "\n### Load: change against the first baseline run of the same repetition (median [range])\n\n`A/A` is the baseline's second run, so it measures the noise.\n\n| Point | Δ | A/A | %s | %s |\n|---|---|---|---|---|\n", builds["b"], builds["c"])
	for _, metric := range []struct {
		index int
		name  string
	}{{1, "p99"}, {0, "p50"}, {2, "req/s"}, {3, "gateway CPU/req"}, {4, "PostgreSQL CPU/req"}, {5, "WAL records/req"}} {
		for _, p := range points {
			cells := []string{p.String(), metric.name}
			for _, slot := range []string{"a2", "b", "c"} {
				var deltas []float64
				for rep := range reps {
					base, b := first[runKey{group{p, "a"}, rep}]
					cand, c := first[runKey{group{p, slot}, rep}]
					baseline := base.metrics()[metric.index]
					if b && c && baseline != 0 {
						deltas = append(deltas, (cand.metrics()[metric.index]/baseline-1)*100)
					}
				}
				cells = append(cells, summary(deltas, 1, true))
			}
			fmt.Fprintf(w, "| %s |\n", strings.Join(cells, " | "))
		}
	}
	fmt.Fprintf(w, "\nRuns: %d, responses with an error: %d.\n", len(runs), failures)
	return nil
}

type latency struct {
	P50 float64 `json:"p50_ms"`
	P95 float64 `json:"p95_ms"`
	P99 float64 `json:"p99_ms"`
}
type readPoint struct {
	Engine         string
	Spans          int64 `json:"stored_spans"`
	Trace, Journey json.RawMessage
	Request        json.RawMessage `json:"request_trace"`
}
type storage struct {
	Engine       string
	Bytes, Spans int64
}

func spanReads(w io.Writer, d spanData) error {
	reads, err := records[readPoint](d.Reads, "stored_spans engine trace journey request_trace")
	if err != nil {
		return err
	}
	fmt.Fprintln(w, "\n### Read latency through the admin API (sequential reads of real traces, ms)\n\n| Stored spans | Engine | `GET /traces/{id}` p50 | p95 | p99 | journey p50 | p95 | p99 | `GET /requests/{id}/trace` p50 | p99 |\n|---|---|---|---|---|---|---|---|---|---|")
	for _, r := range reads {
		cells := []string{integer(r.Spans), r.Engine}
		for i, raw := range []json.RawMessage{r.Trace, r.Journey, r.Request} {
			fields := "p50_ms p99_ms"
			if i != 2 {
				fields += " p95_ms"
			}
			l, err := decode[latency](raw, fields)
			if err != nil {
				return err
			}
			cells = append(cells, number(l.P50, 1))
			if i != 2 {
				cells = append(cells, number(l.P95, 1))
			}
			cells = append(cells, number(l.P99, 1))
		}
		fmt.Fprintf(w, "| %s |\n", strings.Join(cells, " | "))
	}
	if len(d.Storage) == 0 {
		return nil
	}
	stores, err := records[storage](d.Storage, "engine bytes spans")
	if err != nil {
		return err
	}
	fmt.Fprintln(w, "\n### Storage per span\n\n| Engine | Stored spans | Bytes on disk | Bytes per span |\n|---|---|---|---|")
	for _, s := range stores {
		if s.Spans <= 0 {
			return errors.New("storage needs a positive span count")
		}
		fmt.Fprintf(w, "| %s | %s | %s | %s |\n", s.Engine, integer(s.Spans), integer(s.Bytes), number(float64(s.Bytes)/float64(s.Spans), 0))
	}
	return nil
}

type outage struct {
	Fault, Recovered          string
	Last                      string `json:"last_error"`
	Requests, Errors, Written int64
	P50, P99                  float64
	Dropped                   int64 `json:"dropped_write_failed"`
	Queue                     int64 `json:"dropped_queue_full"`
	Batches                   int64 `json:"failed_batches"`
}

func spanEngines(w io.Writer, raw []byte) error {
	d, err := decode[spanData](raw, "builds load_runs reads outages storage?")
	if err != nil {
		return err
	}
	if err := loadTables(w, d); err != nil {
		return err
	}
	if err := spanReads(w, d); err != nil {
		return err
	}
	outages, err := records[outage](d.Outages, "fault requests errors p50 p99 written dropped_write_failed dropped_queue_full failed_batches last_error recovered")
	if err != nil {
		return err
	}
	fmt.Fprintln(w, "\n### Analytics store outage under load\n\n| Fault | Requests | Errors | p50 ms | p99 ms | written | dropped (write failed) | dropped (queue full) | failed batches | last error during the fault | written again after |\n|---|---|---|---|---|---|---|---|---|---|---|")
	for _, o := range outages {
		fmt.Fprintf(w, "| %s | %s | %d | %s | %s | %s | %s | %s | %d | `%s` | %s |\n", o.Fault, integer(o.Requests), o.Errors, number(o.P50, 2), number(o.P99, 2), integer(o.Written), integer(o.Dropped), integer(o.Queue), o.Batches, o.Last, o.Recovered)
	}
	return nil
}
