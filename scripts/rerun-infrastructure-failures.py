#!/usr/bin/env python3
"""Rerun a failed run whose failure is not about its commit, a bounded
number of times, and open an issue when that does not clear it.

A transparency log answering 5xx, a registry timing out or a runner lost
mid-job fails a run that the same commit passes minutes later. Waiting for a
person to notice and press rerun is the slow step, so a scheduled workflow
(.github/workflows/rerun-infrastructure-failures.yml) runs this every
fifteen minutes. One pass:

  1. reads the runs that failed in the last 24 hours, the newest of each
     workflow, branch and event only (a run a newer one replaced is left;
     a run created before the window is never read, so an old failure
     never comes back);
  2. reads each failed job's log, the lines before its last error line,
     for a known infrastructure cause (CAUSES below), and its annotations
     for a lost runner, which leaves no log;
  3. reruns the failed jobs of a run only when every failed job shows one,
     or failed only because a job it needs did (the workflow's own `needs`,
     read at the run's commit): a job that failed for any other reason,
     was cancelled or passed its time limit is about the commit, and
     nothing of that run is rerun;
  4. stops at ATTEMPTS attempts of a run in all, and then opens one issue
     naming the run, the jobs and the causes (a second pass finds the
     issue and writes nothing).

It stays small on purpose: one rerun per pass, and none while two other
runs are queued or running, so it never competes for the account's twenty
concurrent jobs with a pull request. A rerun is one more attempt of a flow
that already fits its fifteen minutes.

It never reruns the release workflow (NEVER_RERUN): its publish job waits in
a protected environment, and when and whether a release is tried again is
the maintainer's call. A failed run of it with an infrastructure cause gets
one issue instead, opened once and commented on when a later attempt fails
the same way, naming the tag, the run, the failed jobs, the causes and the
command to rerun it by hand once the service is back; the maintainer then
approves once. An attempt written in an issue, open or closed, is never
written again: closing the issue is the maintainer's answer. A run of a tag
older than the newest published release is superseded and gets no issue.
It never approves a deployment and holds no call that could.
It never reruns its own workflow.

Usage: rerun-infrastructure-failures.py --repository OWNER/NAME [--dry-run]
The GitHub CLI reads its token from GH_TOKEN. Standard library only.
"""
import argparse
import datetime
import importlib.util
import json
from pathlib import Path
import re
import subprocess
import sys

OWN_WORKFLOW = ".github/workflows/rerun-infrastructure-failures.yml"
WINDOW_HOURS = 24
ATTEMPTS = 3          # a run's attempts in all: the first and two reruns
BUSY_RUNS = 2         # other runs queued or running at which a pass reruns nothing
CONTEXT_LINES = 40    # log lines read before the last error line
PAGES = 5             # pages of 100 runs read for the window
LOG_BYTES = 2_000_000
ISSUE_TITLE = "Reruns did not clear an infrastructure failure: {workflow} run {run}"
# The workflows no job of which is ever rerun from here.
NEVER_RERUN = (".github/workflows/release.yml",)
BY_HAND_TITLE = "The release of {tag} failed on infrastructure: rerun it by hand"
# Every issue this workflow wrote, open or closed.
ISSUES = "issues?state=all&per_page=100&creator=github-actions%5Bbot%5D"

HOSTS = (r"(?:ghcr\.io|docker\.io|registry-1\.docker\.io|auth\.docker\.io|mirror\.gcr\.io|gcr\.io|quay\.io"
         r"|registry\.npmjs\.org|proxy\.golang\.org|sum\.golang\.org|pypi\.org|files\.pythonhosted\.org"
         r"|api\.github\.com|codeload\.github\.com|objects\.githubusercontent\.com|pkg-containers\.githubusercontent\.com)")
# A status counts with its reason phrase or the word status, never as a
# bare number, and a refused connection never: a service of the change's own
# that did not answer is about the commit.
STATUS = (r"(?:\b(?:429|50[0234]) (?:Too Many Requests|Internal Server Error|Bad Gateway|Service Unavailable|Gateway Time-?out)"
          r"|status(?: code)?[: ]+(?:429|50[0234])\b)")
NETWORK = (r"(?:i/o timeout|TLS handshake timeout|context deadline exceeded|connection reset by peer"
           r"|unexpected EOF|ETIMEDOUT|ECONNRESET|EAI_AGAIN|socket hang up|temporary failure in name resolution"
           r"|too many requests|service unavailable|bad gateway|gateway timeout|" + STATUS + ")")
