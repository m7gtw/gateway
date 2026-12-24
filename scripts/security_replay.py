"""Offline replay of a captured security bundle: the ship verdict.

A publication first captures current public advisory data into an immutable
bundle (scripts/refresh-security-inputs.py, manifest SHA-256). The verdict is
this replay: every scanner runs against that exact bundle, the exact source
inputs and the exact tools it recorded, inside a process tree whose network
is denied by the operating system, so no scanner can fetch fresher (or
different) data and no wall clock enters the verdict. Replaying an old bundle
reproduces its verdict; it never authorizes a new publication.

Checks, each with a normalized evidence digest so two runs can be compared:
  govulncheck  Go advisories from the bundle's vulndb (file://), called symbols
  gosec        medium severity and confidence and up
  gosec-packages  the same rules (golangci-lint's gosec) over every package;
               a package that does not type-check fails
  deadcode     unreachable functions, with the inverse liveness control
  staticcheck  U1000 without tests
  gitleaks     project history, exact index and deliverable working tree
  npm          the recorded full npm audit reports, re-validated against the
               current locks; low or higher fails unless
               .npm-audit-exceptions.yaml accepts every advisory behind it
               (scripts/npm_audit.py; npm audit --offline is never evidence of
               safety)
  trivy-fs     HIGH/CRITICAL vulnerabilities from the bundle's database
  trivy-config MEDIUM+ misconfigurations from the bundle's checks (never the
               scanner's embedded fallback), minus .trivyignore.yaml
  trivy-helm   the same over the Helm chart rendered by helm template with
               each opt-in profile of deploy/helm/security-scan (hooks
               included, which Trivy's own Helm renderer drops); together the
               profiles must render every template
  compose      the Compose misconfiguration rules of cmd/composecheck over
               every project Compose file and the offline bundle's, minus
               .compose-exceptions.yaml (Trivy has no Compose checks)
  zizmor       the GitHub Actions security lint of every workflow
               (scripts/check-workflows.py), minus .zizmor-exceptions.yaml
  govulncheck-<os>-<arch>, gosec-<os>-<arch>, gosec-packages-<os>-<arch>
               the Go analyses again for the shipped Windows and macOS
               binaries: govulncheck over the whole module, gosec and its
               per-package rules over the packages with platform-specific
               files and cmd/gateway
  syft         CycloneDX source SBOM, non-empty Go and npm inventory, license
               policy (scripts/check-licenses.py)
  image        optional: Trivy and Syft over an explicit local image archive
               whose SHA-256 is given; no registry is consulted
  binaries     optional: the release's executables of one architecture
               (linux, darwin, windows), read out of the archives of a
               release-assets directory whose SHA256SUMS digest is given:
               each one's build settings, then Trivy and Syft over it

The artifacts scope (scope="artifacts") runs only syft, image and binaries:
a verdict on what a release ships, beside a run on the same commit that ran
every source check. The capture, its integrity, the network denial and go
mod verify are the same in both scopes.
"""

import hashlib
import json
import os
from pathlib import Path
import platform
import re
import shutil
import subprocess
import sys
import tarfile
import tempfile

import release_assets
from security_bundle import BundleError, canonical_json, digest_file, strict_json, verify as verify_bundle
from security_capture import GO_TOOLS, inputs as capture_inputs, source_identity
from security_secrets import environment as git_environment
from security_npm_report import validate as validate_npm
import npm_audit
from test_process import Cancellation, run_owned

ROOT = Path(__file__).resolve().parent.parent
LOCK = "scripts/security-inputs.lock.json"
DARWIN_PROFILE = "(version 1)(allow default)(deny network*)"
SCANNERS = (*GO_TOOLS, "trivy", "syft", "zizmor")
SCOPES = ("all", "artifacts")
ARTIFACT_CHECKS = ("syft", "image", "binaries")
NPM_TREES = ("web",)
# The documentation site's dependency tree is audited where it is built:
# in this repository only (scripts/security_capture.py).
NPM_TREES += ("docs-site",)
NPM_SETTINGS = {"audit_level": "low", "package_lock_only": True, "include": ["dev", "optional", "peer"],
                "ignore_scripts": True, "fetch_retries": 0, "fetch_timeout_ms": 120000}
SKIP_DIRS = ("web/node_modules", "docs-site/node_modules", "docs-site/dist", "docs-site/dist-hosted", "site/landing/node_modules", "site/landing/dist", "site/dist", "site/build", "test-results")
# The configuration verdict covers the deploy files Trivy has checks for: the
# Dockerfile, the Kubernetes manifests (Kustomize base, overlays, profiles,
# observability, datastore) and the Helm chart rendered with its default
# values, then again with every opt-in template (trivy-helm). Trivy has
# no Compose checks: the compose check applies the project's own rules.
# The image is scanned for vulnerabilities only when the publication
# is given its archive. These directories
# hold tooling that is never distributed: Terraform, manifests and containers
# for disposable cloud validations and for the benchmark rig, created by an
# operator for one run and destroyed and audited after it. Each entry is an exact directory under one of TOOLING_ROOTS;
# tooling_exclusions() refuses anything else, so no product path can be named.
CONFIG_TOOLING_EXCLUDED = {
    "deploy/validation/cloudsql": "Terraform of the disposable Cloud SQL validation, not shipped",
    "deploy/validation/windows-ec2": "Terraform of the disposable Windows EC2 validation, not shipped",
    "deploy/validation/windows-gce": "Terraform of the disposable Windows Compute Engine validation, not shipped",
    "deploy/validation/loadtest-gce": "Terraform, scripts and kit of the disposable Compute Engine load test, not shipped",
    "deploy/validation/gke-vault": "Terraform, manifests, values and tool image of the disposable multi-node GKE and Vault validation, not shipped",
    "deploy/validation/sagemaker-endpoint": "Terraform and container of the disposable SageMaker endpoint validation, not shipped",
    "deploy/validation/gke-multiregion": "Terraform, kit templates (placeholders rendered by its kit.py, so not YAML until then), values and tool image of the disposable multi-region GKE validation, not shipped",
    "docs/benchmarks/kit/terraform": "Terraform of the benchmark rig, not shipped",
}
TOOLING_ROOTS = ("deploy/validation/", "docs/benchmarks/")
# What ships for deployment; an exclusion may neither be one of these nor
# contain one.
PRODUCT_CONFIG = ("Dockerfile", "kustomization.yaml", "deploy/base", "deploy/datastore", "deploy/docker",
                  "deploy/helm", "deploy/kubernetes", "deploy/npx", "deploy/observability", "deploy/offline",
                  "deploy/overlays", "deploy/pii-detector", "deploy/platforms", "deploy/profiles", "deploy/terraform",
                  ".do")


def tooling_exclusions(entries=None):
    """The validated tooling directories the configuration scan skips."""
    entries = CONFIG_TOOLING_EXCLUDED if entries is None else entries
    for path, reason in entries.items():
        if (not isinstance(path, str) or not isinstance(reason, str) or not reason.strip()
                or not re.fullmatch(r"[a-z0-9][a-z0-9._/-]*[a-z0-9]", path) or "//" in path
                or any(part in {".", ".."} for part in path.split("/"))
                or not path.startswith(TOOLING_ROOTS)
                or any(p == path or p.startswith(path + "/") or path.startswith(p + "/") for p in PRODUCT_CONFIG)):
            raise ReplayError("configuration exclusion is not a named tooling directory: " + str(path))
    return tuple(sorted(entries))
TRIVY_OFFLINE = ["--skip-db-update", "--skip-java-db-update", "--skip-check-update", "--offline-scan",
                 "--skip-version-check", "--disable-telemetry"]
# Trivy's own log lines when the checks come from the cache directory; their
# absence means the embedded checks of the binary decided the verdict.
TRIVY_CHECKS_FROM_DISK = ("Checks successfully loaded from disk", "Checks from disk are loaded")


# Analyses use the shipped build configuration (the image is a static Linux
# binary), not the host's: build-tagged files differ between them.
GOARCH = {"arm64": "arm64", "aarch64": "arm64"}.get(platform.machine().lower(), "amd64")
# The other targets the gateway ships for (the NPX package's binaries,
# scripts/package-npx.sh): build-tagged files differ there, and so do the
# standard library and dependency code a vulnerability must be reachable in.
# govulncheck runs over the whole module for each; gosec and its
# per-package rules over the packages that have platform-specific files and
# cmd/gateway, where the files differ from the Linux analysis.
GO_PLATFORMS = (("windows", "amd64"), ("darwin", "arm64"), ("darwin", "amd64"))
PLATFORM_ENTRIES = ("./cmd/gateway",)
GOOS_NAMES = ("aix", "android", "darwin", "dragonfly", "freebsd", "hurd", "illumos", "ios", "js", "linux", "nacl",
              "netbsd", "openbsd", "plan9", "solaris", "wasip1", "windows", "zos")
