package evals

import (
	"math"
	"sort"

	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

// Comparison charts: the
// distribution of every score and of latency, with bins shared by all runs
// so a bar of one run lines up with the same bar of another. They cover
// every item of every run, never the filtered page.

const chartBins = 10

type chartBin struct {
	Label  string         `json:"label,omitempty"`
	Lower  *float64       `json:"lower,omitempty"`
	Upper  *float64       `json:"upper,omitempty"`
	Counts map[string]int `json:"counts"`
}

type comparisonChart struct {
	DataType string     `json:"data_type"`
	Bins     []chartBin `json:"bins"`
}

type chartPoint struct {
	run   string
	value *float64
	label string
}

// numericBins spreads values over ten equal bins between the smallest and
// largest of all runs; the largest belongs to the last bin. One distinct
// value makes one bin.
func numericBins(points []chartPoint) []chartBin {
	lo, hi := math.Inf(1), math.Inf(-1)
	for _, p := range points {
		lo, hi = min(lo, *p.value), max(hi, *p.value)
	}
	n := chartBins
	if lo == hi {
		n = 1
	}
	width := (hi - lo) / float64(n)
	bins := make([]chartBin, n)
	for i := range bins {
		a, b := lo+float64(i)*width, lo+float64(i+1)*width
		if i == n-1 {
			b = hi
		}
		bins[i] = chartBin{Lower: &a, Upper: &b, Counts: map[string]int{}}
	}
	for _, p := range points {
		i := 0
		if width > 0 {
			i = min(int((*p.value-lo)/width), n-1)
		}
		bins[i].Counts[p.run]++
	}
	return bins
}

func labelBins(points []chartPoint, order []string) []chartBin {
	seen := map[string]*chartBin{}
	for _, p := range points {
		b := seen[p.label]
		if b == nil {
			b = &chartBin{Label: p.label, Counts: map[string]int{}}
			seen[p.label] = b
			if !corekit.ContainsString(order, p.label) {
				order = append(order, p.label)
			}
		}
		b.Counts[p.run]++
	}
	bins := []chartBin{}
	for _, l := range order {
		if b := seen[l]; b != nil {
			bins = append(bins, *b)
		}
	}
	return bins
}

type comparisonCharts struct {
	Scores  map[string]comparisonChart `json:"scores"`
	Latency *comparisonChart           `json:"latency,omitempty"`
}

// buildComparisonCharts builds one chart per score name and one for the
// latency of completed items. Boolean scores read as false and true;
// categorical and other labelled scores keep their labels, alphabetically.
func buildComparisonCharts(runs []store.EvalRun, items [][]store.EvalRunItem) comparisonCharts {
	points := map[string][]chartPoint{}
	types := map[string]string{}
	latency := []chartPoint{}
	for i, run := range runs {
		for _, it := range items[i] {
			if it.Status == "completed" {
				v := float64(it.LatencyMS)
				latency = append(latency, chartPoint{run: run.ID, value: &v})
			}
			for _, sc := range it.Scores {
				// Free text and corrections have no distribution to draw.
				if sc.DataType == "text" || sc.DataType == "correction" {
					continue
				}
				p := chartPoint{run: run.ID, value: sc.Value, label: sc.StringVal}
				switch {
				case sc.DataType == "boolean" && sc.Value != nil:
					p.value, p.label = nil, "false"
					if *sc.Value != 0 {
						p.label = "true"
					}
				case sc.Value == nil && sc.StringVal == "":
					continue
				case sc.Value == nil:
				default:
					p.label = ""
				}
				types[sc.Name] = sc.DataType
				points[sc.Name] = append(points[sc.Name], p)
			}
		}
	}
	out := comparisonCharts{Scores: map[string]comparisonChart{}}
	for name, ps := range points {
		numeric, labels := []chartPoint{}, []chartPoint{}
		for _, p := range ps {
			if p.value != nil {
				numeric = append(numeric, p)
			} else {
				labels = append(labels, p)
			}
		}
		// A score name holds one data type; mixed rows keep the larger part.
		if len(numeric) >= len(labels) && len(numeric) > 0 {
			out.Scores[name] = comparisonChart{DataType: types[name], Bins: numericBins(numeric)}
			continue
		}
		order := []string{}
		if types[name] == "boolean" {
			order = []string{"false", "true"}
		} else {
			for _, p := range labels {
				if !corekit.ContainsString(order, p.label) {
					order = append(order, p.label)
				}
			}
			sort.Strings(order)
		}
		out.Scores[name] = comparisonChart{DataType: types[name], Bins: labelBins(labels, order)}
	}
	if len(latency) > 0 {
		out.Latency = &comparisonChart{DataType: "latency", Bins: numericBins(latency)}
	}
	return out
}
