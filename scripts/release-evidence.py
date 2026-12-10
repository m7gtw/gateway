#!/usr/bin/env python3
"""A release is tagged only on a commit where a CI run passed every release group.

The public CI (.github/workflows/ci.yml) runs the release gate on every push
to main (or to a release line) and on a manual run: one job per group of the
public release gate (public_release_groups in scripts/quality-gate-checks.sh),
the long groups in shards, and an aggregate job that passes only when every
one of them did, beside the same run's fast gate and scanner jobs, which run
the rest of the release gate on the same commit. A tag runs no gate: this
script is the check the release's evidence job runs (release.yml), and the
one a person runs before tagging:

    release-evidence.py check --repository OWNER/REPO --sha SHA [--wait-minutes N]

With --wait-minutes, a commit whose run is still going (the push's, when the
tag follows the merge closely) is asked again every minute until one passes,
every run on it ended, or the time is up; a run that ended without passing
refuses at once.

It reads, at that exact commit, the workflow's release matrix and the public
release gate's list of groups, and fails closed unless:

- the matrix holds every group of the public release gate, and each sharded
  group every K/N of one N exactly once (a group or shard dropped from the
  workflow would be a part of the gate no run proves);
- a completed run of the workflow on that commit, from a push or a manual
  run, concluded success (every job of it: the fast gate, the scanners and
  the release jobs), and
  its latest attempt of every expected job (each group or shard, and the
  aggregate) concluded success. A job that was skipped, cancelled, failed or
  is missing is not evidence.

A shard rerun alone (gh run rerun RUN --failed) is a new attempt of the same
run: the jobs of every attempt are read and each job's latest attempt
decides, so the shards that passed before still count and a shard that
failed and then passed counts as passed. The jobs hand nothing to each
other, so a partial rerun loses nothing (unlike job outputs, which a partial
rerun of release.yml can lose).

    release-evidence.py expected --repository OWNER/REPO --sha SHA

prints the job names the commit must report. Both commands read the GitHub
API through the GitHub CLI (`gh api`); in Actions, GH_TOKEN with
`actions: read` and `contents: read` is enough. Standard library only.
"""
import argparse
import base64
import json
import os
import re
import subprocess
import sys
import time

WORKFLOW = ".github/workflows/ci.yml"
CHECKS = "scripts/quality-gate-checks.sh"
JOB = "release"
AGGREGATE = "Release gate (every group passed)"
SHA = re.compile(r"[0-9a-f]{40}")
REPOSITORY = re.compile(r"[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+")
# The events whose runs carry the release jobs: a push to main (or to a
# release line) and a manual run. A pull request's run has none.
EVENTS = ("push", "workflow_dispatch")
GROUPS = re.compile(r'^public_release_groups="([a-z -]+)"$', re.M)
ENTRY = re.compile(r'^ +- \{group: ([a-z-]+), shard: "?([0-9/]*)"?, timeout: [0-9]+\}$', re.M)


class EvidenceError(Exception):
    def __init__(self, message, pending=False):
        super().__init__(message)
        # True while a run on the commit has not ended: asking again may pass.
        self.pending = pending


def gate_groups(checks_text):
    """The groups of the public release gate, from the gate's own list."""
    found = GROUPS.search(checks_text)
    if not found or not found.group(1).split():
        raise EvidenceError(f"{CHECKS} names no public release groups")
    return found.group(1).split()


def release_matrix(workflow_text):
    """[(group, shard)] of the workflow's release job."""
    block = workflow_text.split(f"\n  {JOB}:\n", 1)
    if len(block) != 2:
        raise EvidenceError(f"{WORKFLOW} has no {JOB} job")
    block = block[1].split("\n    steps:\n", 1)[0]
    return ENTRY.findall(block)