GOARCH_NAMES = ("386", "amd64", "arm", "arm64", "loong64", "mips", "mips64", "mips64le", "mipsle", "ppc64",
                "ppc64le", "riscv64", "s390x", "wasm")
# Concurrent checks: each is its own process tree and writes only its
# own files; four keep a 12-core host busy without starving a 2-vCPU runner
# of memory, which gets two.
CHECK_WORKERS = max(1, min(4, os.cpu_count() or 1))
# The Trivy runs share one cache directory, so they run one at a time, on a
# worker of their own: waiting for each other never holds a slot of
# CHECK_WORKERS that the other checks need.
TRIVY_CHECKS = ("trivy-fs", "trivy-config", "trivy-helm", "image", "binaries")


class ReplayError(Exception):
    """Only constant, source-free messages belong in this exception."""


def deny_network(argv):
    """Wrap argv so it and every descendant run without network access."""
    if sys.platform == "darwin":
        return ["/usr/bin/sandbox-exec", "-p", DARWIN_PROFILE, *map(str, argv)]
    if sys.platform.startswith("linux"):
        # A fresh network namespace holds only a downed loopback interface.
        return ["unshare", "--net", "--map-root-user", "--", *map(str, argv)]
    raise ReplayError("no supported network denial on this platform")


def _probe_child(port):
    # The connection is made by a grandchild: denial must cover descendants.
    inner = ("import socket,sys\n"
             "s=socket.socket(socket.AF_INET,socket.SOCK_STREAM)\ns.settimeout(3)\n"
             f"try:\n s.connect(('127.0.0.1',{port}))\nexcept OSError:\n sys.exit(7)\nsys.exit(0)\n")
    return ("import subprocess,sys\n"
            f"sys.exit(subprocess.run([sys.executable,'-I','-c',{inner!r}]).returncode)\n")


def prove_network_denied(env, cancellation, wrap=deny_network):
    """Show on this host that wrap() blocks a descendant's connection that
    succeeds without it. A replay never trusts denial it did not observe."""
    import socket
    listener = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
    try:
        try:
            listener.bind(("127.0.0.1", 0))
            listener.listen(8)
        except OSError:
            raise ReplayError("network probe listener unavailable: denial cannot be proven") from None
        port = listener.getsockname()[1]
        argv = [sys.executable, "-I", "-c", _probe_child(port)]
        allowed = run_owned(argv, env=env, timeout=30, capture=True, cancellation=cancellation)
        denied = run_owned(wrap(argv), env=env, timeout=30, capture=True, cancellation=cancellation)
        nonce = os.urandom(8).hex()
        ran = run_owned(wrap([sys.executable, "-I", "-c", f"print({nonce!r})"]), env=env, timeout=30,
                        capture=True, cancellation=cancellation)
    finally:
        listener.close()
    if allowed.returncode != 0:
        raise ReplayError("network probe control failed: the unwrapped descendant could not connect")
    if ran.returncode != 0 or ran.stdout.strip() != nonce:
        raise ReplayError("the network-denial wrapper does not run programs on this host")
    # 7 is the grandchild's own "connection refused" exit: any other status
    # means the probe did not run, which proves nothing.
    if denied.returncode != 7:
        raise ReplayError("network denial is not enforced for descendant processes")
    return {"control_connected": True, "wrapper_runs": True, "denied_descendant_exit": denied.returncode}


def lock(root):
    return strict_json((Path(root) / LOCK).read_bytes())


def tool_identity(path):
    """go/node/npm: resolved binary and version, as the capture recorded."""
    resolved = shutil.which(path, path=os.environ.get("PATH", os.defpath))
    if resolved is None:
        raise ReplayError("required toolchain binary unavailable")
    return Path(resolved).resolve()


def check_bundle(root, bundle, tools, cancellation, toolchain=None, source=None):
    """Bundle integrity, then exact source, tool, toolchain and source-URL
    identity with what the capture recorded."""
    try:
        manifest = verify_bundle(bundle, cancellation)
    except (BundleError, OSError, ValueError):
        raise ReplayError("security bundle failed integrity verification") from None
    if manifest.get("purpose") != "security-intelligence-capture-not-a-ship-verdict":
        raise ReplayError("not a security capture bundle")
    try:
        current = capture_inputs(root, cancellation)
    except (BundleError, OSError):
        raise ReplayError("current security inputs are unreadable") from None
    recorded = manifest.get("inputs")
    if not isinstance(recorded, dict) or recorded != current:
        changed = sorted(k for k in set(current) | set(recorded or {}) if (recorded or {}).get(k) != current.get(k))
        raise ReplayError("source inputs differ from the bundle: " + ", ".join(changed[:12]))
    if source is None:
        with tempfile.TemporaryDirectory(prefix="m7gtw-replay-git-") as home:
            try:
                source = source_identity(root, git_environment(home), cancellation)
            except BundleError:
                raise ReplayError("project source identity unavailable") from None
    recorded_source = manifest.get("source")
    if not isinstance(recorded_source, dict) or not recorded_source.get("clean"):
        raise ReplayError("the bundle was captured from an unclean or unidentified source tree")
    if not source.get("clean"):
        raise ReplayError("the source tree has uncommitted or untracked deliverable changes")
    if recorded_source != source:
        raise ReplayError("the source tree is not the commit and index the bundle was captured from")
    for name in SCANNERS:
        want = (manifest.get("tools") or {}).get(name) or {}
        try:
            have = digest_file(Path(tools) / name, cancellation=cancellation)
        except (BundleError, OSError):
            raise ReplayError("pinned scanner unavailable: " + name) from None
        if want.get("sha256") != have["sha256"] or want.get("bytes") != have["bytes"]:
            raise ReplayError("scanner differs from the one the bundle recorded: " + name)
    toolchain = toolchain or current_toolchain()
    for name in TOOLCHAIN:
        want = ((manifest.get("tools") or {}).get(name) or {}).get("version")
        if want != toolchain.get(name):
            raise ReplayError("toolchain version differs from the bundle: " + name)
    pins = lock(root).get("advisories") or {}
    sources = manifest.get("sources") or {}
    if ((sources.get("go") or {}).get("url") != pins.get("go_vulndb", {}).get("source")
            or (sources.get("trivy") or {}).get("database_repository") != pins.get("trivy_db", {}).get("source")
            or any((sources.get("npm") or {}).get(t, {}).get("registry") != pins.get("npm_registry", {}).get("source")
                   for t in NPM_TREES)):
        raise ReplayError("bundle advisory sources differ from the lock")
    return manifest


# Host tools whose version the capture recorded and the replay must match.
# helm renders the chart's opt-in profiles (trivy-helm); CI installs the
# pinned one from scripts/ci-tools.lock.json.
TOOLCHAIN = {"go": ["version"], "node": ["--version"], "npm": ["--version"], "helm": ["version", "--short"]}


def current_toolchain():
    out = {}
    for name, args in TOOLCHAIN.items():
        binary = tool_identity(name)
        result = subprocess.run([str(binary), *args], capture_output=True, text=True, timeout=60,
                                env={"PATH": os.environ.get("PATH", os.defpath), "HOME": tempfile.gettempdir(),
                                     "GOTOOLCHAIN": "local", "GOENV": "off"})
        if result.returncode:
            raise ReplayError("toolchain identity unavailable: " + name)
        out[name] = result.stdout.strip().splitlines()[0]
    return out


def go_environment(private, modcache):
    """Explicit Go settings: no ambient GOFLAGS/go env file, no module
    download, no checksum exemptions, a private build cache."""
    return {"PATH": os.environ.get("PATH", os.defpath), "HOME": str(private), "TMPDIR": str(private),
            "LC_ALL": "C", "NO_COLOR": "1", "GOENV": "off", "GOTOOLCHAIN": "local", "GOFLAGS": "-mod=readonly",
            "GOPROXY": "off", "GOSUMDB": "off", "GONOSUMDB": "", "GOPRIVATE": "",
            "GOINSECURE": "", "GONOPROXY": "", "GOWORK": "off", "GOCACHE": str(private / "gocache"),
            "GOMODCACHE": str(modcache), "GOOS": "linux", "CGO_ENABLED": "0", "GOARCH": GOARCH,
            "SYFT_CHECK_FOR_APP_UPDATE": "false"}


