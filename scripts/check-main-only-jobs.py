#!/usr/bin/env python3
"""No job runs only on main: what a push to main can fail on, the pull
request has already run.

main moves only to a commit whose pull request passed its required checks.
A job that first runs after the merge finds its failure too late: the site's
build once ran only in the deploy, and a post that broke it was found on
main (the pull request had passed). So this check reads every workflow
under .github/workflows/ that a push to main starts and, for each of its
jobs a push runs, and each `run:` step only a push runs, asks for one of:

  the same job on the pull request   the workflow also starts on
                  pull_request, with no path filter the push lacks, and the
                  job's and the step's conditions admit a pull request
  a pull-request job with the same inputs   listed in
                  scripts/main-only-jobs.txt: another workflow's job that a
                  pull request runs, with the command both run. When the
                  push is filtered by paths, that job reads the same paths
                  (scripts/site-paths.py, which reads them from the
                  workflow), so the two cannot drift
  a reason        listed in the same file as `no-content`: the job cannot
                  fail on the change's content (an upload, a publication, a
                  reporter)

A `uses:` step only a push runs is a cache save or an upload and needs no
entry. An entry no job needs any more fails as stale. A condition is read as
GitHub evaluates it for the two events; one this check cannot decide (it
compares github.ref, github.base_ref, github.head_ref or the event's
payload, negated or not) counts as "not on a pull request", so the job needs
an entry or a condition written with github.event_name. So does a
pull_request trigger limited by branches that leave main out, or by types.

Tag, schedule and manual workflows are out of scope: a tag publishes what
the pull request built, and the daily run is the documented exception
(docs/ci.md). Standard library only; no YAML library.

Usage: check-main-only-jobs.py [--root DIR]
"""
import argparse
import fnmatch
from pathlib import Path
import re
import sys

ROOT = Path(__file__).resolve().parent.parent
WORKFLOWS = ".github/workflows"
LIST = "scripts/main-only-jobs.txt"
PATHS_READER = "scripts/site-paths.py"
PATHS_READER_WORKFLOW = "deploy-site.yml"
EVENT_SHAPED = re.compile(r"github\.(?:ref|base_ref|head_ref|ref_name|ref_type|event\.)")
TRUE, FALSE, MAYBE = "true", "false", "maybe"


class Unreadable(Exception):
    pass


# --- conditions -------------------------------------------------------------

TOKEN = re.compile(r"\s*(?:(\|\||&&|==|!=|<=|>=|<|>|!|\(|\)|,)|('(?:[^']|'')*')|([A-Za-z0-9_.\-\[\]*]+))")


def tokens(text):
    position, found = 0, []
    text = text.strip()
    while position < len(text):
        match = TOKEN.match(text, position)
        if not match:
            raise Unreadable(f"condition not understood at {text[position:position + 20]!r}")
        found.append(match.group(1) or match.group(2) or match.group(3))
        position = match.end()
    return found


