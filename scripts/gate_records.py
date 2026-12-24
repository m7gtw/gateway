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

    estimate --mode M              how long the run should take, from the
                                   times of earlier runs, and its budget
    prepare --state DIR --mode M   keys of every section; DIR/reusable lists
                                   the sections with a record for their key
    commit --state DIR --status N  records the sections that passed, writes
                                   the run report (every section ran, reused
                                   or skipped), prints it

Records live in the repository's own Git directory (<git common dir>/
m7gtw-gate-records, shared by its worktrees, never versioned) or in
GATEWAY_GATE_RECORDS. A record is trusted only when it names this repository
and its own key. The key holds the platform and the tool versions, so a pass
on macOS is never evidence for Linux: the same rules give a workstation, a
clean Linux container that reproduces CI before a push (its records live in
a Docker volume) and a pull request's CI run (its records travel in that
pull request's cache) each their own reuse.

A CI run whose result a release depends on reuses nothing: under GitHub
Actions every run that is not a pull request's (a push to main or a release
line, a tag, a scheduled or manual run) runs every section, whatever a
records directory holds, as it reads no dependency or build cache (the
supply-chain rule of AGENTS.md). A shard of a CI job never records or reuses
(it runs part of a section). Sections that produce what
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
import shutil
import subprocess
import sys
import uuid

import gate_select

ROOT = gate_select.ROOT
RECORDS_ENV = "GATEWAY_GATE_RECORDS"
RERUN_ENV = "GATEWAY_GATE_RERUN"
# The Go coverage profiles a run must leave (the CI Go job merges them into
# its shard's profile, and the required gate job into the report). The
# section that writes them keeps a copy in its record, and a reuse of that
# section restores the copy, so a run that reuses the Go round still leaves
# the coverage that round measured on these very inputs. A record without
# the copy is not reused while profiles are asked for: the round runs.
COVERAGE_ENV = "GATEWAY_GO_COVERAGE_DIR"
COVERAGE_SECTIONS = {"Go round"}


def gates_a_release(environ=None):
    """Whether this is a CI run a release depends on: under GitHub Actions,
    every event but a pull request. Such a run reads no record."""
    environ = os.environ if environ is None else environ
    return environ.get("GITHUB_ACTIONS") == "true" and environ.get("GITHUB_EVENT_NAME") != "pull_request"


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
    service fixtures). The checks script runs changed as fast with a
    selection, so a body that reads $mode sees fast in both."""
    if "$mode" in body:
        return "fast" if mode == "changed" else mode
    return "fast" if mode in ("fast", "changed") else "full"


def plan_inputs(plan_text):
    """What a section that reads the selection plan depends on: the Go
    packages of the Go round and of the PostgreSQL step. Not the base, the
    merge base, the changed paths or the reasons: the same packages on the
    same inputs are the same run, so a branch's run and the batch gate's on the
    merged tree share their keys even when the base moved."""
    if not plan_text:
        return ""
    try:
        plan = json.loads(plan_text)
    except ValueError:
        return plan_text
    if not isinstance(plan, dict):
        return plan_text
    return json.dumps({k: plan.get(k) for k in ("go_unit", "go_postgres")}, sort_keys=True)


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
    # Name and size, not the time a tool was installed: the pins are in the
    # lock, an input of every section, and an installation time would make
    # every restored cache and every container a different environment.
    listing = sorted(f"{p.name}:{p.stat().st_size}"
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
            "plan": plan_inputs(plan_text) if "gate_plan" in body else "",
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


def coverage_dir():
    """The directory the run must leave Go coverage profiles in, or None."""
    value = os.environ.get(COVERAGE_ENV, "")
    return Path(value) if value else None


def kept_coverage(directory, key):
    """The profiles a record of a coverage section kept, or [] when none."""
    kept = directory / f"{key}.coverage"
    return sorted(kept.glob("*.out")) if kept.is_dir() else []


def keep_coverage(directory, key, source):
    """Copies the run's profiles into the record; False when there are none."""
    profiles = sorted(source.glob("*.out")) if source and source.is_dir() else []
    kept = directory / f"{key}.coverage"
    shutil.rmtree(kept, ignore_errors=True)
    if not profiles:
        return False
    kept.mkdir(parents=True)
    for profile in profiles:
        shutil.copyfile(profile, kept / profile.name)
    return True


