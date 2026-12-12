package main

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
)

var summaries = []string{"Added latency", "CPU cost per request", "Throughput frontier", "Streaming", "Memory"}

const firstCampaign = "Our gateway: October build vs current build"

func headings(rows [][]string) ([]string, error) {
	if len(rows) == 0 || len(rows[0]) == 0 {
		return nil, errors.New("empty benchmark table")
	}
	seen := map[string]bool{}
	for _, name := range rows[0] {
		if name == "" || seen[name] {
			return nil, fmt.Errorf("empty or repeated benchmark column %q", name)
		}
		seen[name] = true
	}
	return rows[0], nil
}
func rowMap(header, row []string) (map[string]string, error) {
	if len(header) != len(row) {
		return nil, fmt.Errorf("table row has %d cells for %d columns", len(row), len(header))
	}
	out := map[string]string{}
	for i, name := range header {
		out[name] = row[i]
	}
	return out, nil
}
func sectionName(r rerun) string {
	if r.Section != "" {
		return r.Section
	}
	return firstCampaign
}

func (r *result) metric(where, key, column, text string, s source) bool {
	if lookup, ok := columns[column]; ok {
		v, reason := s.value(key, lookup)
		r.compare(where, text, v, reason)
		return true
	}
	if _, ok := bounds[column]; ok {
		v, reason := s.frontier(key, column)
		r.frontier(where, text, v, reason)
		return true
	}
	return false
}

func (r *result) rerun(items []item, c rerun, dirs []*os.Root) error {
	label := sectionName(c)
	if len(c.Builds) != 2 || c.Builds[0].Version == "" || c.Builds[0].Version == c.Builds[1].Version {
		return fmt.Errorf("%s: expected two distinct versions", label)
	}
	var sources [2]source
	for i, b := range c.Builds {
		e := entrant{ID: label + " " + b.Version, Cells: map[string]fields{}}
		for k, builds := range c.Cells {
			v, ok := builds[b.Version]
			if !ok {
				return fmt.Errorf("%s: missing build %s in %s", label, b.Version, k)
			}
			e.Cells[k] = v
		}
		for _, file := range c.Sources {
			if file.Version == b.Version {
				e.Sources = append(e.Sources, file)
			}
		}
		s, fallback, err := readSource(e, dirs, true)
		if err != nil {
			return err
		}
		sources[i] = s
		if fallback {
			r.fallback++
		}
	}
	active := false
	tables := 0
	full := map[string]string{}
	for _, item := range items {
		if item.tag == "h2" {
			active = item.text == label
			continue
		}
		if item.tag == "pre" {
			maps.Copy(full, fullDigests(item.text))
			continue
		}
		if item.tag != "table" || !active {
			continue
		}
		header, err := headings(item.rows)
		if err != nil {
			return err
		}
		if header[0] != "Cell" {
			continue
		}
		tables++
		for _, row := range item.rows[1:] {
			cells, err := rowMap(header, row)
			if err != nil {
				return err
			}
			key := strings.ReplaceAll(cells["Cell"], " → ", ">")
			for i, s := range sources {
				if s.cells[key] == nil {
					r.problems = append(r.problems, fmt.Sprintf("%s: cell %s missing for %s", label, key, c.Builds[i].Version))
				}
			}
			for _, col := range header {
				metric, version, ok := strings.Cut(col, " · ")
				if !ok {
					continue
				}
				where := label + "/" + key + "/" + col
				switch version {
				case c.Builds[0].Version, c.Builds[1].Version:
					i := 0
					if version == c.Builds[1].Version {
						i = 1
					}
					if !r.metric(where, key, metric, cells[col], sources[i]) {
						r.problems = append(r.problems, where+": unknown metric")
					}
				case "Δ":
					var values [2]any
					for i, s := range sources {
						if _, ok := bounds[metric]; ok {
							v, _ := s.frontier(key, metric)
							values[i] = v["rps"]
						} else if lookup, ok := columns[metric]; ok {
							values[i], _ = s.value(key, lookup)
						} else {
							return fmt.Errorf("%s: unknown change column", where)
						}
					}
					want := delta(values[0], values[1], metric == "Growth (MiB/min)")
					r.assert(cells[col] == want, where, cells[col], want)
				default:
					r.problems = append(r.problems, where+": unknown build")
				}
			}
		}
	}
	if tables == 0 {
		r.problems = append(r.problems, label+": no per-cell table")
	}
	for _, file := range c.Sources {
		r.assert(validSHA(file.SHA256) && full[file.File] == file.SHA256, label+"/full sha256 of "+file.File, full[file.File], file.SHA256)
	}
	return nil
}

