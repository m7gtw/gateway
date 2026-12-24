"""Explicit public security intelligence refresh; never a clean ship verdict."""

from datetime import datetime, timezone
import os
from pathlib import Path
import platform
import re
import shutil
import stat
import struct
import tempfile

from security_bundle import BundleError, CommitUncertain, assert_output_identity, canonical_json, digest_file, open_beneath, open_directory, publication_id, publish, strict_json
from security_go_database import unpack, timestamp
from security_npm_report import validate as validate_npm
import security_oci
from security_secrets import ScanError, environment, git
from test_process import Cancellation, require_parent_budget, run_owned

GO_DATABASE = "https://vuln.go.dev/vulndb.zip"
TRIVY_DATABASE = "mirror.gcr.io/aquasec/trivy-db:2"
TRIVY_CHECKS = "mirror.gcr.io/aquasec/trivy-checks:2"
NPM_REGISTRY = "https://registry.npmjs.org/"
INPUTS = ("go.mod", "go.sum", "web/package.json", "web/package-lock.json",
          ".gitleaks.toml", ".trivyignore.yaml", "scripts/check-licenses.py",
          "scripts/security-scan.sh", "scripts/install-security-tools.sh",
          "scripts/security_bundle.py", "scripts/security_capture.py", "scripts/security_go_database.py",
          "scripts/test_process.py", "scripts/security_oci.py", "scripts/security_npm_report.py",
          "scripts/refresh-security-inputs.py", "scripts/security_secrets.py",
          "scripts/quality-gate.sh", "scripts/quality-gate-checks.sh",
          "scripts/security-inputs.lock.json", "scripts/check-security-inputs.py",
          "scripts/security_replay.py", "scripts/replay-security-inputs.py",
          "scripts/dead-code.sh", "scripts/dead-code-allow.txt", "scripts/test-support-packages.txt",
          ".compose-exceptions.yaml", "scripts/check-compose.py", "internal/composecheck/check.go", "internal/composecheck/exceptions.go", "deploy/helm/security-scan/bundled.yaml", "deploy/helm/security-scan/external.yaml",
          # The rest of the Compose verdict: the offline document's
          # builder, the command's exit and report, and its regexp wrapper.
          "scripts/offline_bundle.py", "cmd/composecheck/main.go", "internal/lazyregexp/lazyregexp.go",
          # The workflow lint, its accepted findings and the exceptions
          # parser it shares with the Semgrep scan.
          "scripts/check-workflows.py", ".zizmor-exceptions.yaml", "scripts/semgrep-scan.py",
          # The reader of the release archives the binaries check scans.
          "scripts/release_assets.py",
          # The malicious-packages check (its data pin is in the lock above).
          "scripts/check-malicious-packages.py",
          # The npm audit verdict and its accepted advisories.
          "scripts/npm_audit.py", ".npm-audit-exceptions.yaml")
# The npm trees whose dependencies are audited: the console's, which ships.
NPM_TREES = ("web",)
# The documentation site is built and deployed from this repository, so its
# dependency tree is audited here and nowhere else.
NPM_TREES += ("docs-site",)
INPUTS += ("docs-site/package.json", "docs-site/package-lock.json")
GO_TOOLS = {"govulncheck": ("GOVULNCHECK", "golang.org/x/vuln"),
            "gosec": ("GOSEC", "github.com/securego/gosec/v2"),
            "golangci": ("GOLANGCI", "github.com/golangci/golangci-lint/v2"),
            "deadcode": ("DEADCODE", "golang.org/x/tools"),
            "staticcheck": ("STATICCHECK", "honnef.co/go/tools"),
            "gitleaks": ("GITLEAKS", "github.com/zricethezav/gitleaks/v8"),
            "osvscanner": ("OSVSCANNER", "github.com/google/osv-scanner/v2"),
            "capslock": ("CAPSLOCK", "github.com/google/capslock")}


def utc():
    return datetime.now(timezone.utc).isoformat(timespec="seconds")