def prepare_modcache(root, modcache, private, cancellation):
    """Online input preparation, before the denied step: download exactly
    go.sum's modules through the checksum database into a private cache."""
    env = go_environment(private, modcache) | {"GOPROXY": "https://proxy.golang.org", "GOSUMDB": "sum.golang.org"}
    result = run_owned(["go", "mod", "download"], env=env, timeout=900, capture=True,
                       cancellation=cancellation, cwd=str(root))
    if result.returncode:
        raise ReplayError("module preparation failed")


class Runner:
    def __init__(self, root, env, cancellation, network):
        self.root, self.env, self.cancellation, self.network = root, env, cancellation, network

    def run(self, argv, *, timeout=900, allowed=(0,), env=None):
        argv = [str(a) for a in argv]
        program = Path(argv[0]).name
        if self.network == "deny":
            argv = deny_network(argv)
        result = run_owned(argv, env=env or self.env, timeout=timeout, capture=True,
                           cancellation=self.cancellation, cwd=str(self.root))
        if result.returncode not in allowed:
            raise ReplayError(f"{program} failed with an unknown exit status")
        return result


def evidence(value):
    return hashlib.sha256(canonical_json(value)).hexdigest()


def json_stream(text):
    decoder, at, out = json.JSONDecoder(), 0, []
    while True:
        while at < len(text) and text[at].isspace():
            at += 1
        if at >= len(text):
            return out
        value, at = decoder.raw_decode(text, at)
        out.append(value)


def relative_path(path, root):
    try:
        return str(Path(path).resolve().relative_to(Path(root).resolve()))
    except ValueError:
        return str(path)


def check_govulncheck(r, tools, bundle, manifest, goos="linux", goarch=None):
    database = (Path(bundle) / "data/go-db").resolve()
    # The shipped build configuration, like the other Go analyses: GOOS=linux,
    # CGO_ENABLED=0, and each other shipped target (GO_PLATFORMS).
    # govulncheck v1.1.4 panicked building SSA for the Linux standard library
    # of Go 1.27 and had to analyse the host OS; v1.9.0 does not.
    env = r.env | {"GOOS": goos} | ({"GOARCH": goarch} if goarch else {})
    result = r.run([tools / "govulncheck", "-db", database.as_uri(), "-format", "json", "./..."],
                   env=env, timeout=1800)
    try:
        messages = json_stream(result.stdout)
    except ValueError:
        raise ReplayError("govulncheck produced malformed JSON") from None
    config = next((m["config"] for m in messages if isinstance(m, dict) and "config" in m), None)
    want_modified = manifest["sources"]["go"]["publisher_modified"]
    if (not isinstance(config, dict) or config.get("db") != database.as_uri()
            or not str(config.get("db_last_modified", "")).startswith(want_modified[:19])):
        raise ReplayError("govulncheck did not use the bundle's vulnerability database")
    findings = set()
    for m in messages:
        f = m.get("finding") if isinstance(m, dict) else None
        if f is None:
            continue
        trace = f.get("trace") or [{}]
        findings.add((f.get("osv", ""), trace[0].get("module", ""), bool(trace[0].get("function"))))
    called = sorted(f for f in findings if f[2])
    detail = {"called": [f[0] for f in called], "findings": sorted(map(list, findings)), "goos": goos}
    if goarch:
        detail["goarch"] = goarch
    return not called, detail


def platform_packages(r, goos, goarch):
    """The packages whose files differ for this target: those with a
    non-test file carrying a build constraint or a GOOS/GOARCH file name
    suffix, plus PLATFORM_ENTRIES, kept when they have files to build there."""
    suffix = re.compile(r"_(" + "|".join(GOOS_NAMES + GOARCH_NAMES) + r")(_(" + "|".join(GOARCH_NAMES) + r"))?\.go$")
    dirs = set()
    for path in sorted(Path(r.root).rglob("*.go")):
        rel = path.relative_to(r.root).as_posix()
        if (rel.endswith("_test.go") or rel.startswith(SKIP_DIRS) or "/node_modules/" in rel
                or "/testdata/" in rel or rel.startswith(("clients/", "docs/"))):
            continue
        try:
            head = path.read_text(encoding="utf-8", errors="replace")[:4096]
        except OSError:
            raise ReplayError("Go source unreadable") from None
        if suffix.search(path.name) or re.search(r"^//go:build ", head, re.M):
            dirs.add("./" + Path(rel).parent.as_posix())
    candidates = sorted(dirs | set(PLATFORM_ENTRIES))
    result = r.run(["go", "list", "-e", "-f", "{{.Dir}}\t{{len .GoFiles}}", *candidates],
                   env=r.env | {"GOOS": goos, "GOARCH": goarch})
    counts = {}
    for line in result.stdout.splitlines():
        directory, _, files = line.partition("\t")
        counts["./" + relative_path(directory, r.root)] = files.strip()
    if set(counts) != set(candidates):
        raise ReplayError("go list did not describe the platform packages")
    keep = [c for c in candidates if counts[c] not in ("", "0")]
    if not set(PLATFORM_ENTRIES) <= set(keep):
        raise ReplayError("go list did not describe the platform packages")
    return keep


GOLANGCI_CONFIG = """version: "2"
run:
  tests: false
  timeout: 60m
  relative-path-mode: wd
linters:
  default: none
  enable: [gosec]
  settings:
    gosec:
      severity: medium
      confidence: medium
  exclusions:
    presets: []
    generated: disable
issues:
  max-issues-per-linter: 0
  max-same-issues: 0
"""


def check_gosec_packages(r, tools, private, packages=("./...",), target=None):
    """gosec's rules over every package. gosec itself type-checks a package
    from its absolute file paths, and go/packages splits a list longer than
    16,383 characters into partial packages: the late files of the large
    packages were never analysed. golangci-lint loads by package
    pattern. Any issue that is not a gosec finding (a type-check or load
    error) means a package was not analysed: the check fails.

    golangci-lint v2.15.0 embeds gosec v2.29.0, so these are that release's
    rules; the standalone v2.30.0 adds its newer rules where it can
    type-check. golangci-lint also honours //nolint, which standalone gosec
    does not: a suppression is a #nosec with its reason, so a //nolint in
    shipped Go code fails the check.

    target is (GOOS, GOARCH) for another shipped platform; each run
    has its own files, cache and temporary directory, so runs can overlap
    (golangci-lint otherwise waits on a lock in the shared one)."""
    tag = "" if target is None else "-" + "-".join(target)
    work = private / ("golangci" + tag)
    work.mkdir(exist_ok=True)
    config, out = work / "golangci.yaml", work / "golangci-gosec.json"
    config.write_text(GOLANGCI_CONFIG)
    nolint = nolint_directives(r.root)
    out.unlink(missing_ok=True)
    env = r.env | {"GOLANGCI_LINT_CACHE": str(work / "cache"), "TMPDIR": str(work)}
    if target is not None:
        env |= {"GOOS": target[0], "GOARCH": target[1]}
    result = r.run([tools / "golangci", "run", "-c", config, "--output.json.path", out,
                    "--output.text.path", work / "golangci.txt", *packages], allowed=(0, 1), env=env,
                   timeout=3600)
    try:
        report = strict_json(out.read_bytes())
        issues = report.get("Issues") or []
        linters = (report.get("Report") or {}).get("Linters") or []
    except (OSError, ValueError, AttributeError, BundleError):
        raise ReplayError("golangci-lint produced no valid report") from None
    if not any(isinstance(l, dict) and l.get("Name") == "gosec" and l.get("Enabled") for l in linters):
        raise ReplayError("golangci-lint did not run gosec")
    if (result.returncode == 1) != bool(issues):
        raise ReplayError("golangci-lint exit status disagrees with its findings")
    found, unanalysed = set(), set()
    for i in issues:
        pos = i.get("Pos") or {}
        name = relative_path(pos.get("Filename", ""), r.root)
        if i.get("FromLinter") == "gosec":
            found.add((str(i.get("Text", "")).split(":", 1)[0], name, str(pos.get("Line", ""))))
        else:
            unanalysed.add(name)
    found, unanalysed = sorted(found), sorted(unanalysed)
    return not found and not unanalysed and not nolint, {"issues": [list(f) for f in found],
                                                         "unanalysed": unanalysed, "nolint": nolint}


