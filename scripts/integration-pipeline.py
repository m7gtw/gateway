#!/usr/bin/env python3
"""The integration of a branch into main, as one resumable pipeline.

A change reaches main only through a pull request whose required checks
passed (.github/ruleset.json): the CI is the gate. Each step can fail for its
own reason; this runs them in order, records each step that finished under
the branch's commit, and a second run for the same commit resumes at the
step that failed. From the branch's worktree, the change committed, with the
GitHub CLI signed in:

    scripts/integration-pipeline.py --title 'TITLE' --body-file FILE
    scripts/integration-pipeline.py --status
    scripts/integration-pipeline.py --dry-run

FILE is the pull request's description. It must hold a verification
section (scripts/pull_request_body.py): what ran, what was real and what a
stand-in, and what was not verified and why. When the branch changes a
sensitive path (scripts/sensitive-paths.txt) it must also hold the record of
its review: who reviewed it without having written it, what
they read, the result. Without them no step runs, and the refusal prints
the section to fill in.

    tests         the tests of what the branch changes, in the isolated
                  runner (rule 15): go test on each changed Go package, the
                  self-test or retained test file of each changed script
                  and each changed test file; nothing else
    pull-request  squashes the branch into one commit on origin/main, by the
                  project's neutral identity, the title as its message,
                  pushes it to the branch and opens the pull request with
                  the description (or updates the open one's title and
                  description)
    checks        waits for the required checks on that commit; a failure
                  stops here with main untouched
    merge         fast-forwards main to that very commit and deletes the
                  branch: GitHub shows the pull request merged. Not a merge
                  button: a merge, squash or rebase on GitHub writes a commit
                  by the account that presses it, and every commit of this
                  repository is the neutral identity's (the private-lists
                  job reads each pushed commit's author and committer)
    site          when the commit changes what the site is built from (the
                  paths of .github/workflows/deploy-site.yml), waits for
                  that workflow's run on it

The record is keyed by the branch's commit: another commit starts at the
first step. --from STEP runs again from a step recorded as done; --only STEP
runs one. Every step is idempotent by itself (the squash of the same tree on
the same base is the same commit, a pushed commit is not pushed twice), so
repeating one is safe; the record only saves the time.
"""
import argparse
import datetime
import importlib.util
import json
import os
from pathlib import Path
import re
import shlex
import subprocess
import sys
import time

ROOT = Path(__file__).resolve().parent.parent
ORDER = ("tests", "pull-request", "checks", "merge", "site")
RECORDS_ENV = "INTEGRATION_PIPELINE_RECORDS"
REPOSITORY = os.environ.get("M7GTW_PUBLIC_REPOSITORY", "m7gtw/gateway")
# The project's neutral identity: every commit of main is its own.
IDENTITY = {"GIT_AUTHOR_NAME": "m7gtw", "GIT_AUTHOR_EMAIL": "noreply@m7gtw.com",
            "GIT_COMMITTER_NAME": "m7gtw", "GIT_COMMITTER_EMAIL": "noreply@m7gtw.com"}
# The checks are read every few seconds: the merge waits on them, and a
# release is published from it, so a long pause is part of every release.
POLL_SECONDS = int(os.environ.get("M7GTW_CHECK_POLL_SECONDS", "5"))
CHECKS_MINUTES = 60
FAILED = {"fail", "cancel"}


def description_rules():
    """scripts/pull_request_body.py, beside this file: what a description
    must state."""
    spec = importlib.util.spec_from_file_location("pull_request_body", ROOT / "scripts/pull_request_body.py")
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


class PipelineError(Exception):
    pass


def git(*args, cwd=None, env=None):
    result = subprocess.run(["git", *args], cwd=cwd or ROOT, capture_output=True, text=True,
                            env=None if env is None else {**os.environ, **env})
    if result.returncode:
        raise PipelineError(f"git {' '.join(args)} failed: {result.stderr.strip()[-300:]}")
    return result.stdout.strip()


def gh(*args):
    result = subprocess.run(["gh", *args], cwd=ROOT, capture_output=True, text=True)
    return result.returncode, result.stdout, result.stderr.strip()[-300:]


def records_dir():
    configured = os.environ.get(RECORDS_ENV, "").strip()
    if configured:
        return Path(configured)
    return Path(git("rev-parse", "--path-format=absolute", "--git-common-dir")) / "m7gtw-pipeline"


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


