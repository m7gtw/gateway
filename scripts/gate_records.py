#!/usr/bin/env python3
"""Reuse a gate section's earlier pass when its inputs are unchanged.

A change that cannot reach the browser suite should not rerun it.

Every section of scripts/quality-gate-checks.sh has inputs: the files of the
areas it names (scripts/gate_select.py classifies every path), the shared
inputs every section has (go.mod, go.sum, the lock files, the gate's own
scripts, the workflows: the `all` class), the tool versions and the
environment that changes what it runs. Their content hashes and the section's
mode make its key. A section that passed under a key is recorded; a later run
with the same key skips it and prints which run's evidence it reuses (commit,
time, run report). Any input change, a missing record or
GATEWAY_GATE_RERUN=1 runs it again.

    prepare --state DIR --mode M   keys of every section; DIR/reusable lists
                                   the sections with a record for their key
    commit --state DIR --status N  records the sections that passed, writes
                                   the run report (every section ran, reused
                                   or skipped), prints it

Records live in the repository's own Git directory (<git common dir>/
m7gtw-gate-records, shared by its worktrees, never versioned) or in
GATEWAY_GATE_RECORDS. A record is trusted only when it names this repository
and its own key; nothing is read from CI artifacts. A shard of a CI job never
records or reuses (it runs part of a section). Sections that produce what
later sections use (the console's dependencies and build, the docs site the
landing's link check reads) always run.

The release gate reuses too; its run report lists every section as run or
reused-from, which is what RELEASED.md cites.
"""

import argparse
import datetime
import hashlib
import json
import os
from pathlib import Path
import platform
import posixpath
import re
import subprocess
import sys
import uuid

import gate_select

ROOT = gate_select.ROOT
RECORDS_ENV = "GATEWAY_GATE_RECORDS"
RERUN_ENV = "GATEWAY_GATE_RERUN"
# They write what later sections read: always run.
NEVER_REUSED = {"console dependencies", "console build", "documentation site"}
# Inputs a section has beyond its areas: the browser suite runs the console
# through cmd/console-preview (with its Go dependencies) and the preview
# wrapper, not through the gateway.
EXTRA = {
    "browser suite": {"go_roots": ["cmd/console-preview"],
                      "paths": ["scripts/with-console-preview.py", "scripts/console_preview.py"]},
}
# What changes a step's behavior without changing a file of the tree.
ENVIRONMENT = ("OPENAPI_PYTHON", "SDK_PYTHON", "SECURITY_TOOLS", "PLAYWRIGHT_BROWSERS_PATH", "PLAYWRIGHT_CHANNEL",
               "GOFLAGS", "GOTOOLCHAIN", "GOOS", "GOARCH", "CGO_ENABLED", "GATEWAY_GATE_PROFILE",
               "PRIVATE_DATA_FILE", "PRIVATE_DATA_VALUES", "NEUTRAL_NAMES_FILE", "NEUTRAL_NAMES_LIST")
BLOCK = re.compile(r"section\s+'([^']+)'((?:\s+[a-z-]+)*)\s*;\s*then")


class RecordError(Exception):
    pass


def git(*args):
    return gate_select.git(*args)


def records_dir():
    configured = os.environ.get(RECORDS_ENV, "").strip()
    if configured:
        return Path(configured)
    common = Path(git("rev-parse", "--git-common-dir").strip())
    if not common.is_absolute():
        common = (ROOT / common).resolve()
    return common / "m7gtw-gate-records"


def repository_id():
    common = Path(git("rev-parse", "--git-common-dir").strip())
    return str(common if common.is_absolute() else (ROOT / common).resolve())