def nolint_directives(root):
    """Non-test Go files of the analysed tree that carry a //nolint directive."""
    found = []
    for path in sorted(Path(root).rglob("*.go")):
        rel = path.relative_to(root).as_posix()
        if (rel.endswith("_test.go") or rel.startswith(SKIP_DIRS) or "/node_modules/" in rel
                or "/testdata/" in rel or rel.startswith("clients/")):
            continue
        try:
            text = path.read_text(encoding="utf-8", errors="replace")
        except OSError:
            raise ReplayError("Go source unreadable") from None
        if re.search(r"//\s*nolint\b", text):
            found.append(rel)
    return found


def check_gosec(r, tools, private, packages=("./...",), target=None):
    out = private / ("gosec.json" if target is None else "gosec-" + "-".join(target) + ".json")
    env = r.env if target is None else r.env | {"GOOS": target[0], "GOARCH": target[1]}
    # No -quiet: with it gosec writes no report at all for a clean tree, so a
    # clean verdict was impossible, and it exits 0 on type errors alone.
    result = r.run([tools / "gosec", "-severity", "medium", "-confidence", "medium",
                    "-fmt", "json", "-out", out, *packages], allowed=(0, 1), env=env, timeout=1800)
    try:
        report = strict_json(out.read_bytes())
        issues = report["Issues"] or []
        errors = report.get("Golang errors") or {}
        files = report["Stats"]["files"]
    except (OSError, ValueError, KeyError, TypeError, BundleError):
        raise ReplayError("gosec produced no valid report") from None
    if type(files) is not int or files <= 0 or not isinstance(errors, dict):
        raise ReplayError("gosec analysed no file")
    if (result.returncode == 1) != bool(issues or errors):
        raise ReplayError("gosec exit status disagrees with its findings")
    norm = sorted({(i.get("rule_id", ""), relative_path(i.get("file", ""), r.root), str(i.get("line", ""))) for i in issues})
    # A file gosec could not type-check was not analysed by it (gosec exits 1
    # for it without -quiet). Its file-list loading always splits the large
    # packages, so coverage is the gosec-packages check's: every package there
    # must type-check or the verdict fails. The names stay in the report.
    unanalysed = sorted({relative_path(name, r.root) for name in errors})
    return not norm, {"issues": [list(n) for n in norm], "unanalysed": unanalysed}


def check_deadcode(r, tools):
    raw = r.run([tools / "deadcode", "-test=false", "./..."]).stdout
    live = r.run([tools / "deadcode", "-whylive=github.com/m7gtw/gateway/internal/gateway.New", "./..."]).stdout
    if not live.strip():
        raise ReplayError("deadcode saw no path from main to gateway.New: the analysis is not seeing the binaries")
    # The same verdict as scripts/dead-code.sh, from the same two
    # pinned lists: the accepted findings, one "<file> <function>" per line,
    # and the test-support packages, whose functions only tests call.
    allowed = set(dead_code_list(r.root, "scripts/dead-code-allow.txt"))
    support = set(dead_code_list(r.root, "scripts/test-support-packages.txt"))
    found = sorted(re.sub(r":[0-9]+:[0-9]+: unreachable func: ", " ", line) for line in raw.splitlines() if line.strip())
    dead = [d for d in found if d not in allowed and d.split(" ", 1)[0].rpartition("/")[0] not in support]
    stale = sorted(allowed - set(found))
    return not dead and not stale, {"unreachable": dead, "stale_allowed": stale}


def dead_code_list(root, name):
    """The entries of one of the dead code check's lists, comments apart."""
    try:
        text = (Path(root) / name).read_text(encoding="utf-8")
    except OSError:
        raise ReplayError(f"{name} not found") from None
    return [line.strip() for line in text.splitlines() if line.strip() and not line.startswith("#")]


def check_staticcheck(r, tools):
    result = r.run([tools / "staticcheck", "-tests=false", "-checks", "U1000", "-f", "json", "./..."], allowed=(0, 1))
    try:
        found = json_stream(result.stdout)
    except ValueError:
        raise ReplayError("staticcheck produced malformed JSON") from None
    norm = sorted({(f.get("code", ""), relative_path(f.get("location", {}).get("file", ""), r.root),
                    str(f.get("location", {}).get("line", ""))) for f in found})
    if (result.returncode == 1) != bool(norm):
        raise ReplayError("staticcheck exit status disagrees with its findings")
    return not norm, {"findings": [list(n) for n in norm]}


def check_gitleaks(r, tools):
    script = Path(__file__).resolve().parent / "security_secrets.py"
    env = dict(r.env)
    env.pop("GOFLAGS", None)
    result = r.run([sys.executable, "-I", script, "--root", r.root, "--tool", tools / "gitleaks"], allowed=(0, 1), env=env)
    return result.returncode == 0, {"clean": result.returncode == 0}


def check_npm(root, bundle, manifest):
    summary, reports = {}, {}
    for tree in NPM_TREES:
        recorded = manifest["sources"]["npm"].get(tree) or {}
        if recorded.get("settings") != NPM_SETTINGS:
            raise ReplayError("npm audit settings differ from the replay policy")
        try:
            report = strict_json((Path(bundle) / "data/npm" / (tree + ".json")).read_bytes())
            lockfile = strict_json((Path(root) / tree / "package-lock.json").read_bytes())
            checked = validate_npm(report, recorded.get("exit_code"), lockfile)
        except (BundleError, OSError, ValueError):
            raise ReplayError("recorded npm audit report does not match the current lock") from None
        if checked["dependencies"] != recorded.get("dependencies") or checked["vulnerabilities"] != recorded.get("vulnerabilities"):
            raise ReplayError("recorded npm audit summary disagrees with its report")
        reports[tree] = report
        summary[tree] = {"dependencies": checked["dependencies"], "vulnerabilities": checked["vulnerabilities"],
                         "findings": sorted(report["vulnerabilities"])}
    # Low or higher fails, unless the reviewed exceptions accept every
    # advisory behind the finding in its tree (exact counts, none stale).
    try:
        problems = npm_audit.verdict(reports, npm_audit.load(root))
    except npm_audit.AuditError:
        raise ReplayError("npm audit exceptions are unreadable or do not match the report") from None
    summary["refused"] = len(problems)
    return not problems, summary


def trivy_cache(bundle, private, cancellation):
    """A private cache directory holding the bundle's Trivy data. Files are
    copy-on-write clones where the filesystem supports them (APFS clonefile,
    Linux reflink; the database is over a gigabyte), full copies otherwise,
    never links: a scanner writing its cache cannot reach the bundle, which
    is verified byte for byte again after every scanner ran."""
    source = Path(bundle) / "data/trivy"
    cache = private / "trivy-cache"
    cache.mkdir()

    def place(src, dst):
        flag = "-c" if sys.platform == "darwin" else "--reflink=auto"
        result = subprocess.run(["/bin/cp", flag, str(src), str(dst)], capture_output=True, timeout=600)
        if result.returncode:
            shutil.copyfile(src, dst)
        return dst

    for part in ("db", "policy"):
        shutil.copytree(source / part, cache / part, symlinks=False, copy_function=place)
    for path in source.rglob("*"):
        cancellation.check()
        if path.is_file():
            copy = cache / path.relative_to(source)
            if digest_file(copy, cancellation=cancellation) != digest_file(path, cancellation=cancellation):
                raise ReplayError("Trivy cache differs from the bundle")
    return cache


def skip_args():
    out = []
    for d in SKIP_DIRS:
        out += ["--skip-dirs", d]
    return out


def live_config_skips():
    """The --skip-dirs of the root `trivy config .` in security-scan.sh, the
    same as this replay's: SKIP_DIRS (test-results/ holds the Helm output a
    previous run rendered) and the tooling exclusions."""
    return skip_args() + [a for d in tooling_exclusions() for a in ("--skip-dirs", d)]


def trivy_vulns(report):
    out = set()
    for result in report.get("Results") or []:
        for v in result.get("Vulnerabilities") or []:
            out.add((result.get("Target", ""), v.get("VulnerabilityID", ""), v.get("PkgName", ""),
                     v.get("InstalledVersion", ""), v.get("Severity", "")))
    return sorted(out)


def neutral_config(private):
    """An empty file for --config, so no trivy.yaml/.syft.yaml in the tree
    or in a home directory changes a scanner's settings."""
    path = private / "neutral-config.yaml"
    if not path.exists():
        path.write_text("{}\n")
    return path


FS_TARGETS = ("go.mod", *(tree + "/package-lock.json" for tree in NPM_TREES))


