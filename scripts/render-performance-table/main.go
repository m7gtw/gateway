// Command render-performance-table updates the generated part of a performance page.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
)

type figure struct {
	Surface, Engine, Case string
	Runs, Messages, Bytes int64
	P50                   float64 `json:"p50_ms"`
	P95                   float64 `json:"p95_ms"`
	Max                   float64 `json:"max_ms"`
	Allocs                float64 `json:"allocs_per_request"`
	KiB                   float64 `json:"kib_per_request"`
	Judge                 int64   `json:"judge_calls"`
	Prompt                int64   `json:"prompt_bytes"`
	Service               int64   `json:"service_calls"`
}
type data struct {
	Figures           []figure
	Recorded, Machine string
	Provider          int64 `json:"provider_calls"`
	Warmup            int64 `json:"warm_up"`
}
type table struct {
	fields, metadata string
	write            func(io.Writer, data) error
}

var tables = map[string]table{
	"trajectory-routing": {"surface messages bytes max_ms", "recorded provider_calls", trajectory},
	"judge-guardrails":   {"engine case allocs_per_request kib_per_request judge_calls", "recorded machine", judge},
	"guardrail-latency":  {"case prompt_bytes allocs_per_request kib_per_request service_calls", "recorded machine warm_up", guardrails},
}

func require(raw json.RawMessage, names string) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	for _, field := range strings.Fields(names) {
		name, optional := strings.CutSuffix(field, "?")
		for key := range fields {
			if key != name && strings.EqualFold(key, name) {
				return fmt.Errorf("ambiguous field %q", name)
			}
		}
		v := fields[name]
		if !optional && (len(v) == 0 || bytes.Equal(v, []byte("null"))) {
			return fmt.Errorf("missing %s", name)
		}
	}
	return nil
}
func (t table) decode(raw []byte) (data, error) {
	var d data
	if err := require(raw, "figures "+t.metadata); err != nil {
		return d, err
	}
	var shape struct{ Figures []json.RawMessage }
	if err := json.Unmarshal(raw, &shape); err != nil {
		return d, err
	}
	if len(shape.Figures) == 0 {
		return d, errors.New("empty figures")
	}
	for i, f := range shape.Figures {
		if err := require(f, "p50_ms p95_ms runs "+t.fields); err != nil {
			return d, fmt.Errorf("figure %d: %w", i+1, err)
		}
	}
	if err := json.Unmarshal(raw, &d); err != nil {
		return d, err
	}
	for _, f := range d.Figures {
		if f.Runs <= 0 || f.Runs != d.Figures[0].Runs {
			return d, errors.New("every figure must have the same positive number of runs")
		}
	}
	return d, nil
}
func grouped(text string) string {
	sign := ""
	if strings.HasPrefix(text, "-") {
		sign = "-"
		text = text[1:]
	}
	for i := len(text) - 3; i > 0; i -= 3 {
		text = text[:i] + "," + text[i:]
	}
	return sign + text
}
func integer(n int64) string   { return grouped(strconv.FormatInt(n, 10)) }
func rounded(n float64) string { return grouped(strconv.FormatFloat(n, 'f', 0, 64)) }

func trajectory(w io.Writer, d data) error {
	surfaces := map[string]string{"chat": "Chat Completions", "messages": "Messages", "responses": "Responses"}
	fmt.Fprintln(w, "| API | Messages or items | Conversation size | p50 (ms) | p95 (ms) | Slowest (ms) |\n| --- | ---: | ---: | ---: | ---: | ---: |")
	for _, f := range d.Figures {
		name, ok := surfaces[f.Surface]
		if !ok {
			return fmt.Errorf("unknown surface %q", f.Surface)
		}
		fmt.Fprintf(w, "| %s | %s | %.0f KiB | %.2f | %.2f | %.1f |\n", name, integer(f.Messages), float64(f.Bytes)/1024, f.P50, f.P95, f.Max)
	}
	fmt.Fprintf(w, "\nEach row is %s decisions after 200 warm-up ones, recorded %s. Provider calls made by the decisions: %d.\n", integer(d.Figures[0].Runs), d.Recorded, d.Provider)
	return nil
}

func judge(w io.Writer, d data) error {
	engines := map[string]string{"database": "Database (PostgreSQL)", "analytics_store": "Analytics store (ClickHouse)"}
	cases := map[string]string{"no_guardrail": "No guardrail", "judge_guardrail": "Judge guardrail at input"}
	base := map[string]float64{}
	for _, f := range d.Figures {
		if f.Case == "no_guardrail" {
			base[f.Engine] = f.P50
		}
	}
	fmt.Fprintln(w, "| Result engine | Request | p50 (ms) | p95 (ms) | Added at p50 (ms) | Allocations per request | KiB per request | Judge calls |\n| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: |")
	for _, f := range d.Figures {
		b, bok := base[f.Engine]
		engine, eok := engines[f.Engine]
		label, cok := cases[f.Case]
		if !bok || !eok || !cok {
			return fmt.Errorf("unknown engine, case, or missing baseline: %s/%s", f.Engine, f.Case)
		}
		fmt.Fprintf(w, "| %s | %s | %.1f | %.1f | %+.1f | %s | %s | %s |\n", engine, label, f.P50, f.P95, f.P50-b, rounded(f.Allocs), rounded(f.KiB), integer(f.Judge))
	}
	fmt.Fprintf(w, "\nEach row is %s requests after 30 warm-up ones, recorded %s on %s. Provider calls: one per request in every row; judge calls: one per guarded request.\n", integer(d.Figures[0].Runs), d.Recorded, d.Machine)
	return nil
}

