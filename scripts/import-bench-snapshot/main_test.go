package main

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func fixture(t *testing.T, name string) object {
	t.Helper()
	m, err := readObject("testdata/" + name + ".json")
	if err != nil {
		t.Fatal(err)
	}
	return m
}
func TestValidation(t *testing.T) {
	var cases []struct {
		Name  string
		Edits []struct {
			Path        []string
			Value       any
			Remove, NaN bool
		}
		Valid bool
	}
	b, err := os.ReadFile("testdata/validation.json")
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(b, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) < 20 {
		t.Fatal(len(cases))
	}
	inst := fixture(t, "instrument")
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			s := fixture(t, "snapshot")
			for _, e := range c.Edits {
				var parent any = s
				for _, k := range e.Path[:len(e.Path)-1] {
					switch v := parent.(type) {
					case object:
						parent = v[k]
					case []any:
						i, err := strconv.Atoi(k)
						if err != nil {
							t.Fatal(err)
						}
						parent = v[i]
					default:
						t.Fatal(k)
					}
				}
				m := obj(parent)
				k := e.Path[len(e.Path)-1]
				if e.Remove {
					delete(m, k)
				} else if e.NaN {
					m[k] = math.NaN()
				} else {
					m[k] = e.Value
				}
			}
			if err := validate(s, inst); (err == nil) != c.Valid {
				t.Fatal(c.Valid, err)
			}
		})
	}
	want := fixture(t, "entry-output")
	got := extract(cells(fixture(t, "snapshot"))["openai>openai"])
	if !reflect.DeepEqual(want, got) {
		t.Fatal("published metrics differ from the snapshot contract", want, got)
	}
}

const audit = "$ aws ec2 describe-instances --filters Name=instance-state-name,Values=pending,running,stopping,stopped\n<empty>\n\n$ aws ec2 describe-volumes --query x\n<empty>\n"

func TestTeardown(t *testing.T) {
	p := filepath.Join(t.TempDir(), "audit.txt")
	snapTime := "2026-01-01T00:00:00Z"
	mtime := time.Date(2026, 6, 1, 3, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		s, box string
		valid  bool
	}{{audit, "", true}, {strings.ReplaceAll(audit, "<empty>", "<empty> unexpected"), "", false}, {strings.Replace(audit, "<empty>", "box-other", 1), "", false}, {strings.Replace(audit, "<empty>", "box-other", 1), "box-own", true}, {strings.Replace(audit, "<empty>", "box-own", 1), "box-own", false}, {strings.ReplaceAll(audit, "<empty>", "vol-a available"), "box-x", false}, {"$ aws incomplete\n", "", false}, {"", "", false}} {
		if err := os.WriteFile(p, []byte(c.s), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, mtime, mtime); err != nil {
			t.Fatal(err)
		}
		result, err := teardown(p, snapTime, c.box)
		if (err == nil) != c.valid {
			t.Fatal(c, err)
		}
		if err == nil && result["sha256"] != fmt.Sprintf("%x", sha256.Sum256([]byte(c.s))) {
			t.Fatal(result)
		}
	}
	if err := os.WriteFile(p, []byte(audit), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := teardown(p, "2100-01-01T00:00:00Z", ""); err == nil {
		t.Fatal("accepted stale audit")
	}
}
func writeJSON(t *testing.T, dir, name string, value any) string {
	t.Helper()
	raw, err := marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, name)
	if err = os.WriteFile(p, raw, 0600); err != nil {
		t.Fatal(err)
	}
	return p
}
func invoke(t *testing.T, code int, args ...string) string {
	t.Helper()
	var out, diag bytes.Buffer
	if got := run(args, &out, &diag); got != code {
		t.Fatalf("exit=%d; want %d: %s%s", got, code, &out, &diag)
	}
	return out.String() + diag.String()
}
func base(t *testing.T, dir string) string {
	return writeJSON(t, dir, "data.json", object{"instrument": fixture(t, "instrument"), "entrants": []object{{"id": "example-gw", "ours": true, "status": "pending"}}, "unknown_metadata": object{"retain": true}})
}
func readEntry(t *testing.T, p string) object {
	d, err := readObject(p)
	if err != nil {
		t.Fatal(err)
	}
	return obj(list(d["entrants"])[0])
}
func TestImport(t *testing.T) {
	dir := t.TempDir()
	data := base(t, dir)
	source := fixture(t, "snapshot")
	snap := writeJSON(t, dir, "run.json", source)
	initial, err := os.ReadFile(data)
	if err != nil {
		t.Fatal(err)
	}
	invoke(t, 0, snap, "--data", data, "--dry-run")
	after, _ := os.ReadFile(data)
	if !bytes.Equal(initial, after) {
		t.Fatal("dry-run edited data")
	}
	invoke(t, 1, snap, snap, "--data", data)
	after, _ = os.ReadFile(data)
	if !bytes.Equal(initial, after) {
		t.Fatal("failed import edited data")
	}
	invoke(t, 2, snap, "--calibration-note", "x", "--data", data)
	board := fixture(t, "snapshot")
	group(cells(board)["openai>openai"], "perf")["cpu_us_per_request"] = 1000.0
	peer := writeJSON(t, dir, "peer.json", board)
	invoke(t, 0, snap, "--data", data, "--calibrate", peer, "--calibration-note", "expected cause", "--note", "first", "--note", "second")
	e := readEntry(t, data)
	c := group(e, "calibration")
	if e["ours"] != true || e["version"] != "1.0" || !slices.Equal(stringList(e["notes"]), []string{"first", "second"}) || c["note"] != "expected cause" || len(list(c["outliers"])) == 0 {
		t.Fatal(e)
	}
	board["build"] = "different"
	peer = writeJSON(t, dir, "peer.json", board)
	invoke(t, 1, snap, "--data", data, "--calibrate", peer)
	group(group(source, "rig"), "engine")["dirty"] = true
	bad := writeJSON(t, dir, "bad.json", source)
	b, _ := os.ReadFile(data)
	invoke(t, 1, bad, "--data", data)
	after, _ = os.ReadFile(data)
	if !bytes.Equal(b, after) {
		t.Fatal("overwrote valid data")
	}
	for _, c := range []struct{ gateway, build, want string }{{"m7gtw-3a4981c-s1", "m7gtw-3a4981c", "3a4981c"}, {"gw", "gw-abc", "abc"}, {"gw", "example/gw:1.0", "1.0"}} {
		if got := version(object{"gateway": c.gateway, "build": c.build}); got != c.want {
			t.Fatal(c, got)
		}
	}
}
func TestRerun(t *testing.T) {
	dir := t.TempDir()
	data := base(t, dir)
	old, err := readObject(data)
	if err != nil {
		t.Fatal(err)
	}
	old["rerun"] = object{"id": "OLD"}
	writeJSON(t, dir, "data.json", old)
	makeSnapshot := func(v, ts string) string {
		s := fixture(t, "snapshot")
		s["gateway"] = "gw-" + v + "-s1"
		s["build"] = "gw-" + v
		s["measured_at"] = ts
		return writeJSON(t, dir, v+".json", s)
	}
	a, b := "aaaaaaa", "bbbbbbb"
	s1, s2 := makeSnapshot(a, "2026-01-01T01:00:00Z"), makeSnapshot(b, "2026-01-01T02:00:00Z")
	box := object{"name": "s1", "definitions": []string{"gw-" + a + "-s1", "gw-" + b + "-s1"}, "cells": []string{"openai>openai", "openai>anthropic"}, "order": []string{a, b}}
	c := object{"id": "NEW", "builds": []object{{"version": a}, {"version": b}}, "boxes": []object{box}}
	campaign := writeJSON(t, dir, "campaign.json", c)
	auditPath := filepath.Join(dir, "audit.txt")
	if err = os.WriteFile(auditPath, []byte(audit), 0600); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		invoke(t, 0, "--rerun", campaign, s1, s2, "--teardown", auditPath, "--data", data)
	}
	d, err := readObject(data)
	if err != nil {
		t.Fatal(err)
	}
	items := list(d["reruns"])
	if len(items) != 2 || obj(items[0])["id"] != "NEW" || obj(items[1])["id"] != "OLD" || d["rerun"] != nil {
		t.Fatal(d)
	}
	if got := len(obj(group(obj(items[0]), "cells")["openai>openai"])); got != 2 {
		t.Fatal(got)
	}
	invoke(t, 1, "--rerun", campaign, s1, "--teardown", auditPath, "--data", data)
	box["order"] = []string{b, a}
	writeJSON(t, dir, "campaign.json", c)
	invoke(t, 1, "--rerun", campaign, s1, s2, "--teardown", auditPath, "--data", data)
}

