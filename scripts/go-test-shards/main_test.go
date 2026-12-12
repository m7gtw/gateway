package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestInvocation(t *testing.T) {
	inv := inventory{Gateway: gateway, Packages: []string{other}, Groups: [][]string{{"Example", "FuzzInput", "TestOne"}, {"TestÉcriture"}}}
	flags := []string{"-race", "-count=1", "-timeout=90m"}
	for _, coverage := range []string{"", t.TempDir()} {
		var calls [][]string
		var out bytes.Buffer
		err := runGroups(inv, flags, coverage, &out, func(args []string) error { calls = append(calls, args); return nil })
		if err != nil || len(calls) != 3 || !strings.Contains(out.String(), "group 2/2: 1") {
			t.Fatal(err, calls, out.String())
		}
		for i, args := range calls {
			if !slices.Equal(args[:4], append([]string{"test"}, flags...)) {
				t.Fatal(args)
			}
			if coverage != "" && args[4] != "-coverprofile="+filepath.Join(coverage, []string{"packages.out", "gateway-001.out", "gateway-002.out"}[i]) {
				t.Fatal(args)
			}
		}
		if calls[0][len(calls[0])-1] != other || !slices.Equal(calls[1][len(calls[1])-3:], []string{"-run", "^(Example|FuzzInput|TestOne)$", gateway}) || !slices.Contains(calls[2], "^(TestÉcriture)$") {
			t.Fatal(calls)
		}
	}
	inv.Packages = nil
	numbers := []int{2, 7}
	total := 10
	inv.Numbers = &numbers
	inv.Total = &total
	var calls [][]string
	var log bytes.Buffer
	sentinel := errors.New("test failed")
	err := runGroups(inv, nil, "/profiles", &log, func(a []string) error { calls = append(calls, a); return sentinel })
	if !errors.Is(err, sentinel) || len(calls) != 1 || !strings.Contains(log.String(), "group 2/10") || !strings.HasSuffix(calls[0][1], "gateway-002.out") {
		t.Fatal(err, calls, log.String())
	}
}
func TestSelectedPlanSymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fixture needs symlink privileges")
	}
	file := filepath.Join(t.TempDir(), "selection.json")
	if err := os.WriteFile(file, []byte(`{"go_unit":"all"}`), 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "selected")
	if err := os.Symlink(file, link); err != nil {
		t.Fatal(err)
	}
	data, err := readInput(link)
	if err != nil || string(data) != `{"go_unit":"all"}` {
		t.Fatal(err)
	}
}

