"""Project-only secret coverage. Never expose scanner output or source text."""

import argparse
import hashlib
import json
import os
from pathlib import Path, PurePosixPath
import re
import signal
import stat
import subprocess
import sys
import tempfile

# The replay runs this file with python3 -I, which leaves the script's own
# directory off sys.path: the import below then failed, and the exit status 1
# read as "secrets found" on every replay. Only this directory is added.
sys.path.insert(0, str(Path(__file__).resolve().parent))
from test_process import Cancellation, RunCancelled, require_parent_budget, run_owned

VERSION = "8.28.0"
MAX_FILE_BYTES = 64 * 1024 * 1024
MAX_TOTAL_BYTES = 512 * 1024 * 1024
MAX_FILES = 100000
GIT_TIMEOUT = 15


class ScanError(Exception):
    """Only constant, source-free messages belong in this exception."""


def environment(home):
    # In particular, do not inherit GITLEAKS_*, GIT_CONFIG_*, Git alternate
    # indexes/objects, credential helpers, tracing or replace-object settings.
    env = {"PATH": os.environ.get("PATH", os.defpath), "HOME": str(home),
           "LC_ALL": "C", "TMPDIR": str(home), "NO_COLOR": "1", "GIT_CONFIG_NOSYSTEM": "1",
           "GIT_CONFIG_GLOBAL": os.devnull, "GIT_CONFIG_SYSTEM": os.devnull,
           "GIT_TERMINAL_PROMPT": "0", "GIT_OPTIONAL_LOCKS": "0",
           "GIT_NO_REPLACE_OBJECTS": "1", "GOTOOLCHAIN": "local", "GOENV": "off",
           "GIT_CONFIG_COUNT": "5", "GIT_NO_LAZY_FETCH": "1",
           "GIT_CONFIG_KEY_0": "core.fsmonitor", "GIT_CONFIG_VALUE_0": "false",
           "GIT_CONFIG_KEY_1": "core.pager", "GIT_CONFIG_VALUE_1": "cat",
           "GIT_CONFIG_KEY_2": "core.hooksPath", "GIT_CONFIG_VALUE_2": os.devnull,
           "GIT_CONFIG_KEY_3": "core.attributesFile", "GIT_CONFIG_VALUE_3": os.devnull,
           "GIT_CONFIG_KEY_4": "core.commitGraph", "GIT_CONFIG_VALUE_4": "false"}
    # In an isolated runner (CI_SANDBOX) the only way out is an allowlist
    # proxy: without its variables the capture's tools (curl, Trivy, npm)
    # cannot reach the advisory hosts at all. Nothing else is inherited.
    if os.environ.get("CI_SANDBOX") == "1":
        for name in PROXY_VARIABLES:
            if os.environ.get(name):
                env[name] = os.environ[name]
    return env


PROXY_VARIABLES = ("HTTPS_PROXY", "HTTP_PROXY", "https_proxy", "http_proxy", "NO_PROXY", "no_proxy",
                   "npm_config_proxy", "npm_config_https_proxy")


def git(root, env, *args, data=None, output=None, cancellation=None):
    if cancellation is not None:
        cancellation.check()
    try:
        result = subprocess.run(["git", "-C", str(root), *args], env=env,
                                input=data, stdout=output or subprocess.PIPE,
                                stderr=subprocess.PIPE, timeout=GIT_TIMEOUT)
    except (OSError, subprocess.TimeoutExpired):
        raise ScanError("Git input acquisition failed") from None
    if cancellation is not None:
        cancellation.check()
    if result.returncode:
        raise ScanError("Git input acquisition failed")
    return result.stdout


def relative_path(raw):
    name = os.fsdecode(raw)
    path = PurePosixPath(name)
    if (not name or path.is_absolute() or str(path) != name
            or any(p in ("..", ".git") for p in path.parts)):
        raise ScanError("unsafe deliverable path")
    return Path(*path.parts)


def index_entries(raw):
    entries = []
    for line in raw.split(b"\0"):
        if not line:
            continue
        meta, name = line.split(b"\t", 1)
        mode, oid, stage = meta.split()
        if mode not in (b"100644", b"100755") or stage != b"0":
            raise ScanError("index contains a symlink, submodule or unresolved merge")
        if not re.fullmatch(b"[0-9a-f]{40}|[0-9a-f]{64}", oid):
            raise ScanError("invalid index object")
        entries.append((relative_path(name), oid))
    if len(entries) > MAX_FILES:
        raise ScanError("deliverable file-count limit exceeded")
    return entries


def put(target, path, content):
    dest = target / path
    dest.parent.mkdir(parents=True, exist_ok=True)
    with dest.open("xb") as stream:
        stream.write(content)