def call(command, cwd=None):
    """A step's command: its output is the user's; a failure stops the step."""
    print("+ " + " ".join(str(part) for part in command), flush=True)
    result = subprocess.run([str(part) for part in command], cwd=cwd or ROOT)
    if result.returncode:
        raise PipelineError(f"{command[0]} exited {result.returncode}")


def required_checks(ruleset=None):
    rules = json.loads((ruleset or ROOT / ".github/ruleset.json").read_text(encoding="utf-8"))["rules"]
    names = sorted(check["context"] for rule in rules if rule["type"] == "required_status_checks"
                   for check in rule["parameters"]["required_status_checks"])
    if not names:
        raise PipelineError(".github/ruleset.json requires no check")
    return names


def site_paths(workflow=None):
    """The push paths of .github/workflows/deploy-site.yml, read without a
    YAML library (the development machine's python3 has none): the list
    under on.push.paths."""
    lines = (workflow or ROOT / ".github/workflows/deploy-site.yml").read_text(encoding="utf-8").splitlines()
    start = next((i for i, line in enumerate(lines) if line.strip() == "paths:"), None)
    if start is None:
        raise PipelineError("deploy-site.yml lists no push paths")
    paths = []
    for line in lines[start + 1:]:
        item = re.match(r'\s+-\s+"?([^"\s]+)"?\s*$', line)
        if not item:
            break
        paths.append(item.group(1))
    return paths


def touches_site(changed, globs):
    for path in changed:
        for glob in globs:
            if glob.endswith("/**") and path.startswith(glob[:-2]) or path == glob:
                return True
    return False


def squash(context):
    """One commit on origin/main with the branch's tree, by the neutral
    identity: the same tree and base always give the same commit."""
    base = git("rev-parse", "origin/main")
    if subprocess.run(["git", "merge-base", "--is-ancestor", base, context["commit"]], cwd=ROOT).returncode:
        raise PipelineError("the branch is not on origin/main: rebase it (git fetch origin main && git rebase origin/main), "
                            "then run this again")
    tree = git("rev-parse", f"{context['commit']}^{{tree}}")
    if tree == git("rev-parse", f"{base}^{{tree}}"):
        raise PipelineError("the branch changes nothing on origin/main")
    stamp = git("show", "-s", "--format=%cI", context["commit"])
    return git("commit-tree", tree, "-p", base, "-m", context["title"],
               env={**IDENTITY, "GIT_AUTHOR_DATE": stamp, "GIT_COMMITTER_DATE": stamp})


def test_commands(changed, root=None):
    """The shell commands that test what the change touches: go test on the
    changed Go packages, a changed test script or the test script of a
    changed script, and a changed console or site test file."""
    root = root or ROOT
    packages, scripts, node = set(), {}, set()
    for path in changed:
        if not (root / path).is_file() or "/testdata/" in path or "node_modules/" in path:
            continue
        name = Path(path).name
        if path.endswith(".go"):
            parent = Path(path).parent.as_posix()
            packages.add("./" + parent if parent != "." else ".")
        elif path.startswith("scripts/") and path.count("/") == 1 and name.endswith((".py", ".sh")):
            test = path if name.startswith("test_") and name.endswith(".py") else \
                "scripts/test_" + name.rsplit(".", 1)[0].replace("-", "_") + ".py"
            if (root / test).is_file():
                scripts[test] = "python3 " + shlex.quote(test)
            else:
                # Only programs that explicitly dispatch this flag are self-testing.
                shell = name.endswith(".sh")
                source = (root / path).read_text(encoding="utf-8")
                if shell:
                    flag = "--self-test" if '[ "${1:-}" = --self-test ]' in source else ""
                else:
                    match = re.search(r'^ +if sys\.argv\[1:\] == \["(--self-test(?:-[a-z]+)?)"\]:$', source, re.M)
                    flag = match[1] if match else ""
                # A self-test that needs a locked environment of its own
                # (the OpenAPI validator's) runs in the CI gate, which builds it.
                if flag and path in LOCKED_ENVIRONMENT_SELF_TESTS:
                    flag = ""
                if flag:
                    interpreter = "sh" if shell else "python3"
                    scripts[path] = f"{interpreter} {shlex.quote(path)} {flag}"
        elif name.endswith(".test.mjs"):
            node.add(path)
    commands = []
    if packages:
        # The gateway embeds the console's build (web/dist), which the
        # snapshot does not carry.
        commands.append("npm --prefix web run build >/dev/null")
        commands.append("go test -count=1 " + " ".join(sorted(packages)))
    commands.extend(scripts[path] for path in sorted(scripts))
    if node:
        commands.append("node --test " + " ".join(shlex.quote(test) for test in sorted(node)))
    return commands


