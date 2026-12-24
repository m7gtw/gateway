#!/usr/bin/env python3
"""GitHub Actions security lint: zizmor over every workflow of this tree.

zizmor reads a workflow the way an attacker would: template injection into
shell, excessive or undocumented permissions, credentials persisted by a
checkout, dangerous triggers, cache poisoning of a run that gates or makes a
release, unpinned actions and images, impostor references. Every gate mode
runs it, and the release scan replays it with the network denied.

The inputs are every workflow and Dependabot file under .github/ and the
public repository's own workflows kept in scripts/public-export/ (the export
places them under .github/workflows/ there). No input found is a failure.

zizmor runs pinned (scripts/security-inputs.lock.json, installed by
scripts/install-security-tools.sh), offline, with the pedantic persona and
strict collection, with no configuration file and no inline ignore comment
honoured (--no-config --no-ignores): the only accepted findings are the
entries of .zizmor-exceptions.yaml, in the format of the Semgrep exceptions
(scripts/semgrep-scan.py): per rule, the exact files with the number of
findings read and accepted there, and a statement of why each is a false
positive. One more finding fails, and so does an entry that accepts more
than exist (stale).

Exit status: 0 clean, 1 an unaccepted finding or a stale exception, 2 no
verdict (missing or wrong tool, no input, malformed output or exceptions).

Usage: check-workflows.py [--root DIR] [--tools DIR] [--json OUT]
"""
import argparse
import importlib.util
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile

ROOT = Path(__file__).resolve().parent.parent
LOCK = "scripts/security-inputs.lock.json"
EXCEPTIONS = ".zizmor-exceptions.yaml"
PERSONA = "pedantic"
INPUT_GLOBS = (".github/workflows/*.yml", ".github/workflows/*.yaml", ".github/dependabot.yml",
               ".github/dependabot.yaml", "scripts/public-export/*.yml", "scripts/public-export/*.yaml")
# zizmor's exit statuses: 0 no finding, 10 to 14 findings by highest severity.
FINDINGS_EXIT = range(10, 15)


class NoVerdict(Exception):
    pass


def semgrep_exceptions():
    spec = importlib.util.spec_from_file_location("semgrep_scan", Path(__file__).with_name("semgrep-scan.py"))
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def inputs(root):
    """Workflow and Dependabot files, as paths relative to root, sorted."""
    found = set()
    for pattern in INPUT_GLOBS:
        for path in Path(root).glob(pattern):
            if not path.is_file():
                continue
            rel = path.relative_to(root).as_posix()
            # scripts/public-export/ also holds the public change log stand-ins:
            # only its workflows are inputs.
            if rel.startswith("scripts/public-export/") and not re.search(r"(?m)^jobs:", path.read_text(encoding="utf-8")):
                continue
            found.add(rel)
    return sorted(found)


def pinned_version(root):
    try:
        return json.loads((Path(root) / LOCK).read_text(encoding="utf-8"))["tools"]["zizmor"]["version"]
    except (OSError, ValueError, KeyError, TypeError):
        raise NoVerdict(f"{LOCK} pins no zizmor") from None


def environment(home):
    """Nothing ambient reaches zizmor: no ZIZMOR_* setting, no token."""
    return {"PATH": "/usr/bin:/bin", "HOME": str(home), "NO_COLOR": "1", "LC_ALL": "C"}


def run_zizmor(root, binary, files):
    with tempfile.TemporaryDirectory(prefix="m7gtw-zizmor-") as home:
        env = environment(home)
        version = subprocess.run([str(binary), "--version"], capture_output=True, text=True, env=env, timeout=60)
        want = pinned_version(root)
        if version.returncode != 0 or version.stdout.strip() != f"zizmor {want}":
            raise NoVerdict(f"{binary} is not zizmor {want}; run scripts/install-security-tools.sh")
        result = subprocess.run([str(binary), "--offline", "--no-config", "--no-ignores", "--no-progress",
                                 "--color", "never", "--persona", PERSONA, "--strict-collection",
                                 "--format", "json", "--", *files],
                                cwd=root, capture_output=True, text=True, env=env, timeout=300)
    if result.returncode != 0 and result.returncode not in FINDINGS_EXIT:
        raise NoVerdict(f"zizmor failed with exit status {result.returncode}: {result.stderr.strip()[-400:]}")
    try:
        raw = json.loads(result.stdout)
        findings = []
        for finding in raw:
            primary = [loc for loc in finding["locations"] if loc["symbolic"]["kind"] == "Primary"]
            where = primary[0] if primary else finding["locations"][0]
            path = where["symbolic"]["key"]["Local"]["verbatim_path"]
            line = where["concrete"]["location"]["start_point"]["row"] + 1
            findings.append({"rule": finding["ident"], "path": path, "line": line,
                             "severity": finding["determinations"]["severity"], "description": finding["desc"]})
    except (ValueError, KeyError, IndexError, TypeError):
        raise NoVerdict("zizmor produced malformed JSON") from None
    if bool(findings) != (result.returncode in FINDINGS_EXIT):
        raise NoVerdict("zizmor's exit status disagrees with its findings")
    return findings


