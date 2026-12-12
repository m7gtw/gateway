package main

import (
	"bytes"
	"context"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

const postgresStub = `#!/bin/sh
if [ "$1" = build ]; then
cat > "$3" <<'WRAP'
#!/bin/sh
if [ "$1" = -from-fd ]; then shift; elif [ "$1" = -workdir ]; then cd "$2" || exit 1; shift 2; fi
if [ "$1" = -prove ]; then
  [ -n "$STUB_UNPROVEN" ] && { echo 'denynet: network denial not proven: stub' >&2; exit 1; }
  echo 'network denial proven: stub'; exit 0
fi
echo "wrapped $1 $2" >> "$STUB_WRAP_LOG"
exec "$@"
WRAP
chmod +x "$3"
exit 0
fi
[ "$1" = test ] && [ "$2" = -c ] && [ "$3" = -o ] || exit 9
out=$4
printf '%s\n' "$5" > "$out.pkg"
cat > "$out" <<'BIN'
#!/bin/sh
if [ -n "$STUB_ARGV" ]; then
  pkg=$(cat "$0.pkg")
  [ "$PWD" = "$STUB_ROOT/${pkg#./}" ] || exit 11
  printf '%s %s\n' "$pkg" "$*" >> "$STUB_ARGV"
  if [ "$1" = -test.list ]; then cat inventory; exit 0; fi
fi
if [ "$1" = -test.list ]; then [ -z "$STUB_LIST_ERROR" ] || exit 1; printf 'TestA\nTestB\n%s\n' "${STUB_THIRD:-TestC}"; [ -n "$STUB_EXTRA" ] && printf '%s\n' "$STUB_EXTRA"; exit 0; fi
case "$*" in *TestBad*) echo '--- FAIL: TestBad (0.00s)'; echo '    x_test.go:1: broken'; exit 1;; esac
case "$*" in *TestHang*) printf 'panic: test timed out after 20m0s\n\trunning tests:\n\t\tTestHang (19m58s)\n\ngoroutine 7 [select]:\n\tx_test.go:9 +0x2f\n'; i=0; while [ $i -lt 70 ]; do echo 'goroutine dump line'; i=$((i+1)); done; exit 2;; esac
echo PASS
BIN
chmod +x "$out"
`

func dbFixture(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, pkg := range postgresPackages(shard{}) {
		if err := os.MkdirAll(filepath.Join(dir, pkg), 0700); err != nil {
			t.Fatal(err)
		}
	}
	bin := filepath.Join(dir, "stub")
	if err := os.Mkdir(bin, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "go"), []byte(postgresStub), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	for _, key := range databaseEnv {
		t.Setenv(key, "fixture")
	}
	t.Setenv("GOFLAGS", "")
	t.Setenv("STUB_EXTRA", strings.Join(moneyTests, "\n"))
	t.Setenv("STUB_ARGV", "")
	t.Setenv("STUB_WRAP_LOG", filepath.Join(dir, "wrapper.log"))
	for _, key := range []string{"STUB_UNPROVEN", "STUB_THIRD", "STUB_LIST_ERROR"} {
		t.Setenv(key, "")
	}
	return dir
}

func dbResult(dir string, args ...string) (int, string, string) {
	var out, diag bytes.Buffer
	code := postgresExecute(context.Background(), args, dir, &out, &diag)
	return code, out.String(), diag.String()
}

func TestDatabasePartition(t *testing.T) {
	names := make([]string, 101)
	for i := range names {
		names[i] = fmt.Sprintf("Test%03d", i)
	}
	for _, count := range []int{1, 2, 4, 7, 16} {
		var tests, packages []string
		for k := 1; k <= count; k++ {
			s := shard{k, count}
			mine := postgresPackages(s)
			if len(mine) == 0 || mine[0] != gatewayDB {
				t.Fatal("missing gateway package")
			}
			packages = append(packages, mine[1:]...)
			slice := share(names, s)
			if len(slice) == 0 {
				t.Fatal("empty test share")
			}
			tests = append(tests, slice...)
		}
		want := slices.Sorted(slices.Values(postgresPackages(shard{})[1:]))
		slices.Sort(packages)
		slices.Sort(tests)
		if !slices.Equal(packages, want) || !slices.Equal(tests, names) {
			t.Fatal("overlapping or missing package/test", count)
		}
	}
}

func TestDatabaseRunnerRejectsInvalidInputs(t *testing.T) {
	dir := dbFixture(t)
	for _, key := range databaseEnv {
		t.Run(key, func(t *testing.T) {
			t.Setenv(key, "")
			code, out, err := dbResult(dir)
			if code != 2 || out != "" || !strings.Contains(err, key+" is not set") {
				t.Fatal(code, out, err)
			}
		})
	}
	for _, argv := range [][]string{{"--jobs", "0"}, {"--jobs", "17"}, {"--jobs", "many"}, {"--timeout", "0m"}, {"--timeout", "2s"}, {"--shard", "0/4"}, {"--shard", "5/4"}, {"--shard", "1/17"}, {"--shard", "x"}, {"--shard="}, {"extra"}} {
		if code, _, _ := dbResult(dir, argv...); code != 2 {
			t.Fatal("accepted", argv)
		}
	}
	for _, tc := range []struct {
		key, val, want string
		args           []string
	}{
		{"STUB_EXTRA", "", "has none", []string{"--shard", "4/4"}},
		{"STUB_EXTRA", strings.Join(moneyTests[1:], "\n"), "money-path tests missing from " + moneyPackage + ": " + moneyTests[0], nil},
		{"STUB_THIRD", "TestB", "invalid or duplicate", nil},
		{"STUB_THIRD", "invalid test name", "invalid or duplicate", nil},
		{"STUB_LIST_ERROR", "1", "test inventory", nil},
		{"STUB_UNPROVEN", "1", "not proven", []string{"--deny-network"}},
	} {
		t.Run(tc.want, func(t *testing.T) {
			t.Setenv(tc.key, tc.val)
			code, _, err := dbResult(dir, tc.args...)
			if code != 1 || !strings.Contains(err, tc.want) {
				t.Fatal(code, err)
			}
		})
	}
	if _, err := os.Stat(os.Getenv("STUB_WRAP_LOG")); !os.IsNotExist(err) {
		t.Fatal("unproven wrapper started a command")
	}
}

func TestDatabaseRunnerExecutesTwoWaves(t *testing.T) {
	dir := dbFixture(t)
	code, out, err := dbResult(dir, "--jobs", "2", "--deny-network")
	if code != 0 {
		t.Fatal(err)
	}
	total := 3 + len(moneyTests)
	first := 2 + len(modulePackages) + 1
	want := fmt.Sprintf("%d runnable functions in %d parallel parts, then %d", total*(1+len(modulePackages)+len(storePackages))+len(moneyTests), first, len(storePackages))
	if !strings.Contains(out, want) || !strings.Contains(out, fmt.Sprintf("(%s, %d functions,", moneyPackage, len(moneyTests))) || !strings.Contains(out, "network denial proven") {
		t.Fatal(out)
	}
	var reported []string
	for line := range strings.SplitSeq(out, "\n") {
		if strings.Contains(line, pgName+": part ") {
			reported = append(reported, line)
		}
	}
	if len(reported) != first+len(storePackages) {
		t.Fatalf("wrong number of parts: %d", len(reported))
	}
	for i, pkg := range storePackages {
		if !strings.Contains(reported[first+i], "("+pkg+",") {
			t.Fatal("analytics did not run last")
		}
	}
	raw, err2 := os.ReadFile(os.Getenv("STUB_WRAP_LOG"))
	if err2 != nil {
		t.Fatal(err2)
	}
	lines := string(raw)
	if strings.Count(lines, "wrapped go test\n") != len(postgresPackages(shard{})) || strings.Count(lines, " -test.list\n") != len(postgresPackages(shard{})) || strings.Count(lines, " -test.count=1\n") != len(reported) {
		t.Fatal("build, inventory, or test ran without denial", lines)
	}
}

func TestDatabaseConcurrentShardsCoverEntireSuite(t *testing.T) {
	if i := slices.Index(os.Args, "pg-suite-fixture"); i >= 0 && i > 1 && os.Args[i-1] == "--" {
		os.Exit(postgresMain(os.Args[i+1:], os.Getenv("STUB_ROOT"), os.Stdout, os.Stderr))
	}
	dir := dbFixture(t)
	t.Setenv("STUB_ROOT", dir)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	packages := append([]string{gatewayDB}, modulePackages...)
	packages = append(packages, moneyPackage)
	packages = append(packages, storePackages...)
	// Record every -test.list and exact -test.run received by a compiled
	// package's executable, including the package it was invoked from.
	// Construct the expected stripes independently of the runner's planner.
	const count = 4
	expected := make([][]string, count)
	for index, pkg := range packages {
		names := []string{fmt.Sprintf("TestOnly%d", index), fmt.Sprintf("FuzzCase%d", index), fmt.Sprintf("ExamplePackage%d", index)}
		switch pkg {
		case gatewayDB:
			for j := 23; j >= 0; j-- {
				names = append(names, fmt.Sprintf("TestGateway%02d", j))
			}
		case moneyPackage:
			names = append(names, moneyTests...)
		}
		if err := os.WriteFile(filepath.Join(dir, pkg, "inventory"), []byte(strings.Join(names, "\n")+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if pkg == moneyPackage {
			names = slices.Clone(moneyTests)
		}
		slices.Sort(names)
		for k := 0; k < count; k++ {
			if index > 0 && (index-1)%count != k {
				continue
			}
			expected[k] = append(expected[k], pkg+" -test.list ^(Test|Example|Fuzz)")
			parts := [][]string{names}
			if pkg == gatewayDB {
				parts = make([][]string, 2)
				for j, n := range names {
					if j%count == k {
						partIndex := (j / count) % 2
						parts[partIndex] = append(parts[partIndex], n)
					}
				}
			}
			for _, part := range parts {
				expected[k] = append(expected[k], pkg+" -test.count=1 -test.timeout=20m -test.run ^("+strings.Join(part, "|")+")$")
			}
		}
	}
	for k, want := range expected {
		shard := strconv.Itoa(k+1) + "/4"
		t.Run(shard, func(t *testing.T) {
			log := filepath.Join(t.TempDir(), "argv")
			t.Setenv("STUB_ARGV", log)
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, exe, "-test.run=^TestDatabaseConcurrentShardsCoverEntireSuite$", "--", "pg-suite-fixture", "--jobs", "2", "--shard", shard) // #nosec G204 -- this test executable invoking its disposable fixture above.
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("runner: %v\n%s", err, out)
			}
			data, err := os.ReadFile(log)
			if err != nil {
				t.Fatal(err)
			}
			got := strings.Split(strings.TrimSpace(string(data)), "\n")
			slices.Sort(got)
			slices.Sort(want)
			if !slices.Equal(got, want) {
				t.Fatalf("argv mismatch for %s\ngot %q\nwant %q", shard, got, want)
			}
		})
	}
}

func TestDatabaseFailuresNameTheCause(t *testing.T) {
	dir := dbFixture(t)
	for _, which := range []string{"TestBad", "TestHang"} {
		t.Run(which, func(t *testing.T) {
			t.Setenv("STUB_THIRD", which)
			code, out, err := dbResult(dir, "--jobs", "3")
			if code != 1 || !strings.Contains(out, " FAILED ") {
				t.Fatal(code, out, err)
			}
			failures, _, _ := strings.Cut(out, "last 60 lines")
			if which == "TestBad" && !strings.Contains(failures, "x_test.go:1: broken") {
				t.Fatal("missing failure")
			}
			if which == "TestHang" && (!strings.Contains(failures, "panic: test timed out after 20m0s\n\trunning tests:\n\t\tTestHang (19m58s)\n") || strings.Contains(failures, "goroutine 7")) {
				t.Fatal("missing timeout or dumped entire stack", failures)
			}
		})
	}
}

func TestOwnedDatabaseInventoryCoversRealPackages(t *testing.T) {
	root := "../.."
	source, err := filepath.Glob(filepath.Join(root, "internal/store/*_test.go"))
	if err != nil {
		t.Fatal(err)
	}
	var store strings.Builder
	for _, path := range source {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		store.Write(data)
	}
	for _, name := range moneyTests {
		if !strings.Contains(store.String(), "func "+name+"(t *testing.T)") {
			t.Fatal("missing money invariant", name)
		}
	}
	modules, err := filepath.Glob(filepath.Join(root, "ee/*/*_gateway_test.go"))
	if err != nil {
		t.Fatal(err)
	}
	actual := map[string]bool{}
	for _, path := range modules {
		rel, err := filepath.Rel(root, filepath.Dir(path))
		if err != nil {
			t.Fatal(err)
		}
		actual["./"+filepath.ToSlash(rel)] = true
	}
	if len(actual) != len(modulePackages) {
		t.Fatal("module catalog no longer matches gateway tests", actual)
	}
	for _, pkg := range modulePackages {
		if !actual[pkg] {
			t.Fatal("module missing from tests", pkg)
		}
	}
	users := map[string]bool{}
	err = filepath.WalkDir(root, func(path string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if e.IsDir() {
			if e.Name() == ".git" || e.Name() == "node_modules" {
				return fs.SkipDir
			}
			return nil
		}
		if !e.Type().IsRegular() || !strings.HasSuffix(path, "_test.go") {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if bytes.Contains(data, []byte("testservices."+"ClickHouse(")) {
			rel, err := filepath.Rel(root, filepath.Dir(path))
			if err != nil {
				return err
			}
			users["./"+filepath.ToSlash(rel)] = true
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	delete(users, "./internal/testservices")
	if len(users) == 0 {
		t.Fatal("ClickHouse tests missing")
	}
	delete(users, gatewayDB)
	for _, pkg := range modulePackages {
		delete(users, pkg)
	}
	if len(users) != len(storePackages) {
		t.Fatal("unlisted ClickHouse tests", users)
	}
	for _, pkg := range storePackages {
		if !users[pkg] {
			t.Fatal("missing ClickHouse tests", pkg)
		}
	}
}

func TestCompiledDatabaseTarget(t *testing.T) {
	for _, name := range []string{"unchanged", "binary inode", "binary mode", "binary symlink", "directory inode", "directory symlink"} {
		t.Run(name, func(t *testing.T) {
			dir := dbFixture(t)
			src, err := os.OpenRoot(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer src.Close()
			scratch, err := os.OpenRoot(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer scratch.Close()
			var out bytes.Buffer
			r := postgresRunner{runner: runner{dir: dir, stdout: &out, stderr: &out}, ctx: t.Context(), source: src, scratch: scratch}
			target, err := r.compile(gatewayDB, 0)
			if err != nil {
				t.Fatal(err, out.String())
			}
			binary := filepath.Join(scratch.Name(), target.leaf)
			cwd := filepath.Join(dir, target.pkg)
			switch name {
			case "binary inode", "binary symlink":
				if err := os.Rename(binary, binary+".original"); err != nil {
					t.Fatal(err)
				}
				if name == "binary inode" {
					err = os.WriteFile(binary, []byte("replacement"), 0700)
				} else {
					err = os.Symlink(binary+".original", binary)
				}
			case "binary mode":
				err = os.Chmod(binary, 0600)
			case "directory inode", "directory symlink":
				if err := os.Rename(cwd, cwd+".original"); err != nil {
					t.Fatal(err)
				}
				if name == "directory inode" {
					err = os.Mkdir(cwd, 0700)
				} else {
					err = os.Symlink(cwd+".original", cwd)
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			cmd, err := r.testCommand(target, "-test.list", runnable)
			if name != "unchanged" {
				if err == nil || cmd != nil {
					t.Fatal("accepted replacement target", name)
				}
				return
			}
			if err != nil || cmd.Path != binary || cmd.Dir != cwd {
				t.Fatal(cmd, err)
			}
		})
	}
}
