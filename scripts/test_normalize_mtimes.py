#!/usr/bin/env python3
"""The public CI's file times for Go's test cache (scripts/normalize-mtimes.py).

On scratch Git repositories: a file's time follows its content (the same in
two clones, another after a change of the same size), directories get one
fixed time, untracked build outputs are covered, node_modules is not walked,
a symbolic link's own time is set. Then the claim itself, with the real go
command: a test that reads a file of its package is served from the cache
after a fresh clone only when the times are normalized, and runs again when
that file's content changes at the same size.
"""
import importlib.util
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import unittest

ROOT = Path(__file__).resolve().parent.parent
spec = importlib.util.spec_from_file_location("normalize_mtimes", ROOT / "scripts/normalize-mtimes.py")
mtimes = importlib.util.module_from_spec(spec)
spec.loader.exec_module(mtimes)

GIT = ["git", "-c", "user.name=test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false"]


def git(cwd, *args):
    subprocess.run([*GIT, *args], cwd=cwd, check=True, capture_output=True)


class Times(unittest.TestCase):
    def setUp(self):
        self.scratch = Path(tempfile.mkdtemp(prefix="normalize-mtimes-"))
        self.addCleanup(shutil.rmtree, self.scratch, ignore_errors=True)
        self.origin = self.scratch / "origin"
        (self.origin / "pkg/testdata").mkdir(parents=True)
        (self.origin / "pkg/testdata/input.txt").write_text("aaaa\n")
        (self.origin / "pkg/other.txt").write_text("bbbb\n")
        (self.origin / "README").write_text("cccc\n")
        (self.origin / "link").symlink_to("README")
        (self.origin / ".gitignore").write_text("dist/\nnode_modules/\n")
        git(self.origin, "init", "-q", "-b", "main")
        git(self.origin, "add", "-A")
        git(self.origin, "commit", "-q", "-m", "one")

    def clone(self, name="work"):
        target = self.scratch / name
        shutil.rmtree(target, ignore_errors=True)
        git(self.scratch, "clone", "-q", str(self.origin), str(target))
        return target

    def times(self, work, *paths):
        return [os.lstat(work / p).st_mtime_ns for p in paths]

    def test_a_files_time_follows_its_content_in_every_clone(self):
        first = self.clone("a")
        second = self.clone("b")
        for work in (first, second):
            mtimes.normalize(work)
        paths = ("pkg/testdata/input.txt", "pkg/other.txt", "README", "link", "pkg", "pkg/testdata", ".")
        self.assertEqual(self.times(first, *paths), self.times(second, *paths))
        # Different contents, different times; every time years in the past.
        files = self.times(first, "pkg/testdata/input.txt", "pkg/other.txt", "README")
        self.assertEqual(len(set(files)), 3)
        self.assertTrue(all(mtimes.EPOCH_NS <= t < mtimes.EPOCH_NS + mtimes.SPAN_NS for t in files))
        self.assertEqual(set(self.times(first, "pkg", "pkg/testdata", ".")), {mtimes.EPOCH_NS})
        # The link's own time (from its target's name), not its target's.
        if mtimes.Normalizer(first).links:
            self.assertEqual(os.lstat(first / "link").st_mtime_ns, mtimes.content_time(b"README"))
        self.assertEqual(os.stat(first / "link").st_mtime_ns, mtimes.content_time(b"cccc\n"))

    def test_a_change_of_the_same_size_gets_another_time(self):
        work = self.clone()
        mtimes.normalize(work)
        before = self.times(work, "pkg/testdata/input.txt")[0]
        (work / "pkg/testdata/input.txt").write_text("zzzz\n")
        mtimes.normalize(work)
        after = self.times(work, "pkg/testdata/input.txt")[0]
        self.assertNotEqual(before, after)
        self.assertEqual(after, mtimes.content_time(b"zzzz\n"))

    def test_build_outputs_are_covered_and_node_modules_is_not_walked(self):
        work = self.clone()
        (work / "dist/assets").mkdir(parents=True)
        (work / "dist/assets/app.js").write_text("console.log(1)\n")
        (work / "untracked.txt").write_text("dddd\n")
        (work / "node_modules/dep").mkdir(parents=True)
        (work / "node_modules/dep/index.js").write_text("x\n")
        inside = os.stat(work / "node_modules/dep/index.js").st_mtime_ns
        os.utime(work / "untracked.txt", ns=(10**18, 10**18))
        os.utime(work / "dist/assets/app.js", ns=(2 * 10**18, 2 * 10**18))
        files, directories = mtimes.normalize(work)
        # Generated files after every tracked one, in their real order.
        self.assertEqual(os.stat(work / "untracked.txt").st_mtime_ns, mtimes.generated_time(0, b"dddd\n"))
        self.assertEqual(os.stat(work / "dist/assets/app.js").st_mtime_ns, mtimes.generated_time(1, b"console.log(1)\n"))
        self.assertGreater(mtimes.generated_time(0, b""), mtimes.EPOCH_NS + mtimes.SPAN_NS - 1)
        for directory in ("dist", "dist/assets", "node_modules"):
            self.assertEqual(os.stat(work / directory).st_mtime_ns, mtimes.EPOCH_NS, directory)
        self.assertEqual(os.stat(work / "node_modules/dep/index.js").st_mtime_ns, inside)
        self.assertNotEqual(os.stat(work / "node_modules/dep").st_mtime_ns, mtimes.EPOCH_NS)
        self.assertEqual(files, 7)
        self.assertGreaterEqual(directories, 6)

    def test_a_build_stays_newer_than_what_it_was_built_from(self):
        """scripts/console_preview.py refuses a web/dist older than any build
        input, web/public's copied files included (the build copies them
        before Vite writes dist). Content times alone broke that order."""
        sys.path.insert(0, str(ROOT / "scripts"))
        import console_preview
        work = self.clone()
        web = work / "web"
        (web / "src").mkdir(parents=True)
        # A source whose time from its content alone would be later than the
        # manifest's: the case content times got wrong.
        source = next(text for text in (f"export const v{i} = 1\n" for i in range(1000))
                      if mtimes.content_hash(text.encode()) % mtimes.SPAN_NS > mtimes.content_hash(b"{}\n") % mtimes.SPAN_NS)
        (web / "src/zzz-page.tsx").write_text(source)
        git(work, "add", "-A")
        git(work, "commit", "-q", "-m", "web")
        for path, data, when in (("web/public/swagger/zzzz.js", "x\n", 10**18), ("web/dist/asset-manifest.json", "{}\n", 2 * 10**18),
                                 ("web/dist/index.html", "<html>\n", 3 * 10**18)):
            (work / path).parent.mkdir(parents=True, exist_ok=True)
            (work / path).write_text(data)
            os.utime(work / path, ns=(when, when))
        self.assertIsNone(console_preview.stale_build_input(web))
        mtimes.normalize(work)
        self.assertIsNone(console_preview.stale_build_input(web))
        # And the check still sees a real edit after the build.
        (web / "src/zzz-page.tsx").write_text("export const x = 1\n")
        self.assertIsNotNone(console_preview.stale_build_input(web))


