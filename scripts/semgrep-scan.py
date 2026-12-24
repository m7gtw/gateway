#!/usr/bin/env python3
"""Semgrep Community Edition security scan of this project.

Rules: the security rules (metadata `category: security`, audit rules
included) for Go, JavaScript, TypeScript and Python from a checkout of the
public rules repository at the commit pinned in scripts/ci-tools.lock.json;
the registry is never contacted. Engine: the Semgrep image pinned there by
digest, run with no network. Scope: the project minus .semgrepignore.

Every finding fails the scan unless .semgrep-exceptions.yaml lists its rule
and file, with the exact number of findings read there and a statement of
why they are accepted: a new finding in a listed file fails, and an entry
that accepts more findings than exist fails too, so the list cannot go
stale. Inline `nosemgrep` comments are ignored (--disable-nosem) and no
per-rule timeout cuts a rule. The engine's taint analysis still gives each
function a fixed time budget that no option lifts, and under load it runs out
more often, so a finding can come and go between runs: the summary counts
those functions, and an entry of a taint rule for a file where it happened
that finds fewer findings than it accepts is listed as not judged instead of
stale (fewer could not be proven). A scan that read no file fails. Partial parsing of a file is reported; any other
engine error fails.

Usage: semgrep-scan.py --rules DIR [--source DIR] [--output DIR]
                       [--docker docker] [--pull missing|never]
--source is the tree to scan (default: this repository); its own
scripts/ci-tools.lock.json, .semgrep-exceptions.yaml and .semgrepignore
apply to it. --pull never
fails instead of downloading a missing image. Writes semgrep.json and
summary.md to --output. Standard library only.
"""
import argparse
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile

ROOT = Path(__file__).resolve().parent.parent
LOCK = "scripts/ci-tools.lock.json"
EXCEPTIONS = ".semgrep-exceptions.yaml"
SECURITY = re.compile(r"(?m)^\s+category:\s*['\"]?security['\"]?\s*$")
RULE_ID = re.compile(r"^[A-Za-z0-9][A-Za-z0-9._-]*$")


class ScanError(Exception):
    pass


# ------------------------------------------------------------ exceptions

def parse_exceptions(text):
    """The strict YAML subset of .semgrep-exceptions.yaml.

    rules:
      - id: <rule id>
        paths:
          - <file>: <number of findings read and accepted in it>
        statement: <why, one line>

    The count is exact: one more finding of the rule in that file (a new
    one, unread) fails, and so does one fewer (the entry must shrink).
    A second statement line continues the first, so the files a private-only
    block adds carry their reasons in the same block.
    """
    entries, current, in_paths, seen_root = [], None, False, False
    for number, raw in enumerate(text.splitlines(), 1):
        line = raw.rstrip()
        if not line.strip() or line.lstrip().startswith("#"):
            continue
        if line == "rules:":
            seen_root = True
            continue
        if not seen_root:
            raise ScanError(f"exceptions line {number}: expected 'rules:' first")
        match = re.fullmatch(r"  - id: (\S+)", line)
        if match:
            current = {"id": match[1], "paths": [], "counts": {}, "statement": "", "line": number}
            entries.append(current)
            in_paths = False
            continue
        if current is None:
            raise ScanError(f"exceptions line {number}: expected '  - id: <rule>'")
        if line == "    paths:":
            in_paths = True
            continue
        match = re.fullmatch(r"      - (\S+): ([1-9][0-9]*)", line)
        if match and in_paths:
            current["paths"].append(match[1])
            current["counts"][match[1]] = int(match[2])
            continue
        match = re.fullmatch(r"    statement: (\S.*)", line)
        if match:
            current["statement"] = f"{current['statement']} {match[1].strip()}".strip()
            in_paths = False
            continue
        raise ScanError(f"exceptions line {number}: not part of the format")
    ids = set()
    for entry in entries:
        where = f"exception for {entry['id']} (line {entry['line']})"
        if not RULE_ID.fullmatch(entry["id"]):
            raise ScanError(f"{where}: invalid rule id")
        if entry["id"] in ids:
            raise ScanError(f"{where}: one entry per rule; add the file to its paths")
        ids.add(entry["id"])
        if not entry["paths"]:
            raise ScanError(f"{where}: no paths; every accepted file is named")
        if any("*" in p or p.startswith("/") or ".." in p.split("/") for p in entry["paths"]):
            raise ScanError(f"{where}: paths are exact relative files, never patterns")
        if len(set(entry["paths"])) != len(entry["paths"]):
            raise ScanError(f"{where}: duplicate path")
        if len(entry["statement"]) < 20:
            raise ScanError(f"{where}: the statement must say why the finding is accepted")
    return entries


