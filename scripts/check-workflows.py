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
INPUT_GLOBS = (".github/workflows/*.yml", ".github/workflows/*.yaml", ".github/actions/*/action.yml",
               ".github/dependabot.yml", ".github/dependabot.yaml",
               "scripts/public-export/*.yml", "scripts/public-export/*.yaml")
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


if __name__ == "__main__":
    sys.exit(main())
