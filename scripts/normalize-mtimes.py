#!/usr/bin/env python3
"""Give every file of the checkout a modification time derived from its content.

Go's test-result cache keys a package's result on the files and directories
its tests opened, by their size and modification time, not their content
(cmd/go: hashOpen, hashStat). A fresh checkout gives every file the time of
the checkout and a build gives its outputs the time of the build, so on CI no
test result restored from an earlier run ever matched, and every package ran
again, changed or not.

This sets each file's time from a hash of its bytes: the same content gets
the same time in every checkout, and changed content gets another time (two
different contents agree with a probability of one in 10^17, and only if
their sizes agree too). Every directory gets one fixed time: a directory's
listing, which Go also hashes, changes only when its entries do. Every time
is years in the past, so Go's rule against caching on a file newer than two
seconds never applies. Symbolic links get the time themselves, never their
target.

The files are the tracked ones and the untracked and ignored ones (the
console's build, for one: a test that walks web/ lists web/dist), except
inside node_modules and .git, of which only the directory itself gets the
fixed time. A file the working tree changed gets the time of its current
bytes, so a dirty checkout is safe too.

Untracked files are what the run generated, and a check may compare their
times with their inputs' (scripts/console_preview.py refuses a web/dist
older than any file it was built from, web/public's copied files included):
the order of times must survive. So every untracked file is later than
every tracked one (a window of its own after theirs), and untracked files
keep their order among themselves (their rank by their real time, then a
hash of their bytes inside the rank's step). The same build writes the same
files in the same order, so their times repeat run after run; changed bytes
still change the time.

The public CI's gate jobs run it after the console build
(GATEWAY_GATE_CONTENT_MTIMES=1, scripts/quality-gate-checks.sh), so a test
whose package and inputs did not change since the run that seeded the cache
is not run again. A workstation never needs it: its files keep their times
between runs.

Usage: normalize-mtimes.py [--root DIR]
Standard library only.
"""
import argparse
import hashlib
import os
from pathlib import Path
import stat
import subprocess
import sys

# 2000-01-01T00:00:00Z, and a span of about three years after it for the
# tracked files; untracked files follow, one step (about 17 minutes) per
# rank.
EPOCH_NS = 946_684_800 * 10**9
SPAN_NS = 10**8 * 10**9
STEP_NS = 10**12
# Directories whose contents are not walked: only their own time is set.
OPAQUE = {"node_modules", ".git"}


def content_hash(data):
    return int.from_bytes(hashlib.sha256(data).digest()[:8], "big")


def content_time(data):
    """The modification time, in nanoseconds, of a tracked file with these
    bytes."""
    return EPOCH_NS + content_hash(data) % SPAN_NS


def generated_time(rank, data):
    """The modification time of the untracked file of this rank (0 the
    oldest) with these bytes: after every tracked file, in rank order."""
    return EPOCH_NS + SPAN_NS + rank * STEP_NS + content_hash(data) % STEP_NS


def listed(root):
    """Tracked files, then untracked and ignored paths (a wholly untracked
    directory as one entry ending in /), relative to root."""
    def run(*args):
        out = subprocess.run(["git", "-C", str(root), "ls-files", "-z", *args], capture_output=True, check=True).stdout
        return [p for p in out.decode("utf-8", "surrogateescape").split("\0") if p]
    return run("--cached"), run("--others", "--directory")


class Normalizer:
    def __init__(self, root):
        self.root = Path(root)
        self.files = 0
        self.directories = {self.root}
        self.links = os.utime in os.supports_follow_symlinks
        # (real time, path, bytes) of every untracked file, ranked at the end.
        self.generated = []

    def file(self, full, tracked=True):
        try:
            info = full.lstat()
        except FileNotFoundError:
            return
        if stat.S_ISLNK(info.st_mode):
            if not self.links:
                return
            data = os.readlink(full).encode("utf-8", "surrogateescape")
        elif stat.S_ISREG(info.st_mode):
            data = full.read_bytes()
        elif stat.S_ISDIR(info.st_mode):
            self.tree(full)
            return
        else:
            return
        if tracked:
            self.touch(full, content_time(data))
        else:
            self.generated.append((info.st_mtime_ns, str(full), data))
        self.files += 1
        self.parents(full)

    def touch(self, full, when):
        os.utime(full, ns=(when, when), follow_symlinks=not self.links)

    def parents(self, full):
        parent = full.parent
        while parent != self.root and parent not in self.directories:
            self.directories.add(parent)
            parent = parent.parent

    def tree(self, top):
        """An untracked directory: its files by content, its directories
        fixed, node_modules and .git opaque."""
        self.directories.add(top)
        self.parents(top)
        if top.name in OPAQUE:
            return
        for current, dirs, names in os.walk(top):
            here = Path(current)
            for name in dirs:
                self.directories.add(here / name)
            dirs[:] = [d for d in dirs if d not in OPAQUE and not (here / d).is_symlink()]
            for name in names:
                self.file(here / name, tracked=False)

    def finish(self):
        for rank, (_real, path, data) in enumerate(sorted(self.generated, key=lambda item: item[:2])):
            self.touch(Path(path), generated_time(rank, data))
        for directory in self.directories:
            os.utime(directory, ns=(EPOCH_NS, EPOCH_NS), follow_symlinks=False)
        return self.files, len(self.directories)


def normalize(root):
    """(files, directories) given a time."""
    normalizer = Normalizer(root)
    tracked, others = listed(normalizer.root)
    for path in tracked:
        normalizer.file(normalizer.root / path)
    for path in others:
        full = normalizer.root / path.rstrip("/")
        if path.endswith("/"):
            normalizer.tree(full)
        else:
            normalizer.file(full, tracked=False)
    return normalizer.finish()


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0], allow_abbrev=False)
    parser.add_argument("--root", type=Path, default=Path.cwd())
    args = parser.parse_args(argv)
    try:
        files, directories = normalize(args.root.resolve())
    except (OSError, subprocess.CalledProcessError) as error:
        print(f"normalize-mtimes: {error}", file=sys.stderr)
        return 1
    print(f"normalize-mtimes: {files} files and {directories} directories set from their content")
    return 0


def _self_test():
    import os
    from pathlib import Path
    import shutil
    import subprocess
    import sys
    import tempfile
    import unittest

    mtimes = sys.modules[__name__]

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

        def test_a_change_of_the_same_size_gets_another_time(self):
            work = self.clone()
            mtimes.normalize(work)
            before = self.times(work, "pkg/testdata/input.txt")[0]
            (work / "pkg/testdata/input.txt").write_text("zzzz\n")
            mtimes.normalize(work)
            after = self.times(work, "pkg/testdata/input.txt")[0]
            self.assertNotEqual(before, after)
            self.assertEqual(after, mtimes.content_time(b"zzzz\n"))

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

    suite = unittest.TestSuite([
        Times('test_a_change_of_the_same_size_gets_another_time'),
        GoTestCache('test_a_fresh_clone_reuses_the_result_only_with_normalized_times'),
    ])
    return 0 if unittest.TextTestRunner(verbosity=2).run(suite).wasSuccessful() else 1


if __name__ == "__main__":
    import sys

    if sys.argv[1:] == ["--self-test"]:
        raise SystemExit(_self_test())

    sys.exit(main())
