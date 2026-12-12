package main

import (
	"bytes"
	"errors"
	"go/parser"
	"go/token"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const imports = "package x\nimport (\n\t_ \"" + module + "/ee/alpha\"\n\t_ \"" + module + "/ee/delta\"\n)\n"

func fixture(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for _, w := range wiring {
		p := filepath.Join(root, w)
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(imports), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}
func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}
func TestScaffold(t *testing.T) {
	for _, name := range []string{"charlie", "zulu"} {
		t.Run(name, func(t *testing.T) {
			root := fixture(t)
			var out, diag bytes.Buffer
			args := []string{name, "--flag", "sample_reports", "--root", root}
			if rc := run(args, &out, &diag); rc != 0 {
				t.Fatal(diag.String())
			}
			if !strings.Contains(out.String(), "Linked into "+strings.Join(wiring, ", ")) {
				t.Fatal(out.String())
			}
			for _, w := range wiring {
				dest := filepath.Join(root, w)
				got := readFile(t, dest)
				added := "\t_ \"" + module + "/ee/" + name + "\"\n"
				if strings.Count(got, added) != 1 || strings.Replace(got, added, "", 1) != imports {
					t.Fatal(got)
				}
				if (strings.Index(got, added) < strings.Index(got, "/delta")) != (name < "delta") {
					t.Fatal("imports out of order", w, name)
				}
				if _, changed, err := importsWith(name, w, []byte(got)); changed || err != nil {
					t.Fatal(changed, err)
				}
				info, err := os.Stat(dest)
				if err != nil || info.Mode().Perm() != 0600 {
					t.Fatal("mode changed", err)
				}
			}
			pkg := filepath.Join(root, "ee", name)
			for _, suffix := range []string{".go", "_test.go"} {
				source := readFile(t, filepath.Join(pkg, name+suffix))
				if _, err := parser.ParseFile(token.NewFileSet(), name+suffix, source, parser.AllErrors); err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(source, "GET /api/admin/sample-reports") {
					t.Fatal("missing route")
				}
				if suffix == ".go" && (!strings.Contains(source, "eehooks.AdminRoutes = append") || !strings.Contains(source, "const flag = \"sample_reports\"") || !strings.Contains(source, "RequireSession(w, r, false)")) {
					t.Fatal("incomplete generated module")
				}
			}
			out.Reset()
			if rc := run(args, &out, &diag); rc != 1 || out.Len() != 0 || !strings.Contains(diag.String(), "exists") {
				t.Fatal(rc, diag.String())
			}
		})
	}
}
func TestNamesAndFlags(t *testing.T) {
	for _, args := range [][]string{{"Bad", "--flag", "ok_flag"}, {"a", "--flag", "ok_flag"}, {"has-dash", "--flag", "ok_flag"}, {"9lead", "--flag", "ok_flag"}, {"aa/../../bb", "--flag", "ok_flag"}, {"main", "--flag", "ok_flag"}, {"func", "--flag", "ok_flag"}, {"fine", "--flag", "Bad-Flag"}, {"fine", "--root", "."}, {"fine", "extra", "--flag", "ok_flag"}} {
		if rc := run(args, io.Discard, io.Discard); rc != 2 {
			t.Fatalf("%q: %d", args, rc)
		}
	}
	for _, args := range [][]string{{"--root", ".", "fine", "--flag=ok_flag"}, {"--flag", "ok_flag", "--root=.", "fine"}} {
		o, err := parse(args, io.Discard)
		if err != nil || o.name != "fine" || o.flag != "ok_flag" {
			t.Fatal(o, err)
		}
	}
}

type refusedOutput struct{}

func (refusedOutput) Write([]byte) (int, error) { return 0, errors.New("output closed") }
func TestFailuresLeaveWiringAndModulesIntact(t *testing.T) {
	for _, problem := range []string{"missing wiring", "comment anchor", "lock", "package symlink", "root symlink", "checklist error"} {
		t.Run(problem, func(t *testing.T) {
			root := fixture(t)
			target := filepath.Join(root, "ee", "sample")
			last := filepath.Join(root, wiring[len(wiring)-1])
			out := io.Writer(io.Discard)
			switch problem {
			case "missing wiring":
				if err := os.Remove(last); err != nil {
					t.Fatal(err)
				}
			case "comment anchor":
				if err := os.WriteFile(last, []byte("package x\n/*\n\t_ \""+module+"/ee/alpha\"\n*/\n"), 0600); err != nil {
					t.Fatal(err)
				}
			case "lock":
				if err := os.MkdirAll(filepath.Join(root, "ee"), 0700); err != nil {
					t.Fatal(err)
				}
				handle, err := os.OpenRoot(root)
				if err != nil {
					t.Fatal(err)
				}
				defer handle.Close()
				release, err := lockEE(handle)
				if err != nil {
					t.Fatal(err)
				}
				defer release()
			case "package symlink":
				if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(t.TempDir(), target); err != nil {
					t.Skip(err)
				}
			case "root symlink":
				if err := os.Symlink(t.TempDir(), filepath.Join(root, "ee")); err != nil {
					t.Skip(err)
				}
			case "checklist error":
				out = refusedOutput{}
			}
			if rc := run([]string{"sample", "--root", root, "--flag", "sample_flag"}, out, io.Discard); rc != 1 {
				t.Fatal("expected refusal", rc)
			}
			for _, w := range wiring[:2] {
				if got := readFile(t, filepath.Join(root, w)); got != imports {
					t.Fatal("partial wiring", w)
				}
			}
			if problem == "package symlink" {
				info, err := os.Lstat(target)
				if err != nil || info.Mode()&os.ModeSymlink == 0 {
					t.Fatal("overwrote existing link")
				}
			} else if _, err := os.Stat(target); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("partial package", err)
			}
			matches, err := filepath.Glob(filepath.Join(root, "ee", ".new-ee-module-*"))
			if err != nil || len(matches) > 0 {
				t.Fatal("left staging behind", matches, err)
			}
		})
	}
}