def check_trivy_fs(r, tools, cache, private):
    out, empty = private / "trivy-fs.json", private / "empty-ignore"
    empty.write_text("")
    r.run([tools / "trivy", "fs", "--cache-dir", cache, *TRIVY_OFFLINE, "--quiet", "--scanners", "vuln",
           "--config", neutral_config(private), "--ignorefile", empty,
           "--severity", "HIGH,CRITICAL", "--format", "json", "--output", out, *skip_args(), "."])
    try:
        report = strict_json(out.read_bytes())
    except (OSError, BundleError, ValueError):
        raise ReplayError("trivy fs produced no valid report") from None
    if report.get("SchemaVersion") != 2:
        raise ReplayError("unsupported Trivy report schema")
    targets = {res.get("Target") for res in report.get("Results") or []}
    if not set(FS_TARGETS) <= targets:
        raise ReplayError("trivy fs skipped a required lock file")
    vulns = trivy_vulns(report)
    return not vulns, {"vulnerabilities": [list(v) for v in vulns]}


def expected_config_targets(root):
    """Tracked configuration Trivy must report: every Dockerfile and static
    Kubernetes manifest, the Helm chart and each Terraform directory. A file
    Trivy cannot parse is silently absent from its report."""
    with tempfile.TemporaryDirectory(prefix="m7gtw-replay-git-") as home:
        from security_secrets import ScanError, git
        try:
            raw = git(root, git_environment(home), "ls-files", "-z", "--", ".")
        except ScanError:
            raise ReplayError("tracked configuration inventory unavailable") from None
    files, charts, terraform = set(), set(), set()
    for name in raw.decode("utf-8", "surrogateescape").split("\0"):
        if (not name or name.startswith(SKIP_DIRS) or "/node_modules/" in name
                or any(name.startswith(d + "/") for d in tooling_exclusions())):
            continue
        base = name.rsplit("/", 1)[-1]
        if base == "Chart.yaml":
            charts.add(name.rsplit("/", 1)[0])
        elif base == "Dockerfile" or base.startswith("Dockerfile."):
            files.add(name)
        elif name.endswith(".tf"):
            terraform.add(name.rsplit("/", 1)[0])
        elif name.endswith((".yaml", ".yml")) and "/templates/" not in name:
            text = (Path(root) / name).read_text(errors="replace")
            if (re.search(r"^apiVersion:", text, re.M)
                    and re.search(r"^kind:[ \t]*(?!Kustomization\b|Component\b)[A-Za-z]", text, re.M)):
                files.add(name)
    return files, charts, terraform


def check_config_coverage(root, targets):
    files, charts, terraform = expected_config_targets(root)
    missing = sorted(files - targets)
    missing += sorted(d for d in charts if not any(t.startswith(d + "/") for t in targets))
    # A Terraform module is its own target (or one of its files), never a
    # subdirectory's.
    missing += sorted(d for d in terraform if not any(t == d or t.rsplit("/", 1)[0] == d for t in targets))
    if missing:
        raise ReplayError("trivy config skipped configuration it could not parse: " + ", ".join(missing[:8]))


def check_trivy_config(r, tools, cache, private, root):
    out, log = private / "trivy-config.json", private / "trivy-config.log"
    result = r.run([tools / "trivy", "config", "--cache-dir", cache, "--skip-check-update", "--skip-version-check",
                    "--disable-telemetry", "--debug", "--include-non-failures", "--config", neutral_config(private),
                    "--severity", "MEDIUM,HIGH,CRITICAL",
                    "--ignorefile", Path(root) / ".trivyignore.yaml", "--format", "json", "--output", out,
                    *skip_args(), *[a for d in tooling_exclusions() for a in ("--skip-dirs", d)], "."])
    log.write_text(result.stderr)
    if not all(marker in result.stderr for marker in TRIVY_CHECKS_FROM_DISK):
        raise ReplayError("trivy config did not load the bundle's checks (embedded fallback refused)")
    try:
        report = strict_json(out.read_bytes())
    except (OSError, BundleError, ValueError):
        raise ReplayError("trivy config produced no valid report") from None
    check_config_coverage(root, {res.get("Target") for res in report.get("Results") or []})
    failed = set()
    for res in report.get("Results") or []:
        for m in res.get("Misconfigurations") or []:
            if m.get("Status") == "FAIL":
                failed.add((res.get("Target", ""), m.get("ID", ""), m.get("Severity", "")))
    failed = sorted(failed)
    return not failed, {"misconfigurations": [list(f) for f in failed]}


# The chart and the values that turn its optional templates on. The
# chart refuses some combinations (a bundled and an external database, the
# migration Job beside the bundled one, an HPA beside KEDA), so it takes two
# profiles; together they must render every template.
HELM_CHART = "deploy/helm/gateway"
HELM_PROFILES = ("deploy/helm/security-scan/bundled.yaml", "deploy/helm/security-scan/external.yaml")


def chart_templates(root):
    """Every template file of the chart that renders objects (not _helpers)."""
    templates = Path(root) / HELM_CHART / "templates"
    return sorted(HELM_CHART + "/templates/" + p.name for p in templates.iterdir()
                  if p.is_file() and p.suffix in (".yaml", ".yml") and not p.name.startswith("_"))


def unrendered_templates(root, out_roots):
    """The chart templates no profile rendered: each out_root is a helm
    template --output-dir tree under the chart's own path (deploy/helm),
    as check_trivy_helm and security-scan.sh write them."""
    rendered = set()
    for out_root in out_roots:
        out_root = Path(out_root)
        rendered |= {p.relative_to(out_root).as_posix() for p in out_root.rglob("*") if p.is_file()}
    return sorted(set(chart_templates(root)) - rendered)


def check_trivy_helm(r, tools, cache, private, root):
    """The chart rendered by helm template with each opt-in profile, scanned
    as Kubernetes manifests with the bundle's checks and .trivyignore.yaml.
    Trivy's own Helm renderer drops hook manifests (the migration Job), so
    the chart is rendered by helm itself, the pinned CI one whose version the
    capture recorded; the output keeps the chart's paths, so path-scoped
    entries of .trivyignore.yaml apply unchanged. Every rendered file must be
    reported, and every template must be rendered by one profile."""
    home = private / "helm-home"
    env = r.env | {"HELM_CONFIG_HOME": str(home / "config"), "HELM_CACHE_HOME": str(home / "cache"),
                   "HELM_DATA_HOME": str(home / "data")}
    reported, failed, rendered_by, out_roots = set(), set(), {}, []
    for profile in HELM_PROFILES:
        name = Path(profile).stem
        out_root = private / ("helm-" + name)
        out_roots.append(out_root)
        shutil.rmtree(out_root, ignore_errors=True)
        (out_root / "deploy/helm").mkdir(parents=True)
        r.run(["helm", "template", "gateway", HELM_CHART, "--namespace", "m7gtw", "--values", profile,
               "--output-dir", out_root / "deploy/helm"], env=env, timeout=300)
        rendered = sorted(p.relative_to(out_root).as_posix() for p in out_root.rglob("*") if p.is_file())
        if not rendered:
            raise ReplayError("helm rendered nothing for an opt-in profile")
        out = private / ("trivy-helm-" + name + ".json")
        result = r.run([tools / "trivy", "config", "--cache-dir", cache, "--skip-check-update", "--skip-version-check",
                        "--disable-telemetry", "--debug", "--include-non-failures", "--config", neutral_config(private),
                        "--severity", "MEDIUM,HIGH,CRITICAL", "--ignorefile", Path(root) / ".trivyignore.yaml",
                        "--format", "json", "--output", out, out_root])
        (private / ("trivy-helm-" + name + ".log")).write_text(result.stderr)
        if not all(marker in result.stderr for marker in TRIVY_CHECKS_FROM_DISK):
            raise ReplayError("trivy config did not load the bundle's checks (embedded fallback refused)")
        try:
            report = strict_json(out.read_bytes())
        except (OSError, BundleError, ValueError):
            raise ReplayError("trivy config produced no valid report for a Helm profile") from None
        targets = {res.get("Target") for res in report.get("Results") or []}
        if set(rendered) - targets:
            raise ReplayError("trivy config skipped a rendered chart file: " + ", ".join(sorted(set(rendered) - targets)[:8]))
        reported |= targets
        rendered_by[name] = rendered
        for res in report.get("Results") or []:
            for m in res.get("Misconfigurations") or []:
                if m.get("Status") == "FAIL":
                    failed.add((name, res.get("Target", ""), m.get("ID", ""), m.get("Severity", "")))
    # Every rendered file was reported above, so this is every template
    # some profile rendered and Trivy read.
    never = unrendered_templates(root, out_roots)
    if never:
        raise ReplayError("no opt-in Helm profile renders: " + ", ".join(never[:8]))
    failed = sorted(failed)
    return not failed, {"rendered": rendered_by, "misconfigurations": [list(f) for f in failed]}


