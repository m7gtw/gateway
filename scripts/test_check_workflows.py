#!/usr/bin/env python3
"""Contracts of scripts/check-workflows.py (the GitHub Actions security lint)
and of the public repository's own workflows.

The lint cases run the real pinned zizmor (scripts/install-security-tools.sh)
against planted workflows in a scratch tree: a vulnerable workflow fails with
each rule named, a hardened one passes, only exact reviewed exceptions are
accepted, inline ignore comments are not honoured, and a missing or wrong
tool or malformed output is no verdict. The tool is required: the gate's
next step requires it too.

The workflow contracts read the files as text (no PyYAML): the public-only
workflows refuse to run outside the public repository and start from no
permission, and the dependency review's license lists mirror
scripts/check-licenses/policy.json.
"""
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
PUBLIC_ONLY = ("codeql.yml", "scorecard.yml", "github-release.yml", "deploy-site.yml")

# Every classic mistake at once: an attacker-controlled title expanded into a
# shell, a privileged trigger checking out the pull request's code, a write-all
# token, a checkout that leaves the token in .git/config, a moving tag.
VULNERABLE = """name: planted
on:
  pull_request_target:
permissions: write-all
jobs:
  build:
    runs-on: ubuntu-24.04
    steps:
      - uses: actions/checkout@v4
        with:
          ref: ${{ github.event.pull_request.head.sha }}
      - run: echo "${{ github.event.pull_request.title }}"
"""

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
        self.workflow("planted.yml", VULNERABLE)
        status, text, report = self.run_lint()
        self.assertEqual(status, 1, text)
        rules = {f["rule"] for f in report["unaccepted"]}
        for rule in ("template-injection", "dangerous-triggers", "excessive-permissions", "artipacked", "unpinned-uses"):
            self.assertIn(rule, rules)
        self.assertTrue(all(f["path"] == ".github/workflows/planted.yml" for f in report["unaccepted"]))
        self.assertIn(".github/workflows/planted.yml:", text)

    def test_hardened_workflow_passes(self):
        self.workflow("ci.yml", HARDENED)
        status, text, report = self.run_lint()
        self.assertEqual(status, 0, text)
        self.assertEqual(report["inputs"], [".github/workflows/ci.yml"])

    def test_public_export_workflows_are_inputs_and_other_files_are_not(self):
        self.workflow("ci.yml", HARDENED)
        self.workflow("codeql.yml", VULNERABLE, "scripts/public-export")
        self.workflow("CHANGELOG.md", "# Changelog\n", "scripts/public-export")
        self.workflow("manifest.yml", "include: x\n", "scripts/public-export")
        status, text, report = self.run_lint()
        self.assertEqual(status, 1, text)
        self.assertEqual(report["inputs"], [".github/workflows/ci.yml", "scripts/public-export/codeql.yml"])

    def test_only_exact_reviewed_exceptions_are_accepted(self):
        self.workflow("planted.yml", VULNERABLE)
        _, _, report = self.run_lint()
        count = sum(1 for f in report["unaccepted"] if f["rule"] == "template-injection")
        others = {f["rule"] for f in report["unaccepted"]} - {"template-injection"}

        def accept(rule_counts):
            lines = ["rules:"]
            for rule, n in rule_counts.items():
                lines += [f"  - id: {rule}", "    paths:", f"      - .github/workflows/planted.yml: {n}",
                          "    statement: a planted finding accepted by this test on purpose"]
            (self.root / lint.EXCEPTIONS).write_text("\n".join(lines) + "\n")

        exact = {rule: sum(1 for f in report["unaccepted"] if f["rule"] == rule) for rule in others | {"template-injection"}}
        accept(exact)
        status, text, _ = self.run_lint()
        self.assertEqual(status, 0, text)
        # One finding more than accepted fails; so does accepting more than exist.
        fewer = dict(exact)
        if count > 1:
            fewer["template-injection"] = count - 1
        else:
            del fewer["template-injection"]
        accept(fewer)
        status, text, report = self.run_lint()
        self.assertEqual(status, 1, text)
        self.assertTrue(any(f["rule"] == "template-injection" for f in report["unaccepted"]))
        accept(exact | {"template-injection": count + 1})
        status, text, report = self.run_lint()
        self.assertEqual(status, 1, text)
        self.assertIn("template-injection", text)
        self.assertEqual(report["stale"][0]["rule"], "template-injection")
        # An entry for a file that is not an input is stale.
        (self.root / lint.EXCEPTIONS).write_text(
            "rules:\n  - id: artipacked\n    paths:\n      - .github/workflows/gone.yml: 1\n"
            "    statement: a workflow that no longer exists in this tree\n")
        self.workflow("planted.yml", HARDENED)
        status, text, report = self.run_lint()
        self.assertEqual(status, 1, text)
        self.assertEqual(report["stale"][0]["path"], ".github/workflows/gone.yml")

    def test_inline_ignore_comments_are_not_honoured(self):
        self.workflow("planted.yml", VULNERABLE.replace(
            'title }}"', 'title }}" # zizmor: ignore[template-injection]'))
        status, _, report = self.run_lint()
        self.assertEqual(status, 1)
        self.assertIn("template-injection", {f["rule"] for f in report["unaccepted"]})

    def test_malformed_exceptions_give_no_verdict(self):
        self.workflow("ci.yml", HARDENED)
        (self.root / lint.EXCEPTIONS).write_text("rules:\n  - id: artipacked\n    paths:\n      - .github/*.yml: 1\n"
                                                 "    statement: a pattern instead of an exact file path\n")
        status, text, _ = self.run_lint()
        self.assertEqual(status, 2, text)
        (self.root / lint.EXCEPTIONS).unlink()
        status, text, _ = self.run_lint()
        self.assertEqual(status, 2)
        self.assertIn(".zizmor-exceptions.yaml is missing", text)

    def test_no_input_gives_no_verdict(self):
        status, text, _ = self.run_lint()
        self.assertEqual(status, 2)
        self.assertIn("no workflow found", text)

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