# ------------------------------------------------------------ verdict

def rule_id(check_id):
    # Semgrep prefixes the id with the config directory ("rules.").
    return check_id.removeprefix("rules.")


# Parse problems that only narrow coverage of one file; every other engine
# error (a timeout, a memory limit, a rule error) fails the scan, because the
# rules it stopped were never evaluated.
PARTIAL = {"PartialParsing", "Syntax error", "Lexical error"}


def cut_short(report):
    """Paths of the functions whose taint fixpoint ran out of time."""
    timing = report.get("time")
    items = timing.get("fixpoint_timeouts", []) if isinstance(timing, dict) else []
    return [item.get("location", {}).get("path", "") for item in items]


def evaluate(report, entries, taint=frozenset()):
    """(unjustified findings, accepted findings, stale exceptions, errors,
    partial, cut): cut holds the number of functions whose analysis ran out
    of time and the entries left unjudged because of it, which are only those
    of a taint rule (ids in taint) in such a file."""
    allowed = {(e["id"], p): e["counts"][p] for e in entries for p in e["paths"]}
    found = {}
    for result in report.get("results", []):
        key = (rule_id(result["check_id"]), result["path"])
        found.setdefault(key, []).append({"rule": key[0], "path": key[1], "line": result["start"]["line"]})
    accepted, unjustified = [], []
    for key, findings in found.items():
        # More findings than were read in that file: all of them are shown,
        # since nothing tells the new one apart. Fewer is reported as stale.
        if len(findings) <= allowed.get(key, 0):
            accepted += findings
        else:
            expected = allowed.get(key, 0)
            unjustified += [f | {"accepted": expected, "found": len(findings)} for f in findings]
    # An entry whose file now has fewer findings than it accepts is stale,
    # unless the analysis of that file was cut short.
    short = sorted((rule, path, count, len(found.get((rule, path), [])))
                   for (rule, path), count in allowed.items() if len(found.get((rule, path), [])) < count)
    cut_paths = cut_short(report)
    unjudged = [s for s in short if s[0] in taint and s[1] in cut_paths]
    stale = [s for s in short if s not in unjudged]
    cut = {"functions": len(cut_paths), "files": len(set(cut_paths)), "unjudged": unjudged}
    errors, partial = [], []
    for error in report.get("errors", []):
        kind = error.get("type")
        kind = kind[0] if isinstance(kind, list) and kind else str(kind)
        item = {"type": kind, "path": error.get("path", ""), "level": error.get("level", "")}
        (partial if item["level"] == "warn" and kind in PARTIAL else errors).append(item)
    return unjustified, accepted, stale, errors, partial, cut


def summary(report, unjustified, accepted, stale, errors, partial, cut, image, commit, rules):
    scanned = len(report.get("paths", {}).get("scanned", []))
    # A scan that read no file proves nothing.
    passed = not (unjustified or stale or errors) and scanned > 0
    lines = ["## Semgrep CE security scan", "",
             f"**{'Passed' if passed else 'Failed'}.** Semgrep {report.get('version', '?')} (`{image}`), "
             f"{rules} security rule files from `semgrep-rules@{commit[:12]}`, "
             f"{scanned} files scanned.", "",
             f"- Findings: {len(unjustified) + len(accepted)} ({len(accepted)} accepted in "
             f"`.semgrep-exceptions.yaml`, **{len(unjustified)} not accepted**)",
             f"- Stale exceptions: {len(stale)}",
             f"- Engine errors: {len(errors)}; files parsed partially: {len(partial)}",
             f"- Taint analysis out of time: {cut['functions']} functions in {cut['files']} files; "
             f"entries not judged: {len(cut['unjudged'])}", ""]
    if unjustified:
        lines += ["### Findings to fix or justify", "", "| Rule | File | Line | Accepted / found in the file |",
                  "| --- | --- | ---: | ---: |"]
        lines += [f"| `{f['rule']}` | `{f['path']}` | {f['line']} | {f['accepted']} / {f['found']} |" for f in unjustified]
        lines.append("")
    if stale:
        lines += ["### Exceptions that accept more findings than exist (lower or remove them)", ""]
        lines += [f"- `{rule}` in `{path}`: accepts {count}, found {now}" for rule, path, count, now in stale]
        lines.append("")
    if cut["unjudged"]:
        lines += ["<details><summary>Entries not judged: fewer findings where the analysis ran out of time</summary>", ""]
        lines += [f"- `{rule}` in `{path}`: accepts {count}, found {now}" for rule, path, count, now in cut["unjudged"]]
        lines += ["", "</details>", ""]
    if errors:
        lines += ["### Engine errors", ""] + [f"- {e['type']} `{e['path']}`" for e in errors] + [""]
    if partial:
        lines += ["<details><summary>Files parsed partially (warning)</summary>", ""]
        lines += [f"- `{e['path']}`" for e in partial] + ["", "</details>", ""]
    counts = {}
    for f in accepted:
        counts[f["rule"]] = counts.get(f["rule"], 0) + 1
    if counts:
        lines += ["<details><summary>Accepted findings per rule</summary>", "", "| Rule | Findings |", "| --- | ---: |"]
        lines += [f"| `{rule}` | {n} |" for rule, n in sorted(counts.items())] + ["", "</details>", ""]
    return passed, "\n".join(lines)