# Self-tests that need a locked environment the runner does not build;
# the CI gate runs them with it (scripts/quality-gate-checks.sh, OPENAPI_PYTHON).
LOCKED_ENVIRONMENT_SELF_TESTS = frozenset({"scripts/verify-openapi.py"})

def launcher():
    """The main checkout's scripts/sandbox.py, by the path recorded in
    ~/.config/m7gtw-sandbox/harness (rule 15): never this tree's copy."""
    record = Path.home() / ".config/m7gtw-sandbox/harness"
    try:
        lines = [line.strip() for line in record.read_text(encoding="utf-8").splitlines()
                 if line.strip() and not line.strip().startswith("#")]
    except OSError:
        lines = []
    if not lines or not lines[0].startswith("/"):
        raise PipelineError("no main checkout recorded in ~/.config/m7gtw-sandbox/harness; record it once from the "
                            "main checkout (python3 scripts/sandbox.py record-main)")
    return Path(lines[0]) / "scripts/sandbox.py"


def step_tests(context):
    git("fetch", "--quiet", "origin", "main")
    changed = git("diff", "--name-only", "--diff-filter=ACMR", "origin/main...HEAD").splitlines()
    commands = test_commands(changed)
    if not commands:
        print("tests: nothing the change touches has tests of its own; the pull request's checks are the gate", flush=True)
        return
    script = "set -e\n" + "\n".join(commands)
    print("tests: " + "; ".join(commands), flush=True)
    call(["python3", "-I", "-S", launcher(), "run", "--", "sh", "-c", script])


def step_pull_request(context):
    git("fetch", "--quiet", "origin", "main")
    squashed = squash(context)
    context["squashed"] = squashed
    call(["git", "push", "--force-with-lease", "origin", f"{squashed}:refs/heads/{context['branch']}"])
    status, out, _ = gh("pr", "view", context["branch"], "--repo", REPOSITORY, "--json", "number,state", "--jq", ".state")
    if status == 0 and out.strip() == "OPEN":
        call(["gh", "pr", "edit", context["branch"], "--repo", REPOSITORY, "--title", context["title"],
              "--body", context["body"]])
        return
    call(["gh", "pr", "create", "--repo", REPOSITORY, "--base", "main", "--head", context["branch"],
          "--title", context["title"], "--body", context["body"]])


def check_states(context):
    status, out, err = gh("pr", "checks", context["branch"], "--repo", REPOSITORY, "--json", "name,bucket")
    # gh answers 8 while checks are pending, and an error before the first
    # report; the JSON is printed all the same once there is one.
    try:
        return {check["name"]: check["bucket"] for check in json.loads(out or "[]")}
    except ValueError:
        raise PipelineError(f"gh pr checks gave no JSON (exit {status}): {err}")


def step_checks(context, sleep=time.sleep, clock=time.monotonic):
    required = required_checks()
    deadline = clock() + CHECKS_MINUTES * 60
    while True:
        states = check_states(context)
        failed = [name for name in required if states.get(name) in FAILED]
        if failed:
            raise PipelineError(f"required check failed: {'; '.join(failed)}. main was not moved. Fix it on the branch "
                                "and run this again, or rerun only the failed job (gh run rerun RUN --failed) and "
                                "run this again with --from checks")
        missing = [name for name in required if states.get(name) != "pass"]
        if not missing:
            print(f"checks: the {len(required)} required checks passed", flush=True)
            return
        if clock() > deadline:
            raise PipelineError(f"required checks not passed after {CHECKS_MINUTES} minutes: {'; '.join(missing)}")
        print(f"checks: waiting for {'; '.join(missing)}", flush=True)
        sleep(POLL_SECONDS)


def gh_json(*args):
    status, out, err = gh(*args)
    if status:
        raise PipelineError(f"gh {' '.join(args[:3])} failed: {err.strip()[:300]}")
    return json.loads(out or "null")


def final_version(name):
    match = re.fullmatch(r"v?([0-9]+)\.([0-9]+)\.([0-9]+)", name)
    return tuple(map(int, match.groups())) if match else None


