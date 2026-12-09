#!/usr/bin/env python3
"""The public CI, reproduced on this machine, job by job.

A failure the public CI finds costs a CI round; the same failure reproduced
here costs minutes and can be rerun alone. scripts/ci-local.sh runs the jobs
of the public workflow (.github/workflows/ci.yml) on a commit of this
repository in a clean Linux container, each on a fresh clone of that commit:
no console build, no git-ignored folder, no uncommitted change, Linux
instead of macOS. The jobs are the workflow's:

    static, unit, go-K,      scripts/quality-gate.sh public, one stage or
    postgres-K               shard each, as the workflow's stage matrix
                             names them (GATEWAY_GATE_STAGES and
                             GATEWAY_GATE_SHARD), one after another
    hygiene                  secret scan over the history, public tree rules,
                             tracked build output, actionlint

The workflow's two other jobs run elsewhere on this machine: the private
lists (personal data, other products' names) and Semgrep in the gate
(scripts/quality-gate.sh local, in the isolated runner).

A job that passes is recorded under the hash of the commit's tree (its Git
tree object), so a second run for the same tree runs nothing and a failed
run resumes at the job that failed.

    ci-local.sh [run] [--rev REV] [--clean] [--rerun] [--job NAME]... [--cpus N]
    ci-local.sh check [--rev REV]   exit 0 only when REV's tree passed every job
    ci-local.sh tree [--rev REV]    the tree hash of REV

The default run mirrors a pull request run of the workflow: dependency and
Go caches in Docker volumes, and gate sections that passed on identical
inputs reused (scripts/gate_records.py). --clean mirrors a push run, which
reads no cache and reuses nothing.

Every job runs in the isolated runner (scripts/sandbox.py): the main
checkout's launcher, an unprivileged read-only container with no Docker
socket, no network in the test phase and none of this machine's
credentials; the PostgreSQL jobs' services are started by the launcher on
the runner's own loopback. Nothing requires a pass before a push: the CI on
the pull request is the one full Linux run, and ci-local is the tool that
reproduces one of its failures here, job by job.
"""
import argparse
import datetime
import fcntl
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile
import time

ROOT = Path(__file__).resolve().parent.parent
CONTEXT = ROOT / "scripts/ci-local"
WORKFLOW = ROOT / ".github/workflows/ci.yml"
MATRIX_JOB = re.compile(r"^ +- \{job: ([a-z0-9-]+), stage: ", re.M)


def workflow_jobs(text):
    """{job: timeout in minutes} of the workflow, in the order a failure is
    cheapest to find: the hygiene job, then the stage matrix's jobs in its
    order (static, unit, the Go shards, the PostgreSQL shards). job.sh reads
    each job's stage and shard from the same matrix."""
    def minutes(block):
        return int(re.search(r"\n    timeout-minutes: (\d+)\n", block).group(1))
    hygiene = text.split("\n  hygiene:\n", 1)[1]
    stages = text.split("\n  stages:\n", 1)[1].split("\n  gate:\n", 1)[0]
    jobs = {"hygiene": minutes(hygiene)}
    for job in MATRIX_JOB.findall(stages):
        jobs[job] = minutes(stages)
    return jobs


# The workflow's jobs with each job's timeout in minutes (ci.yml's
# timeout-minutes), in the order they run.
JOBS = workflow_jobs(WORKFLOW.read_text(encoding="utf-8"))
ORDER = tuple(JOBS)
RECORDS_ENV = "CI_LOCAL_RECORDS"


class CILocalError(Exception):
    pass


def git(*args, cwd=ROOT):
    result = subprocess.run(["git", *args], cwd=cwd, capture_output=True, text=True)
    if result.returncode:
        raise CILocalError(f"git {' '.join(args)} failed: {result.stderr.strip()[-300:]}")
    return result.stdout.strip()


def records_dir():
    configured = os.environ.get(RECORDS_ENV, "").strip()
    if configured:
        return Path(configured)
    common = Path(git("rev-parse", "--path-format=absolute", "--git-common-dir"))
    return common / "m7gtw-gate-records" / "ci-local"


def public_tree(rev="HEAD", root=ROOT):
    """(commit, tree hash) of a commit: the tree is what the public CI
    checks out, so its hash names the content a pass covers."""
    try:
        return git("rev-parse", f"{rev}^{{commit}}", cwd=root), git("rev-parse", f"{rev}^{{tree}}", cwd=root)
    except CILocalError:
        raise CILocalError(f"cannot read {rev}: not a commit of {root}") from None


def clone_tree(rev, out, root=ROOT):
    """A fresh clone of the commit at out, its history included (the
    hygiene job's secret scan reads it, as the workflow's checkout with
    fetch-depth 0 does), its objects borrowed from this repository rather
    than copied. Returns (commit, tree)."""
    commit, tree = public_tree(rev, root)
    common = git("rev-parse", "--path-format=absolute", "--git-common-dir", cwd=root)
    git("clone", "--quiet", "--shared", "--no-checkout", common, str(out), cwd=root)
    git("-c", "advice.detachedHead=false", "checkout", "--quiet", "--detach", commit, cwd=out)
    return commit, tree


