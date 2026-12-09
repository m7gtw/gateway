#!/usr/bin/env python3
"""The isolated runner: tests run in a Linux container that cannot reach this Mac.

The old ci-local container held the Docker socket (root on the Docker
host, which shares /Users with its VM), shared the host's network and
ran with seccomp and AppArmor off: a malicious dependency or test could have
started a container mounting /Users and read ~/.aws, the gh token,
.env.local or the SSH keys (OWASP Docker Security Cheat Sheet, rule 1: do
not expose the Docker socket). This launcher runs the same work with none of
that:

    runner      the image of scripts/ci-local/Dockerfile (every tool pinned
                inside, Playwright's Chromium and WebKit), run by its image
                ID as user 1001, read-only root, every capability dropped,
                no-new-privileges, Docker's default seccomp profile plus one
                rule for a user and network namespace (scripts/ci-local/
                seccomp.py), a tmpfs home, no Docker socket, no bind mount of
                anything of the host but the harness scripts (read-only) and
                the test services' addresses (read-only)
    /src        a snapshot of the tree in a named volume at a fixed path (Go's
                cache keys include the directory): the files a commit of the
                working tree would hold, never an ignored one (.env.local,
                the maintainers' private notes), and the history it needs,
                sent as a Git bundle
    caches      named volumes: Go build and test cache, Go modules, npm,
                staticcheck, gate records
    fetch       phase one: `go mod download` and `npm ci --ignore-scripts` on
                an internal Docker network whose only way out is a proxy that
                allows CONNECT to the Go module proxy, its checksum database
                and the npm registry, nothing else (scripts/ci-local/
                allowproxy.py)
    test        phase two: no network interface but loopback (--network none);
                the test services (PostgreSQL, Redis, Memcached, ClickHouse,
                the pinned images of deploy/validation/test-services) join
                that one loopback, started by this launcher, so the runner
                never holds the socket. Before its command, every test-phase
                container proves its own isolation (scripts/ci-local/probe.py
                --quick) and stops if any property fails

The launcher runs from the main checkout's scripts, never from the
worktree under test. The main checkout is the path recorded once outside
every repository, in ~/.config/m7gtw-sandbox/harness (first line; `sandbox.py
record-main` run from the main checkout writes it), never derived from a
tree: a tree's .git can name any directory as its common one, so "the parent
of the Git common dir" would let a self-clone or an edited .git file be its
own harness. scripts/quality-gate.sh starts this file by that recorded path,
not the tree's copy, so a change that edits it changes nothing that runs here.
M7GTW_SANDBOX_HARNESS=DIR runs another harness on purpose, said loudly, only
when that file lists DIR too (a line a maintainer adds by hand to try a change
to the harness before it is merged); any other value is refused.

    sandbox.py gate [--mode MODE] [--postgres] [--base REF]
                                                a gate mode of this tree:
                                                local (default), pre, fix,
                                                changed, fast, release-local;
                                                scripts/quality-gate.sh starts
                                                it for every mode on this
                                                machine (AGENTS.md rule 15)
    sandbox.py run --writes GLOB [--postgres] -- COMMAND...
                                                one command in the runner; the
                                                files it changed on the
                                                declared paths copied back
    sandbox.py site                             the site build (scripts/
                                                build-site.sh), its outputs
                                                back for the deploy upload
    sandbox.py job --source CLONE --job JOB     one public CI job on an
                                                exported clone (ci-local)
    sandbox.py prove                            the isolation proof, in full
    sandbox.py image                            build (once per inputs) and
                                                print the runner image
    sandbox.py clean                            remove the sandbox's volumes,
                                                and builders, proxies and
                                                networks a run left
    sandbox.py record-main                      from the main checkout, once:
                                                record its path outside the
                                                repository

Practices followed: the OWASP Docker Security Cheat Sheet (rules 1 socket,
2 user, 3 capabilities, 4 no-new-privileges, 5 inter-container network, 7
seccomp, 8 resources, 9 read-only filesystem), the Kubernetes pod model (one
network namespace shared by a job and its service containers, as GitHub
Actions service containers share the job's network), Dev Containers (one
image definition for the workstation and CI, tools inside the image), and
npm's --ignore-scripts against install-script worms.
"""
import argparse
import contextlib
import fcntl
import hashlib
import io
import json
import os
from pathlib import Path
import posixpath
import re
import secrets
import shutil
import signal
import stat
import subprocess
import sys
import tarfile
import tempfile
import threading
import time
import unicodedata

HERE = Path(__file__).resolve().parent
OWN_ROOT = HERE.parent
PREFIX = "m7gtw-sandbox"
LABEL = "io.m7gtw.sandbox"
USER = "1001:1001"
HOME = "/home/runner"
# Caches, one named volume each (suffix -> mount), outside the tmpfs home.
# The directories exist in the image with the runner's ownership, so a new
# volume starts writable; the image's environment points Go, npm and
# staticcheck at them.
CACHES = {
    "gomod": "/cache/gomod",
    "gobuild": "/cache/go-build",
    "staticcheck": "/cache/staticcheck",
    "npm": "/cache/npm",
    "records": "/cache/records",
}
SOURCE = "/src"
# Written by the fetch phases alone (runner_args).
FETCH_ONLY_CACHES = ("gomod", "npm")
# What a run takes of its own when its result reaches this machine unproven
# (run copies files back, site builds the upload) or a release depends on it
# (release-local, FRESH_MODES): the tree and every cache a test could write.
# pre and fix keep the shared ones (see FRESH_MODES). The module and npm
# caches stay shared: only fetch phases write them, and release-local
# verifies the module cache first (verify_modules).
FRESH_VOLUMES = ("src", "gobuild", "staticcheck", "records")
# What phase one may reach, and nothing else. Hosts only: the proxy allows
# CONNECT to port 443 of exactly these names. The Go module proxy answers
# some downloads with a redirect to a signed URL of its own bucket on
# storage.googleapis.com (seen on the first run: klauspost/compress and
# pierrec/lz4 refused until it was listed); a module is still verified
# against go.sum and the checksum database, wherever its bytes came from.
# Nothing of the repository runs in phase one, so the host carries nothing
# out: `go mod download` builds nothing and npm runs no script.
ALLOWED_HOSTS = ("proxy.golang.org", "sum.golang.org", "storage.googleapis.com", "registry.npmjs.org")
# The files the image is built from (with the harness's Dockerfile and a
# lock of the console's Playwright alone), read from the HARNESS (the main
# checkout), never from the tree under test: the build runs them as root, so
# a tree's change to an installer or a lock reaches the image only once it
# is on the main checkout (image_drift says when a tree differs).
IMAGE_INPUTS = (
    "scripts/ci-tools.lock.json",
    "scripts/security-inputs.lock.json",
    "scripts/install-ci-tools.py",
    "scripts/install-security-tools.sh",
    "scripts/check-malicious-packages.py",
    "scripts/openapi-validation-requirements.lock",
)
# What the runner image's build may reach, through the same allowlist proxy
# (build_image): Docker Hub for the pinned bases (digests verified by
# BuildKit), GitHub release assets (jq by checksum, gitleaks and actionlint
# by their locks' digests, the malicious-packages snapshot), the npm
# registry (the Playwright lock's integrity hashes), Playwright's browser
# CDN, Debian's archive over HTTPS (signed by its keyring) for the
# browsers' libraries, helm and kubectl (by checksum), the Go module proxy
# and checksum database (go install of the security tools, go.sum
# verified) and PyPI (the OpenAPI validator, --require-hashes). These are
# the hosts the first build through the proxy used (2026-12-08), plus Docker
# Hub's second blob CDN; a host missing shows as "refused" in the proxy's
# log the build names.
BUILD_HOSTS = (
    "registry-1.docker.io", "production.cloudfront.docker.com", "production.cloudflare.docker.com",
    "github.com", "codeload.github.com", "release-assets.githubusercontent.com",
    "registry.npmjs.org", "cdn.playwright.dev", "playwright.download.prss.microsoft.com",
    "deb.debian.org", "get.helm.sh", "dl.k8s.io",
    "proxy.golang.org", "sum.golang.org", "storage.googleapis.com", "pypi.org", "files.pythonhosted.org",
)


def buildkit_image(harness):
    """The BuildKit daemon the build runs in, a builder container on a
    network whose only way out is the proxy (Docker's own builder can use no
    custom network: "network mode ... not supported by buildkit"): the
    rootless variant of the harness's pin in scripts/ci-tools.lock.json.

    The privilege model: buildx's docker-container driver always starts the
    builder privileged (seen: HostConfig.Privileged true with the rootless
    image too). Rootless, buildkitd and every RUN step run as an unprivileged
    user (1000) in user namespaces of rootlesskit, so a step that escapes
    BuildKit's own isolation holds no capability; the container's privilege
    serves rootlesskit's mounts. All of it inside the Docker VM, never on the
    Mac, with the network of the internal build network alone."""
    pinned = json.loads((Path(harness) / "scripts/ci-tools.lock.json").read_text(encoding="utf-8"))["images"]["buildkit-rootless"]
    if not re.fullmatch(r"moby/buildkit:v[0-9.]+-rootless@sha256:[0-9a-f]{64}", pinned):
        raise SandboxError(f"the BuildKit pin is not a digest: {pinned!r}")
    return pinned

# What the advisory capture of a release-local security group may reach (a
# second fetch phase, same proxy): the Go vulnerability database, the Trivy
# databases on Google's registry mirror (its blobs come from
# storage.googleapis.com) and the npm registry's bulk advisory endpoint
# (scripts/security_capture.py). Third-party scanners run there, so the
# phase gets only these hosts.
CAPTURE_HOSTS = ("vuln.go.dev", "mirror.gcr.io", "storage.googleapis.com", "registry.npmjs.org")
# The capture's entry: the harness's refresh-security-inputs.py, imported
# from /code only (-I keeps the working directory and PYTHON* variables out
# of the path). It stages and writes the bundle on the container's tmpfs:
# the capture requires both on one file system, and a directory descriptor
# of a Docker volume here did not list entries made after it was opened
# (the bundle's own verification saw none); the finished bundle is then
# copied into the /out volume, which the gate mounts read-only.
CAPTURE_ENTRY = (
    "import os, runpy, shutil, sys\n"
    "publication = sys.argv[1]\n"
    "os.makedirs('/tmp/capture-staging', mode=0o700)\n"
    "os.environ['TMPDIR'] = '/tmp/capture-staging'\n"
    "sys.path.insert(0, '/code')\n"
    "sys.argv = ['/code/refresh-security-inputs.py', '--root', '/src', '--output', '/tmp/capture/security-inputs',"
    " '--publication', publication, '--tools', '" + HOME + "/.cache/m7gtw-tooling/bin']\n"
    "try:\n"
    "    runpy.run_path('/code/refresh-security-inputs.py', run_name='__main__')\n"
    "    code = 0\n"
    "except SystemExit as stop:\n"
    "    code = stop.code or 0\n"
    "if code:\n"
    "    sys.exit(code)\n"
    "os.makedirs('/out/security-inputs', mode=0o700, exist_ok=True)\n"
    "shutil.copytree('/tmp/capture/security-inputs/' + publication, '/out/security-inputs/' + publication, symlinks=True)\n")
# The gate modes the runner runs, and which of them need the test services
# (local asks with --postgres) and which copy the fixers' changes back.
GATE_MODES = ("local", "pre", "fix", "changed", "fast", "release-local")
SERVICE_MODES = ("changed", "fast", "release-local")
# The modes that take fresh volumes (FRESH_VOLUMES): a release depends on
# their verdict, so release-local reuses no gate record and no cache a
# test wrote (AGENTS.md rule 4: a run a release depends on reads no cache).
# pre and fix keep the shared volumes: what they bring back no longer
# depends on them, since a formatter's output lands only when a clean
# second container reproduces it from this machine's original (prove_formats);
# a poisoned cache can at most make their own verdict wrong, which is not a
# release's evidence. run and
# site take fresh volumes (their command line and their build come back
# unproven).
FIXING_MODES = ("pre", "fix")
FRESH_MODES = ("release-local",)
# The private lists the whole-tree checks and the public export's checks read
# (PRIVATE_LISTS of the public export script): read from the main checkout's
# ignored files and bind-mounted read-only into the containers that run the
# checks, never as files of /src. Those have no network.
PRIVATE_LISTS = {"PRIVATE_DATA_FILE": "docs/internal/private-values.txt",
                 "NEUTRAL_NAMES_FILE": "docs/internal/reference-names.txt"}
# The npm projects phase one installs when the tree has them.
NPM_PROJECTS = ("web", "docs-site", "site/landing")
SERVICES_FILE = "/run/m7gtw/services.json"
SERVICE_PORTS = {"postgres": 5432, "redis": 6379, "memcached": 11211, "clickhouse": 9000}
PINNED = re.compile(r"[a-z0-9][a-z0-9./:_-]*:[0-9][a-zA-Z0-9._-]*@sha256:[a-f0-9]{64}")


class SandboxError(Exception):
    pass


CONTROL = re.compile(r"[\x00-\x08\x0b-\x1f\x7f-\x9f]")


def printable(text):
    """Text from the runner as this machine's terminal may show it: every
    C0 and C1 control character but newline and tab escaped (\\xNN), so no
    output of a test can move the cursor, rewrite a line or set a title."""
    return CONTROL.sub(lambda m: f"\\x{ord(m.group()):02x}", text)


def printable_bytes(data):
    return printable(data.decode("utf-8", "replace")).encode("utf-8")


# ------------------------------------------------------------------ where

# A tree's Git config can name programs Git runs on its own (an fsmonitor
# hook runs on `ls-files --others`, hooks on some commands): every git this
# launcher runs in a tree turns them off.
GIT_SAFE = ("-c", "core.fsmonitor=false", "-c", "core.hooksPath=/dev/null")


def git(*args, cwd, check=True, **kw):
    result = subprocess.run(["git", *GIT_SAFE, *args], cwd=cwd, capture_output=True, **kw)
    if check and result.returncode:
        err = result.stderr.decode(errors="replace") if isinstance(result.stderr, bytes) else result.stderr
        raise SandboxError(f"git {' '.join(args)} failed: {err.strip()[-300:]}")
    return result


def git_text(*args, cwd):
    return git(*args, cwd=cwd, text=True).stdout.strip()


def toplevel(path):
    return Path(git_text("rev-parse", "--show-toplevel", cwd=path))


# The one reader of ~/.config/m7gtw-sandbox/harness: run as
# `python3 -I -S -c '<this>'` by the shell entry points, scripts/ci_local.py
# and the public export script (each holds this exact text;
# scripts/test_sandbox.py compares them), and mirrored by
# recorded_harnesses here: a regular file (no symlink), 64 KiB at most,
# comments and blank lines skipped, every other line an absolute path; it
# prints them, the main checkout first, or exits 1.
HARNESS_READER = """import os, stat, sys
p = os.path.join(os.environ.get("HOME", "/nonexistent"), ".config/m7gtw-sandbox/harness")
try:
    s = os.lstat(p)
    if not stat.S_ISREG(s.st_mode) or s.st_size > 65536:
        sys.exit(1)
    with open(p, encoding="utf-8", errors="replace") as f:
        t = f.read(65536)
except OSError:
    sys.exit(1)
r = [x.strip() for x in t.splitlines() if x.strip() and not x.strip().startswith("#")]
if not r or not all(x.startswith("/") for x in r):
    sys.exit(1)
print("\\n".join(r))"""


def harness_config():
    """Where the main checkout is recorded: this machine's, outside every
    repository, written once (record-main) and read, never derived."""
    return Path.home() / ".config" / PREFIX / "harness"


