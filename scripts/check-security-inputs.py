#!/usr/bin/env python3
"""Fail when an input of the security gate is not pinned.

The gate's verdict depends on the scanners, their rule sets and policies, and
the advisory data they read. scripts/security-inputs.lock.json pins all of
them; this check proves, offline and with the standard library alone, that:

  tools       every scanner the scan script runs is in the lock with an exact
              version; Go tools carry their module checksum (h1:, as in the Go
              checksum database) and release archives a SHA-256 for every
              supported platform; the installer's version lines, the scan
              script's tool list and the capture's module map agree with it
  installer   scripts/install-security-tools.sh reads the lock and verifies
              each module checksum and archive digest against it, never a
              checksum file downloaded next to the archive, and never @latest
  policies    the rule and policy files (secret-scan exceptions, accepted
              misconfigurations, license policy, scanner flags) match their
              pinned SHA-256, so a rule change is a deliberate lock update,
              and the advisory capture binds each of them
  advisories  each advisory source equals the one the capture fetches; the
              data itself is refreshed and pinned per publication by its
              manifest SHA-256, never stored in the lock
  snapshots   the malicious-packages records are pinned by their source
              commit and the SHA-256 of each database built from it

With --tools DIR it also proves the installed scanners are the ones the
installer verified for this lock: each binary's SHA-256 against the
installer's stamp, each Go tool's embedded module path, version and checksum
without replaced modules or link-time flags (go version -m), and each
release tool's reported version. The release scan runs it so a stale or
replaced tool cannot produce a verdict.

Scanner configuration loaded implicitly where the scan runs (.trivyignore
and trivy.yaml at the root, .npmrc of the audited packages, staticcheck.conf
in any package) must be pinned too.

With --tools DIR --only TOOL (repeatable) it proves only the named tools:
a Go tool from the module its binary embeds, without the stamp (the dead
code check of every gate mode, scripts/dead-code.sh, needs two of the tools,
not the whole set); a release tool by the stamp's SHA-256 and the version it
reports (zizmor, for the workflow lint of every gate mode).

Usage: check-security-inputs.py [--root DIR] [--tools DIR [--only TOOL]...] [--write-policy-digests]
"""
import argparse
import ast
import hashlib
import json
import os
import re
import subprocess
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
LOCK = "scripts/security-inputs.lock.json"
PLATFORMS = ("darwin/arm64", "darwin/amd64", "linux/amd64", "linux/arm64")
GO_SUM = re.compile(r"^h1:[A-Za-z0-9+/]{43}=$")
SHA256 = re.compile(r"^[a-f0-9]{64}$")
GO_VERSION = re.compile(r"^v[0-9]+\.[0-9]+\.[0-9]+$")
RELEASE_VERSION = re.compile(r"^[0-9]+\.[0-9]+\.[0-9]+$")
REQUIRED_POLICIES = (".gitleaks.toml", ".trivyignore.yaml", "scripts/check-licenses.py",
                     "scripts/security-scan.sh", "scripts/security_secrets.py", "web/.npmrc",
                     "scripts/security_replay.py", "scripts/replay-security-inputs.py",
                     # Also part of the binaries verdict: security_replay.py
                     # reads the executables it scans out of the release
                     # archives with release_assets.verify and read_binary.
                     "scripts/release_assets.py",
                     # The dead code check and the two lists that decide
                     # what it accepts and what it skips.
                     "scripts/dead-code.sh", "scripts/dead-code-allow.txt", "scripts/test-support-packages.txt",
                     # The Compose rules and their accepted findings, and the
                     # Helm profiles that decide what of the chart is scanned.
                     ".compose-exceptions.yaml", "scripts/check-compose.py", "internal/composecheck/check.go", "internal/composecheck/exceptions.go", "deploy/helm/security-scan/bundled.yaml", "deploy/helm/security-scan/external.yaml",
                     # Also part of the Compose verdict: check-compose.py builds the
                     # offline document with offline_bundle.compose_document, and
                     # cmd/composecheck (with internal/lazyregexp) decides its exit.
                     "scripts/offline_bundle.py", "cmd/composecheck/main.go", "internal/lazyregexp/lazyregexp.go",
                     # The workflow lint: its flags and inputs, and its accepted findings.
                     "scripts/check-workflows.py", ".zizmor-exceptions.yaml",
                     # The malicious-packages check: its scanner flags and what it
                     # accepts as a verdict (its data pin is the lock's snapshots).
                     "scripts/check-malicious-packages.py",
                     # The npm audit verdict and its accepted advisories.
                     "scripts/npm_audit.py", ".npm-audit-exceptions.yaml")
