// Command import-bench-snapshot validates gateway benchmark evidence before
// replacing an entrant or recording a two-build benchmark campaign.
package main

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"time"
)

func parse(args []string, diag io.Writer) (options, error) {
	var opt options
	cwd, err := os.Getwd()
	if err != nil {
		return opt, err
	}
	root := cwd
	for p := cwd; ; p = filepath.Dir(p) {
		if fi, err := os.Stat(filepath.Join(p, "scripts/import-bench-snapshot")); err == nil && fi.IsDir() {
			root = p
			break
		}
		if filepath.Dir(p) == p {
			break
		}
	}
	f := flag.NewFlagSet("import-bench-snapshot", flag.ContinueOnError)
	f.SetOutput(diag)
	for _, v := range []struct {
		name  string
		field *string
		use   string
	}{{"definition", &opt.definition, "entrant definition"}, {"calibrate", &opt.calibrate, "board snapshot"}, {"teardown", &opt.teardown, "teardown evidence"}, {"box", &opt.box, "instance identifier"}, {"calibration-note", &opt.noteCalibration, "cause of calibration outliers"}, {"id", &opt.id, "entrant identifier"}, {"display", &opt.display, "display name"}, {"scope-note", &opt.scope, "scope of the measured cells"}, {"rerun", &opt.rerun, "two-build campaign"}} {
		f.StringVar(v.field, v.name, "", v.use)
	}
	f.StringVar(&opt.data, "data", filepath.Join(root, "docs/benchmarks/reproduction.json"), "benchmark data file")
	f.BoolVar(&opt.ours, "ours", false, "this gateway")
	f.BoolVar(&opt.dry, "dry-run", false, "validate without writing")
	f.Func("note", "fact about the run (repeatable)", func(s string) error { opt.notes = append(opt.notes, s); return nil })
	var named []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			opt.paths = append(opt.paths, args[i+1:]...)
			break
		}
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			opt.paths = append(opt.paths, arg)
			continue
		}
		named = append(named, arg)
		name, _, eq := strings.Cut(strings.TrimLeft(arg, "-"), "=")
		if !eq && f.Lookup(name) != nil && name != "ours" && name != "dry-run" && i+1 < len(args) {
			i++
			named = append(named, args[i])
		}
	}
	if err = f.Parse(named); err != nil {
		return opt, err
	}
	switch {
	case len(opt.paths) == 0:
		return opt, errors.New("supply at least one raw snapshot")
	case opt.noteCalibration != "" && opt.calibrate == "":
		return opt, errors.New("--calibration-note needs --calibrate")
	case opt.rerun != "" && opt.teardown == "":
		return opt, errors.New("--rerun needs --teardown")
	}
	return opt, nil
}

func records(raw []byte) ([]json.RawMessage, error) {
	var items []json.RawMessage
	err := json.Unmarshal(raw, &items)
	if err == nil && items == nil {
		err = errors.New("expected a list")
	}
	return items, err
}
func equalSources(a json.RawMessage, b any) bool {
	raw, err := marshal(b)
	if err != nil {
		return false
	}
	var x, y any
	return json.Unmarshal(a, &x) == nil && json.Unmarshal(raw, &y) == nil && reflect.DeepEqual(x, y)
}
func merge(d *doc, entry object, campaign bool) error {
	name := "entrants"
	if campaign {
		name = "reruns"
	}
	raw := d.fields[name]
	if campaign && (raw == nil || bytes.Equal(raw, []byte("null"))) {
		raw = []byte("[]")
		if old := d.fields["rerun"]; len(old) > 0 && !bytes.Equal(old, []byte("null")) {
			raw = append(append([]byte{'['}, old...), ']')
		}
	}
	if campaign {
		delete(d.fields, "rerun")
	}
	items, err := records(raw)
	if err != nil {
		return err
	}
	match := -1
	for i, old := range items {
		var fields map[string]json.RawMessage
		if err = json.Unmarshal(old, &fields); err != nil {
			return err
		}
		var id string
		if v := fields["id"]; len(v) > 0 {
			if err = json.Unmarshal(v, &id); err != nil {
				return err
			}
		}
		if id != str(entry["id"]) {
			continue
		}
		if match >= 0 {
			return fmt.Errorf("duplicate existing entry %q", id)
		}
		match = i
		if !campaign {
			var ours bool
			if b := fields["ours"]; len(b) > 0 {
				if err = json.Unmarshal(b, &ours); err != nil {
					return err
				}
			}
			entry["ours"] = entry["ours"] == true || ours
			if entry["teardown"] == nil && equalSources(fields["sources"], entry["sources"]) {
				if old := fields["teardown"]; old != nil {
					entry["teardown"] = old
				}
			}
		}
	}
	for _, k := range []string{"cells", "matrix"} {
		if m, ok := entry[k].(map[string]object); ok {
			entry[k] = orderedMatrix(m)
		}
	}
	fresh, err := marshal(entry)
	if err != nil {
		return err
	}
	if match >= 0 {
		items[match] = fresh
	} else if campaign {
		items = append([]json.RawMessage{fresh}, items...)
	} else {
		items = append(items, fresh)
	}
	return d.set(name, items)
}