def snapshot_index(root, target, entries, private, env, cancellation):
    if not entries:
        return
    requests = b"".join(oid + b"\n" for _, oid in entries)
    metadata = git(root, env, "cat-file", "--batch-check", data=requests, cancellation=cancellation).splitlines()
    if len(metadata) != len(entries):
        raise ScanError("incomplete index metadata")
    total = 0
    for line, (_, oid) in zip(metadata, entries):
        fields = line.split()
        if len(fields) != 3 or fields[:2] != [oid, b"blob"]:
            raise ScanError("index object is not a blob")
        size = int(fields[2])
        total += size
        if size > MAX_FILE_BYTES or total > MAX_TOTAL_BYTES:
            raise ScanError("deliverable byte limit exceeded")
    # A private file avoids keeping the entire repository in memory. Git reads
    # raw objects; checkout/smudge filters and external diff drivers never run.
    with (private / "objects").open("w+b") as blobs:
        git(root, env, "cat-file", "--batch", data=requests, output=blobs, cancellation=cancellation)
        blobs.seek(0)
        for expected, (path, _) in zip(metadata, entries):
            if blobs.readline().rstrip(b"\n") != expected:
                raise ScanError("index object changed during capture")
            size = int(expected.split()[2])
            content = blobs.read(size)
            if len(content) != size or blobs.read(1) != b"\n":
                raise ScanError("truncated index object")
            put(target, path, content)
        if blobs.read(1):
            raise ScanError("unexpected index object data")


def read_regular(root, path):
    # Walk with directory fds and O_NOFOLLOW: a path swapped for a symlink may
    # neither read an owner's external credentials nor silently disappear.
    directory = os.open(root, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
    try:
        for part in path.parts[:-1]:
            child = os.open(part, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW,
                            dir_fd=directory)
            os.close(directory)
            directory = child
        try:
            fd = os.open(path.name, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK,
                         dir_fd=directory)
        except FileNotFoundError:
            return None
        with os.fdopen(fd, "rb") as stream:
            before = os.fstat(stream.fileno())
            if not stat.S_ISREG(before.st_mode):
                raise ScanError("deliverable is not a regular file")
            if before.st_size > MAX_FILE_BYTES:
                raise ScanError("deliverable byte limit exceeded")
            content = stream.read(MAX_FILE_BYTES + 1)
            after = os.fstat(stream.fileno())
            identity = lambda value: (value.st_dev, value.st_ino, value.st_mode, value.st_size,
                                      value.st_mtime_ns, value.st_ctime_ns)
            if len(content) > MAX_FILE_BYTES or identity(before) != identity(after):
                raise ScanError("deliverable changed during capture")
            return content
    except FileNotFoundError:
        return None
    finally:
        os.close(directory)


def snapshot_working(root, target, raw, cancellation):
    paths = sorted(set(raw.split(b"\0")) - {b""})
    if len(paths) > MAX_FILES:
        raise ScanError("deliverable file-count limit exceeded")
    manifest, total = {}, 0
    for name in paths:
        cancellation.check()
        path = relative_path(name)
        content = read_regular(root, path)
        if content is None:
            manifest[name] = None  # A tracked deletion remains in the index scan.
            continue
        total += len(content)
        if total > MAX_TOTAL_BYTES:
            raise ScanError("deliverable byte limit exceeded")
        manifest[name] = hashlib.sha256(content).digest()
        if target is not None:
            put(target, path, content)
    return manifest


def pinned_tool(tool, env, cancellation):
    result = run_owned([str(tool), "version"], env=env, timeout=15, capture=True, cancellation=cancellation)
    if result.returncode == 0 and result.stdout.strip() in (VERSION, "v" + VERSION):
        return
    # go install does not inject the release ldflag; inspect Go build metadata.
    result = run_owned(["go", "version", "-m", str(tool)], env=env, timeout=15, capture=True, cancellation=cancellation)
    expected = "\tmod\tgithub.com/zricethezav/gitleaks/v8\tv" + VERSION + "\t"
    if result.returncode or not any(line.startswith(expected) for line in result.stdout.splitlines()):
        raise ScanError("pinned Gitleaks version is unavailable")


def scanner(tool, args, private, env, cancellation):
    report = private / "report.json"
    report.unlink(missing_ok=True)
    command = [str(tool), *args, "--no-banner", "--no-color", "--redact=100",
               "--log-level=error", "--ignore-gitleaks-allow", "--config", str(private / "policy.toml"),
               "--gitleaks-ignore-path", str(private / "empty-ignore"),
               "--report-format=json", "--report-path", str(report)]
    result = run_owned(command, env=env, timeout=600, capture=True, cancellation=cancellation)
    if result.returncode != 0:
        raise ScanError("secret scan rejected content or failed; raw output suppressed")
    if result.stdout.strip() or result.stderr.strip():
        raise ScanError("unexpected secret-scanner output; raw output suppressed")
    try:
        findings = json.loads(report.read_bytes())
    except (OSError, ValueError):
        raise ScanError("secret scanner did not produce a valid verdict") from None
    if findings != []:
        raise ScanError("secret scanner did not produce an empty findings list")


def scan(root, tool, cancellation=None):
    require_parent_budget(os.environ, GIT_TIMEOUT + 2 * 5 + 2)
    cancellation = cancellation or Cancellation()
    root = Path(root).absolute()
    tool = Path(tool).absolute()
    with tempfile.TemporaryDirectory(prefix="m7gtw-secret-scan-") as temporary:
        private = Path(temporary)
        env = environment(private)
        pinned_tool(tool, env, cancellation)
        head = git(root, env, "rev-parse", "--verify", "HEAD", cancellation=cancellation).strip()
        if not re.fullmatch(b"[0-9a-f]{40}|[0-9a-f]{64}", head):
            raise ScanError("missing history identity")
        if git(root, env, "rev-parse", "--is-shallow-repository", cancellation=cancellation).strip() != b"false":
            raise ScanError("complete local history is required")
        grafts = git(root, env, "rev-parse", "--path-format=absolute", "--git-path", "info/grafts",
                     cancellation=cancellation).rstrip(b"\n")
        if Path(os.fsdecode(grafts)).exists():
            raise ScanError("legacy history grafts are unsupported")
        original_index = git(root, env, "ls-files", "--stage", "-z", "--", ".", cancellation=cancellation)
        original_work = git(root, env, "ls-files", "--cached", "--others", "--exclude-standard", "-z", "--", ".", cancellation=cancellation)
        entries = index_entries(original_index)
        if not entries:
            raise ScanError("empty project index")
        policy = read_regular(root, Path(".gitleaks.toml"))
        if policy is None:
            raise ScanError("missing secret-scanner policy")
        (private / "policy.toml").write_bytes(policy)
        (private / "empty-ignore").write_bytes(b"")
        staged, working = private / "index", private / "working"
        staged.mkdir()
        working.mkdir()
        cancellation.check()
        snapshot_index(root, staged, entries, private, env, cancellation)
        manifest = snapshot_working(root, working, original_work, cancellation)
        # Git supports empty alternate shallow input and a separate graft path.
        # Do not let metadata changed after preflight rewrite pinned ancestry.
        history_env = env | {"GIT_SHALLOW_FILE": "", "GIT_GRAFT_FILE": str(private / "no-grafts")}
        # Pin the reachable HEAD and retain project-relative paths in Git.
        scanner(tool, ["git", str(root), "--log-opts=--full-history -m --root --text --no-show-signature "
                       "--pretty=medium --no-decorate --no-color --no-renames "
                       "--src-prefix=a/ --dst-prefix=b/ --no-relative --no-ext-diff --no-textconv "
                       + head.decode("ascii") + " -- ."], private, history_env, cancellation)
        scanner(tool, ["dir", str(staged)], private, env, cancellation)
        scanner(tool, ["dir", str(working)], private, env, cancellation)
        cancellation.check()
        if (Path(os.fsdecode(grafts)).exists()
                or git(root, env, "rev-parse", "--is-shallow-repository", cancellation=cancellation).strip() != b"false"
                or git(root, env, "rev-parse", "--verify", "HEAD", cancellation=cancellation).strip() != head
                or git(root, env, "ls-files", "--stage", "-z", "--", ".", cancellation=cancellation) != original_index
                or git(root, env, "ls-files", "--cached", "--others", "--exclude-standard", "-z", "--", ".", cancellation=cancellation) != original_work
                or snapshot_working(root, None, original_work, cancellation) != manifest
                or read_regular(root, Path(".gitleaks.toml")) != policy):
            raise ScanError("project inputs changed during secret scanning")
    cancellation.check()
    return {"history": "clean", "index_files": len(entries),
            "working_files": sum(value is not None for value in manifest.values())}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--root", type=Path, default=Path(__file__).resolve().parent.parent)
    parser.add_argument("--tool", type=Path, default=Path(os.environ.get(
        "SECURITY_TOOLS", str(Path.home() / ".cache/m7gtw-tooling/bin"))) / "gitleaks")
    args = parser.parse_args()
    cancellation = Cancellation()
    for signum in (signal.SIGTERM, signal.SIGINT):
        signal.signal(signum, cancellation.request)
    try:
        result = scan(args.root, args.tool, cancellation)
    except RunCancelled as error:
        print("secret scan cancelled; no clean verdict", file=sys.stderr)
        return 128 + error.signum
    except Exception:
        # Exception messages/paths, scanner stdout and stderr can carry secrets.
        print("secret scan failed; raw findings and input details suppressed", file=sys.stderr)
        return 1
    print("secret scan passed: history, staged index and deliverable working tree; "
          f"{result['index_files']} index / {result['working_files']} working files")
    return 0


def _self_test():
    import hashlib
    import json
    import os
    from pathlib import Path
    import subprocess
    import sys
    import tempfile
    import unittest
    from unittest import mock

    security = sys.modules[__name__]

    TOOL = Path(os.environ.get("SECURITY_TOOLS", str(Path.home() / ".cache/m7gtw-tooling/bin"))) / "gitleaks"

    POLICY = Path(__file__).resolve().parent.parent / ".gitleaks.toml"

    def synthetic_secret():
        # Generated only inside disposable fixtures; this has never been issued.
        return "ghp_" + hashlib.sha256(b"secret scanner synthetic counterexample").hexdigest()[:36]

    class InputContracts(unittest.TestCase):

        def test_scanner_requires_clean_exit_empty_report_and_no_diagnostics(self):
            with tempfile.TemporaryDirectory() as temp:
                private = Path(temp)
                for code, stdout, stderr, report in ((1, "", "", []), (0, "unexpected", "", []),
                                                    (0, "", "unexpected", []), (0, "", "", {}),
                                                    (0, "", "", [dict(RuleID="synthetic")]),
                                                    (0, "", "", None)):
                    def fake(*_args, **_kwargs):
                        if report is not None:
                            (private / "report.json").write_text(json.dumps(report))
                        return subprocess.CompletedProcess([], code, stdout, stderr)
                    with self.subTest(code=code, shape=type(report).__name__), mock.patch.object(
                            security, "run_owned", side_effect=fake), self.assertRaises(security.ScanError):
                        security.scanner(Path("tool"), ["dir", "tree"], private, {}, security.Cancellation())

    class RealScanner(unittest.TestCase):

        @classmethod
        def setUpClass(cls):
            if not TOOL.is_file():
                if os.environ.get("SECURITY_SECRET_TEST_REQUIRE_TOOL") == "1":
                    raise AssertionError("pinned Gitleaks required; install-security-tools.sh")
                raise unittest.SkipTest("real secret scanner unavailable; full/release require pinned Gitleaks")

        def setUp(self):
            self.temp = tempfile.TemporaryDirectory(prefix="m7gtw-secret-test-")
            self.addCleanup(self.temp.cleanup)
            self.base = Path(self.temp.name)
            self.repo = self.base / "repo space"
            self.root = self.repo / "project space"
            self.root.mkdir(parents=True)
            self.env = security.environment(self.base)
            self.git("init", "--quiet", "--initial-branch=main")
            self.git("config", "user.name", "Synthetic validation")
            self.git("config", "user.email", "test@example.invalid")
            (self.root / ".gitleaks.toml").write_bytes(POLICY.read_bytes())
            (self.root / "tracked").write_text("clean\n")
            self.commit()

        def git(self, *args, data=None):
            result = subprocess.run(["git", "-C", str(self.repo), *args], env=self.env,
                                    input=data, capture_output=True, timeout=15)
            self.assertEqual(result.returncode, 0, "fixture Git command failed; output suppressed")
            return result.stdout

        def commit(self):
            self.git("add", "--all")
            self.git("commit", "--quiet", "-m", "synthetic fixture")

        def scan(self):
            return security.scan(self.root, TOOL)

        def plant(self, name="tracked"):
            (self.root / name).write_text("token = " + synthetic_secret() + "\n")

        def test_clean_then_committed_and_deleted_secret_is_detected_in_history(self):
            result = self.scan()
            self.assertEqual(result["index_files"], 2)
            self.plant()
            self.commit()
            (self.root / "tracked").unlink()
            self.commit()
            with self.assertRaises(security.ScanError):
                self.scan()

    suite = unittest.TestSuite([
        RealScanner('test_clean_then_committed_and_deleted_secret_is_detected_in_history'),
        InputContracts('test_scanner_requires_clean_exit_empty_report_and_no_diagnostics'),
    ])
    return 0 if unittest.TextTestRunner(verbosity=2).run(suite).wasSuccessful() else 1


if __name__ == "__main__":
    import sys

    if sys.argv[1:] == ["--self-test"]:
        raise SystemExit(_self_test())

    sys.exit(main())