def jobs(text):
    """Job id -> its block of lines, for a workflow whose jobs sit at two spaces."""
    body = text.split("\njobs:\n", 1)[1]
    out, current = {}, None
    for line in body.splitlines():
        head = re.fullmatch(r"  ([A-Za-z0-9_-]+):", line)
        if head:
            current = out.setdefault(head.group(1), [])
        elif re.match(r"^\S", line):
            break
        elif current is not None:
            current.append(line)
    return {name: "\n".join(lines) for name, lines in out.items()}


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
    locks = [root.strip("/") + "/package-lock.json" for root in licenses["build_only_roots"]]
    manifest = ROOT / "scripts/public-export/manifest.txt"
    if manifest.is_file():
        export = load("export_public", "export-public.py")
        rules, maps = export.parse_manifest(manifest.read_text(encoding="utf-8"))
        missing = [lock for lock in locks if not (ROOT / lock).is_file()]
        if missing:
            raise AssertionError(f"build-only lock files moved: {missing} (scripts/check-licenses/policy.json, BUILD_ONLY_ROOTS)")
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
    def test_public_only_workflows_run_only_in_the_public_repository(self):
        for name in PUBLIC_ONLY:
            with self.subTest(workflow=name):
                text = workflow_text(name)
                self.assertRegex(text, r"(?m)^permissions: \{\}$")
                found = jobs(text)
                self.assertTrue(found)
                for job, block in found.items():
                    condition = "github.repository == 'm7gtw/gateway'"
                    if (name, job) == ("codeql.yml", "analyze"):
                        condition = ("!cancelled() && " + condition + " && (needs.scope.result != 'success' || "
                                     "needs.scope.outputs.go != 'false' || needs.scope.outputs.js != 'false')")
                    self.assertIn("    if: ${{ " + condition + " }}", block, f"{name}: {job}")

    def test_only_the_release_jobs_hold_contents_write(self):
        for name in PUBLIC_ONLY:
            for job, block in jobs(workflow_text(name)).items():
                if "contents: write" in block:
                    self.assertEqual((name, job), ("github-release.yml", "release-page"))
                    self.assertIn("environment: release", block)
        release = jobs((ROOT / ".github/workflows/release.yml").read_text(encoding="utf-8"))
        writers = sorted(job for job, block in release.items() if "contents: write" in block)
        self.assertEqual(writers, ["release-page"])
        self.assertIn("needs: [version, publish]", release["release-page"])
        self.assertIn("release-image version --tag", release["version"])
        version, evidence = release["version"], release["evidence"]
        self.assertNotIn("needs: version", evidence)
        for job in (version, evidence):
            self.assertIn("github.repository == 'm7gtw/gateway'", job)
            self.assertIn("fetch-depth: 0", job)
        self.assertLess(version.index("&check-tag-ancestry"), version.index("actions/setup-go"))
        self.assertLess(evidence.index("*check-tag-ancestry"), evidence.index("check-integrated-ci candidate"))
        self.assertIn('git merge-base --is-ancestor HEAD refs/remotes/origin/main', version)
        self.assertIn('"${TAG#v}"', evidence)
        self.assertIn("go run ./scripts/check-integrated-ci", version)
        publish = release["publish"]
        self.assertLess(publish.index("go run ./scripts/check-integrated-ci"), publish.index("Registry login"))
        self.assertIn("steps.ancestry.outputs.branches", publish)
        self.assertLess(publish.index("*check-tag-ancestry"), publish.index("go run ./scripts/check-integrated-ci"))

        self.assertIn('go run ./scripts/github-release create --resume-verified --tag "$TAG" --commit "$GITHUB_SHA"', release["release-page"])

    def test_dependency_review_mirrors_the_license_policy(self):
        licenses = json.loads((ROOT / "scripts/check-licenses/policy.json").read_text(encoding="utf-8"))
        text = jobs((ROOT / ".github/workflows/ci.yml").read_text(encoding="utf-8"))["dependency-review"]
        self.assertEqual(sorted(folded(text, "allow-licenses")), sorted(licenses["shipped"]))
        # The build-only exceptions: exactly the packages of the build-only
        # trees the public repository holds (the documentation site and the
        # landing) whose license only the build-only policy allows.
        build_only = set(licenses["build_only_extra"])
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

    def test_every_action_of_the_public_workflows_has_its_license_verified(self):
        # The release's SBOM lists every action of .github/workflows; the
        # license policy must know each one (scripts/check-licenses/policy.json).
        licenses = json.loads((ROOT / "scripts/check-licenses/policy.json").read_text(encoding="utf-8"))
        texts = [workflow_text(name) for name in PUBLIC_ONLY]
        texts += [p.read_text(encoding="utf-8") for p in sorted((ROOT / ".github/workflows").glob("*.yml"))]
        texts += [p.read_text(encoding="utf-8") for p in sorted((ROOT / ".github/actions").glob("*/action.yml"))]
        public_ci = ROOT / "scripts/public-export/ci.yml"
        if public_ci.is_file():
            texts.append(public_ci.read_text(encoding="utf-8"))
        verified = {purl.split("#")[0] for purl in licenses["verified"] if purl.startswith("pkg:github/")}
        for text in texts:
            for owner, repo, tag in re.findall(r"uses: ([\w.-]+)/([\w.-]+)(?:/[\w./-]+)?@[0-9a-f]{40} # (v\S+)", text):
                with self.subTest(action=f"{owner}/{repo}@{tag}"):
                    self.assertIn(f"pkg:github/{owner}/{repo}@{tag}", verified)