func atomicUpdate(root *os.Root, filename string, original os.FileInfo, prev, new []byte) error {
	name := ".benchmark-import-" + rand.Text() + ".tmp"
	temp, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer root.Remove(name)
	if _, err = temp.Write(new); err == nil {
		err = temp.Chmod(original.Mode().Perm())
	}
	if err == nil {
		err = temp.Sync()
	}
	if closeErr := temp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	current, stat, err := readAt(root, filename)
	if err != nil {
		return err
	}
	info, err := root.Lstat(filename)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || !os.SameFile(info, original) || !os.SameFile(stat, original) || !bytes.Equal(current, prev) {
		return errors.New("benchmark dataset changed during import")
	}
	return root.Rename(name, filename)
}
func execute(opt options, out io.Writer) error {
	if strings.HasSuffix(opt.data, ".gz") {
		return errors.New("--data must name an uncompressed JSON dataset")
	}
	root, err := os.OpenRoot(filepath.Dir(opt.data))
	if err != nil {
		return err
	}
	defer root.Close()
	if !opt.dry {
		unlock, err := lockData(root)
		if err != nil {
			return fmt.Errorf("another import is writing the dataset: %w", err)
		}
		defer unlock()
	}
	raw, info, err := readAt(root, filepath.Base(opt.data))
	if err != nil {
		return err
	}
	doc, err := parseDoc(raw)
	if err != nil {
		return err
	}
	var instrument object
	if doc.fields["entrants"] == nil || json.Unmarshal(doc.fields["instrument"], &instrument) != nil || instrument == nil {
		return errors.New("not a reproduction data file")
	}
	snapshots, err := readSnapshots(opt.paths, instrument)
	if err != nil {
		return err
	}
	var e object
	if opt.rerun != "" {
		e, err = buildCampaign(snapshots, opt)
	} else {
		e, err = buildEntrant(snapshots, opt, instrument)
	}
	if err != nil {
		return err
	}
	count := len(e["cells"].(map[string]object))
	if opt.dry {
		if opt.rerun != "" {
			_, err = fmt.Fprintf(out, "OK rerun: %d cell(s) x 2 builds pass every check (dry run, nothing written)\n", count)
		} else {
			_, err = fmt.Fprintf(out, "OK %s %s: %d served cell(s) pass every check (dry run, nothing written)\n", e["id"], e["build"], count)
		}
		return err
	}
	if err = merge(&doc, e, opt.rerun != ""); err != nil {
		return err
	}
	// The existing dataset records its update time in the campaign's zone.
	campaignZone := time.FixedZone("campaign", -int((3 * time.Hour).Seconds()))
	if err = doc.set("updated_at", time.Now().In(campaignZone).Format(time.RFC3339)); err != nil {
		return err
	}
	new, err := doc.bytes()
	if err != nil {
		return err
	}
	if err = atomicUpdate(root, filepath.Base(opt.data), info, raw, new); err != nil {
		return err
	}
	if opt.rerun != "" {
		_, err = fmt.Fprintf(out, "recorded rerun: %d cell(s) x 2 builds from %d snapshot(s)\n", count, len(snapshots))
	} else {
		_, err = fmt.Fprintf(out, "recorded %s %s: %d served cell(s) -> %s\nnext: python3 scripts/render-performance.py && npm --prefix docs-site run build\n", e["id"], e["build"], count, opt.data)
	}
	return err
}
func run(args []string, out, diag io.Writer) int {
	opt, err := parse(args, diag)
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	if err != nil {
		fmt.Fprintln(diag, err)
		return 2
	}
	if err = execute(opt, out); err != nil {
		fmt.Fprintln(diag, "REFUSED:", err)
		return 1
	}
	return 0
}
func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }
