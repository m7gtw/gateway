package main

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReports(t *testing.T) {
	for _, mode := range []string{"set", "count", "atomic"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			secondCount := "1"
			if mode == "set" {
				secondCount = "0"
			}
			inputs := map[string]string{
				"a.out": "p/a.go:1.1,2.2 3 1\np/a.go:3.1,4.2 2 0\nq/b.go:1.1,2.2 4 0\nq/b.go:3.1,4.2 1 1\n",
				"b.out": "p/a.go:1.1,2.2 3 " + secondCount + "\np/a.go:3.1,4.2 2 1\n",
			}
			for name, body := range inputs {
				if err := os.WriteFile(filepath.Join(dir, name), []byte("mode: "+mode+"\n"+body), 0600); err != nil {
					t.Fatal(err)
				}
			}
			merged, md, js := filepath.Join(dir, "merged"), filepath.Join(dir, "report"), filepath.Join(dir, "json")
			if err := run([]string{dir, "--merged", merged, "--markdown", md, "--json", js}, io.Discard); err != nil {
				t.Fatal(err)
			}
			read := func(path string) []byte {
				t.Helper()
				b, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				return b
			}
			want := "3 2"
			if mode == "set" {
				want = "3 1"
			}
			if !strings.Contains(string(read(merged)), "p/a.go:1.1,2.2 "+want+"\n") || !strings.Contains(string(read(md)), "total **60.0%** of 10 statements") {
				t.Fatal("invalid merged totals")
			}
			var data map[string]totals
			if err := json.Unmarshal(read(js), &data); err != nil {
				t.Fatal(err)
			}
			if data["q"] != (totals{5, 1, 20}) || data["p"] != (totals{5, 5, 100}) {
				t.Fatal(data)
			}
		})
	}
}
func TestInvalidProfiles(t *testing.T) {
	for _, bad := range []string{"", "mode: bad\n", "mode: count\n", "mode: set\ninvalid\n", "mode: set\np.go:1.1,2.2 2 0\n"} {
		p := profile{blocks: make(map[location]block)}
		if err := p.read(strings.NewReader("mode: set\np.go:1.1,2.2 1 1\n")); err != nil {
			t.Fatal(err)
		}
		if err := p.read(strings.NewReader(bad)); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	dir := t.TempDir()
	if err := run([]string{dir, "--merged", filepath.Join(dir, "merged"), "--markdown", filepath.Join(dir, "md")}, io.Discard); err == nil {
		t.Fatal("accepted missing profiles")
	}
}