func (r *result) entrantRow(e entrant, s source, row map[string]string) error {
	r.compare("Entrants/"+e.Display+"/cells measured", row["Cells measured"], float64(len(s.cells)), "")
	var stamps []string
	var health []fields
	if s.raw {
		for _, m := range s.meta {
			stamps = append(stamps, str(m["measured_at"]))
			health = append(health, obj(obj(m["rig"])["box_qualify"]))
		}
	} else {
		for _, f := range e.Sources {
			stamps = append(stamps, f.MeasuredAt)
			health = append(health, f.Health)
		}
	}
	if len(stamps) == 0 {
		return fmt.Errorf("%s: measured entrant has no source", e.ID)
	}
	run := strings.NewReplacer("T", " ", "Z", " UTC").Replace(slices.Min(stamps))
	r.assert(run != "" && row["Run (UTC)"] == run, "Entrants/"+e.Display+"/run", row["Run (UTC)"], run)
	shown := box.FindAllStringSubmatch(row["Box health"], -1)
	if len(shown) != len(health) {
		return fmt.Errorf("%s: box health row count differs", e.ID)
	}
	for i, h := range health {
		r.compare("Entrants/"+e.Display+"/box rps", shown[i][1], h["observed_rps"], "")
		r.compare("Entrants/"+e.Display+"/box drift", shown[i][2], h["drift_pct"], "")
		if h["outcome"] != "pass" {
			r.problems = append(r.problems, e.Display+": box health did not pass")
		}
	}
	return nil
}
func (r *result) row(section, sub string, e entrant, s source, header []string, cells map[string]string) error {
	where := section + "/" + e.Display
	if e.Status != "measured" {
		for k, v := range cells {
			if k != "Gateway" && k != "Cells declared on the board" && v != "pending" && v != "—" {
				r.problems = append(r.problems, where+": numbers on a pending row")
				break
			}
		}
		return nil
	}
	switch section {
	case "Entrants":
		return r.entrantRow(e, s, cells)
	case "Served cells":
		_, names, ok := strings.Cut(cells["Served cells"], ": ")
		listed := map[string]bool{}
		for k := range strings.SplitSeq(names, ", ") {
			listed[strings.ReplaceAll(k, " → ", ">")] = true
		}
		r.assert(ok && slices.Equal(slices.Sorted(maps.Keys(listed)), slices.Sorted(maps.Keys(s.cells))), where, cells["Served cells"], slices.Sorted(maps.Keys(s.cells)))
	case "Audit trail":
		file := cells["Snapshot"]
		prefix := cells["sha256"]
		ok := slices.ContainsFunc(e.Sources, func(source sourceFile) bool {
			return source.File == file && validSHA(source.SHA256) && prefix != "" && strings.HasPrefix(source.SHA256, prefix)
		})
		r.assert(ok, where+"/"+file, prefix, "recorded snapshot digest")
	default:
		key := strings.ReplaceAll(cells["Cell"], " → ", ">")
		if s.cells[key] == nil {
			r.problems = append(r.problems, where+": cell "+key+" is not served")
			return nil
		}
		if sub != "" {
			where = section + "/" + sub
		}
		for _, col := range header {
			name := where + "/" + key + "/" + col
			value := cells[col]
			if r.metric(name, key, col, value, s) {
				continue
			}
			if col == "Translation verified" {
				v, _ := s.value(key, "perf.egress_reverified")
				lhs, rhs, ok := strings.Cut(key, ">")
				want := "same dialect"
				if v == true {
					want = "yes"
				}
				r.assert(ok && value == want && (want == "yes" || lhs == rhs), name, value, want)
			}
		}
	}
	return nil
}

func check(items []item, d data, dirs []*os.Root) (result, error) {
	var r result
	byName := map[string]entrant{}
	sources := map[string]source{}
	seen := map[string]map[string]bool{}
	for _, section := range summaries {
		seen[section] = map[string]bool{}
	}
	if d.Entrants == nil || len(d.Entrants) == 0 && len(d.campaigns()) == 0 {
		return r, errors.New("no entrants in reproduction data")
	}
	for _, e := range d.Entrants {
		if _, duplicate := byName[e.Display]; duplicate || e.ID == "" || e.Display == "" {
			return r, fmt.Errorf("invalid entrant %q", e.Display)
		}
		byName[e.Display] = e
		if e.Status == "measured" {
			if _, exists := sources[e.ID]; exists {
				return r, fmt.Errorf("duplicate measured entrant %q", e.ID)
			}
			s, fallback, err := readSource(e, dirs, len(d.campaigns()) > 0)
			if err != nil {
				return r, err
			}
			sources[e.ID] = s
			if fallback {
				r.fallback++
			}
		}
	}
	section, sub := "", ""
	var full map[string]string
	for _, item := range items {
		switch item.tag {
		case "h2":
			section, sub = item.text, ""
			continue
		case "h3":
			sub = item.text
			continue
		case "pre":
			if section == "Audit trail" {
				full = fullDigests(item.text)
			}
			continue
		case "table":
		default:
			continue
		}
		if seen[section] == nil && section != "Full results per gateway" && section != "Entrants" && section != "Served cells" && section != "Audit trail" {
			continue
		}
		header, err := headings(item.rows)
		if err != nil {
			return r, err
		}
		for _, row := range item.rows[1:] {
			cells, err := rowMap(header, row)
			if err != nil {
				return r, err
			}
			name := strings.TrimSuffix(cells["Gateway"], " (this product)")
			if section == "Full results per gateway" {
				for _, e := range d.Entrants {
					if strings.HasPrefix(sub, e.Display+" ") {
						name = e.Display
						break
					}
				}
			}
			e, ok := byName[name]
			if !ok {
				r.problems = append(r.problems, section+"/"+sub+": row for unknown gateway "+name)
				continue
			}
			if seen[section] != nil && e.Status == "measured" {
				seen[section][e.ID] = true
			}
			if err = r.row(section, sub, e, sources[e.ID], header, cells); err != nil {
				return r, err
			}
		}
	}
	for _, c := range d.campaigns() {
		if err := r.rerun(items, c, dirs); err != nil {
			return r, err
		}
	}
	for _, section := range summaries {
		if !slices.Equal(slices.Sorted(maps.Keys(seen[section])), slices.Sorted(maps.Keys(sources))) {
			r.problems = append(r.problems, section+": missing rows for measured entrants")
		}
	}
	for _, e := range d.Entrants {
		for _, f := range e.Sources {
			r.assert(validSHA(f.SHA256) && full[f.File] == f.SHA256, "Audit trail/full sha256 of "+f.File, full[f.File], f.SHA256)
		}
	}
	return r, nil
}
