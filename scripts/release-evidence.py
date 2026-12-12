#!/usr/bin/env python3
"""A tag publishes what a passed pull request run built and verified for its commit.

The public CI (.github/workflows/ci.yml) runs everything once, on the pull
request's own commit, which main is then fast-forwarded to: the public gate,
the scanners, the release gate (one job per group of the public release gate,
public_release_groups in scripts/quality-gate-checks.sh, the long ones in
shards) and the release build (the image, the binaries, their fresh security
replay and SBOMs, and a record of every digest). The race round and the
fuzzing, with the browser suite, run once a day on main
(.github/workflows/daily.yml). A tag builds and checks nothing again: this
script is what the release's evidence job runs (release.yml), and what a
person runs before tagging:

    release-evidence.py check --repository OWNER/REPO --sha SHA [--github-output FILE]

It reads, at that exact commit, the workflow's release matrix and the public
release gate's list of groups, and fails closed unless:

- every group of the public release gate has its jobs: each in the pull
  request's matrix or, for the DAILY groups, in daily.yml's (each sharded
  group every K/N of one N exactly once), never both;
- a completed run of the workflow on that commit, from a pull request of
  this repository (never a fork's) or a manual run, concluded success (every
  job of it), and its latest attempt of every expected job (each group or
  shard, the release gate's and the release build's aggregates) concluded
  success. A job that was skipped, cancelled, failed or is missing is not
  evidence.

    release-evidence.py daily --repository OWNER/REPO [--advisory]

reports whether the latest completed run of daily.yml on main passed (the
race round, the fuzzing and the browser suite); a run still going does not
count, and no run yet is said and accepted. Without --advisory a red run
exits 1. The tag runs it with --advisory: a red daily run is a warning in
the release's summary and the issue the daily run opened, not a refusal,
so the release stays one pull request run and one tag within 15 minutes
(AGENTS.md rule 17) and the failure is fixed by the next pull request.

A shard rerun alone (gh run rerun RUN --failed) is a new attempt of the same
run: the jobs of every attempt are read and each job's latest attempt
decides. With --github-output it appends `run-id=` (the run whose artifacts
the publish job downloads) to that file.

    release-evidence.py record --record build.json --sha SHA --version X.Y.Z [--github-output FILE]

checks the release build's record (the artifact release-build-record of that
run): the commit and the version it was built at, and the form of every
digest; it prints them and, with --github-output, appends them as outputs the
publish job checks every downloaded artifact against.

    release-evidence.py expected --repository OWNER/REPO --sha SHA

prints the job names the commit must report. The commands read the GitHub
API through the GitHub CLI (`gh api`); in Actions, GH_TOKEN with
`actions: read` and `contents: read` is enough. Standard library only.
"""
import argparse
import base64
import json
import os
from pathlib import Path
import re
import subprocess
import sys

WORKFLOW = ".github/workflows/ci.yml"
CHECKS = "scripts/quality-gate-checks.sh"
JOB = "release"
DAILY_WORKFLOW = ".github/workflows/daily.yml"
AGGREGATE = "Release gate (every group passed)"
BUILD = "Release build"
# The groups that run once a day on main (daily.yml), not on the pull request.
DAILY = ("go-race", "fuzz")
SHA = re.compile(r"[0-9a-f]{40}")
DIGEST = re.compile(r"[0-9a-f]{64}")
REPOSITORY = re.compile(r"[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+")
VERSION = re.compile(r"(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)(?:-rc\.[1-9][0-9]*)?")
# The events whose runs carry the release jobs and the release build: a pull
# request (the commit main is fast-forwarded to) and a manual run. A push to
# main only seeds caches.
EVENTS = ("pull_request", "workflow_dispatch")
GROUPS = re.compile(r'^public_release_groups="([a-z -]+)"$', re.M)
ENTRY = re.compile(r'^ +- \{group: ([a-z-]+), shard: "?([0-9/]*)"?, timeout: [0-9]+\}$', re.M)
DAILY_ENTRY = re.compile(r'^ +- \{group: ([a-z-]+), shard: "?([0-9/]*)"?\}$', re.M)


class EvidenceError(Exception):
    pass


def gate_groups(checks_text):
    """The groups of the public release gate, from the gate's own list."""
    found = GROUPS.search(checks_text)
    if not found or not found.group(1).split():
        raise EvidenceError(f"{CHECKS} names no public release groups")
    return found.group(1).split()