def command(args, env, cancellation, *, timeout=180, allowed=(0,)):
    result = run_owned([str(a) for a in args], env=env, timeout=timeout,
                       capture=True, cancellation=cancellation, cwd=env["HOME"])
    if result.returncode not in allowed or result.stderr.strip():
        raise BundleError("security input command failed; raw diagnostics suppressed")
    return result


def inputs(root, cancellation=None):
    return {name: digest_file(root / name, root=root, cancellation=cancellation) for name in INPUTS}


# Files a source scanner reads: Go, configuration, manifests and locks.
SCANNED = re.compile(rb"(\.go|\.ya?ml|\.tf|(^|/)Dockerfile[^/]*|(^|/)go\.(mod|sum)|(^|/)package(-lock)?\.json)$")
# Ignored outputs that Trivy and Syft skip (security_replay.SKIP_DIRS);
# test-results holds the bundles themselves. The gate builds the site and
# captures bundles before the security step, so counting them made every
# release verdict "unclean". Only the files Trivy and Syft alone read
# are exempt there: the Go analyses walk ./..., which ignores .gitignore, so
# a Go file or module file under these directories still counts.
UNSCANNED_OUTPUTS = (b"docs-site/dist/", b"docs-site/dist-hosted/", b"site/landing/dist/", b"site/dist/", b"site/build/", b"test-results/")
GO_INPUT = re.compile(rb"(\.go|(^|/)go\.(mod|sum|work))$")
MAX_COPY_BYTES = 64 * 1024 * 1024
# Generated byte copies of tracked files: scanned, but only accepted while
# they equal their source.
GENERATED_COPIES = {b"docs-site/public/openapi.yaml": b"api/openapi.yaml"}


def unscanned_or_copy(root, path):
    if path.startswith(UNSCANNED_OUTPUTS):
        return not GO_INPUT.search(path)
    source = GENERATED_COPIES.get(path)
    if source is None:
        return False
    copy, original = Path(root) / os.fsdecode(path), Path(root) / os.fsdecode(source)
    try:
        for p in (copy, original):
            info = os.lstat(p)
            if not stat.S_ISREG(info.st_mode) or info.st_size > MAX_COPY_BYTES:
                return False
        return copy.read_bytes() == original.read_bytes()
    except OSError:
        return False


def source_identity(root, env, cancellation=None):
    """The exact project source a verdict covers: the commit, the SHA-256 of
    the project's index entries, and whether any tracked or deliverable
    untracked file differs from them. INPUTS alone does not cover Go,
    console, site or deployment sources."""
    import hashlib
    try:
        head = git(root, env, "rev-parse", "--verify", "HEAD", cancellation=cancellation).strip().decode("ascii")
        index = git(root, env, "ls-files", "--stage", "-z", "--", ".", cancellation=cancellation)
        dirty = git(root, env, "status", "--porcelain=v1", "-z", "--untracked-files=all", "--", ".",
                    cancellation=cancellation)
        # Git status hides an edited skip-worktree/assume-unchanged entry and
        # an ignored file, yet the scanners read both from the tree.
        flagged = [e for e in git(root, env, "ls-files", "-v", "-z", "--", ".", cancellation=cancellation).split(b"\0")
                   if e and (e[:1] == b"S" or e[:1].islower())]
        ignored = [p for p in git(root, env, "ls-files", "-z", "--others", "--ignored", "--exclude-standard", "--", ".",
                                  cancellation=cancellation).split(b"\0")
                   if p and SCANNED.search(p) and b"node_modules/" not in p and not unscanned_or_copy(root, p)]
    except (ScanError, UnicodeDecodeError):
        raise BundleError("project source identity unavailable") from None
    if not re.fullmatch(r"[0-9a-f]{40}|[0-9a-f]{64}", head) or not index:
        raise BundleError("project source identity unavailable")
    return {"head": head, "index_sha256": hashlib.sha256(index).hexdigest(),
            "clean": dirty == b"" and not flagged and not ignored}