def restore_coverage(directory, key, target):
    """Copies a reused record's profiles into the run's coverage directory."""
    profiles = kept_coverage(directory, key)
    if not profiles or target is None:
        return 0
    target.mkdir(parents=True, exist_ok=True)
    for profile in profiles:
        shutil.copyfile(profile, target / profile.name)
    return len(profiles)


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
    lines, deferrable = [], []
    fresh = os.environ.get(RERUN_ENV) == "1" or gates_a_release()
    if not fresh:
        for name, key in keys.items():
            record = load_record(directory, key, repo)
            if record and name in COVERAGE_SECTIONS and coverage_dir() and not kept_coverage(directory, key):
                # Reused, it would leave no coverage profile: it runs.
                record = None
            if record:
                # A producer with a pass is deferred, not reused: the gate
                # runs it before the first later section that runs.
                (deferrable if name in NEVER_REUSED else lines).append(f"{name}\t{evidence(record)}")
    (state / "reusable").write_text("".join(line + "\n" for line in lines), encoding="utf-8")
    (state / "deferrable").write_text("".join(line + "\n" for line in deferrable), encoding="utf-8")
    forced = ""
    if gates_a_release():
        forced = " (a CI run a release depends on: nothing reused)"
    elif fresh:
        forced = " (GATEWAY_GATE_RERUN=1: nothing reused)"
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
            if name in COVERAGE_SECTIONS and coverage_dir():
                record["coverage"] = keep_coverage(directory, key, coverage_dir())
            (directory / f"{key}.json").write_text(json.dumps(record, indent=1) + "\n", encoding="utf-8")
        elif name in reused:
            row.update(result="reused", source=reused[name])
            if name in COVERAGE_SECTIONS and coverage_dir():
                restored = restore_coverage(directory, key, coverage_dir())
                print(f"gate records: {name}: {restored} coverage profile(s) of the reused run restored")
        elif name in unaffected:
            row.update(result="not affected")
        else:
            row.update(result="not run")
        rows.append(row)
    partial = partial_run()
    try:
        load = round(os.getloadavg()[0] / (os.cpu_count() or 1), 2)
    except (OSError, AttributeError):
        load = None
    report.write_text(json.dumps({"run": run["run"], "mode": run["mode"], "status": args.status, "commit": head,
                                  "dirty": dirty, "time": now, "partial": partial, "load": load,
                                  "failed": [row["section"] for row in rows if row["result"] == "failed"],
                                  "sections": rows}, indent=1) + "\n",
                      encoding="utf-8")
    print(table(rows, run, args.status, report, partial))
    reused_all = all_reused(rows)
    if str(args.status) == "0" and reused_all:
        print("gate: every section of this run was reused: its inputs equal those of the passing run(s) "
              + "; ".join(reused_all) + ". Nothing ran; cite that run (no gate in double)")
    return 0


def all_reused(rows):
    """The runs whose evidence a run reused, when it ran nothing at all (no
    section passed or failed here and at least one was reused); else []."""
    if any(r["result"] in ("passed", "failed") for r in rows):
        return []
    sources = []
    for row in rows:
        if row["result"] == "reused" and row.get("source"):
            source = row["source"].split(", report ")[0]
            if source not in sources:
                sources.append(source)
    return sources


# The budget of a fast or changed run: never under the floor, twice the
# estimate plus a margin, more on a loaded machine, never over the ceiling.
BUDGET_FLOOR, BUDGET_MARGIN, BUDGET_CEILING = 1800, 600, 7200
BUDGET_ENV = "GATEWAY_GATE_BUDGET_SECONDS"
# A section no earlier run timed: the PostgreSQL step is the long one.
UNTIMED = {"PostgreSQL and analytics store": 1500}
UNTIMED_DEFAULT = 60


