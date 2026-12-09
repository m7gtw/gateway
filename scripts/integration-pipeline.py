#!/usr/bin/env python3
"""The integration of a commit of main, as one resumable pipeline.

Integrating main is a fixed sequence, each step of which can fail for its
own reason: the gate, the clean-Linux run of the public CI, the push (with
the site deploy), the export to the public repository, the public CI. A
failure at the fourth step used to mean starting again at the first. This
runs them in order, records each step that finished under the commit, and a
second run for the same commit resumes at the step that failed:

    scripts/integration-pipeline.py --public-clone DIR --message 'export: ...'
    scripts/integration-pipeline.py --status
    scripts/integration-pipeline.py --dry-run --public-clone DIR --message M

    gate        scripts/quality-gate.sh local, the gate every change runs on its
                final commit (rule 16), so a merge whose inputs equal a
                change's passing run reuses every section (its sections are themselves
                reused by content hash, scripts/gate_records.py)
    ci-local    scripts/ci-local.sh: the public CI's jobs in the isolated
                runner, recorded under the exported tree's hash; not a step
                with --by-pull-request, whose public CI is that run
    push        scripts/push-main.sh: pushes main, deploys the site (only
                what changed)
    export      scripts/export-public.py --onto the public clone, then the
                push of the public main; skipped when the clone already
                holds this commit's public tree. With --by-pull-request it
                is scripts/public-export/open-pull-request.sh instead, which
                moves public main only after the required checks passed
    public-ci   waits for the public CI's run on the exported commit; when
                a job failed, rerun only that job (gh run rerun RUN
                --failed) and run this again

The record is keyed by the commit: another commit starts at the first step,
and nothing is carried over. --from STEP runs again from a step that is
recorded as done; --only STEP runs one. The steps are idempotent by
themselves (a pushed commit is not pushed twice, an exported tree is not
committed twice), so repeating one is safe; the record only saves the time.
"""
import argparse
import datetime
import json
import os
from pathlib import Path
import subprocess
import sys
import time

ROOT = Path(__file__).resolve().parent.parent
ORDER = ("gate", "ci-local", "push", "export", "public-ci")
RECORDS_ENV = "INTEGRATION_PIPELINE_RECORDS"
PUBLIC_REPOSITORY = os.environ.get("M7GTW_PUBLIC_REPOSITORY", "m7gtw/gateway")


class PipelineError(Exception):
    pass


def git(*args, cwd=ROOT):
    result = subprocess.run(["git", *args], cwd=cwd, capture_output=True, text=True)
    if result.returncode:
        raise PipelineError(f"git {' '.join(args)} failed: {result.stderr.strip()[-300:]}")
    return result.stdout.strip()


def records_dir():
    configured = os.environ.get(RECORDS_ENV, "").strip()
    if configured:
        return Path(configured)
    return Path(git("rev-parse", "--path-format=absolute", "--git-common-dir")) / "m7gtw-gate-records" / "pipeline"


def now():
    return datetime.datetime.now().astimezone().isoformat(timespec="seconds")


def load(commit, directory):
    try:
        state = json.loads((directory / f"{commit}.json").read_text(encoding="utf-8"))
    except (OSError, ValueError):
        return {"commit": commit, "steps": {}}
    if state.get("commit") != commit or not isinstance(state.get("steps"), dict):
        return {"commit": commit, "steps": {}}
    return state


def save(state, directory):
    directory.mkdir(parents=True, exist_ok=True)
    path = directory / f"{state['commit']}.json"
    scratch = path.with_suffix(".json.tmp")
    scratch.write_text(json.dumps(state, indent=1, sort_keys=True) + "\n", encoding="utf-8")
    os.replace(scratch, path)


def call(command, cwd=ROOT):
    """A step's command: its output is the user's; a failure stops the step."""
    print("+ " + " ".join(str(part) for part in command), flush=True)
    result = subprocess.run([str(part) for part in command], cwd=cwd)
    if result.returncode:
        raise PipelineError(f"{command[0]} exited {result.returncode}")


