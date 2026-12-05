package evals

import (
	"testing"

	"github.com/m7gtw/gateway/internal/store"
)

func TestComparisonCharts(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	runs := []store.EvalRun{{ID: "a"}, {ID: "b"}}
	items := [][]store.EvalRunItem{
		{
			{Status: "completed", LatencyMS: 100, Scores: []store.EvalScore{{Name: "acc", DataType: "numeric", Value: f(0)}, {Name: "ok", DataType: "boolean", Value: f(1)}, {Name: "tone", DataType: "categorical", StringVal: "rude"}}},
			{Status: "failed", LatencyMS: 9000, Scores: []store.EvalScore{{Name: "acc", DataType: "numeric", Value: f(0.5)}, {Name: "note", DataType: "text"}, {Name: "why", DataType: "text", StringVal: "free text"}, {Name: "output", DataType: "correction", StringVal: "Paris."}}},
		},
		{
			{Status: "completed", LatencyMS: 300, Scores: []store.EvalScore{{Name: "acc", DataType: "numeric", Value: f(1)}, {Name: "ok", DataType: "boolean", Value: f(0)}, {Name: "tone", DataType: "categorical", StringVal: "kind"}}},
			{Status: "completed", LatencyMS: 300, Scores: []store.EvalScore{{Name: "acc", DataType: "numeric", Value: f(1)}, {Name: "ok", DataType: "boolean", Value: f(1)}}},
		},
	}
	c := buildComparisonCharts(runs, items)
	acc := c.Scores["acc"].Bins
	if len(acc) != chartBins || *acc[0].Lower != 0 || *acc[9].Upper != 1 {
		t.Fatalf("acc bins %+v", acc)
	}
	// The maximum falls in the last bin, the middle in the sixth.
	if acc[0].Counts["a"] != 1 || acc[5].Counts["a"] != 1 || acc[9].Counts["b"] != 2 || acc[9].Counts["a"] != 0 {
		t.Fatalf("acc counts %+v", acc)
	}
	ok := c.Scores["ok"].Bins
	if len(ok) != 2 || ok[0].Label != "false" || ok[0].Counts["b"] != 1 || ok[1].Label != "true" || ok[1].Counts["a"] != 1 || ok[1].Counts["b"] != 1 {
		t.Fatalf("boolean bins %+v", ok)
	}
	tone := c.Scores["tone"].Bins
	if len(tone) != 2 || tone[0].Label != "kind" || tone[1].Label != "rude" || tone[1].Counts["a"] != 1 {
		t.Fatalf("categorical bins %+v", tone)
	}
	// Free text and corrections have no distribution.
	for _, name := range []string{"note", "why", "output"} {
		if _, found := c.Scores[name]; found {
			t.Fatalf("%s made a chart", name)
		}
	}
	// Latency counts completed items only: the failed 9 s answer is out.
	lat := c.Latency.Bins
	if *lat[0].Lower != 100 || *lat[9].Upper != 300 || lat[0].Counts["a"] != 1 || lat[9].Counts["b"] != 2 {
		t.Fatalf("latency bins %+v", lat)
	}
	// The last bin ends exactly at the maximum, where lo+10*width would
	// round to 0.8999999999999999.
	edge := buildComparisonCharts(runs[:1], [][]store.EvalRunItem{{
		{Scores: []store.EvalScore{{Name: "x", DataType: "numeric", Value: f(0.2)}}},
		{Scores: []store.EvalScore{{Name: "x", DataType: "numeric", Value: f(0.9)}}},
	}})
	if bins := edge.Scores["x"].Bins; *bins[9].Upper != 0.9 || bins[9].Counts["a"] != 1 {
		t.Fatalf("last bin %v %+v", *bins[9].Upper, bins[9])
	}
	// One distinct value makes one bin.
	one := buildComparisonCharts(runs[:1], [][]store.EvalRunItem{{{Status: "completed", LatencyMS: 5}}})
	if len(one.Latency.Bins) != 1 || one.Latency.Bins[0].Counts["a"] != 1 || len(one.Scores) != 0 {
		t.Fatalf("single value %+v", one)
	}
	if none := buildComparisonCharts(runs[:1], [][]store.EvalRunItem{{{Status: "failed"}}}); none.Latency != nil {
		t.Fatal("latency chart without completed items")
	}
}
