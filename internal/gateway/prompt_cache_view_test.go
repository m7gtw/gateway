package gateway

import (
	"fmt"
	"testing"
)

func TestPromptCacheViewFlagsAndPricesPerModel(t *testing.T) {
	days := []string{}
	for d := 1; d <= 14; d++ {
		days = append(days, fmt.Sprintf("2026-11-%02d", d))
	}
	cells := []promptCacheCell{}
	for i, day := range days {
		// support: 85% for the first week, 15% for the second (regression).
		read := int64(850_000)
		if i >= 7 {
			read = 150_000
		}
		cells = append(cells,
			promptCacheCell{group: "support", model: "claude", day: day, prompt: 1_000_000, read: read, measured: 100, requests: 100},
			promptCacheCell{group: "docs", model: "mini", day: day, prompt: 1_000_000, read: 20_000, measured: 100, requests: 100},
			promptCacheCell{group: "steady", model: "cheap", day: day, prompt: 1_000_000, read: 700_000, measured: 100, requests: 100})
	}
	// A model first seen in the last two days, and a row with no proven split.
	cells = append(cells, promptCacheCell{group: "fresh", model: "unpriced", day: days[13], prompt: 50_000, read: 0, measured: 5, requests: 5},
		promptCacheCell{group: "steady", model: "cheap", day: days[13], requests: 7})
	prices := map[string]promptCachePrice{"claude": {input: 3, cacheRead: 0.3, known: true}, "mini": {input: 0.4, cacheRead: 0.1, known: true}, "cheap": {input: 0.15, cacheRead: 0.075, known: true}}
	out := buildPromptCacheView(cells, days, promptCacheRules{Low: 0.2, Regression: 0.2, MinPrompt: 10_000}, func(m string) promptCachePrice { return prices[m] })
	by := map[string]*promptCacheGroup{}
	for _, g := range out {
		by[g.Group] = g
	}
	s, d, st, f := by["support"], by["docs"], by["steady"], by["fresh"]
	if !s.Regression || s.Low || *s.DeltaPoints != -0.7 || !s.Flagged {
		t.Fatalf("support: %+v delta %v", s, *s.DeltaPoints)
	}
	if !d.Low || d.Regression || *d.HitRate != 0.02 {
		t.Fatalf("docs: %+v", d)
	}
	// Missed savings at the model's own prices: 13.72M uncached x (0.40-0.10)/1M.
	if d.MissedUSD == nil || *d.MissedUSD != 4.116 {
		t.Fatalf("docs missed %v", d.MissedUSD)
	}
	if st.Flagged || st.Requests != 14*100+7 || st.Measured != 14*100 {
		t.Fatalf("steady: %+v", st)
	}
	if !f.New || f.MissedUSD != nil || f.MissedUnpriced != 50_000 || f.DeltaPoints != nil {
		t.Fatalf("fresh: %+v", f)
	}
	if out[0].Group != "docs" && out[0].Group != "support" {
		t.Fatalf("flagged groups first: %s", out[0].Group)
	}
}