func guardrails(w io.Writer, d data) error {
	type comparison struct{ label, base string }
	cases := map[string]comparison{
		"no_guardrail": {"No guardrail", "no_guardrail"}, "local_detectors": {"Every local detector, input and output", "no_guardrail"}, "local_detectors_masking": {"Every local detector, five values masked", "no_guardrail"}, "no_guardrail_long": {"No guardrail, long prompt", "no_guardrail_long"}, "local_detectors_long": {"Every local detector, long prompt", "no_guardrail_long"}, "presidio_stand_in": {"Presidio guardrail, stand-in analyzer", "no_guardrail"}, "generic_api_stand_in": {"Generic API guardrail, stand-in service", "no_guardrail"}}
	byCase := map[string]figure{}
	for _, f := range d.Figures {
		if _, ok := cases[f.Case]; !ok {
			return fmt.Errorf("unknown case %q", f.Case)
		}
		byCase[f.Case] = f
	}
	if len(byCase) != len(cases) {
		return errors.New("incomplete guardrail cases")
	}
	fmt.Fprintln(w, "| Request | Prompt (bytes) | p50 (ms) | p95 (ms) | Added at p50 (ms) | Added at p95 (ms) | Allocations per request | KiB per request | Service calls |\n| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |")
	for _, f := range d.Figures {
		c := cases[f.Case]
		b := byCase[c.base]
		fmt.Fprintf(w, "| %s | %s | %.2f | %.2f | %+.2f | %+.2f | %s | %s | %s |\n", c.label, integer(f.Prompt), f.P50, f.P95, f.P50-b.P50, f.P95-b.P95, rounded(f.Allocs), rounded(f.KiB), integer(f.Service))
	}
	fmt.Fprintf(w, "\nEach row is %s requests after %d warm-up ones, recorded %s on %s. Each long-prompt row is compared with the long-prompt request without a guardrail, every other row with the short one.\n", integer(d.Figures[0].Runs), d.Warmup, d.Recorded, d.Machine)
	return nil
}

func render(name string, raw, page []byte) ([]byte, error) {
	start := []byte("<!-- generated by scripts/render-performance-table from " + name + ".json: do not edit below -->")
	end := []byte("<!-- end of generated table -->")
	prefix, rest, found := bytes.Cut(page, start)
	_, suffix, done := bytes.Cut(rest, end)
	if !found || !done || bytes.Count(page, start) != 1 || bytes.Count(page, end) != 1 {
		return nil, errors.New("expected one ordered pair of generated table markers")
	}
	var out bytes.Buffer
	out.Write(prefix)
	out.Write(start)
	out.WriteString("\n\n")
	if t, ok := tables[name]; ok {
		d, err := t.decode(raw)
		if err != nil {
			return nil, err
		}
		if err := t.write(&out, d); err != nil {
			return nil, err
		}
	} else if page, ok := benchmarks[name]; ok {
		if err := page.write(&out, raw); err != nil {
			return nil, err
		}
	} else {
		return nil, fmt.Errorf("unknown page %q", name)
	}
	out.WriteByte('\n')
	out.Write(end)
	out.Write(suffix)
	return out.Bytes(), nil
}
func run(name string, check bool) error {
	directory := "docs/performance"
	if spec, ok := benchmarks[name]; ok {
		directory = spec.dir
	} else if _, ok := tables[name]; !ok {
		return fmt.Errorf("unknown page %q", name)
	}
	dir, err := os.OpenRoot(directory)
	if err != nil {
		return err
	}
	defer dir.Close()
	raw, err := dir.ReadFile(name + ".json")
	if err != nil {
		return err
	}
	path := name + ".md"
	page, err := dir.ReadFile(path)
	if err != nil {
		return err
	}
	out, err := render(name, raw, page)
	if err != nil {
		return err
	}
	if bytes.Equal(page, out) {
		return nil
	}
	if check {
		return fmt.Errorf("%s is out of date: run go run ./scripts/render-performance-table %s", path, name)
	}
	return dir.WriteFile(path, out, 0644)
}
func arguments(args []string) ([]string, bool, error) {
	var pages []string
	check := false
	for _, arg := range args {
		if arg == "--check" {
			check = true
			continue
		}
		_, benchmark := benchmarks[arg]
		if _, ok := tables[arg]; !ok && !benchmark {
			return nil, false, fmt.Errorf("unknown page %q", arg)
		}
		pages = append(pages, arg)
	}
	if len(pages) == 0 {
		return nil, false, errors.New("usage: render-performance-table [--check] PAGE...")
	}
	return pages, check, nil
}
func main() {
	pages, check, err := arguments(os.Args[1:])
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	for _, name := range pages {
		if err := run(name, check); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}
}