def load_record(tree, directory=None):
    path = (directory or records_dir()) / f"{tree}.json"
    try:
        record = json.loads(path.read_text(encoding="utf-8"))
    except (OSError, ValueError):
        return {"tree": tree, "jobs": {}}
    if record.get("tree") != tree or not isinstance(record.get("jobs"), dict):
        return {"tree": tree, "jobs": {}}
    return record


def save_record(record, directory=None):
    directory = directory or records_dir()
    directory.mkdir(parents=True, exist_ok=True)
    path = directory / f"{record['tree']}.json"
    scratch = path.with_suffix(".json.tmp")
    scratch.write_text(json.dumps(record, indent=1, sort_keys=True) + "\n", encoding="utf-8")
    os.replace(scratch, path)
    return path


# The one reader of the recorded main checkout (scripts/sandbox.py
# HARNESS_READER, the same text; scripts/test_sandbox.py compares them).
HARNESS_READER = """import os, stat, sys
p = os.path.join(os.environ.get("HOME", "/nonexistent"), ".config/m7gtw-sandbox/harness")
try:
    s = os.lstat(p)
    if not stat.S_ISREG(s.st_mode) or s.st_size > 65536:
        sys.exit(1)
    with open(p, encoding="utf-8", errors="replace") as f:
        t = f.read(65536)
except OSError:
    sys.exit(1)
r = [x.strip() for x in t.splitlines() if x.strip() and not x.strip().startswith("#")]
if not r or not all(x.startswith("/") for x in r):
    sys.exit(1)
print("\\n".join(r))"""


def harness_root():
    """The checkout whose launcher and runner scripts run the jobs: the main
    checkout recorded once outside every repository
    (~/.config/m7gtw-sandbox/harness; scripts/sandbox.py record-main), read
    by HARNESS_READER without running this tree's scripts/sandbox.py;
    another harness the file lists when M7GTW_SANDBOX_HARNESS names it (the
    launcher refuses any other)."""
    done = subprocess.run([sys.executable, "-I", "-S", "-c", HARNESS_READER], capture_output=True, text=True)
    roots = [Path(line).resolve() for line in done.stdout.splitlines()] if done.returncode == 0 else []
    if not roots:
        sys.exit("ci_local.py: no main checkout recorded in ~/.config/m7gtw-sandbox/harness; record it once from "
                 "the main checkout (python3 scripts/sandbox.py record-main)")
    given = os.environ.get("M7GTW_SANDBOX_HARNESS", "").strip()
    if given and Path(given).resolve() in roots:
        return Path(given).resolve()
    return roots[0]


def harness():
    """What the jobs ran in and how: the runner's definition, its scripts and
    the launcher. A pass made under another image or other steps is not a
    pass of this reproduction."""
    root = harness_root()
    digest = hashlib.sha256()
    for path in sorted((root / "scripts/ci-local").iterdir()):
        if path.is_file() and path.suffix != ".pyc":
            digest.update(path.name.encode() + b"\0" + path.read_bytes())
    digest.update((root / "scripts/sandbox.py").read_bytes())
    return digest.hexdigest()[:16]


def job_passed(record, job):
    done = record["jobs"].get(job, {})
    return done.get("result") == "passed" and done.get("harness") == harness()


def passed(record, jobs=ORDER):
    """Every job of the workflow passed for this record's tree, in the
    container and with the steps as they are now."""
    return all(job_passed(record, job) for job in jobs)


def now():
    return datetime.datetime.now().astimezone().isoformat(timespec="seconds")


def check(rev="HEAD", directory=None):
    """(ok, message): whether rev's tree has a pass record."""
    commit, tree = public_tree(rev)
    record = load_record(tree, directory)
    if passed(record):
        when = max(record["jobs"][job]["time"] for job in ORDER)
        return True, (f"ci-local: tree {tree[:12]} of {commit[:12]} passed the clean-Linux run "
                      f"(last job at {when})")
    missing = [job for job in ORDER if not job_passed(record, job)]
    return False, (f"ci-local: no clean-Linux pass for the tree {tree[:12]} of {commit[:12]} "
                   f"(missing: {', '.join(missing)}). Run: scripts/ci-local.sh --rev {commit[:12]}")


