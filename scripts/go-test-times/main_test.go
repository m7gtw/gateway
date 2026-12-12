package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestCompleteRound(t *testing.T) {
	const first = "PART: 1/2\n2026-12-10T12:50:20.9648191Z ok  \texample.org/core\t40.000s\nGo gateway group 1/2: 64 runnable functions\nok  \t" + gateway + "\t51.705s\n"
	const second = "PART: 2/2\nGo gateway group 2/2: 12 runnable functions\nok  \t" + gateway + "\t25.621s\n"
	for _, tc := range []struct {
		name string
		logs []string
		good bool
	}{
		{"complete", []string{first, second}, true},
		{"missing", []string{first}, false},
		{"missing package-only shard", []string{strings.Replace(first, "PART: 1/2", "PART: 1/3", 1), strings.Replace(second, "PART: 2/2", "PART: 2/3", 1)}, false},
		{"duplicate", []string{first, second, second}, false},
		{"duplicate package", []string{first, second + "ok  \texample.org/core\t2.0s\n"}, false},
		{"inconsistent", []string{first, strings.Replace(second, "2/2", "2/3", 1)}, false},
		{"failed", []string{first, second + "FAIL\texample.org/p\n"}, false},
		{"failed test", []string{first, second + "--- FAIL: TestTarget (0.01s)\n"}, false},
		{"extra result", []string{first, second + "ok  \t" + gateway + "\t1.0s\n"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			paths := []string{"--logs-dir=" + dir}
			for n, content := range tc.logs {
				name := strconv.Itoa(n) + ".log"
				file := filepath.Join(dir, name)
				if err := os.WriteFile(file, []byte(content), 0600); err != nil {
					t.Fatal(err)
				}
				paths = append(paths, name)
			}
			var stdout strings.Builder
			err := run(paths, &stdout)
			if (err == nil) != tc.good {
				t.Fatalf("unexpected result: %v", err)
			}
			if tc.good {
				var got record
				if err := json.Unmarshal([]byte(stdout.String()), &got); err != nil {
					t.Fatal(err)
				}
				if got.Packages["example.org/core"] != 15 || got.Groups["1"] != 51.7 || got.Groups["2"] != 25.6 {
					t.Fatalf("unexpected weights: %+v", got)
				}
			}
		})
	}
}