func TestCompressedDatasetIsPreserved(t *testing.T) {
	dir := t.TempDir()
	dataset := base(t, dir)
	raw, err := os.ReadFile(dataset)
	if err != nil {
		t.Fatal(err)
	}
	var compressed bytes.Buffer
	w := gzip.NewWriter(&compressed)
	if _, err = w.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err = w.Close(); err != nil {
		t.Fatal(err)
	}
	file := dataset + ".gz"
	if err = os.WriteFile(file, compressed.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	snapshot := writeJSON(t, dir, "snapshot.json", fixture(t, "snapshot"))
	if got := invoke(t, 1, snapshot, "--data", file); !strings.Contains(got, "uncompressed") {
		t.Fatal(got)
	}
	current, err := os.ReadFile(file)
	if err != nil || !bytes.Equal(current, compressed.Bytes()) {
		t.Fatal("compressed dataset changed", err)
	}
}

func TestUpdateFollowsOriginalDirectory(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows keeps an open root directory from being renamed")
	}
	parent := t.TempDir()
	dir := filepath.Join(parent, "dataset")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	dataset := base(t, dir)
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	old, info, err := readAt(root, filepath.Base(dataset))
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Rename(dir, dir+".moved"); err != nil {
		t.Fatal(err)
	}
	if err = os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	replacement := []byte("from other checkout")
	if err = os.WriteFile(dataset, replacement, 0600); err != nil {
		t.Fatal(err)
	}
	update := []byte("new")
	if err = atomicUpdate(root, filepath.Base(dataset), info, old, update); err != nil {
		t.Fatal(err)
	}
	got, err := root.ReadFile(filepath.Base(dataset))
	if err != nil || !bytes.Equal(got, update) {
		t.Fatal(err, string(got))
	}
	got, err = os.ReadFile(dataset)
	if err != nil || !bytes.Equal(got, replacement) {
		t.Fatal(err, string(got))
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Fatal("foreign directory modified", entries, err)
	}
}
