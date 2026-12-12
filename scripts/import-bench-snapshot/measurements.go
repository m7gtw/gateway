package main

import (
	"fmt"
	"maps"
	"math"
	"path/filepath"
	"slices"
	"strings"
)

func verdict(v any) string {
	switch v {
	case nil:
		return "None"
	case false:
		return "False"
	case true:
		return "True"
	}
	return fmt.Sprint(v)
}
func extract(c object) object {
	out, absent := object{}, object{}
	take := func(groupName string, fields []string) {
		for _, f := range fields {
			v := group(c, groupName)[f]
			out[f] = v
			if v == nil {
				why := reason(c, groupName+"."+f)
				if why == "" {
					why = "not_measured"
				}
				absent[f] = why
			}
		}
	}
	take("perf", perfFields)
	out["egress_reverified"] = group(c, "perf")["egress_reverified"]
	reads := object{}
	for name, r := range frontier(c) {
		if r["rps"] != nil {
			rps := object{"rps": r["rps"], "concurrency": r["concurrency"], "p99_us": r["p99_us"], "lower_bound": r["lower_bound"] == true}
			reads[name] = rps
		} else {
			why := reason(c, "perf.frontier."+name+".rps")
			if why == "" {
				why = "not_measured"
			}
			reads[name] = object{"absent": why}
		}
	}
	out["frontier"] = reads
	state := group(c, "stream")["stream_served"]
	if state == true {
		out["stream_state"] = "measured"
		take("stream", streamFields)
	} else {
		out["stream_state"] = verdict(state)
		for _, f := range streamFields {
			out[f] = nil
			absent[f] = verdict(state)
		}
	}
	take("memory", memoryFields)
	if len(absent) > 0 {
		out["absent"] = absent
	}
	return out
}
func matrixState(c object) object {
	switch state := c["served"]; state {
	case true:
		return object{"state": "served"}
	case "not_configurable":
		return object{"state": "not_declared"}
	case "untestable":
		return object{"state": "untestable", "reason": str(c["reason"])}
	default:
		return object{"state": "not_served", "reason": strings.TrimSpace(verdict(state) + ": " + str(c["reason"]))}
	}
}
func version(s object) string {
	build, gateway := str(s["build"]), str(s["gateway"])
	if i := strings.LastIndexByte(build, ':'); i >= 0 {
		return build[i+1:]
	}
	if strings.HasPrefix(gateway, build+"-") {
		return build[strings.LastIndexByte(build, '-')+1:]
	}
	return strings.TrimPrefix(build, gateway+"-")
}

var calibrated = func() []string {
	names := strings.Fields("added_latency_p50_us added_latency_p99_us cpu_us_per_request")
	for _, b := range bounds {
		names = append(names, "frontier_"+b.name+"_rps")
	}
	return append(names, strings.Fields("added_ttft_p50_us added_ttft_p99_us streams_sustained streams_sustained_fps idle_rss_mib steady_state_rss_mib peak_rss_mib recovered_rss_mib")...)
}()

func measurement(c object, metric string) any {
	if name, ok := strings.CutPrefix(metric, "frontier_"); ok {
		return obj(group(c, "frontier")[strings.TrimSuffix(name, "_rps")])["rps"]
	}
	return c[metric]
}
func calibrate(measured map[string]object, board object, filename, note string) object {
	outliers := []object{}
	compared := 0
	matrix := cells(board)
	for _, k := range orderedCells(measured) {
		if matrix[k]["served"] != true {
			continue
		}
		peer := extract(matrix[k])
		for _, metric := range calibrated {
			a, ok := num(measurement(measured[k], metric))
			b, ok2 := num(measurement(peer, metric))
			if !ok || !ok2 || b == 0 {
				continue
			}
			compared++
			pct := (a - b) / b * 100
			if math.Abs(pct) > 12 {
				outliers = append(outliers, object{"cell": k, "metric": metric, "board": b, "ours": a, "delta_pct": math.RoundToEven(pct*10) / 10})
			}
		}
	}
	out := object{"board_snapshot": filename, "board_measured_at": board["measured_at"], "band_pct": 12.0, "compared": compared, "within_band": compared - len(outliers), "outliers": outliers}
	if note != "" {
		out["note"] = note
	}
	return out
}

type snapshot struct {
	name, sha string
	data      object
}

func (s snapshot) source() object {
	health := group(group(s.data, "rig"), "box_qualify")
	return object{"file": strings.TrimSuffix(filepath.Base(s.name), ".gz"), "sha256": s.sha, "measured_at": s.data["measured_at"], "box_health": object{"outcome": health["outcome"], "observed_rps": health["observed_rps"], "baseline_rps": health["baseline_rps"], "drift_pct": health["drift_pct"]}}
}

type options struct {
	definition, calibrate, teardown, box, noteCalibration, id, display, scope, data, rerun string
	ours, dry                                                                              bool
	notes, paths                                                                           []string
}