def check_compose(r, private, root):
    """cmd/composecheck through scripts/check-compose.py: exit 0 passes, 1 is
    a finding, anything else (an unreadable file, a malformed exceptions
    entry) gives no verdict. The JSON verdict must agree with the exit."""
    out = private / "compose.json"
    out.unlink(missing_ok=True)
    result = r.run([sys.executable, "-I", Path(root) / "scripts/check-compose.py", "--root", root, "--json", out],
                   allowed=(0, 1), timeout=600)
    try:
        report = strict_json(out.read_bytes())
        files, unjustified, stale = report["files"], report["unjustified"], report["stale"]
        accepted, excluded = report["accepted"], report["stale_exclusions"]
    except (OSError, BundleError, ValueError, KeyError, TypeError):
        raise ReplayError("the Compose check produced no valid report") from None
    if not isinstance(files, list) or not files:
        raise ReplayError("the Compose check found no Compose file")
    passed = not unjustified and not stale and not excluded
    if passed != (result.returncode == 0):
        raise ReplayError("the Compose check exit status disagrees with its findings")
    norm = sorted({(f.get("rule", ""), f.get("path", ""), f.get("service", "")) for f in unjustified})
    return passed, {"files": files, "unjustified": [list(f) for f in norm], "stale": stale,
                    "stale_exclusions": excluded, "accepted": len(accepted)}


def check_zizmor(r, tools, private, root):
    """The workflow lint, scripts/check-workflows.py: exit 0 passes, 1 is a
    finding or a stale exception, anything else gives no verdict. The JSON
    report must agree with the exit."""
    out = private / "zizmor.json"
    out.unlink(missing_ok=True)
    env = dict(r.env)
    env.pop("GOFLAGS", None)
    result = r.run([sys.executable, "-I", Path(root) / "scripts/check-workflows.py", "--root", root,
                    "--tools", tools, "--json", out], allowed=(0, 1), timeout=600, env=env)
    try:
        report = strict_json(out.read_bytes())
        files, unaccepted, stale = report["inputs"], report["unaccepted"], report["stale"]
    except (OSError, BundleError, ValueError, KeyError, TypeError):
        raise ReplayError("the workflow lint produced no valid report") from None
    if not isinstance(files, list) or not files:
        raise ReplayError("the workflow lint found no workflow")
    passed = not unaccepted and not stale
    if passed != (result.returncode == 0):
        raise ReplayError("the workflow lint exit status disagrees with its findings")
    norm = sorted({(f.get("rule", ""), f.get("path", ""), f.get("line", 0)) for f in unaccepted})
    return passed, {"files": files, "unaccepted": [list(f) for f in norm], "stale": stale,
                    "accepted": report.get("accepted", 0)}


def run_checks(checks, workers, serial=()):
    """Run independent checks concurrently and return their results in the
    declared order. The checks named in serial share a resource and run one
    at a time, in declared order, on one worker of their own, so none of them
    waits for another while holding a slot of the workers. Every check
    runs to its end; the first failure in declared order is the one raised."""
    from concurrent.futures import ThreadPoolExecutor
    with ThreadPoolExecutor(max_workers=workers) as pool, ThreadPoolExecutor(max_workers=1) as one:
        futures = [(name, (one if name in serial else pool).submit(run)) for name, run in checks]
        errors = []
        for _, future in futures:
            try:
                future.result()
            except BaseException as error:  # re-raised below, in order
                errors.append(error)
        if errors:
            raise errors[0]
        return [(name, future.result()) for name, future in futures]


def sbom_inventory(path):
    try:
        sbom = strict_json(Path(path).read_bytes())
    except (OSError, BundleError, ValueError):
        raise ReplayError("SBOM is missing or malformed") from None
    components = sbom.get("components") if isinstance(sbom, dict) else None
    if sbom.get("bomFormat") != "CycloneDX" or not isinstance(components, list) or not components:
        raise ReplayError("SBOM is empty or not CycloneDX")
    purls = sorted({c.get("purl", "") for c in components if isinstance(c, dict) and c.get("purl")})
    return purls


def check_syft(r, tools, private, root):
    out = private / "sbom-source.cdx.json"
    excludes = []
    for d in SKIP_DIRS:
        excludes += ["--exclude", "./" + d]
    r.run([tools / "syft", "scan", "dir:.", "--quiet", "--config", neutral_config(private), *excludes,
           "-o", "cyclonedx-json=" + str(out)])
    purls = sbom_inventory(out)
    if not any(p.startswith("pkg:golang/") for p in purls) or not any(p.startswith("pkg:npm/") for p in purls):
        raise ReplayError("source SBOM lacks the Go or npm inventory: a required parser was skipped")
    licenses = r.run([sys.executable, "-I", Path(root) / "scripts/check-licenses.py", out], allowed=(0, 1))
    return licenses.returncode == 0, {"components": len(purls), "purls_sha256": evidence(purls),
                                      "license_policy": licenses.returncode == 0, "sbom": str(out)}


def image_reference(archive):
    try:
        with tarfile.open(archive) as tar:
            names = set(tar.getnames())
    except (OSError, tarfile.TarError):
        raise ReplayError("image archive is unreadable") from None
    if "manifest.json" in names:
        return "docker-archive:" + str(archive)
    if "index.json" in names and "oci-layout" in names:
        return "oci-archive:" + str(archive)
    raise ReplayError("image archive is neither a Docker nor an OCI archive")


def check_image(r, tools, cache, private, archive, sha256, cancellation):
    archive = Path(archive).resolve()
    if not re.fullmatch(r"[0-9a-f]{64}", sha256 or ""):
        raise ReplayError("image archive needs its SHA-256")
    if digest_file(archive, cancellation=cancellation)["sha256"] != sha256:
        raise ReplayError("image archive differs from its declared SHA-256")
    ref = image_reference(archive)
    out = private / "trivy-image.json"
    # --input reads only the archive: no daemon and no registry lookup.
    r.run([tools / "trivy", "image", "--cache-dir", cache, *TRIVY_OFFLINE, "--quiet", "--scanners", "vuln",
           "--config", neutral_config(private),
           "--severity", "HIGH,CRITICAL", "--format", "json", "--output", out, "--input", archive])
    try:
        report = strict_json(out.read_bytes())
    except (OSError, BundleError, ValueError):
        raise ReplayError("trivy image produced no valid report") from None
    vulns = trivy_vulns(report)
    sbom = private / "sbom-image.cdx.json"
    r.run([tools / "syft", "scan", ref, "--quiet", "--config", neutral_config(private), "-o", "cyclonedx-json=" + str(sbom)])
    purls = sbom_inventory(sbom)
    if digest_file(archive, cancellation=cancellation)["sha256"] != sha256:
        raise ReplayError("image archive changed during the scan")
    return not vulns, {"archive_sha256": sha256, "vulnerabilities": [list(v) for v in vulns],
                       "components": len(purls), "purls_sha256": evidence(purls)}


BINARY_OSES = ("linux", "darwin", "windows")
BINARY_ARCHES = ("amd64", "arm64")
BINARY_MAIN = "github.com/m7gtw/gateway/cmd/gateway"


def assets_version(assets):
    """The release's version, as its files name it (the OpenAPI document,
    m7gtw-<version>-openapi.yaml, listed once in SHA256SUMS): the tag states
    it, not the tree. release_assets.verify then holds every file to it."""
    try:
        listed, _ = release_assets.read_sums(assets)
        found = {m.group(1) for name in listed
                 if (m := re.fullmatch(re.escape(release_assets.PRODUCT) + r"-(.+)-openapi\.yaml", name))}
        if len(found) != 1:
            raise ReplayError("the release assets name no single version")
        return release_assets.check_version(found.pop())
    except release_assets.AssetError:
        raise ReplayError("the release assets name no single version") from None


def declared_toolchain(root):
    """The Go toolchain go.mod declares: the one the release builds with
    (setup-go reads go.mod; scripts/test_release_assets.py ties the
    Dockerfile's Go image to it)."""
    try:
        found = re.search(r"^toolchain (go[0-9][0-9A-Za-z.]*)$", (Path(root) / "go.mod").read_text(encoding="utf-8"), re.M)
    except (OSError, ValueError):
        found = None
    if not found:
        raise ReplayError("go.mod declares no toolchain")
    return found.group(1)