def candidate_still_next(squashed, sleep=time.sleep, clock=time.monotonic):
    """The merge publishes the version the pull request's run stamped into its
    candidate (deliver.yml). A delivery still running for the previous merge,
    or one that published since that run, makes the stamp stale: wait for the
    first, refuse the second before main moves."""
    deadline = clock() + CHECKS_MINUTES * 60
    while gh_json("run", "list", "--repo", REPOSITORY, "--workflow", "deliver.yml", "--branch", "main",
                  "--json", "status", "--jq", '[.[] | select(.status != "completed")] | length'):
        if clock() > deadline:
            raise PipelineError("the previous merge's delivery is still running: run this again with --from merge")
        print("merge: waiting for the previous merge's delivery to finish", flush=True)
        sleep(POLL_SECONDS)
    tags = git("ls-remote", "--tags", "--refs", "origin", "v*").split()
    published = max((v for ref in tags[1::2] if (v := final_version(ref.rsplit("/", 1)[-1]))), default=None)
    runs = gh_json("run", "list", "--repo", REPOSITORY, "--workflow", "pipeline.yml", "--commit", squashed,
                   "--event", "pull_request", "--status", "success", "--json", "databaseId")
    tree = git("rev-parse", f"{squashed}^{{tree}}")
    for run in runs or []:
        artifacts = gh_json("api", f"repos/{REPOSITORY}/actions/runs/{run['databaseId']}/artifacts?per_page=100",
                            "--jq", "[.artifacts[] | {name, id}]")
        # A rerun can keep the earlier attempt's artifacts beside its own: the
        # newest checksums artifact holds the stamp the delivery looks for.
        stamped = [(artifact["id"], match.group(1)) for artifact in artifacts or []
                   if (match := re.fullmatch(rf"candidate-{tree}-(.+)-checksums", artifact["name"]))]
        if not stamped:
            continue
        newest = final_version(max(stamped)[1])
        if newest and published and newest <= published:
            raise PipelineError(f"the candidate was stamped {max(stamped)[1]} but "
                                f"v{'.'.join(map(str, published))} is already published: rerun the pull request's "
                                f"pipeline (gh run rerun {run['databaseId']}) and run this again with --from checks")


def wait_merged(context, sleep=time.sleep, attempts=24):
    """GitHub marks the pull request merged once it sees main at its head;
    deleting the branch before that closes it unmerged instead, and the
    delivery then finds no merged pull request."""
    for _ in range(attempts):
        if gh_json("pr", "view", context["branch"], "--repo", REPOSITORY, "--json", "mergedAt", "--jq", ".mergedAt != null"):
            return
        sleep(5)
    raise PipelineError("main moved, but GitHub has not marked the pull request merged: check it, then delete the branch")


def step_merge(context):
    squashed = context.get("squashed") or git("rev-parse", f"origin/{context['branch']}")
    git("fetch", "--quiet", "origin", "main", context["branch"])
    if git("rev-parse", f"origin/{context['branch']}") != squashed:
        raise PipelineError("the pull request's branch moved after its checks: run this again with --from pull-request")
    if subprocess.run(["git", "merge-base", "--is-ancestor", "origin/main", squashed], cwd=ROOT).returncode:
        raise PipelineError("main moved since the squash: rebase the branch on origin/main and run this again")
    candidate_still_next(squashed)
    call(["git", "push", "origin", f"{squashed}:refs/heads/main"])
    wait_merged(context)
    call(["git", "push", "origin", "--delete", context["branch"]])
    context["merged"] = squashed
    print(f"merge: main is at {squashed}", flush=True)


def step_site(context, sleep=time.sleep, clock=time.monotonic):
    merged = context.get("merged") or git("rev-parse", "origin/main")
    changed = git("diff-tree", "--no-commit-id", "--name-only", "-r", f"{merged}^", merged).splitlines()
    if not touches_site(changed, site_paths()):
        print("site: the change does not touch what the site is built from; no deploy", flush=True)
        return
    deadline = clock() + 600
    while True:
        status, out, err = gh("run", "list", "--repo", REPOSITORY, "--workflow", "deploy-site.yml", "--commit", merged,
                              "--json", "databaseId", "--limit", "1")
        if status:
            raise PipelineError("gh run list failed: " + err)
        runs = json.loads(out or "[]")
        if runs:
            break
        if clock() > deadline:
            raise PipelineError(f"Deploy the site started no run for {merged[:12]} within ten minutes")
        sleep(POLL_SECONDS)
    run_id = str(runs[0]["databaseId"])
    if subprocess.run(["gh", "run", "watch", run_id, "--repo", REPOSITORY, "--exit-status", "--interval", "30"]).returncode:
        raise PipelineError(f"Deploy the site run {run_id} failed: read its log, fix the cause, then rerun it "
                            f"(gh run rerun {run_id} --repo {REPOSITORY} --failed) and run this with --only site")
    print(f"site: Deploy the site run {run_id} passed on {merged[:12]}", flush=True)