func firstString(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
func buildEntrant(ss []snapshot, opt options, instrument object) (object, error) {
	first := ss[0].data
	build := str(first["build"])
	def := object{}
	var err error
	if opt.definition != "" {
		def, err = readObject(opt.definition)
		if err != nil {
			return nil, err
		}
	}
	matrix, measured := map[string]object{}, map[string]object{}
	var sources []object
	var times []string
	for _, s := range ss {
		if s.data["build"] != build {
			return nil, fmt.Errorf("the snapshots are of different builds")
		}
		sources = append(sources, s.source())
		times = append(times, str(s.data["measured_at"]))
		for key, c := range cells(s.data) {
			state := matrixState(c)
			if state["state"] == "served" && matrix[key]["state"] == "served" {
				return nil, fmt.Errorf("%s is served in more than one snapshot", key)
			}
			if matrix[key] == nil || state["state"] == "served" {
				matrix[key] = state
			}
			if c["served"] == true {
				measured[key] = extract(c)
			}
		}
	}
	count := 0
	for _, c := range matrix {
		if c["state"] != "not_declared" {
			count++
		}
	}
	declared := object{"board_cells": nil, "board_untestable": nil, "run_cells": count}
	if len(def) > 0 {
		count = 0
		for _, row := range list(def["matrix"]) {
			if s, ok := row.(string); ok {
				count += strings.Count(s, "1")
			} else {
				for _, bit := range list(row) {
					if bit == "1" {
						count++
					}
				}
			}
		}
		declared["board_cells"] = count
		declared["board_untestable"] = len(list(def["untestable"]))
	}
	e := object{"id": firstString(opt.id, str(first["gateway"])), "display": firstString(opt.display, str(def["display"]), str(first["gateway"])), "language": def["lang"], "version": version(first), "build": build, "status": "measured", "ours": opt.ours, "measured_at": slices.Min(times), "declared": declared, "sources": sources, "matrix": matrix, "cells": measured, "calibration": nil, "teardown": nil}
	if opt.scope != "" {
		e["scope_note"] = opt.scope
	}
	if len(opt.notes) > 0 {
		e["notes"] = opt.notes
	}
	if opt.calibrate != "" {
		board, err := readObject(opt.calibrate)
		if err != nil {
			return nil, err
		}
		if board["build"] != build {
			return nil, fmt.Errorf("calibration snapshot build %v differs from %s", board["build"], build)
		}
		if !strings.HasPrefix(str(group(group(board, "rig"), "engine")["commit"]), str(instrument["engine_commit"])) {
			return nil, fmt.Errorf("calibration snapshot was not measured by the pinned engine commit")
		}
		e["calibration"] = calibrate(measured, board, filepath.Base(opt.calibrate), opt.noteCalibration)
	}
	if opt.teardown != "" {
		e["teardown"], err = teardown(opt.teardown, str(e["measured_at"]), opt.box)
		if err != nil {
			return nil, err
		}
	}
	return e, nil
}

func stringList(a any) []string {
	var out []string
	for _, v := range list(a) {
		out = append(out, str(v))
	}
	return out
}
func buildCampaign(ss []snapshot, opt options) (object, error) {
	c, err := readObject(opt.rerun)
	if err != nil {
		return nil, err
	}
	var versions []string
	for _, b := range list(c["builds"]) {
		versions = append(versions, str(obj(b)["version"]))
	}
	if len(versions) != 2 || versions[0] == "" || versions[1] == "" || versions[0] == versions[1] {
		return nil, fmt.Errorf("the campaign must name exactly two different builds")
	}
	byDefinition := map[string]object{}
	boxes := list(c["boxes"])
	if len(boxes) == 0 {
		return nil, fmt.Errorf("campaign has no boxes")
	}
	for _, v := range boxes {
		box := obj(v)
		for _, name := range stringList(box["definitions"]) {
			if byDefinition[name] != nil {
				return nil, fmt.Errorf("definition %s occurs in more than one box", name)
			}
			byDefinition[name] = box
		}
	}
	var sources []object
	data := map[string]object{}
	var stamps []string
	var e issues
	for _, s := range ss {
		gateway, build := str(s.data["gateway"]), str(s.data["build"])
		v := build[strings.LastIndexByte(build, '-')+1:]
		if !slices.Contains(versions, v) {
			e.add(false, "%s: build %s is neither of campaign versions", s.name, build)
			continue
		}
		box := byDefinition[gateway]
		if box == nil {
			e.add(false, "%s: definition %s is on no campaign box", s.name, gateway)
			continue
		}
		for key, cell := range cells(s.data) {
			if cell["served"] != true {
				continue
			}
			e.add(slices.Contains(stringList(box["cells"]), key), "%s is not one of box %s's cells", key, box["name"])
			if data[key] == nil {
				data[key] = object{}
			}
			e.add(data[key][v] == nil, "%s of build %s is measured more than once", key, v)
			data[key][v] = extract(cell)
		}
		source := s.source()
		maps.Copy(source, object{"definition": gateway, "version": v, "box": box["name"]})
		sources = append(sources, source)
		stamps = append(stamps, str(s.data["measured_at"]))
	}
	slices.SortStableFunc(sources, func(a, b object) int {
		if n := strings.Compare(str(a["box"]), str(b["box"])); n != 0 {
			return n
		}
		return strings.Compare(str(a["measured_at"]), str(b["measured_at"]))
	})
	for _, v := range boxes {
		box := obj(v)
		for _, k := range stringList(box["cells"]) {
			for _, ver := range versions {
				e.add(data[k][ver] != nil, "box %s: %s was not measured for %s", box["name"], k, ver)
			}
		}
		var order []string
		for _, s := range sources {
			if s["box"] == box["name"] {
				order = append(order, str(s["version"]))
			}
		}
		e.add(slices.Equal(order, stringList(box["order"])), "box %s: builds ran in order %v, not the declared order", box["name"], order)
	}
	if err := e.err(); err != nil {
		return nil, err
	}
	c["sources"] = sources
	c["cells"] = data
	c["teardown"], err = teardown(opt.teardown, slices.Min(stamps), "")
	return c, err
}
