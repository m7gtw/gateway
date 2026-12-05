package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

func noEnvironment(t *testing.T) func(string) string {
	return func(name string) string { t.Fatalf("read %s before refusing the arguments", name); return "" }
}

// An unknown command or an extra argument never reaches the server
// path; before this, `gateway --help` started the server with the arguments
// ignored.
func TestUnknownArgumentsAreRefusedBeforeEnvironment(t *testing.T) {
	for _, args := range [][]string{{"--help"}, {"-v"}, {"serve"}, {"validate", "extra"}, {"keygen", "x"}, {"healthcheck", "x"}, {"version", "--json"}, {"edition", "extra"}, {"migrate", "--apply"}, {"migrate", "--check", "x"}, {"migrate", "check"}, {"--check"}, {"audit-verify", "--all"}, {"audit-verify", "--expect"}, {"audit-verify", "--expect", "5"}, {"audit-verify", "--expect", "5:ABC"}, {"audit-verify", "--expect", "-1:" + strings.Repeat("a", 64)}, {"audit-verify", "--expect", "1:" + strings.Repeat("a", 64), "--expect", "2:" + strings.Repeat("a", 64)}, {"audit-verify", "--expect-anchor", "1:" + strings.Repeat("a", 64), "x"}} {
		var out, errout bytes.Buffer
		if code := run(args, noEnvironment(t), &out, &errout); code != 2 {
			t.Fatalf("%v: exit %d", args, code)
		}
		if out.Len() != 0 || !strings.HasPrefix(errout.String(), "m7gtw, a self-hosted AI gateway\nusage: gateway ") {
			t.Fatalf("%v: stdout=%q stderr=%q", args, out.String(), errout.String())
		}
	}
}

func TestVersionReportsTheBuildWithoutEnvironment(t *testing.T) {
	var out, errout bytes.Buffer
	if code := run([]string{"version"}, noEnvironment(t), &out, &errout); code != 0 || errout.Len() != 0 {
		t.Fatalf("exit %d stderr %q", code, errout.String())
	}
	var got buildInfo
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Product != "m7gtw" || got.Version != version || got.Platform != runtime.GOOS+"/"+runtime.GOARCH || got.Go != runtime.Version() {
		t.Fatalf("%+v", got)
	}
}

// The documented link-time names must exist: -X silently ignores a renamed
// symbol, so build the real command with them and ask it.
func TestLinkerFlagsSetVersionAndRevision(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the command")
	}
	out := filepath.Join(t.TempDir(), "gateway")
	build := exec.Command("go", "build", "-trimpath", "-buildvcs=false", "-ldflags", "-X main.version=9.8.7-linked -X main.revision=linkedrev -X main.modified=false", "-o", out, ".")
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if raw, err := build.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, raw)
	}
	raw, err := exec.Command(out, "version").Output()
	if err != nil {
		t.Fatal(err)
	}
	var got buildInfo
	if err := json.Unmarshal(raw, &got); err != nil || got.Version != "9.8.7-linked" || got.Revision != "linkedrev" || got.Modified == nil || *got.Modified {
		t.Fatalf("%s %v", raw, err)
	}
}

// The NPX package and the executable report one development version.
func TestDevelopmentVersionMatchesTheNPXPackage(t *testing.T) {
	raw, err := os.ReadFile("../../deploy/npx/package.json")
	if err != nil {
		t.Fatal(err)
	}
	var pkg struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(raw, &pkg); err != nil {
		t.Fatal(err)
	}
	if pkg.Version != version {
		t.Fatalf("npx %s, executable %s", pkg.Version, version)
	}
	// The contract and the chart carry the same release name, so a reader of
	// the API reference or the chart never sees another version.
	for path, field := range map[string]string{
		"../../api/openapi.yaml":                   `(?m)^  version: (\S+)$`,
		"../../deploy/helm/gateway/Chart.yaml":     `(?m)^version: (\S+)$`,
		"../../deploy/helm/gateway/Chart.yaml#app": `(?m)^appVersion: (\S+)$`,
	} {
		raw, err := os.ReadFile(strings.TrimSuffix(path, "#app"))
		if err != nil {
			t.Fatal(err)
		}
		m := regexp.MustCompile(field).FindSubmatch(raw)
		if m == nil || string(m[1]) != version {
			t.Errorf("%s: version %q, executable %s", path, m, version)
		}
	}
	// The README and the release record name the first public release: the
	// release this development version leads to.
	release, _, _ := strings.Cut(version, "-")
	for _, path := range []string{"../../README.md", "../../RELEASED.md"} {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range regexp.MustCompile("first public release is `([^`]+)`").FindAllSubmatch(raw, -1) {
			if string(m[1]) != release {
				t.Errorf("%s: first public release %s, the development version leads to %s", path, m[1], release)
			}
		}
	}
}

func TestLinkedModifiedAcceptsOnlyTrueOrFalse(t *testing.T) {
	saved := modified
	t.Cleanup(func() { modified = saved })
	state := func(value string) string {
		modified = value
		if m := currentBuild().Modified; m != nil {
			return fmt.Sprint(*m)
		}
		return "absent"
	}
	if state("true") != "true" || state("false") != "false" {
		t.Fatal("linked true/false not reported")
	}
	// Any other linked value is ignored: the result is whatever the VCS stamp says.
	if unlinked := state(""); state("yes") != unlinked {
		t.Fatal("an invalid linked value changed modified")
	}
}

func TestLinkedRevisionWins(t *testing.T) {
	saved := revision
	t.Cleanup(func() { revision = saved })
	revision = "abc123"
	if got := currentBuild().Revision; got != "abc123" {
		t.Fatal(got)
	}
}