def verdict(findings, entries, files):
    """(unaccepted findings, stale entries, number accepted)."""
    counts = {}
    for f in findings:
        counts[(f["rule"], f["path"])] = counts.get((f["rule"], f["path"]), 0) + 1
    accepted, unaccepted, stale = 0, [], []
    allowed = {(e["id"], path): n for e in entries for path, n in e["counts"].items()}
    for key, found in sorted(counts.items()):
        if found <= allowed.get(key, 0):
            accepted += found
        else:
            unaccepted += [f for f in findings if (f["rule"], f["path"]) == key]
    for (rule, path), n in sorted(allowed.items()):
        if path not in files or counts.get((rule, path), 0) < n:
            stale.append({"rule": rule, "path": path, "accepted": n, "found": counts.get((rule, path), 0)})
    return unaccepted, stale, accepted


def check(root, tools):
    root = Path(root).resolve()
    binary = Path(tools) / "zizmor"
    if not (binary.is_file() and os.access(binary, os.X_OK)):
        raise NoVerdict(f"missing zizmor in {tools}; run scripts/install-security-tools.sh (pinned version, needs the network once)")
    files = inputs(root)
    if not files:
        raise NoVerdict("no workflow found under .github/workflows/ or scripts/public-export/")
    path = root / EXCEPTIONS
    if not path.is_file():
        raise NoVerdict(f"{EXCEPTIONS} is missing")
    module = semgrep_exceptions()
    try:
        entries = module.parse_exceptions(path.read_text(encoding="utf-8"))
    except module.ScanError as error:
        raise NoVerdict(f"{EXCEPTIONS}: {error}") from None
    findings = run_zizmor(root, binary, files)
    unaccepted, stale, accepted = verdict(findings, entries, files)
    return {"inputs": files, "findings": len(findings), "accepted": accepted,
            "unaccepted": unaccepted, "stale": stale}


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--root", type=Path, default=ROOT)
    parser.add_argument("--tools", type=Path,
                        default=Path(os.environ.get("SECURITY_TOOLS") or Path.home() / ".cache/m7gtw-tooling/bin"))
    parser.add_argument("--json", type=Path, help="also write the report here")
    args = parser.parse_args(argv)
    try:
        report = check(args.root, args.tools)
    except NoVerdict as error:
        print(f"workflow lint: no verdict: {error}", file=sys.stderr)
        return 2
    if args.json:
        args.json.write_text(json.dumps(report, indent=2, sort_keys=True) + "\n", encoding="utf-8")
    for f in report["unaccepted"]:
        print(f"{f['path']}:{f['line']}: {f['rule']} ({f['severity']}): {f['description']}", file=sys.stderr)
    for s in report["stale"]:
        print(f"{EXCEPTIONS}: {s['rule']} in {s['path']} accepts {s['accepted']} but zizmor reports {s['found']}; "
              "shrink or remove the entry", file=sys.stderr)
    if report["unaccepted"] or report["stale"]:
        print("workflow lint failed: fix the workflow (https://docs.zizmor.sh/audits/), or, for a false positive "
              f"only, add it to {EXCEPTIONS} with its reason", file=sys.stderr)
        return 1
    print(f"workflow lint passed: {len(report['inputs'])} files, {report['accepted']} accepted finding(s)")
    return 0