def file_ids():
    """{path: content id} for every tracked and untracked, not ignored, file
    of the working tree: the index id when unchanged, else a hash of the
    bytes (or "deleted")."""
    ids = {}
    for entry in git("ls-files", "-s", "-z").split("\0"):
        if entry:
            meta, path = entry.split("\t", 1)
            ids[path] = meta.split()[1]
    dirty = set(git("diff", "--name-only", "-z").split("\0"))
    dirty |= set(git("ls-files", "--others", "--exclude-standard", "-z").split("\0"))
    for path in sorted(p for p in dirty if p):
        file = ROOT / path
        if file.is_symlink():
            ids[path] = "link:" + os.readlink(file)
        elif file.is_file():
            ids[path] = "sha256:" + hashlib.sha256(file.read_bytes()).hexdigest()
        else:
            ids[path] = "deleted"
    return ids


STAGE = re.compile(r"^stage (\S+)$", re.M)


def stages(text):
    """{section name: its stage} in script order."""
    marks = [(m.start(), m.group(1)) for m in STAGE.finditer(text)]
    out = {}
    for match in BLOCK.finditer(text):
        before = [name for start, name in marks if start < match.start()]
        out[match.group(1)] = before[-1] if before else "setup"
    return out


def sections(text):
    """[(name, areas, block text)] in script order; a block runs to the next
    section or stage."""
    found, matches = [], list(BLOCK.finditer(text))
    for index, match in enumerate(matches):
        # Up to the line that opens the next section (its condition is not
        # this block's).
        end = text.rfind("\n", 0, matches[index + 1].start()) if index + 1 < len(matches) else len(text)
        stage = text.find("\nstage ", match.end(), end)
        body = text[match.end():stage if stage != -1 else end]
        found.append((match.group(1), match.group(2).split(), body))
    return found


def mode_class(body, mode):
    """A body that reads $mode runs mode-specific commands; otherwise fast and
    changed run the same steps, and full and release the same (with their
    service fixtures)."""
    if "$mode" in body:
        return mode
    return "fast" if mode in ("fast", "changed") else "full"


def go_closure(packages, roots):
    """Package directories of the roots and their module dependencies."""
    by_dir = {gate_select.relative_dir(p): p for p in packages}
    by_path = {p["ImportPath"]: gate_select.relative_dir(p) for p in packages}
    out = set()
    for root in roots:
        package = by_dir.get(root)
        if package is None:
            raise RecordError(f"no Go package at {root}")
        out.add(root)
        out.update(by_path[d] for d in package.get("Deps") or [] if d in by_path)
    return out


def path_facts(ids, packages, readers, exported):
    """Per path, once per run: its areas, whether a package reads it, whether
    it is exported."""
    readers = [r for r in readers if r]
    facts = {}
    for path in ids:
        found = gate_select.classify(path)
        facts[path] = (None if found is None else set(found),
                       any(gate_select.read_hits(r, path) for r in readers),
                       path in exported)
    return facts


def section_inputs(name, areas, facts, packages):
    """The paths whose content a section's key covers."""
    areas = set(areas)
    extra = EXTRA.get(name, {})
    go_dirs = go_closure(packages, extra.get("go_roots", [])) if extra.get("go_roots") else set()
    extra_paths = set(extra.get("paths", ()))
    go_like = bool(areas & {"go-unit", "go-postgres"})
    everything = "always" in areas
    chosen = set()
    for path, (found, read, exported) in facts.items():
        if (everything or found is None or "all" in found or areas & found
                or (go_like and ("go" in found or "console" in found or read))
                or ("export" in areas and exported)
                or (go_dirs and posixpath.dirname(path) in go_dirs) or path in extra_paths):
            chosen.add(path)
    return chosen


def environment(mode_profile):
    def run(command):
        try:
            return subprocess.run(command, cwd=ROOT, capture_output=True, text=True, timeout=30).stdout.strip()
        except (OSError, subprocess.SubprocessError):
            return "absent"
    tools = Path(os.environ.get("SECURITY_TOOLS") or Path.home() / ".cache/m7gtw-tooling/bin")
    listing = sorted(f"{p.name}:{p.stat().st_size}:{int(p.stat().st_mtime)}"
                     for p in tools.glob("*") if p.is_file()) if tools.is_dir() else []
    return {
        "go": run(["go", "env", "GOVERSION"]),
        "node": run(["node", "--version"]),
        "python": sys.version.split()[0],
        "platform": f"{platform.system()}-{platform.machine()}",
        "tools": listing,
        "env": {k: os.environ.get(k, "") for k in ENVIRONMENT},
        "profile": mode_profile,
    }


