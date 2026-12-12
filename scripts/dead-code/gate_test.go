package deadcode

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

func readText(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestGateVerdicts(t *testing.T) {
	const accepted = "internal/a/a.go:3:6: unreachable func: kept\n"
	const fixture = "internal/fixtures/f.go:9:6: unreachable func: Clone\n"
	const extra = "internal/b/b.go:1:6: unreachable func: unused\n"
	const nested = "internal/fixtures/sub/s.go:1:6: unreachable func: Sub\n"
	const both = accepted + fixture
	const unused = "internal/c/c.go:2:5: var x is unused (U1000)"
	source := readText(t, "../dead-code.sh")
	for _, tc := range []struct {
		name, findings, unused, live, missing string
		toolFails                             bool
		code                                  int
		want, absent                          []string
	}{
		{name: "accepted", findings: both, live: "a path", want: []string{"dead code check passed\n"}},
		{name: "unreachable", findings: both + extra + nested, live: "a path", code: 1,
			want: []string{"internal/b/b.go unused", "internal/fixtures/sub/s.go Sub"}, absent: []string{"Clone", "kept"}},
		{name: "both tools report", findings: both + extra, unused: unused, live: "a path", code: 1,
			want: []string{"internal/b/b.go unused", "var x is unused"}},
		{name: "stale exception", findings: fixture, live: "a path", code: 1,
			want: []string{"no longer reports", "internal/a/a.go kept"}},
		{name: "no binary seen", code: 1, want: []string{"not seeing the binaries"}},
		{name: "missing deadcode", missing: "deadcode", code: 2, want: []string{"missing deadcode", "scripts/install-security-tools.sh"}},
		{name: "missing staticcheck", missing: "staticcheck", code: 2, want: []string{"missing staticcheck", "scripts/install-security-tools.sh"}},
		{name: "analyzer error", toolFails: true, code: 1, want: []string{"packages contain errors"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			for _, sub := range []string{"scripts", "tools"} {
				if err := os.Mkdir(filepath.Join(root, sub), 0700); err != nil {
					t.Fatal(err)
				}
			}
			files := map[string]string{
				"scripts/dead-code.sh":              source,
				"scripts/dead-code-allow.txt":       "# reason\n\ninternal/a/a.go kept\n",
				"scripts/test-support-packages.txt": "# fixtures\ninternal/fixtures\n",
				"tools/deadcode":                    "#!/bin/sh\nif [ \"$FAIL_TOOL\" = true ]; then echo 'packages contain errors' >&2; exit 1; fi\ncase \"$*\" in *whylive*) printf '%s' \"$LIVE\" ;; *) printf '%s' \"$FINDINGS\" ;; esac\n",
				"tools/staticcheck":                 "#!/bin/sh\nif [ -n \"$UNUSED\" ]; then echo \"$UNUSED\"; exit 1; fi\n",
			}
			delete(files, "tools/"+tc.missing)
			for name, body := range files {
				mode := os.FileMode(0600)
				if strings.HasPrefix(name, "tools/") {
					mode = 0700
				}
				if err := os.WriteFile(filepath.Join(root, name), []byte(body), mode); err != nil {
					t.Fatal(err)
				}
			}
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			cmd := exec.CommandContext(ctx, "sh", "scripts/dead-code.sh")
			cmd.Dir = root
			cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + root, "SECURITY_TOOLS=" + filepath.Join(root, "tools"),
				"FINDINGS=" + tc.findings, "LIVE=" + tc.live, "UNUSED=" + tc.unused}
			if tc.toolFails {
				cmd.Env = append(cmd.Env, "FAIL_TOOL=true")
			}
			data, err := cmd.CombinedOutput()
			var exit *exec.ExitError
			if err != nil && !errors.As(err, &exit) {
				t.Fatal(err)
			}
			if got := cmd.ProcessState.ExitCode(); got != tc.code {
				t.Fatalf("exit %d, want %d: %s", got, tc.code, data)
			}
			text := string(data)
			if tc.code == 0 && text != "dead code check passed\n" {
				t.Fatalf("unexpected success output %q", text)
			}
			for _, message := range tc.want {
				if !strings.Contains(text, message) {
					t.Errorf("missing %q in %q", message, text)
				}
			}
			for _, message := range tc.absent {
				if strings.Contains(text, message) {
					t.Errorf("unexpected %q in %q", message, text)
				}
			}
		})
	}
}

func TestRepositoryExceptions(t *testing.T) {
	entry := regexp.MustCompile(`^[A-Za-z0-9_./-]+\.go [A-Za-z0-9_.]+$`)
	reason := false
	for _, line := range strings.Split(readText(t, "../dead-code-allow.txt"), "\n") {
		switch {
		case strings.HasPrefix(line, "#"):
			reason = true
		case strings.TrimSpace(line) == "":
			reason = false
		case !reason || !entry.MatchString(line):
			t.Errorf("invalid or unexplained exception %q", line)
		}
	}
	for _, line := range strings.Split(readText(t, "../test-support-packages.txt"), "\n") {
		if strings.TrimSpace(line) == "" || strings.HasPrefix(line, "#") {
			continue
		}
		info, err := os.Stat(filepath.Join("..", "..", line))
		if err != nil || !info.IsDir() {
			t.Errorf("missing test support package %q", line)
		}
	}
}