func TestCoverageDirectory(t *testing.T) {
	parent := t.TempDir()
	p := filepath.Join(parent, "new", "profiles")
	if err := coverageDir(p); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p, "stale.out"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{p, "relative/profiles"} {
		if err := coverageDir(name); err == nil {
			t.Fatal(name)
		}
	}
	if runtime.GOOS != "windows" {
		link := filepath.Join(parent, "link")
		if err := os.Symlink(t.TempDir(), link); err != nil {
			t.Fatal(err)
		}
		if err := coverageDir(link); err == nil {
			t.Fatal("accepted coverage symlink")
		}
	}
}
func TestSelectorsAndArguments(t *testing.T) {
	for _, flag := range []string{"-run=X", "-test.run=X", "-skip=.", "-list=.", "-count=0", "-timeout=30m", "-shuffle=on", "-short", "-test.short", "-fuzz=x", "-bench=x", "-args", "'unterminated", "'-test.run=x'"} {
		if checkGOFLAGS(flag) == nil {
			t.Fatal(flag)
		}
	}
	if err := checkGOFLAGS("-mod=readonly '-tags=demo'"); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"--ra"}, {"--count=0"}, {"--count="}, {"--timeout=0m"}, {"--timeout=1h"}, {"--timeout=30s"}, {"--", "-run=TestOne"}, {"--shard=01/2"}} {
		var out bytes.Buffer
		if n := execute(args, t.TempDir(), &out, &out); n != 2 {
			t.Fatal(args, n, out.String())
		}
	}
}
func TestGoCommand(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "denynet"), []byte("fixture"), 0700); err != nil {
		t.Fatal(err)
	}
	wrapper, err := openWrapper(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer wrapper.file.Close()
	r := runner{dir: dir, wrapper: wrapper}
	cmd := r.command("test", "-race", other)
	want := []string{"go", "test", deniedFlag, "-race", other}
	args := cmd.Args
	if len(args) < len(want) {
		t.Fatal(args)
	}
	args = args[len(args)-len(want):]
	if !reflect.DeepEqual(args, want) || !slices.Contains(cmd.Env, "GOPROXY=off") || !slices.Contains(cmd.Env, "GOTOOLCHAIN=local") {
		t.Fatal(cmd.Args)
	}
	r.wrapper = nil
	if cmd := r.command("test", other); !slices.Equal(cmd.Args, []string{"go", "test", other}) || cmd.Env != nil {
		t.Fatal(cmd.Args)
	}
}
func TestCLI(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX process fixture")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0700); err != nil {
		t.Fatal(err)
	}
	script := `#!/bin/sh
set -eu
echo "$*" >> "$CALLS"
if [ "$1" = build ]; then
 cat > "$3" <<'WRAPPER'
#!/bin/sh
if [ "$1" = -from-fd ]; then shift; elif [ "$1" = -workdir ]; then cd "$2" || exit 1; shift 2; fi
if [ "$1" = -prove ]; then echo "${PROOF-network denial proven}"; exit 0; fi
test "$GOPROXY" = off && test "$GOTOOLCHAIN" = local || exit 44
exec "$@"
WRAPPER
 chmod +x "$3"
elif [ "$1" = list ]; then
 printf '%s\n' github.com/m7gtw/gateway/internal/gateway github.com/m7gtw/gateway/internal/config
elif echo "$*" | grep -q -- '-list'; then
 printf 'TestOne\nExample\nok\tgithub.com/m7gtw/gateway/internal/gateway\t(cached)\n'
elif [ "${FAIL_CHILD:-0}" != 0 ]; then
 exit "$FAIL_CHILD"
fi
`
	if err := os.WriteFile(filepath.Join(bin, "go"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	logs := filepath.Join(dir, "calls")
	t.Setenv("CALLS", logs)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("GOFLAGS", "")
	t.Setenv(coverageEnv, "")
	for _, tc := range []struct {
		args        []string
		fail, proof string
		want        int
	}{
		{[]string{"--list", "--deny-network"}, "0", "network denial proven", 0},
		{[]string{"--deny-network", "--race", "--count=1", "--timeout=60m"}, "0", "network denial proven", 0},
		{[]string{"--deny-network"}, "0", "missing", 1}, {[]string{}, "17", "", 17},
	} {
		t.Setenv("FAIL_CHILD", tc.fail)
		t.Setenv("PROOF", tc.proof)
		if err := os.WriteFile(logs, nil, 0600); err != nil {
			t.Fatal(err)
		}
		var out, diag bytes.Buffer
		n := execute(tc.args, dir, &out, &diag)
		if n != tc.want {
			t.Fatalf("%v: %d %s %s", tc, n, out.String(), diag.String())
		}
		data, err := os.ReadFile(logs)
		if err != nil {
			t.Fatal(err)
		}
		calls := string(data)
		if tc.proof == "missing" && strings.Contains(calls, "list ./...") {
			t.Fatal("inventory ran without denial proof")
		}
		if slices.Contains(tc.args, "--list") && (!strings.HasPrefix(out.String(), "{") || strings.Contains(calls, " -run ")) {
			t.Fatal(out.String(), calls)
		}
		if slices.Contains(tc.args, "--timeout=60m") && (!strings.Contains(calls, deniedFlag+" -race -count=1 -timeout=60m") || strings.Contains(calls, "-timeout=60m -list")) {
			t.Fatal(calls)
		}
		if tc.fail == "17" && strings.Contains(calls, " -run ") {
			t.Fatal("continued after child failure")
		}
	}
	t.Setenv("FAIL_CHILD", "0")
	if err := os.MkdirAll(filepath.Join(dir, "scripts"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "scripts/go-test-times.json"), []byte(`{"packages":{"github.com/m7gtw/gateway/internal/config":1},"gateway_groups":{"1":50}}`), 0600); err != nil {
		t.Fatal(err)
	}
	var planOut, planDiag bytes.Buffer
	if n := execute([]string{"--list", "--shard", "1/2"}, dir, &planOut, &planDiag); n != 0 {
		t.Fatal(n, planDiag.String())
	}
	var part inventory
	if err := json.Unmarshal(planOut.Bytes(), &part); err != nil || !slices.Equal(*part.Numbers, []int{1}) || *part.Total != 1 || len(part.Packages) != 0 {
		t.Fatal(part, err)
	}
	if w, err := readWeights("../../scripts/go-test-times.json"); err != nil || len(w.Packages) == 0 || len(w.Groups) == 0 {
		t.Fatal("checked-in weights", err)
	}

	err := exec.Command("sh", "-c", "kill -TERM $$").Run()
	if exitCode(err) != 143 {
		t.Fatal(err)
	}
}