# ------------------------------------------------------------ scan

def select_rules(checkout, languages, target):
    count = 0
    for language in languages:
        for path in sorted((checkout / language).rglob("*.yaml")):
            if path.name.endswith((".test.yaml", ".fixed.yaml")):
                continue
            if not SECURITY.search(path.read_text(encoding="utf-8", errors="replace")):
                continue
            destination = target / path.relative_to(checkout)
            destination.parent.mkdir(parents=True, exist_ok=True)
            shutil.copyfile(path, destination)
            count += 1
    if not count:
        raise ScanError("no security rule selected: wrong rules checkout")
    return count


TAINT = re.compile(r"(?m)^\s*mode:\s*taint\s*$")
RULE_IDS = re.compile(r"(?m)^\s*-\s*id:\s*['\"]?([A-Za-z0-9._-]+)")


def taint_rules(config):
    """The ids, as findings name them, of the selected rules in a file that
    holds a taint rule: only their findings can vanish when the engine's
    taint analysis runs out of time."""
    ids = set()
    for path in config.rglob("*.yaml"):
        text = path.read_text(encoding="utf-8", errors="replace")
        if TAINT.search(text):
            prefix = ".".join(path.relative_to(config).parent.parts)
            ids |= {f"{prefix}.{rule}" if prefix else rule for rule in RULE_IDS.findall(text)}
    return frozenset(ids)


def checkout_commit(checkout):
    result = subprocess.run(["git", "-C", str(checkout), "rev-parse", "HEAD"], capture_output=True, text=True)
    if result.returncode:
        raise ScanError("the rules directory is not a Git checkout")
    return result.stdout.strip()