class GoTestCache(unittest.TestCase):
    """The claim, with the real go command and an empty build cache of its
    own: after a fresh clone, a test that read a file of its package is
    reused only with normalized times. The gate always has go: a missing one
    fails here."""

    def setUp(self):
        self.scratch = Path(tempfile.mkdtemp(prefix="normalize-mtimes-go-"))
        self.addCleanup(shutil.rmtree, self.scratch, ignore_errors=True)
        origin = self.scratch / "origin"
        (origin / "testdata").mkdir(parents=True)
        (origin / "go.mod").write_text("module example.invalid/cache\n\ngo 1.22\n")
        (origin / "reads_test.go").write_text(
            'package cache\n\nimport (\n\t"os"\n\t"testing"\n)\n\n'
            'func TestReadsItsInput(t *testing.T) {\n'
            '\tb, err := os.ReadFile("testdata/input.txt")\n'
            '\tif err != nil || len(b) != 5 {\n\t\tt.Fatalf("input: %q %v", b, err)\n\t}\n}\n')
        (origin / "testdata/input.txt").write_text("aaaa\n")
        git(origin, "init", "-q", "-b", "main")
        git(origin, "add", "-A")
        git(origin, "commit", "-q", "-m", "one")
        self.origin = origin
        self.env = {**os.environ, "GOCACHE": str(self.scratch / "gocache"), "GOFLAGS": "-mod=mod",
                    "GOPROXY": "off", "GOTOOLCHAIN": "local", "GOWORK": "off"}
        self.env.pop("GODEBUG", None)

    def fresh(self, normalize):
        """A new clone at the same path (as a CI runner checks out), then
        go test; True when its result came from the cache."""
        work = self.scratch / "work"
        shutil.rmtree(work, ignore_errors=True)
        git(self.scratch, "clone", "-q", str(self.origin), str(work))
        if normalize:
            mtimes.normalize(work)
        result = subprocess.run(["go", "test", "."], cwd=work, env=self.env, capture_output=True, text=True, timeout=300)
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        return "(cached)" in result.stdout

    def test_a_fresh_clone_reuses_the_result_only_with_normalized_times(self):
        self.assertFalse(self.fresh(normalize=True), "an empty cache cannot hold the result")
        self.assertTrue(self.fresh(normalize=True))
        self.assertFalse(self.fresh(normalize=False), "without normalization the checkout's times differ")
        # The same size, other content: the cached result must not be used.
        (self.origin / "testdata/input.txt").write_text("zzzz\n")
        git(self.origin, "commit", "-q", "-am", "two")
        self.assertFalse(self.fresh(normalize=True))
        self.assertTrue(self.fresh(normalize=True))


if __name__ == "__main__":
    unittest.main()