class Sandbox:
    """Runs one job through the launcher (scripts/sandbox.py job); tests
    replace it."""

    def __init__(self, root=None):
        self.root = root

    def run_job(self, job, source, clean, cpus, log):
        root = self.root or harness_root()
        matrix = re.search(rf"^ +- \{{job: {re.escape(job)}, stage: ([a-z-]+), shard: \"?([0-9/]*)\"?,", WORKFLOW.read_text(encoding="utf-8"), re.M)
        entry = {"stage": matrix.group(1), "shard": matrix.group(2)} if matrix else {"stage": job}
        command = [sys.executable, "-I", "-S", str(root / "scripts/sandbox.py"), "job", "--tree", str(ROOT), "--source", str(source),
                   "--job", job, "--entry", json.dumps(entry), "--timeout", str(JOBS[job] * 60)]
        if clean:
            command.append("--clean")
        if cpus:
            command += ["--cpus", str(cpus)]
        env = dict(os.environ, M7GTW_SANDBOX_REEXEC="1")
        with open(log, "wb") as sink:
            process = subprocess.Popen(command, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, env=env)
            try:
                for line in process.stdout:
                    sink.write(line)
                    sys.stdout.buffer.write(line)
                    sys.stdout.buffer.flush()
                status = process.wait()
            except KeyboardInterrupt:
                process.terminate()
                process.wait()
                raise
        if status == 124:
            print(f"ci-local: job {job} passed its {JOBS[job]}-minute limit (the workflow's timeout-minutes)", file=sys.stderr)
        return status


def run(rev="HEAD", jobs=None, clean=False, rerun=False, cpus=None, docker=None, clone=clone_tree, directory=None):
    docker = docker or Sandbox()
    directory = directory or records_dir()
    jobs = [job for job in ORDER if not jobs or job in jobs]
    tmp = Path(tempfile.mkdtemp(prefix="m7gtw-ci-local-"))
    locks = []
    try:
        source = tmp / "clone"
        commit, tree = clone(rev, source)
        record = load_record(tree, directory)
        print(f"ci-local: tree {tree[:12]} of {commit[:12]}; jobs: {' '.join(jobs)}"
              f"{' (clean: no cache, nothing reused)' if clean else ''}")
        todo = []
        for job in jobs:
            done = record["jobs"].get(job, {})
            # A clean run asks for a pass that read no cache.
            if job_passed(record, job) and not rerun and (not clean or done.get("mode") == "clean"):
                print(f"ci-local: {job} reused: passed for this tree at {done['time']} ({done['mode']}, {done['seconds']} s)")
            else:
                todo.append(job)
        if not todo:
            print(f"ci-local: nothing to run; tree {tree[:12]} {'has its pass record' if passed(record) else 'has these jobs passed'}")
            return 0
        (directory / "logs").mkdir(parents=True, exist_ok=True)
        if not clean:
            # Two cached runs share the cache volumes: one at a time (the
            # launcher holds its own lock too).
            lock = open(directory / "run.lock", "w")
            try:
                fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
            except OSError:
                lock.close()
                raise CILocalError("another ci-local run is using the cache volumes; wait for it, or run this one with --clean") from None
            locks.append(lock)
        for job in todo:
            log = directory / "logs" / f"{tree[:12]}-{job}.log"
            started = time.monotonic()
            status = docker.run_job(job, source, clean, cpus, log)
            seconds = int(time.monotonic() - started)
            record["commit"] = commit
            record["jobs"][job] = {"result": "passed" if status == 0 else "failed", "status": status,
                                   "mode": "clean" if clean else "cached", "seconds": seconds, "time": now(),
                                   "runner": "isolated", "harness": harness(), "log": str(log)}
            save_record(record, directory)
            if status:
                print(f"ci-local: FAILED in job {job} after {seconds} s (exit {status}); log {log}\n"
                      f"ci-local: fix it and run again: the jobs that passed for the same tree are not repeated",
                      file=sys.stderr)
                return 1
            print(f"ci-local: job {job} passed in {seconds} s")
        if passed(record):
            print(f"ci-local: PASSED. Tree {tree[:12]} of {commit[:12]} has its clean-Linux pass record "
                  f"({directory / (tree + '.json')})")
        return 0
    finally:
        for lock in locks:
            lock.close()
        shutil.rmtree(tmp, ignore_errors=True)


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter,
                                     allow_abbrev=False)
    parser.add_argument("command", nargs="?", default="run", choices=("run", "check", "tree"))
    parser.add_argument("--rev", default="HEAD", help="the commit to run (default HEAD; never the working tree)")
    parser.add_argument("--clean", action="store_true", help="like a push run: no cache volume, no reused gate section")
    parser.add_argument("--rerun", action="store_true", help="run the jobs again even with a pass for this tree")
    parser.add_argument("--job", action="append", choices=ORDER, help="only this job (repeatable)")
    parser.add_argument("--cpus", help="limit the container's CPUs (docker run --cpus)")
    args = parser.parse_args(argv)
    # The run's own lines and the container's share one stream, in order.
    sys.stdout.reconfigure(line_buffering=True)
    try:
        if args.command == "tree":
            print(public_tree(args.rev)[1])
            return 0
        if args.command == "check":
            ok, message = check(args.rev)
            print(message, file=sys.stdout if ok else sys.stderr)
            return 0 if ok else 1
        return run(args.rev, args.job, args.clean, args.rerun, args.cpus)
    except CILocalError as error:
        print(f"ci-local: {error}", file=sys.stderr)
        return 2
    except KeyboardInterrupt:
        print("ci-local: interrupted", file=sys.stderr)
        return 130


if __name__ == "__main__":
    sys.exit(main())