def scan_command(docker, image, source, config, output, pull="missing"):
    """The container run: no network, the caller's own user, the tree
    read-only, a read-only root with a scratch /tmp, no capability and no
    privilege gain."""
    return [docker, "run", "--rm", "--network", "none", "--pull", pull,
            "--read-only", "--tmpfs", "/tmp", "--cap-drop", "ALL", "--security-opt", "no-new-privileges",
            "--user", f"{os.getuid()}:{os.getgid()}", "-e", "HOME=/tmp",
            "-v", f"{source}:/src:ro", "-v", f"{config}:/rules:ro", "-v", f"{output}:/out",
            "-w", "/src", image,
            "semgrep", "scan", "--metrics=off", "--disable-version-check", "--quiet",
            # Inline nosemgrep comments would hide a finding from the
            # exceptions file; no per-rule timeout skips a rule.
            "--disable-nosem", "--timeout", "0",
            "--config", "/rules", "--json", "--output", "/out/semgrep.json", "."]


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--rules", type=Path, required=True, help="checkout of the pinned rules repository")
    parser.add_argument("--source", type=Path, default=ROOT, help="tree to scan (default: this repository)")
    parser.add_argument("--output", type=Path, default=ROOT / "test-results/semgrep")
    parser.add_argument("--docker", default="docker")
    parser.add_argument("--lock", type=Path, default=ROOT / LOCK,
                        help="the lock naming the image and the rules commit (default: this script's repository's, "
                             "never the scanned tree's)")
    parser.add_argument("--pull", choices=("missing", "never"), default="missing",
                        help="never: a missing image fails instead of being downloaded")
    args = parser.parse_args(argv)
    try:
        # This script's own repository names the image and the rules
        # commit, never the scanned tree (which may be one under test); in
        # CI the two are the same checkout.
        source = args.source.resolve()
        lock = json.loads(args.lock.read_text(encoding="utf-8"))
        image, pin = lock["images"]["semgrep"], lock["semgrep_rules"]
        commit = checkout_commit(args.rules)
        if commit != pin["commit"]:
            raise ScanError(f"rules checkout is at {commit[:12]}, the lock pins {pin['commit'][:12]}")
        entries = parse_exceptions((source / EXCEPTIONS).read_text(encoding="utf-8"))
        output = args.output.resolve()
        output.mkdir(parents=True, exist_ok=True)
        with tempfile.TemporaryDirectory(prefix="semgrep-rules-") as temporary:
            config = Path(temporary) / "rules"
            rules = select_rules(args.rules.resolve(), pin["languages"], config)
            taint = taint_rules(config)
            # The config tree must be readable by the container's own user.
            for path in [config, *config.rglob("*")]:
                path.chmod(0o755 if path.is_dir() else 0o644)
            result = subprocess.run(scan_command(args.docker, image, source, config, output, args.pull))
            if result.returncode:
                raise ScanError(f"semgrep exited with status {result.returncode}")
        report = json.loads((output / "semgrep.json").read_text(encoding="utf-8"))
        passed, text = summary(report, *evaluate(report, entries, taint), image, commit, rules)
        (output / "summary.md").write_text(text, encoding="utf-8")
        print(text)
        return 0 if passed else 1
    except (ScanError, OSError, ValueError, KeyError) as error:
        print(f"semgrep scan: {error}", file=sys.stderr)
        return 1


def _self_test():
    import unittest

    module = sys.modules[__name__]

    GOOD = """# comment
rules:
  - id: go.lang.security.audit.crypto.math-random-used
    paths:
      - internal\x2fa.go: 1
      - internal\x2fb.go: 2
    statement: retry jitter only, never a secret or a token
"""

    def result(rule, path, line=1):
        return {"check_id": "rules." + rule, "path": path, "start": {"line": line}}

    class Verdict(unittest.TestCase):

        rule = "go.lang.security.audit.crypto.math-random-used"

        def test_one_more_finding_in_a_listed_file_fails(self):
            entries = module.parse_exceptions(GOOD)
            report = {"results": [result(self.rule, "internal\x2fa.go", 1), result(self.rule, "internal\x2fa.go", 7),
                                  result(self.rule, "internal\x2fb.go"), result(self.rule, "internal\x2fb.go")], "errors": []}
            verdict = module.evaluate(report, entries)
            self.assertEqual({(f["path"], f["accepted"], f["found"]) for f in verdict[0]}, {("internal\x2fa.go", 1, 2)})
            self.assertEqual(len(verdict[1]), 2)
            self.assertFalse(module.summary(report, *verdict, "img", "0" * 40, 1)[0])

        def test_clean_report_passes(self):
            entries = module.parse_exceptions(GOOD)
            report = {"results": [result(self.rule, "internal\x2fa.go"), result(self.rule, "internal\x2fb.go"),
                                  result(self.rule, "internal\x2fb.go", 2)], "errors": [],
                      "paths": {"scanned": ["internal\x2fa.go", "internal\x2fb.go"]}}
            verdict = module.evaluate(report, entries)
            self.assertTrue(module.summary(report, *verdict, "img", "0" * 40, 1)[0])
            # The same verdict over no scanned file proves nothing.
            empty = dict(report, paths={"scanned": []})
            self.assertFalse(module.summary(empty, *verdict, "img", "0" * 40, 1)[0])

    suite = unittest.TestSuite([
        Verdict('test_clean_report_passes'),
        Verdict('test_one_more_finding_in_a_listed_file_fails'),
    ])
    return 0 if unittest.TextTestRunner(verbosity=2).run(suite).wasSuccessful() else 1


if __name__ == "__main__":
    import sys

    if sys.argv[1:] == ["--self-test"]:
        raise SystemExit(_self_test())

    raise SystemExit(main())
