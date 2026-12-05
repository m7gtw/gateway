package store

import (
	"testing"
	"time"
)

// The chart's series are folded past the largest groups, and
// the folded series is marked, never told apart by its name.
func TestFoldChart(t *testing.T) {
	at := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	cells := []ChartCell{
		{At: at, Key: "other", Sum: 9, Count: 9}, // a team that is called "other"
		{At: at, Key: "a", Sum: 5, Count: 5},
		{At: at.Add(time.Hour), Key: "a", Sum: 2, Count: 2},
		{At: at, Key: "b", Sum: 3, Count: 3},
		{At: at, Key: "c", Sum: 1, Count: 1},
	}
	got := FoldChart(cells, "count", 2)
	if len(got) != 3 || got[0].Key != "other" || got[0].Folded || got[0].Total != 9 || got[1].Key != "a" || got[1].Total != 7 || len(got[1].Points) != 2 ||
		got[2].Key != "other" || !got[2].Folded || got[2].Total != 4 {
		t.Fatalf("fold: %+v", got)
	}
	// A duration is the mean over its rows, also in the folded series.
	mean := FoldChart([]ChartCell{{At: at, Key: "a", Sum: 300, Count: 3}, {At: at, Key: "b", Sum: 50, Count: 1}, {At: at, Key: "c", Sum: 30, Count: 1}}, "duration", 1)
	if len(mean) != 2 || mean[0].Key != "a" || mean[0].Total != 100 || !mean[1].Folded || mean[1].Total != 40 {
		t.Fatalf("mean: %+v", mean)
	}
	if out := FoldChart(nil, "count", 8); len(out) != 0 {
		t.Fatalf("no cells: %+v", out)
	}
}