def read_input(root, name, cancellation):
    cancellation.check()
    with os.fdopen(open_beneath(root, name), "rb") as stream:
        before = os.fstat(stream.fileno())
        if not stat.S_ISREG(before.st_mode) or before.st_size > 64 * 1024**2:
            raise BundleError("invalid capture source input")
        content = stream.read(64 * 1024**2 + 1)
        after = os.fstat(stream.fileno())
        identity = lambda s: (s.st_dev, s.st_ino, s.st_size, s.st_mtime_ns, s.st_ctime_ns)
        if len(content) > 64 * 1024**2 or identity(before) != identity(after):
            raise BundleError("capture source changed while reading")
    cancellation.check()
    return content


def copy_inputs(root, work, cancellation):
    target = work / "inputs"
    target.mkdir()
    original = inputs(root, cancellation)
    for name in INPUTS:
        content = read_input(root, name, cancellation)
        dest = target / name
        dest.parent.mkdir(parents=True, exist_ok=True)
        with dest.open("xb") as output:
            output.write(content)
        if digest_file(dest, cancellation=cancellation) != original[name]:
            raise BundleError("capture source changed during snapshot")
    return original


def tool_inventory(root, tools, env, cancellation):
    installer = read_input(root, "scripts/install-security-tools.sh", cancellation).decode("utf-8")
    pins = dict(re.findall(r"^([A-Z]+)=(v?[0-9]+\.[0-9]+\.[0-9]+)$", installer, re.M))
    result = {}
    for name, (key, module) in GO_TOOLS.items():
        cancellation.check()
        binary = tools / name
        before = digest_file(binary, cancellation=cancellation)
        metadata = command(["go", "version", "-m", binary], env, cancellation).stdout
        if key not in pins or not any(line.startswith("\tmod\t" + module + "\t" + pins[key] + "\t")
                                      for line in metadata.splitlines()):
            raise BundleError("security tool does not match its pinned module version")
        if digest_file(binary, cancellation=cancellation) != before:
            raise BundleError("security tool changed during capture")
        result[name] = before | {"version": pins[key], "module": module}
    for name, key, args, field in (("trivy", "TRIVY", ["version", "--format", "json"], "Version"),
                                   ("syft", "SYFT", ["version", "-o", "json"], "version")):
        binary = tools / name
        before = digest_file(binary, cancellation=cancellation)
        metadata = strict_json(command([binary, *args], env, cancellation).stdout)
        if key not in pins or metadata.get(field) != pins[key] or digest_file(binary, cancellation=cancellation) != before:
            raise BundleError("security tool does not match its pinned release version")
        result[name] = before | {"version": pins[key]}
    binary = tools / "zizmor"
    before = digest_file(binary, cancellation=cancellation)
    reported = command([binary, "--version"], env, cancellation).stdout.strip()
    if "ZIZMOR" not in pins or reported != "zizmor " + pins["ZIZMOR"] or digest_file(binary, cancellation=cancellation) != before:
        raise BundleError("security tool does not match its pinned release version")
    result["zizmor"] = before | {"version": pins["ZIZMOR"]}
    for name, args in (("go", ["version"]), ("npm", ["--version"]), ("node", ["--version"]),
                       ("helm", ["version", "--short"]), ("git", ["--version"]), ("curl", ["--version"])):
        resolved = shutil.which(name, path=env["PATH"])
        if resolved is None:
            raise BundleError("required capture tool unavailable")
        binary = Path(resolved).resolve()
        version = command([binary, *args], env, cancellation).stdout.strip().splitlines()[0]
        if len(version) > 256 or not version.isprintable():
            raise BundleError("invalid capture tool identity")
        result[name] = digest_file(binary, cancellation=cancellation) | {"version": version}
    return result