def section_times(directory, mode, limit=40):
    """{section: seconds} of the latest pass of each section in the recent
    run reports of this mode's kind. A changed run runs what a fast run
    does, plus the sections kept out of plain fast: it reads both."""
    kinds = ("fast", "changed") if mode == "changed" else (mode,)
    times = {}
    reports = sorted((Path(directory) / "runs").glob("*.json"))[-limit:]
    for report in reports:
        try:
            data = json.loads(report.read_text(encoding="utf-8"))
        except (OSError, ValueError):
            continue
        if data.get("mode") not in kinds:
            continue
        # A time recorded on a loaded machine is brought back to an unloaded
        # one, so the current load is counted once, not on top of the old.
        recorded = data.get("load")
        slowed = max(1.0, recorded) if isinstance(recorded, (int, float)) else 1.0
        for row in data.get("sections", []):
            if row.get("result") == "passed" and isinstance(row.get("seconds"), int):
                times[row["section"]] = int(row["seconds"] / min(3.0, slowed))
    return times


def estimate(mode, selected, times, text, load=None, cpus=None):
    """What a run should take: per stage, the recorded time of every section
    the selection runs (an untimed one counts with a default), the load of
    the machine, and the budget that follows. `selected` is the set of
    areas, or None for every section."""
    by_stage, untimed = {}, []
    stage_of = stages(text)
    # Sections of this mode: the ones an earlier run of its kind timed, and
    # the long step even when none did.
    for name, areas, _body in sections(text):
        if name not in times and name not in UNTIMED:
            continue
        if selected is not None and "always" not in areas and not set(areas) & set(selected):
            continue
        seconds = times.get(name)
        if seconds is None:
            seconds = UNTIMED.get(name, UNTIMED_DEFAULT)
            untimed.append(name)
        by_stage[stage_of.get(name, "")] = by_stage.get(stage_of.get(name, ""), 0) + seconds
    total = sum(by_stage.values())
    # The PostgreSQL section runs beside the browser-export stage:
    # the shorter of the two adds nothing to the wall-clock time.
    total -= min(by_stage.get("postgres", 0), by_stage.get("browser-export", 0))
    factor = 1.0
    if load is not None and cpus:
        factor = min(3.0, max(1.0, load / cpus))
    budget = int(min(BUDGET_CEILING, max(BUDGET_FLOOR, 2 * total * factor + BUDGET_MARGIN)))
    return {"seconds": total, "stages": by_stage, "untimed": untimed, "factor": factor, "budget": budget}


def estimate_text(mode, result, load=None, cpus=None):
    parts = ", ".join(f"{stage} {seconds // 60} min" if seconds >= 90 else f"{stage} {seconds} s"
                      for stage, seconds in result["stages"].items() if seconds)
    lines = [f"gate estimate ({mode}): about {max(1, round(result['seconds'] / 60))} min from the times of earlier runs"
             + (f" ({parts})" if parts else "") + f"; budget {result['budget'] // 60} min"]
    if result["untimed"]:
        lines.append("  no earlier time, a default counted: " + ", ".join(result["untimed"]))
    if result["factor"] > 1.05:
        lines.append(f"  the machine is loaded (load {load:.0f} on {cpus} CPUs): expect about {result['factor']:.1f} times the "
                     "estimate; the budget allows for it. Fewer gates at once finish sooner.")
    return "\n".join(lines)


def run_estimate(mode, environ=None):
    """The budget in seconds of a fast or changed run, printed with its
    estimate before anything runs; None when it cannot be computed."""
    environ = os.environ if environ is None else environ
    forced = environ.get(BUDGET_ENV, "").strip()
    if forced:
        if not forced.isdigit() or not BUDGET_FLOOR <= int(forced) <= 86400:
            raise RecordError(f"{BUDGET_ENV} must be whole seconds between {BUDGET_FLOOR} and 86400: a budget under the "
                              "floor would cut a run that fits")
        print(f"gate budget: {int(forced) // 60} min ({BUDGET_ENV})", file=sys.stderr)
        return int(forced)
    text = (ROOT / gate_select.CHECKS).read_text(encoding="utf-8")
    selected = None
    if mode == "changed":
        try:
            _base, paths = gate_select.changed_paths(gate_select.default_base())
            areas = gate_select.plan(paths, gate_select.go_packages())["areas"]
            selected = None if "all" in areas else set(areas)
        except (gate_select.SelectError, OSError, ValueError):
            selected = None  # as the gate does: everything
    try:
        load, cpus = os.getloadavg()[0], os.cpu_count() or 1
    except (OSError, AttributeError):
        load, cpus = None, None
    result = estimate(mode, selected, section_times(records_dir(), mode), text, load, cpus)
    print(estimate_text(mode, result, load, cpus), file=sys.stderr)
    return result["budget"]