def public_tree(commit):
    out = subprocess.run([sys.executable, str(ROOT / "scripts/ci_local.py"), "tree", "--rev", commit], cwd=ROOT,
                         capture_output=True, text=True)
    if out.returncode:
        raise PipelineError("cannot compute the commit's public tree: " + out.stderr.strip()[-300:])
    return out.stdout.strip()


def step_gate(context):
    call(["sh", "scripts/quality-gate.sh", "local"])


def step_ci_local(context):
    call(["sh", "scripts/ci-local.sh", "--rev", context["commit"]])


def step_push(context):
    call(["sh", "scripts/push-main.sh"])


def step_export(context):
    clone, message = context["clone"], context["message"]
    if context["by_pull_request"]:
        # Exports, opens the pull request, waits for the required checks and
        # only then moves public main: it covers the next step too.
        call(["sh", "scripts/public-export/open-pull-request.sh", clone, message, context["commit"]])
        return
    if git("rev-parse", "HEAD^{tree}", cwd=clone) == public_tree(context["commit"]):
        print("export: the public clone already holds this commit's public tree; not exported again")
    else:
        call([sys.executable, "scripts/export-public.py", "--rev", context["commit"], "--onto", clone, "--message", message])
    call(["git", "push", "origin", "HEAD:main"], cwd=clone)


def step_public_ci(context):
    exported = git("rev-parse", "HEAD", cwd=context["clone"])
    deadline = time.monotonic() + 600
    while True:
        listed = subprocess.run(["gh", "run", "list", "--repo", PUBLIC_REPOSITORY, "--workflow", "ci.yml", "--commit", exported,
                                 "--json", "databaseId,status,conclusion", "--limit", "1"], capture_output=True, text=True)
        if listed.returncode:
            raise PipelineError("gh run list failed: " + listed.stderr.strip()[-300:])
        runs = json.loads(listed.stdout or "[]")
        if runs:
            break
        if time.monotonic() > deadline:
            raise PipelineError(f"the public CI started no run for {exported[:12]} within ten minutes")
        time.sleep(15)
    run = str(runs[0]["databaseId"])
    watched = subprocess.run(["gh", "run", "watch", run, "--repo", PUBLIC_REPOSITORY, "--exit-status", "--interval", "30"])
    if watched.returncode:
        raise PipelineError(f"public CI run {run} did not pass. Rerun only the failed jobs: "
                            f"gh run rerun {run} --repo {PUBLIC_REPOSITORY} --failed; then run this pipeline again, "
                            "which resumes here")
    print(f"public-ci: run {run} passed on {exported[:12]}")


STEPS = {"gate": step_gate, "ci-local": step_ci_local, "push": step_push, "export": step_export,
         "public-ci": step_public_ci}


def pipeline_steps(by_pull_request):
    """The steps of a run. By pull request, the pull request's public CI is
    the clean Linux run: no ci-local step before the push, and
    the export step waits for that CI before public main moves."""
    steps = dict(STEPS)
    if by_pull_request:
        del steps["ci-local"]
        del steps["public-ci"]
    return steps


def overrides(commit, directory):
    """The emergency overrides of the clean-Linux record logged for this
    commit (scripts/ci_local.py): a summary never leaves one out."""
    log = directory.parent / "ci-local" / "overrides.log"
    found = []
    try:
        for line in log.read_text(encoding="utf-8").splitlines():
            entry = json.loads(line)
            if entry.get("commit") == commit:
                found.append(f"  OVERRIDE of the clean-Linux record at {entry.get('time')} for {entry.get('what')}: {entry.get('reason')}")
    except (OSError, ValueError):
        pass
    return found


def status_text(state, directory=None):
    lines = [f"integration of {state['commit'][:12]}:"]
    for name in ORDER:
        done = state["steps"].get(name)
        if not done:
            lines.append(f"  {name:<10} pending")
        elif done["status"] == "done":
            lines.append(f"  {name:<10} done at {done['time']} ({done['seconds']} s)")
        else:
            lines.append(f"  {name:<10} FAILED at {done['time']}: {done.get('error', '')}")
    if directory is not None:
        lines += overrides(state["commit"], directory)
    return "\n".join(lines)


