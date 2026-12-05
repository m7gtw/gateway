package evals

import (
	"testing"

	"github.com/m7gtw/gateway/internal/store"
)

func TestAgreementMetrics(t *testing.T) {
	v := func(f float64) *float64 { return &f }
	pairs := [][2]store.EvalScore{}
	for i, p := range [][2]float64{{1, 1}, {2, 2}, {3, 4}, {4, 3}} {
		_ = i
		pairs = append(pairs, [2]store.EvalScore{{Value: v(p[0])}, {Value: v(p[1])}})
	}
	m := agreementOf(pairs)
	if m["mae"].(float64) != 0.5 || m["spearman"].(float64) < 0.79 || m["spearman"].(float64) > 0.81 {
		t.Fatal(m)
	}
	// The heatmap (10x10): A in rows over 1-4, B in columns over
	// 1-4; the maxima land in the last bins.
	h := m["heatmap"].(map[string]any)
	rows, cols, counts := h["a_bins"].([]heatmapAxis), h["b_bins"].([]heatmapAxis), h["counts"].([][]int)
	if len(rows) != 10 || len(cols) != 10 || rows[0].Lower != 1 || rows[9].Upper != 4 || cols[9].Upper != 4 {
		t.Fatalf("bins %v %v", rows, cols)
	}
	// (1,1) (2,2) (3,4) (4,3): bins of width 0.3, so 2 is bin 3, 3 is bin 6.
	if counts[0][0] != 1 || counts[3][3] != 1 || counts[6][9] != 1 || counts[9][6] != 1 {
		t.Fatalf("counts %v", counts)
	}
	total := 0
	for _, r := range counts {
		for _, c := range r {
			total += c
		}
	}
	if total != 4 {
		t.Fatal("pairs lost", total)
	}
	// The last bin ends exactly at the maximum, where lo+10*width would
	// round to 0.8999999999999999.
	if edge := agreementHeatmap([]float64{0.2, 0.9}, []float64{0.2, 0.9}); edge["a_bins"].([]heatmapAxis)[9].Upper != 0.9 {
		t.Fatalf("last bin %v", edge["a_bins"])
	}
	// One constant axis is a single row.
	flat := agreementHeatmap([]float64{2, 2, 2}, []float64{0, 0.5, 1})
	if len(flat["a_bins"].([]heatmapAxis)) != 1 || flat["counts"].([][]int)[0][9] != 1 || flat["counts"].([][]int)[0][5] != 1 {
		t.Fatalf("flat %v", flat)
	}
	labels := [][2]store.EvalScore{{{StringVal: "a"}, {StringVal: "a"}}, {{StringVal: "b"}, {StringVal: "b"}}, {{StringVal: "a"}, {StringVal: "b"}}, {{StringVal: "b"}, {StringVal: "b"}}}
	m = agreementOf(labels)
	if m["accuracy"].(float64) != 0.75 || m["cohen_kappa"].(float64) != 0.5 {
		t.Fatal(m)
	}
}
