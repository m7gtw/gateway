package main

import (
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"strings"
	"unicode/utf8"
)

type fields = map[string]any

func obj(v any) fields          { m, _ := v.(map[string]any); return m }
func str(v any) string          { s, _ := v.(string); return s }
func num(v any) (float64, bool) { n, ok := v.(float64); return n, ok }

type sourceFile struct {
	File, SHA256, Version string
	MeasuredAt            string `json:"measured_at"`
	Health                fields `json:"box_health"`
}
type entrant struct {
	ID, Display, Status string
	Sources             []sourceFile
	Cells               map[string]fields
}
type build struct{ Version string }
type rerun struct {
	ID, Section string
	Builds      []build
	Sources     []sourceFile
	Cells       map[string]map[string]fields
}
type data struct {
	Entrants []entrant
	Reruns   []rerun
	Rerun    *rerun
}

func (d data) campaigns() []rerun {
	if d.Reruns != nil {
		return d.Reruns
	}
	if d.Rerun != nil {
		return []rerun{*d.Rerun}
	}
	return nil
}

const limit int64 = 128 << 20

func limitedRead(r io.Reader) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, limit+1))
	if int64(len(b)) > limit {
		return nil, errors.New("benchmark input exceeds 128 MiB")
	}
	return b, err
}
func sourceBytes(tree *os.Root, name string, packed bool) ([]byte, error) {
	info, err := tree.Stat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", name)
	}
	f, err := tree.OpenFile(name, os.O_RDONLY|readFlags, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !opened.Mode().IsRegular() || !os.SameFile(info, opened) {
		return nil, errors.New("benchmark input changed while opening")
	}
	if packed {
		r, err := gzip.NewReader(f)
		if err != nil {
			return nil, err
		}
		defer r.Close()
		return limitedRead(r)
	}
	return limitedRead(f)
}
func snapshotBytes(dirs []*os.Root, name string) ([]byte, error) {
	if !fs.ValidPath(name) || name != path.Base(name) || !strings.HasSuffix(name, ".json") {
		return nil, fmt.Errorf("invalid snapshot filename %q", name)
	}
	for _, dir := range dirs {
		for _, ext := range []string{"", ".gz"} {
			b, err := sourceBytes(dir, name+ext, ext != "")
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return b, err
		}
	}
	return nil, nil
}

type source struct {
	cells map[string]fields
	meta  []fields
	raw   bool
}

func readSource(e entrant, dirs []*os.Root, optional bool) (source, bool, error) {
	if len(dirs) == 0 {
		return source{cells: e.Cells}, false, nil
	}
	s := source{cells: map[string]fields{}, raw: true}
	var missing []string
	for _, file := range e.Sources {
		b, err := snapshotBytes(dirs, file.File)
		if err != nil {
			return source{}, false, err
		}
		if b == nil {
			missing = append(missing, file.File)
			continue
		}
		sum := fmt.Sprintf("%x", sha256.Sum256(b))
		if sum != file.SHA256 {
			return source{}, false, fmt.Errorf("%s: sha256 of %s differs from the record", e.ID, file.File)
		}
		var snapshot fields
		if !utf8.Valid(b) {
			return source{}, false, fmt.Errorf("%s: invalid UTF-8", file.File)
		}
		if err = json.Unmarshal(b, &snapshot); err != nil {
			return source{}, false, err
		}
		upstreams := obj(obj(snapshot["matrix"])["upstreams"])
		if upstreams == nil {
			return source{}, false, fmt.Errorf("%s: missing matrix.upstreams", file.File)
		}
		for egress, upstream := range upstreams {
			cells := obj(obj(upstream)["cells"])
			if cells == nil {
				return source{}, false, fmt.Errorf("%s: missing cells for %s", file.File, egress)
			}
			for ingress, value := range cells {
				cell := obj(value)
				if cell["served"] == true {
					s.cells[ingress+">"+egress] = cell
				}
			}
		}
		s.meta = append(s.meta, snapshot)
	}
	if len(s.meta) == 0 && optional {
		return source{cells: e.Cells}, len(missing) > 0, nil
	}
	if len(missing) > 0 || len(s.meta) == 0 {
		return source{}, false, fmt.Errorf("%s: missing raw snapshots %s", e.ID, strings.Join(missing, ", "))
	}
	return s, false, nil
}

func (s source) value(key, field string) (any, string) {
	group, leaf, _ := strings.Cut(field, ".")
	cell := s.cells[key]
	if s.raw {
		if group == "stream" {
			value := obj(cell["stream"])["stream_served"]
			if value != true {
				reason := "None"
				if b, ok := value.(bool); ok && !b {
					reason = "False"
				} else if value != nil {
					reason = fmt.Sprint(value)
				}
				return nil, reason
			}
		}
		return obj(cell[group])[leaf], str(obj(obj(cell["absences"])[field])["reason"])
	}
	return cell[leaf], str(obj(cell["absent"])[leaf])
}

var bounds = map[string]any{"1 ms": float64(1000), "5 ms": float64(5000), "10 ms": float64(10000), "50 ms": float64(50000), "100 ms": float64(100000), "Unbounded": nil}

func (s source) frontier(key, label string) (fields, string) {
	name := strings.ReplaceAll(label, " ", "")
	if label == "Unbounded" {
		name = "none"
	}
	cell := s.cells[key]
	if s.raw {
		entries, _ := obj(cell["perf"])["frontier"].([]any)
		for _, v := range entries {
			r := obj(v)
			value, present := r["p99_bound_us"]
			bound, isNumber := num(value)
			if present && (bounds[label] == nil && value == nil || isNumber && bound == bounds[label]) {
				return r, str(obj(obj(cell["absences"])["perf.frontier."+name+".rps"])["reason"])
			}
		}
		return nil, ""
	}
	r := obj(obj(cell["frontier"])[name])
	return r, str(r["absent"])
}