# The documentation site's npm settings: its dependency audit runs in this
# repository only, where the site is built.
REQUIRED_POLICIES += ("docs-site/.npmrc",)
# Configuration the scanners load implicitly from where the scan runs them:
# Trivy from the project root (its working directory), npm audit from the
# root and the two audited packages, staticcheck from any Go package
# directory. Any such file must be pinned as a policy, or it could silently
# suppress findings (a .trivyignore, ignore-unfixed in trivy.yaml, a registry
# or omit= in an .npmrc).
IMPLICIT_FILES = (".trivyignore", ".trivyignore.yaml", "trivy.yaml", "trivy.yml", ".npmrc",
                  "web/.npmrc", ".syft.yaml", ".syft.yml", ".syft/config.yaml",
                  ".syft/config.yml")
IMPLICIT_FILES += ("docs-site/.npmrc",)
SKIP_DIRS = {".git", "node_modules", "dist", "test-results", ".venv", "docs-internal"}
STAMP = "security-inputs.stamp.json"
ADVISORY_CONSTANTS = {"go_vulndb": "GO_DATABASE", "trivy_db": "TRIVY_DATABASE",
                      "trivy_checks": "TRIVY_CHECKS", "npm_registry": "NPM_REGISTRY"}


def strict_json(text):
    def pairs(items):
        out = {}
        for key, value in items:
            if key in out:
                raise ValueError("duplicate key " + key)
            out[key] = value
        return out
    return json.loads(text, object_pairs_hook=pairs)


