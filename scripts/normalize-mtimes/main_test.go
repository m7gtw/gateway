package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func put(t *testing.T, dir, name, content string) {
	t.Helper()
	target := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}

func run(t *testing.T, dir string, env []string, program string, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, program, args...)
	cmd.Dir = dir
	// No parent repository selection, credentials, hooks or Go configuration
	// should reach a child operating on a disposable checkout.
	home := t.TempDir()
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "USERPROFILE=" + home,
		"TMPDIR=" + home, "TMP=" + home, "TEMP=" + home, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull,
		"GOPROXY=off", "GOTOOLCHAIN=local", "GOWORK=off"}
	if systemRoot := os.Getenv("SystemRoot"); systemRoot != "" {
		cmd.Env = append(cmd.Env, "SystemRoot="+systemRoot)
	}
	if cpus := os.Getenv("GOMAXPROCS"); cpus != "" {
		cmd.Env = append(cmd.Env, "GOMAXPROCS="+cpus)
	}
	cmd.Env = append(cmd.Env, env...)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s %v: %v\n%s", program, args, err, output)
	}
	return string(output)
}

func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	run(t, dir, nil, "git", append([]string{"-c", "user.name=CI", "-c", "user.email=ci@example.invalid", "-c", "commit.gpgSign=false"}, args...)...)
}

func commit(t *testing.T, dir string) {
	t.Helper()
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-qm", "fixture")
}

func clone(t *testing.T, scratch, origin, name string) string {
	t.Helper()
	dir := filepath.Join(scratch, name)
	git(t, scratch, "clone", "-q", origin, dir)
	return dir
}