# The host as the address of a request, not as part of an image's name.
REQUEST = r"(?:https?://|lookup |dial tcp[^\n]{0,40})" + HOSTS
SIGSTORE = r"(?:rekor|tlog|transparency log|fulcio|sigstore|tuf-repo-cdn)"
OUTAGE = (r"(?:\[5\d\d\]|BadGateway|ServiceUnavailable|GatewayTimeout|InternalServerError|unavailable|bad gateway"
          r"|gateway timeout|timeout|timed out|deadline exceeded|connection reset|unexpected EOF|" + STATUS + ")")
# name: what the log or an annotation shows. Each is a failure of a service
# or a machine the commit does not control.
CAUSES = {
    "transparency log unavailable": re.compile(SIGSTORE + r"[^\n]{0,200}" + OUTAGE + "|" + OUTAGE + r"[^\n]{0,200}" + SIGSTORE, re.I),
    "registry or download timeout": re.compile(
        REQUEST + r"[^\n]{0,300}" + NETWORK + r"|toomanyrequests|pull rate limit", re.I),
    "runner lost": re.compile(
        r"runner has received a shutdown signal|lost communication with the server"
        r"|runner[^\n]{0,80}(?:stopped responding|was lost|is offline)", re.I),
    "action download failed": re.compile(r"Failed to download action", re.I),
}
ERROR_LINE = re.compile(r"##\[error\]")


DEPENDS = "a job it needs failed"


class Failed(Exception):
    pass


def version(tag):
    """A release tag as something to order: v1.2.3 after every v1.2.3-rc.N.
    None for a name that is not a release tag."""
    match = re.fullmatch(r"v(\d+)\.(\d+)\.(\d+)(?:-rc\.(\d+))?", tag or "")
    if not match:
        return None
    major, minor, patch, candidate = match.groups()
    return (int(major), int(minor), int(patch), float("inf") if candidate is None else int(candidate))


def workflow_reader():
    """scripts/check-main-only-jobs.py, beside this file: its reader of a
    workflow's jobs, without a YAML library."""
    spec = importlib.util.spec_from_file_location("check_main_only_jobs",
                                                  Path(__file__).resolve().parent / "check-main-only-jobs.py")
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def needs_by_name(text):
    """[(pattern of the names a job reports under, patterns of the jobs it
    needs)] for a workflow's text; empty when it cannot be read."""
    reader = workflow_reader()
    try:
        blocks = reader.jobs(text)
    except reader.Unreadable:
        return []

    def reported(job):
        # A matrix job reports as its name with each expression filled in, or
        # as its id followed by the matrix values.
        name = reader.scalar(blocks[job], 4, "name") or job
        return "".join(".*" if part.startswith("${{") else re.escape(part)
                       for part in re.split(r"(\$\{\{.*?\}\})", name)) + r"(?: \(.*\))?"

    found = []
    for job, block in blocks.items():
        needed = reader.items(block, 4, "needs") or [name for name in [reader.scalar(block, 4, "needs")] if name]
        found.append((re.compile(reported(job)), [re.compile(reported(name)) for name in needed if name in blocks]))
    return found


def gh_api(*args):
    """`gh api ARGS`: the body as text. A failure is an error, never empty."""
    done = subprocess.run(["gh", "api", *args], capture_output=True, text=True, errors="replace", timeout=120)
    if done.returncode:
        raise Failed(f"gh api {args[0] if args else ''} failed: {done.stderr.strip()[-300:]}")
    return done.stdout


def error_context(log):
    """The lines before the log's last error line, and that line: what a
    cause is looked for in. An earlier error belongs to a step that was
    allowed to fail or was retried; the last one failed the job."""
    lines = log[-LOG_BYTES:].splitlines()
    last = max((number for number, line in enumerate(lines) if ERROR_LINE.search(line)), default=None)
    if last is None:
        return ""
    return "\n".join(lines[max(0, last - CONTEXT_LINES):last + 1])


def cause(text):
    """The first infrastructure cause the text shows, or None."""
    for name, pattern in CAUSES.items():
        if pattern.search(text):
            return name
    return None