def release_matrix(workflow_text):
    """[(group, shard)] of the workflow's fixed release job."""
    block = workflow_text.split(f"\n  {JOB}:\n", 1)
    if len(block) != 2:
        raise EvidenceError(f"{WORKFLOW} has no {JOB} job")
    block = block[1].split("\n    steps:\n", 1)[0]
    return ENTRY.findall(block)


def daily_matrix(daily_text):
    """[(group, shard)] of daily.yml's job."""
    return DAILY_ENTRY.findall(daily_text or "")


def shard_problems(entries):
    listed = {}
    for group, shard in entries:
        listed.setdefault(group, []).append(shard)
    problems = []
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
    return listed, problems


def expected_jobs(workflow_text, checks_text, daily_text=None):
    """The job names a run of this workflow must report as passed, after
    proving the pull request's jobs and the daily run's cover every group and
    every shard once."""
    groups = gate_groups(checks_text)
    entries = release_matrix(workflow_text)
    problems = []
    if not entries:
        problems.append(f"the {JOB} job has no matrix")
    listed, shards = shard_problems(entries)
    daily, daily_shards = shard_problems(daily_matrix(daily_text))
    problems += shards + [f"daily: {p}" for p in daily_shards]
    for group in groups:
        if group not in listed and group not in DAILY:
            problems.append(f"group {group} has no job")
        if group in listed and group in DAILY:
            problems.append(f"group {group} runs on the pull request and daily")
    for group in sorted(set(listed) - set(groups)):
        problems.append(f"group {group} is not a group of the gate")
    for group in DAILY:
        if group not in groups:
            problems.append(f"daily group {group} is not a group of the gate")
        elif group not in daily:
            problems.append(f"daily group {group} has no job in {DAILY_WORKFLOW}")
    if problems:
        raise EvidenceError("the release jobs do not cover the gate: " + "; ".join(problems))
    names = [f"Release gate {group}" + (f" {shard}" if shard else "") for group, shard in entries]
    return sorted(names) + [AGGREGATE, BUILD]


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


def own_run(run, sha, repository):
    """A run of this repository's own code on sha: a manual run, or a pull
    request whose head is a branch of this repository (a fork's run built
    nothing a tag may publish)."""
    if run.get("head_sha") != sha or run.get("event") not in EVENTS:
        return False
    if run.get("event") == "pull_request":
        return (run.get("head_repository") or {}).get("full_name") == repository
    return True


def find_evidence(runs, jobs_of, sha, expected, repository):
    """(run, []) for the newest passed run on sha whose every expected job
    passed, else (None, reasons)."""
    reasons = []
    candidates = [r for r in runs if own_run(r, sha, repository)]
    if not candidates:
        return None, [f"no pull request or manual run of {WORKFLOW} on {sha}"]
    candidates.sort(key=lambda r: r.get("id") or 0, reverse=True)
    for run in candidates:
        label = f"run {run.get('id')}"
        if run.get("status") != "completed" or run.get("conclusion") != "success":
            state = run.get("conclusion") or run.get("status")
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
    expected = expected_jobs(read(repository, sha, WORKFLOW), read(repository, sha, CHECKS),
                             read(repository, sha, DAILY_WORKFLOW))
    runs = lines(f"repos/{repository}/actions/workflows/ci.yml/runs?head_sha={sha}&per_page=100",
                 ".workflow_runs[]")

    def jobs_of(run_id):
        return lines(f"repos/{repository}/actions/runs/{run_id}/jobs?filter=all&per_page=100", ".jobs[]")

    run, reasons = find_evidence(runs, jobs_of, sha, expected, repository)
    if run is None:
        raise EvidenceError(f"no run on {sha} passed every release job: " + " | ".join(reasons)
                            + "; rerun a failed job with gh run rerun <run> --failed, or start a manual run "
                            "(gh workflow run ci.yml --ref main) once main is at this commit, then tag")
    return run, expected


def daily_verdict(runs):
    """(ok, message) for the latest completed daily run on main."""
    done = [r for r in runs if r.get("status") == "completed" and r.get("head_branch") == "main"]
    if not done:
        return True, "no daily run on main has completed yet"
    latest = max(done, key=lambda r: (r.get("created_at") or "", r.get("id") or 0))
    label = f"daily run {latest.get('id')} on {str(latest.get('head_sha', ''))[:12]} ({latest.get('html_url', '')})"
    if latest.get("conclusion") != "success":
        return False, (f"{label} ended {latest.get('conclusion')}: the race round, the fuzzing or the browser suite "
                       "is red on main; its issue is fixed by the next pull request")
    return True, f"{label} passed"