def download(url, destination, limit, headers, env, cancellation):
    args = ["curl", "-q", "--fail", "--silent", "--show-error", "--location", "--max-redirs", "3",
            "--proto", "=https", "--proto-redir", "=https", "--connect-timeout", "10",
            "--max-time", "120", "--max-filesize", str(limit),
            "--header", "Cache-Control: no-cache"]
    for header in headers:
        args += ["--header", header]
    command([*args, "--output", destination, url], env, cancellation)
    if destination.stat().st_size > limit:
        raise BundleError("public security input byte limit exceeded")


def fetch_go(payload, work, env, cancellation):
    archive = work / "go.zip"
    download(GO_DATABASE, archive, 128 * 1024**2, [], env, cancellation)
    result = unpack(archive, payload / "go-db", cancellation)
    return result | {"url": GO_DATABASE, "archive": digest_file(archive, cancellation=cancellation)}


def validate_trivy(cache, tools, env, cancellation, probe):
    db = cache / "db/trivy.db"
    metadata = strict_json((cache / "db/metadata.json").read_bytes())
    checks = strict_json((cache / "policy/metadata.json").read_bytes())
    if metadata.get("Version") != 2 or type(metadata.get("Version")) is not int:
        raise BundleError("unsupported Trivy database schema")
    if timestamp(metadata.get("UpdatedAt")) > timestamp(metadata.get("NextUpdate")):
        raise BundleError("invalid Trivy database dates")
    timestamp(metadata.get("DownloadedAt"))
    if (checks.get("MajorVersion") != 2 or type(checks.get("MajorVersion")) is not int
            or not re.fullmatch(r"sha256:[0-9a-f]{64}", checks.get("Digest", ""))):
        raise BundleError("invalid Trivy checks identity")
    timestamp(checks.get("DownloadedAt"))
    with db.open("rb") as stream:
        first = stream.read(32)
    if len(first) != 32:
        raise BundleError("truncated Trivy database")
    magic, version, page, _flags = struct.unpack("<IIII", first[16:32])
    if (magic != 0xED0CDAED or version != 2 or page < 4096 or page > 65536
            or page & (page - 1) or db.stat().st_size < page * 2 or db.stat().st_size % page):
        raise BundleError("invalid Trivy database framing")
    content = cache / "policy/content"
    rego = [p for p in content.rglob("*.rego") if p.is_file()]
    if not rego:
        raise BundleError("missing Trivy checks content")
    cancellation.check()
    # Exercise the pinned DB reader. A plausible header is not a valid Bbolt
    # database; skip flags and an empty local target cannot fetch any advisory.
    result = command([tools / "trivy", "fs", "--cache-dir", cache, "--scanners", "vuln",
                      "--skip-db-update", "--skip-java-db-update", "--skip-check-update",
                      "--offline-scan", "--skip-version-check", "--disable-telemetry",
                      "--quiet", "--format", "json", probe], env, cancellation)
    report = strict_json(result.stdout)
    if not isinstance(report, dict) or report.get("SchemaVersion") != 2:
        raise BundleError("invalid actual Trivy reader result")
    return {"database": metadata, "checks": checks, "rego_files": len(rego)}


def fetch_trivy(payload, work, tools, env, cancellation):
    cache, empty = work / "trivy-cache", work / "empty"
    empty.mkdir()
    artifact = security_oci.resolve(work, lambda url, path, limit, headers:
                                    download(url, path, limit, headers, env, cancellation), cancellation)
    checks_repository = security_oci.REPOSITORY + "@" + artifact["manifest_digest"]
    common = ["--cache-dir", cache, "--skip-version-check", "--disable-telemetry", "--quiet"]
    command([tools / "trivy", "image", "--download-db-only", "--db-repository", TRIVY_DATABASE, *common],
            env, cancellation, timeout=600)
    command([tools / "trivy", "config", "--checks-bundle-repository", checks_repository, *common,
             "--format", "json", empty], env, cancellation, timeout=600)
    matched = security_oci.match_cache(cache, artifact, cancellation)
    result = validate_trivy(cache, tools, env, cancellation, empty)
    provenance = payload / "checks-oci"
    provenance.mkdir()
    for name in ("checks-manifest.json", "checks-layer.gz"):
        os.rename(work / name, provenance / name)
    target = payload / "trivy"
    target.mkdir()
    for name in ("db", "policy"):
        os.rename(cache / name, target / name)
    return result | {"database_repository": TRIVY_DATABASE, "checks_artifact": matched}