def _self_test():
    import importlib.util
    import json
    import os
    from pathlib import Path
    import re
    import shutil
    import stat
    import subprocess
    import sys
    import tempfile
    import unittest

    ROOT = Path(__file__).resolve().parent.parent

    TOOLS = Path(os.environ.get("SECURITY_TOOLS") or Path.home() / ".cache/m7gtw-tooling/bin")

    SHA = "3d3c42e5aac5ba805825da76410c181273ba90b1"

    HARDENED = f"""name: hardened
on:
  push:
    branches: [main]
permissions: {{}}
concurrency:
  group: hardened-${{{{ github.ref }}}}
  cancel-in-progress: false
jobs:
  build:
    name: Build
    runs-on: ubuntu-24.04
    timeout-minutes: 5
    permissions:
      contents: read
    steps:
      - uses: actions/checkout@{SHA} # v7.0.1
        with:
          persist-credentials: false
      - name: Title
        env:
          TITLE: ${{{{ github.event.head_commit.message }}}}
        run: printf '%s\\n' "$TITLE"
"""

    def load(name, file):
        spec = importlib.util.spec_from_file_location(name, ROOT / "scripts" / file)
        module = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(module)
        return module

    lint = load("check_workflows", "check-workflows.py")

    class Lint(unittest.TestCase):

        @classmethod
        def setUpClass(cls):
            if not (TOOLS / "zizmor").is_file():
                raise AssertionError(f"zizmor is not installed in {TOOLS}: run scripts/install-security-tools.sh")

        def setUp(self):
            self.temp = tempfile.TemporaryDirectory()
            self.root = Path(self.temp.name).resolve()
            (self.root / ".github/workflows").mkdir(parents=True)
            (self.root / "scripts").mkdir()
            shutil.copyfile(ROOT / "scripts/security-inputs.lock.json", self.root / "scripts/security-inputs.lock.json")
            (self.root / lint.EXCEPTIONS).write_text("rules:\n")

        def tearDown(self):
            self.temp.cleanup()

        def workflow(self, name, text, where=".github/workflows"):
            path = self.root / where / name
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_text(text)
            return path

        def run_lint(self, tools=TOOLS):
            out = self.root / "report.json"
            result = subprocess.run([sys.executable, "-I", str(ROOT / "scripts/check-workflows.py"), "--root", str(self.root),
                                     "--tools", str(tools), "--json", str(out)], capture_output=True, text=True, timeout=120)
            report = json.loads(out.read_text()) if out.exists() else None
            return result.returncode, result.stdout + result.stderr, report

        def test_planted_vulnerable_workflow_fails_with_each_rule(self):
            self.workflow("ci.yml", HARDENED)
            self.workflow("planted.yml", HARDENED.replace("permissions: {}", "permissions: write-all", 1)
                          .replace(f"actions/checkout@{SHA} # v7.0.1", "actions/checkout@v7"))
            status, text, report = self.run_lint()
            self.assertEqual(status, 1, text)
            rules = {f["rule"] for f in report["unaccepted"]}
            for rule in ("excessive-permissions", "unpinned-uses"):
                self.assertIn(rule, rules)
            self.assertTrue(all(f["path"] == ".github/workflows/planted.yml" for f in report["unaccepted"]))
            self.assertIn(".github/workflows/planted.yml:", text)

        def test_hardened_workflow_passes(self):
            self.workflow("ci.yml", HARDENED)
            status, text, report = self.run_lint()
            self.assertEqual(status, 0, text)
            self.assertEqual(report["inputs"], [".github/workflows/ci.yml"])

        def fake(self, body):
            tools = self.root / "fake-tools"
            tools.mkdir(exist_ok=True)
            path = tools / "zizmor"
            path.write_text("#!/bin/sh\n" + body)
            path.chmod(path.stat().st_mode | stat.S_IXUSR)
            return tools

        def test_missing_wrong_or_lying_tool_gives_no_verdict(self):
            self.workflow("ci.yml", HARDENED)
            status, text, _ = self.run_lint(self.root / "nowhere")
            self.assertEqual(status, 2)
            self.assertIn("scripts/install-security-tools.sh", text)
            version = json.loads((ROOT / lint.LOCK).read_text())["tools"]["zizmor"]["version"]
            status, text, _ = self.run_lint(self.fake("echo 'zizmor 0.0.1'\n"))
            self.assertEqual(status, 2)
            self.assertIn(f"is not zizmor {version}", text)
            answer = f'[ "$1" = --version ] && {{ echo "zizmor {version}"; exit 0; }}\n'
            status, text, _ = self.run_lint(self.fake(answer + "echo 'not json'; exit 14\n"))
            self.assertEqual((status, "malformed JSON" in text), (2, True))
            status, text, _ = self.run_lint(self.fake(answer + "echo '[]'; exit 13\n"))
            self.assertEqual((status, "disagrees" in text), (2, True))
            status, text, _ = self.run_lint(self.fake(answer + "echo 'failed to load' >&2; exit 1\n"))
            self.assertEqual((status, "exit status 1" in text), (2, True))

    def workflow_text(name):
        """A public-only workflow, from this tree or from the public tree."""
        for path in (ROOT / "scripts/public-export" / name, ROOT / ".github/workflows" / name):
            if path.is_file():
                return path.read_text(encoding="utf-8")
        raise AssertionError(f"{name}: not found under scripts/public-export/ or .github/workflows/")

    def folded(text, key):
        """The comma-separated items of a folded `key: >-` input."""
        match = re.search(r"(?m)^( +)" + re.escape(key) + r": >-\n((?:\1  .*\n)+)", text)
        if not match:
            raise AssertionError(f"no folded {key}")
        return [item.strip() for item in " ".join(match.group(2).split()).split(",") if item.strip()]

    def public_build_only_locks(licenses):
        """The lock files of the build-only trees that the public repository
    holds: in the development repository, the ones its export includes; in
    the public one, the ones that exist."""
        locks = [root.strip("/") + "/package-lock.json" for root in licenses.BUILD_ONLY_ROOTS]
        manifest = ROOT / "scripts\x2fpublic-export/manifest.txt"
        if manifest.is_file():
            export = load("export_public", "export-public.py")
            rules, maps = export.parse_manifest(manifest.read_text(encoding="utf-8"))
            missing = [lock for lock in locks if not (ROOT / lock).is_file()]
            if missing:
                raise AssertionError(f"build-only lock files moved: {missing} (scripts/check-licenses.py, BUILD_ONLY_ROOTS)")
            kept = []
            for lock in locks:
                decision = lock in maps
                for kind, _glob, rx in rules:
                    if rx.match(lock):
                        decision = kind == "include"
                if decision:
                    kept.append(lock)
            locks = kept
        return [ROOT / lock for lock in locks if (ROOT / lock).is_file()]

    class PublicWorkflows(unittest.TestCase):

        def test_dependency_review_mirrors_the_license_policy(self):
            licenses = load("check_licenses", "check-licenses.py")
            text = workflow_text("dependency-review.yml")
            self.assertEqual(sorted(folded(text, "allow-licenses")), sorted(licenses.SHIPPED_OK))
            # The build-only exceptions: exactly the packages of the build-only
            # trees the public repository holds (the documentation site and the
            # landing) whose license only the build-only policy allows.
            build_only = licenses.BUILD_ONLY_OK - licenses.SHIPPED_OK
            expected = set()
            for lock in public_build_only_locks(licenses):
                for key, package in json.loads(lock.read_text(encoding="utf-8")).get("packages", {}).items():
                    declared = str(package.get("license", ""))
                    if key and any(part.strip("() ") in build_only for part in re.split(r" AND | OR ", declared)):
                        expected.add("pkg:npm/" + key.rsplit("node_modules/", 1)[-1].replace("@", "%40", 1))
            if expected:
                self.assertEqual(sorted(folded(text, "allow-dependencies-licenses")), sorted(expected))
            else:
                self.assertNotIn("allow-dependencies-licenses", text)
            self.assertIn("fail-on-severity: low", text)
            self.assertIn("fail-on-scopes: runtime, development, unknown", text)

    suite = unittest.TestSuite([
        Lint('test_hardened_workflow_passes'),
        Lint('test_missing_wrong_or_lying_tool_gives_no_verdict'),
        Lint('test_planted_vulnerable_workflow_fails_with_each_rule'),
        PublicWorkflows('test_dependency_review_mirrors_the_license_policy'),
    ])
    return 0 if unittest.TextTestRunner(verbosity=2).run(suite).wasSuccessful() else 1


if __name__ == "__main__":
    import sys

    if sys.argv[1:] == ["--self-test"]:
        raise SystemExit(_self_test())

    sys.exit(main())