func mtime(t *testing.T, dir, name string) int64 {
	t.Helper()
	info, err := os.Lstat(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	return info.ModTime().UnixNano()
}

func setOriginal(t *testing.T, dir, name string, ns int64) {
	t.Helper()
	at := time.Unix(0, ns)
	if err := os.Chtimes(filepath.Join(dir, name), at, at); err != nil {
		t.Fatal(err)
	}
}

func sameTime(t *testing.T, got, want int64) {
	t.Helper()
	// NTFS timestamps have 100 ns resolution.
	if runtime.GOOS == "windows" {
		want -= want % 100
	}
	if got != want {
		t.Fatalf("timestamp %d, want %d", got, want)
	}
}

func mustNormalize(t *testing.T, dir string) (int, int) {
	t.Helper()
	files, dirs, err := normalize(dir)
	if err != nil {
		t.Fatal(err)
	}
	return files, dirs
}

func TestCheckoutTimes(t *testing.T) {
	scratch := t.TempDir()
	origin := filepath.Join(scratch, "origin")
	put(t, origin, "pkg/testdata/input.txt", "aaaa\n")
	put(t, origin, "pkg/other.txt", "bbbb\n")
	put(t, origin, "README", "cccc\n")
	put(t, origin, ".gitignore", "dist/\nnode_modules/\n")
	if err := os.Symlink("README", filepath.Join(origin, "link")); err != nil {
		t.Fatal(err)
	}
	git(t, origin, "init", "-q", "-b", "main")
	commit(t, origin)
	a := clone(t, scratch, origin, "a")
	b := clone(t, scratch, origin, "b")
	mustNormalize(t, a)
	mustNormalize(t, b)
	for _, path := range []string{"pkg/testdata/input.txt", "pkg/other.txt", "README", "link", ".", "pkg", "pkg/testdata"} {
		if mtime(t, a, path) != mtime(t, b, path) {
			t.Fatalf("fresh clones disagree for %s", path)
		}
	}
	for _, path := range []string{".", "pkg", "pkg/testdata"} {
		sameTime(t, mtime(t, a, path), epochNS)
	}
	// Expected values are from the original SHA-256 timestamp format.
	sameTime(t, mtime(t, a, "README"), 960738654080709919)
	sameTime(t, mtime(t, a, "link"), 978961241545370014)
	old := mtime(t, a, "pkg/testdata/input.txt")
	put(t, a, "pkg/testdata/input.txt", "zzzz\n")
	mustNormalize(t, a)
	if got := mtime(t, a, "pkg/testdata/input.txt"); got == old || got < epochNS || got >= epochNS+spanNS {
		t.Fatal("same-size edit did not invalidate its timestamp")
	}
	for _, name := range []string{"dist/assets/app.js", "untracked.txt", "node_modules/dep/index.js"} {
		put(t, a, name, name)
	}
	setOriginal(t, a, "dist/assets/app.js", 2_000_000_000_000_000_000)
	setOriginal(t, a, "untracked.txt", 1_000_000_000_000_000_000)
	inside := mtime(t, a, "node_modules/dep/index.js")
	files, dirs := mustNormalize(t, a)
	if files != 7 || dirs < 6 {
		t.Fatalf("normalized %d files, %d directories", files, dirs)
	}
	sameTime(t, mtime(t, a, "node_modules"), epochNS)
	if inside != mtime(t, a, "node_modules/dep/index.js") || mtime(t, a, "node_modules/dep") == epochNS {
		t.Fatal("walked an opaque directory")
	}
	early, late := mtime(t, a, "untracked.txt"), mtime(t, a, "dist/assets/app.js")
	if early < epochNS+spanNS || early >= epochNS+spanNS+stepNS || late < epochNS+spanNS+stepNS || late >= epochNS+spanNS+2*stepNS {
		t.Fatal("generated files lost their rank", early, late)
	}
}

func TestDirectoryLinkAndOpaqueInputs(t *testing.T) {
	scratch := t.TempDir()
	dir := filepath.Join(scratch, "checkout")
	outside := filepath.Join(scratch, "outside")
	put(t, dir, "src/input", "tracked")
	git(t, dir, "init", "-q")
	commit(t, dir)
	put(t, outside, "file", "untouched")
	before := mtime(t, outside, "file")
	put(t, dir, "build/nested/generated", "generated")
	if err := os.Symlink("nested", filepath.Join(dir, "build", "internal")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "build", "external")); err != nil {
		t.Fatal(err)
	}
	mustNormalize(t, dir)
	sameTime(t, mtime(t, dir, "build/internal"), epochNS)
	sameTime(t, mtime(t, dir, "build/external"), epochNS)
	if before != mtime(t, outside, "file") {
		t.Fatal("external directory link was followed")
	}
	// Refuse a tracked directory swapped for an external link without touching its target.
	if err := os.Rename(filepath.Join(dir, "src"), filepath.Join(dir, "old-src")); err != nil {
		t.Fatal(err)
	}
	put(t, outside, "input", "outside")
	inputTime := mtime(t, outside, "input")
	if err := os.Symlink(outside, filepath.Join(dir, "src")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := normalize(dir); err == nil {
		t.Fatal("accepted a tracked path through an escaping link")
	}
	if mtime(t, outside, "input") != inputTime {
		t.Fatal("changed a file outside the checkout")
	}
}

func TestFixtureIgnoresParentRepositoryEnvironment(t *testing.T) {
	work := t.TempDir()
	external := filepath.Join(work, "external")
	repo := filepath.Join(work, "repo")
	put(t, external, "sentinel", "outside")
	git(t, external, "init", "-q")
	commit(t, external)
	head := run(t, external, nil, "git", "rev-parse", "HEAD")
	indexPath := filepath.Join(external, ".git", "index")
	before, err := os.ReadFile(indexPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_DIR", filepath.Join(external, ".git"))
	t.Setenv("GIT_WORK_TREE", external)
	t.Setenv("GIT_INDEX_FILE", indexPath)
	put(t, repo, "local-input", "fixture")
	git(t, repo, "init", "-q")
	commit(t, repo)
	local := clone(t, work, repo, "fresh")
	mustNormalize(t, local)
	time := mtime(t, local, "local-input")
	if time < epochNS || time >= epochNS+spanNS {
		t.Fatal("normalizer used the external index")
	}
	after, err := os.ReadFile(indexPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) || head != run(t, external, nil, "git", "rev-parse", "HEAD") {
		t.Fatal("fixture modified the parent repository")
	}
}

func TestGeneratedRankOnTiedTimes(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("invalid UTF-8 filenames are Unix paths")
	}
	dir := t.TempDir()
	put(t, dir, "tracked", "source")
	git(t, dir, "init", "-q")
	commit(t, dir)
	names := []string{"generated/aa", "generated/\xff", "generated/\ue000", "generated/\U00010000"}
	for _, name := range names {
		put(t, dir, name, "same")
		setOriginal(t, dir, name, 1_000_000_000_000_000_000)
	}
	mustNormalize(t, dir)
	for i, name := range names {
		got := mtime(t, dir, name)
		floor := epochNS + spanNS + int64(i)*stepNS
		if got < floor || got >= floor+stepNS {
			t.Fatalf("wrong output rank for %q", name)
		}
	}
}

func TestBuildInputOrder(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, "web/src/page.tsx", "export const x = 1\n")
	git(t, dir, "init", "-q")
	commit(t, dir)
	for i, name := range []string{"web/public/swagger/a.js", "web/dist/asset-manifest.json", "web/dist/index.html"} {
		put(t, dir, name, "output")
		setOriginal(t, dir, name, int64(i+1)*1_000_000_000_000_000_000)
	}
	mustNormalize(t, dir)
	src, copy, manifest, index := mtime(t, dir, "web/src/page.tsx"), mtime(t, dir, "web/public/swagger/a.js"), mtime(t, dir, "web/dist/asset-manifest.json"), mtime(t, dir, "web/dist/index.html")
	if !(src < copy && copy < manifest && manifest < index) {
		t.Fatal("generated assets older than inputs", src, copy, manifest, index)
	}
	put(t, dir, "web/src/page.tsx", "export const x = 2\n")
	if mtime(t, dir, "web/src/page.tsx") <= manifest {
		t.Fatal("a fresh source edit must invalidate the preview")
	}
}