def digest(value):
    return hashlib.sha256(json.dumps(value, sort_keys=True, separators=(",", ":")).encode()).hexdigest()


def section_keys(text, ids, packages, mode, env, plan_text="", readers=None, exported=()):
    """{section name: key} for every section of the script."""
    if readers is None:
        readers = set().union(*gate_select.package_reads(packages).values()) if packages else set()
    facts = path_facts(ids, packages, readers, set(exported))
    keys = {}
    for name, areas, body in sections(text):
        inputs = section_inputs(name, areas, facts, packages)
        keys[name] = digest({
            "section": name,
            "mode": mode_class(body, mode),
            "plan": plan_text if "gate_plan" in body else "",
            "env": env,
            "inputs": digest(sorted((p, ids[p]) for p in inputs)),
        })
    return keys


def load_record(directory, key, repo):
    path = directory / f"{key}.json"
    try:
        record = json.loads(path.read_text(encoding="utf-8"))
    except (OSError, ValueError):
        return None
    if record.get("key") != key or record.get("repository") != repo:
        return None
    return record


def evidence(record):
    return (f"run {record['run']} at {record['time']}, commit {record['commit'][:12]}"
            f"{' with uncommitted changes' if record.get('dirty') else ''}, report {record['report']}")


def prepare(args):
    state = Path(args.state)
    state.mkdir(parents=True, exist_ok=True)
    text = (ROOT / gate_select.CHECKS).read_text(encoding="utf-8")
    ids = file_ids()
    packages = gate_select.go_packages()
    plan_text = Path(args.plan).read_text(encoding="utf-8") if args.plan and Path(args.plan).is_file() else ""
    env = environment(os.environ.get("GATEWAY_GATE_PROFILE", "private"))
    keys = section_keys(text, ids, packages, args.mode, env, plan_text,
                        exported=gate_select.exported(list(ids)))
    directory, repo = records_dir(), repository_id()
    run = datetime.datetime.now(datetime.timezone.utc).strftime("%Y%m%dT%H%M%SZ") + "-" + uuid.uuid4().hex[:8]
    (state / "run.json").write_text(json.dumps({"run": run, "mode": args.mode, "keys": keys,
                                                "stages": stages(text)}), encoding="utf-8")
    lines = []
    if os.environ.get(RERUN_ENV) != "1":
        for name, key in keys.items():
            record = None if name in NEVER_REUSED else load_record(directory, key, repo)
            if record:
                lines.append(f"{name}\t{evidence(record)}")
    (state / "reusable").write_text("".join(line + "\n" for line in lines), encoding="utf-8")
    forced = " (GATEWAY_GATE_RERUN=1: nothing reused)" if os.environ.get(RERUN_ENV) == "1" else ""
    print(f"gate records: {len(lines)} of {len(keys)} sections have a pass on identical inputs{forced}")
    return 0


def read_pairs(path):
    if not path.is_file():
        return []
    return [line.split("\t", 1) for line in path.read_text(encoding="utf-8").splitlines() if "\t" in line]