class Condition:
    """A GitHub Actions expression, decided for one event with three values:
    an operand this check does not know is `maybe`. `undecided` says that
    one of them reads the event's ref or payload: whatever the expression
    then gives, this check cannot say that the event runs it."""

    def __init__(self, text, event, env):
        self.items, self.at = tokens(text), 0
        self.event, self.env, self.undecided = event, env, False

    def peek(self):
        return self.items[self.at] if self.at < len(self.items) else None

    def take(self):
        self.at += 1
        return self.items[self.at - 1]

    def value(self):
        result = self.either()
        if self.peek() is not None:
            raise Unreadable(f"condition not understood at {self.peek()!r}")
        return result

    def either(self):
        result = self.both()
        while self.peek() == "||":
            self.take()
            other = self.both()
            result = TRUE if TRUE in (result, other) else FALSE if (result, other) == (FALSE, FALSE) else MAYBE
        return result

    def both(self):
        result = self.negated()
        while self.peek() == "&&":
            self.take()
            other = self.negated()
            result = FALSE if FALSE in (result, other) else TRUE if (result, other) == (TRUE, TRUE) else MAYBE
        return result

    def negated(self):
        if self.peek() == "!":
            self.take()
            return {TRUE: FALSE, FALSE: TRUE, MAYBE: MAYBE}[self.negated()]
        left = self.operand()
        if self.peek() in ("==", "!=", "<", ">", "<=", ">="):
            operator, right = self.take(), self.operand()
            return self.compare(left, operator, right)
        return self.truth(left)

    def operand(self):
        """A decided value, or the operand's text."""
        token = self.take() if self.peek() is not None else None
        if token is None or token in ("||", "&&", ")", ",", "==", "!="):
            raise Unreadable("condition ends early")
        if token == "(":
            result = self.either()
            if self.take() != ")":
                raise Unreadable("unbalanced parentheses")
            return ("value", result)
        if self.peek() == "(":  # a function call: its arguments are read and dropped
            depth, text = 0, token
            while True:
                item = self.take() if self.peek() is not None else None
                if item is None:
                    raise Unreadable("unbalanced call")
                text += item
                depth += {"(": 1, ")": -1}.get(item, 0)
                if depth == 0:
                    return ("text", text)
        return ("text", token)

    def unknown(self, *texts):
        if any(EVENT_SHAPED.search(text) for text in texts):
            self.undecided = True
        return MAYBE

    def truth(self, operand):
        kind, text = operand
        if kind == "value":
            return text
        if text in ("true", "false"):
            return text
        if text.startswith("env.") and text[4:] in self.env:
            return self.from_env(text[4:])
        return self.unknown(text)

    def from_env(self, name):
        """A variable the job or the workflow sets from an expression."""
        try:
            inner = Condition(self.env[name], self.event, {})
            decided = inner.value()
        except Unreadable:
            return MAYBE
        self.undecided = self.undecided or inner.undecided
        return decided

    def compare(self, left, operator, right):
        if operator not in ("==", "!="):
            return self.unknown(left[1], right[1])
        texts = {left[1], right[1]} if "value" not in (left[0], right[0]) else set()
        equal = None
        for name, known in (("github.event_name", self.event),
                            ("github.ref", "refs/heads/main" if self.event == "push" else "refs/pull/1/merge")):
            other = texts - {name}
            if name in texts and len(other) == 1 and next(iter(other)).startswith("'"):
                equal = next(iter(other)).strip("'") == known
        if equal is None:
            for name in list(texts):
                if name.startswith("env.") and name[4:] in self.env and texts - {name} <= {"'true'", "'false'"} and len(texts) == 2:
                    decided = self.from_env(name[4:])
                    if decided == MAYBE:
                        return MAYBE
                    equal = (decided == TRUE) == ("'true'" in texts)
        if equal is None:
            return self.unknown(left[1], right[1])
        return TRUE if equal == (operator == "==") else FALSE


def admits(condition, event, env, strict=False):
    """Can a job or step with this `if:` run on the event? With `strict`,
    only when this check can decide it."""
    if not condition:
        return True
    text = condition.strip()
    if text.startswith("${{") and text.endswith("}}"):
        text = text[3:-2]
    decided = Condition(text, event, env)
    return decided.value() != FALSE and not (strict and decided.undecided)


# --- workflows --------------------------------------------------------------

def scalar(block, indent, key):
    """The value of `key:` at this indentation, folded lines joined."""
    match = re.search(rf"(?m)^{' ' * indent}{re.escape(key)}:[ \t]*(.*)$", block)
    if not match:
        return ""
    value = match.group(1).strip()
    if value in (">-", ">", "|", "|-"):
        lines = []
        for line in block[match.end():].splitlines()[1:]:
            if line.strip() and len(line) - len(line.lstrip()) <= indent:
                break
            lines.append(line.strip())
        value = " ".join(line for line in lines if line)
    if len(value) > 1 and value[0] == value[-1] and value[0] in "\"'":
        value = value[1:-1]
    return value


def mapping(block, indent, key):
    """The `NAME: value` lines of the map under `key:` at this indentation."""
    match = re.search(rf"(?m)^{' ' * indent}{re.escape(key)}:[ \t]*\n((?:{' ' * (indent + 2)}.*\n|\s*\n)*)", block + "\n")
    if not match:
        return {}
    return {name: value.strip().strip("\"'") for name, value in
            re.findall(rf"(?m)^{' ' * (indent + 2)}([A-Za-z_][A-Za-z0-9_]*):[ \t]*(.+)$", match.group(1))}


def unwrap(value):
    value = value.strip()
    return value[3:-2].strip() if value.startswith("${{") and value.endswith("}}") else value