def expected_jobs(workflow_text, checks_text):
    """The job names a push run of this workflow must report as passed, after
    proving the matrix covers every group and every shard once."""
    groups = gate_groups(checks_text)
    entries = release_matrix(workflow_text)
    problems = []
    if not entries:
        problems.append(f"the {JOB} job has no matrix")
    listed = {}
    for group, shard in entries:
        listed.setdefault(group, []).append(shard)
    for group in groups:
        if group not in listed:
            problems.append(f"group {group} has no job")
    for group in sorted(set(listed) - set(groups)):
        problems.append(f"group {group} is not a group of the gate")
    for group, shards in sorted(listed.items()):
        if shards == [""]:
            continue
        counts = {shard.split("/")[1] if "/" in shard else "" for shard in shards}
        if len(counts) != 1 or "" in counts:
            problems.append(f"group {group}: shards of different counts {shards}")
            continue
        count = int(counts.pop())
        if sorted(shards) != sorted(f"{k}/{count}" for k in range(1, count + 1)):
            problems.append(f"group {group}: shards {shards} are not 1/{count} to {count}/{count} once each")
    if problems:
        raise EvidenceError("the release matrix does not cover the gate: " + "; ".join(problems))
    names = [f"Release gate {group}" + (f" {shard}" if shard else "") for group, shard in entries]
    return sorted(names) + [AGGREGATE]


def latest_attempts(jobs):
    """Each job name's latest attempt: the highest run_attempt, then the
    latest id."""
    latest = {}
    for job in jobs:
        key = (int(job.get("run_attempt") or 1), int(job.get("id") or 0))
        name = job.get("name", "")
        if name not in latest or key > latest[name][0]:
            latest[name] = (key, job)
    return {name: job for name, (_key, job) in latest.items()}


def judge_run(jobs, expected):
    """The problems of one run's jobs against the expected names."""
    latest = latest_attempts(jobs)
    problems = []
    for name in expected:
        job = latest.get(name)
        if job is None:
            problems.append(f"{name}: missing")
        elif job.get("status") != "completed" or job.get("conclusion") != "success":
            problems.append(f"{name}: {job.get('conclusion') or job.get('status')}")
    return problems


def find_evidence(runs, jobs_of, sha, expected):
    """(run, []) for the newest passed run on sha (a push or a manual run)
    whose every expected job passed, else (None, reasons)."""
    reasons = []
    candidates = [r for r in runs if r.get("head_sha") == sha and r.get("event") in EVENTS]
    if not candidates:
        return None, [f"no run of {WORKFLOW} on {sha}"]
    candidates.sort(key=lambda r: r.get("id") or 0, reverse=True)
    for run in candidates:
        label = f"run {run.get('id')}"
        if run.get("status") != "completed" or run.get("conclusion") != "success":
            state = run.get("conclusion") or run.get("status")
            # A run cancelled while it waited has no failed job to rerun:
            # rerun it whole or start a manual run.
            hint = " (rerun it whole: gh run rerun <run>, or start a manual run)" if state == "cancelled" else ""
            reasons.append(f"{label}: {state}{hint}")
            continue
        problems = judge_run(jobs_of(run["id"]), expected)
        if not problems:
            return run, []
        reasons.append(f"{label}: " + "; ".join(problems))
    return None, reasons


def json_items(text, what):
    """Every JSON object in gh's output, one per line or pretty-printed: a
    change in how gh prints must not block every release, and anything that
    is not an object is an error, never an empty answer."""
    decoder, index, items = json.JSONDecoder(), 0, []
    while True:
        while index < len(text) and text[index].isspace():
            index += 1
        if index >= len(text):
            return items
        try:
            item, index = decoder.raw_decode(text, index)
        except json.JSONDecodeError as error:
            raise EvidenceError(f"{what}: gh printed something that is not JSON at {error.pos}") from None
        if not isinstance(item, dict):
            raise EvidenceError(f"{what}: gh printed {type(item).__name__}, not an object")
        items.append(item)