type interruptedWriter func() error

func (w interruptedWriter) Write([]byte) (int, error) { return 0, w() }

func TestRollbackPreservesConcurrentEdits(t *testing.T) {
	root := fixture(t)
	dest := filepath.Join(root, wiring[0])
	pkg := filepath.Join(root, "ee", "sample")
	source := filepath.Join(pkg, "sample.go")
	writer := interruptedWriter(func() error {
		if err := os.WriteFile(dest, []byte("concurrent wiring"), 0600); err != nil {
			t.Fatal(err)
		}
		// Replace the other wiring file with a different inode but identical bytes.
		second := filepath.Join(root, wiring[1])
		if err := os.WriteFile(second+".swap", []byte(readFile(t, second)), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(second+".swap", second); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(source, []byte("concurrent source"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(pkg, "keep.me"), []byte("concurrent file"), 0600); err != nil {
			t.Fatal(err)
		}
		return errors.New("checklist interrupted")
	})
	var diag bytes.Buffer
	if rc := run([]string{"sample", "--flag", "sample_flag", "--root", root}, writer, &diag); rc != 1 {
		t.Fatal(rc)
	}
	if !strings.Contains(diag.String(), "kept concurrent edits") || readFile(t, dest) != "concurrent wiring" || readFile(t, source) != "concurrent source" || readFile(t, filepath.Join(pkg, "keep.me")) != "concurrent file" {
		t.Fatalf("lost concurrent edits, %s", diag.String())
	}
	if got := readFile(t, filepath.Join(root, wiring[1])); !strings.Contains(got, "/ee/sample") {
		t.Fatal("overwrote the replacement inode")
	}
	if got := readFile(t, filepath.Join(root, wiring[2])); got != imports {
		t.Fatal("uncontended wiring was not restored")
	}
	if _, err := os.Stat(filepath.Join(pkg, "sample_test.go")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("uncontended generated file was not removed", err)
	}
}
