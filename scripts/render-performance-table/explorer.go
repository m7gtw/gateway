package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
)

const database = "database"
const analytics = "analytics_store"

var engineName = map[string]string{database: "PostgreSQL", analytics: "the analytics store"}

type explorerData struct {
	Runs                   []json.RawMessage
	Traces, Sessions, Days int64
	EndUsers               int64 `json:"end_users"`
	Reads                  int64 `json:"runs_per_case"`
}
type measurement struct {
	Name  string
	Rows  int64
	Index bool
	P50   float64 `json:"p50_ms"`
	P95   float64 `json:"p95_ms"`
}
type readKey struct {
	name  string
	index bool
}
type readRun struct {
	Engine, Variant     string
	Rows, Traces, Spans int64
	Hours               float64 `json:"window_hours"`
	Write               float64 `json:"write_seconds"`
	Build               float64 `json:"index_build_seconds"`
	Load                float64 `json:"load_seconds"`
	Reads               int64   `json:"runs_per_case"`
	Figures             []json.RawMessage
	order               []measurement
	byName              map[readKey]measurement
}

func readRuns(raw []byte, metadata, runFields, figureFields string) (explorerData, []readRun, error) {
	d, err := decode[explorerData](raw, "runs "+metadata)
	if err != nil {
		return d, nil, err
	}
	runs, err := records[readRun](d.Runs, "engine figures "+runFields)
	if err != nil {
		return d, nil, err
	}
	for i := range runs {
		r := &runs[i]
		if _, ok := engineName[r.Engine]; !ok {
			return d, nil, fmt.Errorf("unknown engine %q", r.Engine)
		}
		r.order, err = records[measurement](r.Figures, "name rows p50_ms p95_ms "+figureFields)
		if err != nil {
			return d, nil, err
		}
		r.byName = make(map[readKey]measurement, len(r.order))
		for _, f := range r.order {
			k := readKey{f.Name, f.Index}
			if _, exists := r.byName[k]; exists || f.Name == "" {
				return d, nil, fmt.Errorf("empty or repeated read %q in %s", f.Name, r.Engine)
			}
			r.byName[k] = f
		}
	}
	return d, runs, nil
}