def recorded_harnesses(config=None):
    """[main checkout, *other harnesses a maintainer listed]: the absolute
    paths of the config file, a regular file (no symlink), one per line, `#`
    for comments."""
    path = Path(config) if config else harness_config()
    lines = []
    try:
        info = os.lstat(path)
        if stat.S_ISREG(info.st_mode) and info.st_size <= 64 * 1024:
            with open(path, encoding="utf-8", errors="replace") as handle:
                lines = [line.strip() for line in handle.read(64 * 1024).splitlines()
                         if line.strip() and not line.strip().startswith("#")]
    except OSError:
        lines = []
    roots = [Path(line).resolve() for line in lines] if all(line.startswith("/") for line in lines) else []
    if not roots:
        raise SandboxError(f"no main checkout recorded in {path}: record it once, from the main checkout "
                           "(python3 scripts/sandbox.py record-main), or write its absolute path there as the first line")
    return roots


def main_checkout(tree=None, config=None):
    """The main checkout: the recorded one (recorded_harnesses), whatever the
    tree's .git says."""
    return recorded_harnesses(config)[0]


def harness_root(tree, environ=None, config=None):
    """(root, why): whose launcher and scripts/ci-local drive the
    containers: the recorded main checkout's, or a harness the
    M7GTW_SANDBOX_HARNESS variable names when the config lists it too."""
    environ = os.environ if environ is None else environ
    roots = recorded_harnesses(config)
    main = roots[0]
    given = environ.get("M7GTW_SANDBOX_HARNESS", "").strip()
    if given:
        chosen = Path(given).resolve()
        if chosen not in roots:
            raise SandboxError(f"M7GTW_SANDBOX_HARNESS={printable(given)} is not a harness recorded in "
                               f"{Path(config) if config else harness_config()}; only a path listed there by hand is run")
        if chosen != main:
            return chosen, f"M7GTW_SANDBOX_HARNESS={given}: this recorded harness, not the main checkout's"
    if not (main / "scripts/ci-local/runner.sh").is_file():
        raise SandboxError(f"the recorded main checkout {main} has no isolated runner (scripts/ci-local/runner.sh)")
    return main, "the main checkout's"


def record_main(root=None, config=None):
    """Write the main checkout's path, once: run from the main checkout, a
    directory whose .git is a directory (a linked worktree's is a file). An
    existing record is kept; a different one is refused (edit the file by
    hand to move it)."""
    root = Path(root or OWN_ROOT).resolve()
    path = Path(config) if config else harness_config()
    if not (root / ".git").is_dir() or (root / ".git").is_symlink():
        raise SandboxError(f"{root} is not a main checkout (its .git is not a directory); run record-main from the main checkout")
    if path.is_symlink():
        raise SandboxError(f"{path} is a symlink; remove it and record again")
    if path.exists():
        recorded = recorded_harnesses(path)[0]
        if recorded != root:
            raise SandboxError(f"{path} already records {recorded}; edit it by hand to change the main checkout")
        return path
    path.parent.mkdir(parents=True, exist_ok=True)
    # O_EXCL: never through a link or a file made meanwhile.
    handle = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL | getattr(os, "O_NOFOLLOW", 0), 0o644)
    with os.fdopen(handle, "w", encoding="utf-8") as out:
        out.write(f"{root}\n")
    return path


def state_dir():
    path = Path.home() / ".cache" / PREFIX
    path.mkdir(parents=True, exist_ok=True)
    return path


# ------------------------------------------------------------------ docker