def digest(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


def module_constants(source):
    """Top-level literal assignments of a Python module, without importing it."""
    out = {}
    for node in ast.parse(source).body:
        if isinstance(node, ast.Assign) and len(node.targets) == 1 and isinstance(node.targets[0], ast.Name):
            try:
                out[node.targets[0].id] = ast.literal_eval(node.value)
            except ValueError:
                pass
    return out


def check(root):
    errors = []
    try:
        lock = strict_json((root / LOCK).read_text(encoding="utf-8"))
    except (OSError, ValueError) as error:
        return [f"{LOCK}: unreadable or invalid JSON ({error})"]
    if lock.get("schema") != 1 or set(lock) - {"schema", "comment", "tools", "policies", "advisories", "snapshots"}:
        return [f"{LOCK}: schema must be 1 with tools, policies, advisories and snapshots only"]
    tools = lock.get("tools") or {}
    if not isinstance(tools, dict) or not tools:
        return [f"{LOCK}: no tools pinned"]

    for name, tool in tools.items():
        where = f"{LOCK}: tool {name}"
        if not isinstance(tool, dict):
            errors.append(f"{where}: not an object")
            continue
        kind, version = tool.get("kind"), tool.get("version", "")
        if kind == "go":
            if set(tool) != {"kind", "version", "module", "package", "sum"}:
                errors.append(f"{where}: a Go tool has exactly kind, version, module, package and sum")
            if not GO_VERSION.match(str(version)):
                errors.append(f"{where}: version {version!r} is not an exact vMAJOR.MINOR.PATCH")
            module, package = str(tool.get("module", "")), str(tool.get("package", ""))
            if not module or not (package == module or package.startswith(module + "/")):
                errors.append(f"{where}: package must be inside its module")
            if not GO_SUM.match(str(tool.get("sum", ""))):
                errors.append(f"{where}: sum is not a Go module checksum (h1:...)")
        elif kind == "release":
            if set(tool) != {"kind", "version", "url", "archives"}:
                errors.append(f"{where}: a release tool has exactly kind, version, url and archives")
            if not RELEASE_VERSION.match(str(version)):
                errors.append(f"{where}: version {version!r} is not an exact MAJOR.MINOR.PATCH")
            url = str(tool.get("url", ""))
            if not url.startswith("https://") or version not in url:
                errors.append(f"{where}: url must be https and name the pinned version")
            archives = tool.get("archives") or {}
            if not isinstance(archives, dict) or set(archives) != set(PLATFORMS):
                errors.append(f"{where}: archives must cover exactly {', '.join(PLATFORMS)}")
                archives = archives if isinstance(archives, dict) else {}
            for platform, archive in archives.items():
                if not isinstance(archive, dict) or set(archive) != {"file", "sha256"}:
                    errors.append(f"{where} {platform}: archive has exactly file and sha256")
                    continue
                # The URL names the version (checked above); some projects
                # name their archives by platform only.
                if not archive["file"] or "/" in str(archive["file"]):
                    errors.append(f"{where} {platform}: archive file must be a bare name")
                if not SHA256.match(str(archive["sha256"])):
                    errors.append(f"{where} {platform}: sha256 is not a lowercase hex digest")
        else:
            errors.append(f"{where}: kind must be go or release")

    # The scan script's tool list is the set of scanners that decide the verdict.
    scan = (root / "scripts/security-scan.sh").read_text(encoding="utf-8")
    listed = re.search(r"^for tool in ([a-z ]+); do$", scan, re.M)
    scanned = set(listed.group(1).split()) if listed else set()
    if scanned != set(tools):
        errors.append(f"scripts/security-scan.sh runs {sorted(scanned)} but the lock pins {sorted(tools)}")

    installer = (root / "scripts/install-security-tools.sh").read_text(encoding="utf-8")
    pins = dict(re.findall(r"^([A-Z]+)=(\S+)$", installer, re.M))
    for name, tool in tools.items():
        key = name.upper()
        if pins.get(key) != tool.get("version"):
            errors.append(f"scripts/install-security-tools.sh: {key}={pins.get(key)} does not match the lock's {tool.get('version')}")
        if tool.get("kind") == "go":
            line = f'GOBIN="$dir" go install "{tool.get("package")}@${key}"'
            if line not in installer:
                errors.append(f"scripts/install-security-tools.sh: {name} is not installed as {line}")
            if f'go_check {name} "${key}"' not in installer:
                errors.append(f"scripts/install-security-tools.sh: {name} module checksum is not checked against the lock")
    for marker, reason in ((LOCK.split("/")[-1], "must read the pinned digests from the lock"),
                           ("go mod download -json", "must check each Go module checksum before installing")):
        if marker not in installer:
            errors.append(f"scripts/install-security-tools.sh: {reason}")
    if re.search(r"@latest|_checksums\.txt|checksums\.txt", installer):
        errors.append("scripts/install-security-tools.sh: uses @latest or trusts a downloaded checksum file")

    capture = module_constants((root / "scripts/security_capture.py").read_text(encoding="utf-8"))
    go_tools = {n: t for n, t in tools.items() if t.get("kind") == "go"}
    captured = capture.get("GO_TOOLS", {})
    if {n: (n.upper(), t.get("module")) for n, t in go_tools.items()} != captured:
        errors.append("scripts/security_capture.py: GO_TOOLS does not name the lock's Go tools and modules")

    policies = lock.get("policies") or {}
    inputs = set(capture.get("INPUTS", ()))
    if not isinstance(policies, dict) or not policies:
        errors.append(f"{LOCK}: no policies pinned")
        policies = {}
    for path, want in policies.items():
        file = root / path
        if not file.is_file():
            errors.append(f"{LOCK}: policy {path} does not exist")
            continue
        if not SHA256.match(str(want)):
            errors.append(f"{LOCK}: policy {path} digest is not a lowercase hex SHA-256")
        elif digest(file) != want:
            errors.append(f"{path}: changed since it was pinned; review the rule change and run "
                          "scripts/check-security-inputs.py --write-policy-digests")
        # The capture runs npm with neutral configuration and never reads a
        # project .npmrc (it may hold credentials); the lock alone pins it.
        if path not in inputs and not path.endswith(".npmrc"):
            errors.append(f"scripts/security_capture.py: INPUTS does not bind policy {path}")
    for path in REQUIRED_POLICIES:
        if path not in policies:
            errors.append(f"{LOCK}: required policy {path} is not pinned")
    for path in implicit_configs(root):
        if path not in policies:
            errors.append(f"{path}: scanner configuration loaded implicitly is not pinned in {LOCK}")

    advisories = lock.get("advisories") or {}
    if not isinstance(advisories, dict) or set(advisories) != set(ADVISORY_CONSTANTS):
        errors.append(f"{LOCK}: advisories must be exactly {', '.join(sorted(ADVISORY_CONSTANTS))}")
        advisories = advisories if isinstance(advisories, dict) else {}
    for name, entry in advisories.items():
        if not isinstance(entry, dict) or set(entry) != {"source", "pin"} or entry.get("pin") != "publication_manifest":
            errors.append(f"{LOCK}: advisory {name} needs source and pin publication_manifest")
            continue
        constant = ADVISORY_CONSTANTS.get(name)
        if constant and capture.get(constant) != entry["source"]:
            errors.append(f"scripts/security_capture.py: {constant} is not the lock's {name} source")

    # The one data snapshot pinned here: the malicious-packages records, by
    # source commit and by the digest of each database built from it. The
    # check that reads it owns the shape (scripts/check-malicious-packages.py).
    snapshots = lock.get("snapshots")
    if not isinstance(snapshots, dict) or set(snapshots) != {"malicious_packages"}:
        errors.append(f"{LOCK}: snapshots must be exactly malicious_packages")
    else:
        try:
            problems = malicious_packages_check(root).pin_problems(snapshots["malicious_packages"])
        except (OSError, ImportError, SyntaxError, AttributeError) as error:
            problems = [f"scripts/check-malicious-packages.py could not be loaded ({error})"]
        errors.extend(f"{LOCK}: {problem}" for problem in problems)
    return errors


def malicious_packages_check(root):
    """The malicious-packages check as a module: it owns its pin's shape."""
    import importlib.util
    spec = importlib.util.spec_from_file_location("check_malicious_packages", root / "scripts/check-malicious-packages.py")
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def implicit_configs(root):
    found = [rel for rel in IMPLICIT_FILES if (root / rel).is_file()]
    for dirpath, dirnames, filenames in os.walk(root):
        dirnames[:] = [d for d in dirnames if d not in SKIP_DIRS]
        if "staticcheck.conf" in filenames:
            found.append(os.path.relpath(os.path.join(dirpath, "staticcheck.conf"), root).replace(os.sep, "/"))
    return sorted(found)


def tools_fingerprint(lock):
    """Identity of the tool pins alone: policy re-pins do not force a reinstall."""
    return hashlib.sha256(json.dumps(lock["tools"], sort_keys=True, separators=(",", ":")).encode()).hexdigest()


def check_installed(root, tools_dir):
    """Installed binaries must be the ones the installer verified for this lock.

    The installer writes a stamp with the SHA-256 of each binary it placed
    after verifying the module checksum or archive digest; a binary replaced
    or left from another pin set no longer matches. Go binaries must also
    embed the pinned module without replaced dependencies or link-time flags,
    and release binaries must report the pinned version.
    """
    errors = []
    lock = strict_json((root / LOCK).read_text(encoding="utf-8"))
    env = {"PATH": "/usr/bin:/bin:/usr/local/bin:/opt/homebrew/bin", "HOME": str(tools_dir)}
    try:
        stamp = strict_json((tools_dir / STAMP).read_text(encoding="utf-8"))
    except (OSError, ValueError):
        return [f"{tools_dir / STAMP}: missing or invalid; run scripts/install-security-tools.sh"]
    if stamp.get("tools_sha256") != tools_fingerprint(lock):
        return [f"{tools_dir}: installed for other tool pins; run scripts/install-security-tools.sh"]
    for name, tool in lock["tools"].items():
        binary = tools_dir / name
        if not binary.is_file():
            errors.append(f"{binary}: not installed; run scripts/install-security-tools.sh")
            continue
        if digest(binary) != stamp.get("binaries", {}).get(name):
            errors.append(f"{binary}: differs from the binary the installer verified")
            continue
        try:
            if tool["kind"] == "go":
                errors.extend(go_identity(binary, tool))
            elif release_version(binary, name, env) != tool["version"]:
                errors.append(f"{binary}: reports a version other than the pinned {tool['version']}")
        except (OSError, subprocess.SubprocessError, ValueError):
            errors.append(f"{binary}: could not be identified")
    return errors


def release_version(binary, name, env):
    """The version a release tool reports about itself."""
    if name == "zizmor":
        out = subprocess.run([str(binary), "--version"], capture_output=True, text=True, timeout=60,
                             check=True, env=env).stdout.strip()
        return out.removeprefix("zizmor ") if out.startswith("zizmor ") else None
    args = ["version", "--format", "json"] if name == "trivy" else ["version", "-o", "json"]
    data = json.loads(subprocess.run([str(binary), *args], capture_output=True, text=True, timeout=60,
                                     check=True, env=env).stdout)
    return data.get("Version", data.get("version"))


def go_identity(binary, tool):
    """A Go binary embeds the pinned module, without replaced dependencies or
    link-time flags."""
    errors = []
    out = subprocess.run(["go", "version", "-m", str(binary)], capture_output=True, text=True,
                         timeout=60, check=True).stdout
    lines = out.splitlines()
    want = f"\tmod\t{tool['module']}\t{tool['version']}\t{tool['sum']}"
    if want not in lines:
        errors.append(f"{binary}: is not {tool['module']}@{tool['version']} with the pinned checksum")
    if any(line.startswith("\t=>") or line.startswith("\tbuild\t-ldflags=")
           or (line.startswith("\tbuild\t-tags=") and line.strip() != "build\t-tags=") for line in lines):
        errors.append(f"{binary}: was built with replaced modules or link-time flags")
    return errors


def check_release_tools(root, tools_dir, names):
    """The named release tools are the binaries the installer verified.

    A release binary embeds nothing to prove where it came from, so its
    SHA-256 must equal the installer's stamp for the current pins, and it
    must report the pinned version. The workflow lint of every gate mode
    runs zizmor this way.
    """
    errors = []
    lock = strict_json((root / LOCK).read_text(encoding="utf-8"))
    env = {"PATH": "/usr/bin:/bin:/usr/local/bin:/opt/homebrew/bin", "HOME": str(tools_dir)}
    try:
        stamp = strict_json((tools_dir / STAMP).read_text(encoding="utf-8"))
    except (OSError, ValueError):
        return [f"{tools_dir / STAMP}: missing or invalid; run scripts/install-security-tools.sh"]
    if stamp.get("tools_sha256") != tools_fingerprint(lock):
        return [f"{tools_dir}: installed for other tool pins; run scripts/install-security-tools.sh"]
    for name in names:
        tool = lock["tools"].get(name)
        binary = tools_dir / name
        if tool is None or tool.get("kind") != "release":
            errors.append(f"{name}: not a release tool pinned in {LOCK}")
        elif not binary.is_file():
            errors.append(f"{binary}: not installed; run scripts/install-security-tools.sh")
        elif digest(binary) != stamp.get("binaries", {}).get(name):
            errors.append(f"{binary}: differs from the binary the installer verified")
        else:
            try:
                if release_version(binary, name, env) != tool["version"]:
                    errors.append(f"{binary}: reports a version other than the pinned {tool['version']}")
            except (OSError, subprocess.SubprocessError, ValueError):
                errors.append(f"{binary}: could not be identified")
    return errors


def check_go_tools(root, tools_dir, names):
    """The named Go tools are installed at the lock's pins.

    The dead code check runs in every gate mode with two of the tools; it
    proves their identity from the module, version and checksum each binary
    embeds, without the installer's stamp over the whole set, which the
    release scan requires (check_installed).
    """
    errors = []
    lock = strict_json((root / LOCK).read_text(encoding="utf-8"))
    for name in names:
        tool = lock["tools"].get(name)
        binary = tools_dir / name
        if tool is None or tool.get("kind") != "go":
            errors.append(f"{name}: not a Go tool pinned in {LOCK}")
        elif not binary.is_file():
            errors.append(f"{binary}: not installed; run scripts/install-security-tools.sh")
        else:
            try:
                errors.extend(go_identity(binary, tool))
            except (OSError, subprocess.SubprocessError):
                errors.append(f"{binary}: could not be identified")
    return errors


def write_policy_digests(root):
    """Re-pin the listed policies and say which digests changed, for review."""
    path = root / LOCK
    lock = strict_json(path.read_text(encoding="utf-8"))
    text = path.read_text(encoding="utf-8")
    for policy, old in lock.get("policies", {}).items():
        file = root / policy
        if not file.is_file():
            print(f"{policy}: does not exist; remove it from {LOCK} first", file=sys.stderr)
            return False
        new = digest(file)
        if new != old:
            print(f"{policy}: {old} -> {new}")
            text = re.sub(r'("' + re.escape(policy) + r'": ")[a-f0-9]{64}(")', r"\g<1>" + new + r"\g<2>", text)
    path.write_text(text, encoding="utf-8")
    return True


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--root", type=Path, default=ROOT)
    parser.add_argument("--tools", type=Path, help="also verify the installed scanners in this directory")
    parser.add_argument("--only", action="append", metavar="TOOL",
                        help="with --tools: verify only this tool: a Go tool by the module it embeds, "
                             "a release tool by the stamp and its version (repeatable)")
    parser.add_argument("--write-policy-digests", action="store_true",
                        help="re-pin the digests of the listed policy files after a reviewed change")
    args = parser.parse_args(argv)
    root = args.root.resolve()
    if args.write_policy_digests and not write_policy_digests(root):
        return 1
    errors = check(root)
    if args.only and not args.tools:
        parser.error("--only needs --tools")
    if not errors and args.tools and args.only:
        kinds = {n: t.get("kind") for n, t in strict_json((root / LOCK).read_text(encoding="utf-8"))["tools"].items()}
        release = [n for n in args.only if kinds.get(n) == "release"]
        go = [n for n in args.only if n not in release]
        errors = (check_go_tools(root, args.tools, go) if go else []) + \
            (check_release_tools(root, args.tools, release) if release else [])
    elif not errors and args.tools:
        errors = check_installed(root, args.tools)
    for error in errors:
        print(error, file=sys.stderr)
    if errors:
        print(f"{len(errors)} unpinned or drifted security gate input(s)", file=sys.stderr)
        return 1
    print("security gate inputs pinned")
    return 0


def _self_test():
    import io
    import json
    import os
    import shutil
    import tempfile
    import unittest
    from contextlib import redirect_stderr, redirect_stdout
    from pathlib import Path

    ROOT = Path(__file__).resolve().parent.parent

    checker = sys.modules[__name__]

    policies = checker.strict_json((ROOT / checker.LOCK).read_text(encoding="utf-8"))["policies"]
    files = (checker.LOCK, "scripts/install-security-tools.sh", "scripts/security_capture.py", *policies)

    class CheckSecurityInputs(unittest.TestCase):

        def setUp(self):
            self.tmp = tempfile.TemporaryDirectory()
            self.root = Path(self.tmp.name)
            for rel in files:
                (self.root / rel).parent.mkdir(parents=True, exist_ok=True)
                shutil.copyfile(ROOT / rel, self.root / rel)

        def tearDown(self):
            self.tmp.cleanup()

        def lock(self):
            return json.loads((self.root / checker.LOCK).read_text())

        def write_lock(self, lock):
            (self.root / checker.LOCK).write_text(json.dumps(lock, indent=2))

        def edit(self, rel, old, new):
            path = self.root / rel
            text = path.read_text()
            self.assertIn(old, text)
            path.write_text(text.replace(old, new, 1))

        def errors(self):
            return "\n".join(checker.check(self.root))

        def test_repository_inputs_are_pinned(self):
            self.assertEqual(checker.check(ROOT), [])
            self.assertEqual(self.errors(), "")

        def test_missing_checksums_and_platform_digests_fail(self):
            lock = self.lock()
            del lock["tools"]["gosec"]["sum"]
            lock["tools"]["syft"]["archives"].pop("linux/arm64")
            lock["tools"]["trivy"]["archives"]["darwin/arm64"]["sha256"] = "ABC"
            self.write_lock(lock)
            text = self.errors()
            self.assertIn("gosec: a Go tool has exactly", text)
            self.assertIn("gosec: sum is not a Go module checksum", text)
            self.assertIn("syft: archives must cover exactly", text)
            self.assertIn("trivy darwin/arm64: sha256 is not", text)
            lock = self.lock()
            lock["tools"]["zizmor"]["archives"]["linux/amd64"]["file"] = "../zizmor.tar.gz"
            lock["tools"]["zizmor"]["url"] = "https://github.com/zizmorcore/zizmor/releases/download/latest"
            self.write_lock(lock)
            text = self.errors()
            self.assertIn("zizmor linux/amd64: archive file must be a bare name", text)
            self.assertIn("zizmor: url must be https and name the pinned version", text)

        def test_rule_set_drift_fails_until_repinned(self):
            self.edit(".gitleaks.toml", "\n", "\n# widened exception\n")
            self.assertIn(".gitleaks.toml: changed since it was pinned", self.errors())
            stderr = io.StringIO()
            with redirect_stdout(io.StringIO()), redirect_stderr(stderr):
                status = checker.main(["--root", str(self.root), "--write-policy-digests"])
            self.assertEqual(status, 0, stderr.getvalue())
            self.assertEqual(self.errors(), "")

        def stamped(self, tools, names, swap=None):
            """A tools directory of symlinks with the stamp the installer would write."""
            target = self.root / "tools"
            if target.exists():
                shutil.rmtree(target)
            target.mkdir()
            for name in names:
                os.symlink(tools / (swap or {}).get(name, name), target / name)
            lock = self.lock()
            stamp = {"tools_sha256": checker.tools_fingerprint(lock),
                     "binaries": {n: checker.digest(target / n) for n in names}}
            (target / checker.STAMP).write_text(json.dumps(stamp))
            return target

        def test_installed_tools_must_be_the_verified_pinned_ones(self):
            tools = Path(os.environ.get("SECURITY_TOOLS", str(Path.home() / ".cache/m7gtw-tooling/bin")))
            names = list(self.lock()["tools"])
            if not all((tools / name).is_file() for name in names) or not shutil.which("go"):
                if os.environ.get("SECURITY_INPUTS_REQUIRE_TOOLS"):
                    self.fail("pinned security tools are required")
                self.skipTest("SKIP installed-tool identity: pinned security tools not installed")
            good = self.stamped(tools, names)
            self.assertEqual(checker.check_installed(self.root, good), [])
            # A binary replaced after installation no longer matches the stamp.
            (good / "syft").unlink()
            (good / "syft").write_text('#!/bin/sh\necho \'{"version":"1.55.0"}\'\n')
            self.assertIn("syft: differs from the binary the installer verified",
                          "\n".join(checker.check_installed(self.root, good)))
            # A stamp that agrees with a wrong binary still fails the identity checks.
            wrong = self.stamped(tools, names, swap={"govulncheck": "gosec", "syft": "trivy"})
            text = "\n".join(checker.check_installed(self.root, wrong))
            self.assertIn("govulncheck: is not golang.org/x/vuln@v1.9.0", text)
            self.assertIn("syft: ", text)
            # Missing binaries, missing stamps and stamps of other pins fail closed.
            (wrong / "staticcheck").unlink()
            self.assertIn("staticcheck: not installed", "\n".join(checker.check_installed(self.root, wrong)))
            (wrong / checker.STAMP).write_text(json.dumps({"tools_sha256": "0" * 64, "binaries": {}}))
            self.assertIn("installed for other tool pins", "\n".join(checker.check_installed(self.root, wrong)))
            (wrong / checker.STAMP).unlink()
            self.assertIn("missing or invalid", "\n".join(checker.check_installed(self.root, wrong)))

    suite = unittest.TestSuite([
        CheckSecurityInputs('test_installed_tools_must_be_the_verified_pinned_ones'),
        CheckSecurityInputs('test_missing_checksums_and_platform_digests_fail'),
        CheckSecurityInputs('test_repository_inputs_are_pinned'),
        CheckSecurityInputs('test_rule_set_drift_fails_until_repinned'),
    ])
    return 0 if unittest.TextTestRunner(verbosity=2).run(suite).wasSuccessful() else 1


if __name__ == "__main__":
    import sys

    if sys.argv[1:] == ["--self-test"]:
        raise SystemExit(_self_test())

    sys.exit(main())