func compareReads(w io.Writer, first readRun, others []readRun, allowLogDifference bool) error {
	for _, f := range first.order {
		values := []string{title(f.Name), integer(f.Rows)}
		for _, r := range others {
			m, ok := r.byName[readKey{f.Name, false}]
			if !ok {
				return fmt.Errorf("missing read %q for %s", f.Name, r.Engine)
			}
			if m.Rows != f.Rows && !(allowLogDifference && strings.HasPrefix(f.Name, "detail: the Logs")) {
				return fmt.Errorf("%s: the engines answered different row counts", f.Name)
			}
			values = append(values, ms(m.P50), ms(m.P95))
		}
		fmt.Fprintf(w, "| %s |\n", strings.Join(values, " | "))
	}
	return nil
}
func explorer(w io.Writer, raw []byte) error {
	_, runs, err := readRuns(raw, "", "traces spans window_hours write_seconds runs_per_case", "")
	if err != nil {
		return err
	}
	groups := map[int64]map[string]readRun{}
	for _, r := range runs {
		if groups[r.Traces] == nil {
			groups[r.Traces] = map[string]readRun{}
		}
		if _, ok := groups[r.Traces][r.Engine]; ok {
			return fmt.Errorf("%d traces: duplicate engine", r.Traces)
		}
		groups[r.Traces][r.Engine] = r
	}
	for i, size := range slices.Sorted(maps.Keys(groups)) {
		db, ok := groups[size][database]
		other, found := groups[size][analytics]
		if !ok || !found || db.Spans != other.Spans {
			return fmt.Errorf("%d traces: require matching runs for both engines", size)
		}
		if i > 0 {
			fmt.Fprintln(w)
		}
		fmt.Fprintf(w, "### %s traces, %s spans over %.0f hours\n\n", integer(size), integer(db.Spans), db.Hours)
		fmt.Fprintln(w, "| Read | Rows matched or returned | PostgreSQL p50 (ms) | PostgreSQL p95 (ms) | Analytics store p50 (ms) | Analytics store p95 (ms) |\n| --- | ---: | ---: | ---: | ---: | ---: |")
		if err := compareReads(w, db, []readRun{db, other}, true); err != nil {
			return err
		}
		fmt.Fprintf(w, "\nWriting the data took %.0f s on PostgreSQL and %.0f s on the analytics store; each read ran %d times after one warm-up.\n", db.Write, other.Write, db.Reads)
	}
	return nil
}
func promptTraffic(w io.Writer, raw []byte) error {
	d, runs, err := readRuns(raw, "runs_per_case", "rows write_seconds index_build_seconds", "index")
	if err != nil {
		return err
	}
	for i, r := range runs {
		if i > 0 {
			fmt.Fprintln(w)
		}
		fmt.Fprintf(w, "### %s, %s requests\n\n", title(engineName[r.Engine]), integer(r.Rows))
		fmt.Fprintln(w, "| Read | Rows matched | Without index p50 (ms) | Without index p95 (ms) | With index p50 (ms) | With index p95 (ms) |\n| --- | ---: | ---: | ---: | ---: | ---: |")
		for _, f := range r.order {
			other, ok := r.byName[readKey{f.Name, !f.Index}]
			if !ok || other.Rows != f.Rows {
				return fmt.Errorf("%s: indexed and unindexed results differ or are missing", f.Name)
			}
			if f.Index {
				continue
			}
			fmt.Fprintf(w, "| %s | %s | %s | %s | %s | %s |\n", title(f.Name), integer(f.Rows), ms(f.P50), ms(f.P95), ms(other.P50), ms(other.P95))
		}
		fmt.Fprintf(w, "\nWriting the data took %.0f s and building the indexes %.1f s; each read ran %d times after one warm-up.\n", r.Write, r.Build, d.Reads)
	}
	return nil
}
func sessions(w io.Writer, raw []byte) error {
	d, runs, err := readRuns(raw, "traces sessions end_users days runs_per_case", "variant load_seconds", "")
	if err != nil {
		return err
	}
	var groups = map[[2]string]readRun{}
	for _, r := range runs {
		groups[[2]string{r.Engine, r.Variant}] = r
	}
	db, b := groups[[2]string{database, "read_time"}]
	roll, r := groups[[2]string{database, "rollup"}]
	ch, c := groups[[2]string{analytics, ""}]
	if !b || !r || !c || len(runs) != 3 {
		return errors.New("expected database read_time, database rollup and analytics store runs")
	}
	fmt.Fprintf(w, "### %s traces, %s sessions, %s end users, 2 teams in 2 organizations, %d days\n\n", integer(d.Traces), integer(d.Sessions), integer(d.EndUsers), d.Days)
	fmt.Fprintln(w, "| Read | Rows | PostgreSQL, summed on read p50 (ms) | p95 (ms) | PostgreSQL, with the rollup p50 (ms) | p95 (ms) | Analytics store p50 (ms) | p95 (ms) |\n| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |")
	if err := compareReads(w, roll, []readRun{db, roll, ch}, false); err != nil {
		return err
	}
	fmt.Fprintf(w, "\nLoading the data took %.0f s, %.0f s and %.0f s; each read ran %d times after one warm-up. A page asks for 51 rows (50 and one to know whether a page follows).\n", db.Load, roll.Load, ch.Load, d.Reads)
	return nil
}

type ingestRun struct {
	Engine                       string
	Uploads, Concurrency, Failed int64
	Spans                        int64   `json:"spans_per_upload"`
	SpansPS                      float64 `json:"spans_per_second"`
	UploadsPS                    float64 `json:"uploads_per_second"`
	P50                          float64 `json:"p50_ms"`
	P95                          float64 `json:"p95_ms"`
	P99                          float64 `json:"p99_ms"`
	Max                          float64 `json:"max_ms"`
	CPU                          string  `json:"database_cpu"`
}

func ingest(w io.Writer, raw []byte) error {
	d, err := decode[explorerData](raw, "runs")
	if err != nil {
		return err
	}
	runs, err := records[ingestRun](d.Runs, "engine uploads spans_per_upload concurrency spans_per_second uploads_per_second p50_ms p95_ms p99_ms max_ms database_cpu failed")
	if err != nil {
		return err
	}
	fmt.Fprintln(w, "| Engine | Uploads | Spans per upload | Concurrency | Spans per second | Uploads per second | p50 (ms) | p95 (ms) | p99 (ms) | Max (ms) | Database CPU during the run | Failed |\n| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | --- | ---: |")
	for _, r := range runs {
		label, ok := engineName[r.Engine]
		if !ok {
			return fmt.Errorf("unknown engine %q", r.Engine)
		}
		fmt.Fprintf(w, "| %s | %s | %d | %d | %s | %s | %s | %s | %s | %s | %s | %d |\n", title(label), integer(r.Uploads), r.Spans, r.Concurrency, number(r.SpansPS, 0), number(r.UploadsPS, 0), ms(r.P50), ms(r.P95), ms(r.P99), ms(r.Max), r.CPU, r.Failed)
	}
	return nil
}