def binary_settings(text):
    """The Go that built the binary, its main package and build settings,
    from `go version -m`."""
    lines = text.splitlines()
    built = re.fullmatch(r".*: (go\S+|devel\b.*)", lines[0]) if lines else None
    path, settings = "", {}
    for line in lines[1:]:
        fields = line.split()
        if len(fields) >= 2 and fields[0] == "path":
            path = fields[1]
        elif len(fields) >= 2 and fields[0] == "build" and "=" in fields[1]:
            key, _, value = fields[1].partition("=")
            settings[key] = value
    return (built.group(1) if built else ""), path, settings


def check_binaries(r, tools, cache, private, assets, sums_sha256, arch, version, cancellation):
    """The shipped executables of one architecture, as the image is scanned:
    HIGH/CRITICAL vulnerabilities by Trivy from the bundle's database, and a
    Go inventory by Syft. A binary Trivy or Syft did not read as a Go binary,
    or one built for another target, with other settings or by another Go
    than go.mod's toolchain, fails."""
    toolchain = declared_toolchain(r.root)
    assets = Path(assets).resolve()
    if not re.fullmatch(r"[0-9a-f]{64}", sums_sha256 or ""):
        raise ReplayError("release assets need the SHA-256 of their SHA256SUMS")
    if arch not in BINARY_ARCHES:
        raise ReplayError("release binaries are scanned for amd64 or arm64")
    out = private / "binaries"
    out.mkdir()
    digests = {}
    try:
        release_assets.verify(assets, version, sums_sha256)
        for goos in BINARY_OSES:
            data = release_assets.read_binary(assets / release_assets.archive_name(version, goos, arch), version)
            path = out / (goos + "-" + arch) / release_assets.binary_name(goos)
            path.parent.mkdir()
            path.write_bytes(data)
            path.chmod(0o755)
            digests[goos + "/" + arch] = hashlib.sha256(data).hexdigest()
    except release_assets.AssetError:
        raise ReplayError("release assets differ from their declared SHA256SUMS or layout") from None
    for goos in BINARY_OSES:
        cancellation.check()
        path = out / (goos + "-" + arch) / release_assets.binary_name(goos)
        built, main, settings = binary_settings(r.run(["go", "version", "-m", path]).stdout)
        if built != toolchain:
            raise ReplayError("a release binary was not built by the Go toolchain go.mod declares")
        if (main != BINARY_MAIN or settings.get("GOOS") != goos or settings.get("GOARCH") != arch
                or settings.get("CGO_ENABLED") != "0" or settings.get("-trimpath") != "true"):
            raise ReplayError("a release binary was not built for its target with the release settings")
    report_path, empty = private / "trivy-binaries.json", private / "empty-ignore-binaries"
    empty.write_text("")
    r.run([tools / "trivy", "rootfs", "--cache-dir", cache, *TRIVY_OFFLINE, "--quiet", "--scanners", "vuln",
           "--config", neutral_config(private), "--ignorefile", empty,
           "--severity", "HIGH,CRITICAL", "--format", "json", "--output", report_path, out])
    try:
        report = strict_json(report_path.read_bytes())
    except (OSError, BundleError, ValueError):
        raise ReplayError("trivy rootfs produced no valid report") from None
    if report.get("SchemaVersion") != 2:
        raise ReplayError("unsupported Trivy report schema")
    read = {res.get("Target") for res in report.get("Results") or [] if res.get("Type") == "gobinary"}
    wanted = {goos + "-" + arch + "/" + release_assets.binary_name(goos) for goos in BINARY_OSES}
    if not wanted <= read:
        raise ReplayError("trivy did not read a release binary as a Go binary")
    vulns = trivy_vulns(report)
    components, purls = {}, set()
    for goos in BINARY_OSES:
        sbom = private / ("sbom-binary-" + goos + "-" + arch + ".cdx.json")
        r.run([tools / "syft", "scan", "dir:" + str(out / (goos + "-" + arch)), "--quiet",
               "--config", neutral_config(private), "-o", "cyclonedx-json=" + str(sbom)])
        found = sbom_inventory(sbom)
        if not any(p.startswith("pkg:golang/") for p in found):
            raise ReplayError("the SBOM of a release binary has no Go inventory")
        components[goos + "/" + arch] = len(found)
        purls.update(goos + " " + p for p in found)
    if release_assets.read_sums(assets)[1] != sums_sha256:
        raise ReplayError("release assets changed during the scan")
    return not vulns, {"sums_sha256": sums_sha256, "binaries": digests, "vulnerabilities": [list(v) for v in vulns],
                       "components": components, "purls_sha256": evidence(sorted(purls))}


def replay(root, bundle, tools, output, *, modcache=None, image=None, image_sha256=None,
           assets=None, assets_sha256=None, assets_arch=None,
           network="deny", cancellation=None, toolchain=None, scope="all"):
    cancellation = cancellation or Cancellation()
    root, bundle, tools, output = (Path(p).absolute() for p in (root, bundle, tools, output))
    if network not in ("deny", "allow"):
        raise ReplayError("network must be deny or allow")
    if scope not in SCOPES:
        raise ReplayError("scope must be all or artifacts")
    if scope == "artifacts" and (image is None or assets is None):
        # Without both artifacts the scope would judge almost nothing.
        raise ReplayError("the artifacts scope needs the image archive and the release assets")
    if toolchain is None:
        # The pinned-input check (implicit scanner configuration, tool stamp)
        # belongs to the verdict, also when this script runs on its own.
        pinned = subprocess.run([sys.executable, "-I", str(root / "scripts/check-security-inputs.py"), "--tools", str(tools)],
                                capture_output=True, text=True, timeout=600)
        if pinned.returncode:
            raise ReplayError("security gate inputs are not pinned: run scripts/check-security-inputs.py --tools")
    manifest = check_bundle(root, bundle, tools, cancellation, toolchain)
    manifest_sha256 = hashlib.sha256((bundle / "manifest.json").read_bytes()).hexdigest()
    output.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory(prefix="m7gtw-security-replay-") as temporary:
        private = Path(temporary).resolve()
        if modcache is None:
            modcache = private / "modcache"
            prepare_modcache(root, modcache, private, cancellation)
        env = go_environment(private, Path(modcache).resolve())
        report = {"publication": bundle.name, "manifest_sha256": manifest_sha256, "network": network, "scope": scope,
                  "source": manifest["source"], "go_target": {"GOOS": "linux", "GOARCH": GOARCH, "CGO_ENABLED": "0"},
                  "go_platforms": [{"GOOS": goos, "GOARCH": goarch} for goos, goarch in GO_PLATFORMS] if scope == "all" else [],
                  "platform": {"os": platform.system(), "architecture": platform.machine()}, "checks": {}}
        if network == "deny":
            report["network_probe"] = prove_network_denied(env, cancellation)
        r = Runner(root, env, cancellation, network)
        # go.sum is enforced offline on the module cache before any analysis.
        r.run(["go", "mod", "verify"], timeout=600)
        cache = trivy_cache(bundle, private, cancellation)
        # The Trivy runs share one cache directory: run_checks runs the
        # TRIVY_CHECKS one at a time.
        checks = [("govulncheck", lambda: check_govulncheck(r, tools, bundle, manifest)),
                  ("gosec", lambda: check_gosec(r, tools, private)),
                  ("gosec-packages", lambda: check_gosec_packages(r, tools, private)),
                  ("deadcode", lambda: check_deadcode(r, tools)),
                  ("staticcheck", lambda: check_staticcheck(r, tools)),
                  ("gitleaks", lambda: check_gitleaks(r, tools)),
                  ("npm", lambda: check_npm(root, bundle, manifest)),
                  ("trivy-fs", lambda: check_trivy_fs(r, tools, cache, private)),
                  ("trivy-config", lambda: check_trivy_config(r, tools, cache, private, root)),
                  ("trivy-helm", lambda: check_trivy_helm(r, tools, cache, private, root)),
                  ("compose", lambda: check_compose(r, private, root)),
                  ("zizmor", lambda: check_zizmor(r, tools, private, root)),
                  ("syft", lambda: check_syft(r, tools, private, root))]
        if scope == "artifacts":
            checks = [(name, run) for name, run in checks if name in ARTIFACT_CHECKS]
        for goos, goarch in GO_PLATFORMS if scope == "all" else ():
            tag = goos + "-" + goarch
            packages = platform_packages(r, goos, goarch)
            checks += [("govulncheck-" + tag, lambda t=(goos, goarch): check_govulncheck(r, tools, bundle, manifest, *t)),
                       ("gosec-" + tag, lambda t=(goos, goarch), p=packages: check_gosec(r, tools, private, p, t)),
                       ("gosec-packages-" + tag,
                        lambda t=(goos, goarch), p=packages: check_gosec_packages(r, tools, private, p, t))]
        if image is not None:
            checks.append(("image", lambda: check_image(r, tools, cache, private, image, image_sha256, cancellation)))
        if assets is not None:
            version = assets_version(assets)
            checks.append(("binaries", lambda: check_binaries(r, tools, cache, private, assets, assets_sha256,
                                                              assets_arch, version, cancellation)))
        cancellation.check()
        for name, (passed, detail) in run_checks(checks, CHECK_WORKERS, TRIVY_CHECKS):
            if name == "syft":
                shutil.copyfile(detail.pop("sbom"), output / "sbom-source.cdx.json")
            report["checks"][name] = {"verdict": "pass" if passed else "fail",
                                      "evidence_sha256": evidence(detail), "detail": detail}
        # The bundle must be byte-identical after every scanner ran.
        check_bundle(root, bundle, tools, cancellation, toolchain)
    report["verdict"] = "pass" if all(c["verdict"] == "pass" for c in report["checks"].values()) else "fail"
    (output / ("replay-" + bundle.name + "-" + network + ".json")).write_bytes(canonical_json(report))
    return report


