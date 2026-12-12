package main

import (
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"time"
)

type object = map[string]any

func obj(v any) object { m, _ := v.(map[string]any); return m }
func list(v any) []any { a, _ := v.([]any); return a }
func str(v any) string { s, _ := v.(string); return s }
func num(v any) (float64, bool) {
	n, ok := v.(float64)
	return n, ok && !math.IsNaN(n) && !math.IsInf(n, 0)
}
func group(m object, key string) object  { return obj(m[key]) }
func reason(c object, key string) string { return str(group(group(c, "absences"), key)["reason"]) }

var dialects = []string{"openai", "openai-responses", "anthropic", "gemini", "cohere", "bedrock"}
var perfFields = strings.Fields("added_latency_p50_us added_latency_p99_us gateway_c1_p99_us direct_c1_p99_us cpu_us_per_request cost_core_utilisation cost_window_rps")
var streamFields = strings.Fields("added_ttft_p50_us added_ttft_p99_us added_gap_p50_us added_gap_p99_us streams_sustained streams_sustained_fps streams_sustained_headroom")
var memoryFields = strings.Fields("idle_rss_mib steady_state_rss_mib peak_rss_mib peak_rss_hwm_mib recovered_rss_mib growth_rate_mib_per_min plateaued")
var phases = strings.Fields("idle_rss_mib steady_state_rss_mib peak_rss_mib recovered_rss_mib")
var bounds = []struct {
	name string
	us   float64
}{{"1ms", 1000}, {"5ms", 5000}, {"10ms", 10000}, {"50ms", 50000}, {"100ms", 100000}, {"none", math.Inf(1)}}

func cells(s object) map[string]object {
	out := map[string]object{}
	for egress, up := range group(group(s, "matrix"), "upstreams") {
		for ingress, cell := range group(obj(up), "cells") {
			out[ingress+">"+egress] = obj(cell)
		}
	}
	return out
}
func cellOrder(key string) int {
	a, b, _ := strings.Cut(key, ">")
	return slices.Index(dialects, a)*len(dialects) + slices.Index(dialects, b)
}
func orderedCells(m map[string]object) []string {
	return slices.SortedFunc(maps.Keys(m), func(a, b string) int {
		if n := cellOrder(a) - cellOrder(b); n != 0 {
			return n
		}
		return strings.Compare(a, b)
	})
}
func frontier(c object) map[string]object {
	out := map[string]object{}
	for _, v := range list(group(c, "perf")["frontier"]) {
		r := obj(v)
		us, present := r["p99_bound_us"]
		if !present {
			continue
		}
		n, ok := num(us)
		for _, b := range bounds {
			if (us == nil && math.IsInf(b.us, 1)) || ok && n == b.us {
				out[b.name] = r
				break
			}
		}
	}
	return out
}

type issues []string

func (e *issues) add(ok bool, format string, args ...any) {
	if !ok {
		*e = append(*e, fmt.Sprintf(format, args...))
	}
}
func (e issues) err() error {
	if len(e) == 0 {
		return nil
	}
	return errors.New(strings.Join(e, "\n"))
}
func timestamp(v string) (time.Time, error) {
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02 15:04:05Z07:00", "2006-01-02T15:04:05", "2006-01-02"} {
		if d, err := time.Parse(layout, v); err == nil {
			return d, nil
		}
	}
	return time.Time{}, fmt.Errorf("invalid run timestamp %q", v)
}

func validate(s, instrument object) error {
	var e issues
	name, build := str(s["gateway"]), str(s["build"])
	e.add(name != "", "the snapshot names no gateway")
	e.add(build != "", "the entrant version (build) is missing")
	if why, excluded := group(instrument, "excluded_builds")[build]; excluded {
		e.add(false, "build %s is excluded: %v", build, why)
	}
	_, err := timestamp(str(s["measured_at"]))
	e.add(err == nil, "the run timestamp is missing or invalid")
	rig := group(s, "rig")
	health := group(rig, "box_qualify")
	engine := group(rig, "engine")
	mock := group(rig, "mock")
	e.add(health["outcome"] == "pass", "box health outcome is not pass")
	for _, f := range []string{"observed_rps", "baseline_rps"} {
		_, ok := num(health[f])
		e.add(ok, "box health has no %s", f)
	}
	pin := str(instrument["engine_commit"])
	e.add(pin != "" && strings.HasPrefix(str(engine["commit"]), pin), "engine commit does not match pinned commit %s", pin)
	e.add(engine["dirty"] == false, "engine tree dirty flag must be false")
	e.add(str(instrument["mock_sha256"]) != "" && mock["sha256"] == instrument["mock_sha256"], "mock sha256 differs")
	e.add(str(instrument["mock_origin"]) != "" && mock["origin"] == instrument["mock_origin"], "mock origin differs")
	matrix := cells(s)
	served := 0
	for _, key := range orderedCells(matrix) {
		c := matrix[key]
		a, b, _ := strings.Cut(key, ">")
		e.add(slices.Contains(dialects, a) && slices.Contains(dialects, b), "%s: unknown matrix dialect", key)
		if c["served"] != true {
			e.add(strings.TrimSpace(str(c["reason"])+str(c["verdict_note"])) != "", "%s: not served without an explicit reason", key)
			continue
		}
		served++
		for _, problem := range validateCell(a, b, c) {
			e.add(false, "%s: %s", key, problem)
		}
	}
	e.add(len(matrix) == len(dialects)*len(dialects), "matrix has %d cells instead of %d", len(matrix), len(dialects)*len(dialects))
	e.add(served > 0, "no cell was served")
	if err := e.err(); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}
