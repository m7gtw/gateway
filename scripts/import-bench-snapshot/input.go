package main

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

const maxSource int64 = 128 << 20

func readSource(path string) ([]byte, os.FileInfo, error) {
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, nil, err
	}
	defer root.Close()
	return readAt(root, filepath.Base(path))
}

func readAt(root *os.Root, name string) ([]byte, os.FileInfo, error) {
	info, err := root.Stat(name)
	if err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, nil, fmt.Errorf("not a regular file: %s", name)
	}
	f, err := root.OpenFile(name, os.O_RDONLY|readFlags, 0)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, nil, err
	}
	if !st.Mode().IsRegular() || !os.SameFile(st, info) {
		return nil, nil, errors.New("input changed while opening")
	}
	var r io.Reader = f
	if strings.HasSuffix(name, ".gz") {
		g, err := gzip.NewReader(f)
		if err != nil {
			return nil, nil, err
		}
		defer g.Close()
		r = g
	}
	b, err := io.ReadAll(io.LimitReader(r, maxSource+1))
	if err != nil {
		return nil, nil, err
	}
	if int64(len(b)) > maxSource || !utf8.Valid(b) {
		return nil, nil, fmt.Errorf("%s: invalid size or UTF-8", name)
	}
	return b, st, nil
}
func readObject(filename string) (object, error) {
	b, _, err := readSource(filename)
	if err != nil {
		return nil, err
	}
	var m object
	err = json.Unmarshal(b, &m)
	if err == nil && m == nil {
		err = errors.New("expected JSON object")
	}
	return m, err
}
func readSnapshots(paths []string, instrument object) ([]snapshot, error) {
	var out []snapshot
	var e issues
	for _, p := range paths {
		b, _, err := readSource(p)
		if err != nil {
			return nil, err
		}
		var m object
		if err = json.Unmarshal(b, &m); err != nil {
			return nil, err
		}
		if err = validate(m, instrument); err != nil {
			e = append(e, err.Error())
		}
		out = append(out, snapshot{p, fmt.Sprintf("%x", sha256.Sum256(b)), m})
	}
	return out, e.err()
}

var instances = regexp.MustCompile(`describe-instances --filters Name=instance-state-name,Values=pending,running`)
var volumes = regexp.MustCompile(`describe-volumes --query`)

func teardown(filename, measured, box string) (object, error) {
	b, st, err := readSource(filename)
	if err != nil {
		return nil, err
	}
	type block struct {
		cmd   string
		lines []string
	}
	var blocks []block
	active := false
	for _, line := range strings.Split(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n") {
		switch {
		case strings.HasPrefix(line, "$ "):
			blocks = append(blocks, block{cmd: line[2:]})
			active = true
		case strings.HasPrefix(line, "# "):
			active = false
		case active:
			blocks[len(blocks)-1].lines = append(blocks[len(blocks)-1].lines, line)
		}
	}
	read := func(re *regexp.Regexp) ([]string, error) {
		for _, block := range blocks {
			if re.MatchString(block.cmd) {
				return block.lines, nil
			}
		}
		return nil, errors.New("teardown lacks the instance and volume listings")
	}
	alive, err := read(instances)
	if err != nil {
		return nil, err
	}
	vol, err := read(volumes)
	if err != nil {
		return nil, err
	}
	var running []string
	for _, line := range alive {
		if f := strings.Fields(line); len(f) > 0 && strings.TrimSpace(line) != "<empty>" {
			running = append(running, f[0])
			if box == "" || f[0] == box {
				return nil, fmt.Errorf("teardown: instance %s still alive", f[0])
			}
		}
	}
	for _, line := range vol {
		if f := strings.Fields(line); len(f) > 0 && strings.TrimSpace(line) != "<empty>" {
			attached := false
			for _, s := range f {
				if s == "in-use" {
					attached = true
				}
			}
			if len(running) == 0 || !attached {
				return nil, errors.New("teardown: volumes left without a running instance")
			}
		}
	}
	t, err := timestamp(measured)
	if err != nil {
		return nil, err
	}
	if !st.ModTime().After(t) {
		return nil, errors.New("teardown audit written before the run started")
	}
	message := "no instance or volume left in the account"
	if len(running) > 0 {
		message = fmt.Sprintf("box %s gone; %d later campaign box(es) still running at audit time", box, len(running))
	}
	return object{"file": filepath.Base(filename), "sha256": fmt.Sprintf("%x", sha256.Sum256(b)), "audited_at": st.ModTime().UTC().Format(time.RFC3339), "result": message}, nil
}

// doc retains top-level key order and the original JSON values for untouched
// portions of the benchmark dataset, including past runs' numeric precision.
type doc struct {
	order  []string
	fields map[string]json.RawMessage
}

func parseDoc(b []byte) (doc, error) {
	d := doc{fields: map[string]json.RawMessage{}}
	dec := json.NewDecoder(bytes.NewReader(b))
	v, err := dec.Token()
	if err != nil || v != json.Delim('{') {
		return d, errors.New("expected benchmark data file")
	}
	for dec.More() {
		v, err := dec.Token()
		if err != nil {
			return d, err
		}
		k, ok := v.(string)
		if !ok || d.fields[k] != nil {
			return d, errors.New("duplicate benchmark data field")
		}
		var raw json.RawMessage
		if err = dec.Decode(&raw); err != nil {
			return d, err
		}
		d.order = append(d.order, k)
		d.fields[k] = raw
	}
	if _, err = dec.Token(); err != nil {
		return d, err
	}
	if _, err = dec.Token(); err != io.EOF {
		return d, errors.New("trailing data")
	}
	return d, nil
}
func marshal(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	err := enc.Encode(v)
	return bytes.TrimSpace(b.Bytes()), err
}
func (d *doc) set(k string, v any) error {
	b, err := marshal(v)
	if err != nil {
		return err
	}
	if _, ok := d.fields[k]; !ok {
		d.order = append(d.order, k)
	}
	d.fields[k] = b
	return nil
}
func (d doc) bytes() ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	first := true
	for _, k := range d.order {
		raw, ok := d.fields[k]
		if !ok {
			continue
		}
		if !first {
			b.WriteByte(',')
		}
		first = false
		name, _ := json.Marshal(k)
		b.Write(name)
		b.WriteByte(':')
		b.Write(raw)
	}
	b.WriteByte('}')
	var pretty bytes.Buffer
	if err := json.Indent(&pretty, b.Bytes(), "", "  "); err != nil {
		return nil, err
	}
	pretty.WriteByte('\n')
	return pretty.Bytes(), nil
}

// Matrix order is part of the report: client dialect first, upstream second,
// each in the instrument's declared order.
type orderedMatrix map[string]object

func (m orderedMatrix) MarshalJSON() ([]byte, error) {
	d := doc{order: orderedCells(m), fields: map[string]json.RawMessage{}}
	for _, k := range d.order {
		b, err := marshal(m[k])
		if err != nil {
			return nil, err
		}
		d.fields[k] = b
	}
	return d.bytes()
}
