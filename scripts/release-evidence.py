#!/usr/bin/env python3
"""A tag publishes what the pull request built, from a commit whose full run passed.

The workflow .github/workflows/ci.yml runs twice on a commit that reaches
main (docs/ci.md): on its pull request, where the jobs the change can affect
run and the release build makes the image, the executables, their scans and
SBOMs and a record of every digest; and on the push to main, where every job
runs whatever changed. A tag builds and checks nothing again: this script is
what the release's evidence job runs (release.yml), and what a person runs
before tagging:

    release-evidence.py check --repository OWNER/REPO --sha SHA [--github-output FILE]

It fails closed unless both hold for that exact commit:

- the build: a completed, successful run from a pull request of this
  repository (never a fork's) or a manual run, whose job "Release build"
  passed (skipped is not passed);
- the full suite: a completed, successful run from the push to main or to a
  release line (release/X.Y), or a manual run, which run every job.

A run's conclusion is success only when its job "CI" passed, which needs
every other job. It never waits: a run still going refuses the tag at once.
A job rerun alone (gh run rerun RUN --failed) is a new attempt of the same
run, and the run's conclusion follows it. With --github-output it appends
`run-id=` (the run whose artifacts the publish job downloads) to that file.

    release-evidence.py record --record build.json --sha SHA --version X.Y.Z [--github-output FILE]

checks the release build's record (the artifact release-build-record of that
run): the commit and the version it was built at, and the form of every
digest; it prints them and, with --github-output, appends them as outputs the
publish job checks every downloaded artifact against.

The commands read the GitHub API through the GitHub CLI (`gh api`); in
Actions, GH_TOKEN with `actions: read` is enough. Standard library only.
"""
import argparse
import json
import os
from pathlib import Path
import re
import subprocess
import sys

BUILD = "Release build"
SHA = re.compile(r"[0-9a-f]{40}")
DIGEST = re.compile(r"[0-9a-f]{64}")
REPOSITORY = re.compile(r"[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+")
VERSION = re.compile(r"(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)(?:-rc\.[1-9][0-9]*)?")
LINE = re.compile(r"main|release/(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)")


class EvidenceError(Exception):
    pass


def builds(run, repository):
    """A run that may hold the release build: a manual run, or a pull request
    whose head is a branch of this repository."""
    if run.get("event") == "pull_request":
        return (run.get("head_repository") or {}).get("full_name") == repository
    return run.get("event") == "workflow_dispatch"


def runs_everything(run):
    """A run of every job: the push to main or a release line, or a manual run."""
    if run.get("event") == "push":
        return bool(LINE.fullmatch(str(run.get("head_branch") or "")))
    return run.get("event") == "workflow_dispatch"


def passed(run):
    return run.get("status") == "completed" and run.get("conclusion") == "success"


def state(run):
    return f"run {run.get('id')} ({run.get('event')}): {run.get('conclusion') or run.get('status')}"


def built(jobs):
    """Whether the run's latest attempt of the job "Release build" passed."""
    attempts = [j for j in jobs if j.get("name") == BUILD]
    if not attempts:
        return False
    latest = max(attempts, key=lambda j: (j.get("run_attempt") or 0, j.get("id") or 0))
    return latest.get("status") == "completed" and latest.get("conclusion") == "success"


def find_evidence(runs, jobs_of, sha, repository):
    """(build run, full run), newest first, or EvidenceError naming what is
    missing and what to do."""
    runs = sorted((r for r in runs if r.get("head_sha") == sha), key=lambda r: r.get("id") or 0, reverse=True)
    problems = []
    candidates = [r for r in runs if builds(r, repository)]
    build = next((r for r in candidates if passed(r) and built(jobs_of(r["id"]))), None)
    if build is None:
        seen = "; ".join(state(r) for r in candidates) or "none"
        problems.append(f"no passed run built this commit (pull request or manual runs: {seen}): the release build "
                        "runs on a pull request that changes what is built, as the one that declares the version "
                        "does, or on a manual run (gh workflow run ci.yml --ref main)")
    candidates = [r for r in runs if runs_everything(r)]
    full = next((r for r in candidates if passed(r)), None)
    if full is None:
        seen = "; ".join(state(r) for r in candidates) or "none"
        problems.append(f"no passed run of every job on this commit (pushes to main or manual runs: {seen}): wait "
                        "for the run of main to end, rerun its failed jobs (gh run rerun RUN --failed), or fix "
                        "the failure in a pull request and release that commit")
    if problems:
        raise EvidenceError(f"{sha} cannot be released: " + " | ".join(problems))
    return build, full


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


def evidence(repository, sha, lines=gh_lines):
    if not REPOSITORY.fullmatch(repository):
        raise EvidenceError(f"not a repository: {repository!r}")
    runs = lines(f"repos/{repository}/actions/workflows/ci.yml/runs?head_sha={sha}&per_page=100", ".workflow_runs[]")

    def jobs_of(run_id):
        return lines(f"repos/{repository}/actions/runs/{run_id}/jobs?filter=all&per_page=100", ".jobs[]")

    return find_evidence(runs, jobs_of, sha, repository)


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
    parser.add_argument("command", choices=("check", "record"))
    parser.add_argument("--repository")
    parser.add_argument("--sha")
    parser.add_argument("--record", type=Path, help="the release build's record (record)")
    parser.add_argument("--version", help="the tag's version (record)")
    parser.add_argument("--github-output", help="append the outputs to this file")
    args = parser.parse_args(argv)
    try:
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
            raise EvidenceError("check needs --repository")
        build, full = evidence(args.repository, args.sha)
    except (EvidenceError, OSError, ValueError, subprocess.TimeoutExpired) as error:
        print(f"release evidence: {error}", file=sys.stderr)
        return 1
    append_outputs(args.github_output, {"run-id": build["id"]})
    line = (f"release evidence for {args.sha}: built by {build.get('event')} run {build['id']} "
            f"({build.get('html_url', '')}); every job passed in {full.get('event')} run {full['id']} "
            f"({full.get('html_url', '')})")
    print(line)
    summary = os.environ.get("GITHUB_STEP_SUMMARY")
    if summary:
        with open(summary, "a", encoding="utf-8") as out:
            out.write(line[0].upper() + line[1:] + ". The build run's artifacts are published.\n")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