def check_record(record, sha, version):
    """The release build's record, checked: {output name: value}."""
    problems = []
    if record.get("commit") != sha:
        problems.append(f"built from {record.get('commit')!r}, not {sha}")
    if record.get("version") != version:
        problems.append(f"built as version {record.get('version')!r}, not {version}")
    index = record.get("index_digest", "")
    if not (isinstance(index, str) and index.startswith("sha256:") and DIGEST.fullmatch(index[7:])):
        problems.append("no index digest")
    outputs = {"index-digest": index, "sums-sha256": record.get("sums_sha256"),
               "sbom-source-sha256": record.get("sbom_source_sha256")}
    for platform in ("linux/amd64", "linux/arm64"):
        arch = platform.split("/")[1]
        outputs[f"{arch}-sha256"] = (record.get("archive_sha256") or {}).get(platform)
        outputs[f"sbom-linux-{arch}-sha256"] = (record.get("sbom_sha256") or {}).get(platform)
    for name, value in outputs.items():
        if name != "index-digest" and not (isinstance(value, str) and DIGEST.fullmatch(value)):
            problems.append(f"no {name}")
    if problems:
        raise EvidenceError("the release build's record is not this release's: " + "; ".join(problems))
    return outputs


def append_outputs(path, outputs):
    if path:
        with open(path, "a", encoding="utf-8") as out:
            for name, value in outputs.items():
                out.write(f"{name}={value}\n")


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("command", choices=("check", "expected", "record", "daily"))
    parser.add_argument("--repository")
    parser.add_argument("--sha")
    parser.add_argument("--record", type=Path, help="the release build's record (record)")
    parser.add_argument("--version", help="the tag's version (record)")
    parser.add_argument("--github-output", help="append the outputs to this file")
    parser.add_argument("--advisory", action="store_true",
                        help="daily: report a red run as a warning and exit 0")
    args = parser.parse_args(argv)
    try:
        if args.command == "daily":
            if not args.repository or not REPOSITORY.fullmatch(args.repository):
                raise EvidenceError("daily needs --repository OWNER/REPO")
            try:
                runs = gh_lines(f"repos/{args.repository}/actions/workflows/daily.yml/runs?branch=main&per_page=20",
                                ".workflow_runs[]")
                ok, message = daily_verdict(runs)
            except (EvidenceError, OSError, ValueError, subprocess.TimeoutExpired) as error:
                if not args.advisory:
                    raise
                ok, message = False, f"the daily runs could not be read: {error}"
            if not ok and args.advisory:
                # The annotation goes to stderr: the tag's step sends stdout
                # to the release summary, where the runner reads no command.
                print(f"::warning::release evidence (advisory): {message}", file=sys.stderr)
                print(f"release evidence (advisory, not a refusal): {message}")
                return 0
            print(f"release evidence: {message}", file=sys.stdout if ok else sys.stderr)
            return 0 if ok else 1
        if not args.sha or not SHA.fullmatch(args.sha):
            raise EvidenceError(f"not a full commit SHA: {args.sha!r}")
        if args.command == "record":
            if not args.record or not args.version or not VERSION.fullmatch(args.version):
                raise EvidenceError("record needs --record and the tag's --version")
            record = json.loads(args.record.read_text(encoding="utf-8"))
            if not isinstance(record, dict):
                raise EvidenceError("the record is not a JSON object")
            outputs = check_record(record, args.sha, args.version)
            append_outputs(args.github_output, outputs)
            for name, value in outputs.items():
                print(f"{name}: {value}")
            return 0
        if not args.repository:
            raise EvidenceError(f"{args.command} needs --repository")
        if args.command == "expected":
            for name in expected_jobs(gh_file(args.repository, args.sha, WORKFLOW),
                                      gh_file(args.repository, args.sha, CHECKS),
                                      gh_file(args.repository, args.sha, DAILY_WORKFLOW)):
                print(name)
            return 0
        run, expected = evidence(args.repository, args.sha)
    except (EvidenceError, OSError, ValueError, subprocess.TimeoutExpired) as error:
        print(f"release evidence: {error}", file=sys.stderr)
        return 1
    append_outputs(args.github_output, {"run-id": run["id"]})
    line = (f"release evidence: {run.get('event')} run {run['id']} passed all {len(expected)} release jobs on "
            f"{args.sha} ({run.get('html_url', '')})")
    print(line)
    summary = os.environ.get("GITHUB_STEP_SUMMARY")
    if summary:
        with open(summary, "a", encoding="utf-8") as out:
            out.write(f"Release evidence: {run.get('event')} run [{run['id']}]({run.get('html_url', '')}) passed all "
                      f"{len(expected)} release jobs on `{args.sha}`; its artifacts are published.\n")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
