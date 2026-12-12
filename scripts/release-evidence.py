#!/usr/bin/env python3
"""Release qualification on the exact commit built by the repository's candidate PR.

    release-evidence.py check --repository OWNER/REPO --sha SHA [--github-output FILE]

A successful CI verdict, candidate marker and every matrix member must be
present in the same pull request run. An ordinary workflow dispatch can
exercise these jobs without producing evidence a tag may publish.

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


class EvidenceError(Exception):
    pass


CANDIDATE_STEP = "Confirm the full release candidate"
QUALIFICATION_JOBS = {
    "CI", BUILD, "Verified scanner tools", "Prepare Go race compilation", "What the change can affect", "Static checks", "Static go", "Static deprecated",
    "Unit scripts", "Unit contracts", "Unit web", "Dynamic scan floors", "Site build",
    "Secrets, commit and description rules, actionlint",
    "Personal data and other products' names (private lists)", "Semgrep", "Dependency review",
    "Release image (nothing pushed)", "Release binaries for six targets (nothing attached)",
    *(f"Release executables ({system})" for system in ("linux", "darwin", "windows")),
    *(f"Release scan and SBOM (linux/{arch})" for arch in ("amd64", "arm64")),
    *(f"Go tests {part}/3" for part in (1, 2, 3)),
    *(f"PostgreSQL tests {part}/3" for part in (1, 2, 3)),
    *(f"Security scan {part}/2" for part in (1, 2)),
    *(f"Guards {part}" for part in (1, 2)), *(f"Dynamic scan {part}" for part in (1, 2, 3)),
    "Race critical",
    *(f"Browser console {part}/3" for part in range(1, 4)),
    *(f"Browser site {part}/2" for part in range(1, 3)),
}


def passed(result):
    return result.get("status") == "completed" and result.get("conclusion") == "success"


def qualification_errors(jobs):
    latest = {}
    for job in sorted(jobs, key=lambda item: (int(item.get("run_attempt") or 1), int(item["id"]))):
        latest[job["name"]] = job
    missing = [name for name in sorted(QUALIFICATION_JOBS) if not passed(latest.get(name, {}))]
    if not any(step.get("name") == CANDIDATE_STEP and passed(step)
               for step in latest.get("CI", {}).get("steps", [])):
        missing.append(CANDIDATE_STEP)
    return missing


def find_evidence(runs, jobs_of, sha, repository):
    reasons = []
    candidates = (r for r in runs if r.get("head_sha") == sha and r.get("event") == "pull_request"
                  and (r.get("head_repository") or {}).get("full_name") == repository)
    for run in sorted(candidates, key=lambda r: r["id"], reverse=True):
        if not passed(run):
            reasons.append(f"run {run['id']} is {run.get('conclusion') or run.get('status')}")
            continue
        missing = qualification_errors(jobs_of(run["id"]))
        if not missing:
            return run
        reasons.append(f"run {run['id']} lacks: " + ", ".join(missing))
    raise EvidenceError(f"{sha} has no qualified candidate PR: " + (" | ".join(reasons) or "no matching run"))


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
        build = evidence(args.repository, args.sha)
    except (EvidenceError, OSError, ValueError, subprocess.TimeoutExpired) as error:
        print(f"release evidence: {error}", file=sys.stderr)
        return 1
    append_outputs(args.github_output, {"run-id": build["id"]})
    line = (f"release evidence for {args.sha}: every required job passed in candidate pull request run "
            f"{build['id']} ({build.get('html_url', '')})")
    print(line)
    summary = os.environ.get("GITHUB_STEP_SUMMARY")
    if summary:
        with open(summary, "a", encoding="utf-8") as out:
            out.write(line[0].upper() + line[1:] + ". The build run's artifacts are published.\n")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