STEPS = {"tests": step_tests, "pull-request": step_pull_request, "checks": step_checks, "merge": step_merge,
         "site": step_site}


def status_text(state):
    lines = [f"integration of {state['commit'][:12]}:"]
    for name in ORDER:
        done = state["steps"].get(name)
        if not done:
            lines.append(f"  {name:<12} pending")
        elif done["status"] == "done":
            lines.append(f"  {name:<12} done at {done['time']} ({done['seconds']} s)")
        else:
            lines.append(f"  {name:<12} FAILED at {done['time']}: {done.get('error', '')}")
    return "\n".join(lines)


def run(context, steps=None, directory=None, start=None, only=None):
    """Runs the steps not yet done for the commit; returns the exit status.
    What a step learns for the next ones (the squashed and the merged
    commit) is kept in the record, so a resumed run has it."""
    steps = STEPS if steps is None else steps
    directory = directory or records_dir()
    state = load(context["commit"], directory)
    context.update(state.get("context", {}))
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
        state["context"] = {key: context[key] for key in ("squashed", "merged") if key in context}
        save(state, directory)
        print(f"pipeline: {name} done in {state['steps'][name]['seconds']} s", flush=True)
    if only is None:
        print(f"pipeline: done; {context['commit'][:12]} is integrated")
    return 0


def description(path):
    """The pull request's description from --body-file, refused unless it
    states what was verified and, for a change to a sensitive path, who
    reviewed it."""
    rules = description_rules()
    fill = "Write the description to a file, with this section filled in:\n\n" + rules.VERIFICATION_TEMPLATE
    if path is None:
        raise PipelineError("--body-file is required: the pull request's description. " + fill)
    try:
        body = path.read_text(encoding="utf-8")
    except (OSError, UnicodeDecodeError) as error:
        raise PipelineError(f"--body-file {path} cannot be read: {error}") from None
    problems = rules.verification_problems(body)
    if problems:
        raise PipelineError(f"the description in {path} does not state what was verified: " + "; ".join(problems)
                            + ". " + fill)
    try:
        areas = rules.touched(rules.changed_paths(ROOT, "origin/main", "HEAD"), rules.read_patterns(ROOT))
    except rules.NoVerdict as error:
        raise PipelineError(str(error)) from None
    problems = rules.review_problems(body, list(areas))
    if problems:
        raise PipelineError(f"the change touches sensitive paths ({', '.join(areas)}; scripts/sensitive-paths.txt) and "
                            f"the description in {path} lacks its review record: "
                            + "; ".join(problems) + ". Someone who did not write the change reviews it (AGENTS.md "
                            "rule 2; a second agent counts), then add:\n\n" + rules.review_template(list(areas)))
    return body


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter,
                                     allow_abbrev=False)
    parser.add_argument("--title", help="the pull request's title, which becomes the commit message on main")
    parser.add_argument("--body-file", type=Path,
                        help="the pull request's description, with its verification section")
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
            print(status_text(state))
            if args.dry_run:
                pending = [name for name in ORDER if state["steps"].get(name, {}).get("status") != "done"]
                print("would run: " + (", ".join(pending) if pending else "nothing"))
            return 0
        branch = subprocess.run(["git", "symbolic-ref", "--quiet", "--short", "HEAD"], cwd=ROOT, capture_output=True,
                                text=True).stdout.strip()
        if not branch or branch == "main":
            raise PipelineError(f"on '{branch or 'a detached HEAD'}': run this on the change's branch, never on main")
        if git("status", "--porcelain"):
            raise PipelineError("the tree has uncommitted changes: every step runs on the commit")
        if not args.title or not args.title.strip():
            raise PipelineError("--title is required: the pull request's title, the commit message on main")
        context = {"commit": commit, "branch": branch, "title": args.title.strip(),
                   "body": description(args.body_file)}
        return run(context, STEPS, directory, args.start, args.only)
    except PipelineError as error:
        print(f"pipeline: {error}", file=sys.stderr)
        return 2


if __name__ == "__main__":
    sys.exit(main())