def partial_run(environ=None):
    """"" for a whole run; otherwise what part of the gate this run was, so
    its "passed" is never read as the gate's."""
    stages = (os.environ if environ is None else environ).get("GATEWAY_GATE_STAGES", "").strip()
    if stages in ("", "all"):
        return ""
    if stages == "quick":
        return "pre: only the static checks ahead of the console build and the public export"
    if stages == "local":
        if (os.environ if environ is None else environ).get("GATEWAY_GATE_POSTGRES") == "1":
            return "local: the changed gate in the isolated runner, without the public export (pre) and Semgrep (the launcher)"
        return ("local: the changed gate in the isolated runner, without the PostgreSQL stage (--postgres), "
                "the public export (pre) and Semgrep (the launcher)")
    return "only the stage(s) " + stages


def stage_row(stage, rows):
    results = {r["result"] for r in rows}
    seconds = sum(r.get("seconds", 0) for r in rows)
    for result in ("failed", "passed", "reused", "not affected"):
        if result in results:
            return {"stage": stage, "section": "", "result": result, "seconds": seconds}
    return {"stage": stage, "section": "", "result": "not run", "seconds": seconds}


def table(rows, run, status, report, partial=""):
    """The status view: every stage and section with its result and time.
    The release's evidence (RELEASED.md) is the same rows."""
    def result(row):
        if row["result"] == "reused" and row.get("source"):
            return "reused from " + row["source"].split(", report ")[0]
        return row["result"]

    def seconds(row):
        return f"{row['seconds']} s" if row["result"] in ("passed", "failed") or (not row["section"] and row["seconds"]) else ""
    verdict = "passed" if str(status) == "0" else "FAILED"
    # The static stage runs on past a failure: one run can fail in
    # several sections, and the verdict names them all.
    failed = [row["section"] for row in rows if row["result"] == "failed"]
    if failed:
        verdict += f" in {len(failed)} section{'s' if len(failed) > 1 else ''} ({', '.join(failed)})"
    if partial:
        verdict = f"PARTIAL ({partial}), {verdict}"
    lines = [f"gate status: run {run['run']}, {run['mode']}, {verdict}; report {report}",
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
    e = sub.add_parser("estimate")
    e.add_argument("--mode", required=True, choices=("fast", "changed"))
    args = parser.parse_args(argv)
    if args.command == "estimate":
        try:
            print(run_estimate(args.mode))
            return 0
        except (RecordError, gate_select.SelectError, OSError, ValueError, KeyError) as error:
            print(f"gate estimate: {error}", file=sys.stderr)
            return 1
    try:
        return prepare(args) if args.command == "prepare" else commit(args)
    except (RecordError, gate_select.SelectError, OSError, ValueError, KeyError) as error:
        # Never a reason to skip: without records every section runs.
        print(f"gate records: {error}; nothing is reused", file=sys.stderr)
        if args.command == "prepare":
            Path(args.state).mkdir(parents=True, exist_ok=True)
            (Path(args.state) / "reusable").write_text("", encoding="utf-8")
        return 0


def _self_test():
    import json
    import os
    from pathlib import Path
    import shutil
    import sys
    import tempfile
    import unittest
    from unittest import mock

    records = sys.modules[__name__]

    select = records.gate_select

    class Environment(unittest.TestCase):

        def test_only_a_pull_request_run_of_ci_may_reuse(self):
            self.assertFalse(records.gates_a_release({}))
            self.assertFalse(records.gates_a_release({"GITHUB_ACTIONS": "true", "GITHUB_EVENT_NAME": "pull_request"}))
            for event in ("push", "workflow_dispatch", "schedule", "release", ""):
                self.assertTrue(records.gates_a_release({"GITHUB_ACTIONS": "true", "GITHUB_EVENT_NAME": event}), event)

    class RoundTrip(unittest.TestCase):

        @classmethod
        def setUpClass(cls):
            # The tree does not change between this class's prepares: list it,
            # the packages and the tools once.
            cached = {"ids": records.file_ids(), "packages": select.go_packages(),
                      "env": records.environment("private")}
            cls.patches = [mock.patch.object(records, "file_ids", lambda: cached["ids"]),
                           mock.patch.object(select, "go_packages", lambda *a: cached["packages"]),
                           mock.patch.object(records, "environment", lambda *a: cached["env"]),
                           # These tests record and reuse sections; a release run in
                           # CI (a push, not a pull request) does neither by design,
                           # so the class runs as a workstation would.
                           mock.patch.dict(os.environ, {"GITHUB_ACTIONS": ""})]
            for patch in cls.patches:
                patch.start()

        @classmethod
        def tearDownClass(cls):
            for patch in cls.patches:
                patch.stop()

        def setUp(self):
            self.scratch = Path(tempfile.mkdtemp(prefix="gate-records-"))
            self.addCleanup(shutil.rmtree, self.scratch, ignore_errors=True)
            patcher = mock.patch.dict(os.environ, {records.RECORDS_ENV: str(self.scratch / "records")})
            patcher.start()
            self.addCleanup(patcher.stop)
            os.environ.pop(records.RERUN_ENV, None)
            # The CI job that runs these tests asks the gate for coverage
            # profiles; a test sets the variable itself when it means to.
            os.environ.pop(records.COVERAGE_ENV, None)

        def prepare(self, name):
            state = self.scratch / name
            self.assertEqual(records.main(["prepare", "--state", str(state), "--mode", "full"]), 0)
            return state, (state / "reusable").read_text(encoding="utf-8")

        def test_a_passed_section_is_reused_on_identical_inputs_and_never_otherwise(self):
            state, reusable = self.prepare("first")
            self.assertEqual(reusable, "")
            (state / "passed").write_text("browser suite\t95\nconsole build\t30\n", encoding="utf-8")
            self.assertEqual(records.main(["commit", "--state", str(state), "--status", "0"]), 0)
            report = json.loads(next((self.scratch / "records/runs").glob("*.json")).read_text(encoding="utf-8"))
            self.assertEqual({r["section"]: r["result"] for r in report["sections"]}["browser suite"], "passed")

            _, reusable = self.prepare("second")
            names = [line.split("\t")[0] for line in reusable.splitlines()]
            # The build writes what later sections read: never reused.
            self.assertEqual(names, ["browser suite"])
            self.assertIn("report ", reusable)

            with mock.patch.dict(os.environ, {records.RERUN_ENV: "1"}):
                _, reusable = self.prepare("forced")
            self.assertEqual(reusable, "")

            # A CI run a release depends on reads no record: every event of a
            # workflow but a pull request, whose cache is its own.
            for event, expected in (("push", []), ("workflow_dispatch", []), ("schedule", []),
                                    ("pull_request", ["browser suite"])):
                with self.subTest(event=event), mock.patch.dict(os.environ, {"GITHUB_ACTIONS": "true", "GITHUB_EVENT_NAME": event}):
                    _, reusable = self.prepare("ci-" + event)
                    self.assertEqual([line.split("\t")[0] for line in reusable.splitlines()], expected)

            # A record that names another repository, or sits under another key,
            # is not evidence.
            for path in (self.scratch / "records").glob("*.json"):
                record = json.loads(path.read_text(encoding="utf-8"))
                path.write_text(json.dumps(dict(record, repository="/elsewhere/.git")), encoding="utf-8")
            _, reusable = self.prepare("foreign")
            self.assertEqual(reusable, "")
            for path in (self.scratch / "records").glob("*.json"):
                record = json.loads(path.read_text(encoding="utf-8"))
                path.write_text(json.dumps(dict(record, repository=records.repository_id(), key="0" * 64)),
                                encoding="utf-8")
            _, reusable = self.prepare("rekeyed")
            self.assertEqual(reusable, "")

    suite = unittest.TestSuite([
        Environment('test_only_a_pull_request_run_of_ci_may_reuse'),
        RoundTrip('test_a_passed_section_is_reused_on_identical_inputs_and_never_otherwise'),
    ])
    return 0 if unittest.TextTestRunner(verbosity=2).run(suite).wasSuccessful() else 1


if __name__ == "__main__":
    import sys

    if sys.argv[1:] == ["--self-test"]:
        raise SystemExit(_self_test())

    sys.exit(main())