def items(block, indent, key):
    """A list under `key:`: `[a, b]` on the line, or `- a` lines below it.
    None when the key is absent."""
    match = re.search(rf"(?m)^{' ' * indent}{re.escape(key)}:[ \t]*(.*)$", block)
    if not match:
        return None
    inline = match.group(1).strip()
    if inline.startswith("["):
        return [item.strip().strip("\"'") for item in inline.strip("[]").split(",") if item.strip()]
    found = []
    for line in block[match.end():].splitlines()[1:]:
        entry = re.match(rf"^{' ' * (indent + 2)}- (.+)$", line)
        if not entry:
            break
        found.append(entry.group(1).strip().strip("\"'"))
    return found


def triggers(name, text):
    """What starts the workflow: {'push': {...} or None, 'pull_request': ...}.
    Each is the trigger's own block (possibly empty)."""
    block = re.search(r"(?m)^on:[ \t]*(.*)\n((?:[ \t]+.*\n|\s*\n)*)", text + "\n")
    if not block:
        raise Unreadable(f"{name}: no on: block")
    inline, body = block.group(1).strip(), block.group(2)
    if inline:
        names = [item.strip() for item in inline.strip("[]").split(",")]
        return {event: "" if event in names else None for event in ("push", "pull_request")}
    found = {}
    for event in ("push", "pull_request"):
        match = re.search(rf"(?m)^  {event}:[ \t]*\n?((?:    .*\n|\s*\n)*)", body)
        found[event] = match.group(1) if match else None
    return found


def covers_main(trigger):
    """Does a push or pull_request trigger's branch filter let main in? With
    no branch filter a push does, unless it names tags only."""
    branches, ignored = items(trigger, 4, "branches"), items(trigger, 4, "branches-ignore")
    if branches is not None:
        return any(fnmatch.fnmatchcase("main", pattern) for pattern in branches)
    if ignored is not None:
        return not any(fnmatch.fnmatchcase("main", pattern) for pattern in ignored)
    return items(trigger, 4, "tags") is None


def pushes_to_main(push):
    return push is not None and covers_main(push)


def jobs(text):
    """{job id: its block} of a workflow."""
    body = text.split("\njobs:\n", 1)
    if len(body) != 2:
        raise Unreadable("no jobs: block")
    parts = re.split(r"(?m)^  ([A-Za-z0-9_-]+):[ \t]*\n", "\n" + body[1])
    return {parts[i]: parts[i + 1] for i in range(1, len(parts) - 1, 2)}


def steps(job):
    """(name, condition, is a run step) of each step of a job block."""
    body = job.split("\n    steps:\n", 1)
    if len(body) != 2:
        return []
    found = []
    for chunk in re.split(r"(?m)^      - ", body[1])[1:]:
        chunk = "        " + chunk
        name = scalar(chunk, 8, "name") or scalar(chunk, 8, "uses") or "(unnamed step)"
        found.append((name, scalar(chunk, 8, "if"), bool(re.search(r"(?m)^        run:", chunk))))
    return found


def read(root):
    """{file name: {'text', 'triggers', 'env', 'jobs'}} of every workflow."""
    found = {}
    for path in sorted((Path(root) / WORKFLOWS).glob("*.y*ml")):
        text = path.read_text(encoding="utf-8")
        try:
            found[path.name] = {"triggers": triggers(path.name, text), "jobs": jobs(text),
                                "env": {k: unwrap(v) for k, v in mapping(text, 0, "env").items()}}
        except Unreadable as error:
            raise Unreadable(f"{path.name}: {error}") from None
    if not found:
        raise Unreadable(f"no workflow under {WORKFLOWS}/")
    return found


def job_env(workflow, block):
    return {**workflow["env"], **{k: unwrap(v) for k, v in mapping(block, 4, "env").items()}}


def on_pull_request(workflow, block, step_condition=""):
    """Does a pull request run this job (and step) of the workflow?"""
    env = job_env(workflow, block)
    return (admits(scalar(block, 4, "if"), "pull_request", env, strict=True)
            and admits(step_condition, "pull_request", env, strict=True))