def _self_test():
    import json
    import os
    from pathlib import Path
    import stat
    import sys
    import tempfile
    import unittest
    import security_bundle as bundle
    import security_capture as capture

    replay = sys.modules[__name__]

    ROOT = Path(__file__).resolve().parent.parent

    TOOLCHAIN = {"go": "go version go1.0.0 test/test", "node": "v0.0.0", "npm": "0.0.0", "helm": "v0.0.0+g0000000"}

    SOURCE = {"head": "a" * 40, "index_sha256": "b" * 64, "clean": True}

    def script(path, body):
        path.write_text("#!/bin/sh\n" + body)
        path.chmod(path.stat().st_mode | stat.S_IXUSR)
        return path

    def npm_report(severity=None):
        counts = dict.fromkeys(("info", "low", "moderate", "high", "critical", "total"), 0)
        findings = {}
        if severity:
            counts[severity] = counts["total"] = 1
            findings = {"fixture": {
                "name": "fixture", "severity": severity, "isDirect": True, "range": "<2.0.0",
                "effects": [], "fixAvailable": False, "nodes": ["node_modules/fixture"],
                "via": [{"source": 1, "name": "fixture", "dependency": "fixture",
                         "title": "Synthetic advisory", "url": "https://example.invalid/advisory",
                         "severity": severity, "range": "<2.0.0"}],
            }}
        return {"auditReportVersion": 2, "vulnerabilities": findings,
                "metadata": {"vulnerabilities": counts, "dependencies": {
                    "prod": 2, "dev": 0, "optional": 0, "peer": 0, "peerOptional": 0, "total": 1}}}

    class Fixture(unittest.TestCase):
        def setUp(self):
            self.temp = tempfile.TemporaryDirectory()
            self.dir = Path(self.temp.name).resolve()
            self.tools = self.dir / "tools"
            self.tools.mkdir()
            for name in replay.SCANNERS:
                script(self.tools / name, "exit 0\n")
            self.private = self.dir / "private"
            self.private.mkdir()
            self.env = replay.go_environment(self.private, self.dir / "modcache")
            self.cancel = Cancellation()

        def tearDown(self):
            self.temp.cleanup()

        def runner(self, root=None):
            return replay.Runner(root or ROOT, self.env, self.cancel, "allow")

        def make_bundle(self, mutate=None, name="pub-1"):
            lock = replay.lock(ROOT)["advisories"]
            meta = {"purpose": "security-intelligence-capture-not-a-ship-verdict",
                    "inputs": capture.inputs(ROOT, self.cancel), "source": dict(SOURCE),
                    "tools": {n: bundle.digest_file(self.tools / n) for n in replay.SCANNERS}
                    | {k: {"version": v} for k, v in TOOLCHAIN.items()},
                    "sources": {"go": {"url": lock["go_vulndb"]["source"], "publisher_modified": "2026-01-01T00:00:00Z"},
                                "trivy": {"database_repository": lock["trivy_db"]["source"]},
                                "npm": {t: {"registry": lock["npm_registry"]["source"]} for t in replay.NPM_TREES}}}
            if mutate:
                mutate(meta)
            staging = self.dir / ("staging-" + name)
            (staging / "payload").mkdir(parents=True)
            (staging / "payload/marker.txt").write_text("synthetic advisory data")
            out = self.dir / "bundles"
            bundle.publish(staging, out, name, meta, self.cancel)
            return out / name

    class NetworkDenial(Fixture):

        @unittest.skipUnless(sys.platform == "darwin" or sys.platform.startswith("linux"), "platform without denial")
        def test_descendant_connection_is_denied_and_control_connects(self):
            try:
                proof = replay.prove_network_denied(self.env, self.cancel)
            except replay.ReplayError as error:
                if "listener unavailable" in str(error) or "control failed" in str(error):
                    if os.environ.get("SECURITY_REPLAY_REQUIRE_DENIAL") == "1":
                        raise
                    self.skipTest("host forbids the probe listener")
                raise
            self.assertTrue(proof["control_connected"])
            self.assertNotEqual(proof["denied_descendant_exit"], 0)

        def test_wrapper_that_does_not_deny_is_refused(self):
            try:
                replay.prove_network_denied(self.env, self.cancel, wrap=lambda argv: argv)
            except replay.ReplayError as error:
                if "listener unavailable" in str(error):
                    if os.environ.get("SECURITY_REPLAY_REQUIRE_DENIAL") == "1":
                        raise
                    self.skipTest("host forbids the probe listener")
                self.assertIn("not enforced", str(error))
            else:
                self.fail("a wrapper that does not deny was accepted")

    class BundleIdentity(Fixture):

        def check(self, path, source=SOURCE):
            return replay.check_bundle(ROOT, path, self.tools, self.cancel, TOOLCHAIN, dict(source))

        def test_exact_bundle_tools_and_toolchain_pass(self):
            self.assertEqual(self.check(self.make_bundle())["publication"], "pub-1")

        def test_altered_payload_fails_integrity(self):
            path = self.make_bundle()
            (path / "data/marker.txt").write_text("changed")
            with self.assertRaisesRegex(replay.ReplayError, "integrity"):
                self.check(path)

    class NpmReplay(Fixture):

        def tree(self, report, code):
            root, data = self.dir / "root", self.dir / "bundle"
            root.mkdir(parents=True, exist_ok=True)
            (root / ".npm-audit-exceptions.yaml").write_text("rules:\n")
            lockdoc = {"lockfileVersion": 3, "packages": {
                "": {"name": "root", "dependencies": {"fixture": "1.0.0"}},
                "node_modules/fixture": {"version": "1.0.0"},
            }}
            reports = data / "data/npm"
            reports.mkdir(parents=True, exist_ok=True)
            for t in replay.NPM_TREES:
                (root / t).mkdir(parents=True, exist_ok=True)
                (root / t / "package-lock.json").write_text(json.dumps(lockdoc))
                (reports / (t + ".json")).write_text(json.dumps(report))
            manifest = {"sources": {"npm": {t: {"settings": replay.NPM_SETTINGS, "exit_code": code,
                                                "dependencies": 1,
                                                "vulnerabilities": report["metadata"]["vulnerabilities"]}
                                            for t in replay.NPM_TREES}}}
            return root, data, manifest

        def test_clean_recorded_reports_pass(self):
            ok, detail = replay.check_npm(*self.tree(npm_report(), code=0))
            self.assertTrue(ok)
            self.assertEqual(detail["web"]["vulnerabilities"]["total"], 0)

        def test_low_or_higher_finding_fails_the_verdict(self):
            for severity in ("low", "moderate", "high", "critical"):
                ok, detail = replay.check_npm(*self.tree(npm_report(severity), code=1))
                self.assertFalse(ok, severity)
                self.assertEqual(detail["web"]["findings"], ["fixture"])

    suite = unittest.TestSuite([
        NetworkDenial('test_descendant_connection_is_denied_and_control_connects'),
        NetworkDenial('test_wrapper_that_does_not_deny_is_refused'),
        BundleIdentity('test_altered_payload_fails_integrity'),
        BundleIdentity('test_exact_bundle_tools_and_toolchain_pass'),
        NpmReplay('test_clean_recorded_reports_pass'),
        NpmReplay('test_low_or_higher_finding_fails_the_verdict'),
    ])
    return 0 if unittest.TextTestRunner(verbosity=2).run(suite).wasSuccessful() else 1


if __name__ == "__main__":
    import sys

    if sys.argv[1:] == ["--self-test"]:
        raise SystemExit(_self_test())