def gh_lines(endpoint, jq):
    """Every item gh api prints for a paginated query with a --jq filter
    (each forced to one compact line by tojson)."""
    what = f"gh api {endpoint.split('?', 1)[0]}"
    done = subprocess.run(["gh", "api", "--paginate", endpoint, "--jq", f"{jq} | tojson"],
                          capture_output=True, text=True, timeout=300)
    if done.returncode:
        raise EvidenceError(f"{what} failed: {done.stderr.strip()[-300:]}")
    return json_items(done.stdout, what)


def gh_file(repository, sha, path):
    done = subprocess.run(["gh", "api", f"repos/{repository}/contents/{path}?ref={sha}", "--jq", ".content"],
                          capture_output=True, text=True, timeout=120)
    if done.returncode:
        raise EvidenceError(f"cannot read {path} at {sha}: {done.stderr.strip()[-300:]}")
    try:
        text = base64.b64decode(done.stdout, validate=False).decode("utf-8")
    except (ValueError, UnicodeDecodeError):
        raise EvidenceError(f"cannot read {path} at {sha}: not base64 text") from None
    if not text.strip():
        raise EvidenceError(f"{path} at {sha} is empty")
    return text


def evidence(repository, sha, lines=gh_lines, read=gh_file):
    """(run, expected) or EvidenceError."""
    if not REPOSITORY.fullmatch(repository):
        raise EvidenceError(f"not a repository: {repository!r}")
    if not SHA.fullmatch(sha):
        raise EvidenceError(f"not a full commit SHA: {sha!r}")
    expected = expected_jobs(read(repository, sha, WORKFLOW), read(repository, sha, CHECKS))
    runs = lines(f"repos/{repository}/actions/workflows/ci.yml/runs?head_sha={sha}&per_page=100",
                 ".workflow_runs[]")

    def jobs_of(run_id):
        return lines(f"repos/{repository}/actions/runs/{run_id}/jobs?filter=all&per_page=100", ".jobs[]")

    run, reasons = find_evidence(runs, jobs_of, sha, expected)
    if run is None:
        # No run yet (a manual run just started), or one still going.
        own = [r for r in runs if r.get("head_sha") == sha and r.get("event") in EVENTS]
        pending = not own or any(r.get("status") != "completed" for r in own)
        raise EvidenceError(f"no run on {sha} passed every release group: " + " | ".join(reasons)
                            + "; rerun a failed shard with gh run rerun <run> --failed, or start a manual run "
                            "(gh workflow run ci.yml --ref <branch>), then tag", pending=pending)
    return run, expected


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("command", choices=("check", "expected"))
    parser.add_argument("--repository", required=True)
    parser.add_argument("--sha", required=True)
    parser.add_argument("--wait-minutes", type=int, default=0,
                        help="ask again every minute while a run on the commit has not ended")
    args = parser.parse_args(argv)
    try:
        if args.command == "expected":
            if not SHA.fullmatch(args.sha):
                raise EvidenceError(f"not a full commit SHA: {args.sha!r}")
            for name in expected_jobs(gh_file(args.repository, args.sha, WORKFLOW),
                                      gh_file(args.repository, args.sha, CHECKS)):
                print(name)
            return 0
        deadline = time.monotonic() + args.wait_minutes * 60
        while True:
            try:
                run, expected = evidence(args.repository, args.sha)
                break
            except EvidenceError as error:
                if not error.pending or time.monotonic() >= deadline:
                    raise
                print(f"release evidence: waiting: {error}", file=sys.stderr, flush=True)
                time.sleep(60)
    except (EvidenceError, OSError, ValueError, subprocess.TimeoutExpired) as error:
        print(f"release evidence: {error}", file=sys.stderr)
        return 1
    line = (f"release evidence: {run.get('event')} run {run['id']} passed all {len(expected) - 1} release jobs on "
            f"{args.sha} ({run.get('html_url', '')})")
    print(line)
    summary = os.environ.get("GITHUB_STEP_SUMMARY")
    if summary:
        with open(summary, "a", encoding="utf-8") as out:
            out.write(f"Release gate: {run.get('event')} run [{run['id']}]({run.get('html_url', '')}) passed all "
                      f"{len(expected) - 1} release jobs on `{args.sha}`.\n")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