def fetch_npm(input_root, payload, work, env, cancellation):
    result = {}
    target = payload / "npm"
    target.mkdir()
    for tree in NPM_TREES:
        cancellation.check()
        private = work / ("npm-" + tree)
        private.mkdir()
        for name in ("user.npmrc", "global.npmrc"):
            (private / name).write_text("")
        project = private / "project"
        project.mkdir()
        for name in ("package.json", "package-lock.json"):
            (project / name).write_bytes(read_input(input_root, tree + "/" + name, cancellation))
        (project / ".npmrc").write_text("")
        # Audit only private exact manifests: no original project .npmrc/scoped
        # registry/credentials/proxy can influence the requests.
        args = ["npm", "--prefix", project, "audit", "--json", "--audit-level=low",
                "--package-lock-only", "--include=dev", "--include=optional", "--include=peer",
                "--ignore-scripts", "--registry=" + NPM_REGISTRY,
                "--userconfig=" + str(private / "user.npmrc"),
                "--globalconfig=" + str(private / "global.npmrc"),
                "--cache=" + str(private / "cache"), "--fetch-retries=0", "--fetch-timeout=120000",
                "--update-notifier=false", "--fund=false", "--color=false"]
        npm_env = env | {"HOME": str(private), "TMPDIR": str(private)}
        response = command(args, npm_env, cancellation, allowed=(0, 1))
        report = strict_json(response.stdout)
        summary = validate_npm(report, response.returncode, strict_json(read_input(project, "package-lock.json", cancellation)))
        # Error envelopes/raw diagnostics never enter the accepted bundle.
        (target / (tree + ".json")).write_bytes(canonical_json(report))
        result[tree] = summary | {"registry": NPM_REGISTRY,
                                  "settings": {"audit_level": "low", "package_lock_only": True,
                                               "include": ["dev", "optional", "peer"], "ignore_scripts": True,
                                               "fetch_retries": 0, "fetch_timeout_ms": 120000}}
    return result


def refresh(root, output, publication, tools, cancellation=None):
    cancellation = cancellation or Cancellation()
    publication_id(publication)
    require_parent_budget(os.environ, 12)
    root, tools, output = Path(root).absolute(), Path(tools).absolute(), Path(output).absolute()
    output_fd = open_directory(output, create=True, private=True)
    committed = None
    try:
        try:
            os.stat(publication, dir_fd=output_fd, follow_symlinks=False)
        except FileNotFoundError:
            pass
        else:
            raise BundleError("publication bundle already exists")
        started = utc()
        # The trusted OS temporary root is separate from the operator's output
        # path, so replacing an output ancestor cannot redirect tool I/O.
        with tempfile.TemporaryDirectory(prefix="m7gtw-security-capture-") as temporary:
            private = Path(temporary).resolve()
            if private.stat().st_dev != os.fstat(output_fd).st_dev:
                raise BundleError("capture staging and output require the same filesystem")
            payload, work = private / "payload", private / "work"
            payload.mkdir()
            work.mkdir()
            original = copy_inputs(root, work, cancellation)
            env = environment(work)
            inventory = tool_inventory(root, tools, env, cancellation)
            sources = {"go": fetch_go(payload, work, env, cancellation),
                       "trivy": fetch_trivy(payload, work, tools, env, cancellation),
                       "npm": fetch_npm(work / "inputs", payload, work, env, cancellation)}
            if inputs(root, cancellation) != original or tool_inventory(root, tools, env, cancellation) != inventory:
                raise BundleError("security capture inputs or tools changed")
            metadata = {"started_at": started, "completed_at": utc(), "inputs": original,
                        "source": source_identity(root, env, cancellation),
                        "tools": inventory, "sources": sources,
                        "platform": {"os": platform.system(), "architecture": platform.machine()},
                        "purpose": "security-intelligence-capture-not-a-ship-verdict"}
            shutil.rmtree(work)  # All tool/cache cleanup precedes publication.
            assert_output_identity(output, output_fd)
            committed = publish(private, output, publication, metadata, cancellation, output_fd=output_fd)
        cancellation.check()
        assert_output_identity(output, output_fd)
    except BaseException:
        if committed is not None:
            raise CommitUncertain("bundle committed; completion is uncertain; no ship verdict") from None
        raise
    finally:
        try:
            os.close(output_fd)
        except OSError:
            if committed is not None:
                raise CommitUncertain("bundle committed; descriptor cleanup uncertain; no ship verdict") from None
            raise BundleError("capture descriptor cleanup failed") from None
    return committed