func TestGoReusesOnlyUnchangedNormalizedInputs(t *testing.T) {
	// The scripts job exercises the cold compiler cache once. Regular
	// package and race shards need not repeat the isolated toolchain build.
	if os.Getenv("GATEWAY_MTIME_COLD_CACHE") != "1" {
		t.Skip("scripts/ci/unit.sh scripts runs the cold Go cache regression")
	}
	scratch := t.TempDir()
	origin := filepath.Join(scratch, "origin")
	work := filepath.Join(scratch, "work")
	put(t, origin, "go.mod", "module example.invalid/cache\n\ngo 1.22\n")
	put(t, origin, "reads_test.go", `package cache
import ("os"; "testing")
func TestReadsItsInput(t *testing.T) {
 data,err:=os.ReadFile("testdata/input.txt")
 if err!=nil || len(data)!=5 { t.Fatalf("input %q: %v",data,err) }
}
`)
	put(t, origin, "testdata/input.txt", "aaaa\n")
	git(t, origin, "init", "-q")
	commit(t, origin)
	// Isolate results even when running inside a restored CI toolchain cache.
	env := []string{"GOCACHE=" + filepath.Join(scratch, "cache"), "GOFLAGS=-mod=mod", "GOPROXY=off", "GOWORK=off", "GOTOOLCHAIN=local", "GODEBUG="}
	fresh := func(norm, expectCache bool) {
		t.Helper()
		if err := os.RemoveAll(work); err != nil {
			t.Fatal(err)
		}
		clone(t, scratch, origin, "work")
		if norm {
			mustNormalize(t, work)
		}
		output := run(t, work, env, "go", "test", ".")
		if strings.Contains(output, "(cached)") != expectCache {
			t.Fatalf("normalize %v, wanted cached %v: %s", norm, expectCache, output)
		}
	}
	fresh(true, false)
	fresh(true, true)
	fresh(false, false)
	put(t, origin, "testdata/input.txt", "zzzz\n")
	commit(t, origin)
	fresh(true, false)
	fresh(true, true)
}