class DependabotConfig(unittest.TestCase):
    """The update policy of .github/dependabot.yml (docs/secure-development.md,
    dependency updates): every ecosystem waits a week, a Go or npm major a
    month, and a major never shares a pull request with routine updates."""

    def entries(self):
        text = (ROOT / ".github/dependabot.yml").read_text(encoding="utf-8")
        parts = re.split(r"(?m)^  - package-ecosystem: ", text)[1:]
        return {part.split("\n", 1)[0].strip(): part for part in parts}

    def test_every_ecosystem_waits_and_groups_only_minor_and_patch(self):
        entries = self.entries()
        self.assertEqual(sorted(entries), ["docker", "github-actions", "gomod", "npm"])
        for name, block in entries.items():
            with self.subTest(ecosystem=name):
                self.assertGreaterEqual(int(re.search(r"default-days: (\d+)", block).group(1)), 7)
                groups = re.findall(r"(?m)^      [\w-]+:\n((?:        .*\n?)+)", block.split("    groups:\n", 1)[1])
                self.assertTrue(groups)
                for group in groups:
                    self.assertIn('update-types: ["minor", "patch"]', group)
                if name in ("gomod", "npm"):
                    self.assertGreaterEqual(int(re.search(r"semver-major-days: (\d+)", block).group(1)), 30)
                else:
                    # Dependabot accepts only default-days for these.
                    self.assertNotIn("semver-", block)

    def test_every_npm_lock_file_is_updated(self):
        # Every npm tree with a lock file, the documentation site and the
        # landing included, gets its update pull requests.
        npm = self.entries()["npm"]
        listed = set(re.findall(r"(?m)^      - (/\S*)$", npm.split("    directories:\n", 1)[1].split("    schedule:", 1)[0]))
        locks = subprocess.run(["git", "ls-files", "--", "*package-lock.json"], cwd=ROOT, capture_output=True, text=True,
                               check=True).stdout.split()
        self.assertTrue(locks)
        for lock in locks:
            with self.subTest(lock=lock):
                self.assertIn("/" + lock.rsplit("/package-lock.json", 1)[0] if "/" in lock else "/", listed)


if __name__ == "__main__":
    unittest.main()