class Docker:
    """Every Docker command of a run; tests replace it."""

    def __init__(self, binary="docker"):
        self.binary = binary

    def call(self, args, check=True, **kw):
        kw.setdefault("capture_output", True)
        result = subprocess.run([self.binary, *args], **kw)
        if check and result.returncode:
            err = result.stderr if isinstance(result.stderr, str) else (result.stderr or b"").decode(errors="replace")
            raise SandboxError(f"docker {' '.join(map(str, args[:3]))} failed: {err.strip()[-400:]}")
        return result

    def text(self, args):
        return self.call(args, text=True).stdout.strip()

    def stream(self, args, log, stdin=None, timeout=None, name=None):
        """Run with output to the terminal and the log; a stop after timeout."""
        timed_out = threading.Event()

        def stop():
            timed_out.set()
            if name:
                subprocess.run([self.binary, "stop", "--time", "20", name], capture_output=True)

        timer = threading.Timer(timeout, stop) if timeout else None
        with open(log, "ab") as sink:
            process = subprocess.Popen([self.binary, *args], stdin=subprocess.PIPE if stdin is not None else None,
                                       stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
            if stdin is not None:
                def feed():
                    try:
                        if isinstance(stdin, (bytes, bytearray)):
                            process.stdin.write(stdin)
                        else:
                            shutil.copyfileobj(stdin, process.stdin)
                    except BrokenPipeError:
                        pass
                    finally:
                        with contextlib.suppress(BrokenPipeError):
                            process.stdin.close()
                threading.Thread(target=feed, daemon=True).start()
            if timer:
                timer.start()
            captured = []
            try:
                for line in process.stdout:
                    sink.write(printable_bytes(line))
                    sys.stdout.buffer.write(printable_bytes(line))
                    sys.stdout.buffer.flush()
                    captured.append(line)
                status = process.wait()
            except KeyboardInterrupt:
                if name:
                    subprocess.run([self.binary, "stop", "--time", "20", name], capture_output=True)
                process.wait()
                raise
            finally:
                if timer:
                    timer.cancel()
        if timed_out.is_set():
            return 124, b"".join(captured)
        return status, b"".join(captured)


# ------------------------------------------------------------------ image

# The largest tree file this machine reads itself (a lockfile, go.sum).
TREE_READ_LIMIT = 32 * 1024 * 1024


def read_tree_file(tree, rel, limit=TREE_READ_LIMIT):
    """A tree file this machine reads itself, as bytes: a regular file under
    the tree, reached through no symlink (a tree under test could point one at a file of
    this machine's), no larger than limit."""
    root = Path(tree).resolve()
    path = root / rel
    current = root
    for part in Path(rel).parts:
        current = current / part
        if current.is_symlink():
            raise SandboxError(f"{rel}: a symlink on the way ({current.relative_to(root)}); not read")
    if not path.is_file():
        raise SandboxError(f"{rel}: not a regular file of the tree; not read")
    if path.stat().st_size > limit:
        raise SandboxError(f"{rel}: larger than {limit} bytes; not read")
    with open(path, "rb") as handle:
        data = handle.read(limit + 1)
    if len(data) > limit:
        raise SandboxError(f"{rel}: larger than {limit} bytes; not read")
    return data


def playwright_lock(tree):
    """A package and lock holding only the console's Playwright, with the
    console's own versions and integrity hashes (of the checkout given: the
    image takes the harness's)."""
    lock = json.loads(read_tree_file(tree, "web/package-lock.json").decode("utf-8"))
    packages = lock["packages"]
    root_name = "node_modules/@playwright/test"
    if root_name not in packages:
        raise SandboxError("web/package-lock.json has no @playwright/test")
    wanted, queue = {}, [root_name]
    while queue:
        name = queue.pop()
        if name in wanted or name not in packages:
            continue
        wanted[name] = packages[name]
        for field in ("dependencies", "optionalDependencies"):
            for dep in packages[name].get(field, {}):
                queue.append(f"node_modules/{dep}")
    version = packages[root_name]["version"]
    manifest = {"name": "runner-playwright", "private": True, "devDependencies": {"@playwright/test": version}}
    locked = {"name": "runner-playwright", "lockfileVersion": 3, "requires": True,
              "packages": {"": {"name": "runner-playwright", "devDependencies": {"@playwright/test": version}},
                           **dict(sorted(wanted.items()))}}
    return manifest, locked


def image_files(checkout):
    """The image's inputs as a checkout holds them: {context path: bytes}."""
    files = {rel: read_tree_file(checkout, rel) for rel in IMAGE_INPUTS}
    manifest, locked = playwright_lock(checkout)
    files["playwright/package.json"] = (json.dumps(manifest, indent=1) + "\n").encode()
    files["playwright/package-lock.json"] = (json.dumps(locked, indent=1) + "\n").encode()
    return files


def image_drift(tree, harness):
    """The image inputs the tree changes against the harness: the runner
    keeps the harness's tools until the change is on the main checkout."""
    try:
        ours, theirs = image_files(harness), image_files(tree)
    except (OSError, ValueError, KeyError, SandboxError):
        return ["(the tree's image inputs cannot be read)"]
    return sorted(rel for rel in ours if ours[rel] != theirs.get(rel))


def drift_caveat(drift):
    """What a verdict does not cover when the tree changes image inputs."""
    if not drift:
        return ""
    return (", with the main checkout's tools, not the versions this tree pins for "
            + ", ".join(printable(d) for d in drift) + " (the verdict does not cover those)")


def image_context(harness, out):
    """Writes the build context, from the harness alone, and returns its key
    (16 hex digits)."""
    files = {"Dockerfile": (harness / "scripts/ci-local/Dockerfile").read_bytes(), **image_files(harness)}
    digest = hashlib.sha256()
    for rel in sorted(files):
        digest.update(rel.encode() + b"\0" + hashlib.sha256(files[rel]).digest())
        target = out / rel
        target.parent.mkdir(parents=True, exist_ok=True)
        target.write_bytes(files[rel])
    return digest.hexdigest()[:16]


PROOF_DOCKERFILE = "scripts/ci-local/proof.Dockerfile"
# The longest an image build may take (the runner image from nothing: 397 s
# measured on 2026-12-08).
IMAGE_BUILD_TIMEOUT = 3600


def proof_image(docker, harness):
    """The proof image's ID: built from the harness's proof.Dockerfile alone,
    with an empty build context (no file of any tree reaches the build), once
    per content of that file."""
    dockerfile = Path(harness) / PROOF_DOCKERFILE
    key = hashlib.sha256(dockerfile.read_bytes()).hexdigest()[:16]
    tag = f"{PREFIX}-proof:{key}"
    found = docker.call(["image", "inspect", "--format", "{{.Id}}", tag], check=False, text=True)
    if found.returncode:
        print(f"sandbox: building the proof image {tag} (base images only, from the main checkout)", flush=True)
        with tempfile.TemporaryDirectory(prefix=f"{PREFIX}-empty-") as empty:
            try:
                built = subprocess.run([docker.binary, "build", "--tag", tag, "--label", f"{LABEL}=proof",
                                        "--file", str(dockerfile), empty], timeout=IMAGE_BUILD_TIMEOUT)
            except subprocess.TimeoutExpired:
                raise SandboxError(f"the proof image did not build in {IMAGE_BUILD_TIMEOUT} s") from None
        if built.returncode:
            raise SandboxError("the proof image did not build")
        found = docker.call(["image", "inspect", "--format", "{{.Id}}", tag], text=True)
    image_id = found.stdout.strip()
    if not re.fullmatch(r"sha256:[0-9a-f]{64}", image_id):
        raise SandboxError(f"unexpected image ID {image_id!r}")
    return image_id


def image(docker, tree, harness):
    """The runner image's ID, built once per context. The context is the
    harness's alone (image_context); a tree whose image inputs differ is
    told that its change waits for the main checkout."""
    drift = image_drift(tree, harness)
    if drift:
        print("sandbox: this tree changes the runner image's inputs (" + ", ".join(printable(d) for d in drift[:4])
              + "); the runner uses the main checkout's until the change is merged there: a check that needs the"
              " new version may fail here or pass with the old one, the verdict says it does not cover them,"
              " release-local refuses, and the public CI builds its own",
              file=sys.stderr, flush=True)
    with tempfile.TemporaryDirectory(prefix=f"{PREFIX}-context-") as work:
        key = image_context(harness, Path(work))
        tag = f"{PREFIX}-runner:{key}"
        found = docker.call(["image", "inspect", "--format", "{{.Id}}", tag], check=False, text=True)
        if found.returncode:
            print(f"sandbox: building the runner image {tag} (once per pin; the tools and browsers inside)", flush=True)
            build_image(docker, harness, Path(work), tag)
            found = docker.call(["image", "inspect", "--format", "{{.Id}}", tag], text=True)
    image_id = found.stdout.strip()
    if not re.fullmatch(r"sha256:[0-9a-f]{64}", image_id):
        raise SandboxError(f"unexpected image ID {image_id!r}")
    return image_id, key


def wait_listening(docker, proxy, seconds=30):
    """Until the proxy says it listens: a fetch that starts before it does
    gets "connection refused" (seen on the first cold run, 2026-12-08)."""
    deadline = time.monotonic() + seconds
    while True:
        found = docker.call(["logs", proxy], check=False, text=True)
        if '"decision": "listening"' in (found.stdout or "") + (found.stderr or ""):
            return
        if time.monotonic() > deadline:
            raise SandboxError(f"the allowlist proxy {proxy} did not start listening in {seconds} s")
        time.sleep(0.2)


# The daemon's flags, given explicitly (buildx's default is only the
# network.host entitlement, which it adds either way). Without
# --oci-worker-no-process-sandbox: every RUN step keeps its own PID
# namespace (verified on a full build of the runner image, 2026-12-08).
BUILDKITD_FLAGS = "--oci-worker-gc"


def anonymous_client(docker):
    """(env, directory): the Docker client's environment for buildx with a
    configuration of its own that holds no credential (no auths, no
    credential store or helper: every pull of the build is anonymous, and
    buildx has nothing to hand the builder), the CLI plugins found where
    they are, the daemon named by the current context's address. The
    builder's own records live in that directory and go with it."""
    found = docker.call(["context", "inspect", "--format", "{{.Endpoints.docker.Host}}"], check=False, text=True)
    host = (found.stdout or "").strip() if found.returncode == 0 else ""
    directory = Path(tempfile.mkdtemp(prefix=f"{PREFIX}-client-"))
    (directory / "config.json").write_text(json.dumps({"cliPluginsExtraDirs": [
        str(Path.home() / ".docker/cli-plugins"), "/usr/local/lib/docker/cli-plugins", "/usr/libexec/docker/cli-plugins"]}))
    env = {k: v for k, v in os.environ.items() if not k.startswith(("DOCKER_", "BUILDX_"))}
    env["DOCKER_CONFIG"] = str(directory)
    if host:
        env["DOCKER_HOST"] = host
    return env, directory


def build_image(docker, harness, work, tag):
    """Build the runner image in a rootless BuildKit container
    (buildkit_image: the privilege model) whose network reaches nothing but
    the harness's allowlist proxy (BUILD_HOSTS), the proxy on the proof
    image, with the harness's daemon config and explicit flags and a client
    that holds no credential (anonymous_client). Every download of the
    build, the bases included, goes through the proxy; whatever ignores the
    proxy settings reaches nothing. The allowlist limits where the build
    can fetch from; it is no barrier against a step sending data to an
    allowed host (a package registry, GitHub)."""
    run_id = secrets.token_hex(6)
    network, proxy, builder = f"{PREFIX}-build-{run_id}", f"{PREFIX}-build-{run_id}-proxy", f"{PREFIX}-build-{run_id}"
    proof = proof_image(docker, harness)
    log = state_dir() / "logs" / f"build-{run_id}-proxy.log"
    client, client_dir = anonymous_client(docker)
    decisions = ""
    docker.call(["network", "create", "--internal", "--label", f"{LABEL}=run", network])
    try:
        docker.call(["run", "--detach", "--name", proxy, "--label", f"{LABEL}=run", "--user", USER, "--read-only",
                     "--cap-drop", "ALL", "--security-opt", "no-new-privileges", "--pids-limit", "256",
                     "--memory", "256m", "--network", "bridge",
                     "--mount", f"type=bind,src={Path(harness) / 'scripts/ci-local'},dst=/harness,readonly",
                     proof, "python3", "-I", "/harness/allowproxy.py", "--listen", "0.0.0.0:3128",
                     "--allow", ",".join(BUILD_HOSTS)])
        docker.call(["network", "connect", network, proxy])
        wait_listening(docker, proxy)
        address = docker.text(["inspect", "--format", "{{(index .NetworkSettings.Networks \"" + network + "\").IPAddress}}",
                               proxy])
        if not re.fullmatch(r"[0-9.]+", address):
            raise SandboxError(f"the build proxy has no address on {network}: {address!r}")
        url = f"http://{address}:3128"
        settings = {"HTTPS_PROXY": url, "HTTP_PROXY": url, "https_proxy": url, "http_proxy": url}
        docker.call(["buildx", "create", "--name", builder, "--driver", "docker-container",
                     "--driver-opt", f"network={network}", "--driver-opt", f"image={buildkit_image(harness)}",
                     *[a for k, v in settings.items() for a in ("--driver-opt", f"env.{k}={v}")],
                     "--buildkitd-config", str(Path(harness) / "scripts/ci-local/buildkitd.toml"),
                     "--buildkitd-flags", BUILDKITD_FLAGS, "--bootstrap"], env=client)
        try:
            built = subprocess.run([docker.binary, "buildx", "build", "--builder", builder, "--load", "--tag", tag,
                                    "--label", f"{LABEL}=runner",
                                    *[a for k, v in settings.items() for a in ("--build-arg", f"{k}={v}")], str(work)],
                                   env=client, timeout=IMAGE_BUILD_TIMEOUT)
        except subprocess.TimeoutExpired:
            raise SandboxError(f"the runner image did not build in {IMAGE_BUILD_TIMEOUT} s (the proxy's decisions: {log})") from None
        if built.returncode:
            raise SandboxError(f"the runner image did not build (the proxy's decisions: {log})")
    finally:
        # The proxy's decisions first (they go with its container), then
        # everything removed, then the log written: a failure writing it
        # leaves nothing running.
        found = docker.call(["logs", proxy], check=False, text=True)
        decisions = (found.stdout or "") + (found.stderr or "") if isinstance(found.stdout, str) else ""
        docker.call(["buildx", "rm", "--force", builder], check=False, env=client)
        docker.call(["rm", "--force", proxy], check=False)
        docker.call(["network", "rm", network], check=False)
        shutil.rmtree(client_dir, ignore_errors=True)
        try:
            log.parent.mkdir(parents=True, exist_ok=True)
            log.write_text(printable(decisions), encoding="utf-8")
        except OSError as error:
            print(f"sandbox: the build proxy's log could not be written: {error}", file=sys.stderr)


# ------------------------------------------------------------------ containers

def volume_name(suffix):
    return f"{PREFIX}-{suffix}"


def runner_args(name, image_id, harness, network, volumes=None, env=None, services=None, cpus=None, workdir=SOURCE,
                caches=True, src_readonly=False, mounts=(), fetching=False):
    """`docker run` arguments of a runner container: every isolation flag,
    in one place (scripts/test_sandbox.py holds them). volumes names the
    volume of each of /src and the caches (default: the shared ones);
    caches=False mounts none of them; mounts are extra --mount values."""
    volumes = volumes or {suffix: volume_name(suffix) for suffix in ("src", *CACHES)}
    # --init: an init process (Docker's tini) as PID 1 reaps orphans, as
    # systemd does on a hosted runner. Without it a test's killed child
    # stays a zombie that `ps -p` reports alive (test_terraform_local's
    # port-forward lifecycle failed five times so in the first runs).
    args = ["run", "--rm", "--init", "--name", name, "--label", f"{LABEL}=run",
            "--user", USER, "--read-only", "--cap-drop", "ALL",
            "--security-opt", "no-new-privileges",
            "--security-opt", f"seccomp={harness / 'scripts/ci-local/seccomp.json'}",
            "--pids-limit", "16384",
            "--network", network,
            "--tmpfs", "/tmp:exec,mode=1777",
            "--tmpfs", f"{HOME}:exec,mode=0700,uid=1001,gid=1001",
            "--mount", f"type=volume,src={volumes['src']},dst={SOURCE}" + (",readonly" if src_readonly else ""),
            "--mount", f"type=bind,src={harness / 'scripts/ci-local'},dst=/harness,readonly",
            "--workdir", workdir,
            "--env", f"HOME={HOME}", "--env", "CI_SANDBOX=1"]
    if caches:
        for suffix, mount in CACHES.items():
            # The module and npm caches are written only by a fetch phase,
            # which runs no repository code; every other phase reads them,
            # so a test cannot plant a package a later run would trust.
            readonly = suffix in FETCH_ONLY_CACHES and not fetching
            args += ["--mount", f"type=volume,src={volumes[suffix]},dst={mount}" + (",readonly" if readonly else "")]
        if not fetching:
            # npm reads the cache it cannot write (an offline install, the
            # site build's) and writes its logs elsewhere.
            args += ["--env", "npm_config_logs_dir=/tmp/.npm-logs", "--env", "npm_config_update_notifier=false"]
    for mount in mounts:
        args += ["--mount", mount]
    if services:
        args += ["--mount", f"type=bind,src={services},dst={SERVICES_FILE},readonly",
                 "--env", f"GATEWAY_TEST_SERVICES_FILE={SERVICES_FILE}"]
    for key, value in (env or {}).items():
        args += ["--env", f"{key}={value}"]
    if cpus:
        args += ["--cpus", str(cpus)]
    args += [image_id]
    return args


def proxy_env():
    proxy = "http://proxy:3128"
    return {"HTTPS_PROXY": proxy, "HTTP_PROXY": proxy, "https_proxy": proxy, "http_proxy": proxy,
            "npm_config_proxy": proxy, "npm_config_https_proxy": proxy}


class Run:
    """One sandbox run: its name, its containers and networks, its cleanup."""

    def __init__(self, docker, tree, harness, log_dir, cpus=None, clean=False, fresh=()):
        self.docker, self.tree, self.harness = docker, tree, harness
        self.id = secrets.token_hex(6)
        self.cpus = cpus
        # A clean run (a push's) reads nothing an earlier run left: volumes
        # of its own, removed with it. fresh names the volumes a run takes
        # of its own without being clean (FRESH_VOLUMES: what an earlier
        # run's tests could have written and this run would trust).
        self.clean = clean
        self.fresh = set(("src", *CACHES) if clean else fresh)
        self.volumes = {suffix: (f"{PREFIX}-{self.id}-{suffix}" if suffix in self.fresh else volume_name(suffix))
                        for suffix in ("src", *CACHES)}
        self.log_dir = log_dir
        self.log_dir.mkdir(parents=True, exist_ok=True)
        self.log = log_dir / f"{self.id}.log"
        self.networks, self.containers, self.compose = [], [], None
        self.services_file = None
        self.image_id = None
        # {path: sha256} of the files prepare_tree sent (sent_digests).
        self.sent = {}
        # Volumes of this run alone (the capture's), removed with it.
        self.own_volumes = []
        self._proof_image = None
        self.image_drift = []
        self.stream = None

    def name(self, phase):
        return f"{PREFIX}-{self.id}-{phase}"

    def ensure_volumes(self):
        existing = set(self.docker.text(["volume", "ls", "--quiet", "--filter", f"label={LABEL}"]).split())
        for name in self.volumes.values():
            if name not in existing:
                fresh = any(name == self.volumes[s] for s in self.fresh)
                self.docker.call(["volume", "create", "--label", f"{LABEL}={'run' if fresh else 'cache'}", name])

    def runner(self, phase, command, network="none", env=None, stdin=None, timeout=None, services=False, quick_probe=None,
               volumes=None, caches=True, src_readonly=False, mounts=(), image=None):
        """Run a command in a runner container; returns (status, output).
        Test-phase containers prove their isolation first."""
        probe = quick_probe if quick_probe is not None else network != "fetch"
        name = self.name(phase)
        net = network
        if network == "fetch":
            net = self.fetch_network
        args = runner_args(name, image or self.image_id, self.harness, net, volumes=volumes or self.volumes, env=env,
                           services=self.services_file if services else None, cpus=self.cpus,
                           caches=caches, src_readonly=src_readonly, mounts=mounts, fetching=phase == "fetch")
        if stdin is not None:
            args.insert(1, "--interactive")
        entry = ["sh", "/harness/runner.sh"] + (["--probe"] if probe else []) + ["--"] + list(command)
        return self.docker.stream(args + entry, self.log, stdin=stdin, timeout=timeout, name=name)

    # -------------------------------------------------- phase one

    def open_fetch_network(self, hosts=ALLOWED_HOSTS):
        network = self.name("fetch")
        self.docker.call(["network", "create", "--internal", "--label", f"{LABEL}=run", network])
        self.networks.append(network)
        proxy = self.name("proxy")
        # The allowlist is enforced by the harness's proxy on the proof image
        # (built from the harness alone), not on the runner image whose
        # build ran the tree's installers.
        args = ["run", "--detach", "--rm", "--name", proxy, "--label", f"{LABEL}=run",
                "--user", USER, "--read-only", "--cap-drop", "ALL", "--security-opt", "no-new-privileges",
                "--pids-limit", "256", "--memory", "256m", "--network", "bridge",
                "--mount", f"type=bind,src={self.harness / 'scripts/ci-local'},dst=/harness,readonly",
                self.proof_image(), "python3", "-I", "/harness/allowproxy.py", "--listen", "0.0.0.0:3128",
                "--allow", ",".join(hosts)]
        self.docker.call(args)
        self.containers.append(proxy)
        self.docker.call(["network", "connect", "--alias", "proxy", network, proxy])
        wait_listening(self.docker, proxy)
        self.fetch_network = network

    def fetch(self, kind):
        """Phase one: the dependencies the tree locks, through the allowlist."""
        self.open_fetch_network()
        env = dict(proxy_env(), GOPROXY="https://proxy.golang.org", GOSUMDB="sum.golang.org", GOFLAGS="",
                   SANDBOX_NPM_PROJECTS=" ".join(NPM_PROJECTS), SANDBOX_KIND=kind)
        status, _ = self.runner("fetch", ["sh", "/harness/fetch.sh"], network="fetch", env=env, timeout=1800)
        self.close_fetch_network()
        if status:
            raise SandboxError(f"phase one (dependencies through the allowlist) failed with exit {status}; log {self.log}")

    def proof_image(self):
        """The harness-only image of the steps this machine trusts (built on
        first use)."""
        if self._proof_image is None:
            self._proof_image = proof_image(self.docker, self.harness)
        return self._proof_image

    def own_volume(self, suffix):
        name = f"{PREFIX}-{self.id}-{suffix}"
        self.docker.call(["volume", "create", "--label", f"{LABEL}=run", name])
        self.own_volumes.append(name)
        return name

    def capture(self, publication):
        """The release gate's advisory capture, a fetch phase of its own.
        Nothing of the tree under test runs while the network is open: the
        code is the harness's scripts/ (the trusted checkout), run with
        `python3 -I -B`; the tree is a fresh copy of the snapshot in a volume
        of its own, read-only, with no ignored file, no cache volume and no
        __pycache__ of an earlier run; the bundle goes to another fresh
        volume, which the gate then mounts read-only at /bundle. The proxy
        reaches only CAPTURE_HOSTS. Returns the bundle's path in the gate."""
        fresh, out = fresh_copy(self, "capture-src"), self.own_volume("capture-out")
        self.open_fetch_network(CAPTURE_HOSTS)
        env = proxy_env()
        status, _ = self.runner("capture", ["python3", "-I", "-B", "-c", CAPTURE_ENTRY, publication], network="fetch",
                                env=env, timeout=1800, volumes={"src": fresh}, caches=False, src_readonly=True,
                                mounts=(f"type=bind,src={self.harness / 'scripts'},dst=/code,readonly",
                                        f"type=volume,src={out},dst=/out"))
        self.close_fetch_network()
        if status:
            raise SandboxError(f"the advisory capture (through the allowlist) failed with exit {status}; log {self.log}")
        self.bundle_volume = out
        # The capture makes the output folder itself, owner-only, as it requires.
        return f"/bundle/security-inputs/{publication}"

    def close_fetch_network(self):
        proxy = self.name("proxy")
        if proxy in self.containers:
            self.docker.call(["rm", "--force", proxy], check=False)
            self.containers.remove(proxy)
        network = getattr(self, "fetch_network", None)
        if network in self.networks:
            self.docker.call(["network", "rm", network], check=False)
            self.networks.remove(network)

    # -------------------------------------------------- services

    def services_up(self):
        """The pinned test services in one network namespace with loopback
        only, which the test-phase runner joins. Returns that network mode."""
        holder = self.name("pod")
        self.docker.call(["run", "--detach", "--rm", "--name", holder, "--label", f"{LABEL}=run",
                          "--user", USER, "--read-only", "--cap-drop", "ALL", "--security-opt", "no-new-privileges",
                          "--network", "none", "--pids-limit", "64", "--memory", "64m",
                          self.image_id, "sleep", "infinity"])
        self.containers.append(holder)
        run_id = secrets.token_hex(16)
        password, clickhouse_password = secrets.token_urlsafe(24), secrets.token_urlsafe(24)
        # A clean environment: only what Docker needs to be found and the
        # run's own values, so no variable of this shell (an image override,
        # a secret) reaches the file's interpolation.
        env = {k: v for k, v in os.environ.items() if k in ("PATH", "HOME", "DOCKER_HOST", "DOCKER_CONTEXT", "DOCKER_CONFIG")}
        env.update(GATEWAY_TEST_RUN_ID=run_id, GATEWAY_TEST_POSTGRES_PASSWORD=password,
                   GATEWAY_TEST_CLICKHOUSE_PASSWORD=clickhouse_password)
        # The harness's file (the trusted checkout), never the tree under
        # test's: what this machine's Docker starts is not the tree's to say.
        compose_file = self.harness / "deploy/validation/test-services/compose.yaml"
        project = self.name("services")
        config = json.loads(self.docker.text_env(["compose", "--project-name", project, "--file", str(compose_file),
                                                  "config", "--format", "json"], env))
        project_doc = pod_compose(config, holder)
        work = Path(tempfile.mkdtemp(prefix=f"{PREFIX}-services-"))
        self.services_dir = work
        (work / "compose.json").write_text(json.dumps(project_doc), encoding="utf-8")
        for service in project_doc["services"].values():
            image_ref = service["image"]
            if self.docker.call(["image", "inspect", image_ref], check=False).returncode:
                self.docker.call(["pull", "--quiet", image_ref])
        self.compose = (project, work / "compose.json")
        started = time.monotonic()
        up = self.docker.call(["compose", "--project-name", project, "--file", str(work / "compose.json"),
                               "up", "--detach", "--wait", "--wait-timeout", "120"], check=False, text=True)
        if up.returncode:
            raise SandboxError("the test services did not become healthy: " + (up.stderr or "").strip()[-400:])
        print(f"sandbox: test services up in {time.monotonic() - started:.0f} s (one loopback, no interface out)", flush=True)
        services = {
            "provider": "m7gtw isolated runner",
            "run_id": run_id,
            "env": {
                "GATEWAY_TEST_DATABASE_URL": f"postgres://gateway_test:{password}@127.0.0.1:5432/gateway_test?sslmode=disable",
                "GATEWAY_TEST_REDIS_URL": "redis://127.0.0.1:6379/0",
                "GATEWAY_TEST_MEMCACHED_ADDRESS": "127.0.0.1:11211",
                "GATEWAY_TEST_CLICKHOUSE_ADDRESS": "127.0.0.1:9000",
                "GATEWAY_TEST_CLICKHOUSE_USER": "gateway_test",
                "GATEWAY_TEST_CLICKHOUSE_PASSWORD": clickhouse_password,
                "GATEWAY_TEST_RUN_ID": run_id,
            },
        }
        self.services_file = work / "services.json"
        self.services_file.write_text(json.dumps(services), encoding="utf-8")
        self.services_file.chmod(0o644)
        return f"container:{holder}"

    def services_down(self):
        if self.compose:
            project, path = self.compose
            self.docker.call(["compose", "--project-name", project, "--file", str(path), "down", "--volumes",
                              "--timeout", "5"], check=False)
            self.compose = None
        if getattr(self, "services_dir", None):
            shutil.rmtree(self.services_dir, ignore_errors=True)
            self.services_dir = None

    # -------------------------------------------------- cleanup

    def cleanup(self):
        self.services_down()
        for container in reversed(self.containers):
            self.docker.call(["rm", "--force", container], check=False)
        self.containers.clear()
        for network in self.networks:
            self.docker.call(["network", "rm", network], check=False)
        self.networks.clear()
        left = self.docker.call(["ps", "--all", "--quiet", "--filter", f"name={PREFIX}-{self.id}-"], check=False,
                                text=True).stdout.split()
        if left:
            self.docker.call(["rm", "--force", *left], check=False)
        if self.fresh:
            self.docker.call(["volume", "rm", "--force", *(self.volumes[s] for s in sorted(self.fresh))], check=False)
        if self.own_volumes:
            self.docker.call(["volume", "rm", "--force", *self.own_volumes], check=False)
            self.own_volumes = []


# What a test service may hold after `compose config`, and nothing else: no
# capability, device, PID or IPC namespace, user, security option, env file,
# privilege or host mount reaches this machine's Docker.
SERVICE_KEYS = {"image", "pull_policy", "environment", "command", "entrypoint", "volumes", "mem_limit", "labels",
                "healthcheck", "stop_grace_period", "ulimits", "ports", "networks"}


def pod_compose(config, holder):
    """The test services' Compose project, moved into the holder's network
    namespace: no published port, no network of their own. Every image
    must be pinned by digest, as scripts/test_services.py requires, every
    key must be one SERVICE_KEYS names, and every volume a named one."""
    services = {}
    for name, service in config.get("services", {}).items():
        if name not in SERVICE_PORTS:
            raise SandboxError(f"unexpected test service {name!r}")
        if not PINNED.fullmatch(service.get("image", "")):
            raise SandboxError(f"test service {name} is not pinned by version and digest")
        unknown = sorted(set(service) - SERVICE_KEYS)
        if unknown:
            raise SandboxError(f"test service {name} asks for {', '.join(unknown)}, which the runner never grants")
        if any(v.get("type") != "volume" for v in service.get("volumes", [])):
            raise SandboxError(f"test service {name} asks for a host mount")
        if service.get("entrypoint") is not None:
            raise SandboxError(f"test service {name} replaces its image's entrypoint")
        moved = {k: v for k, v in service.items() if k not in ("ports", "networks", "network_mode")}
        moved["network_mode"] = f"container:{holder}"
        services[name] = moved
    if set(services) != set(SERVICE_PORTS):
        raise SandboxError("the test Compose file must hold exactly the four owned services")
    document = {"name": config.get("name"), "services": services}
    for volume, spec in (config.get("volumes") or {}).items():
        if spec and set(spec) - {"name", "labels"}:
            raise SandboxError(f"test volume {volume} asks for a driver or options")
        # Compose's own name for the project's volume, and no other: a name
        # could otherwise point at a volume of this machine (a runner's
        # source or cache volume) and mount it into a service.
        if (spec or {}).get("name", f"{config.get('name')}_{volume}") != f"{config.get('name')}_{volume}":
            raise SandboxError(f"test volume {volume} names another volume")
    if config.get("volumes"):
        document["volumes"] = config["volumes"]
    return document


def _text_env(self, args, env):
    result = subprocess.run([self.binary, *args], capture_output=True, text=True, env=env)
    if result.returncode:
        raise SandboxError(f"docker {' '.join(args[:3])} failed: {result.stderr.strip()[-400:]}")
    return result.stdout


Docker.text_env = _text_env


# ------------------------------------------------------------------ source

def snapshot_files(tree):
    """The working tree as a commit of it would hold: tracked files with
    their changes and untracked files Git does not ignore."""
    out = git("ls-files", "-z", "--cached", "--others", "--exclude-standard", cwd=tree).stdout
    names = {p for p in out.decode("utf-8", "surrogateescape").split("\0") if p}
    # A tracked file deleted in the working tree is not sent: the prepare
    # step removes it, as the commit would.
    return sorted(p for p in names if (tree / p).is_symlink() or (tree / p).is_file())


def sent_digests(tree, files):
    """{path: sha256} of the regular files sent: what a fixer's change is
    measured against, and what the host must still hold before it is
    overwritten."""
    out = {}
    for rel in files:
        path = tree / rel
        if path.is_file() and not path.is_symlink():
            out[rel] = hashlib.sha256(path.read_bytes()).hexdigest()
    return out


def known_commits(run):
    """The commits the source volume's repository already holds."""
    status, output = run.runner("state", ["sh", "-c", "git -C /src for-each-ref --format='%(objectname)' 2>/dev/null || true"],
                                network="none", quick_probe=False)
    return sorted(set(re.findall(r"\b[0-9a-f]{40}\b", output.decode(errors="replace"))))


def history_bundle(tree, names, known, out):
    """A bundle of what the volume lacks for these ref names (a bundle
    records only named tips); None when the volume has it all."""
    have = [sha for sha in known if git("cat-file", "-e", f"{sha}^{{commit}}", cwd=tree, check=False).returncode == 0]
    args = ["bundle", "create", str(out), *names] + (["--not", *have] if have else [])
    result = git(*args, cwd=tree, check=False, text=True)
    if result.returncode:
        if "empty bundle" in result.stderr:
            return None
        raise SandboxError("git bundle failed: " + result.stderr.strip()[-300:])
    return out


def source_stream(tree, meta, bundle):
    """The tar stream the prepare step reads: meta, the bundle, the files."""
    buffer = tempfile.TemporaryFile()
    with tarfile.open(fileobj=buffer, mode="w|", format=tarfile.PAX_FORMAT) as archive:
        data = json.dumps(meta).encode()
        info = tarfile.TarInfo(".sandbox/meta.json")
        info.size = len(data)
        archive.addfile(info, io.BytesIO(data))
        if bundle:
            archive.add(str(bundle), arcname=".sandbox/history.bundle")
        for rel in meta.get("files", []):
            archive.add(str(tree / rel), arcname=f"tree/{rel}", recursive=False)
    buffer.seek(0)
    return buffer


def prepare_tree(run, base):
    """The working tree under test at /src, with HEAD, the base and the
    tags, files changed or added since the last run written, files gone
    removed, ignored build output kept (node_modules, as a checkout keeps
    them)."""
    tree = run.tree
    refs = {"head": git_text("rev-parse", "HEAD", cwd=tree)}
    resolved = git("rev-parse", "--verify", "--quiet", f"{base}^{{commit}}", cwd=tree, check=False, text=True)
    if resolved.returncode:
        raise SandboxError(f"the base {base} does not resolve in {tree}; fetch it first")
    refs["base"] = resolved.stdout.strip()
    tags = {}
    for line in git_text("for-each-ref", "--format=%(refname:strip=2) %(objectname)", "refs/tags", cwd=tree).splitlines():
        name, sha = line.split()
        tags[name] = sha
    known = known_commits(run)
    with tempfile.TemporaryDirectory(prefix=f"{PREFIX}-bundle-") as work:
        bundle = history_bundle(tree, ["HEAD", base, *(f"refs/tags/{name}" for name in tags)], known,
                                Path(work) / "history.bundle")
        files = snapshot_files(tree)
        run.sent = sent_digests(tree, files)
        meta = {"mode": "sync", "head": refs["head"], "base": refs["base"], "base_name": base, "tags": tags, "files": files}
        names = ["HEAD", base, *(f"refs/tags/{name}" for name in tags)]

        def fresh_stream():
            """The same snapshot for an empty volume: the whole history."""
            with tempfile.TemporaryDirectory(prefix=f"{PREFIX}-bundle-") as scratch:
                return source_stream(tree, meta, history_bundle(tree, names, [], Path(scratch) / "history.bundle"))

        run.stream = fresh_stream
        started = time.monotonic()
        stream = source_stream(tree, meta, bundle)
        size = stream.seek(0, 2)
        stream.seek(0)
        status, _ = run.runner("prepare", ["python3", "-I", "/harness/prepare.py"], network="none", stdin=stream,
                               quick_probe=False, timeout=900)
    if status:
        raise SandboxError(f"preparing /src failed (exit {status}); log {run.log}")
    print(f"sandbox: /src holds {len(files)} files of {tree} (HEAD {refs['head'][:12]}, base {base} {refs['base'][:12]}, "
          f"{'history bundle sent' if bundle else 'history already there'}, {size // 1048576} MiB in "
          f"{time.monotonic() - started:.0f} s)", flush=True)
    return refs


def prepare_clone(run, clone):
    """A fresh clone of an exported public tree at /src (ci-local): nothing
    of an earlier run is kept, as on a hosted runner."""
    with tempfile.TemporaryDirectory(prefix=f"{PREFIX}-bundle-") as work:
        bundle = Path(work) / "history.bundle"
        git("bundle", "create", str(bundle), "HEAD", cwd=clone)
        meta = {"mode": "fresh", "head": git_text("rev-parse", "HEAD", cwd=clone)}
        stream = source_stream(clone, meta, bundle)
        status, _ = run.runner("prepare", ["python3", "-I", "/harness/prepare.py"], network="none", stdin=stream,
                               quick_probe=False, timeout=900)
    if status:
        raise SandboxError(f"preparing /src failed (exit {status}); log {run.log}")


# ------------------------------------------------------------------ locking

@contextlib.contextmanager
def exclusive(name="run.lock"):
    """One sandbox run at a time on this machine for runs that share the
    volumes; a command with volumes of its own alone (checks, kbdiff) takes
    none, wrangler its own."""
    if name is None:
        yield
        return
    handle = open(state_dir() / name, "w")
    try:
        try:
            fcntl.flock(handle, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except OSError:
            raise SandboxError("another sandbox run is using the volumes; wait for it") from None
        yield
    finally:
        handle.close()


@contextlib.contextmanager
def started(docker, tree, harness, cpus=None, clean=False, fresh=(), lock="run.lock"):
    with exclusive(lock):
        run = Run(docker, tree, harness, state_dir() / "logs", cpus=cpus, clean=clean, fresh=fresh)
        try:
            run.image_id, run.image_key = image(docker, tree, harness)
            run.image_drift = image_drift(tree, harness)
            run.ensure_volumes()
            yield run
        finally:
            run.cleanup()


# ------------------------------------------------------------------ commands

def semgrep_wanted(output):
    match = re.search(rb"^gate areas: (.*)$", output, re.M)
    if not match:
        return False
    areas = match.group(1).decode(errors="replace").split()
    return "all" in areas or "security" in areas


DEFERRED = b"Semgrep over both trees: deferred to the launcher"


def deferred_semgrep(output):
    return DEFERRED in output


def semgrep_required(mode, group):
    """release-local's whole gate and its security group always run Semgrep."""
    return mode == "release-local" and group in ("all", "security")


def semgrep_needed(mode, output):
    """Whether the launcher scans both trees after the gate: the gate said
    it deferred Semgrep (no Docker in the runner), or, for local, the change
    selects the security area."""
    return deferred_semgrep(output) or (mode == "local" and semgrep_wanted(output))


def run_semgrep(run, harness):
    """Semgrep over both trees. The trees are written by the harness's own
    scripts (mounted at /code) in a fresh copy of the snapshot, never in the
    /src the gate's tests ran in, and the private tree must hold exactly the
    files that were sent (run.sent); this launcher then scans them with the
    harness's semgrep-scan.py, whose container has no network."""
    volume = fresh_copy(run, "semgrep-src")
    status, _ = run.runner("semgrep-trees", ["python3", "-I", "-B", "/harness/semgrep_trees.py", "/src/.sandbox-out/semgrep"],
                           network="none", timeout=900, volumes={"src": volume}, caches=False,
                           env={"SANDBOX_SCRIPTS": "/code"}, image=run.proof_image(),
                           mounts=(f"type=bind,src={harness / 'scripts'},dst=/code,readonly",))
    if status:
        return status
    with tempfile.TemporaryDirectory(prefix=f"{PREFIX}-semgrep-") as work:
        work = Path(work)
        copy = run.docker.call(["run", "--rm", "--network", "none", "--user", USER, "--read-only", "--cap-drop", "ALL",
                                "--mount", f"type=volume,src={volume},dst={SOURCE},readonly",
                                run.proof_image(), "tar", "-C", "/src/.sandbox-out/semgrep", "-cf", "-", "."])
        with tarfile.open(fileobj=io.BytesIO(copy.stdout), mode="r:") as archive:
            archive.extractall(work / "trees", filter="data")
        # The snapshot's tree: "private" where an export builds a second,
        # public tree from it; alone, "public" (scripts/semgrep-gate.py).
        names = [name for name in ("private", "public") if (work / "trees" / name).is_dir()]
        if not names:
            print("sandbox: the runner wrote no tree for Semgrep", file=sys.stderr)
            return 1
        drift = tree_drift(work / "trees" / names[0], run.sent)
        if drift:
            print("sandbox: the private tree Semgrep would scan is not the snapshot that was sent: "
                  + ", ".join(drift[:10]), file=sys.stderr)
            return 1
        rules = Path(os.environ.get("SEMGREP_RULES") or Path.home() / ".cache/m7gtw-tooling/semgrep-rules")
        # A pass on identical inputs is reused: the trees as written,
        # the rules checkout, the scanner script and its lock (which pins the
        # image). The gate on a merge that changes nothing a branch's
        # passing run read then scans nothing again.
        key = semgrep_key(work / "trees", rules, harness)
        record = state_dir() / "semgrep-passes" / f"{key}.json" if key else None
        if record and record.is_file():
            try:
                earlier = json.loads(record.read_text(encoding="utf-8"))
                print(f"sandbox: Semgrep over both trees reused: the trees, the rules and the scanner equal those of "
                      f"the pass of run {earlier.get('run', '?')} at {earlier.get('time', '?')}", flush=True)
                return 0
            except (OSError, ValueError):
                pass
        failed = []
        for name in names:
            print(f"sandbox: Semgrep over the {name} tree", flush=True)
            result = subprocess.run([sys.executable, "-I", str(harness / "scripts/semgrep-scan.py"), "--rules", str(rules),
                                     "--source", str(work / "trees" / name), "--output", str(work / "out" / name),
                                     "--docker", run.docker.binary, "--pull", "never"])
            if result.returncode:
                failed.append(name)
        if failed:
            print(f"sandbox: Semgrep failed on the {' and '.join(failed)} tree", file=sys.stderr)
            return 1
        if record:
            record.parent.mkdir(parents=True, exist_ok=True)
            record.write_text(json.dumps({"key": key, "run": run.id,
                                          "time": time.strftime("%Y-%m-%dT%H:%M:%S%z")}) + "\n", encoding="utf-8")
    return 0


def semgrep_key(trees, rules, harness):
    """The content hash of what a Semgrep pass depends on, or None when the
    rules checkout is missing (the scan then fails closed by itself): every
    file of both trees and of the rules checkout (its .git left out), by path
    and bytes, and the harness's scanner script and its lock."""
    if not Path(rules).is_dir():
        return None
    digest = hashlib.sha256()
    for base in (Path(trees), Path(rules)):
        for path in sorted(p for p in base.rglob("*") if p.is_file() and not p.is_symlink()
                           and ".git" not in p.relative_to(base).parts):
            digest.update(path.relative_to(base).as_posix().encode() + b"\0"
                          + hashlib.sha256(path.read_bytes()).digest())
        digest.update(b"\1")
    for rel in ("scripts/semgrep-scan.py", "scripts/ci-tools.lock.json"):
        digest.update(rel.encode() + b"\0" + hashlib.sha256((Path(harness) / rel).read_bytes()).digest())
    return digest.hexdigest()


def tree_drift(private, sent):
    """How a written private tree differs from the files sent: a file it
    holds that was not sent, holds with other bytes, or lacks."""
    drift, seen = [], set()
    for path in sorted(p for p in Path(private).rglob("*") if p.is_file() and not p.is_symlink()):
        rel = path.relative_to(private).as_posix()
        seen.add(rel)
        if sent.get(rel) != hashlib.sha256(path.read_bytes()).hexdigest():
            drift.append(f"{rel} differs")
    drift += [f"{rel} missing" for rel in sorted(set(sent) - seen)]
    return drift


def verify_modules(run, tree):
    """go mod verify on the harness-only image: the module cache (filled by
    the fetch phase, read-only here) against the tree's go.mod and go.sum,
    with no network and no toolchain download. Before a release-local gate,
    so the module source its Go tests compile is the one go.sum names. The
    files are read here without following a link, and must be the ones the
    snapshot sent (run.sent): what the gate then builds with."""
    texts = {}
    for name in ("go.mod", "go.sum"):
        data = read_tree_file(tree, name)
        if run.sent.get(name) != hashlib.sha256(data).hexdigest():
            raise SandboxError(f"{name} changed since the snapshot was sent; not verified")
        texts[name] = data.decode("utf-8")
    stdin = tar_texts(texts)
    status, _ = run.runner("modules", ["sh", "-c", "mkdir -p /tmp/m && cd /tmp/m && tar -x && go mod verify"],
                           network="none", stdin=stdin, timeout=900, volumes={"src": run.own_volume("modules")},
                           caches=False, image=run.proof_image(),
                           env={"GOMODCACHE": CACHES["gomod"], "GOFLAGS": "-mod=mod", "GOWORK": "off",
                                "GOPROXY": "off", "GOTOOLCHAIN": "local"},
                           mounts=(f"type=volume,src={run.volumes['gomod']},dst={CACHES['gomod']},readonly",))
    if status:
        raise SandboxError(f"go mod verify failed on the module cache (exit {status}); log {run.log}")


def fresh_copy(run, suffix):
    """A volume of this run alone holding the snapshot that was sent, and
    nothing a test wrote: what a phase after the tests reads instead of
    /src."""
    volume = run.own_volume(suffix)
    # The harness-only image writes it: the runner's image, which the tree's
    # locks build, never touches what this machine then trusts.
    status, _ = run.runner(f"{suffix}-prepare", ["python3", "-I", "/harness/prepare.py"], network="none",
                           stdin=run.stream(), quick_probe=False, timeout=900, volumes={"src": volume}, caches=False,
                           image=run.proof_image())
    if status:
        raise SandboxError(f"preparing a fresh copy of the tree failed (exit {status}); log {run.log}")
    return volume


class FixError(SandboxError):
    pass


# What each fixer of scripts/gate_fix.py may write (globs: `*` inside one
# directory, `**` across). A change outside them never comes back. Held here,
# on the host's side, not read from the tree under test;
# scripts/test_host_isolation.py keeps the names equal to gate_fix.py's.
FIXER_WRITES = {
    "parameter snapshot": ("web/src/parameterCatalog.generated.json",),
    "timeout codemod": ("internal/gateway/**.go", "internal/store/**.go", "ee/**.go"),
    "timeout baseline": ("scripts/timeout-baseline.txt",),
    "sleep budget": ("scripts/test-sleep-budget.json",),
    "design tokens": ("design-tokens/**.css", "web/src/**.css", "site/**.css", "docs-site/src/**.css",
                      "docs/**.md", "docs-site/src/**.md"),
    "performance page": ("docs/**.md", "docs/**.json"),
    "feature flag reference": ("docs/**.md", "docs/**.json"),
    "analytics store benchmark page": ("docs/benchmarks/**.md",),
    "gateway store benchmark page": ("docs/benchmarks/**.md",),
    "docs site copies": ("docs-site/src/**.md", "docs-site/src/**.mdx", "docs-site/src/**.json"),
    "changelog twins": ("CHANGELOG.md", "scripts/public-export/CHANGELOG.md"),
    "gofmt": ("cmd/**.go", "internal/**.go", "api/**.go", "web/**.go", "scripts/**.go"),
    "prettier": ("web/src/**.ts", "web/src/**.tsx", "web/src/**.css", "web/src/**.json",
                 "web/tests/**.mjs", "web/tests/**.ts", "web/tests/**.json"),
}
# What an agent on this machine loads from a worktree, by any of the names
# the agents in use read: instructions, commands, skills, rules, settings.
# Never written back, never offered as a patch, whatever --writes says.
AGENT_FILES = (".claude/**", "**/.claude/**", "CLAUDE.md", "**/CLAUDE.md", "CLAUDE.local.md", "**/CLAUDE.local.md",
               "AGENTS.md", "**/AGENTS.md", "AGENT.md", "**/AGENT.md", "GEMINI.md", "**/GEMINI.md",
               "SKILL.md", "**/SKILL.md", "skills/**", "**/skills/**", ".agents/**", "**/.agents/**",
               ".codex/**", ".cursor/**", ".junie/**", ".windsurf/**", ".clinerules*", "**/.clinerules*",
               ".kiro/**", ".mcp.json", "**/.mcp.json", "OPERATIONS.md", "tasks.md",
               "AGENTS.override.md", "**/AGENTS.override.md", ".gemini/**", "**/.gemini/**", ".cursorrules",
               "**/.cursorrules", ".windsurfrules", "**/.windsurfrules", ".roo/**", "**/.roo/**", ".continue/**",
               "**/.continue/**", "mise.toml", "**/mise.toml", ".mise.toml", "**/.mise.toml", "lefthook.yml",
               "**/lefthook.yml", "lefthook.yaml", "**/lefthook.yaml")
# What this machine executes or trusts, or an editor runs: never written
# from the runner, never offered as a patch. Matched without regard to case
# (APFS ignores it), as AGENT_FILES. The harness's host allowlist is added.
NEVER_WRITTEN = (".githooks/**", ".github/**", "scripts/ci-local/**", "scripts/**.py", "scripts/**.sh",
                 "**.mjs", "**.js", "**.cjs", ".env*", "**/.env*", ".gitattributes", "**/.gitattributes",
                 ".gitmodules", ".gitignore", "**/.gitignore", ".vscode/**", ".idea/**", ".zed/**",
                 ".devcontainer/**", *AGENT_FILES)
# The formatters whose output comes back when a clean second container
# reproduces it byte for byte from this machine's original (prove_formats):
# the paths gate_fix.py gives each.
FORMATTERS = {"gofmt": ("cmd/**.go", "internal/**.go", "api/**.go", "web/**.go", "scripts/**.go"),
              "prettier": ("web/src/**.ts", "web/src/**.tsx", "web/src/**.css", "web/src/**.json",
                           "web/tests/**.mjs", "web/tests/**.ts", "web/tests/**.json")}


def glob_regex(glob, fold=False):
    out, i = [], 0
    while i < len(glob):
        if glob.startswith("**", i):
            out.append(".*")
            i += 2
        elif glob[i] == "*":
            out.append("[^/]*")
            i += 1
        else:
            out.append(re.escape(glob[i]))
            i += 1
    return re.compile("".join(out) + r"\Z", re.IGNORECASE if fold else 0)


def matches(name, globs, fold=False):
    return any(glob_regex(g, fold).match(name) for g in globs)


def host_paths(harness):
    """The paths scripts/host-allowlist.txt names (of the harness: the
    trusted copy, not the tree under test)."""
    listed = Path(harness) / "scripts/host-allowlist.txt"
    if not listed.is_file():
        return set()
    return {line.split()[0] for line in listed.read_text(encoding="utf-8").splitlines()
            if line.strip() and not line.startswith("#") and "/" in line.split()[0]}


# What prettier would read as configuration or a project manifest: never a
# proof's input, so nothing of the tree can configure the formatter.
NOT_FORMATTED = re.compile(r"(^|/)(\.[^/]*|package(-lock)?\.json|prettier\.config\.[^/]*|tsconfig[^/]*\.json)$")


def formatter_of(name):
    if NOT_FORMATTED.search(name):
        return None
    for formatter, globs in FORMATTERS.items():
        if matches(name, globs):
            return formatter
    return None


def verdict(name, old, new, harness=None, writes=None):
    """What happens to one changed file: "apply" (written now), "prove"
    (written when a clean second container reproduces it from the original,
    else a patch), "patch" (left for a person to read and apply) or
    "refuse" (shown, never offered).

    - Never: NEVER_WRITTEN (agents' files included) or the host allowlist,
      in any case, before anything else, --writes included.
    - `run --writes`: the declared paths come back as they are; the person
      named them for that command.
    - A fixer's path: a formatter's change of an existing file is proven;
      any other change is a patch; a path no fixer declares is refused."""
    denied = matches(name, NEVER_WRITTEN, fold=True)
    if harness:
        denied = denied or name.casefold() in {p.casefold() for p in host_paths(harness)}
    if denied:
        return "refuse"
    if writes is not None:
        return "apply" if matches(name, writes) else "refuse"
    if not matches(name, [g for globs in FIXER_WRITES.values() for g in globs]):
        return "refuse"
    if old is not None and formatter_of(name):
        return "prove"
    return "patch"


def git_dirs(tree):
    out = set()
    for flag in ("--absolute-git-dir", "--git-common-dir"):
        value = git("rev-parse", "--path-format=absolute", flag, cwd=tree, check=False, text=True).stdout.strip()
        if value:
            out.add(Path(value).resolve())
    return out


class Deceptive:
    """Characters no runner-supplied path may hold, by Unicode category, not
    by a list: controls (Cc: C0 and C1), formats (Cf: the bidirectional
    marks and isolates, U+061C, zero-width spaces and joiners, U+2060-2064,
    U+180E, the BOM), line and paragraph separators (Zl, Zp), private use
    and surrogates (Co, Cs): what makes a name or a patch read as something
    other than it is."""
    CATEGORIES = frozenset({"Cc", "Cf", "Zl", "Zp", "Co", "Cs"})

    def search(self, text):
        return next((c for c in text if unicodedata.category(c) in self.CATEGORIES), None)


DECEPTIVE = Deceptive()


def path_problem(tree, name, dirs):
    """Why a member's path may not be written, or None. The checks hold on
    a case-insensitive file system: every component must match the working
    tree's own spelling, and none may be `.git` in any case."""
    if DECEPTIVE.search(name):
        return "a control, bidirectional or zero-width character in the name"
    parts = name.split("/")
    if (not name or name.startswith("/") or "\\" in name or any(p in ("", ".", "..") for p in parts)
            or posixpath.normpath(name) != name):
        return "not a plain path inside the tree"
    if any(p.casefold() == ".git" or p.casefold().startswith(".sandbox") for p in parts):
        return "inside Git's own files"
    current = tree
    for index, part in enumerate(parts):
        try:
            entries = os.listdir(current)
        except OSError:
            return "its directory cannot be read"
        if part not in entries and any(e.casefold() == part.casefold() for e in entries):
            return "spelled in another case than the working tree's file"
        current = current / part
        last = index == len(parts) - 1
        if current.is_symlink():
            return "a symlink on the way in the working tree"
        if not current.exists():
            break  # the rest is new: nothing on the host to spell or follow
        if not last and not current.is_dir():
            return "a parent is not a directory in the working tree"
        if last and not current.is_file():
            return "not a file in the working tree"
    resolved = (tree / name).resolve()
    if any(resolved == d or d in resolved.parents for d in dirs):
        return "inside Git's own files"
    return None


def literal_git(*args, cwd):
    """git with pathspecs taken literally (a member named `*` or `:(glob)`
    is a file name, never a pattern)."""
    return subprocess.run(["git", *GIT_SAFE, *args], cwd=cwd, capture_output=True,
                          env=dict(os.environ, GIT_LITERAL_PATHSPECS="1"))


def digest_of(path):
    return hashlib.sha256(path.read_bytes()).hexdigest() if path.is_file() and not path.is_symlink() else None


class Outcome:
    def __init__(self):
        self.written, self.patch, self.refused = [], [], []


def apply_fixes(tree, archive_bytes, sent, harness=None, writes=None, prove=None):
    """Bring the runner's changes (fixes.py's archive) back to the working
    tree. Every member is checked first, and one refused member refuses
    all: a regular file whose path is plain, inside the tree, spelled as the
    tree spells it, not Git's own (in any case, nor resolving into the Git
    directories), with no symlink or file on its way; tracked, or new and
    not ignored; unchanged on the host since it was sent, or new and absent.

    Then each file gets its verdict(): "prove" ones go to prove (a
    callable taking [(name, original, changed)] and returning the names a
    clean second container reproduced byte for byte; without it none is)
    and become "apply" or "patch"; "apply" ones are written (staged next
    to their targets, each target checked again just before its rename, the
    originals kept until every rename is done and put back on a failure;
    the mode is never copied: an existing file keeps the host's, a new one
    is 0644); "patch" ones are left for a person (Outcome.patch); "refuse"
    ones are only shown. Returns the Outcome; FixError when a check fails."""
    tree = Path(tree).resolve()
    dirs = git_dirs(tree)
    outcome, problems, plan = Outcome(), [], []
    try:
        archive = tarfile.open(fileobj=io.BytesIO(archive_bytes), mode="r:")
    except tarfile.TarError as error:
        raise FixError(f"the runner's archive cannot be read: {error}") from None
    with archive:
        deleted, seen = [], set()
        for member in archive.getmembers():
            name = member.name
            if name in seen:
                problems.append(f"{printable(name)}: twice in the archive")
                continue
            seen.add(name)
            if name == ".sandbox/deleted":
                deleted = archive.extractfile(member).read().decode(errors="replace").split()
                continue
            if not member.isreg():
                problems.append(f"{name}: not a regular file")
                continue
            why = path_problem(tree, name, dirs)
            if why:
                problems.append(f"{name}: {why}")
                continue
            target = tree / name
            tracked = literal_git("ls-files", "--error-unmatch", "--", name, cwd=tree).returncode == 0
            # check-ignore takes paths, not pathspecs: no literal switch.
            ignored = git("check-ignore", "-q", "--no-index", "--", name, cwd=tree, check=False).returncode == 0
            if not tracked and ignored:
                problems.append(f"{name}: ignored by Git")
                continue
            if name in sent:
                if digest_of(target) != sent[name]:
                    problems.append(f"{name}: changed in the working tree while the runner worked")
                    continue
            elif target.exists() or target.is_symlink():
                problems.append(f"{name}: appeared in the working tree while the runner worked")
                continue
            data = archive.extractfile(member).read()
            old = target.read_bytes() if name in sent else None
            plan.append((name, target, old, data, verdict(name, old, data, harness, writes)))
    if problems:
        raise FixError("the fixers' changes were not copied back: " + "; ".join(problems))
    candidates = [(name, old, data) for name, _target, old, data, kind in plan if kind == "prove"]
    proven = set(prove(candidates)) if candidates and prove else set()
    plan = [(name, target, old, data,
             ("apply" if (name, hashlib.sha256(data).hexdigest()) in proven else "patch") if kind == "prove" else kind)
            for name, target, old, data, kind in plan]
    for name, target, old, data, kind in plan:
        if kind == "patch":
            outcome.patch.append((name, old, data))
        elif kind == "refuse":
            outcome.refused.append((name, old, data))
    write_atomically(tree, [(name, target, data) for name, target, _old, data, kind in plan if kind == "apply"],
                     sent, outcome)
    for name in deleted:
        print(f"sandbox: {printable(name)} is gone in the runner; not deleted here", file=sys.stderr)
    return outcome


def write_atomically(tree, items, sent, outcome):
    staged, made, backups, done = [], [], {}, []
    try:
        for name, target, data in items:
            missing = []
            parent = target.parent
            while not parent.exists():
                missing.append(parent)
                parent = parent.parent
            for folder in reversed(missing):
                folder.mkdir()
                made.append(folder)
            mode = (target.stat().st_mode & 0o777) if target.exists() else 0o644
            handle, temporary = tempfile.mkstemp(dir=target.parent, prefix=".sandbox-fix-")
            staged.append((Path(temporary), target, name))
            with os.fdopen(handle, "wb") as out:
                out.write(data)
            os.chmod(temporary, mode)
            if target.exists():
                handle, backup = tempfile.mkstemp(dir=target.parent, prefix=".sandbox-keep-")
                os.close(handle)
                shutil.copy2(target, backup)
                backups[name] = Path(backup)
        for temporary, target, name in staged:
            # Checked again right before its rename: an edit made since
            # the first check is never overwritten.
            if digest_of(target) != sent.get(name) or (name not in sent and (target.exists() or target.is_symlink())):
                raise FixError(f"{name} changed in the working tree while the fixes were being written")
            os.replace(temporary, target)
            done.append((name, target))
    except (OSError, FixError) as error:
        for name, target in done:
            with contextlib.suppress(OSError):
                if name in backups:
                    os.replace(backups.pop(name), target)
                else:
                    target.unlink()
        for temporary, _target, _name in staged:
            with contextlib.suppress(OSError):
                temporary.unlink()
        for backup in backups.values():
            with contextlib.suppress(OSError):
                backup.unlink()
        for folder in reversed(made):
            with contextlib.suppress(OSError):
                folder.rmdir()
        raise FixError(f"writing the fixers' changes failed ({error}); nothing was written") from None
    for backup in backups.values():
        with contextlib.suppress(OSError):
            backup.unlink()
    outcome.written = [name for name, _target in done]


def unified(name, old, new):
    """A patch git apply reads: a/ and b/ paths, /dev/null for a new file."""
    import difflib
    before = (old or b"").decode("utf-8", "replace").splitlines(keepends=True)
    after = new.decode("utf-8", "replace").splitlines(keepends=True)
    lines = []
    for line in difflib.unified_diff(before, after, "/dev/null" if old is None else f"a/{name}", f"b/{name}"):
        lines.append(line if line.endswith("\n") else line + "\n\\ No newline at end of file\n")
    header = f"diff --git a/{name} b/{name}\n" + ("new file mode 100644\n" if old is None else "")
    return header + "".join(lines)


def report(outcome, run_id):
    """Print what came back, what waits for a person and what was refused;
    returns 0 only when everything came back."""
    for name in outcome.written:
        print(f"sandbox: wrote {printable(name)}")
    print(f"sandbox: {len(outcome.written)} file(s) copied back from the runner")
    status = 0
    if outcome.patch:
        folder = state_dir() / "patches"
        folder.mkdir(exist_ok=True)
        path = folder / f"{run_id}.patch"
        path.write_text("".join(unified(name, old, new) for name, old, new in outcome.patch), encoding="utf-8")
        print(f"sandbox: {len(outcome.patch)} change(s) wait for a person: read {path}, then `git apply {path}` "
              "to accept them; an agent never applies it (" + printable(", ".join(name for name, _o, _n in outcome.patch))
              + ")", file=sys.stderr)
        deceptive = [name for name, old, new in outcome.patch if DECEPTIVE.search((new or b"").decode("utf-8", "replace")
                                                                                   .replace("\n", "").replace("\t", ""))]
        if deceptive:
            print("sandbox: WARNING: bidirectional, zero-width or control characters in the patch of "
                  + printable(", ".join(deceptive)) + ": what it shows may not be what it does", file=sys.stderr)
        status = 1
    for name, old, new in outcome.refused:
        sys.stderr.write(printable(unified(name, old, new)[:20000]))
    if outcome.refused:
        print("sandbox: refused, never written (a file this machine runs or loads, or no fixer's): "
              + printable(", ".join(name for name, _o, _n in outcome.refused)), file=sys.stderr)
        status = 1
    return status


# The proof's container: the originals come in on stdin under tree/, the
# harness's formatter config under config/ (outside the tree: nothing of the
# tree can be a config prettier finds), each formatter runs over its list,
# the results go out on stdout. No /src, no network, no cache a test wrote,
# on the harness-only proof image.
PROOF_SCRIPT = """set -eu
mkdir -p /tmp/v && cd /tmp/v && tar -x
if [ -s gofmt.list ]; then
  while IFS= read -r file; do gofmt -w "tree/$file"; done < gofmt.list
fi
if [ -s prettier.list ]; then
  set --
  while IFS= read -r file; do set -- "$@" "tree/$file"; done < prettier.list
  node /fmt/node_modules/prettier/bin/prettier.cjs --write --no-editorconfig --log-level warn \\
    --config /tmp/v/config/.prettierrc.json --ignore-path /tmp/v/config/.prettierignore "$@" 1>&2
fi
tar -C tree -cf - .
"""
PRETTIER_CONFIG = {"web/.prettierrc.json": ".prettierrc.json", "web/.prettierignore": ".prettierignore"}
# The most a proof may print back, and how long it may take.
PROOF_LIMIT = 64 * 1024 * 1024
PROOF_TIMEOUT = 600


def install_alone(run, harness, package, lock_path):
    """The package, alone, from the harness's lock (package_alone), into a
    volume of this run only, with the proof image's npm, by a fetch phase
    that runs no tree code (install scripts off, no user config). Nothing
    of it outlives the run, so nothing an earlier run left is ever trusted.
    Returns the volume."""
    manifest, lock = package_alone(json.loads((Path(harness) / lock_path).read_text(encoding="utf-8")), package)
    volume = run.own_volume(f"{package}-alone")
    run.open_fetch_network()
    install = ("tar -x -C /src && npm --prefix /src ci --ignore-scripts --userconfig=/dev/null --no-audit --no-fund --no-update-notifier "
               "--loglevel=error --cache /tmp/.npm-install")
    try:
        status, _ = run.runner(f"{package}-install", ["sh", "-c", install], network="fetch", env=proxy_env(),
                               stdin=tar_texts({"package.json": manifest, "package-lock.json": lock}), timeout=900,
                               volumes={"src": volume}, caches=False, image=run.proof_image())
    finally:
        run.close_fetch_network()
    if status:
        raise SandboxError(f"installing the pinned {package} failed (exit {status}); log {run.log}")
    return volume


def proof_input(harness, items):
    """The proof container's stdin: each original under tree/, the harness's
    formatter config under config/, and one list per formatter (paths from
    the tree's root)."""
    lists = {"gofmt": [], "prettier": []}
    files = {}
    for name, old, _new in items:
        formatter = formatter_of(name)
        if formatter is None or old is None:
            continue
        files[f"tree/{name}"] = old
        lists[formatter].append(name)
    if lists["prettier"]:
        for rel, name in PRETTIER_CONFIG.items():
            source = Path(harness) / rel
            files[f"config/{name}"] = source.read_bytes() if source.is_file() else b"{}" if name.endswith(".json") else b""
    for formatter, names in lists.items():
        files[f"{formatter}.list"] = ("\n".join(names) + "\n" if names else "").encode()
    buffer = io.BytesIO()
    with tarfile.open(fileobj=buffer, mode="w") as archive:
        for name, data in files.items():
            info = tarfile.TarInfo(name)
            info.size = len(data)
            info.mode = 0o644
            archive.addfile(info, io.BytesIO(data))
    return buffer.getvalue(), lists


def proven_names(items, output):
    """The (name, sha256 of the changed bytes) pairs whose proof output
    equals the runner's file, byte for byte."""
    proven = set()
    try:
        archive = tarfile.open(fileobj=io.BytesIO(output), mode="r:")
    except tarfile.TarError:
        return proven
    with archive:
        produced = {}
        for member in archive.getmembers():
            if member.isreg():
                produced[posixpath.normpath(member.name)] = archive.extractfile(member).read()
    for name, old, new in items:
        if old is not None and produced.get(name) == new:
            proven.add((name, hashlib.sha256(new).hexdigest()))
    return proven


def proof_args(run, harness, prettier_volume):
    """The docker arguments of the proof container."""
    volume = run.own_volume("proof")
    mounts = (f"type=volume,src={prettier_volume},dst=/fmt,readonly",) if prettier_volume else ()
    image = run.proof_image()
    args = runner_args(run.name("proof"), image, harness, "none", volumes={"src": volume}, caches=False,
                       src_readonly=True, mounts=mounts, workdir="/tmp")
    at = args.index(image)
    args[at:at] = ["--interactive"]
    return args


def bounded_run(command, stdin, limit, timeout):
    """Run command with stdin; (status, stdout, stderr's last 64 KiB), the
    status "timeout" or "too-large" when it runs past timeout seconds or
    prints more than limit bytes (it is killed then, and its output is never
    held whole)."""
    # A session of its own: the kill reaches every process that holds the
    # pipes, not only the first.
    process = subprocess.Popen(command, stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                               start_new_session=True)
    verdict, err = [], bytearray()

    def kill():
        try:
            os.killpg(process.pid, signal.SIGKILL)
        except OSError:
            pass

    def feed():
        try:
            process.stdin.write(stdin)
        except (BrokenPipeError, OSError):
            pass
        finally:
            try:
                process.stdin.close()
            except OSError:
                pass

    def drain():
        for chunk in iter(lambda: process.stderr.read(65536), b""):
            err.extend(chunk)
            del err[:-65536]

    def expire():
        verdict.append("timeout")
        kill()

    threads = [threading.Thread(target=feed, daemon=True), threading.Thread(target=drain, daemon=True)]
    for thread in threads:
        thread.start()
    timer = threading.Timer(timeout, expire)
    timer.start()
    out = bytearray()
    try:
        while True:
            chunk = process.stdout.read(min(1 << 20, limit + 1 - len(out)))
            if not chunk:
                break
            out.extend(chunk)
            if len(out) > limit:
                verdict.append("too-large")
                kill()
                break
        process.wait()
    finally:
        timer.cancel()
        for thread in threads:
            thread.join(timeout=5)
    if verdict:
        return verdict[0], b"", bytes(err)
    return process.returncode, bytes(out), bytes(err)


def prove_formats(run, harness, items):
    """A formatter's change is proven when a second, clean container, on the
    harness-only proof image, given only this machine's original bytes and
    the formatter the harness pins (gofmt of that image's Go; prettier alone
    from the harness's web lock, installed for this run only; its config the
    harness's, passed by path, never searched for), produces the runner's
    file byte for byte. Returns the proven (name, sha256) pairs; any failure,
    timeout or oversized answer proves nothing."""
    stdin, lists = proof_input(harness, items)
    if not lists["gofmt"] and not lists["prettier"]:
        return set()
    prettier = install_alone(run, harness, "prettier", "web/package-lock.json") if lists["prettier"] else None
    args = proof_args(run, harness, prettier)
    status, out, err = bounded_run([run.docker.binary, *args, "sh", "/harness/runner.sh", "--probe", "--", "sh", "-c",
                                    PROOF_SCRIPT], stdin, PROOF_LIMIT, PROOF_TIMEOUT)
    if status in ("timeout", "too-large"):
        run.docker.call(["rm", "--force", run.name("proof")], check=False)
        print(f"sandbox: the proof {'timed out' if status == 'timeout' else 'printed more than the cap'}; "
              "nothing proven", file=sys.stderr)
        return set()
    if status:
        sys.stderr.write(printable(err.decode("utf-8", "replace"))[-4000:])
        return set()
    proven = proven_names(items, out)
    print(f"sandbox: {len(proven)} of {len(items)} formatter change(s) reproduced by a clean container")
    return proven


def copy_back(run, tree, writes=None):
    """Collect the files the runner's command changed (fixes.py) and bring
    them back (apply_fixes, report). Returns 0, or 1 when something was not
    written."""
    collected, _ = run.runner("fixes", ["python3", "-I", "/harness/fixes.py"], network="none",
                              stdin=json.dumps(run.sent).encode(), quick_probe=False, timeout=600)
    if collected:
        print("sandbox: collecting the changed files failed", file=sys.stderr)
        return 1
    try:
        outcome = apply_fixes(tree, copy_out(run, ".sandbox-out/fixes.tar"), run.sent, run.harness, writes,
                              prove=lambda items: prove_formats(run, run.harness, items))
    except FixError as error:
        print(f"sandbox: {printable(str(error))}", file=sys.stderr)
        return 1
    return report(outcome, run.id)


def command_run(args, docker, tree, harness):
    """One command of the repository in the runner, with no network after
    the fetch phase (the test services with --postgres), and the files it
    changed copied back: a release step that writes a baseline, a post or
    a record runs here instead of on this machine (AGENTS.md rule 15)."""
    if not args.command_line:
        raise SandboxError("run needs a command after --")

    lists, env = private_lists(tree)
    with started(docker, tree, harness, args.cpus, fresh=FRESH_VOLUMES) as run:
        prepare_tree(run, args.base)
        run.fetch("tree")
        network = run.services_up() if args.postgres else "none"
        status, _ = run.runner("run", ["sh", "-c", 'export OPENAPI_PYTHON="$HOME/.cache/m7gtw-tooling/openapi/bin/python"; exec "$@"',
                                       "run", *args.command_line], network=network, env=env, timeout=14400,
                               services=args.postgres, mounts=lists)
        copied = copy_back(run, tree, args.writes or [])
        return 1 if status or copied else 0


# The most a copy-back archive may hold: far above what the fixers write,
# far below what would fill this machine's disk.
FIXES_LIMIT = 64 * 1024 * 1024


def copy_out(run, path, limit=FIXES_LIMIT):
    """The bytes of one file of the source volume, read by a container with
    no network that mounts the volume read-only; refused past limit."""
    copy = run.docker.call(["run", "--rm", "--network", "none", "--user", USER, "--read-only", "--cap-drop", "ALL",
                            "--mount", f"type=volume,src={run.volumes['src']},dst={SOURCE},readonly",
                            run.image_id, "head", "-c", str(limit + 1), f"{SOURCE}/{path}"])
    if len(copy.stdout) > limit:
        raise FixError(f"{path} is larger than {limit // 1048576} MiB; nothing was copied back")
    return copy.stdout


LISTS_DIR = "/run/m7gtw/lists"


def private_lists(tree):
    """(mounts, env) that give a gate or run container the private lists:
    the main checkout's ignored files, bind-mounted read-only one by one and
    named by PRIVATE_DATA_FILE and NEUTRAL_NAMES_FILE, never put on a
    command line or in a variable (docker's argument vector is visible to
    every process). Missing lists are left out (the checks then say so; the
    public export's refuses)."""
    mounts, env = [], {}
    main = main_checkout()
    for variable, rel in PRIVATE_LISTS.items():
        source = main / rel
        if source.is_file() and not source.is_symlink():
            target = f"{LISTS_DIR}/{Path(rel).name}"
            mounts.append(f"type=bind,src={source},dst={target},readonly")
            env[variable] = target
    return tuple(mounts), env


def gate_env(args, environ=None):
    """What the runner's gate reads from the launcher's call: the base, the
    group and shard of a release-local run, a rerun."""
    environ = os.environ if environ is None else environ
    env = {"GATEWAY_GATE_BASE": "origin/main", "SANDBOX_GATE_MODE": args.mode,
           "GATEWAY_GATE_POSTGRES": "1" if args.postgres else "",
           "GATEWAY_GATE_RERUN": "1" if (args.rerun or getattr(args, "clean", False) or args.mode == "release-local"
                                         or environ.get("GATEWAY_GATE_RERUN")) else "",
           "GATEWAY_GATE_RECORDS": CACHES["records"],
           # No Docker socket here: the gate defers what needs one (Semgrep's
           # container) to this launcher.
           "GATEWAY_GATE_NO_DOCKER": "1"}
    for name in ("GATEWAY_GATE_GROUP", "GATEWAY_GATE_SHARD"):
        if environ.get(name):
            if args.mode != "release-local":
                raise SandboxError(f"{name} splits only release-local")
            env[name] = environ[name]
    return env


def command_gate(args, docker, tree, harness):
    """A gate mode in the runner (GATE_MODES): local, the changed gate's
    affected unit tests and private-only checks (the PostgreSQL stage with
    --postgres); pre and fix, whose file changes come back to the working
    tree; changed, fast and release-local with the test services."""
    if args.mode not in GATE_MODES:
        raise SandboxError(f"gate --mode must be one of {', '.join(GATE_MODES)}")
    env = gate_env(args)
    lists, lists_env = private_lists(tree)
    env.update(lists_env)
    # --clean: every volume of its own, the module and npm caches included
    # (a cold run, as on a new machine), nothing reused.
    with started(docker, tree, harness, args.cpus, clean=args.clean,
                 fresh=FRESH_VOLUMES if args.mode in FRESH_MODES else ()) as run:
        if run.image_drift and args.mode == "release-local":
            # A release's evidence runs the tree's own pinned tools.
            raise SandboxError("this tree changes the runner image's inputs (" + ", ".join(map(printable, run.image_drift))
                               + "); a release-local run needs them merged on the main checkout first")
        timings = {}
        t0 = time.monotonic()
        prepare_tree(run, args.base)
        timings["prepare"] = time.monotonic() - t0
        t0 = time.monotonic()
        run.fetch("tree")
        timings["fetch"] = time.monotonic() - t0
        group = env.get("GATEWAY_GATE_GROUP", "all")
        mounts = lists
        if args.mode == "release-local":
            verify_modules(run, tree)
        if args.mode == "release-local" and group in ("all", "security"):
            t0 = time.monotonic()
            publication = f"local-{run.id}-{time.strftime('%Y%m%d%H%M%S', time.gmtime())}"
            env["GATEWAY_GATE_SECURITY_BUNDLE"] = run.capture(publication)
            mounts = (*lists, f"type=volume,src={run.bundle_volume},dst=/bundle,readonly")
            timings["capture"] = time.monotonic() - t0
        services = args.mode in SERVICE_MODES or args.postgres
        network = run.services_up() if services else "none"
        t0 = time.monotonic()
        status, output = run.runner("gate", ["sh", "/harness/gate.sh"], network=network, env=env, timeout=14400,
                                    services=services, mounts=mounts)
        timings["gate"] = time.monotonic() - t0
        if status == 0 and semgrep_required(args.mode, group) and not deferred_semgrep(output):
            # A release's security group always scans both trees: a gate
            # that did not hand the scan over skipped it.
            print("sandbox: the release-local gate did not defer Semgrep to the launcher; the scan cannot be skipped",
                  file=sys.stderr)
            status = 1
        if status == 0 and semgrep_needed(args.mode, output):
            t0 = time.monotonic()
            status = run_semgrep(run, harness)
            timings["semgrep"] = time.monotonic() - t0
        if args.mode in FIXING_MODES:
            # The fixers ran even when a check failed after them: their
            # changes come back either way, as on a workstation.
            status = copy_back(run, tree) or status
        print("sandbox: " + ", ".join(f"{k} {v:.0f} s" for k, v in timings.items()) + f"; log {run.log}", flush=True)
        caveat = drift_caveat(run.image_drift)
        if status:
            print(f"sandbox: the {args.mode} gate FAILED (exit {status}) in the isolated runner{caveat}", file=sys.stderr)
            return 1
        print(f"sandbox: the {args.mode} gate passed in the isolated runner{caveat}")
        return 0


# What the site build hands back to the deploy upload on this machine: the
# Pages directory and the knowledge index (scripts/build-site.sh).
SITE_OUTPUTS = ("site/dist", "site/build")


# What a site build emits (scripts/build-site.sh: pages, assets, the search
# index, the knowledge index and its SQL, Cloudflare's two rule files), by
# extension; nothing else comes back.
SITE_EXTENSIONS = {"html", "htm", "css", "js", "json", "xml", "txt", "md", "svg", "png", "jpg", "jpeg", "webp", "avif",
                   "gif", "ico", "woff", "woff2", "map", "sql", "zip", "yaml", "mp4", "webmanifest", "hash",
                   "pagefind", "pf_fragment", "pf_index", "pf_meta"}
SITE_NAMES = {"_headers", "_redirects"}
# What site/scripts/assemble.mjs writes, byte for byte: Functions for /api/*
# only.
SITE_ROUTES = b'{\n  "version": 1,\n  "include": [\n    "/api/*"\n  ],\n  "exclude": []\n}\n'


def outputs_prefix(name, outputs=SITE_OUTPUTS):
    """The path components of the output folder name lies under."""
    for o in outputs:
        if name == o or name.startswith(o + "/"):
            return o.split("/")
    return []


def output_problem(name, outputs=SITE_OUTPUTS):
    """Why a member of the site build's archive may not come back, or None."""
    if DECEPTIVE.search(name):
        return "a control, bidirectional or zero-width character in the name"
    parts = name.split("/")
    if posixpath.normpath(name) != name or name.startswith("/") or ".." in parts:
        return "not a plain path"
    if not any(name == o or name.startswith(o + "/") for o in outputs):
        return "outside the build's outputs"
    # .well-known/ is the one dot-named folder a site serves (security.txt
    # and the like), and only directly under an output.
    if any(p.startswith(".") and not (p == ".well-known" and i == len(o_parts := outputs_prefix(name, outputs)))
           for i, p in enumerate(parts)):
        return "a dot-named component (.git, a config, a hook)"
    # The site publishes pages about agents and skills (an agents.md page, a
    # skills/ folder of pages): a page is refused only under an instruction file's
    # exact name, and an agent's configuration folder is a dot-named one,
    # refused above. Pages are served, not loaded by an agent on this machine.
    if any(p in {"CLAUDE.md", "AGENTS.md", "SKILL.md", "GEMINI.md", "AGENT.md", "CLAUDE.local.md",
                 "AGENTS.override.md"} for p in parts):
        return "a file an agent loads"
    # Pages' advanced mode runs a _worker.js (file or folder, at any depth
    # a deploy could pick up) with the site's bindings and secrets: a site
    # build of this repository never emits one.
    if any(p.casefold() == "_worker.js" for p in parts):
        return "a Pages worker, server-side code"
    return None


def extract_outputs(tree, archive_bytes, outputs=SITE_OUTPUTS):
    """Replace the build outputs in the working tree with the archive's.
    Only directories and regular files whose extension a site build emits
    (SITE_EXTENSIONS, SITE_NAMES) are accepted, under the outputs, with no
    dot-named component (no .git in any case, no config or hook) and no
    agent's file; anything else refuses the whole archive before anything
    is removed. Returns the number of files written."""
    tree = Path(tree).resolve()
    with tarfile.open(fileobj=io.BytesIO(archive_bytes), mode="r:") as archive:
        members = archive.getmembers()
        stray = []
        for m in members:
            why = output_problem(m.name, outputs)
            if not why and not (m.isfile() or m.isdir()):
                why = "not a file or a directory"
            base = m.name.rsplit("/", 1)[-1]
            if not why and m.isfile() and base not in SITE_NAMES and base.rsplit(".", 1)[-1].lower() not in SITE_EXTENSIONS:
                why = "not a kind of file a site build emits"
            if not why and m.isfile() and "." not in base and base not in SITE_NAMES:
                why = "not a kind of file a site build emits"
            if not why and base.casefold() == "_routes.json" and (
                    m.name != "site/dist/_routes.json" or archive.extractfile(m).read() != SITE_ROUTES):
                why = "not the routes the site's assembly writes"
            if why:
                stray.append(f"{m.name}: {why}")
        if stray:
            raise SandboxError("the site build returned what it never emits: " + "; ".join(stray[:5]))
        for output in outputs:
            target = tree / output
            if target.is_symlink():
                raise SandboxError(f"{output} is a symlink in the working tree; refusing to replace it")
            shutil.rmtree(target, ignore_errors=True)
        archive.extractall(tree, members=members, filter="data")
    return sum(1 for m in members if m.isfile())


def command_site(args, docker, tree, harness):
    """The site build (scripts/build-site.sh) in the runner, with no network
    after phase one; its outputs come back for the deploy upload, the one
    step that stays on this machine (it needs the Cloudflare token)."""
    with started(docker, tree, harness, args.cpus, fresh=FRESH_VOLUMES) as run:
        prepare_tree(run, args.base)
        run.fetch("tree")
        status, _ = run.runner("site", ["sh", "scripts/build-site.sh", "--offline"], network="none", timeout=3600)
        if status:
            print(f"sandbox: the site build FAILED (exit {status}) in the isolated runner; log {run.log}", file=sys.stderr)
            return 1
        copy = run.docker.call(["run", "--rm", "--network", "none", "--user", USER, "--read-only", "--cap-drop", "ALL",
                                "--mount", f"type=volume,src={run.volumes['src']},dst={SOURCE},readonly",
                                run.image_id, "tar", "-C", SOURCE, "-cf", "-", *SITE_OUTPUTS])
        count = extract_outputs(tree, copy.stdout)
        print(f"sandbox: the site build passed in the isolated runner; {count} files in {', '.join(SITE_OUTPUTS)}")
        return 0


# The deploy upload: wrangler alone, at the version docs-site/package-lock.json
# pins, with exactly the packages that lock resolves for it (wrangler_alone),
# installed without install scripts in a
# volume of its own, run in a container that reaches only Cloudflare's API and its D1 import bucket
# through the allowlist proxy, holds the token alone (an env file, removed
# after) and sees a copy of site/ and nothing else of this machine.
WRANGLER_VOLUME = f"{PREFIX}-wrangler"
# A D1 import (`wrangler d1 execute --remote --file`, the knowledge index of
# m7gtw.com) first PUTs the file to a presigned URL in Cloudflare's own R2
# bucket for D1 imports, then asks the API to ingest it. That bucket's host
# belongs to Cloudflare's account, not ours, and is the one the API's
# `import` init answered on 2026-12-08; without it every deploy that changes
# the index stopped at "fetch failed" once wrangler moved here.
D1_IMPORT_HOST = "1ad59b064bfa3690063414a9906129e4.r2.cloudflarestorage.com"
CLOUDFLARE_HOSTS = ("api.cloudflare.com", D1_IMPORT_HOST)


def proxy_refusals(log_text):
    """What the allowlist proxy refused or could not reach, from its log (one
    JSON object a line), so a failed deploy names the host at once instead
    of wrangler's bare "fetch failed"."""
    found = []
    for line in log_text.splitlines():
        try:
            entry = json.loads(line)
        except ValueError:
            continue
        if not isinstance(entry, dict):
            continue
        if entry.get("decision") == "refused":
            found.append(f"refused a connection: {entry.get('reason', '')}")
        elif entry.get("decision") == "unreachable":
            found.append(f"could not reach {entry.get('host', '')}")
    return list(dict.fromkeys(found))


def wrangler_alone(lock):
    return package_alone(lock, "wrangler")


def package_alone(lock, package):
    """(package.json, package-lock.json) that install one package alone, at
    the version and with exactly the packages a project's lock resolves for
    it (npm's lockfile v3 `packages`, resolved as node resolves: the nearest
    node_modules up the tree). A required package the lock lacks fails, and
    so does a kept one that is not a registry tarball with its integrity."""
    packages = lock.get("packages") or {}
    root = f"node_modules/{package}"
    if root not in packages or not packages[root].get("version"):
        raise SandboxError(f"the lock pins no {package}")
    keep, pending = {}, [root]
    while pending:
        path = pending.pop()
        if path in keep:
            continue
        entry = packages[path]
        # Every kept package comes from the npm registry with its integrity
        # hash: npm then refuses a tarball that is not the one locked. A
        # link, a git or file source, or another registry is refused here.
        resolved, integrity = entry.get("resolved") or "", entry.get("integrity") or ""
        if entry.get("link") or not resolved.startswith("https://registry.npmjs.org/") \
                or not re.fullmatch(r"sha512-[A-Za-z0-9+/]+={0,2}", integrity):
            raise SandboxError(f"{path} in the lock is not a registry.npmjs.org tarball with a sha512 integrity hash")
        keep[path] = entry
        optional = set(entry.get("optionalDependencies") or {})
        optional |= {n for n, m in (entry.get("peerDependenciesMeta") or {}).items() if m.get("optional")}
        names = {**(entry.get("dependencies") or {}), **(entry.get("optionalDependencies") or {}),
                 **(entry.get("peerDependencies") or {})}
        for name in names:
            base, found = path, None
            while True:
                candidate = f"{base}/node_modules/{name}"
                if candidate in packages:
                    found = candidate
                    break
                if "/node_modules/" not in base:
                    candidate = f"node_modules/{name}"
                    found = candidate if candidate in packages else None
                    break
                base = base.rsplit("/node_modules/", 1)[0]
            if found:
                pending.append(found)
            elif name not in optional:
                raise SandboxError(f"the lock lacks {name}, which {path} needs")
    version = packages[root]["version"]
    label = f"m7gtw-{package}"
    manifest = {"name": label, "private": True, "dependencies": {package: version}}
    out = {"name": label, "lockfileVersion": 3, "requires": True,
           "packages": {"": {"name": label, "dependencies": {package: version}}, **dict(sorted(keep.items()))}}
    return json.dumps(manifest, indent=2) + "\n", json.dumps(out, indent=2) + "\n"


def wrangler_files(tree):
    lock = json.loads(read_tree_file(tree, "docs-site/package-lock.json").decode("utf-8"))
    return wrangler_alone(lock)


def wrangler_stamp(files):
    return hashlib.sha256("".join(files).encode()).hexdigest()


def tar_texts(files):
    buffer = io.BytesIO()
    with tarfile.open(fileobj=buffer, mode="w") as archive:
        for name, text in files.items():
            data = text.encode()
            info = tarfile.TarInfo(name)
            info.size = len(data)
            info.mode = 0o644
            archive.addfile(info, io.BytesIO(data))
    return buffer.getvalue()


def tar_of(tree, paths, prefix=""):
    buffer = io.BytesIO()
    with tarfile.open(fileobj=buffer, mode="w", format=tarfile.PAX_FORMAT) as archive:
        for rel in paths:
            source = tree / rel
            if source.is_symlink():
                raise SandboxError(f"{rel} is a symlink; refusing to send it")
            # No link, and no installed package tree: a node_modules is
            # nothing the upload reads.
            archive.add(str(source), arcname=prefix + rel, recursive=True,
                        filter=lambda info: None if info.issym() or info.islnk()
                        or "node_modules" in info.name.split("/") else info)
    return buffer.getvalue()


def command_wrangler(args, docker, tree, harness):
    """One wrangler call of the deploy (scripts/cloudflare-env.sh). Its
    standard output and error stay apart, as the deploy parses the first:
    everything the launcher and its docker calls print while the container
    is prepared goes to standard error (a container ID that reached standard
    output ahead of wrangler's JSON broke the 2026-12-08 deploy), and only
    wrangler's own output is written to standard output."""
    sys.stdout.flush()
    saved = os.dup(1)
    os.dup2(2, 1)
    try:
        done = _wrangler_call(args, docker, tree, harness)
    finally:
        sys.stdout.flush()
        os.dup2(saved, 1)
        os.close(saved)
    sys.stdout.buffer.write(printable_bytes(done.stdout))
    sys.stdout.flush()
    sys.stderr.buffer.write(printable_bytes(done.stderr))
    return done.returncode


def _wrangler_call(args, docker, tree, harness):
    """Prepares the wrangler container and runs the call; returns the
    completed process."""
    token, account = os.environ.get("CLOUDFLARE_API_TOKEN"), os.environ.get("CLOUDFLARE_ACCOUNT_ID")
    if not token or not account:
        raise SandboxError("wrangler needs CLOUDFLARE_API_TOKEN and CLOUDFLARE_ACCOUNT_ID from scripts/cloudflare-env.sh")
    with started(docker, tree, harness, args.cpus, lock="wrangler.lock") as run:
        existing = set(docker.text(["volume", "ls", "--quiet", "--filter", f"label={LABEL}"]).split())
        if WRANGLER_VOLUME not in existing:
            docker.call(["volume", "create", "--label", f"{LABEL}=cache", WRANGLER_VOLUME])
        manifest, lock = wrangler_files(tree)
        stamp = wrangler_stamp((manifest, lock))
        volumes = {"src": WRANGLER_VOLUME}
        status, output = run.runner("wrangler-stamp", ["sh", "-c", "cat /src/.stamp 2>/dev/null || true"],
                                    network="none", quick_probe=False, volumes=volumes, caches=False)
        if stamp.encode() not in output:
            run.open_fetch_network()
            install = ("rm -rf /src/install && mkdir -p /src/install && tar -x -C /src/install "
                       "&& npm --prefix /src/install ci --ignore-scripts --no-audit --no-fund --loglevel=error "
                       f"&& printf '%s' {stamp} > /src/.stamp")
            status, _ = run.runner("wrangler-install", ["sh", "-c", install], network="fetch",
                                   env=dict(proxy_env(), npm_config_cache="/tmp/.npm-install"),
                                   stdin=tar_texts({"package.json": manifest, "package-lock.json": lock}),
                                   timeout=1800, volumes=volumes, caches=False)
            run.close_fetch_network()
            if status:
                raise SandboxError(f"installing the pinned wrangler failed (exit {status}); log {run.log}")
        run.open_fetch_network(CLOUDFLARE_HOSTS)
        with tempfile.NamedTemporaryFile("w", prefix=f"{PREFIX}-cf-", delete=False) as handle:
            os.chmod(handle.name, 0o600)
            handle.write(f"CLOUDFLARE_API_TOKEN={token}\nCLOUDFLARE_ACCOUNT_ID={account}\n")
            env_file = handle.name
        done = None
        try:
            name = run.name("wrangler")
            docker_args = runner_args(name, run.image_id, harness, run.fetch_network, volumes=volumes,
                                      env=dict(proxy_env(), WRANGLER_SEND_METRICS="false"), caches=False,
                                      src_readonly=True, workdir="/tmp")
            docker_args[docker_args.index(run.image_id):docker_args.index(run.image_id)] = ["--interactive", "--env-file", env_file]
            script = ("mkdir -p /tmp/work && tar -x -C /tmp/work && : > /tmp/work/empty.env && cd /tmp/work/site "
                      "&& exec /src/install/node_modules/.bin/wrangler \"$@\" --env-file /tmp/work/empty.env")
            done = subprocess.run([docker.binary, *docker_args, "sh", "/harness/runner.sh", "--", "sh", "-c", script,
                                   "wrangler", *args.command_line], input=tar_of(tree, ["site"]), capture_output=True)
        finally:
            os.unlink(env_file)
            if done is None or done.returncode:
                logs = run.docker.call(["logs", run.name("proxy")], check=False, text=True)
                for line in proxy_refusals(logs.stdout or ""):
                    print(f"sandbox: the deploy's allowlist proxy {line}", file=sys.stderr)
            run.close_fetch_network()
        return done


def tar_dir(directory):
    """A directory as a tar stream, links kept as links (they stay inside
    the container's scratch copy)."""
    buffer = io.BytesIO()
    with tarfile.open(fileobj=buffer, mode="w", format=tarfile.PAX_FORMAT) as archive:
        archive.add(str(directory), arcname=".")
    return buffer.getvalue()


def isolated_call(run, harness, phase, script, stdin, env=None, mounts=(), image=None):
    """One command in a container with no network, no cache and no source
    volume but an empty one of its own, fed on stdin; standard output and
    error kept apart (a caller parses the first). image: the runner's by
    default, the harness-only proof image for a result this machine trusts."""
    image = image or run.image_id
    volume = run.own_volume(phase)
    docker_args = runner_args(run.name(phase), image, harness, "none", volumes={"src": volume}, env=env,
                              caches=False, mounts=mounts, workdir="/tmp")
    at = docker_args.index(image)
    docker_args[at:at] = ["--interactive"]
    return subprocess.run([run.docker.binary, *docker_args, "sh", "/harness/runner.sh", "--probe", "--", "sh", "-c",
                           script], input=stdin, capture_output=True)


def command_checks(args, docker, tree, harness):
    """The public export's checks over an exported tree (the export
    script on macOS calls this): the tree is sent to a runner container
    with no network, and the harness's export script runs the
    tree's own check scripts and the image's gitleaks (proven pinned) there,
    with the private lists mounted read-only."""
    if not args.dir:
        raise SandboxError("checks needs --dir, the exported tree")
    lists, env = private_lists(tree)
    env["SECURITY_TOOLS"] = f"{HOME}/.cache/m7gtw-tooling/bin"
    with started(docker, tree, harness, args.cpus, lock=None) as run:
        script = ("mkdir -p /tmp/export && tar -x -C /tmp/export && exec python3 -I -B /code/scripts/export-public.py "
                  "--checks-only /tmp/export" + (" --history" if args.history else ""))
        done = isolated_call(run, harness, "checks", script, tar_dir(Path(args.dir).resolve()), env=env,
                             mounts=(*lists, f"type=bind,src={harness / 'scripts'},dst=/code/scripts,readonly"))
    sys.stdout.buffer.write(printable_bytes(done.stdout))
    sys.stderr.buffer.write(printable_bytes(done.stderr))
    return done.returncode


def command_kbdiff(args, docker, tree, harness):
    """site/scripts/kb-diff.mjs for the deploy, in a runner container with
    no network: its three inputs and the script go in on stdin, the SQL it
    writes comes back to the fourth argument."""
    if len(args.command_line) != 4:
        raise SandboxError("kbdiff takes -- KNOWLEDGE_JSON SECTIONS COUNT OUT_SQL")
    knowledge, sections, count, out = (Path(p) for p in args.command_line)
    buffer = io.BytesIO()
    with tarfile.open(fileobj=buffer, mode="w") as archive:
        for source, name in ((tree / "site/scripts/kb-diff.mjs", "kb-diff.mjs"), (knowledge, "knowledge.json"),
                             (sections, "sections"), (count, "count")):
            if source.is_symlink() or not source.is_file():
                raise SandboxError(f"{source} is not a regular file")
            archive.add(str(source), arcname=name, recursive=False)
    with started(docker, tree, harness, args.cpus, lock=None) as run:
        script = ("mkdir -p /tmp/w && cd /tmp/w && tar -x && node kb-diff.mjs knowledge.json sections count out.sql 1>&2 "
                  "&& cat out.sql")
        # Its SQL reaches the production database: the harness-only image.
        done = isolated_call(run, harness, "kbdiff", script, buffer.getvalue(), image=run.proof_image())
    sys.stderr.buffer.write(printable_bytes(done.stderr))
    if done.returncode:
        return done.returncode
    out.write_bytes(done.stdout)
    return 0


def job_env(clean):
    """A public CI job's environment: a pull request's run (caches and gate
    records reused) or, clean, a push's (fresh volumes, nothing reused)."""
    env = {"CI": "true", "GITHUB_ACTIONS": "true", "GITHUB_EVENT_NAME": "push" if clean else "pull_request",
           "CI_LOCAL_MODE": "clean" if clean else "cached"}
    if not clean:
        env["GATEWAY_GATE_RECORDS"] = CACHES["records"]
    return env


def command_job(args, docker, tree, harness):
    """One public CI job on an exported clone (scripts/ci_local.py)."""
    clone = Path(args.source).resolve()
    entry = json.loads(args.entry) if args.entry else {}
    with started(docker, clone, harness, args.cpus, clean=args.clean) as run:
        prepare_clone(run, clone)
        run.fetch("public")
        network = run.services_up() if entry.get("stage") == "postgres" else "none"
        status, _ = run.runner(f"job-{args.job}", ["bash", "/harness/job.sh", args.job], network=network, env=job_env(args.clean),
                               timeout=args.timeout or None, services=entry.get("stage") == "postgres")
        return status


def command_prove(args, docker, tree, harness):
    """The isolation proof, in full: phase one and phase two, with services."""
    with started(docker, tree, harness, args.cpus) as run:
        report = {}
        run.open_fetch_network()
        status, output = run.runner("prove-fetch", ["python3", "-I", "/harness/probe.py", "--phase", "fetch"],
                                    network="fetch", env={"HTTPS_PROXY": "http://proxy:3128"}, quick_probe=False)
        report["fetch"] = status
        run.close_fetch_network()
        network = run.services_up()
        status, output = run.runner("prove-test", ["python3", "-I", "/harness/probe.py", "--phase", "test"],
                                    network=network, services=True, quick_probe=False)
        report["test"] = status
        inspected = inspect_runner(docker, run, network)
        report["inspect"] = 0 if not inspected else 1
        for problem in inspected:
            print(f"sandbox: inspect: {problem}", file=sys.stderr)
        ok = all(v == 0 for v in report.values())
        print(f"sandbox: isolation proof {'PASSED' if ok else 'FAILED'}: {json.dumps(report, sort_keys=True)}; log {run.log}")
        return 0 if ok else 1


def inspect_runner(docker, run, network):
    """Docker's own view of a runner container's settings."""
    name = run.name("inspect")
    args = runner_args(name, run.image_id, run.harness, network, volumes=run.volumes, services=run.services_file)
    args = ["create" if a == "run" else a for a in args if a != "--rm"]
    docker.call(args + ["true"])
    try:
        info = json.loads(docker.text(["inspect", name]))[0]
    finally:
        docker.call(["rm", "--force", name], check=False)
    host = info["HostConfig"]
    problems = []
    if host.get("Privileged"):
        problems.append("privileged")
    if host.get("CapDrop") != ["ALL"] or host.get("CapAdd"):
        problems.append(f"capabilities: drop {host.get('CapDrop')}, add {host.get('CapAdd')}")
    if not host.get("ReadonlyRootfs"):
        problems.append("root filesystem writable")
    if "no-new-privileges" not in (host.get("SecurityOpt") or []):
        problems.append("no-new-privileges missing")
    if not any(o.startswith("seccomp=") and "unconfined" not in o for o in host.get("SecurityOpt") or []):
        problems.append("no seccomp profile of its own")
    if host.get("NetworkMode") not in ("none",) and not str(host.get("NetworkMode")).startswith("container:"):
        problems.append(f"network mode {host.get('NetworkMode')}")
    for mount in info.get("Mounts", []):
        if mount.get("Type") == "bind" and mount.get("Destination") not in ("/harness", SERVICES_FILE):
            problems.append(f"bind mount {mount.get('Source')} -> {mount.get('Destination')}")
        if mount.get("Type") == "bind" and mount.get("RW"):
            problems.append(f"writable bind mount {mount.get('Destination')}")
        if "docker.sock" in str(mount.get("Source")):
            problems.append("the Docker socket is mounted")
    if info["Config"].get("User") != USER:
        problems.append(f"user {info['Config'].get('User')}")
    return problems


def command_image(args, docker, tree, harness):
    image_id, key = image(docker, tree, harness)
    print(f"{PREFIX}-runner:{key} {image_id}")
    return 0


def command_clean(args, docker, tree, harness):
    """Remove the sandbox's volumes, and what an interrupted run or build
    left: its containers (runners, proxies), networks and BuildKit builders
    (their containers and state volumes; their records went with the
    build's own client directory)."""
    with exclusive():
        containers = docker.text(["ps", "--all", "--quiet", "--filter", f"label={LABEL}"]).split()
        builders = docker.text(["ps", "--all", "--quiet", "--filter", f"name=^buildx_buildkit_{PREFIX}-build-"]).split()
        if containers or builders:
            docker.call(["rm", "--force", *containers, *builders])
        networks = docker.text(["network", "ls", "--quiet", "--filter", f"label={LABEL}"]).split()
        if networks:
            docker.call(["network", "rm", *networks])
        names = docker.text(["volume", "ls", "--quiet", "--filter", f"label={LABEL}"]).split()
        names += docker.text(["volume", "ls", "--quiet", "--filter", f"name=^buildx_buildkit_{PREFIX}-build-"]).split()
        if names:
            docker.call(["volume", "rm", *names])
        print(f"sandbox: removed {len(containers) + len(builders)} containers, {len(networks)} networks, "
              f"{len(names)} volumes")
    return 0


COMMANDS = {"gate": command_gate, "site": command_site, "run": command_run, "wrangler": command_wrangler,
            "checks": command_checks, "kbdiff": command_kbdiff, "job": command_job, "prove": command_prove, "image": command_image,
            "clean": command_clean}


def split_command(argv):
    """(the launcher's options, the command after the first --)."""
    if "--" not in argv:
        return argv, []
    split = argv.index("--")
    return argv[:split], argv[split + 1:]


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter,
                                     allow_abbrev=False)
    parser.add_argument("command", choices=sorted(COMMANDS))
    parser.add_argument("--tree", help="the checkout under test (default: the current directory's)")
    parser.add_argument("--mode", default="local", choices=GATE_MODES, help="gate: the gate mode to run in the runner")
    parser.add_argument("--base", default=os.environ.get("GATEWAY_GATE_BASE") or "origin/main",
                        help="gate: the base the change is measured against")
    parser.add_argument("--postgres", action="store_true", help="gate: run the PostgreSQL stage too (store, migration "
                        "and persistence changes)")
    parser.add_argument("--rerun", action="store_true", help="gate: reuse no gate section")
    parser.add_argument("--source", help="job: the exported clone")
    parser.add_argument("--job", help="job: the workflow job")
    parser.add_argument("--entry", help="job: the job's matrix entry as JSON (stage, shard)")
    parser.add_argument("--clean", action="store_true",
                        help="job, gate: volumes of the run's own, no cache and nothing reused (a push run, a cold run)")
    parser.add_argument("--timeout", type=int, help="job: seconds before the job is stopped")
    parser.add_argument("--cpus", help="limit the runner's CPUs")
    parser.add_argument("--dir", help="checks: the exported tree to check")
    parser.add_argument("--history", action="store_true", help="checks: also the history checks of its commit")
    parser.add_argument("--writes", action="append", metavar="GLOB",
                        help="run: a path the command may change and that comes back (repeatable)")
    options, command_line = split_command(list(sys.argv[1:] if argv is None else argv))
    if options[:1] == ["record-main"]:
        try:
            print(f"sandbox: the main checkout is recorded in {record_main()}")
            return 0
        except SandboxError as error:
            print(f"sandbox: {printable(str(error))}", file=sys.stderr)
            return 2
    args = parser.parse_args(options)
    if args.clean and args.command not in ("job", "gate"):
        # An option a command ignores would report a cold run that was not.
        parser.error(f"--clean applies to job and gate, not {args.command}")
    args.command_line = command_line
    sys.stdout.reconfigure(line_buffering=True)
    try:
        tree = toplevel(Path(args.tree) if args.tree else Path.cwd())
        harness, why = harness_root(tree)
        if harness != OWN_ROOT.resolve():
            # The launcher itself is the harness's: this copy (a worktree's,
            # started by path) hands over and does nothing else.
            if os.environ.get("M7GTW_SANDBOX_REEXEC"):
                raise SandboxError(f"the launcher at {OWN_ROOT} is not the harness's ({harness})")
            env = dict(os.environ, M7GTW_SANDBOX_REEXEC="1")
            if not args.tree:
                options = options + ["--tree", str(tree)]
            forwarded = options + (["--", *command_line] if command_line else [])
            return subprocess.run([sys.executable, "-I", "-S", str(harness / "scripts/sandbox.py"), *forwarded],
                                  env=env).returncode
        if harness != main_checkout():
            print(f"sandbox: harness: {why} ({harness})", file=sys.stderr)
        return COMMANDS[args.command](args, Docker(), tree, harness)
    except SandboxError as error:
        print(f"sandbox: {printable(str(error))}", file=sys.stderr)
        return 2
    except KeyboardInterrupt:
        print("sandbox: interrupted", file=sys.stderr)
        return 130


if __name__ == "__main__":
    sys.exit(main())