def run(context, steps=None, directory=None, start=None, only=None):
    """Runs the steps not yet done for the commit; returns the exit status."""
    steps = STEPS if steps is None else steps
    directory = directory or records_dir()
    state = load(context["commit"], directory)
    names = [name for name in ORDER if name in steps]
    for chosen in (start, only):
        if chosen is not None and chosen not in names:
            raise PipelineError(f"this run has no step {chosen}")
    if start is not None:
        for name in names[names.index(start):]:
            state["steps"].pop(name, None)
    for name in names:
        if only is not None and name != only:
            continue
        done = state["steps"].get(name, {})
        if done.get("status") == "done" and only is None:
            print(f"pipeline: {name} already done for {context['commit'][:12]} at {done['time']}; not repeated", flush=True)
            continue
        if only is None:
            missing = [earlier for earlier in names[:names.index(name)] if state["steps"].get(earlier, {}).get("status") != "done"]
            if missing:
                raise PipelineError(f"{name} cannot run before {', '.join(missing)}")
        print(f"pipeline: {name}", flush=True)
        started = time.monotonic()
        try:
            steps[name](context)
        except (PipelineError, OSError) as error:
            state["steps"][name] = {"status": "failed", "time": now(), "seconds": int(time.monotonic() - started),
                                    "error": str(error)}
            save(state, directory)
            print(f"pipeline: FAILED at {name}: {error}\npipeline: fix it and run the same command: "
                  f"it resumes at {name} for commit {context['commit'][:12]}", file=sys.stderr)
            return 1
        state["steps"][name] = {"status": "done", "time": now(), "seconds": int(time.monotonic() - started)}
        save(state, directory)
        print(f"pipeline: {name} done in {state['steps'][name]['seconds']} s", flush=True)
    if only is None:
        print(f"pipeline: done; {context['commit'][:12]} is integrated")
    for line in overrides(context["commit"], directory):
        print("pipeline:" + line[1:], file=sys.stderr)
    return 0


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter,
                                     allow_abbrev=False)
    parser.add_argument("--public-clone", type=Path, help="a clean clone of the public repository, on its main")
    parser.add_argument("--message", help="the export commit's message")
    parser.add_argument("--by-pull-request", action="store_true",
                        help="export through a pull request (scripts/public-export/open-pull-request.sh)")
    parser.add_argument("--from", dest="start", choices=ORDER, help="run again from this step")
    parser.add_argument("--only", choices=ORDER, help="run this step alone")
    parser.add_argument("--status", action="store_true", help="print the steps recorded for this commit")
    parser.add_argument("--dry-run", action="store_true", help="print what would run and what is already done")
    args = parser.parse_args(argv)
    try:
        commit = git("rev-parse", "HEAD")
        directory = records_dir()
        if args.status or args.dry_run:
            state = load(commit, directory)
            print(status_text(state, directory))
            if args.dry_run:
                pending = [name for name in ORDER if state["steps"].get(name, {}).get("status") != "done"]
                print("would run: " + (", ".join(pending) if pending else "nothing"))
            return 0
        branch = subprocess.run(["git", "symbolic-ref", "--quiet", "--short", "HEAD"], cwd=ROOT, capture_output=True, text=True).stdout.strip()
        if branch != "main":
            raise PipelineError(f"on '{branch or 'a detached HEAD'}', not main: the pipeline integrates main")
        if git("status", "--porcelain"):
            raise PipelineError("the tree has uncommitted changes: every step runs on the commit")
        if not args.public_clone or not args.message:
            raise PipelineError("--public-clone and --message are required (the export's clone and commit message)")
        context = {"commit": commit, "clone": args.public_clone.resolve(), "message": args.message,
                   "by_pull_request": args.by_pull_request}
        return run(context, pipeline_steps(args.by_pull_request), directory, args.start, args.only)
    except PipelineError as error:
        print(f"pipeline: {error}", file=sys.stderr)
        return 2


if __name__ == "__main__":
    sys.exit(main())