def commit(args):
    state = Path(args.state)
    run_file = state / "run.json"
    if not run_file.is_file():
        return 0
    run = json.loads(run_file.read_text(encoding="utf-8"))
    directory, repo = records_dir(), repository_id()
    directory.mkdir(parents=True, exist_ok=True)
    (directory / "runs").mkdir(exist_ok=True)
    head = git("rev-parse", "HEAD").strip()
    dirty = bool(git("status", "--porcelain", "--untracked-files=no").strip())
    now = datetime.datetime.now().astimezone().isoformat(timespec="seconds")
    report = directory / "runs" / f"{run['run']}.json"
    passed = dict(read_pairs(state / "passed"))
    failed = dict(read_pairs(state / "failed"))
    reused = dict(read_pairs(state / "reused"))
    unaffected = {name for name, _ in read_pairs(state / "unaffected")}
    rows = []
    for name, key in run["keys"].items():
        row = {"stage": run.get("stages", {}).get(name, ""), "section": name}
        if name in failed:
            row.update(result="failed", seconds=int(failed[name]))
        elif name in passed:
            row.update(result="passed", seconds=int(passed[name]))
            record = {"key": key, "section": name, "repository": repo, "run": run["run"], "time": now,
                      "commit": head, "dirty": dirty, "report": str(report), "mode": run["mode"],
                      "seconds": passed[name]}
            (directory / f"{key}.json").write_text(json.dumps(record, indent=1) + "\n", encoding="utf-8")
        elif name in reused:
            row.update(result="reused", source=reused[name])
        elif name in unaffected:
            row.update(result="not affected")
        else:
            row.update(result="not run")
        rows.append(row)
    report.write_text(json.dumps({"run": run["run"], "mode": run["mode"], "status": args.status, "commit": head,
                                  "dirty": dirty, "time": now, "sections": rows}, indent=1) + "\n",
                      encoding="utf-8")
    print(table(rows, run, args.status, report))
    return 0


def stage_row(stage, rows):
    results = {r["result"] for r in rows}
    seconds = sum(r.get("seconds", 0) for r in rows)
    for result in ("failed", "passed", "reused", "not affected"):
        if result in results:
            return {"stage": stage, "section": "", "result": result, "seconds": seconds}
    return {"stage": stage, "section": "", "result": "not run", "seconds": seconds}


def table(rows, run, status, report):
    """The status view: every stage and section with its result and time.
    The release's evidence (RELEASED.md) is the same rows."""
    def result(row):
        if row["result"] == "reused" and row.get("source"):
            return "reused from " + row["source"].split(", report ")[0]
        return row["result"]

    def seconds(row):
        return f"{row['seconds']} s" if row["result"] in ("passed", "failed") or (not row["section"] and row["seconds"]) else ""
    lines = [f"gate status: run {run['run']}, {run['mode']}, {'passed' if str(status) == '0' else 'FAILED'}; report {report}",
             f"  {'stage / section':<44} {'result':<12} time",
             f"  {'-' * 44} {'-' * 12} ----"]
    order = []
    for row in rows:
        if row["stage"] not in order:
            order.append(row["stage"])
    for stage in order:
        group = [r for r in rows if r["stage"] == stage]
        head = stage_row(stage, group)
        lines.append(f"  {stage:<44} {result(head):<12} {seconds(head)}")
        for row in group:
            lines.append(f"    {row['section']:<42} {result(row):<12} {seconds(row)}".rstrip())
    return "\n".join(lines)


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter,
                                     allow_abbrev=False)
    sub = parser.add_subparsers(dest="command", required=True)
    p = sub.add_parser("prepare")
    p.add_argument("--state", required=True)
    p.add_argument("--mode", required=True, choices=("fast", "changed", "full", "release"))
    p.add_argument("--plan")
    c = sub.add_parser("commit")
    c.add_argument("--state", required=True)
    c.add_argument("--status", required=True)
    args = parser.parse_args(argv)
    try:
        return prepare(args) if args.command == "prepare" else commit(args)
    except (RecordError, gate_select.SelectError, OSError, ValueError, KeyError) as error:
        # Never a reason to skip: without records every section runs.
        print(f"gate records: {error}; nothing is reused", file=sys.stderr)
        if args.command == "prepare":
            Path(args.state).mkdir(parents=True, exist_ok=True)
            (Path(args.state) / "reusable").write_text("", encoding="utf-8")
        return 0


if __name__ == "__main__":
    sys.exit(main())
