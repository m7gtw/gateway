package main

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
)

func fixture(t *testing.T, name string) data {
	t.Helper()
	raw, err := os.ReadFile("testdata/" + name + ".json")
	if err != nil {
		t.Fatal(err)
	}
	var d data
	if err = json.Unmarshal(raw, &d); err != nil {
		t.Fatal(err)
	}
	return d
}
func measurementPage(p50, frontier string) []item {
	return []item{
		{tag: "h2", text: "Added latency"}, {tag: "table", rows: [][]string{{"Gateway", "Cell", "Added p50 (µs)", "Added p99 (µs)"}, {"Example", "openai → openai", p50, "300"}}},
		{tag: "h2", text: "Throughput frontier"}, {tag: "table", rows: [][]string{{"Gateway", "Cell", "10 ms", "Unbounded"}, {"Example", "openai → openai", frontier, "2,500 @ c=8"}}},
	}
}
func has(lines []string, s string) bool {
	return slices.ContainsFunc(lines, func(l string) bool { return strings.Contains(l, s) })
}

func TestMeasuredValues(t *testing.T) {
	d := fixture(t, "entrant")
	for _, c := range []struct {
		p50, frontier, expect string
		count                 int
	}{{"150", "2,400 @ c=4", "", 4}, {"151", "2,400 @ c=4", "Added p50", 3}, {"150", "2,400 @ c=8", "10 ms", 3}} {
		r, err := check(measurementPage(c.p50, c.frontier), d, nil)
		if err != nil {
			t.Fatal(err)
		}
		if r.checked != c.count || c.expect != "" && !has(r.problems, c.expect) || !has(r.problems, "full sha256") {
			t.Fatal(c, r)
		}
	}
	for _, c := range []struct {
		text   string
		value  any
		reason string
		ok     bool
	}{
		{"911.5", 911.5419, "", true}, {"912", 911.5419, "", true}, {"911.6", 911.5419, "", false}, {"below resolution", nil, "below_resolution", true}, {"0", nil, "below_resolution", false}, {"yes", true, "", true}, {"no", false, "", true}, {"wrong", 1.0, "", false},
	} {
		r := result{}
		r.compare("test", c.text, c.value, c.reason)
		if (r.checked == 1) != c.ok {
			t.Fatal(c, r)
		}
	}
}
func campaignPage(label, delta string) []item {
	return []item{{tag: "h2", text: label}, {tag: "table", rows: [][]string{{"Cell", "Added p50 (µs) · aaaaaaa", "Added p50 (µs) · bbbbbbb", "Added p50 (µs) · Δ"}, {"openai → openai", "150", "300", delta}}}, {tag: "pre", text: strings.Repeat("a", 64) + "  result_a.json\n" + strings.Repeat("b", 64) + "  result_b.json"}}
}
func TestCampaigns(t *testing.T) {
	d := fixture(t, "campaign")
	r, err := check(campaignPage(firstCampaign, "+100.0%"), d, nil)
	if err != nil || len(r.problems) > 0 || r.checked != 5 {
		t.Fatal(r, err)
	}
	r, err = check(campaignPage(firstCampaign, "+99.0%"), d, nil)
	if err != nil || len(r.problems) != 1 || !has(r.problems, "Δ") {
		t.Fatal(r, err)
	}
	older := *d.Rerun
	newer := older
	newer.Section = "another campaign"
	d.Reruns = []rerun{newer, older}
	r, err = check(campaignPage(firstCampaign, "+100.0%"), d, nil)
	if err != nil || !has(r.problems, newer.Section+": no per-cell table") {
		t.Fatal(r, err)
	}
	items := append(campaignPage(newer.Section, "+100.0%"), campaignPage(firstCampaign, "+100.0%")...)
	r, err = check(items, d, nil)
	if err != nil || len(r.problems) > 0 || r.checked != 10 {
		t.Fatal(r, err)
	}
}
func TestSnapshots(t *testing.T) {
	var roots []*os.Root
	for range 2 {
		r, err := os.OpenRoot(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		roots = append(roots, r)
	}
	blob, err := os.ReadFile("testdata/raw.json")
	if err != nil {
		t.Fatal(err)
	}
	raw := []byte(`{"matrix":{"upstreams":{"openai":{"cells":{"openai":` + string(blob) + `}}}}}`)
	var zip bytes.Buffer
	w := gzip.NewWriter(&zip)
	if _, err = w.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err = w.Close(); err != nil {
		t.Fatal(err)
	}
	if err = roots[1].WriteFile("x.json.gz", zip.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	e := entrant{ID: "example", Sources: []sourceFile{{File: "x.json", SHA256: fmt.Sprintf("%x", sha256.Sum256(raw))}}}
	s, fb, err := readSource(e, roots, false)
	if err != nil || fb || !s.raw {
		t.Fatal(s, fb, err)
	}
	v, _ := s.value("openai>openai", "perf.added_latency_p50_us")
	if v != 150.0 {
		t.Fatal(v)
	}
	_, fb, err = readSource(e, roots[:1], true)
	if err != nil || !fb {
		t.Fatal(fb, err)
	}
	e.Sources = append(e.Sources, sourceFile{File: "missing.json"})
	if _, _, err = readSource(e, roots, true); err == nil {
		t.Fatal("partial raw evidence accepted")
	}
	e.Sources = e.Sources[:1]
	e.Sources[0].SHA256 = strings.Repeat("0", 64)
	if _, _, err = readSource(e, roots, true); err == nil {
		t.Fatal("digest mismatch accepted")
	}
	if _, err = snapshotBytes(roots, "../source.json"); err == nil {
		t.Fatal("path escaped the snapshot root")
	}
}
func TestHTMLAndInput(t *testing.T) {
	items, err := parsePage(strings.NewReader("<script>const s='<table>bad';</script><h2>Added <b>latency</b></h2><table><tr><td>A &amp; B</td><td>  data\n here </td></tr></table>"))
	if err != nil || len(items) != 2 || items[0].text != "Added latency" || !slices.Equal(items[1].rows[0], []string{"A & B", "data here"}) {
		t.Fatal(items, err)
	}
	if _, err := headings([][]string{{"X", "X"}}); err == nil {
		t.Fatal("duplicate column accepted")
	}
}

func TestLiteralBenchmarkKeys(t *testing.T) {
	raw, err := os.ReadFile("testdata/campaign.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"rerun", "builds", "version", "sources", "sha256", "cells"} {
		modified := strings.Replace(string(raw), "\""+key+"\":", "\""+strings.ToUpper(key)+"\": null, \""+key+"\":", 1)
		var d data
		if err = json.Unmarshal([]byte(modified), &d); err == nil {
			t.Errorf("accepted alias competing with %s", key)
		}
	}
	var d data
	if err = json.Unmarshal([]byte(`{"entrants":[],"entrants":[]}`), &d); err == nil {
		t.Fatal("duplicate source field accepted")
	}
}