def _self_test_bundle():
    from pathlib import Path
    import tempfile
    import unittest
    from unittest import mock
    import security_bundle as bundle
    from test_process import Cancellation, RunCancelled

    class BundleContracts(unittest.TestCase):

        def setUp(self):
            self.temp = tempfile.TemporaryDirectory(prefix="m7gtw-capture-test-")
            self.addCleanup(self.temp.cleanup)
            self.base = Path(self.temp.name).resolve()
            self.output = self.base / "bundles"
            self.output.mkdir(mode=0o700)

        def staging(self):
            stage = self.base / ("stage-" + str(len(list(self.base.iterdir()))))
            (stage / "payload/dir").mkdir(parents=True)
            (stage / "payload/dir/fixture").write_bytes(b"public fixture")
            return stage

        def test_roundtrip_and_existing_publication_never_replaced(self):
            first = bundle.publish(self.staging(), self.output, "first", {"purpose": "fixture"}, Cancellation()).path
            before = (first / "manifest.json").read_bytes()
            self.assertEqual(bundle.verify(first)["publication"], "first")
            with self.assertRaises(FileExistsError):
                bundle.publish(self.staging(), self.output, "first", {}, Cancellation())
            self.assertEqual((first / "manifest.json").read_bytes(), before)
            bundle.verify(first)

        def test_failure_at_manifest_commit_rolls_back_only_new_bundle(self):
            old = bundle.publish(self.staging(), self.output, "old", {}, Cancellation()).path
            with mock.patch.object(bundle, "rename_exclusive", side_effect=OSError("fixture failure")):
                with self.assertRaises(OSError):
                    bundle.publish(self.staging(), self.output, "new", {}, Cancellation())
            self.assertFalse((self.output / "new").exists())
            bundle.verify(old)

        def test_tampered_extra_missing_or_symlink_payload_is_rejected(self):
            for mutation in ("changed", "extra", "missing", "symlink"):
                path = bundle.publish(self.staging(), self.output, mutation, {}, Cancellation()).path
                target = path / "data/dir/fixture"
                if mutation == "changed":
                    target.write_bytes(b"changed")
                if mutation == "extra":
                    (path / "data/extra").write_bytes(b"extra")
                if mutation in ("missing", "symlink"):
                    target.unlink()
                if mutation == "symlink":
                    target.symlink_to(self.base / "outside")
                with self.subTest(mutation=mutation), self.assertRaises((bundle.BundleError, OSError)):
                    bundle.verify(path)

    suite = unittest.TestSuite([
        BundleContracts('test_failure_at_manifest_commit_rolls_back_only_new_bundle'),
        BundleContracts('test_roundtrip_and_existing_publication_never_replaced'),
        BundleContracts('test_tampered_extra_missing_or_symlink_payload_is_rejected'),
    ])
    return 0 if unittest.TextTestRunner(verbosity=2).run(suite).wasSuccessful() else 1