class Pass:
    def __init__(self, repository, api=gh_api, now=None, dry_run=False, out=print):
        self.repository, self.api, self.dry_run, self.out = repository, api, dry_run, out
        self.now = now or datetime.datetime.now(datetime.timezone.utc)

    def get(self, path):
        try:
            return json.loads(self.api(f"repos/{self.repository}/{path}"))
        except ValueError:
            raise Failed(f"{path} gave no JSON") from None

    def candidates(self):
        """The failed runs worth reading: the newest of each workflow, branch
        and event, completed in the window, never this workflow's own."""
        # The window is asked of the API and held here too: what the API
        # returns is never the only bound.
        since = (self.now - datetime.timedelta(hours=WINDOW_HOURS)).strftime("%Y-%m-%dT%H:%M:%SZ")
        runs = []
        for page in range(1, PAGES + 1):
            found = self.get(f"actions/runs?created=%3E{since}&per_page=100&page={page}")["workflow_runs"]
            runs += found
            if len(found) < 100:
                break
        newest, found = set(), []
        for run in sorted(runs, key=lambda run: run["created_at"], reverse=True):
            if run["created_at"] <= since:
                continue
            key = (run["path"], run["head_branch"], run["event"])
            if key in newest:
                continue
            newest.add(key)
            if run["status"] == "completed" and run["conclusion"] == "failure" and run["path"] != OWN_WORKFLOW:
                found.append(run)
        return found

    def busy(self):
        """Runs queued or running, this pass's own aside."""
        count = 0
        for status in ("queued", "in_progress"):
            count += sum(1 for run in self.get(f"actions/runs?status={status}&per_page=100")["workflow_runs"]
                         if run["path"] != OWN_WORKFLOW)
        return count

    def failed_jobs(self, run):
        """The jobs of the run's latest attempt that did not pass: failed,
        cancelled or over their time limit."""
        jobs = self.get(f"actions/runs/{run['id']}/jobs?filter=latest&per_page=100")["jobs"]
        return [job for job in jobs if job["conclusion"] in ("failure", "cancelled", "timed_out")]

    def job_cause(self, job):
        """The job's infrastructure cause, or None. Only a failed job has
        one: a cancelled job or one over its time limit is not an outage. A
        lost runner leaves no log, so it is read from the annotations, and
        nothing else is (they hold every step's error, a tolerated step's
        too); the other causes from the log before its last error."""
        if job["conclusion"] != "failure":
            return None
        notes = self.get(f"check-runs/{job['id']}/annotations?per_page=100")
        if CAUSES["runner lost"].search("\n".join(str(note.get("message", "")) for note in notes)):
            return "runner lost"
        try:
            log = self.log(job)
        except Failed:
            return None  # no log to read: not known to be infrastructure
        return cause(error_context(log))

    def log(self, job):
        """The job's log. A log holds terminal colour sequences, which a
        current GitHub CLI prints only when told to; an older one does not
        know the flag and prints them anyway."""
        path = f"repos/{self.repository}/actions/jobs/{job['id']}/logs"
        try:
            return self.api(path, "--allow-escape-sequences")
        except Failed as error:
            if "unknown flag" not in str(error):
                raise
        return self.api(path)

    def needs(self, run):
        try:
            text = self.api(f"repos/{self.repository}/contents/{run['path']}?ref={run['head_sha']}",
                            "-H", "Accept: application/vnd.github.raw")
        except Failed:
            return []
        return needs_by_name(text)

    def verdict(self, run):
        """({job name: cause}, [jobs with no infrastructure cause]). A job
        with no cause of its own that needs a job with one (directly or
        through another such job) takes DEPENDS as its cause."""
        causes, other = {}, []
        for job in self.failed_jobs(run):
            found = self.job_cause(job)
            if found:
                causes[job["name"]] = found
            else:
                other.append(job["name"])
        needs = self.needs(run) if causes and other else []
        moved = True
        while moved:
            moved = False
            for name in list(other):
                needed = [pattern for reports, patterns in needs if reports.fullmatch(name) for pattern in patterns]
                if any(pattern.fullmatch(failed) for pattern in needed for failed in causes):
                    causes[name] = DEPENDS
                    other.remove(name)
                    moved = True
        return causes, other

    def give_up(self, run, causes):
        title = ISSUE_TITLE.format(workflow=run["name"], run=run["id"])
        if any(issue["title"] == title for issue in self.get(ISSUES)):
            self.out(f"run {run['id']}: gave up earlier; its issue exists")
            return "reported"
        body = (f"[{run['name']} run {run['id']}]({run['html_url']}) on `{run['head_sha'][:12]}` failed {run['run_attempt']} "
                "times with a failure that is not about the commit, and is not rerun again:\n\n"
                + "".join(f"- `{name}`: {found}\n" for name, found in sorted(causes.items()))
                + "\nCheck the service's status, then rerun the failed jobs by hand: "
                f"`gh run rerun {run['id']} --repo {self.repository} --failed`. A job in a protected environment waits "
                "for its approval again.\n")
        if not self.dry_run:
            self.api(f"repos/{self.repository}/issues", "-X", "POST", "-f", f"title={title}", "-f", f"body={body}")
        self.out(f"run {run['id']}: gave up after {run['run_attempt']} attempts; issue opened: {title}")
        return "gave-up"

    def superseded(self, run):
        """The newest published release when the run's tag is older than it,
        else None. A draft or a candidate is not published; a name that is
        not a release tag is never older."""
        tag = version(run["head_branch"])
        published = [release["tag_name"] for release in self.get("releases?per_page=100")
                     if not release.get("draft") and not release.get("prerelease") and version(release["tag_name"])]
        newest = max(published, key=version, default=None)
        return newest if tag and newest and tag < version(newest) else None

    def by_hand(self, run, causes):
        """A run that is never rerun from here: one issue per tag says what
        failed and how to rerun it. An attempt already written in an issue of
        that tag, open or closed, is never written again; a new attempt goes
        to the open issue, or opens one."""
        title = BY_HAND_TITLE.format(tag=run["head_branch"])
        attempt = f"run {run['id']}, attempt {run['run_attempt']}"
        text = (f"[{run['name']}]({run['html_url']}) of `{run['head_branch']}` ({attempt}, commit `{run['head_sha'][:12]}`) "
                "failed with a cause that is not about the commit:\n\n"
                + "".join(f"- `{name}`: {found}\n" for name, found in sorted(causes.items()))
                + "\nThis workflow is never rerun automatically. Once the service is back, rerun the failed jobs: "
                f"`gh run rerun {run['id']} --repo {self.repository} --failed`, then approve the publish job once "
                "(Actions, the run, Review deployments).\n")
        issues = [issue for issue in self.get(ISSUES) if issue["title"] == title]
        for issue in issues:
            written = [issue.get("body") or ""] + [comment.get("body") or "" for comment in
                                                   self.get(f"issues/{issue['number']}/comments?per_page=100")]
            if any(attempt in body for body in written):
                self.out(f"run {run['id']} ({run['name']}): never rerun from here; issue #{issue['number']} already names "
                         "this attempt")
                return "reported"
        found = next((issue for issue in issues if issue["state"] == "open"), None)
        if found is None:
            if not self.dry_run:
                self.api(f"repos/{self.repository}/issues", "-X", "POST", "-f", f"title={title}", "-f", f"body={text}")
            self.out(f"run {run['id']} ({run['name']}): never rerun from here; issue opened: {title}")
            return "by-hand"
        if not self.dry_run:
            self.api(f"repos/{self.repository}/issues/{found['number']}/comments", "-X", "POST", "-f", f"body={text}")
        self.out(f"run {run['id']} ({run['name']}): never rerun from here; issue #{found['number']} updated with {attempt}")
        return "by-hand"

    def run(self):
        """One pass; returns what it did with each run it read."""
        done, reran = {}, False
        for run in self.candidates():
            newer = self.superseded(run) if run["path"] in NEVER_RERUN else None
            if newer:
                self.out(f"run {run['id']} ({run['name']}): left alone; {run['head_branch']} is older than the newest "
                         f"published release {newer}")
                done[run["id"]] = "superseded"
                continue
            causes, other = self.verdict(run)
            if other or not causes:
                self.out(f"run {run['id']} ({run['name']}): left alone; "
                         + (f"{', '.join(other)} failed for a reason that is not infrastructure" if other
                            else "no failed job to read"))
                done[run["id"]] = "content"
            elif run["path"] in NEVER_RERUN:
                done[run["id"]] = self.by_hand(run, causes)
            elif run["run_attempt"] >= ATTEMPTS:
                done[run["id"]] = self.give_up(run, causes)
            elif reran:
                self.out(f"run {run['id']}: infrastructure failure; one rerun per pass, left for the next")
                done[run["id"]] = "deferred"
            elif self.busy() >= BUSY_RUNS:
                self.out(f"run {run['id']}: infrastructure failure; other runs are queued or running, left for the next pass")
                done[run["id"]] = "deferred"
            else:
                if not self.dry_run:
                    self.api(f"repos/{self.repository}/actions/runs/{run['id']}/rerun-failed-jobs", "-X", "POST")
                reran = True
                self.out(f"run {run['id']} ({run['name']}): rerunning its failed jobs, attempt {run['run_attempt'] + 1} of "
                         f"{ATTEMPTS}: " + "; ".join(f"{name}: {found}" for name, found in sorted(causes.items())))
                done[run["id"]] = "rerun"
        if not done:
            self.out("no failed run to read")
        return done


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--repository", required=True, help="OWNER/NAME")
    parser.add_argument("--dry-run", action="store_true", help="print what a pass would do; rerun and open nothing")
    args = parser.parse_args(argv)
    try:
        Pass(args.repository, dry_run=args.dry_run).run()
    except Failed as error:
        print(f"rerun: {error}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