func validateCell(a, b string, c object) issues {
	var e issues
	perf := group(c, "perf")
	memory := group(c, "memory")
	stream := group(c, "stream")
	e.add(a == b || perf["egress_reverified"] == true, "translation cell without egress_reverified=yes")
	all := []struct {
		name   string
		fields []string
	}{{"perf", perfFields}, {"memory", memoryFields}}
	if stream["stream_served"] == true {
		all = append(all, struct {
			name   string
			fields []string
		}{"stream", streamFields})
	} else {
		e.add(strings.TrimSpace(str(stream["stream_served"])) != "", "streaming has no verdict")
	}
	for _, g := range all {
		for _, field := range g.fields {
			v := group(c, g.name)[field]
			path := g.name + "." + field
			if v == nil {
				e.add(reason(c, path) != "", "%s is null without a published absence reason", path)
				continue
			}
			if field == "plateaued" {
				_, b := v.(bool)
				e.add(b, "%s is not a boolean", path)
				continue
			}
			n, ok := num(v)
			e.add(ok, "%s is not a finite number", path)
			e.add(!ok || n >= 0 || field == "growth_rate_mib_per_min", "%s is negative", path)
		}
	}
	for _, f := range phases {
		e.add(memory[f] != nil, "memory phase %s is missing", f)
	}
	e.add(len(list(memory["rss_series"])) > 0 && len(list(memory["idle_rss_series"])) > 0, "memory samples are missing")
	return append(e, validateFrontier(c)...)
}
func validateFrontier(c object) issues {
	var e issues
	ws := list(group(c, "perf")["sweep_max_proxy"])
	if len(ws) == 0 {
		return issues{"the throughput ladder has no windows"}
	}
	for _, v := range ws {
		w := obj(v)
		for _, f := range []string{"conc", "ok", "rps", "p99_us", "fail"} {
			_, ok := num(w[f])
			if !ok && !(f == "p99_us" && w[f] == nil) {
				return issues{"ladder window has an invalid " + f}
			}
		}
	}
	readings := frontier(c)
	for _, b := range bounds {
		r := readings[b.name]
		if r == nil {
			e.add(false, "frontier %s: no reading", b.name)
			continue
		}
		clean := 0
		best := math.Inf(-1)
		matched := false
		goodMatch := false
		for _, v := range ws {
			w := obj(v)
			ok, _ := num(w["ok"])
			fail, _ := num(w["fail"])
			rate, _ := num(w["rps"])
			lat, has := num(w["p99_us"])
			if ok > 0 && fail == 0 && has && lat < b.us {
				clean++
				best = max(best, rate)
			}
			if w["conc"] == r["concurrency"] && w["rps"] == r["rps"] && w["p99_us"] == r["p99_us"] {
				matched = true
				goodMatch = goodMatch || fail == 0
			}
		}
		if r["rps"] == nil {
			e.add(clean == 0, "frontier %s: absent but clean windows qualify", b.name)
			e.add(reason(c, "perf.frontier."+b.name+".rps") != "", "frontier %s: absent without a published reason", b.name)
			continue
		}
		lat, ok := num(r["p99_us"])
		e.add(ok && lat < b.us, "frontier %s: p99 is not under the bound", b.name)
		e.add(matched, "frontier %s: no ladder window matches", b.name)
		e.add(!matched || goodMatch, "frontier %s: window had failures", b.name)
		n, ok := num(r["rps"])
		e.add(ok && n == best, "frontier %s: reading is not the best clean window", b.name)
	}
	return e
}