def _self_test_pinned_tools():
    import http.server
    import os
    import shutil
    import struct
    import unittest
    import json
    from pathlib import Path
    import sys
    import tempfile
    import threading
    from unittest import mock

    capture = sys.modules[__name__]

    from security_secrets import environment
    from test_process import Cancellation

    def require(condition, message):
        if not condition:
            raise AssertionError(message)

    def exercise_npm_modes():
        state = {"mode": "clean", "authorization": [], "posts": 0, "gets": 0}

        class Handler(http.server.BaseHTTPRequestHandler):
            def reply(self, status, value):
                body = json.dumps(value).encode()
                self.send_response(status)
                self.send_header("Content-Type", "application/json")
                self.send_header("Content-Length", str(len(body)))
                self.end_headers()
                self.wfile.write(body)

            def do_POST(self):
                self.rfile.read(int(self.headers.get("Content-Length", "0")))
                state["posts"] += 1
                state["authorization"].append(self.headers.get("Authorization") is not None)
                if state["mode"] == "error":
                    return self.reply(503, {"error": "synthetic diagnostic must remain private"})
                data = {} if state["mode"] == "clean" else {"is-number": [{
                    "id": 999999001,
                    "url": "https://example.invalid/synthetic-advisory",
                    "title": "Synthetic local advisory",
                    "severity": "high",
                    "vulnerable_versions": "<8.0.0",
                    "cwe": ["CWE-000"],
                    "cvss": {"score": 7.5, "vectorString": None},
                }]}
                self.reply(200, data)

            def do_GET(self):
                state["gets"] += 1
                state["authorization"].append(self.headers.get("Authorization") is not None)
                self.reply(200, {
                    "name": "is-number", "dist-tags": {"latest": "8.0.0"},
                    "versions": {version: {
                        "name": "is-number", "version": version,
                        "dist": {"tarball": "https://example.invalid/never-fetch.tgz"},
                    } for version in ("7.0.0", "8.0.0")},
                })

            def log_message(self, *_args):
                pass

        server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        thread = threading.Thread(target=server.serve_forever)
        thread.start()
        results = []
        try:
            with tempfile.TemporaryDirectory(prefix="m7gtw-capture-npm-fixture-") as temp:
                base = Path(temp).resolve()
                registry = "http://127.0.0.1:" + str(server.server_port) + "/"
                for mode in ("clean", "finding", "error"):
                    state.update(mode=mode, authorization=[], posts=0, gets=0)
                    case = base / mode
                    root, payload, work = case / "original", case / "payload", case / "work"
                    root.mkdir(parents=True)
                    payload.mkdir()
                    work.mkdir()
                    for tree in capture.NPM_TREES:
                        original, private = root / tree, work / "inputs" / tree
                        original.mkdir()
                        private.mkdir(parents=True)
                        package = {"name": "synthetic-fixture", "version": "1.0.0",
                                   "dependencies": {"is-number": "7.0.0"}}
                        lock = {"name": "synthetic-fixture", "version": "1.0.0",
                                "lockfileVersion": 3, "requires": True,
                                "packages": {"": package, "node_modules/is-number": {
                                    "version": "7.0.0",
                                    "resolved": "https://registry.npmjs.org/is-number/-/is-number-7.0.0.tgz",
                                }}}
                        for location in (private, original):
                            (location / "package.json").write_text(json.dumps(package))
                            (location / "package-lock.json").write_text(json.dumps(lock))
                        (original / ".npmrc").write_text(
                            "//127.0.0.1:" + str(server.server_port)
                            + "/:_authToken=fixture\n")
                    with mock.patch.object(capture, "NPM_REGISTRY", registry):
                        try:
                            reports = capture.fetch_npm(work / "inputs", payload, work, environment(work), Cancellation())
                        except capture.BundleError:
                            require(mode == "error", "unexpected fixture rejection; diagnostics suppressed")
                            outcome = {"capture": "rejected"}
                        else:
                            require(mode != "error", "failed endpoint unexpectedly accepted")
                            require(set(reports) == set(capture.NPM_TREES), "incomplete report set")
                            for report in reports.values():
                                require(report["exit_code"] == (1 if mode == "finding" else 0), "wrong captured exit")
                                require(report["vulnerabilities"]["high"] == (1 if mode == "finding" else 0), "missing expected advisory")
                            outcome = {"capture": "accepted", "high": reports["web"]["vulnerabilities"]["high"],
                                       "recorded_exit": reports["web"]["exit_code"]}
                    count = len(list((payload / "npm").glob("*.json")))
                    require(count == (0 if mode == "error" else len(capture.NPM_TREES)), "wrong accepted report count")
                    require(not any(state["authorization"]), "original project credential influenced capture")
                    results.append({"case": mode, **outcome, "posts": state["posts"],
                                    "packument_gets": state["gets"], "authorization_sent": False,
                                    "accepted_report_files": count})
        finally:
            server.shutdown()
            server.server_close()
            thread.join(timeout=5)
        require(not thread.is_alive(), "owned protocol server did not stop")
        return results

    class RealNpmContracts(unittest.TestCase):

        @classmethod
        def setUpClass(cls):
            if shutil.which("npm") is None:
                if os.environ.get("SECURITY_CAPTURE_REQUIRE_REAL_TOOL") == "1":
                    raise AssertionError("npm required for real capture regressions")
                raise unittest.SkipTest("npm absent; full/release require real capture tools")

        def test_anonymous_private_input_capture_clean_finding_and_endpoint_failure(self):
            result = exercise_npm_modes()
            self.assertEqual([r["capture"] for r in result], ["accepted", "accepted", "rejected"])
            self.assertFalse(any(r["authorization_sent"] for r in result))

    class RealTrivyContracts(unittest.TestCase):

        def test_forged_bbolt_header_is_rejected_by_actual_pinned_reader(self):
            tool = Path(os.environ.get("SECURITY_TOOLS", str(Path.home() / ".cache/m7gtw-tooling/bin"))) / "trivy"
            if not tool.is_file():
                if os.environ.get("SECURITY_CAPTURE_REQUIRE_REAL_TOOL") == "1":
                    self.fail("pinned Trivy required; install-security-tools.sh")
                self.skipTest("Trivy absent; full/release require pinned capture tools")
            with tempfile.TemporaryDirectory(prefix="m7gtw-corrupt-trivy-") as temporary:
                root = Path(temporary).resolve()
                cache, probe = root / "cache", root / "empty"
                (cache / "db").mkdir(parents=True)
                (cache / "policy/content").mkdir(parents=True)
                probe.mkdir()
                date = "2026-01-01T00:00:00Z"
                (cache / "db/metadata.json").write_text(json.dumps({"Version": 2, "UpdatedAt": date,
                    "NextUpdate": "2026-01-02T00:00:00Z", "DownloadedAt": date}))
                (cache / "policy/metadata.json").write_text(json.dumps({"MajorVersion": 2,
                    "Digest": "sha256:" + "0" * 64, "DownloadedAt": date}))
                (cache / "policy/content/fixture.rego").write_text("package fixture\n")
                data = bytearray(8192)
                data[16:32] = struct.pack("<IIII", 0xED0CDAED, 2, 4096, 0)
                (cache / "db/trivy.db").write_bytes(data)
                env = environment(root)
                version = capture.strict_json(capture.command([tool, "version", "--format", "json"], env, Cancellation()).stdout)
                self.assertEqual(version["Version"], "0.76.1")
                with self.assertRaises(capture.BundleError):
                    capture.validate_trivy(cache, tool.parent, env, Cancellation(), probe)

    suite = unittest.TestSuite([
        RealNpmContracts('test_anonymous_private_input_capture_clean_finding_and_endpoint_failure'),
        RealTrivyContracts('test_forged_bbolt_header_is_rejected_by_actual_pinned_reader'),
    ])
    return 0 if unittest.TextTestRunner(verbosity=2).run(suite).wasSuccessful() else 1


if __name__ == "__main__":
    import sys

    if sys.argv[1:] == ["--self-test"]:
        raise SystemExit(max(_self_test_bundle(), _self_test_pinned_tools()))
