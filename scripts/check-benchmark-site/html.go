package main

import (
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"regexp"
	"strconv"
	"strings"

	"golang.org/x/net/html"
)

type item struct {
	tag, text string
	rows      [][]string
}

func parsePage(r io.Reader) ([]item, error) {
	z := html.NewTokenizer(r)
	var items []item
	var capture string
	var text strings.Builder
	var table [][]string
	var row []string
	for {
		switch z.Next() {
		case html.ErrorToken:
			if z.Err() != io.EOF {
				return nil, z.Err()
			}
			if table != nil || capture != "" {
				return nil, errors.New("incomplete benchmark HTML")
			}
			return items, nil
		case html.StartTagToken:
			n, _ := z.TagName()
			tag := string(n)
			switch tag {
			case "h2", "h3", "pre":
				capture = tag
				text.Reset()
			case "table":
				table = [][]string{}
			case "tr":
				if table != nil {
					row = []string{}
				}
			case "td", "th":
				if row != nil {
					capture = tag
					text.Reset()
				}
			}
		case html.TextToken:
			if capture != "" {
				text.Write(z.Text())
			}
		case html.EndTagToken:
			n, _ := z.TagName()
			tag := string(n)
			switch {
			case tag == capture:
				switch tag {
				case "pre":
					items = append(items, item{tag: tag, text: text.String()})
				case "h2", "h3":
					items = append(items, item{tag: tag, text: strings.TrimSpace(text.String())})
				case "td", "th":
					row = append(row, strings.Join(strings.Fields(text.String()), " "))
				}
				capture = ""
			case tag == "tr" && row != nil:
				table = append(table, row)
				row = nil
			case tag == "table" && table != nil:
				items = append(items, item{tag: "table", rows: table})
				table = nil
			}
		}
	}
}

var columns = map[string]string{"Added p50 (µs)": "perf.added_latency_p50_us", "Added p99 (µs)": "perf.added_latency_p99_us", "Gateway p99 at c=1 (µs)": "perf.gateway_c1_p99_us", "Direct p99 at c=1 (µs)": "perf.direct_c1_p99_us", "CPU per request (µs)": "perf.cpu_us_per_request", "Core utilisation": "perf.cost_core_utilisation", "Window rate (req/s)": "perf.cost_window_rps", "Added TTFT p50 (µs)": "stream.added_ttft_p50_us", "Added TTFT p99 (µs)": "stream.added_ttft_p99_us", "Added gap p50 (µs)": "stream.added_gap_p50_us", "Added gap p99 (µs)": "stream.added_gap_p99_us", "Streams sustained": "stream.streams_sustained", "Frames/s": "stream.streams_sustained_fps", "Headroom": "stream.streams_sustained_headroom", "Idle (MiB)": "memory.idle_rss_mib", "Steady (MiB)": "memory.steady_state_rss_mib", "Peak (MiB)": "memory.peak_rss_mib", "Post-load (MiB)": "memory.recovered_rss_mib", "Growth (MiB/min)": "memory.growth_rate_mib_per_min", "Plateaued": "memory.plateaued"}
var decimal = regexp.MustCompile(`^[+-]?[0-9,]+(?:\.([0-9]+))?$`)
var rate = regexp.MustCompile(`^([0-9,]+) @ c=([0-9]+)( \(lower bound\))?$`)
var box = regexp.MustCompile(`([0-9,]+) req/s \(([+-][0-9.]+)%\)`)
var digests = regexp.MustCompile(`([0-9a-f]{64})[\s\pZ]+([^\s\pZ]+?\.json)`)

type result struct {
	checked, fallback int
	problems          []string
}

func (r *result) assert(ok bool, where string, got, want any) {
	if !ok {
		r.problems = append(r.problems, fmt.Sprintf("%s: page shows %v, data has %v", where, got, want))
		return
	}
	r.checked++
}
func (r *result) compare(where, text string, value any, reason string) {
	if value == nil {
		if reason == "" {
			reason = "not_measured"
		}
		want := strings.ReplaceAll(reason, "_", " ")
		r.assert(text == want, where, text, want)
		return
	}
	if b, ok := value.(bool); ok {
		want := "no"
		if b {
			want = "yes"
		}
		r.assert(text == want, where, text, want)
		return
	}
	v, ok := num(value)
	m := decimal.FindStringSubmatch(text)
	shown, err := strconv.ParseFloat(strings.ReplaceAll(text, ",", ""), 64)
	r.assert(ok && m != nil && err == nil && math.Abs(shown-v) <= 0.5*math.Pow10(-len(m[1]))+1e-9, where, text, value)
}
func (r *result) frontier(where, text string, v fields, reason string) {
	if v == nil {
		r.problems = append(r.problems, where+": missing source bound")
		return
	}
	if v["rps"] == nil {
		r.compare(where, text, nil, reason)
		return
	}
	m := rate.FindStringSubmatch(text)
	if m == nil {
		r.assert(false, where, text, v)
		return
	}
	rps, e1 := strconv.ParseFloat(strings.ReplaceAll(m[1], ",", ""), 64)
	c, e2 := strconv.ParseFloat(m[2], 64)
	lb, _ := v["lower_bound"].(bool)
	r.assert(e1 == nil && e2 == nil && v["rps"] == rps && v["concurrency"] == c && lb == (m[3] != ""), where, text, v)
}
func delta(a, b any, absolute bool) string {
	x, ok := num(a)
	y, ok2 := num(b)
	if !ok || !ok2 {
		return "—"
	}
	if absolute {
		return fmt.Sprintf("%+.2f", y-x)
	}
	if x == 0 {
		return "—"
	}
	s := fmt.Sprintf("%+.1f%%", (y-x)/x*100)
	if s == "-0.0%" || s == "+0.0%" {
		return "0.0%"
	}
	return s
}
func fullDigests(s string) map[string]string {
	out := map[string]string{}
	for _, m := range digests.FindAllStringSubmatch(s, -1) {
		out[m[2]] = m[1]
	}
	return out
}
func validSHA(s string) bool {
	if len(s) != 64 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil && strings.ToLower(s) == s
}