def main_only(workflows):
    """The jobs, and `run:` steps, a push to main runs and no pull request
    does: [(key, why)] with key `file:job` or `file:job:step name`."""
    found = []
    for name, workflow in workflows.items():
        push, pull = workflow["triggers"]["push"], workflow["triggers"]["pull_request"]
        if not pushes_to_main(push):
            continue
        narrowed = pull is not None and (
            any(items(pull, 4, key) != items(push, 4, key) for key in ("paths", "paths-ignore"))
            or not covers_main(pull) or items(pull, 4, "types") is not None)
        for job, block in workflow["jobs"].items():
            env = job_env(workflow, block)
            if not admits(scalar(block, 4, "if"), "push", env):
                continue
            if pull is None or narrowed or not on_pull_request(workflow, block):
                why = ("the workflow does not start on pull_request" if pull is None else
                       "its pull_request trigger is narrower than the push (paths, branches or types)" if narrowed else
                       "its condition admits a push and not a pull request")
                found.append((f"{name}:{job}", why))
                continue
            for step, condition, runs in steps(block):
                if runs and admits(condition, "push", env) and not on_pull_request(workflow, block, condition):
                    found.append((f"{name}:{job}:{step}", "a run step only a push runs"))
    return found


# --- the list ---------------------------------------------------------------

def entries(text):
    """{key: ('pull-request', 'file:job', command) or ('no-content', reason)}."""
    found = {}
    for number, line in enumerate(text.splitlines(), 1):
        if not line.strip() or line.lstrip().startswith("#"):
            continue
        fields = [field.strip() for field in line.split("|")]
        if len(fields) == 4 and fields[1] == "pull-request" and all(fields):
            value = ("pull-request", fields[2], fields[3])
        elif len(fields) == 3 and fields[1] == "no-content" and len(fields[2]) >= 20:
            value = ("no-content", fields[2])
        else:
            raise Unreadable(f"{LIST}:{number}: want `file:job | pull-request | file:job | command both run` or "
                             "`file:job | no-content | reason` (a sentence)")
        if fields[0] in found:
            raise Unreadable(f"{LIST}:{number}: {fields[0]} is listed twice")
        found[fields[0]] = value
    return found


def problems(root=ROOT):
    root = Path(root)
    workflows = read(root)
    try:
        listed = entries((root / LIST).read_text(encoding="utf-8"))
    except OSError:
        raise Unreadable(f"{LIST} is missing") from None
    found, needed = [], dict(main_only(workflows))
    for key, why in needed.items():
        entry = listed.get(key)
        if entry is None:
            found.append(f"{key}: runs on a push to main and on no pull request ({why}). Give it a pull-request "
                         f"job with the same inputs, or list it in {LIST} with the reason it cannot fail on the change")
            continue
        if entry[0] == "no-content":
            continue
        _, counterpart, command = entry
        file, _, job = counterpart.partition(":")
        other = workflows.get(file)
        block = other["jobs"].get(job) if other else None
        if block is None:
            found.append(f"{key}: its pull-request job {counterpart} does not exist")
            continue
        pull = other["triggers"]["pull_request"]
        if (pull is None or items(pull, 4, "paths") or items(pull, 4, "paths-ignore") or not covers_main(pull)
                or items(pull, 4, "types") is not None or not on_pull_request(other, block)):
            found.append(f"{key}: {counterpart} does not run on every pull request")
        mine = workflows[key.split(":")[0]]
        if command not in mine["jobs"][key.split(":")[1]] or command not in block:
            found.append(f"{key}: `{command}` is not run by both it and {counterpart}")
        if items(mine["triggers"]["push"], 4, "paths") is not None and (
                key.split(":")[0] != PATHS_READER_WORKFLOW or PATHS_READER not in block):
            found.append(f"{key}: its push is filtered by paths, so {counterpart} must read the same paths with "
                         f"{PATHS_READER} (which reads {PATHS_READER_WORKFLOW} only)")
    for key in sorted(set(listed) - set(needed)):
        found.append(f"{LIST}: {key} is no longer a job or step only main runs; remove the entry")
    return found, len(needed)


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--root", type=Path, default=ROOT)
    args = parser.parse_args(argv)
    try:
        found, count = problems(args.root)
    except Unreadable as error:
        print(f"main-only jobs: no verdict: {error}", file=sys.stderr)
        return 2
    for problem in found:
        print(problem, file=sys.stderr)
    if found:
        print(f"main-only jobs: {len(found)} finding(s)", file=sys.stderr)
        return 1
    print(f"main-only jobs: every job a push to main runs has its pull-request job or its reason ({count} listed)")
    return 0


if __name__ == "__main__":
    sys.exit(main())
